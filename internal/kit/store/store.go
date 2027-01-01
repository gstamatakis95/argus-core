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
	"cmp"
	"container/list"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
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

// The store's own tables and the helpers that read typed values out of rows.

// Versions is the version log: one row per version of every row of every versioned table.
var Versions = &Table{Name: "versions", Key: "vid", Unversioned: true, Index: []string{"id"}, Columns: Cols(
	"vid", Text, "kind", Text, "id", Text, "valid_from", Moment, "valid_to", Moment, "tx_from", Stamp, "tx_to", Stamp,
	"data", JSON, "author_kind", Text, "author", Text, "reason", Text, "prev_vid", Text)}

// Blobs is content-addressed text: large immutable columns are versioned by hash and kept here once.
var Blobs = &Table{Name: "blobs", Key: "sha", Unversioned: true, Columns: Cols("sha", Text, "text", Text)}

// KV is a small key-value table. It keeps versions in a store whose tables do.
var KV = &Table{Name: "kv", Key: "key", Columns: Cols("key", Text, "value", JSON)}

// PlainKV is KV where nothing keeps versions.
var PlainKV = &Table{Name: "kv", Key: "key", Unversioned: true, Columns: KV.Columns}

// base lists the store's own tables that some tables of a domain need.
func base(tables []*Table) []*Table {
	out := []*Table{PlainKV}
	if logs(tables) {
		out = []*Table{KV, Versions}
	}
	if hashes(tables) {
		out = append(out, Blobs)
	}
	return out
}

// logs tells whether any of some tables keeps versions, so that its store needs a version log.
func logs(tables []*Table) bool {
	return slices.ContainsFunc(tables, (*Table).Versioned)
}

// hashes tells whether any of some tables keeps text by its hash.
func hashes(tables []*Table) bool {
	return slices.ContainsFunc(tables, func(t *Table) bool { return len(t.Hashed) > 0 })
}

// Str reads a text value, empty when missing or not text.
func Str(r Row, k string) string {
	s, _ := r[k].(string)
	return s
}

// Int reads a whole number, whatever numeric type holds it.
func Int(r Row, k string) int64 {
	switch v := r[k].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case int32:
		return int64(v)
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	return 0
}

// Float reads a number as float64.
func Float(r Row, k string) float64 {
	switch v := r[k].(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int64:
		return float64(v)
	case int:
		return float64(v)
	}
	return 0
}

// Bool reads a boolean, false when missing.
func Bool(r Row, k string) bool {
	b, _ := r[k].(bool)
	return b
}

// Map reads a JSON object value.
func Map(r Row, k string) map[string]any {
	m, _ := r[k].(map[string]any)
	return m
}

// MapCopy reads a JSON object value as a new map, which can be written to.
func MapCopy(r Row, k string) map[string]any {
	out := map[string]any{}
	maps.Copy(out, Map(r, k))
	return out
}

// List reads a JSON array value.
func List(r Row, k string) []any {
	l, _ := r[k].([]any)
	return l
}

// Strings reads a JSON array of strings.
func Strings(r Row, k string) []string {
	var out []string
	for _, v := range List(r, k) {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Normalize rounds a value through JSON, so live rows and rows read back from versions compare equal.
func Normalize(v any) any {
	return db.Normalize(v)
}

// Copy returns a shallow copy of a row.
func Copy(r Row) Row {
	out := make(Row, len(r))
	maps.Copy(out, r)
	return out
}

// The transaction clock and the write lock behind it.
//
// Every write that appends versions holds the scope's write lock shared until its transaction ends, and takes its
// transaction time only once it holds the lock. The time is later than every time the log holds by then, whichever
// process wrote it. Settled takes the same lock alone. So whoever reads the newest time of the log inside Settled knows
// that every version committed later carries a later time, and can go on from there without missing one.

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

// Newest is the latest time of the version log. It tells whether anything has changed since it was read before, at the
// cost of two index entries. Writes that are not committed yet do not show.
func (s *Store) Newest(ctx context.Context) (string, error) { return s.newest(ctx) }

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

// Cloning a scope: another scope's version log up to a moment, the text it names and the rows that follow from it are
// copied into this one, page by page. The clone keeps the ids, both time axes and the authors of the source, so it can
// be asked about any earlier moment just as the source can, and what the source learned after the moment is not in it.
//
// Source and target are read and written in separate transactions, since row-level security confines a transaction to
// one scope. The source may go on changing: the copy ends at the newest time its log held once no write was under way,
// and versions up to then only ever gain a later end, which the copy ignores.

// clonePage is how many rows a clone holds at a time.
const clonePage = 200

// CloneOptions say what to copy. AsOf is a transaction time in Micros form (required). Keep, when set, leaves out the
// rows it refuses: kind is the table's name, or the kind of a version without a table.
type CloneOptions struct {
	AsOf string
	Keep func(kind string, r Row) bool
}

// keeps applies Keep.
func (o CloneOptions) keeps(kind string, r Row) bool {
	return o.Keep == nil || o.Keep(kind, r)
}

// CloneFrom replaces everything this store holds in its scope by a copy of what src held at a moment, and returns how
// many versions were copied. It can be repeated after a failure. Callers make sure nobody works in the target.
func (s *Store) CloneFrom(ctx context.Context, src scope.Scope, o CloneOptions) (int, error) {
	from, err := s.For(ctx, src)
	if err != nil {
		return 0, err
	}
	known := ""
	err = from.Settled(ctx, func(ctx context.Context) (err error) {
		known, err = from.newest(ctx)
		return err
	})
	if err != nil {
		return 0, err
	}
	if err := s.Clear(ctx); err != nil {
		return 0, err
	}
	n, err := s.cloneLog(ctx, from, CloneOptions{AsOf: min(o.AsOf, known), Keep: o.Keep})
	if err != nil {
		return n, err
	}
	for _, name := range basic.SortedKeys(s.tables) {
		if err := s.cloneTable(ctx, from, s.tables[name], o); err != nil {
			return n, err
		}
	}
	s.clock().reset()
	s.shared.snaps.forget(s.scope)
	return n, s.loadClock(ctx)
}

// Clear deletes every row of the scope, versions included, and those of tables that the store was not opened with.
// Nothing of it can be read back.
func (s *Store) Clear(ctx context.Context, also ...*Table) error {
	err := s.InTx(ctx, func(ctx context.Context) error {
		return s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
			for _, name := range basic.SortedKeys(s.tables) {
				if _, err := tx.Delete(ctx, s.tables[name].Spec(), nil); err != nil {
					return err
				}
			}
			for _, t := range also {
				if _, err := tx.Delete(ctx, t.Spec(), nil); err != nil {
					return err
				}
			}
			return nil
		})
	})
	s.clock().reset()
	s.shared.snaps.forget(s.scope)
	return err
}

// FirstKnown is the transaction time of the oldest version in the scope, empty when there is none.
func (s *Store) FirstKnown(ctx context.Context) (string, error) {
	if !s.Logs() {
		return "", nil
	}
	got, err := s.liveAggregate(ctx, Versions, nil, []Agg{{Fn: "min", Col: "tx_from"}})
	if err != nil || len(got) == 0 {
		return "", err
	}
	first, _ := got[0].(string)
	return first, nil
}

// cloneTable fills one table of the clone.
func (s *Store) cloneTable(ctx context.Context, from *Store, t *Table, o CloneOptions) error {
	switch {
	case t == Versions || t == Blobs:
		return nil
	case t.Versioned():
		return s.projectLog(ctx, from, t)
	}
	return s.cloneUnversioned(ctx, from, t, o)
}

// pages reads the matching rows of a table in key order, a page at a time.
func (s *Store) pages(ctx context.Context, t *Table, where expr.Expr, fn func([]Row) error) error {
	key := t.KeyCol()
	var after expr.Expr
	for {
		rows, err := s.liveRows(ctx, t, Query{Where: expr.And(where, after), Order: []expr.Order{expr.Asc(key)},
			Limit: clonePage})
		if err != nil || len(rows) == 0 {
			return err
		}
		if err := fn(rows); err != nil {
			return err
		}
		after = expr.Gt(key, rows[len(rows)-1][key])
	}
}

// put writes rows as they are, without versioning them.
func (s *Store) put(ctx context.Context, t *Table, rows []Row) error {
	if len(rows) == 0 {
		return nil
	}
	return s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		n, err := tx.InsertNew(ctx, t.Spec(), t.names(), rows)
		if err == nil && n != len(rows) {
			err = db.ErrDuplicate
		}
		return err
	})
}

// cloneLog copies the versions that had begun at the moment, with the text they name. A version that ended later is
// open in the clone.
func (s *Store) cloneLog(ctx context.Context, from *Store, o CloneOptions) (int, error) {
	n := 0
	if o.AsOf == "" {
		return 0, nil
	}
	err := from.pages(ctx, Versions, expr.Le("tx_from", o.AsOf), func(page []Row) error {
		keep, text := make([]Row, 0, len(page)), map[string]bool{}
		for _, v := range page {
			if !o.keeps(Str(v, "kind"), Map(v, "data")) {
				continue
			}
			if Str(v, "tx_to") > o.AsOf {
				v["tx_to"] = nil
			}
			keep = append(keep, v)
			s.textOf(v, text)
		}
		if err := s.cloneText(ctx, from, basic.SortedKeys(text)); err != nil {
			return err
		}
		n += len(keep)
		return s.put(ctx, Versions, keep)
	})
	return n, err
}

// textOf adds the hashes of the text a version names.
func (s *Store) textOf(v Row, out map[string]bool) {
	t := s.tables[Str(v, "kind")]
	if t == nil {
		return
	}
	for _, col := range t.Hashed {
		if h := Str(Map(v, "data"), col+"_sha"); h != "" {
			out[h] = true
		}
	}
}

// cloneText copies stored text by hash.
func (s *Store) cloneText(ctx context.Context, from *Store, shas []string) error {
	if len(shas) == 0 {
		return nil
	}
	text, err := from.blobText(ctx, shas)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(ctx context.Context, tx db.Tx) error { return s.saveBlobs(ctx, tx, text) })
}

// projectLog rebuilds a table from the open versions of the clone's own log. Columns the log never holds come from the
// source's row, when it still has one.
func (s *Store) projectLog(ctx context.Context, from *Store, t *Table) error {
	last := ""
	for {
		vs, err := s.versions(ctx, expr.And(expr.Eq("kind", t.Name), expr.IsNull("tx_to"), expr.Gt("id", last)),
			[]expr.Order{expr.Asc("id"), expr.Asc("tx_from")}, clonePage)
		if err != nil || len(vs) == 0 {
			return err
		}
		if len(vs) == clonePage {
			if vs, err = s.wholeThings(ctx, t, vs); err != nil {
				return err
			}
		}
		last = Str(vs[len(vs)-1], "id")
		rows, err := s.rowsOf(ctx, t, vs)
		if err != nil {
			return err
		}
		if err := from.fillDropped(ctx, t, rows); err != nil {
			return err
		}
		if err := s.put(ctx, t, rows); err != nil {
			return err
		}
	}
}

