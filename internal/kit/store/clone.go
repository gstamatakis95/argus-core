// Cloning a scope: another scope's version log up to a moment, the text it names and the rows that follow from it are
// copied into this one, page by page. The clone keeps the ids, both time axes and the authors of the source, so it can
// be asked about any earlier moment just as the source can, and what the source learned after the moment is not in it.
//
// Source and target are read and written in separate transactions, since row-level security confines a transaction to
// one scope. The source may go on changing: the copy ends at the newest time its log held once no write was under way,
// and versions up to then only ever gain a later end, which the copy ignores.

package store

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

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

// Clear deletes every row of the scope, versions included. Nothing of it can be read back.
func (s *Store) Clear(ctx context.Context) error {
	err := s.InTx(ctx, func(ctx context.Context) error {
		return s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
			for _, name := range basic.SortedKeys(s.tables) {
				if _, err := tx.Delete(ctx, s.tables[name].Spec(), nil); err != nil {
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
