// Snapshots: the rows of a table as they were at a point of the plane, rebuilt from the version log and kept in
// memory. A point well in the past never changes, so its snapshot is kept under the point alone. The latest belief, a
// recent time and a future one move with every write, so their snapshots are kept under what the log holds as well, and
// all of them under the last time that words were erased, by whichever process.
// Tables without versions are never kept: nothing in the log tells that they changed.

package store

import (
	"container/list"
	"context"
	"sort"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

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