// wholeThings completes the last thing of a full page, which can have more open versions than the page held.
func (s *Store) wholeThings(ctx context.Context, t *Table, vs []Row) ([]Row, error) {
	id := Str(vs[len(vs)-1], "id")
	for len(vs) > 0 && Str(vs[len(vs)-1], "id") == id {
		vs = vs[:len(vs)-1]
	}
	all, err := s.versions(ctx, expr.And(expr.Eq("kind", t.Name), expr.IsNull("tx_to"), expr.Eq("id", id)), nil, 0)
	return append(vs, all...), err
}

// rowsOf turns open versions into the rows of their table.
func (s *Store) rowsOf(ctx context.Context, t *Table, vs []Row) ([]Row, error) {
	cur := currentSlices(vs)
	rows := make([]Row, len(cur))
	for i, v := range cur {
		rows[i] = Copy(Map(v, "data"))
	}
	if err := s.hydrate(ctx, t, rows); err != nil {
		return nil, err
	}
	rows = project(t, rows, false)
	for _, r := range rows {
		for _, c := range t.Columns {
			if c.Type == Integer && r[c.Name] != nil {
				r[c.Name] = Int(r, c.Name)
			}
		}
	}
	return rows, nil
}

// fillDropped sets the columns that versions leave out from this store's own rows.
func (s *Store) fillDropped(ctx context.Context, t *Table, rows []Row) error {
	if len(t.Dropped) == 0 || len(rows) == 0 {
		return nil
	}
	key := t.KeyCol()
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = Str(r, key)
	}
	live, err := s.liveRows(ctx, t, Query{Where: expr.In(key, ids...)})
	if err != nil {
		return err
	}
	have := make(map[string]Row, len(live))
	for _, r := range live {
		have[Str(r, key)] = r
	}
	for _, r := range rows {
		for _, col := range t.Dropped {
			r[col] = have[Str(r, key)][col]
		}
	}
	return nil
}

// cloneUnversioned copies the rows of a table without versions that were made by the moment.
func (s *Store) cloneUnversioned(ctx context.Context, from *Store, t *Table, o CloneOptions) error {
	var where expr.Expr
	if t.Has("created_at") {
		where = expr.Or(expr.IsNull("created_at"), expr.Le("created_at", o.AsOf))
	}
	return from.pages(ctx, t, where, func(page []Row) error {
		keep := make([]Row, 0, len(page))
		for _, r := range page {
			if o.keeps(t.Name, r) {
				keep = append(keep, r)
			}
		}
		return s.put(ctx, t, keep)
	})
}

// forget drops every snapshot of a scope.
func (c *snapCache) forget(sc scope.Scope) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, el := range c.items {
		if k.scope == sc {
			c.order.Remove(el)
			delete(c.items, k)
		}
	}
}

// Keeping what a request changed, so that it can be shown before it is done and taken back after. A Record lists every
// versioned thing that was changed under its context, with the versions that were open before and those it wrote. Try
// does something and takes it back at once. Restore puts one thing back as it was.

// Kept is one thing that was changed: its state before and after, nil where there was none, the versions that were open
// before and the ones that were written.
type Kept struct {
	Schema string         `json:"schema"`
	Kind   string         `json:"kind"`
	ID     string         `json:"id"`
	Was    []string       `json:"was"`
	Own    []string       `json:"own"`
	Gone   bool           `json:"gone,omitempty"`
	Old    map[string]any `json:"-"`
	New    map[string]any `json:"-"`
	// From and To are the days the thing holds in the world, before and after.
	From [2]string `json:"-"`
	To   [2]string `json:"-"`
	in   scope.Scope
}

// FieldsChanged lists the fields of a thing that a change gave another value, and the days it holds under "valid".
func FieldsChanged(k Kept) map[string]any {
	out := changedFields(k.Old, k.New)
	if k.From != k.To && k.To != [2]string{} {
		out["valid"] = bitemporal.Change{From: []any{basic.NilIfBlank(k.From[0]), basic.NilIfBlank(k.From[1])},
			To: []any{basic.NilIfBlank(k.To[0]), basic.NilIfBlank(k.To[1])}}
	}
	return out
}

// Record is what was changed under a context.
type Record struct {
	mu   sync.Mutex
	list []*Kept
	at   map[keptKey]*Kept
}

// keptKey is a thing of one scope.
type keptKey struct {
	schema, kind, id string
	in               scope.Scope
}

type recordKey struct{}

// Keeping returns a context that keeps a record of what is changed under it. A transaction that fails leaves nothing
// in it.
func Keeping(ctx context.Context) (context.Context, *Record) {
	r := &Record{at: map[keptKey]*Kept{}}
	return context.WithValue(ctx, recordKey{}, r), r
}

// Changes lists what was changed, in the order it was first touched. What ended as it was is left out.
func (r *Record) Changes() []Kept {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Kept, 0, len(r.list))
	for _, k := range r.list {
		if len(k.Was) > 0 || !k.Gone {
			out = append(out, *k)
		}
	}
	return out
}

// add merges what one transaction changed.
func (r *Record) add(ks []*Kept) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range ks {
		key := keptKey{k.Schema, k.Kind, k.ID, k.in}
		had := r.at[key]
		if had == nil {
			r.at[key] = k
			r.list = append(r.list, k)
			continue
		}
		had.Own = append(had.Own, k.Own...)
		had.New, had.Gone, had.To = k.New, k.Gone, k.To
	}
}

// keep notes what an emitter does to one thing.
func (e *emitter) keep(ctx context.Context, it Item, mine []Row, wrote []Row) {
	if ctx.Value(recordKey{}) == nil {
		return
	}
	k := &Kept{Schema: e.s.db.Schema(), Kind: e.kind, ID: it.ID, New: it.Data, Gone: it.Data == nil, in: e.s.scope}
	for _, o := range mine {
		k.Was = append(k.Was, Str(o, "vid"))
	}
	if o := pickOpen(mine, e.at); o != nil {
		k.Old, k.From = Map(o, "data"), [2]string{Str(o, "valid_from"), Str(o, "valid_to")}
	}
	for _, w := range wrote {
		k.Own = append(k.Own, Str(w, "vid"))
		k.To = [2]string{Str(w, "valid_from"), Str(w, "valid_to")}
	}
	g := e.s.group(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.kept = append(g.kept, k)
}

// keepAll adds what a transaction changed to the record of a context.
func (g *group) keepAll(ctx context.Context) {
	r, _ := ctx.Value(recordKey{}).(*Record)
	if r == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	r.add(g.kept)
	g.kept = nil
}

// KeptSoFar lists what was changed under a context that keeps a record, with what the open transaction changed until
// now. It is for a transaction that writes down its own changes, and fails as a whole.
func (s *Store) KeptSoFar(ctx context.Context) []Kept {
	r, _ := ctx.Value(recordKey{}).(*Record)
	if r == nil {
		return nil
	}
	if g := s.group(ctx); g != nil {
		g.keepAll(ctx)
	}
	return r.Changes()
}

// errTried takes a tried transaction back.
var errTried = errors.New("tried, and taken back")

// Try runs fn in one transaction, puts what it changed in the record of the context and takes all of it back. What fn
// asks other systems for, such as a job, is not taken back, so fn must not do that.
func (s *Store) Try(ctx context.Context, fn func(ctx context.Context) error) error {
	err := s.tx(ctx, func(ctx context.Context, _ db.Tx) error {
		if err := fn(ctx); err != nil {
			return err
		}
		s.group(ctx).keepAll(ctx)
		return errTried
	})
	if errors.Is(err, errTried) {
		return nil
	}
	return err
}

// MovedOn is a thing that somebody changed after the change that is to be taken back. When UsedBy is set nobody changed
// it, and it is what came to need the thing since.
type MovedOn struct {
	Kind, ID, By, UsedBy string
}

// Error says who changed it, or what needs it.
func (m *MovedOn) Error() string {
	if m.UsedBy != "" {
		return fmt.Sprintf("%s is in use by %s", m.ID, m.UsedBy)
	}
	return fmt.Sprintf("%s %s was changed again later, by %s", m.Kind, m.ID, m.By)
}

// Unwrap is the kind of refusal it is.
func (m *MovedOn) Unwrap() error { return fault.ErrConflict }

// restoreAtOnce is how many things Restore puts back with one read and one write.
const restoreAtOnce = 400

// Restore puts things of one kind back as they were before a change: the versions that were open then are believed
// again, and their rows say what they say. Nothing is lost, as with every write. It returns MovedOn when somebody else
// changed one of them since, unless force is set. No thing may be named twice.
func (s *Store) Restore(ctx context.Context, ks []Kept, force bool) error {
	if err := writable(ctx); err != nil {
		return err
	}
	for some := range slices.Chunk(ks, restoreAtOnce) {
		if err := s.writing(ctx, func(ctx context.Context, tx db.Tx) error {
			return s.restore(ctx, tx, some, force)
		}); err != nil {
			return err
		}
	}
	return nil
}

// restore is Restore for a few things.
func (s *Store) restore(ctx context.Context, tx db.Tx, ks []Kept, force bool) error {
	ids, vids := make([]string, len(ks)), []string{}
	for i, k := range ks {
		ids[i] = k.ID
		vids = append(append(vids, k.Was...), k.Own...)
	}
	opens, err := s.openVersions(ctx, tx, ks[0].Kind, ids)
	if err != nil {
		return err
	}
	versions, err := tx.Select(ctx, Versions.Spec(), Query{Where: expr.In("vid", vids...)})
	if err != nil {
		return err
	}
	known := map[string][]Row{}
	for _, v := range versions {
		if Str(v, "kind") == ks[0].Kind {
			known[Str(v, "id")] = append(known[Str(v, "id")], v)
		}
	}
	for _, k := range ks {
		if by := changedSince(k, opens[k.ID], known[k.ID]); by != "" && !force {
			return &MovedOn{Kind: k.Kind, ID: k.ID, By: by}
		}
	}
	return s.putBack(ctx, tx, ks, ids, opens, known)
}

// changedSince names who changed a thing after a change, empty when nobody did. known are the versions the change
// replaced and wrote. One that says the same as such a version is no change: somebody undid what came after.
func changedSince(k Kept, opens, known []Row) string {
	mine := k.Gone
	for _, o := range opens {
		i := slices.IndexFunc(known, func(v Row) bool {
			return Str(v, "valid_from") == Str(o, "valid_from") && Str(v, "valid_to") == Str(o, "valid_to") &&
				reflect.DeepEqual(v["data"], o["data"])
		})
		if i >= 0 {
			mine = mine || slices.Contains(k.Own, Str(known[i], "vid"))
		} else {
			if by := Str(o, "author"); by != "" {
				return by
			}
			return "somebody"
		}
	}
	if !mine {
		return "somebody"
	}
	return ""
}

// putBack writes the versions and the rows of Restore.
func (s *Store) putBack(ctx context.Context, tx db.Tx, ks []Kept, ids []string, opens, known map[string][]Row) error {
	kind := ks[0].Kind
	at, err := s.tick(ctx, tx, kind, ids)
	if err != nil {
		return err
	}
	e := emitter{s: s, kind: kind, tx: at, actor: actorOf(ctx), at: bitemporal.Today()}
	items := make([]Item, len(ks))
	var gone []string
	for i, k := range ks {
		items[i] = e.putBack(ctx, k, opens[k.ID], known[k.ID])
		if items[i].Data == nil {
			gone = append(gone, k.ID)
		} else if err := s.putRow(ctx, tx, s.tables[kind], k.ID, items[i].Data); err != nil {
			return err
		}
	}
	s.noteChanges(ctx, kind, items, opens)
	if t := s.tables[kind]; t != nil && len(gone) > 0 {
		if _, err := tx.Delete(ctx, t.Spec(), expr.In(t.KeyCol(), gone...)); err != nil {
			return err
		}
	}
	return e.flush(ctx, tx)
}

// putBack queues the versions that make a thing what it was, and returns it as it was, without data when it was not
// there.
func (e *emitter) putBack(ctx context.Context, k Kept, opens, known []Row) Item {
	was := slices.DeleteFunc(slices.Clone(known), func(v Row) bool { return !slices.Contains(k.Was, Str(v, "vid")) })
	slices.SortFunc(was, func(a, b Row) int {
		return cmp.Compare(bitemporal.Lo(Str(a, "valid_from")), bitemporal.Lo(Str(b, "valid_from")))
	})
	for _, o := range opens {
		if !slices.Contains(k.Was, Str(o, "vid")) {
			e.close = append(e.close, Str(o, "vid"))
		}
	}
	last, wrote := pickOpen(opens, e.at), len(e.add)
	it := Item{ID: k.ID}
	for _, w := range was {
		it.Data = Map(w, "data")
		if Str(w, "tx_to") != "" {
			e.newVersion(ctx, k.ID, it.Data, Str(w, "valid_from"), Str(w, "valid_to"), last)
		}
	}
	e.keep(ctx, it, opens, e.add[wrote:])
	return it
}

// putRow makes the row of a thing say what a version says. What versions leave out, such as the hash of a token, stays
// as the row has it.
func (s *Store) putRow(ctx context.Context, tx db.Tx, t *Table, id string, data map[string]any) error {
	if t == nil {
		return nil
	}
	is := expr.Eq(t.KeyCol(), id)
	row := Copy(data)
	if err := s.hydrate(ctx, t, []Row{row}); err != nil {
		return err
	}
	vals := Row{}
	for _, c := range t.Columns {
		if v, ok := row[c.Name]; ok && c.Name != t.KeyCol() {
			vals[c.Name] = v
		}
	}
	got, err := tx.Update(ctx, t.Spec(), is, vals)
	if err != nil || len(got) > 0 {
		return err
	}
	vals[t.KeyCol()] = data[t.KeyCol()]
	cols := make([]string, 0, len(vals))
	for _, c := range t.names() {
		if _, ok := vals[c]; ok {
			cols = append(cols, c)
		}
	}
	_, err = tx.Insert(ctx, t.Spec(), cols, []Row{vals})
	return err
}

// Rows of the live tables.

// liveRows reads rows from the live table.
func (s *Store) liveRows(ctx context.Context, t *Table, q Query) ([]Row, error) {
	var out []Row
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		var err error
		out, err = tx.Select(ctx, t.Spec(), q)
		return err
	})
	return out, err
}

