// Package mem is the in-memory adapter of kit/db: a database with no server, for tests, benchmarks and trying Argus
// out. The URL memory:// names one database per process and memory://name another, so several schemas opened with
// one URL belong together as they do in Postgres. Nothing is written to disk.
//
// A transaction takes the database's write lock at its first write and holds it until it ends, so transactions
// that write run one after another and a reader never sees half of one. A transaction that fails is undone.
package mem

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// server is one in-memory database: the schemas opened under one URL.
type server struct {
	mu      sync.RWMutex
	schemas sync.Map
}

var servers sync.Map

// init answers the memory:// scheme.
func init() {
	db.Register("memory", func(_ context.Context, url, schema string) (db.DB, error) { return Open(url, schema), nil })
}

// Open opens a schema of the database a memory:// URL names.
func Open(url, schema string) *DB {
	name := strings.TrimPrefix(strings.TrimPrefix(url, "memory:"), "//")
	name, _, _ = strings.Cut(name, "?")
	s, _ := servers.LoadOrStore(name, &server{})
	srv := s.(*server)
	d, _ := srv.schemas.LoadOrStore(schema, &DB{srv: srv, name: schema, tables: map[string]*table{}})
	return d.(*DB)
}

// DB is one schema.
type DB struct {
	srv    *server
	name   string
	tabMu  sync.RWMutex
	tables map[string]*table
}

var _ db.DB = (*DB)(nil)

// Engine is memory.
func (d *DB) Engine() string {
	return "memory"
}

// Schema names the schema.
func (d *DB) Schema() string {
	return d.name
}

// Migrate does nothing: a table exists as soon as it is written, as its db.Table describes it.
func (d *DB) Migrate(context.Context, ...fs.FS) error {
	return nil
}

// Ping always succeeds.
func (d *DB) Ping(context.Context) error {
	return nil
}

// Close does nothing: the rows stay until Drop or the end of the process.
func (d *DB) Close() {}

// Drop forgets the schema.
func (d *DB) Drop(context.Context) error {
	d.srv.schemas.Delete(d.name)
	return nil
}

// Explain describes a query in words, since there is no statement behind it.
func (d *DB) Explain(s scope.Scope, t *db.Table, q db.Query) string {
	return explain(s, t, q)
}

// table returns a table's rows in a scope, creating it when it is new.
func (d *DB) table(s scope.Scope, t *db.Table) *table {
	key := t.Name + "\x00" + s.Key()
	if t.Global {
		key = t.Name
	}
	d.tabMu.RLock()
	got := d.tables[key]
	d.tabMu.RUnlock()
	if got != nil {
		return got
	}
	d.tabMu.Lock()
	defer d.tabMu.Unlock()
	if d.tables[key] == nil {
		d.tables[key] = newTable(t)
	}
	return d.tables[key]
}

// session is what the transactions nested in one context share: the write lock of their database, counted by the
// transactions that wrote, so that a transaction of one schema inside another's never waits for it.
type session struct {
	mu      sync.Mutex
	holders int
}

// acquire takes the write lock for one more writing transaction.
func (x *session) acquire(s *server) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.holders == 0 {
		s.mu.Lock()
	}
	x.holders++
}

// acquireWithin is acquire for a transaction that gives up after a wait, and says whether it has the lock. It queues
// for the lock like any other, so it gets its turn, and hands it back when the turn comes too late.
func (x *session) acquireWithin(s *server, wait time.Duration) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.holders == 0 {
		turn, late := make(chan struct{}), make(chan struct{})
		go func() {
			s.mu.Lock()
			select {
			case turn <- struct{}{}:
			case <-late:
				s.mu.Unlock()
			}
		}()
		limit := time.NewTimer(wait)
		defer limit.Stop()
		select {
		case <-turn:
		case <-limit.C:
			close(late)
			return false
		}
	}
	x.holders++
	return true
}

// release gives it back when the last writing transaction ends.
func (x *session) release(s *server) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.holders--
	if x.holders == 0 {
		s.mu.Unlock()
	}
}

type sessionKey struct{ s *server }
type txKey struct{ d *DB }

