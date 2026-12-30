// The scopes a database has served, and the relay that keeps their documents current: a process that follows every
// scope's version log so that writes reach a shared index within about a second when nobody is searching. A search
// refreshes the index first anyway, so the relay is about freshness for others, never about correctness.

package search

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// served is the table of the scopes the database has served. It holds names only, so every scope may read it.
var served = &db.Table{Name: "scopes", Global: true, Columns: []db.Column{{Name: "seen_at", Type: db.Time}}}

// remembered is how long this process trusts that a scope it recorded is still on the table. Another process may erase
// the scope.
const remembered = time.Minute

// seenScopes remembers when this process recorded a scope.
type seenScopes struct {
	mu   sync.Mutex
	seen map[scope.Scope]time.Time
}

// failingScopes remembers since when each scope's refresh fails.
type failingScopes struct {
	mu    sync.Mutex
	since map[scope.Scope]time.Time
}

// note records how a refresh of a scope ended and tells how long it has been failing, in seconds.
func (f *failingScopes) note(sc scope.Scope, err error) float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.since, sc)
		return 0
	}
	at, known := f.since[sc]
	if !known {
		at = time.Now()
		f.since[sc] = at
	}
	return time.Since(at).Seconds()
}

// Touched tells whether this process recorded a scope a short while ago.
func (s *Service) Touched(sc scope.Scope) bool {
	s.scopes.mu.Lock()
	defer s.scopes.mu.Unlock()
	at, ok := s.scopes.seen[sc]
	return ok && time.Since(at) < remembered
}

// Touch records that a scope is served, before anything is written into it. The relay follows every such scope, and all
// of them are erased with their tenant.
func (s *Service) Touch(ctx context.Context, sc scope.Scope) error {
	if s.o.DB == nil || s.Touched(sc) {
		return nil
	}
	err := s.o.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.InsertNew(ctx, served, served.Names(), []db.Row{{"seen_at": time.Now()}})
		return err
	})
	if err != nil {
		return err
	}
	s.scopes.mu.Lock()
	defer s.scopes.mu.Unlock()
	s.scopes.seen[sc] = time.Now()
	return nil
}

// Leave forgets that a scope is served, once nothing is left in it.
func (s *Service) Leave(ctx context.Context, sc scope.Scope) error {
	if s.o.DB == nil {
		return nil
	}
	err := s.o.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Delete(ctx, served, expr.And(expr.Eq("tenant", sc.Tenant), expr.Eq("namespace", sc.Namespace)))
		return err
	})
	s.scopes.mu.Lock()
	defer s.scopes.mu.Unlock()
	delete(s.scopes.seen, sc)
	return err
}

// Scopes lists the scopes the database has served, the default one always among them.
func (s *Service) Scopes(ctx context.Context) ([]scope.Scope, error) {
	out := []scope.Scope{scope.Default}
	if s.o.DB == nil {
		return out, nil
	}
	err := s.o.DB.InTx(ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, served, db.Query{Order: []expr.Order{expr.Asc("tenant"), expr.Asc("namespace")}})
		for _, r := range rows {
			sc := scope.Scope{Tenant: store.Str(r, "tenant"), Namespace: store.Str(r, "namespace")}
			if sc != scope.Default {
				out = append(out, sc)
			}
		}
		return err
	})
	return out, err
}

// RelayOnce refreshes every scope and reports how many documents it rewrote and the longest lag left, in
// seconds. A scope that fails does not stop the others, and is at least as far behind as it has been failing.
func (s *Service) RelayOnce(ctx context.Context) (int, float64, error) {
	scopes, err := s.Scopes(ctx)
	if err != nil {
		return 0, 0, err
	}
	total, worst := 0, 0.0
	var errs []error
	for _, sc := range scopes {
		n, lag, err := s.relayScope(scope.With(ctx, sc))
		if err != nil {
			errs = append(errs, err)
		}
		total, worst = total+n, max(worst, lag, s.failing.note(sc, err))
	}
	telemetry.Gauge("argus.relay.lag_seconds", worst, nil)
	return total, worst, errors.Join(errs...)
}

// relayScope refreshes the context's scope.
func (s *Service) relayScope(ctx context.Context) (int, float64, error) {
	b, err := s.For(ctx)
	if err != nil {
		return 0, 0, err
	}
	t0 := time.Now()
	got, err := b.Refresh(ctx, true)
	lag, lerr := s.follow.Lag(ctx, b.P)
	if err != nil || lerr != nil {
		telemetry.Count("argus.relay.errors", 1, nil)
		return 0, lag, errors.Join(err, lerr)
	}
	n, err := b.refreshDocuments(ctx)
	if err != nil {
		telemetry.Count("argus.relay.errors", 1, nil)
		return 0, lag, err
	}
	for _, k := range got {
		n += k
	}
	if n > 0 {
		telemetry.Count("argus.relay.batches", 1, nil)
		telemetry.Count("argus.relay.ops", float64(n), nil)
		telemetry.Timed("argus.relay.batch.duration", t0, nil)
	}
	return n, lag, nil
}

// refreshDocuments brings the document store's search index up to date.
func (b *Bound) refreshDocuments(ctx context.Context) (int, error) {
	if b.P.X.Docs.Store == nil {
		return 0, nil
	}
	return b.P.X.Docs.Refresh(store.Live(ctx))
}

// Relay runs RelayOnce every interval until ctx ends, errors are logged and tried again on the next round.
func (s *Service) Relay(ctx context.Context, every time.Duration) error {
	t := time.NewTicker(max(every, 50*time.Millisecond))
	defer t.Stop()
	for {
		n, lag, err := s.RelayOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.ErrorContext(ctx, "relay", "err", err)
		} else if n > 0 {
			slog.InfoContext(ctx, "relay applied", "documents", n, "lag_s", lag)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