// How a row holds what comes from a message: its author and whole messages as JSON.

// AuthorKind is what a column says of the kind of an author.
func AuthorKind(by *commonv1.Author) string {
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		return "agent"
	}
	return "human"
}

// AuthorOf reads the author of a row, from its columns author and author_kind.
func AuthorOf(r Row) *commonv1.Author {
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if Str(r, "author_kind") == "agent" {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &commonv1.Author{Kind: kind, Id: Str(r, "author")}
}

// ToJSON is a message as a JSON column holds it.
func ToJSON(m proto.Message) (any, error) {
	b, err := protojson.Marshal(m)
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(b, &out)
	return out, err
}

// FromJSON reads a message from a JSON column.
func FromJSON(v any, m proto.Message) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(b, m)
}

// The store's own migrations, which every domain applies before its own.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Wall is the migration that makes scope_wall(), for a domain that keeps its rows without a Store.
func Wall() fs.FS {
	return only{"00001_scope_wall.sql"}
}

// Migrations returns the migrations of a domain that keeps its rows in a Store: first the tables that a store of these
// tables needs, and then the domain's own, which are in the folder migrations.
func Migrations(own fs.FS, tables ...*Table) []fs.FS {
	base := only{"00001_scope_wall.sql", "00002_kv.sql"}
	if logs(tables) {
		base = append(base, "00003_versions.sql")
	}
	if hashes(tables) {
		base = append(base, "00004_blobs.sql")
	}
	return []fs.FS{base, Files(own)}
}

// Files is the folder migrations of a domain's embedded files.
func Files(own fs.FS) fs.FS {
	sub, err := fs.Sub(own, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// only is some of the store's migrations.
type only []string

// Open opens one of the files.
func (o only) Open(name string) (fs.File, error) {
	return Files(migrationFiles).Open(name)
}

// Glob names the files that match.
func (o only) Glob(string) ([]string, error) {
	return o, nil
}

// Narrow reads of the past. A read that asks for a few rows by their key, or by a column that the version log is
// indexed on, reads the versions of those rows only. Rebuilding a whole table would take seconds for each new point
// once a namespace holds a hundred thousand documents.

// narrow turns a filter of a table into one on its versions that keeps at least the same rows. ok is false when nothing
// in the filter leads to an index. keyed tells that it goes by the key alone.
func (t *Table) narrow(where expr.Expr) (out expr.Expr, keyed, ok bool) {
	switch x := where.(type) {
	case expr.Cmp:
		if x.Op == "=" {
			return t.narrowTo(x.Col, []any{x.Val})
		}
	case expr.OneOf:
		if x.Field == "" {
			return t.narrowTo(x.Col, x.Vals)
		}
	case expr.Junction:
		if x.Any {
			return t.narrowAny(x.Items)
		}
		for _, e := range x.Items {
			if got, k, found := t.narrow(e); found && (!ok || k && !keyed) {
				out, keyed, ok = got, k, true
			}
		}
	}
	return out, keyed, ok
}

// narrowAny is narrow for parts of which one has to hold: every part has to lead to an index.
func (t *Table) narrowAny(parts []expr.Expr) (expr.Expr, bool, bool) {
	keyed, all := true, make([]expr.Expr, len(parts))
	for i, e := range parts {
		got, k, ok := t.narrow(e)
		if !ok {
			return nil, false, false
		}
		all[i], keyed = got, keyed && k
	}
	return expr.Or(all...), keyed, len(all) > 0
}

// narrowTo is narrow for a column that has one of some values.
func (t *Table) narrowTo(col string, vals []any) (expr.Expr, bool, bool) {
	texts := make([]string, len(vals))
	for i, v := range vals {
		s, ok := v.(string)
		if !ok {
			return nil, false, false
		}
		texts[i] = s
	}
	switch {
	case col == t.KeyCol():
		return expr.In("id", texts...), true, true
	case slices.Contains(t.Past, col):
		return expr.InField("data", col, texts...), false, true
	}
	return nil, false, false
}

// narrowed reads the rows of a table at a point that a filter on versions selects. A thing without a time of its own
// may have several slices, of which one is shown, so all slices of the things that match are read before one is picked.
func (s *Store) narrowed(ctx context.Context, p bitemporal.Point, t *Table, only expr.Expr, keyed bool) ([]Row,
	error) {
	if !keyed && (!t.World || p.ValidAt == "") {
		vs, err := s.liveRows(ctx, Versions, Query{Cols: []string{"id"},
			Where: expr.And(expr.Eq("kind", t.Name), txClause(p.TxAt), only)})
		if err != nil {
			return nil, err
		}
		ids := make([]string, len(vs))
		for i, v := range vs {
			ids[i] = Str(v, "id")
		}
		slices.Sort(ids)
		only = expr.In("id", slices.Compact(ids)...)
	}
	return s.loadSnapshot(ctx, p, t, only)
}

// Waiting for the writes under way without holding everybody up. While Settled waits, the writers that come after it
// wait too, so one slow write would stop the whole scope whenever a follower of the log looks. A follower with a
// Patience waits a moment only. When that is not enough it keeps its bookmark, answers with what it has and catches up
// at a later call.

const (
	// firstWait is how long a follower waits for the writes under way when nothing held it up before.
	firstWait = 250 * time.Millisecond
	// longestWait is the most it waits at a time.
	longestWait = 30 * time.Second
)

// Patience is how long one follower of one scope waits for the writes under way. The zero value is ready.
//
// A follower is never held off for good. No new write starts while it waits, so it gets through as soon as its wait is
// longer than what the writes under way still need, and each wait that is not enough doubles the next one, up to 30
// seconds. In between it leaves the scope alone for as long as it waited, so writers have at least half of the time.
type Patience struct {
	mu    sync.Mutex
	wait  time.Duration
	after time.Time
}

// turn is how long to wait now, 0 to leave the scope alone.
func (p *Patience) turn() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Now().Before(p.after) {
		return 0
	}
	return max(p.wait, firstWait)
}

// note takes in how a wait ended.
func (p *Patience) note(waited time.Duration, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ok {
		p.wait, p.after = 0, time.Time{}
		return
	}
	p.wait, p.after = min(2*waited, longestWait), time.Now().Add(waited)
}

// Settled is Store.Settled for a follower that can do without: it runs fn when the writes under way end in time, and
// says whether it did.
func (p *Patience) Settled(ctx context.Context, s *Store, fn func(ctx context.Context) error) (bool, error) {
	wait := p.turn()
	if wait == 0 {
		return false, nil
	}
	ok, err := s.settledWithin(ctx, wait, fn)
	if err == nil {
		p.note(wait, ok)
	}
	return ok, err
}

// Wait is Store.Settled for a follower that has nothing to go on from yet. It tries until it gets through or ctx ends,
// and lets other writers in between.
func (p *Patience) Wait(ctx context.Context, s *Store, fn func(ctx context.Context) error) error {
	for {
		ok, err := p.Settled(ctx, s, fn)
		if ok || err != nil {
			return err
		}
		p.mu.Lock()
		rest := time.Until(p.after)
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rest):
		}
	}
}

// settledWithin is Settled that gives up when the writes under way do not end within a wait.
func (s *Store) settledWithin(ctx context.Context, wait time.Duration, fn func(ctx context.Context) error) (bool,
	error) {
	ok := false
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) (err error) {
		g := s.group(ctx)
		g.mu.Lock()
		ok, err = tx.LockWithin(ctx, s.lockName(), wait)
		g.held = g.held || ok
		g.mu.Unlock()
		if err != nil || !ok {
			return err
		}
		return fn(ctx)
	})
	return ok && err == nil, err
}

