// The transaction clock and the write lock behind it.
//
// Every write that appends versions holds the scope's write lock shared until its transaction ends, and takes its
// transaction time only once it holds the lock. The time is later than every time the log holds by then, whichever
// process wrote it. Settled takes the same lock alone. So whoever reads the newest time of the log inside Settled knows
// that every version committed later carries a later time, and can go on from there without missing one.

package store

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// memory is the engine whose rows no other process can write.
const memory = "memory"

// place is one scope of one domain database.
type place struct {
	db    db.DB
	scope scope.Scope
}

// clock is the newest transaction time this process knows of in a place, in microseconds.
type clock struct {
	mu     sync.Mutex
	loaded bool
	us     int64
	// writes counts the transactions of this process that ended after they could have changed the log.
	writes atomic.Int64
}

// clocks holds the clock of every place, shared by all stores of the process.
var clocks sync.Map

// clock returns the clock of the store's place.
func (s *Store) clock() *clock {
	c, _ := clocks.LoadOrStore(place{s.db, s.scope}, &clock{})
	return c.(*clock)
}

// next returns a time later than every earlier one and than floor.
func (c *clock) next(floor int64) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.us = max(time.Now().UnixMicro(), c.us+1, floor+1)
	return c.us
}

// last is the newest time the clock gave or was told of.
func (c *clock) last() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.us
}

// raise makes the clock go on after a time that was written.
func (c *clock) raise(us int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.us = max(c.us, us)
}

// reset forgets what the clock knows, for a scope whose log was replaced.
func (c *clock) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.us, c.loaded = 0, false
	c.writes.Add(1)
}

// loadClock starts the clock after the newest time already written in this scope.
func (s *Store) loadClock(ctx context.Context) error {
	c := s.clock()
	c.mu.Lock()
	done := c.loaded
	c.mu.Unlock()
	if done {
		return nil
	}
	newest, err := s.newest(ctx)
	if err != nil {
		return err
	}
	c.raise(microsOf(newest))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loaded = true
	return nil
}

// newest is the latest time of the log, of a version's start or its end, empty for an empty log.
func (s *Store) newest(ctx context.Context) (string, error) {
	out := ""
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) (err error) {
		out, err = s.newestIn(ctx, tx)
		return err
	})
	return out, err
}

// newestIn is newest inside a transaction. Both columns are indexed, so it reads two index entries.
func (s *Store) newestIn(ctx context.Context, tx db.Tx) (string, error) {
	if !s.Logs() {
		return "", nil
	}
	got, err := tx.Aggregate(ctx, Versions.Spec(), nil, nil, Agg{Fn: "max", Col: "tx_from"},
		Agg{Fn: "max", Col: "tx_to"})
	if err != nil {
		return "", err
	}
	from, _ := got[0].Aggs[0].(string)
	to, _ := got[0].Aggs[1].(string)
	return max(from, to), nil
}

// microsOf reads a transaction time as microseconds since the epoch, 0 when it is none.
func microsOf(ts string) int64 {
	c, err := bitemporal.Canon(ts)
	if err != nil {
		return 0
	}
	t, err := time.Parse("2006-01-02T15:04:05.999999-07:00", c)
	if err != nil {
		return 0
	}
	return t.UnixMicro()
}

// group is what the writes of one database transaction share: whether it holds the write lock, the times of each atomic
// action that wrote in it, the current one last, whether it changed the past, which makes kept snapshots wrong, and
// what it changed, when somebody keeps a record.
type group struct {
	mu    sync.Mutex
	held  bool
	past  bool
	times map[*action][]string
	kept  []*Kept
}

// holds tells whether the group has the write lock.
func (g *group) holds() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.held
}

// action is one atomic Acting. The store is where it began.
type action struct {
	s *Store
}

// group returns the group of the store's open transaction, or nil.
func (s *Store) group(ctx context.Context) *group {
	g, _ := ctx.Value(place{s.db, s.scope}).(*group)
	return g
}

// tx runs fn in a transaction confined to the store's scope, joining the one the context carries, and shows the watcher
// what it changed.
func (s *Store) tx(ctx context.Context, fn func(ctx context.Context, tx db.Tx) error) error {
	if s.shared.watch == nil || ctx.Value(changedKey{s.shared, s.scope}) != nil {
		return s.begin(ctx, fn)
	}
	return s.watched(ctx, fn)
}

// begin is tx without the watcher. Only the context that fn gets carries the group, so what runs after the commit
// starts a group of its own.
func (s *Store) begin(ctx context.Context, fn func(ctx context.Context, tx db.Tx) error) error {
	if s.group(ctx) != nil {
		return s.db.InTx(ctx, s.scope, fn)
	}
	g := &group{}
	err := s.db.InTx(ctx, s.scope, func(ctx context.Context, tx db.Tx) error {
		return fn(context.WithValue(ctx, place{s.db, s.scope}, g), tx)
	})
	if err == nil {
		g.keepAll(ctx)
	}
	if g.holds() {
		s.clock().writes.Add(1)
	}
	if g.past {
		s.shared.snaps.forget(s.scope)
	}
	return err
}

// writing is tx for a change that appends versions: it takes the write lock before the first row is touched.
func (s *Store) writing(ctx context.Context, fn func(ctx context.Context, tx db.Tx) error) error {
	return s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		if err := s.hold(ctx, tx, true); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}