// InTx runs fn in a transaction confined to a scope.
func (d *DB) InTx(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx db.Tx) error) (err error) {
	looks := false
	if x, ok := ctx.Value(txKey{d}).(*tx); ok {
		switch {
		case x.scope == s:
			return fn(ctx, x)
		case !db.Looks(ctx):
			return db.ErrOtherScope
		}
		looks = true
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ses, ok := ctx.Value(sessionKey{d.srv}).(*session)
	if !ok {
		ses = &session{}
		ctx = context.WithValue(ctx, sessionKey{d.srv}, ses)
	}
	x := &tx{d: d, scope: s, ses: ses, looks: looks}
	done := false
	defer func() { x.end(done) }()
	if err := fn(context.WithValue(ctx, txKey{d}, x), x); err != nil {
		return err
	}
	if x.broken != nil {
		return x.broken
	}
	done = true
	return nil
}

// A query in words, for the places that show a person how an answer was read.

// explain writes a query the way its parts read.
func explain(s scope.Scope, t *db.Table, q db.Query) string {
	var out strings.Builder
	fmt.Fprintf(&out, "%s of %s/%s where %s", t.Name, s.Tenant, s.Namespace, words(q.Where))
	for i, o := range q.Order {
		sep := ", "
		if i == 0 {
			sep = " ordered by "
		}
		out.WriteString(sep + o.Col)
		if o.Desc {
			out.WriteString(" descending")
		}
	}
	if q.Limit > 0 {
		fmt.Fprintf(&out, " limit %d", q.Limit)
	}
	return out.String()
}

// words writes a filter.
func words(e expr.Expr) string {
	switch x := e.(type) {
	case expr.Cmp:
		return fmt.Sprintf("%s %s '%v'", x.Col, x.Op, x.Val)
	case expr.Null:
		if x.Not {
			return x.Col + " is set"
		}
		return x.Col + " is not set"
	case expr.OneOf:
		return fmt.Sprintf("%s in %v", strings.TrimSuffix(x.Col+"."+x.Field, "."), x.Vals)
	case expr.Listed:
		return fmt.Sprintf("%s %s %v", strings.TrimSuffix(x.Col+"."+x.Name, "."),
			[]string{"is set", "is", "contains", "from", "up to"}[x.Test], x.Vals)
	case expr.Within:
		return fmt.Sprintf("one of %s.%s has %s", x.Col, x.Name, words(x.Where))
	case expr.Junction:
		op := " and "
		if x.Any {
			op = " or "
		}
		parts := make([]string, len(x.Items))
		for i, p := range x.Items {
			parts[i] = words(p)
		}
		if len(parts) == 1 {
			return parts[0]
		}
		return "(" + strings.Join(parts, op) + ")"
	case expr.Negation:
		return "not " + words(x.Of)
	}
	return "anything"
}

// The rows of one table in one scope: a list in the order they were written, with hash indexes on the key and on
// the columns the table is looked up by. A stored row is never changed in place, only replaced, so undoing a write
// puts the earlier row back.

// table is the rows of one table in one scope.
type table struct {
	rows   []db.Row
	index  map[string]map[any][]int
	unique [][]string
	taken  []map[string]int
	serial int64
}

// newTable makes an empty table with the indexes its description asks for.
func newTable(t *db.Table) *table {
	out := &table{index: map[string]map[any][]int{}}
	for _, c := range append([]string{t.Key}, t.Index...) {
		if c != "" {
			out.index[c] = map[any][]int{}
		}
	}
	if t.Key != "" {
		out.unique = append(out.unique, []string{t.Key})
	}
	if t.Global {
		out.unique = append(out.unique, []string{"tenant", "namespace"})
	}
	out.unique = append(out.unique, t.Unique...)
	for range out.unique {
		out.taken = append(out.taken, map[string]int{})
	}
	return out
}

// uniqueKey is a row's value of a unique set, empty when one of its columns has none (as in SQL, such rows never
// clash).
func uniqueKey(cols []string, r db.Row) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		if r[c] == nil {
			return ""
		}
		parts[i] = fmt.Sprintf("%T:%v", r[c], r[c])
	}
	return strings.Join(parts, "\x00")
}

// clash returns the unique set a row would break at a position, or nil.
func (t *table) clash(r db.Row, at int) []string {
	for i, cols := range t.unique {
		if k := uniqueKey(cols, r); k != "" {
			if pos, ok := t.taken[i][k]; ok && pos != at {
				return cols
			}
		}
	}
	return nil
}

// put stores a row at a position (nil removes the one there) and keeps the indexes. Entries of an index that no
// longer match are left behind, since every read checks the filter again.
func (t *table) put(at int, r db.Row) {
	old := t.rows[at]
	for i, cols := range t.unique {
		if old != nil {
			if k := uniqueKey(cols, old); k != "" && t.taken[i][k] == at {
				delete(t.taken[i], k)
			}
		}
		if r != nil {
			if k := uniqueKey(cols, r); k != "" {
				t.taken[i][k] = at
			}
		}
	}
	t.rows[at] = r
	if r == nil {
		return
	}
	for c, ix := range t.index {
		if k, ok := hashable(r[c]); ok && (old == nil || old[c] != r[c]) {
			ix[k] = append(ix[k], at)
		}
	}
}

