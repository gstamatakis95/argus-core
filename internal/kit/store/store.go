// Package store is the bitemporal row store every domain builds on (the port of Python's store.py).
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
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Row is one row: column name to value.
type Row = expr.Row

// ErrReadOnlyView is returned for a write while the context looks at a past point.
var ErrReadOnlyView = errors.New("this request looks at a past or hypothetical point in time, writes are refused")

// Store is the bitemporal store of one domain, bound to one scope.
type Store struct {
	db     db.DB
	scope  scope.Scope
	tables map[string]*Table
	shared *shared
}

type shared struct {
	watch  Watcher
	mu     sync.Mutex
	lastUS map[scope.Scope]int64
	snaps  *snapCache
	kept   map[string]any
}

// Open makes a store over a domain's database for one scope. The tables are the domain's own, besides the
// store's versions, blobs and kv.
func Open(ctx context.Context, d db.DB, s scope.Scope, tables ...*Table) (*Store, error) {
	st := &Store{db: d, scope: s, tables: map[string]*Table{}, shared: &shared{lastUS: map[scope.Scope]int64{},
		snaps: newSnapCache(8)}}
	for _, t := range append(tables, Versions, Blobs, KV) {
		st.tables[t.Name] = t
	}
	return st, st.loadClock(ctx)
}

// For returns the same store bound to another scope, sharing the pool and caches.
func (s *Store) For(ctx context.Context, sc scope.Scope) (*Store, error) {
	out := &Store{db: s.db, scope: sc, tables: s.tables, shared: s.shared}
	return out, out.loadClock(ctx)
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

// loadClock starts the transaction clock after the newest transaction time already written in this scope.
func (s *Store) loadClock(ctx context.Context) error {
	s.shared.mu.Lock()
	_, ok := s.shared.lastUS[s.scope]
	s.shared.mu.Unlock()
	if ok {
		return nil
	}
	got, err := s.liveAggregate(ctx, Versions, nil, []Agg{{Fn: "max", Col: "tx_from"}})
	if err != nil {
		return err
	}
	var us int64
	if last, ok := got[0].(string); ok {
		us = microsOf(last)
	}
	s.shared.mu.Lock()
	s.shared.lastUS[s.scope] = us
	s.shared.mu.Unlock()
	return nil
}

// microsOf reads a transaction time as microseconds since the epoch.
func microsOf(ts string) int64 {
	t, err := time.Parse("2006-01-02T15:04:05.999999-07:00", ts)
	if err != nil {
		return 0
	}
	return t.UnixMicro()
}

// tick returns a new transaction time, strictly later than every earlier one in this scope, unless the context
// carries the fixed time of an atomic action.
func (s *Store) tick(ctx context.Context) string {
	if a := actorOf(ctx); a != nil && a.tx != "" {
		return a.tx
	}
	s.shared.mu.Lock()
	defer s.shared.mu.Unlock()
	us := max(time.Now().UnixMicro(), s.shared.lastUS[s.scope]+1)
	s.shared.lastUS[s.scope] = us
	return bitemporal.Micros(time.UnixMicro(us))
}

// tx runs fn in a transaction confined to the store's scope.
func (s *Store) tx(ctx context.Context, fn func(ctx context.Context, tx db.Tx) error) error {
	if s.shared.watch == nil || ctx.Value(changedKey{s.shared, s.scope}) != nil {
		return s.db.InTx(ctx, s.scope, fn)
	}
	return s.watched(ctx, fn)
}

// Atomic groups writes into one database transaction, without the write lock InTx takes.
func (s *Store) Atomic(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.tx(ctx, func(ctx context.Context, _ db.Tx) error { return fn(ctx) })
}

// InTx groups several writes into one database transaction. It holds the scope's write lock shared, so that
// Settled can wait for it.
func (s *Store) InTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, s.lockName(), true); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// Settled runs fn once no grouped write (InTx) of the scope is under way. A grouped write takes its transaction
// times before it commits, so a reader that follows the version log with a cursor reads the newest time here:
// nothing older can appear later. Keep fn short, and do not call it inside InTx.
func (s *Store) Settled(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, s.lockName(), false); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// Exclusive runs fn in one transaction while no other Exclusive of the same name runs in the scope, in this process
// or another. Rows that only such functions append to a table with a serial key commit in the order of their keys.
func (s *Store) Exclusive(ctx context.Context, name string, fn func(ctx context.Context) error) error {
	return s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, s.lockName()+"\x1f"+name, false); err != nil {
			return err
		}
		return fn(ctx)
	})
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

// lockName names the write lock of the store's schema and scope.
func (s *Store) lockName() string {
	return strings.Join([]string{"store", s.db.Schema(), s.scope.Tenant, s.scope.Namespace}, "\x1f")
}

// Actor is who writes and why. Every version written under it carries them.
type Actor struct {
	Kind   string
	Author string
	Reason string
	tx     string
}

type actorKey struct{}
type viewKey struct{}

// Acting returns a context whose writes are stamped with the actor. With atomic, every version written under it
// gets one transaction time, so no point of the transaction axis shows a half-done operation.
func (s *Store) Acting(ctx context.Context, kind, author, reason string, atomic bool) context.Context {
	a := Actor{Kind: kind, Author: author, Reason: reason}
	if cur := actorOf(ctx); cur != nil {
		if a.Reason == "" {
			a.Reason = cur.Reason
		}
		a.tx = cur.tx
	}
	if atomic && a.tx == "" {
		a.tx = s.tick(ctx)
	}
	return context.WithValue(ctx, actorKey{}, &a)
}

// Backdated returns a context whose writes all carry the transaction time tx, written by the system under the
// given author (evals/replay.clock). For seeding demos and tests only: callers keep the times they give in
// increasing order.
func Backdated(ctx context.Context, author, tx string) context.Context {
	return context.WithValue(ctx, actorKey{}, &Actor{Kind: "system", Author: author, tx: tx})
}

// TxOf returns the transaction time an atomic Acting context fixes for its writes, empty when there is none.
func TxOf(ctx context.Context) string {
	if a := actorOf(ctx); a != nil {
		return a.tx
	}
	return ""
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
// point "now, latest belief" is no view at all.
func WithView(ctx context.Context, p bitemporal.Point) context.Context {
	if p.IsNow() {
		return context.WithValue(ctx, viewKey{}, (*bitemporal.Point)(nil))
	}
	return context.WithValue(ctx, viewKey{}, &p)
}

// ViewOf returns the point a context looks at, or nil for now.
func ViewOf(ctx context.Context) *bitemporal.Point {
	p, _ := ctx.Value(viewKey{}).(*bitemporal.Point)
	return p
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
