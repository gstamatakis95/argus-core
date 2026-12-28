// The row operations over tables in memory.

package mem

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// tx is one transaction. It undoes its writes when it fails. As in Postgres, a write that broke a key leaves it
// broken: every later step fails, and so does the commit.
type tx struct {
	d      *DB
	scope  scope.Scope
	ses    *session
	wrote  bool
	undo   []func()
	broken error
}

// fail marks the transaction broken when a write broke a key, and returns the error.
func (x *tx) fail(err error) error {
	if errors.Is(err, db.ErrDuplicate) {
		x.broken = fmt.Errorf("the transaction failed before: %w", err)
	}
	return err
}

// write takes the write lock, once per transaction.
func (x *tx) write() {
	if !x.wrote {
		x.ses.acquire(x.d.srv)
		x.wrote = true
	}
}

// read runs fn with the rows held still: under the lock the session already has, else under the read lock.
func (x *tx) read(fn func()) {
	x.ses.mu.Lock()
	if x.ses.holders > 0 {
		defer x.ses.mu.Unlock()
		fn()
		return
	}
	x.ses.mu.Unlock()
	x.d.srv.mu.RLock()
	defer x.d.srv.mu.RUnlock()
	fn()
}

// end commits, or undoes the writes newest first, and gives the lock back.
func (x *tx) end(commit bool) {
	if !x.wrote {
		return
	}
	if !commit {
		for _, v := range slices.Backward(x.undo) {
			v()
		}
	}
	x.ses.release(x.d.srv)
}

// put changes one row and remembers how to undo it.
func (x *tx) put(t *table, at int, r db.Row) {
	old := t.rows[at]
	x.undo = append(x.undo, func() { t.put(at, old) })
	t.put(at, r)
}

// Select returns the rows that match a query.
func (x *tx) Select(_ context.Context, t *db.Table, q db.Query) ([]db.Row, error) {
	if x.broken != nil {
		return nil, x.broken
	}
	where, err := db.CanonExpr(t, q.Where)
	if err != nil {
		return nil, err
	}
	tb := x.d.table(x.scope, t)
	var out []db.Row
	x.read(func() {
		at := tb.match(where)
		if len(q.Order) == 0 && q.Limit > 0 && len(at) > q.Limit {
			at = at[:q.Limit]
		}
		for _, i := range at {
			out = append(out, tb.rows[i])
		}
	})
	expr.Sort(out, q.Order)
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	for i, r := range out {
		out[i] = project(t, r, q.Cols)
	}
	return out, nil
}

// project copies the asked columns of a row, the table's own when none are named.
func project(t *db.Table, r db.Row, cols []string) db.Row {
	if len(cols) == 0 {
		cols = t.Names()
		if t.Global {
			cols = append([]string{"tenant", "namespace"}, cols...)
		}
	}
	out := make(db.Row, len(cols))
	for _, c := range cols {
		out[c] = cloneValue(r[c])
	}
	return out
}

// Aggregate computes aggregates per combination of the by columns.
func (x *tx) Aggregate(_ context.Context, t *db.Table, where expr.Expr, by []string, aggs ...db.Agg) ([]db.Group,
	error) {
	if x.broken != nil {
		return nil, x.broken
	}
	where, err := db.CanonExpr(t, where)
	if err != nil {
		return nil, err
	}
	tb := x.d.table(x.scope, t)
	groups := map[string][]db.Row{}
	var order []string
	if len(by) == 0 {
		order = []string{""}
	}
	x.read(func() {
		for _, i := range tb.match(where) {
			r := tb.rows[i]
			parts := make([]string, len(by))
			for j, c := range by {
				parts[j] = fmt.Sprintf("%T:%v", r[c], r[c])
			}
			k := strings.Join(parts, "\x00")
			if _, ok := groups[k]; !ok && len(by) > 0 {
				order = append(order, k)
			}
			groups[k] = append(groups[k], r)
		}
	})
	out := make([]db.Group, len(order))
	for i, k := range order {
		for _, c := range by {
			out[i].Keys = append(out[i].Keys, groups[k][0][c])
		}
		for _, a := range aggs {
			out[i].Aggs = append(out[i].Aggs, db.Aggregate(t, groups[k], a))
		}
	}
	return out, nil
}

// shape makes the stored form of a new row.
func (x *tx) shape(t *db.Table, tb *table, cols []string, r db.Row) (db.Row, error) {
	out := make(db.Row, len(t.Columns)+2)
	out["tenant"], out["namespace"] = x.scope.Tenant, x.scope.Namespace
	for _, c := range t.Columns {
		out[c.Name] = nil
	}
	for _, c := range cols {
		v, err := stored(t.TypeOf(c), r[c])
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", t.Name, c, err)
		}
		out[c] = v
	}
	if t.Serial && out[t.Key] == nil {
		tb.serial++
		out[t.Key] = tb.serial
	}
	if n, ok := out[t.Key].(int64); ok && t.Serial {
		tb.serial = max(tb.serial, n)
	}
	return out, nil
}