// Reads. Without a view they hit the live tables. Under a view they are answered from a snapshot of the version
// log at the viewed point, evaluated in memory with the same filters. A table without versions has no past: a view
// shows its rows as they are, those made by the viewed time.

// Rows returns the rows of a table that match a query.
func (s *Store) Rows(ctx context.Context, t *Table, q Query) ([]Row, error) {
	p := ViewOf(ctx)
	if p != nil && !t.Versioned() {
		if p.TxAt != "" && t.Has("created_at") {
			q.Where = expr.And(q.Where, expr.Le("created_at", p.TxAt))
		}
		return s.liveRows(ctx, t, q)
	}
	if p != nil {
		all, err := s.past(ctx, *p, t, q.Where)
		if err != nil {
			return nil, err
		}
		return applyQuery(all, q), nil
	}
	return s.liveRows(ctx, t, q)
}

// past returns the rows of a versioned table at a point, or fewer when the filter leads to those that can match.
func (s *Store) past(ctx context.Context, p bitemporal.Point, t *Table, where expr.Expr) ([]Row, error) {
	if only, keyed, ok := t.narrow(where); ok {
		return s.narrowed(ctx, p, t, only, keyed)
	}
	return s.snapshot(ctx, p, t)
}

// RawRows returns rows of the live table whatever point the context looks at.
func (s *Store) RawRows(ctx context.Context, t *Table, q Query) ([]Row, error) {
	return s.liveRows(ctx, t, q)
}

// applyQuery filters, sorts, limits and projects rows in memory.
func applyQuery(all []Row, q Query) []Row {
	rows := expr.Filter(all, q.Where)
	out := make([]Row, len(rows))
	for i, r := range rows {
		out[i] = Copy(r)
	}
	expr.Sort(out, q.Order)
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	if len(q.Cols) > 0 {
		for i, r := range out {
			p := make(Row, len(q.Cols))
			for _, c := range q.Cols {
				p[c] = r[c]
			}
			out[i] = p
		}
	}
	return out
}

// Get returns the row with a key, or nil.
func (s *Store) Get(ctx context.Context, t *Table, key string) (Row, error) {
	rows, err := s.Rows(ctx, t, Query{Where: expr.Eq(t.KeyCol(), key), Limit: 1})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// Count returns how many rows match a filter.
func (s *Store) Count(ctx context.Context, t *Table, where expr.Expr) (int, error) {
	if ViewOf(ctx) != nil {
		rows, err := s.Rows(ctx, t, Query{Where: where})
		return len(rows), err
	}
	got, err := s.liveAggregate(ctx, t, where, []Agg{{Fn: "count"}})
	if err != nil {
		return 0, err
	}
	return int(got[0].(int64)), nil
}

// Agg is one aggregate: min, max, sum or count of a column (count with no column counts rows).
type Agg = db.Agg

// Aggregate computes aggregates over the matching rows.
func (s *Store) Aggregate(ctx context.Context, t *Table, where expr.Expr, aggs ...Agg) ([]any, error) {
	if ViewOf(ctx) == nil {
		return s.liveAggregate(ctx, t, where, aggs)
	}
	rows, err := s.Rows(ctx, t, Query{Where: where})
	if err != nil {
		return nil, err
	}
	out := make([]any, len(aggs))
	for i, a := range aggs {
		out[i] = db.Aggregate(t.Spec(), rows, a)
	}
	return out, nil
}

// liveAggregate computes aggregates in the database.
func (s *Store) liveAggregate(ctx context.Context, t *Table, where expr.Expr, aggs []Agg) ([]any, error) {
	var out []any
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		got, err := tx.Aggregate(ctx, t.Spec(), where, nil, aggs...)
		if err == nil {
			out = got[0].Aggs
		}
		return err
	})
	return out, err
}

// Group is one distinct combination of key values and how many rows have it.
type Group struct {
	Keys []any
	N    int64
}

// GroupBy counts the matching rows per distinct combination of key columns, in key order. The database counts, but
// for a view of the past.
func (s *Store) GroupBy(ctx context.Context, t *Table, where expr.Expr, keys ...string) ([]Group, error) {
	if ViewOf(ctx) == nil {
		return s.liveGroups(ctx, t, where, keys)
	}
	rows, err := s.Rows(ctx, t, Query{Where: where, Cols: keys})
	if err != nil {
		return nil, err
	}
	idx := map[string]*Group{}
	var order []string
	for _, r := range rows {
		vals := make([]any, len(keys))
		parts := make([]string, len(keys))
		for i, k := range keys {
			vals[i] = r[k]
			parts[i] = fmt.Sprintf("%T:%v", r[k], r[k])
		}
		id := strings.Join(parts, "\x00")
		if g, ok := idx[id]; ok {
			g.N++
			continue
		}
		idx[id] = &Group{Keys: vals, N: 1}
		order = append(order, id)
	}
	out := make([]Group, len(order))
	for i, id := range order {
		out[i] = *idx[id]
	}
	sort.SliceStable(out, func(i, j int) bool { return lessKeys(out[i].Keys, out[j].Keys) })
	return out, nil
}

// liveGroups is GroupBy in the database.
func (s *Store) liveGroups(ctx context.Context, t *Table, where expr.Expr, keys []string) ([]Group, error) {
	var out []Group
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		got, err := tx.Aggregate(ctx, t.Spec(), where, keys, Agg{Fn: "count"})
		out = make([]Group, len(got))
		for i, g := range got {
			n, _ := g.Aggs[0].(int64)
			out[i] = Group{Keys: g.Keys, N: n}
		}
		return err
	})
	sort.SliceStable(out, func(i, j int) bool { return lessKeys(out[i].Keys, out[j].Keys) })
	return out, err
}

// lessKeys orders key tuples, nil first.
func lessKeys(a, b []any) bool {
	for i := range a {
		if a[i] == b[i] {
			continue
		}
		if d, ok := expr.Compare(a[i], b[i]); ok && d != 0 {
			return d < 0
		}
		if a[i] == nil || b[i] == nil {
			return a[i] == nil
		}
	}
	return false
}

// Distinct returns the distinct values of a column among the matching rows.
func (s *Store) Distinct(ctx context.Context, t *Table, where expr.Expr, col string) (map[any]bool, error) {
	groups, err := s.GroupBy(ctx, t, where, col)
	if err != nil {
		return nil, err
	}
	out := map[any]bool{}
	for _, g := range groups {
		out[g.Keys[0]] = true
	}
	return out, nil
}

// Snapshots: the rows of a table as they were at a point of the plane, rebuilt from the version log and kept in
// memory. A point well in the past never changes, so its snapshot is kept under the point alone. The latest belief, a
// recent time and a future one move with every write, so their snapshots are kept under what the log holds as well, and
// all of them under the last time that words were erased, by whichever process.
// Tables without versions are never kept: nothing in the log tells that they changed.

// inFlight is how long a write may take from its transaction time to its commit without a kept snapshot missing it.
const inFlight = 10 * time.Minute

// LongAgo tells whether a transaction time is so far back that no write under way can still end at or before it. What
// was believed then never changes, but for words that are erased.
func LongAgo(txAt string) bool {
	return txAt != "" && txAt < bitemporal.Micros(time.Now().Add(-inFlight))
}

type snapKey struct {
	scope   scope.Scope
	validAt string
	txAt    string
	log     logState
}

// logState tells two states of the version log apart: its newest times, and how many versions began and ended in the
// stretch before them. A write that commits after a later one leaves the newest times as they are, but not the counts.
// For a point well in the past only the time of the last erasure counts.
type logState struct {
	newest   string
	begun    int64
	ended    int64
	redacted string
}

// logKey names a state of the log that a view needs: whose log, and whether its point still moves.
type logKey struct {
	place  place
	moving bool
}

// readLog is a state of the log, with how many transactions of this process had written before it was read.
type readLog struct {
	writes int64
	state  logState
}

// logOf is the state of the log for the view of a context. It is read once per view, and again after a write of this
// process, so that nobody misses what they wrote themselves.
func (s *Store) logOf(ctx context.Context, moving bool) (logState, error) {
	v, k, writes := viewOf(ctx), logKey{place{s.db, s.scope}, moving}, s.clock().writes.Load()
	v.mu.Lock()
	had, ok := v.logs[k]
	v.mu.Unlock()
	if ok && had.writes == writes {
		return had.state, nil
	}
	state, err := s.logState(ctx, moving)
	if err != nil {
		return state, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.logs[k] = readLog{writes, state}
	return state, nil
}

// logState reads the state of the log.
func (s *Store) logState(ctx context.Context, moving bool) (logState, error) {
	var out logState
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) (err error) {
		if out.redacted, err = s.Redacted(ctx); err != nil || !moving {
			return err
		}
		if out.newest, err = s.newestIn(ctx, tx); err != nil || out.newest == "" {
			return err
		}
		low := bitemporal.Micros(time.UnixMicro(microsOf(out.newest)).Add(-inFlight))
		for col, n := range map[string]*int64{"tx_from": &out.begun, "tx_to": &out.ended} {
			got, err := tx.Aggregate(ctx, Versions.Spec(), expr.Ge(col, low), nil, Agg{Fn: "count"})
			if err != nil {
				return err
			}
			*n, _ = got[0].Aggs[0].(int64)
		}
		return nil
	})
	return out, err
}

type snapCache struct {
	mu    sync.Mutex
	size  int
	order *list.List
	items map[snapKey]*list.Element
}

type snapEntry struct {
	key    snapKey
	tables map[string][]Row
}

// newSnapCache makes a cache that keeps the size most recently used snapshots.
func newSnapCache(size int) *snapCache {
	return &snapCache{size: size, order: list.New(), items: map[snapKey]*list.Element{}}
}

// entry returns the snapshot for a key, making room for it when it is new.
func (c *snapCache) entry(k snapKey) *snapEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[k]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*snapEntry)
	}
	e := &snapEntry{key: k, tables: map[string][]Row{}}
	c.items[k] = c.order.PushFront(e)
	for c.order.Len() > c.size {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.items, last.Value.(*snapEntry).key)
	}
	return e
}

// get returns the cached rows of a table, if loaded.
func (c *snapCache) get(e *snapEntry, table string) ([]Row, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rows, ok := e.tables[table]
	return rows, ok
}

// put stores the rows of a table.
func (c *snapCache) put(e *snapEntry, table string, rows []Row) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.tables[table] = rows
}