// hashable is a value as an index key. Whole numbers share one form, so a filter finds them whatever their type.
func hashable(v any) (any, bool) {
	switch x := v.(type) {
	case string, bool:
		return x, true
	case int64:
		return x, true
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	}
	return nil, false
}

// match returns the positions of the rows a filter keeps, in the order they were written.
func (t *table) match(where expr.Expr) []int {
	var out []int
	at, found := t.lookup(where)
	where = expr.Fast(where)
	if found {
		slices.Sort(at)
		for _, i := range slices.Compact(at) {
			if r := t.rows[i]; r != nil && where.Match(r) {
				out = append(out, i)
			}
		}
		return out
	}
	for i, r := range t.rows {
		if r != nil && (where == nil || where.Match(r)) {
			out = append(out, i)
		}
	}
	return out
}

// lookup finds candidate positions through an index, from a part of the filter that every kept row must meet. It
// picks the part with the fewest candidates.
func (t *table) lookup(where expr.Expr) ([]int, bool) {
	switch x := where.(type) {
	case expr.Cmp:
		if x.Op == "=" {
			return t.posting(x.Col, []any{x.Val})
		}
	case expr.OneOf:
		if x.Field == "" {
			return t.posting(x.Col, x.Vals)
		}
	case expr.Junction:
		if x.Any {
			return nil, false
		}
		var best []int
		found := false
		for _, e := range x.Items {
			if at, ok := t.lookup(e); ok && (!found || len(at) < len(best)) {
				best, found = at, true
			}
		}
		return best, found
	}
	return nil, false
}

// posting joins the index entries of some values of a column, in a slice of its own.
func (t *table) posting(col string, vals []any) ([]int, bool) {
	ix := t.index[col]
	if ix == nil {
		return nil, false
	}
	out := []int{}
	for _, v := range vals {
		k, ok := hashable(v)
		if !ok {
			return nil, false
		}
		out = append(out, ix[k]...)
	}
	return out, true
}

// stored converts a value to the form a column of the kind reads back.
func stored(kind db.ColType, v any) (any, error) {
	switch kind {
	case db.JSON:
		if v == nil {
			return nil, nil
		}
		return db.Normalize(v), nil
	case db.Integer:
		if n, ok := whole(v); ok {
			return n, nil
		}
	case db.Real:
		if n, ok := whole(v); ok {
			return float64(n), nil
		}
		if f, ok := v.(float32); ok {
			return float64(f), nil
		}
	case db.Time:
		return instant(v), nil
	}
	return db.Canon(kind, v)
}

// whole reads any whole Go number, and a float that is one.
func whole(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		return int64(x), x == float64(int64(x))
	}
	return 0, false
}

// instant cuts a time to the microsecond in UTC, as the Postgres driver sends it.
func instant(v any) any {
	switch x := v.(type) {
	case time.Time:
		return x.UTC().Truncate(time.Microsecond)
	case *time.Time:
		if x == nil {
			return nil
		}
		return x.UTC().Truncate(time.Microsecond)
	}
	return v
}

// clone copies a row for a caller, JSON values included, so that nothing outside can change what is stored.
func clone(r db.Row) db.Row {
	return cloneValue(r).(map[string]any)
}

// cloneValue copies a JSON value deeply.
func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = cloneValue(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = cloneValue(e)
		}
		return out
	}
	return v
}

// The row operations over tables in memory.

// tx is one transaction. It undoes its writes when it fails. As in Postgres, a write that broke a key leaves it
// broken: every later step fails, and so does the commit.
type tx struct {
	d      *DB
	scope  scope.Scope
	ses    *session
	wrote  bool
	undo   []func()
	broken error
	looks  bool // inside a transaction of another scope, where it only reads
}

// fail marks the transaction broken when a write broke a key, and returns the error.
func (x *tx) fail(err error) error {
	if errors.Is(err, db.ErrDuplicate) {
		x.broken = fmt.Errorf("the transaction failed before: %w", err)
	}
	return err
}

// mayWrite says why the transaction cannot write.
func (x *tx) mayWrite() error {
	if x.looks {
		return db.ErrLooking
	}
	return x.broken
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
	if err := x.mayWrite(); err != nil {
		return nil, err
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
	if err := x.mayWrite(); err != nil {
		return 0, err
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
	if err := x.mayWrite(); err != nil {
		return 0, err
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
	if err := x.mayWrite(); err != nil {
		return nil, err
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
