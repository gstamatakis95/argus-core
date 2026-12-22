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

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// seenScopes remembers the scopes this process has recorded.
type seenScopes struct {
	mu   sync.Mutex
	seen map[scope.Scope]bool
}

// Touch records that a scope is served; it writes once per process and scope.
func (s *Service) Touch(ctx context.Context, sc scope.Scope) error {
	if s.o.DB == nil {
		return nil
	}
	s.scopes.mu.Lock()
	defer s.scopes.mu.Unlock()
	if s.scopes.seen[sc] {
		return nil
	}
	if _, err := s.o.DB.Pool.Exec(ctx, `INSERT INTO scopes (tenant, namespace) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, sc.Tenant, sc.Namespace); err != nil {
		return err
	}
	s.scopes.seen[sc] = true
	return nil
}

// Scopes lists the scopes the database has served, the default one always among them.
func (s *Service) Scopes(ctx context.Context) ([]scope.Scope, error) {
	out := []scope.Scope{scope.Default}
	if s.o.DB == nil {
		return out, nil
	}
	rows, err := s.o.DB.Pool.Query(ctx, "SELECT tenant, namespace FROM scopes ORDER BY tenant, namespace")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sc scope.Scope
		if err := rows.Scan(&sc.Tenant, &sc.Namespace); err != nil {
			return nil, err
		}
		if sc != scope.Default {
			out = append(out, sc)
		}
	}
	return out, rows.Err()
}

// RelayOnce refreshes every scope and reports how many documents it rewrote and the longest lag left, in
// seconds. A scope that fails does not stop the others.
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
		total, worst = total+n, max(worst, lag)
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
	n := 0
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

// Relay runs RelayOnce every interval until ctx ends; errors are logged and tried again on the next round.
func (s *Service) Relay(ctx context.Context, every time.Duration) error {
	t := time.NewTicker(max(every, 50*time.Millisecond))
	defer t.Stop()
	for {
		n, lag, err := s.RelayOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.Error("relay", "err", err)
		} else if n > 0 {
			slog.Info("relay applied", "documents", n, "lag_s", lag)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