// snapshot returns every row of a versioned table as it was at a point. Inside a transaction that writes, it reads the
// log each time, since nothing of what it sees there is certain to stay.
func (s *Store) snapshot(ctx context.Context, p bitemporal.Point, t *Table) ([]Row, error) {
	if g := s.group(ctx); g != nil && g.holds() {
		return s.loadSnapshot(ctx, p, t, nil)
	}
	state, err := s.logOf(ctx, !LongAgo(p.TxAt))
	if err != nil {
		return nil, err
	}
	k := snapKey{scope: s.scope, validAt: p.ValidAt, txAt: p.TxAt, log: state}
	e := s.shared.snaps.entry(k)
	if rows, ok := s.shared.snaps.get(e, t.Name); ok {
		return rows, nil
	}
	rows, err := s.loadSnapshot(ctx, p, t, nil)
	if err != nil {
		return nil, err
	}
	s.shared.snaps.put(e, t.Name, rows)
	return rows, nil
}

// loadSnapshot rebuilds a table at a point from the version log, or the part of it that a filter on versions selects.
func (s *Store) loadSnapshot(ctx context.Context, p bitemporal.Point, t *Table, only expr.Expr) ([]Row, error) {
	world := t.World && p.ValidAt != ""
	vs, err := s.snapshotOf(ctx, t.Name, p, world, only)
	if err != nil {
		return nil, err
	}
	if !world {
		vs = currentSlices(vs)
	}
	rows := make([]Row, len(vs))
	for i, v := range vs {
		rows[i] = Copy(Map(v, "data"))
	}
	if err := s.hydrate(ctx, t, rows); err != nil {
		return nil, err
	}
	return project(t, rows, world), nil
}

// currentSlices keeps, of a thing with several valid-time slices, the one that holds now, else its latest.
func currentSlices(vs []Row) []Row {
	sort.SliceStable(vs, func(i, j int) bool {
		return bitemporal.Lo(Str(vs[i], "valid_from")) < bitemporal.Lo(Str(vs[j], "valid_from"))
	})
	at := bitemporal.Today()
	pick := map[string]Row{}
	var order []string
	for _, v := range vs {
		id := Str(v, "id")
		cur, seen := pick[id]
		if !seen {
			order = append(order, id)
		}
		if !seen || bitemporal.Contains(Str(v, "valid_from"), Str(v, "valid_to"), at) ||
			!bitemporal.Contains(Str(cur, "valid_from"), Str(cur, "valid_to"), at) {
			pick[id] = v
		}
	}
	out := make([]Row, len(order))
	for i, id := range order {
		out[i] = pick[id]
	}
	return out
}

// hydrate puts the text of hashed columns back from blobs.
func (s *Store) hydrate(ctx context.Context, t *Table, rows []Row) error {
	if len(t.Hashed) == 0 || len(rows) == 0 {
		return nil
	}
	want := map[string]bool{}
	for _, r := range rows {
		for _, col := range t.Hashed {
			if h := Str(r, col+"_sha"); h != "" {
				want[h] = true
			}
		}
	}
	text, err := s.blobText(ctx, basic.SortedKeys(want))
	if err != nil {
		return err
	}
	for _, r := range rows {
		for _, col := range t.Hashed {
			if v, ok := text[Str(r, col+"_sha")]; ok {
				r[col] = v
			} else {
				r[col] = nil
			}
		}
	}
	return nil
}

// blobText reads stored text by hash.
func (s *Store) blobText(ctx context.Context, shas []string) (map[string]string, error) {
	out := map[string]string{}
	for start := 0; start < len(shas); start += 400 {
		got, err := s.liveRows(ctx, Blobs, Query{Where: expr.In("sha", shas[start:min(len(shas), start+400)]...)})
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			out[Str(r, "sha")] = Str(r, "text")
		}
	}
	return out, nil
}

// project keeps a table's own columns, after the table's snapshot fix for world reads.
func project(t *Table, rows []Row, world bool) []Row {
	out := make([]Row, len(rows))
	for i, r := range rows {
		if world && t.SnapshotFix != nil {
			t.SnapshotFix(r)
		}
		p := make(Row, len(t.Columns))
		for _, c := range t.Columns {
			p[c.Name] = r[c.Name]
		}
		out[i] = p
	}
	return out
}

// Table definitions. The SQL migration of a domain is the schema. A Table tells the store how to read, version and
// snapshot it: its columns and their kinds, its key, the values a new row starts
// with, and which columns are hashed or dropped in versions.

// colType is the kind of value a column holds.
type colType = db.ColType

// The kinds of column.
const (
	Text    = db.Text
	Integer = db.Integer
	Real    = db.Real
	Boolean = db.Boolean
	JSON    = db.JSON
	Stamp   = db.Stamp
	Moment  = db.Moment
)

// Column is one column of a table.
type Column = db.Column

// Query selects rows: a filter, sort keys, a limit (0 is none) and the columns to return (empty is all).
type Query = db.Query

// ValidFunc derives the valid interval of a row that does not state one.
type ValidFunc func(ctx context.Context, s *Store, r Row, tx string) (from, to string)

// Table describes one table of a domain. Past names the text columns that the version log has an index on, so that a
// read of the past by one of them needs no whole snapshot.
type Table struct {
	Name        string
	Columns     []Column
	Key         string
	Unversioned bool
	Serial      bool
	World       bool
	Hashed      []string
	Dropped     []string
	ValidOf     ValidFunc
	SnapshotFix func(Row)
	IDPrefix    string
	Defaults    Row
	Index       []string
	Unique      [][]string
	Past        []string
}

// Spec describes the table to a database adapter.
func (t *Table) Spec() *db.Table {
	return &db.Table{Name: t.Name, Columns: t.Columns, Key: t.KeyCol(), Serial: t.Serial, Index: t.Index,
		Unique: t.Unique}
}

// Has tells whether the table has a column.
func (t *Table) Has(col string) bool {
	return slices.ContainsFunc(t.Columns, func(c Column) bool { return c.Name == col })
}

// KeyCol is the key column: Key, or "id".
func (t *Table) KeyCol() string {
	if t.Key != "" {
		return t.Key
	}
	return "id"
}

// Versioned tells whether writes to the table append versions.
func (t *Table) Versioned() bool {
	return !t.Unversioned
}

// prefix is the id prefix of new rows: IDPrefix, or the first three letters of the name.
func (t *Table) prefix() string {
	if t.IDPrefix != "" {
		return t.IDPrefix
	}
	return t.Name[:min(3, len(t.Name))]
}

// names lists the column names.
func (t *Table) names() []string {
	out := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		out[i] = c.Name
	}
	return out
}

// Cols builds a column list from name and type pairs, for compact table definitions.
func Cols(pairs ...any) []Column {
	out := make([]Column, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, Column{Name: pairs[i].(string), Type: pairs[i+1].(colType)})
	}
	return out
}

// The read side of the version log: snapshot at a point, one thing over time, range scans, what was learned in a
// window, diffs between two points, the extent of both axes and the structural invariants the evaluations check.
// Nothing here writes.

// txClause selects versions believed at txAt (the open ones when empty).
func txClause(txAt string) expr.Expr {
	if txAt == "" {
		return expr.IsNull("tx_to")
	}
	return expr.And(expr.Le("tx_from", txAt), expr.Or(expr.IsNull("tx_to"), expr.Gt("tx_to", txAt)))
}

// validClause selects versions true at validAt.
func validClause(validAt string) expr.Expr {
	return expr.And(expr.Or(expr.IsNull("valid_from"), expr.Le("valid_from", validAt)),
		expr.Or(expr.IsNull("valid_to"), expr.Gt("valid_to", validAt)))
}

// versions reads the version log, by default in the order it was written: a thing's slices written at one time go by
// their valid time.
func (s *Store) versions(ctx context.Context, where expr.Expr, order []expr.Order, limit int) ([]Row, error) {
	if len(order) == 0 {
		order = []expr.Order{expr.Asc("tx_from"), expr.Asc("valid_from"), expr.Asc("vid")}
	}
	return s.liveRows(ctx, Versions, Query{Where: where, Order: order, Limit: limit})
}

// Snapshot returns the versions of a kind believed at txAt and, when validFilter and validAt are set, true then.
func (s *Store) Snapshot(ctx context.Context, kind, validAt, txAt string, validFilter bool) ([]Row, error) {
	return s.snapshotOf(ctx, kind, bitemporal.Point{ValidAt: validAt, TxAt: txAt}, validFilter, nil)
}

// snapshotOf is Snapshot for the versions that a filter selects, nil for all.
func (s *Store) snapshotOf(ctx context.Context, kind string, p bitemporal.Point, validFilter bool,
	only expr.Expr) ([]Row, error) {
	w := expr.And(expr.Eq("kind", kind), txClause(p.TxAt), only)
	if p.ValidAt != "" && validFilter {
		w = expr.And(w, validClause(p.ValidAt))
	}
	return s.versions(ctx, w, []expr.Order{expr.Asc("id"), expr.Asc("tx_from"), expr.Asc("valid_from"),
		expr.Asc("vid")}, 0)
}

// ExplainSnapshot shows, for people to read, the statement behind Snapshot.
func (s *Store) ExplainSnapshot(kind, validAt, txAt string) string {
	return s.db.Explain(s.scope, Versions.Spec(), Query{Where: expr.And(expr.Eq("kind", kind), txClause(txAt),
		validClause(validAt)), Order: []expr.Order{expr.Asc("id"), expr.Asc("tx_from")}})
}

// VersionAt returns the version of one thing believed at txAt, or nil. Of several valid-time slices it is the one that
// holds now, else the latest.
func (s *Store) VersionAt(ctx context.Context, kind, id, txAt string) (Row, error) {
	rows, err := s.versions(ctx, expr.And(expr.Eq("kind", kind), expr.Eq("id", id), txClause(txAt)), nil, 0)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return currentSlices(rows)[0], nil
}

// VersionsOf returns every version of one thing, oldest belief first.
func (s *Store) VersionsOf(ctx context.Context, kind, id string) ([]Row, error) {
	return s.versions(ctx, expr.And(expr.Eq("kind", kind), expr.Eq("id", id)), nil, 0)
}

