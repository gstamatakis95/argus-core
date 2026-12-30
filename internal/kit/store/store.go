// Package store is the bitemporal row store every domain builds on.
//
// The version log is the system of record: one row per version of every row of every versioned table, with a
// valid interval (true in the world) and a transaction interval (believed by us). A write never destroys anything:
// it closes the open version and appends a new one, in the same transaction as the change to the table, which is
// the current-belief projection. Reads under a view (WithView) answer as of any point of the two-axis plane from
// the log, and writes under a view are refused.
//
// It keeps rows through kit/db, so it runs on any database with an adapter. A Store is bound to one scope, and so is
// every transaction it opens.
package store

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Row is one row: column name to value.
type Row = expr.Row

// ErrReadOnlyView is returned for a write while the context looks at a past point.
var ErrReadOnlyView = fault.Conflict("this request looks at a past or hypothetical point in time, writes are refused")

// Store is the bitemporal store of one domain, bound to one scope.
type Store struct {
	db     db.DB
	scope  scope.Scope
	tables map[string]*Table
	shared *shared
}

type shared struct {
	watch Watcher
	mu    sync.Mutex
	snaps *snapCache
	kept  map[string]any
}

// Open makes a store over a domain's database for one scope. The tables are the domain's own, the same ones that its
// Migrations got. The store adds kv, and versions and blobs where these tables need them.
func Open(ctx context.Context, d db.DB, s scope.Scope, tables ...*Table) (*Store, error) {
	st := &Store{db: d, scope: s, tables: map[string]*Table{}, shared: &shared{snaps: newSnapCache(8)}}
	for _, t := range append(base(tables), tables...) {
		st.tables[t.Name] = t
	}
	return st, st.loadClock(ctx)
}

// For returns the same store bound to another scope, sharing the pool and caches.
func (s *Store) For(ctx context.Context, sc scope.Scope) (*Store, error) {
	out := &Store{db: s.db, scope: sc, tables: s.tables, shared: s.shared}
	return out, out.loadClock(ctx)
}

// In is For with a context to go on with: it works in the scope and reads what holds now.
func (s *Store) In(ctx context.Context, sc scope.Scope) (context.Context, *Store, error) {
	st, err := s.For(ctx, sc)
	return Live(scope.With(ctx, sc)), st, err
}

// Scope is the scope the store is bound to.
func (s *Store) Scope() scope.Scope {
	return s.scope
}

// DB is the domain database.
func (s *Store) DB() db.DB {
	return s.db
}

// Table returns a table by name.
func (s *Store) Table(name string) *Table {
	return s.tables[name]
}

// Logs tells whether the store has a version log, which it has when one of its tables keeps versions.
func (s *Store) Logs() bool {
	return s.tables[Versions.Name] != nil
}

// Shared returns what is kept under a name by every store made from the same Open, making it the first time.
func (s *Store) Shared(name string, make func() any) any {
	s.shared.mu.Lock()
	defer s.shared.mu.Unlock()
	v, ok := s.shared.kept[name]
	if !ok {
		v = make()
		if s.shared.kept == nil {
			s.shared.kept = map[string]any{}
		}
		s.shared.kept[name] = v
	}
	return v
}

// Actor is who writes and why. Every version written under it carries them.
type Actor struct {
	Kind   string
	Author string
	Reason string
	tx     string
	wrote  *atomic.Int64 // how many times NowOf gave under a Backdated context
	action *action
}

type actorKey struct{}
type viewKey struct{}

// view is the point a context looks at, with what the reads under it found out about the log.
type view struct {
	point bitemporal.Point
	mu    sync.Mutex
	logs  map[logKey]readLog
}

// Acting returns a context whose writes are stamped with the actor. With atomic, every version written under it in one
// database transaction gets one transaction time, so no point of the transaction axis shows a half-done operation. The
// time is taken at the first write, not here. An atomic action that writes in several transactions gets a time in each,
// since one time shared by them would let versions appear behind a reader that has seen the first, so group the writes
// of an atomic action with InTx. What says it is a person's is written down as an agent's when an agent makes the call.
func (s *Store) Acting(ctx context.Context, kind, author, reason string, atomic bool) context.Context {
	if kind == "human" {
		kind = access.Hand(ctx)
	}
	a := Actor{Kind: kind, Author: author, Reason: reason}
	if cur := actorOf(ctx); cur != nil {
		if a.Reason == "" {
			a.Reason = cur.Reason
		}
		a.tx, a.wrote, a.action = cur.tx, cur.wrote, cur.action
	}
	if atomic && a.tx == "" && a.action == nil {
		a.action = &action{s: s}
	}
	return context.WithValue(ctx, actorKey{}, &a)
}