// hold takes the write lock until the transaction ends, shared or alone. A transaction that has it already and asks for
// it shared goes on.
func (s *Store) hold(ctx context.Context, tx db.Tx, shared bool) error {
	g := s.group(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held && shared {
		return nil
	}
	if err := tx.Lock(ctx, s.lockName(), shared); err != nil {
		return err
	}
	g.held = true
	return nil
}

// lockName names the write lock of the store's schema and scope.
func (s *Store) lockName() string {
	return strings.Join([]string{"store", s.db.Schema(), s.scope.Tenant, s.scope.Namespace}, "\x1f")
}

// tick returns the transaction time of a write to some things of a kind: a new one, later than every other of the log,
// or the one that the atomic action of the context has in this transaction. It takes the write lock first.
//
// Two writers hold that lock at once, so another one may have changed a thing after the action took its time and before
// the action came to it. The action then goes on at a new time, since a version cannot end before it began. What it
// wrote until then keeps the earlier time. The caller holds the rows of the things, or has read their open versions.
func (s *Store) tick(ctx context.Context, tx db.Tx, kind string, ids []string) (string, error) {
	a := actorOf(ctx)
	if a != nil && a.tx != "" {
		s.given(ctx, a.tx)
		return a.tx, nil
	}
	if err := s.hold(ctx, tx, true); err != nil {
		return "", err
	}
	if a == nil || a.action == nil {
		return s.fresh(ctx, tx)
	}
	g := s.group(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if had := g.times[a.action]; len(had) > 0 {
		at := had[len(had)-1]
		if passed, err := s.passed(ctx, tx, at, kind, ids); err != nil || !passed {
			return at, err
		}
	}
	at, err := s.fresh(ctx, tx)
	if err != nil {
		return "", err
	}
	if g.times == nil {
		g.times = map[*action][]string{}
	}
	g.times[a.action] = append(g.times[a.action], at)
	return at, nil
}

// fresh is a time later than every other of the log. The caller holds the write lock.
func (s *Store) fresh(ctx context.Context, tx db.Tx) (string, error) {
	floor := int64(0)
	if s.db.Engine() != memory {
		newest, err := s.newestIn(ctx, tx)
		if err != nil {
			return "", err
		}
		floor = microsOf(newest)
	}
	return bitemporal.Micros(time.UnixMicro(s.clock().next(floor))), nil
}

// passed tells whether any version of some things began or ended after a time. It looks at the things only when the
// log as a whole went on, which costs two index entries.
func (s *Store) passed(ctx context.Context, tx db.Tx, at, kind string, ids []string) (bool, error) {
	if s.db.Engine() == memory {
		if s.clock().last() <= microsOf(at) {
			return false, nil
		}
	} else if newest, err := s.newestIn(ctx, tx); err != nil || newest <= at {
		return false, err
	}
	for start := 0; start < len(ids); start += 400 {
		where := expr.And(expr.Eq("kind", kind), expr.In("id", ids[start:min(len(ids), start+400)]...),
			expr.Or(expr.Gt("tx_from", at), expr.Gt("tx_to", at)))
		got, err := tx.Select(ctx, Versions.Spec(), Query{Where: where, Cols: []string{"vid"}, Limit: 1})
		if err != nil || len(got) > 0 {
			return err == nil, err
		}
	}
	return false, nil
}

// gave tells whether a time is one that the atomic action of the context had in this transaction.
func (s *Store) gave(ctx context.Context, at string) bool {
	a, g := actorOf(ctx), s.group(ctx)
	if a == nil || a.action == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Contains(g.times[a.action], at)
}

// given notes that versions are being written at a time the caller chose. The clock goes on after it, and snapshots
// kept of the past are dropped once the transaction ends.
func (s *Store) given(ctx context.Context, at string) {
	s.clock().raise(microsOf(at))
	s.changesPast(ctx)
}

// changesPast makes the open transaction drop the scope's snapshots when it ends.
func (s *Store) changesPast(ctx context.Context) {
	g := s.group(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.past = true
}

// Atomic groups writes into one database transaction. It is InTx, under the name its callers know.
func (s *Store) Atomic(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.InTx(ctx, fn)
}

// InTx groups several writes into one database transaction. It holds the scope's write lock shared, as every single
// write does, so that Settled can wait for it.
func (s *Store) InTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.writing(ctx, func(ctx context.Context, _ db.Tx) error { return fn(ctx) })
}

// Settled runs fn once no write of versions in the scope is under way, and keeps new ones out until it ends. A reader
// that follows the version log takes its bookmark here, the newest tx_from or tx_to it finds: no version committed
// later begins or ends at or before it, whichever process writes it. A bookmark taken from the wall clock has no such
// promise. The highest key of a serial table is a bookmark of the same kind. Keep fn short, and do not call it inside
// InTx, Atomic or Exclusive, where two callers would wait for each other. Backdated writes are outside the promise.
// While it waits, new writers wait behind it, so one that reads again and again uses a Patience instead.
func (s *Store) Settled(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		if err := s.hold(ctx, tx, false); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// Exclusive runs fn in one transaction while no other Exclusive of the same name runs in the scope, in this process
// or another. Rows that only such functions append to a table with a serial key commit in the order of their keys. The
// write lock comes before the named one, in the order a nested Exclusive takes them too.
func (s *Store) Exclusive(ctx context.Context, name string, fn func(ctx context.Context) error) error {
	return s.writing(ctx, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, s.lockName()+"\x1f"+name, false); err != nil {
			return err
		}
		return fn(ctx)
	})
}