// History returns every version of one thing with the fields that changed at each step under "changed".
func (s *Store) History(ctx context.Context, kind, id string) ([]Row, error) {
	out, err := s.VersionsOf(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	var prev Row
	for _, v := range out {
		var before map[string]any
		if prev != nil {
			before = Map(prev, "data")
		}
		ch := changedFields(before, Map(v, "data"))
		moved := prev != nil && (Str(prev, "valid_from") != Str(v, "valid_from") ||
			Str(prev, "valid_to") != Str(v, "valid_to"))
		if moved {
			ch["valid"] = bitemporal.Change{From: []any{prev["valid_from"], prev["valid_to"]},
				To: []any{v["valid_from"], v["valid_to"]}}
		}
		v["changed"] = ch
		prev = v
	}
	return out, nil
}

// Window bounds a range scan, empty bounds do not restrict. Where is a further filter on the versions.
type Window struct {
	Kind      string
	ValidFrom string
	ValidTo   string
	TxFrom    string
	TxTo      string
	Where     expr.Expr
	After     Mark
	Limit     int
}

// Mark is a place in the version log in the order of (tx_from, vid), the order Range and Learned return. An atomic
// action gives many versions one tx_from, so a transaction time alone is no place to go on from: a reader that pages by
// it skips the rest of the action or reads it twice. Page with the mark of the last row of a page. The empty mark is
// the start.
type Mark struct {
	TxFrom string
	VID    string
}

// MarkOf is the place of a version.
func MarkOf(v Row) Mark {
	return Mark{TxFrom: Str(v, "tx_from"), VID: Str(v, "vid")}
}

// clause selects the versions after the mark, nil for the empty one.
func (m Mark) clause() expr.Expr {
	if m.TxFrom == "" {
		return nil
	}
	return expr.And(expr.Ge("tx_from", m.TxFrom), expr.Or(expr.Gt("tx_from", m.TxFrom), expr.Gt("vid", m.VID)))
}

// Range returns versions whose valid interval overlaps [ValidFrom, ValidTo) and whose belief interval overlaps
// [TxFrom, TxTo), in the order of their Mark. A caller that wants more than Limit asks again with After set to the
// mark of the last row.
func (s *Store) Range(ctx context.Context, w Window) ([]Row, error) {
	parts := []expr.Expr{w.After.clause(), w.Where}
	if w.Kind != "" {
		parts = append(parts, expr.Eq("kind", w.Kind))
	}
	if w.ValidTo != "" {
		parts = append(parts, expr.Or(expr.IsNull("valid_from"), expr.Lt("valid_from", w.ValidTo)))
	}
	if w.ValidFrom != "" {
		parts = append(parts, expr.Or(expr.IsNull("valid_to"), expr.Gt("valid_to", w.ValidFrom)))
	}
	if w.TxTo != "" {
		parts = append(parts, expr.Lt("tx_from", w.TxTo))
	}
	if w.TxFrom != "" {
		parts = append(parts, expr.Or(expr.IsNull("tx_to"), expr.Gt("tx_to", w.TxFrom)))
	}
	order := []expr.Order{expr.Asc("tx_from"), expr.Asc("vid")}
	return s.versions(ctx, expr.And(parts...), order, basic.LimitOr(w.Limit, 5000))
}

// Learned returns the versions that began in a window of transaction time: what was discovered or corrected. It returns
// at most limit of them (2000 when not positive), in the order of their Mark. LearnedAfter reads the next page.
func (s *Store) Learned(ctx context.Context, kind, txFrom, txTo string, limit int) ([]Row, error) {
	return s.LearnedAfter(ctx, Mark{}, kind, txFrom, txTo, limit)
}

// LearnedAfter is Learned for the versions after a mark.
func (s *Store) LearnedAfter(ctx context.Context, after Mark, kind, txFrom, txTo string, limit int) ([]Row, error) {
	parts := []expr.Expr{after.clause()}
	if kind != "" {
		parts = append(parts, expr.Eq("kind", kind))
	}
	if txFrom != "" {
		parts = append(parts, expr.Ge("tx_from", txFrom))
	}
	if txTo != "" {
		parts = append(parts, expr.Lt("tx_from", txTo))
	}
	return s.versions(ctx, expr.And(parts...), []expr.Order{expr.Asc("tx_from"), expr.Asc("vid")},
		basic.LimitOr(limit, 2000))
}

// Diff is what differs between two points: things added, removed and changed (with the changed fields).
type Diff struct {
	Added   []Row `json:"added"`
	Removed []Row `json:"removed"`
	Changed []Row `json:"changed"`
}

// DiffPoints compares the snapshots of a kind at two points, thing by thing: a thing appears at most once, whatever its
// number of valid-time slices, and not at all when both points hold the same versions of it.
func (s *Store) DiffPoints(ctx context.Context, kind string, a, b bitemporal.Point, validFilter bool) (Diff, error) {
	sa, err := s.Snapshot(ctx, kind, a.ValidAt, a.TxAt, validFilter && a.ValidAt != "")
	if err != nil {
		return Diff{}, err
	}
	sb, err := s.Snapshot(ctx, kind, b.ValidAt, b.TxAt, validFilter && b.ValidAt != "")
	if err != nil {
		return Diff{}, err
	}
	ida, was := byID(sa)
	idb, is := byID(sb)
	out := Diff{Added: []Row{}, Removed: []Row{}, Changed: []Row{}}
	for _, id := range idb {
		if was[id] == nil {
			out.Added = append(out.Added, currentSlices(is[id])[0])
		} else if ch := changeOfThing(was[id], is[id]); ch != nil {
			out.Changed = append(out.Changed, ch)
		}
	}
	for _, id := range ida {
		if is[id] == nil {
			out.Removed = append(out.Removed, currentSlices(was[id])[0])
		}
	}
	return out, nil
}

// byID groups versions by thing, and lists the things in the order they come.
func byID(vs []Row) ([]string, map[string][]Row) {
	var ids []string
	out := map[string][]Row{}
	for _, v := range vs {
		id := Str(v, "id")
		if out[id] == nil {
			ids = append(ids, id)
		}
		out[id] = append(out[id], v)
	}
	return ids, out
}

// changeOfThing describes how a thing moved between two sets of slices, or nil when it did not. It compares the slices
// that hold now, or when those are the same version, the latest ones that only one side has.
func changeOfThing(was, is []Row) Row {
	a, b := currentSlices(was)[0], currentSlices(is)[0]
	if Str(a, "vid") == Str(b, "vid") {
		gone, came := without(was, is), without(is, was)
		if len(gone) == 0 && len(came) == 0 {
			return nil
		}
		if len(gone) > 0 {
			a = gone[len(gone)-1]
		}
		if len(came) > 0 {
			b = came[len(came)-1]
		}
	}
	return changeOf(a, b)
}

// without lists the versions of vs that are not among others.
func without(vs, others []Row) []Row {
	have := map[string]bool{}
	for _, o := range others {
		have[Str(o, "vid")] = true
	}
	var out []Row
	for _, v := range vs {
		if !have[Str(v, "vid")] {
			out = append(out, v)
		}
	}
	return out
}

// changeOf describes how a thing moved between two versions, or nil when nothing differs.
func changeOf(a, b Row) Row {
	ch := changedFields(Map(a, "data"), Map(b, "data"))
	if Str(a, "valid_from") != Str(b, "valid_from") || Str(a, "valid_to") != Str(b, "valid_to") {
		ch["valid"] = bitemporal.Change{From: []any{a["valid_from"], a["valid_to"]},
			To: []any{b["valid_from"], b["valid_to"]}}
	}
	if len(ch) == 0 {
		return nil
	}
	return Row{"id": b["id"], "from_vid": a["vid"], "to_vid": b["vid"], "fields": ch, "data": b["data"],
		"author_kind": b["author_kind"], "author": b["author"], "reason": b["reason"]}
}

// changedFields lists the fields whose values differ between two states, in field order.
func changedFields(a, b map[string]any) map[string]any {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	out := map[string]any{}
	for _, k := range basic.SortedKeys(keys) {
		if !reflect.DeepEqual(a[k], b[k]) {
			out[k] = bitemporal.Change{From: a[k], To: b[k]}
		}
	}
	return out
}

// Invariants are the structural rules of the model, each with the violations found (empty means it holds):
// well_formed (from before to on both axes), tx_chain (two versions of one thing believed at the same time
// never overlap in valid time) and projection (the live tables equal the open versions). The first two need the times
// of the versions only, so the states of the closed ones, most of the log, are not read.
func (s *Store) Invariants(ctx context.Context, tables ...*Table) (map[string][]string, error) {
	bad := map[string][]string{"well_formed": {}, "tx_chain": {}, "projection": {}}
	rows, err := s.liveRows(ctx, Versions, Query{Cols: []string{"vid", "kind", "id", "tx_from", "tx_to", "valid_from",
		"valid_to"}, Order: []expr.Order{expr.Asc("kind"), expr.Asc("id"), expr.Asc("tx_from")}})
	if err != nil {
		return nil, err
	}
	checkChains(rows, bad)
	for _, t := range tables {
		if err := s.checkProjection(ctx, t, bad); err != nil {
			return nil, err
		}
	}
	return bad, nil
}

// checkChains finds malformed intervals and overlapping beliefs.
func checkChains(rows []Row, bad map[string][]string) {
	live := map[[2]string][]Row{}
	for _, r := range rows {
		vid := Str(r, "vid")
		if to := Str(r, "tx_to"); to != "" && Str(r, "tx_from") > to {
			bad["well_formed"] = append(bad["well_formed"], fmt.Sprintf("%s: tx %s > %s", vid, Str(r, "tx_from"), to))
		}
		if f, t := Str(r, "valid_from"), Str(r, "valid_to"); f != "" && t != "" && f > t {
			bad["well_formed"] = append(bad["well_formed"], fmt.Sprintf("%s: valid %s > %s", vid, f, t))
		}
		k := [2]string{Str(r, "kind"), Str(r, "id")}
		var mine []Row
		for _, x := range live[k] {
			if Str(x, "tx_to") == "" || Str(x, "tx_to") > Str(r, "tx_from") {
				mine = append(mine, x)
			}
		}
		for _, x := range mine {
			if bitemporal.Overlaps(Str(x, "valid_from"), Str(x, "valid_to"), Str(r, "valid_from"), Str(r, "valid_to")) {
				bad["tx_chain"] = append(bad["tx_chain"], fmt.Sprintf("%v: %s and %s are both believed at %s for "+
					"overlapping valid time", k, Str(x, "vid"), vid, Str(r, "tx_from")))
			}
		}
		live[k] = append(mine, r)
	}
}

// checkProjection compares a live table with the open versions of its kind.
func (s *Store) checkProjection(ctx context.Context, t *Table, bad map[string][]string) error {
	vs, err := s.Snapshot(ctx, t.Name, "", "", false)
	if err != nil {
		return err
	}
	sort.SliceStable(vs, func(i, j int) bool {
		return bitemporal.Lo(Str(vs[i], "valid_from")) < bitemporal.Lo(Str(vs[j], "valid_from"))
	})
	cur := map[string]map[string]any{}
	for _, v := range vs {
		cur[Str(v, "id")] = Map(v, "data")
	}
	live, err := s.liveRows(ctx, t, Query{})
	if err != nil {
		return err
	}
	base := map[string]map[string]any{}
	for _, r := range live {
		base[toString(r[t.KeyCol()])] = clean(t, r, nil)
	}
	ids := map[string]bool{}
	for k := range cur {
		ids[k] = true
	}
	for k := range base {
		ids[k] = true
	}
	for _, id := range basic.SortedKeys(ids) {
		if !agree(cur[id], base[id]) {
			bad["projection"] = append(bad["projection"], t.Name+"/"+id)
		}
	}
	return nil
}

// agree tells whether a version says what the live row says. A version from before a column was added has no value for
// it, which counts as null, and one from before a column was dropped may still have it.
func agree(version, live map[string]any) bool {
	if version == nil || live == nil {
		return false
	}
	for col, v := range live {
		if !reflect.DeepEqual(version[col], v) {
			return false
		}
	}
	return true
}

// WhileRun makes a run valid for as long as it ran, by its columns started_at and finished_at.
func WhileRun(_ context.Context, _ *Store, r Row, tx string) (from, to string) {
	return cmp.Or(Str(r, "started_at"), tx), Str(r, "finished_at")
}

// Appending versions. A plain change is a correction: the open version is closed at the transaction time and the
// new state takes over its valid interval. With an effective day the change happened in the world: the open
// version is replaced by two, the old state up to that day and the new state from it, both believed from now on.
// A thing can therefore have several open versions, whose valid intervals never overlap.

// Item is one change to append: the id of a thing, its new state (nil for a removal) and its valid interval. An
// interval nobody stated (noStart, noEnd) is the one the thing has already.
type Item struct {
	ID        string
	Data      map[string]any
	ValidFrom string
	ValidTo   string
	noStart   bool
	noEnd     bool
}

// over fills in the interval that nobody stated from the open version the change applies to, if there is one.
func (it Item) over(o Row) Item {
	if o != nil && it.noStart {
		it.ValidFrom = Str(o, "valid_from")
	}
	if o != nil && it.noEnd {
		it.ValidTo = Str(o, "valid_to")
	}
	return it
}

// clean is the state of a row as a version stores it: dropped columns left out, hashed columns replaced by the
// hash of their text (the text goes to blobs), and every value rounded through JSON.
func clean(t *Table, r Row, blobs map[string]string) map[string]any {
	d := map[string]any{}
	for k, v := range r {
		if k == "tenant" || k == "namespace" || slices.Contains(t.Dropped, k) {
			continue
		}
		d[k] = v
	}
	for _, col := range t.Hashed {
		v, ok := d[col].(string)
		delete(d, col)
		if !ok {
			d[col+"_sha"] = nil
			continue
		}
		sum := sha256.Sum256([]byte(v))
		h := hex.EncodeToString(sum[:])
		d[col+"_sha"] = h
		if blobs != nil {
			blobs[h] = v
		}
	}
	m, _ := Normalize(d).(map[string]any)
	return m
}

// record appends versions for rows written to a table and for keys removed from it. fresh skips the lookup of open
// versions, for things that are new.
func (s *Store) record(ctx context.Context, tx db.Tx, t *Table, after []Row, gone []string, fresh bool,
	effective string) error {
	ids := append(make([]string, 0, len(after)+len(gone)), gone...)
	for _, r := range after {
		ids = append(ids, toString(r[t.KeyCol()]))
	}
	opens := map[string][]Row{}
	if !fresh {
		var err error
		if opens, err = s.openVersions(ctx, tx, t.Name, ids); err != nil {
			return err
		}
	}
	at, err := s.tick(ctx, tx, t.Name, ids)
	if err != nil {
		return err
	}
	text := map[string]string{}
	items := make([]Item, 0, len(after)+len(gone))
	for _, r := range after {
		from, to := s.validOf(ctx, t, r, at)
		noStart := from == at && !t.Has("valid_from")
		items = append(items, Item{ID: toString(r[t.KeyCol()]), Data: clean(t, r, text), ValidFrom: from, ValidTo: to,
			noStart: noStart, noEnd: noStart && t.ValidOf == nil})
	}
	for _, g := range gone {
		items = append(items, Item{ID: g})
	}
	if err := s.saveBlobs(ctx, tx, text); err != nil {
		return err
	}
	return s.emit(ctx, tx, t.Name, items, opens, at, effective)
}

// validOf is the valid interval of a row: its own valid_from and valid_to, the table's rule, or from the moment
// it was made.
func (s *Store) validOf(ctx context.Context, t *Table, r Row, tx string) (string, string) {
	if t.Has("valid_from") {
		return Str(r, "valid_from"), Str(r, "valid_to")
	}
	if t.ValidOf != nil {
		return t.ValidOf(ctx, s, r, tx)
	}
	for _, k := range []string{"at", "created_at"} {
		if v := Str(r, k); v != "" {
			return v, ""
		}
	}
	return tx, ""
}

// saveBlobs stores text by its hash, once.
func (s *Store) saveBlobs(ctx context.Context, tx db.Tx, text map[string]string) error {
	rows := make([]Row, 0, len(text))
	for _, h := range basic.SortedKeys(text) {
		rows = append(rows, Row{"sha": h, "text": text[h]})
	}
	_, err := tx.InsertNew(ctx, Blobs.Spec(), Blobs.names(), rows)
	return err
}

// Emit appends versions of one kind of thing at transaction time txAt (a new tick when empty), for things that have
// no table of their own. A time other than TxOf is outside the promise of Settled, as Backdated is.
func (s *Store) Emit(ctx context.Context, kind string, items []Item, txAt, effective string) error {
	if len(items) == 0 {
		return nil
	}
	return s.writing(ctx, func(ctx context.Context, tx db.Tx) error {
		ids := make([]string, len(items))
		for i, it := range items {
			ids[i] = it.ID
		}
		opens, err := s.openVersions(ctx, tx, kind, ids)
		if err != nil {
			return err
		}
		at, err := s.tick(ctx, tx, kind, ids)
		if err != nil {
			return err
		}
		if txAt != "" && txAt != at && !s.gave(ctx, txAt) {
			s.given(ctx, txAt)
			at = txAt
		}
		return s.emit(ctx, tx, kind, items, opens, at, effective)
	})
}

// emit appends versions in a transaction, in place of the open ones.
func (s *Store) emit(ctx context.Context, tx db.Tx, kind string, items []Item, opens map[string][]Row,
	txAt, effective string) error {
	s.noteChanges(ctx, kind, items, opens)
	e := emitter{s: s, kind: kind, tx: txAt, actor: actorOf(ctx), effective: effective, at: effective}
	if e.at == "" {
		e.at = bitemporal.Today()
	}
	for _, it := range items {
		added, closed := len(e.add), len(e.close)
		if err := e.item(ctx, tx, it, opens[it.ID]); err != nil {
			return err
		}
		if len(e.add) > added || len(e.close) > closed || same(opens[it.ID], e.tx) {
			e.keep(ctx, it, opens[it.ID], e.add[added:])
		}
	}
	return e.flush(ctx, tx)
}

// same tells whether a version of a thing began at a time, so that a write at that time changes it in place.
func same(mine []Row, tx string) bool {
	return slices.ContainsFunc(mine, func(o Row) bool { return Str(o, "tx_from") == tx })
}

// openVersions returns the open versions of the things being changed.
func (s *Store) openVersions(ctx context.Context, tx db.Tx, kind string, ids []string) (map[string][]Row, error) {
	out := map[string][]Row{}
	for start := 0; start < len(ids); start += 400 {
		w := expr.And(expr.Eq("kind", kind), expr.In("id", ids[start:min(len(ids), start+400)]...),
			expr.IsNull("tx_to"))
		got, err := tx.Select(ctx, Versions.Spec(), Query{Where: w})
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			out[Str(r, "id")] = append(out[Str(r, "id")], r)
		}
	}
	return out, nil
}

