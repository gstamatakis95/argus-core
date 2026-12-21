// Snapshots: the rows of a table as they were at a point of the plane, rebuilt from the version log and kept in
// memory. A point in the past never changes, so its snapshot is kept; "now" on the transaction axis moves with
// every write, so such a snapshot is keyed by the newest transaction time too.

package store

import (
	"container/list"
	"context"
	"sort"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

type snapKey struct {
	scope   scope.Scope
	validAt string
	txAt    string
	lastUS  int64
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

// snapshot returns every row of a table as it was at a point.
func (s *Store) snapshot(ctx context.Context, p bitemporal.Point, t *Table) ([]Row, error) {
	k := snapKey{scope: s.scope, validAt: p.ValidAt, txAt: p.TxAt}
	if p.TxAt == "" {
		s.shared.mu.Lock()
		k.lastUS = s.shared.lastUS[s.scope]
		s.shared.mu.Unlock()
	}
	e := s.shared.snaps.entry(k)
	if rows, ok := s.shared.snaps.get(e, t.Name); ok {
		return rows, nil
	}
	rows, err := s.loadSnapshot(ctx, p, t)
	if err != nil {
		return nil, err
	}
	s.shared.snaps.put(e, t.Name, rows)
	return rows, nil
}

// loadSnapshot rebuilds a table at a point from the version log.
func (s *Store) loadSnapshot(ctx context.Context, p bitemporal.Point, t *Table) ([]Row, error) {
	if !t.Versioned() {
		var w expr.Expr
		if p.TxAt != "" && t.Has("created_at") {
			w = expr.Le("created_at", p.TxAt)
		}
		return s.liveRows(ctx, t, Query{Where: w})
	}
	world := t.World && p.ValidAt != ""
	vs, err := s.Snapshot(ctx, t.Name, p.ValidAt, p.TxAt, world)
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
	text, err := s.blobText(ctx, sortedKeys(want))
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
	err := s.tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for start := 0; start < len(shas); start += 400 {
			rows, err := tx.Query(ctx, "SELECT sha, text FROM blobs WHERE tenant = $1 AND namespace = $2 AND "+
				"sha = ANY($3)", s.scope.Tenant, s.scope.Namespace, shas[start:min(len(shas), start+400)])
			if err != nil {
				return err
			}
			got, err := collect(rows)
			if err != nil {
				return err
			}
			for _, r := range got {
				out[Str(r, "sha")] = Str(r, "text")
			}
		}
		return nil
	})
	return out, err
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