// add appends one row, or says what is wrong with it.
func (x *tx) add(t *db.Table, tb *table, cols []string, r db.Row) (db.Row, error) {
	row, err := x.shape(t, tb, cols, r)
	if err != nil {
		return nil, err
	}
	if c := tb.clash(row, -1); c != nil {
		return nil, fmt.Errorf("%w (%s)", db.ErrDuplicate, strings.Join(c, ", "))
	}
	tb.rows = append(tb.rows, nil)
	x.put(tb, len(tb.rows)-1, row)
	return row, nil
}

// Insert writes rows and returns them as stored.
func (x *tx) Insert(_ context.Context, t *db.Table, cols []string, rows []db.Row) ([]db.Row, error) {
	if x.broken != nil {
		return nil, x.broken
	}
	x.write()
	tb := x.d.table(x.scope, t)
	out := make([]db.Row, len(rows))
	for i, r := range rows {
		row, err := x.add(t, tb, cols, r)
		if err != nil {
			return nil, x.fail(fmt.Errorf("insert into %s: %w", t.Name, err))
		}
		out[i] = clone(row)
	}
	return out, nil
}

// InsertNew writes the rows that break no unique set.
func (x *tx) InsertNew(_ context.Context, t *db.Table, cols []string, rows []db.Row) (int, error) {
	if x.broken != nil {
		return 0, x.broken
	}
	x.write()
	tb := x.d.table(x.scope, t)
	n := 0
	for _, r := range rows {
		_, err := x.add(t, tb, cols, r)
		if err == nil {
			n++
		} else if !errors.Is(err, db.ErrDuplicate) {
			return n, fmt.Errorf("insert into %s: %w", t.Name, err)
		}
	}
	return n, nil
}

// change sets values on the matching rows and hands each changed row to fn.
func (x *tx) change(t *db.Table, where expr.Expr, vals db.Row, fn func(db.Row)) (int, error) {
	if x.broken != nil {
		return 0, x.broken
	}
	where, err := db.CanonExpr(t, where)
	if err != nil {
		return 0, err
	}
	set := make(db.Row, len(vals))
	for k, v := range vals {
		if set[k], err = stored(t.TypeOf(k), v); err != nil {
			return 0, fmt.Errorf("update %s.%s: %w", t.Name, k, err)
		}
	}
	x.write()
	tb := x.d.table(x.scope, t)
	at := tb.match(where)
	for _, i := range at {
		row := make(db.Row, len(tb.rows[i]))
		maps.Copy(row, tb.rows[i])
		maps.Copy(row, set)
		if c := tb.clash(row, i); c != nil {
			return 0, x.fail(fmt.Errorf("update %s: %w (%s)", t.Name, db.ErrDuplicate, strings.Join(c, ", ")))
		}
		x.put(tb, i, row)
		if fn != nil {
			fn(clone(row))
		}
	}
	return len(at), nil
}

// Update sets values on the matching rows and returns them.
func (x *tx) Update(_ context.Context, t *db.Table, where expr.Expr, vals db.Row) ([]db.Row, error) {
	var out []db.Row
	_, err := x.change(t, where, vals, func(r db.Row) { out = append(out, r) })
	return out, err
}

// Set sets values on the matching rows and counts them.
func (x *tx) Set(_ context.Context, t *db.Table, where expr.Expr, vals db.Row) (int, error) {
	return x.change(t, where, vals, nil)
}

// Delete removes the matching rows and returns their keys.
func (x *tx) Delete(_ context.Context, t *db.Table, where expr.Expr) ([]string, error) {
	if x.broken != nil {
		return nil, x.broken
	}
	where, err := db.CanonExpr(t, where)
	if err != nil {
		return nil, err
	}
	x.write()
	tb := x.d.table(x.scope, t)
	var out []string
	for _, i := range tb.match(where) {
		out = append(out, expr.Format(tb.rows[i][t.KeyCol()]))
		x.put(tb, i, nil)
	}
	return out, nil
}

// Lock waits until no other transaction is writing and keeps them out until this one ends. One lock serves every
// name, shared or not, since writers take turns anyway.
func (x *tx) Lock(context.Context, string, bool) error {
	if x.broken != nil {
		return x.broken
	}
	x.write()
	return nil
}

// LockWithin is Lock for a caller that gives up after a wait.
func (x *tx) LockWithin(_ context.Context, _ string, wait time.Duration) (bool, error) {
	if x.broken != nil {
		return false, x.broken
	}
	x.wrote = x.wrote || x.ses.acquireWithin(x.d.srv, wait)
	return x.wrote, nil
}