type emitter struct {
	s         *Store
	kind      string
	tx        string
	at        string
	effective string
	actor     *Actor
	close     []string
	add       []Row
}

// item decides what one change does to the open versions of its thing.
func (e *emitter) item(ctx context.Context, tx db.Tx, it Item, mine []Row) error {
	if it.Data == nil {
		for _, o := range mine {
			e.close = append(e.close, Str(o, "vid"))
		}
		return nil
	}
	o := pickOpen(mine, e.at)
	it = it.over(o)
	if o == nil {
		e.newVersion(ctx, it.ID, it.Data, it.ValidFrom, it.ValidTo, nil)
		return nil
	}
	if reflect.DeepEqual(Map(o, "data"), it.Data) &&
		(e.effective != "" || (Str(o, "valid_from") == it.ValidFrom && Str(o, "valid_to") == it.ValidTo)) {
		return nil
	}
	if e.effective != "" && bitemporal.Lo(Str(o, "valid_from")) < e.effective &&
		e.effective < bitemporal.Hi(Str(o, "valid_to")) {
		e.split(ctx, it, o)
		return nil
	}
	if Str(o, "tx_from") == e.tx {
		_, err := tx.Set(ctx, Versions.Spec(), expr.Eq("vid", Str(o, "vid")), Row{"data": it.Data,
			"valid_from": basic.NilIfBlank(it.ValidFrom), "valid_to": basic.NilIfBlank(it.ValidTo)})
		o["data"], o["valid_from"], o["valid_to"] = it.Data, basic.NilIfBlank(it.ValidFrom),
			basic.NilIfBlank(it.ValidTo)
		return err
	}
	e.close = append(e.close, Str(o, "vid"))
	e.newVersion(ctx, it.ID, it.Data, it.ValidFrom, it.ValidTo, o)
	return nil
}

// split replaces an open version by the old state up to the effective day and the new state from it.
func (e *emitter) split(ctx context.Context, it Item, o Row) {
	e.close = append(e.close, Str(o, "vid"))
	old := map[string]any{}
	maps.Copy(old, Map(o, "data"))
	if _, ok := old["valid_to"]; ok {
		old["valid_to"] = e.effective
	}
	e.newVersion(ctx, it.ID, old, Str(o, "valid_from"), e.effective, o)
	e.newVersion(ctx, it.ID, it.Data, e.effective, Str(o, "valid_to"), o)
}

// pickOpen chooses the open version a change applies to: the one valid at the moment, else the latest.
func pickOpen(mine []Row, at string) Row {
	for _, x := range mine {
		if bitemporal.Contains(Str(x, "valid_from"), Str(x, "valid_to"), at) {
			return x
		}
	}
	if len(mine) == 0 {
		return nil
	}
	sorted := append([]Row(nil), mine...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return bitemporal.Lo(Str(sorted[i], "valid_from")) < bitemporal.Lo(Str(sorted[j], "valid_from"))
	})
	return sorted[len(sorted)-1]
}

// newVersion queues a version to insert.
func (e *emitter) newVersion(ctx context.Context, id string, data map[string]any, from, to string, prev Row) {
	kind, author, reason := "system", "pipeline", ""
	if v, ok := data["origin"].(string); ok && v != "" {
		kind = v
	}
	if e.actor != nil {
		kind, author, reason = cmp.Or(e.actor.Kind, kind), cmp.Or(e.actor.Author, author), e.actor.Reason
	}
	if len(reason) > 200 {
		reason = strings.ToValidUTF8(reason[:200], "")
	}
	r := Row{"vid": textutil.NewIDIn(ctx, "v"), "kind": e.kind, "id": id, "valid_from": basic.NilIfBlank(from),
		"valid_to": basic.NilIfBlank(to), "tx_from": e.tx, "tx_to": nil, "data": data, "author_kind": kind,
		"author": author,
		"reason": basic.NilIfBlank(reason), "prev_vid": nil}
	if prev != nil {
		r["prev_vid"] = prev["vid"]
	}
	e.add = append(e.add, r)
}