// Backdated returns a context whose writes all carry the transaction time tx, written by the system under the
// given author (evals/replay.clock). For seeding demos and tests only: callers keep the times they give in
// increasing order.
func Backdated(ctx context.Context, author, tx string) context.Context {
	return context.WithValue(ctx, actorKey{}, &Actor{Kind: "system", Author: author, tx: tx, wrote: &atomic.Int64{}})
}

// TxOf returns the transaction time that an atomic Acting context gives its writes in the open transaction, taking it
// when nothing was written yet. The action may have to go on at a later one, and Emit takes this one for that. It is
// empty for a context that is not atomic, and outside a transaction of the store that Acting was called on, where no
// time can be fixed yet.
func TxOf(ctx context.Context) string {
	a := actorOf(ctx)
	if a == nil {
		return ""
	}
	if a.action == nil {
		return a.tx
	}
	s, at := a.action.s, ""
	if s.group(ctx) == nil {
		return ""
	}
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) (err error) {
		at, err = s.tick(ctx, tx, "", nil)
		return err
	})
	if err != nil {
		return ""
	}
	return at
}

// actorOf returns the actor of a context, or nil.
func actorOf(ctx context.Context) *Actor {
	a, _ := ctx.Value(actorKey{}).(*Actor)
	return a
}

// Writer returns who writes under a context: the kind and the name, the kind agent when nobody is named.
func Writer(ctx context.Context) (kind, author string) {
	if a := actorOf(ctx); a != nil && a.Author != "" {
		return a.Kind, a.Author
	}
	return "agent", ""
}

// WithView returns a context whose reads answer as of a point of the plane and whose writes are refused. The
// point "now, latest belief" is no view at all. A context is made for one request: the reads under it look at the state
// of the log once, and again when this process writes.
func WithView(ctx context.Context, p bitemporal.Point) context.Context {
	if p.IsNow() {
		return context.WithValue(ctx, viewKey{}, (*view)(nil))
	}
	return context.WithValue(ctx, viewKey{}, &view{point: p, logs: map[logKey]readLog{}})
}

// At is WithView for a call that may name a point. One that names none keeps the view of the context.
func At(ctx context.Context, p bitemporal.Point) context.Context {
	if p.IsNow() {
		return ctx
	}
	return WithView(ctx, p)
}

// Live returns a context in which reads see what holds and is known now, whatever point it viewed before.
func Live(ctx context.Context) context.Context {
	return WithView(ctx, bitemporal.Point{})
}

// ViewOf returns the point a context looks at, or nil for now.
func ViewOf(ctx context.Context) *bitemporal.Point {
	if v := viewOf(ctx); v != nil {
		return &v.point
	}
	return nil
}

// viewOf returns the view of a context, or nil.
func viewOf(ctx context.Context) *view {
	v, _ := ctx.Value(viewKey{}).(*view)
	return v
}

// writable refuses writes under a view.
func writable(ctx context.Context) error {
	if ViewOf(ctx) != nil {
		return ErrReadOnlyView
	}
	return nil
}

// Holds tells whether a row's valid interval is open at a moment: at, else the viewed valid time, else now. A row
// whose start is in the future still counts as the latest statement when no moment is asked for.
func Holds(ctx context.Context, r Row, at string) bool {
	if at == "" {
		if v := ViewOf(ctx); v != nil {
			at = v.ValidAt
		}
	}
	if at == "" {
		if Str(r, "valid_to") == "" {
			return true
		}
		return bitemporal.Contains("", Str(r, "valid_to"), bitemporal.Today())
	}
	return bitemporal.Contains(Str(r, "valid_from"), Str(r, "valid_to"), at)
}

// lastNow is the latest instant Now gave, in microseconds.
var lastNow atomic.Int64

// Now is the current instant as written in created_at columns, to the microsecond. Every call of a process gives a
// later one, so rows written one after another keep their order.
func Now() string {
	for {
		last, now := lastNow.Load(), time.Now().UnixMicro()
		now = max(now, last+1)
		if lastNow.CompareAndSwap(last, now) {
			return bitemporal.Micros(time.UnixMicro(now))
		}
	}
}

// NowOf is the instant that writes under a context happen: the one a Backdated context gives, a microsecond later with
// every call, so that rows keep their order, else Now.
func NowOf(ctx context.Context) string {
	a := actorOf(ctx)
	if a == nil || a.wrote == nil {
		return Now()
	}
	at, err := time.Parse(time.RFC3339Nano, a.tx)
	if err != nil {
		return Now()
	}
	return bitemporal.Micros(at.Add(time.Duration(a.wrote.Add(1)-1) * time.Microsecond))
}