// flush closes the replaced versions and inserts the new ones.
func (e *emitter) flush(ctx context.Context, tx db.Tx) error {
	for start := 0; start < len(e.close); start += 400 {
		_, err := tx.Set(ctx, Versions.Spec(), expr.In("vid", e.close[start:min(len(e.close), start+400)]...),
			Row{"tx_to": e.tx})
		if err != nil {
			return err
		}
	}
	if len(e.add) == 0 {
		return nil
	}
	n, err := tx.InsertNew(ctx, Versions.Spec(), Versions.names(), e.add)
	if err == nil && n != len(e.add) {
		err = db.ErrDuplicate
	}
	return err
}

// toString formats a key value.
func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	}
	return expr.Format(v)
}

// Redact rewrites the state kept in the versions a filter keeps, for erasing words that must not stay. redact gets a
// version's kind and state and returns the new state and the hashes of stored text to delete with it. The versions
// themselves stay, so counts and intervals still add up. It cannot be undone. Redacted changes with it, which tells
// every process that what it keeps of the past may hold erased words.
func (s *Store) Redact(ctx context.Context, where expr.Expr, redact func(kind string, data map[string]any) (
	map[string]any, []string)) (int, error) {
	n := 0
	err := s.writing(ctx, func(ctx context.Context, tx db.Tx) error {
		vs, err := tx.Select(ctx, Versions.Spec(), Query{Where: where, Cols: []string{"vid", "kind", "data"}})
		if err != nil {
			return err
		}
		for _, v := range vs {
			data, shas := redact(Str(v, "kind"), Map(v, "data"))
			if len(shas) > 0 {
				if _, err := tx.Delete(ctx, Blobs.Spec(), expr.In("sha", shas...)); err != nil {
					return err
				}
			}
			if _, err := tx.Set(ctx, Versions.Spec(), expr.Eq("vid", Str(v, "vid")), Row{"data": data}); err != nil {
				return err
			}
			n++
		}
		if n == 0 {
			return nil
		}
		s.changesPast(ctx)
		return s.KVSet(ctx, redactedKey, Now())
	})
	return n, err
}

// redactedKey is where the time of the last Redact is kept.
const redactedKey = "store.redacted"

// Redacted says when words were last erased from the scope's log, by any process, and is empty when none ever were.
// Whoever keeps something made of the past drops it when this changes.
func (s *Store) Redacted(ctx context.Context) (string, error) {
	rows, err := s.liveRows(ctx, KV, Query{Where: expr.Eq("key", redactedKey)})
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return Str(rows[0], "value"), nil
}

// Watching writes. A domain can look at everything one transaction changed right before it commits, in the same
// transaction, so what it writes about the change is there if and only if the change is.

// Changed is one thing a transaction changed: its state before the first write and after the last. Old is nil for a
// thing that is new, New for one that was deleted.
type Changed struct {
	Kind string
	ID   string
	Old  map[string]any
	New  map[string]any
}

// Watcher sees what a transaction changed, before it commits. The context carries the transaction. When it returns a
// function, that is called once the transaction has committed.
type Watcher func(ctx context.Context, s *Store, changed []Changed) (committed func(ctx context.Context), err error)

// Watch makes w see every write of versioned rows through the stores that share this one's Open, in every scope. Call
// it before the store is used.
func (s *Store) Watch(w Watcher) {
	s.shared.watch = w
}

// changedKey finds the list of changes that the transaction of a context made in one scope.
type changedKey struct {
	s     *shared
	scope scope.Scope
}

// changes are the things a transaction changed so far.
type changes struct {
	list []Changed
	at   map[[2]string]int
}

// note records the writes of one call.
func (c *changes) note(kind string, items []Item, opens map[string][]Row) {
	for _, it := range items {
		key := [2]string{kind, it.ID}
		if i, ok := c.at[key]; ok {
			c.list[i].New = it.Data
			continue
		}
		x := Changed{Kind: kind, ID: it.ID, New: it.Data}
		if o := opens[it.ID]; len(o) > 0 {
			x.Old = Map(o[len(o)-1], "data")
		}
		c.at[key] = len(c.list)
		c.list = append(c.list, x)
	}
}

// watched runs a transaction and shows the watcher what it changed.
func (s *Store) watched(ctx context.Context, fn func(ctx context.Context, tx db.Tx) error) error {
	var committed func(ctx context.Context)
	err := s.begin(ctx, func(ctx context.Context, tx db.Tx) error {
		c := &changes{at: map[[2]string]int{}}
		ctx = context.WithValue(ctx, changedKey{s.shared, s.scope}, c)
		if err := fn(ctx, tx); err != nil || len(c.list) == 0 {
			return err
		}
		var err error
		committed, err = s.shared.watch(ctx, s, c.list)
		return err
	})
	if err == nil && committed != nil {
		committed(ctx)
	}
	return err
}

// noteChanges records writes for the watcher, when there is one.
func (s *Store) noteChanges(ctx context.Context, kind string, items []Item, opens map[string][]Row) {
	if c, ok := ctx.Value(changedKey{s.shared, s.scope}).(*changes); ok {
		c.note(kind, items, opens)
	}
}

// Writes. Each one changes the live table and appends versions in the same database transaction.

// Insert writes one row and returns its key. A missing id and created_at are filled in.
func (s *Store) Insert(ctx context.Context, t *Table, r Row) (string, error) {
	if err := s.InsertMany(ctx, t, []Row{r}); err != nil {
		return "", err
	}
	return fmt.Sprint(r[t.KeyCol()]), nil
}

// InsertMany writes rows, filling in ids and created_at, and versions them as new things.
func (s *Store) InsertMany(ctx context.Context, t *Table, rows []Row) error {
	if len(rows) == 0 {
		return nil
	}
	if err := writable(ctx); err != nil {
		return err
	}
	cols := s.fillNew(ctx, t, rows)
	return s.txFor(t)(ctx, func(ctx context.Context, tx db.Tx) error {
		stored, err := tx.Insert(ctx, t.Spec(), cols, rows)
		if err != nil {
			return err
		}
		if t.Serial {
			for i := range rows {
				rows[i][t.KeyCol()] = stored[i][t.KeyCol()]
			}
		}
		if !t.Versioned() {
			return nil
		}
		return s.record(ctx, tx, t, stored, nil, true, "")
	})
}

// txFor is the transaction a write to a table needs: under the write lock when it appends versions, or rows that are
// followed by their serial key, so that inside Settled no lower key is still to come.
func (s *Store) txFor(t *Table) func(context.Context, func(context.Context, db.Tx) error) error {
	if t.Versioned() || t.Serial {
		return s.writing
	}
	return s.tx
}

// fillNew gives rows an id, created_at and the table's defaults where they are missing, and returns the union of
// their columns.
func (s *Store) fillNew(ctx context.Context, t *Table, rows []Row) []string {
	seen := map[string]bool{}
	for _, r := range rows {
		if t.Has("id") && !t.Serial && r["id"] == nil {
			r["id"] = textutil.NewIDIn(ctx, t.prefix())
		}
		if t.Has("created_at") && r["created_at"] == nil {
			r["created_at"] = NowOf(ctx)
		}
		for k, v := range t.Defaults {
			if _, ok := r[k]; !ok {
				r[k] = v
			}
		}
		for k := range r {
			if k != "tenant" && k != "namespace" && t.Has(k) {
				seen[k] = true
			}
		}
	}
	return basic.SortedKeys(seen)
}

// Update changes the matching rows and returns how many changed. Nothing is lost: the earlier state stays in the
// version log. A non-empty effective day says the change happened in the world on that day (history then shows
// the old state until it and the new state from it), as opposed to correcting what was wrong.
func (s *Store) Update(ctx context.Context, t *Table, where expr.Expr, effective string, vals Row) (int, error) {
	if err := writable(ctx); err != nil {
		return 0, err
	}
	effective, err := s.effectiveDay(t, effective, vals)
	if err != nil {
		return 0, err
	}
	n := 0
	err = s.txFor(t)(ctx, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Update(ctx, t.Spec(), where, vals)
		if err != nil {
			return err
		}
		n = len(rows)
		if !t.Versioned() || n == 0 {
			return nil
		}
		return s.record(ctx, tx, t, rows, nil, false, effective)
	})
	return n, err
}

// effectiveDay normalises an effective date, refuses one in the future and sets valid_from from it.
func (s *Store) effectiveDay(t *Table, effective string, vals Row) (string, error) {
	if effective == "" {
		return "", nil
	}
	e, err := bitemporal.NormTime(effective)
	if err != nil {
		return "", err
	}
	if e > bitemporal.Today() {
		return "", fmt.Errorf("an effective date in the future is not supported for rows, state it as a fact " +
			"with valid_from")
	}
	if _, ok := vals["valid_from"]; t.Has("valid_from") && !ok {
		vals["valid_from"] = e
	}
	return e, nil
}

// Delete removes the matching rows from current belief, their versions stay, closed on the transaction axis.
func (s *Store) Delete(ctx context.Context, t *Table, where expr.Expr) (int, error) {
	if err := writable(ctx); err != nil {
		return 0, err
	}
	n := 0
	err := s.txFor(t)(ctx, func(ctx context.Context, tx db.Tx) error {
		ids, err := tx.Delete(ctx, t.Spec(), where)
		if err != nil {
			return err
		}
		n = len(ids)
		if !t.Versioned() || n == 0 {
			return nil
		}
		return s.record(ctx, tx, t, nil, ids, false, "")
	})
	return n, err
}

// KVGet reads a value of the key-value table, def when it is missing.
func (s *Store) KVGet(ctx context.Context, key string, def any) (any, error) {
	rows, err := s.Rows(ctx, s.tables[KV.Name], Query{Where: expr.Eq("key", key)})
	if err != nil || len(rows) == 0 {
		return def, err
	}
	return rows[0]["value"], nil
}

// KVSet writes a value of the key-value table. Two first writes of one key can run at once: the one that finds the key
// taken after all changes it.
func (s *Store) KVSet(ctx context.Context, key string, value any) error {
	if err := writable(ctx); err != nil {
		return err
	}
	kv := s.tables[KV.Name]
	return s.writing(ctx, func(ctx context.Context, tx db.Tx) error {
		set := func() (int, error) { return s.Update(ctx, kv, expr.Eq("key", key), "", Row{"value": value}) }
		if n, err := set(); err != nil || n > 0 {
			return err
		}
		row := Row{"key": key, "value": value}
		n, err := tx.InsertNew(ctx, kv.Spec(), kv.names(), []Row{row})
		if err != nil {
			return err
		}
		if n == 0 {
			_, err = set()
			return err
		}
		if !kv.Versioned() {
			return nil
		}
		return s.record(ctx, tx, kv, []Row{row}, nil, true, "")
	})
}
