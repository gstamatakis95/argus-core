// The row operations as SQL. Values travel as positional parameters, encoded by the kind of their column.

package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// batch is how many rows one INSERT carries.
const batch = 500

// tx is one Postgres transaction in a scope.
type tx struct {
	pg    pgx.Tx
	scope scope.Scope
}

// quote quotes an identifier.
func quote(name string) string {
	return pgx.Identifier{name}.Sanitize()
}

// quoted quotes and joins column names.
func quoted(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = quote(c)
	}
	return strings.Join(out, ", ")
}

// scoped adds the scope to a filter, except on a table read across scopes. A time in the filter that is none is left
// for Postgres to refuse.
func scoped(s scope.Scope, t *db.Table, where expr.Expr) expr.Expr {
	if c, err := db.CanonExpr(t, where); err == nil {
		where = c
	}
	if t.Global {
		return expr.And(where)
	}
	return expr.And(expr.Eq("tenant", s.Tenant), expr.Eq("namespace", s.Namespace), where)
}

// selectSQL builds a SELECT.
func selectSQL(s scope.Scope, t *db.Table, q db.Query, args *[]any) string {
	cols := q.Cols
	if len(cols) == 0 {
		cols = t.Names()
		if t.Global {
			cols = append([]string{"tenant", "namespace"}, cols...)
		}
	}
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s%s", quoted(cols), quote(t.Name),
		where(scoped(s, t, q.Where), args), order(q.Order, filled(t.Key, q.Where)))
	if q.Limit > 0 {
		sql += fmt.Sprintf(" LIMIT %d", q.Limit)
	}
	return sql
}

// Explain is the SELECT of a query with its values written in. It is never run.
func (d *DB) Explain(s scope.Scope, t *db.Table, q db.Query) string {
	var args []any
	sql := selectSQL(s, t, q, &args)
	for i := len(args); i > 0; i-- {
		lit := "'" + strings.ReplaceAll(fmt.Sprint(args[i-1]), "'", "''") + "'"
		sql = strings.ReplaceAll(sql, fmt.Sprintf("$%d", i), lit)
	}
	return sql
}

// kindOf is the kind of a result column by name.
type kindOf func(name string) db.ColType

// rows runs a statement that returns rows.
func (x *tx) rows(ctx context.Context, sql string, args []any, kind kindOf) ([]db.Row, error) {
	rows, err := x.pg.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, kind)
}

// Select returns the rows that match a query.
func (x *tx) Select(ctx context.Context, t *db.Table, q db.Query) ([]db.Row, error) {
	var args []any
	return x.rows(ctx, selectSQL(x.scope, t, q, &args), args, t.TypeOf)
}

// aggSQL renders one aggregate. Sums keep the kind of their column.
func aggSQL(t *db.Table, a db.Agg) string {
	if a.Col == "" {
		return "count(*)"
	}
	switch a.Fn {
	case "min", "max":
		return a.Fn + "(" + quote(a.Col) + ")"
	case "sum":
		cast := "float8"
		if t.TypeOf(a.Col) == db.Integer {
			cast = "bigint"
		}
		return "coalesce(sum(" + quote(a.Col) + "), 0)::" + cast
	}
	return "count(" + quote(a.Col) + ")"
}

// onlyEnds tells whether every aggregate is the smallest or the largest value of a column.
func onlyEnds(aggs []db.Agg) bool {
	for _, a := range aggs {
		if a.Col == "" || a.Fn != "min" && a.Fn != "max" {
			return false
		}
	}
	return len(aggs) > 0
}

// endsSQL reads the smallest or largest values of a scope from the ends of their indexes. Asked for as aggregates,
// Postgres reads every row of the scope while it has no statistics of a table that grows quickly.
func endsSQL(t *db.Table, cond string, aggs []db.Agg) string {
	cols := make([]string, len(aggs))
	for i, a := range aggs {
		dir := "ASC"
		if a.Fn == "max" {
			dir = "DESC"
		}
		c := quote(a.Col)
		cols[i] = fmt.Sprintf("(SELECT %s FROM %s WHERE %s AND %s IS NOT NULL ORDER BY %s %s LIMIT 1) AS a%d",
			c, quote(t.Name), cond, c, c, dir, i)
	}
	return "SELECT " + strings.Join(cols, ", ")
}

// Aggregate computes aggregates per combination of the by columns.
func (x *tx) Aggregate(ctx context.Context, t *db.Table, w expr.Expr, by []string, aggs ...db.Agg) ([]db.Group,
	error) {
	cols, kinds := make([]string, 0, len(by)+len(aggs)), map[string]db.ColType{}
	for i, c := range by {
		kinds[fmt.Sprintf("k%d", i)] = t.TypeOf(c)
		cols = append(cols, fmt.Sprintf("%s AS k%d", quote(c), i))
	}
	for i, a := range aggs {
		kinds[fmt.Sprintf("a%d", i)] = t.TypeOf(a.Col)
		cols = append(cols, fmt.Sprintf("%s AS a%d", aggSQL(t, a), i))
	}
	var args []any
	cond := where(scoped(x.scope, t, w), &args)
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s", strings.Join(cols, ", "), quote(t.Name), cond)
	if len(by) > 0 {
		sql += " GROUP BY " + quoted(by)
	}
	if w == nil && len(by) == 0 && onlyEnds(aggs) {
		sql = endsSQL(t, cond, aggs)
	}
	rows, err := x.rows(ctx, sql, args, func(name string) db.ColType { return kinds[name] })
	if err != nil {
		return nil, err
	}
	out := make([]db.Group, len(rows))
	for i, r := range rows {
		for j := range by {
			out[i].Keys = append(out[i].Keys, r[fmt.Sprintf("k%d", j)])
		}
		for j := range aggs {
			out[i].Aggs = append(out[i].Aggs, r[fmt.Sprintf("a%d", j)])
		}
	}
	return out, nil
}

// whole lists every column that this program knows by name. A later version may add others while this one runs, and
// a statement with * that was prepared before then fails.
func whole(t *db.Table) string {
	return quoted(append([]string{"tenant", "namespace"}, t.Names()...))
}

// insertSQL builds an INSERT of rows that share the same columns.
func (x *tx) insertSQL(t *db.Table, cols []string, rows []db.Row, args *[]any) string {
	groups := make([]string, len(rows))
	for i, r := range rows {
		ph := make([]string, 0, len(cols)+2)
		for _, v := range []any{x.scope.Tenant, x.scope.Namespace} {
			*args = append(*args, v)
			ph = append(ph, fmt.Sprintf("$%d", len(*args)))
		}
		for _, c := range cols {
			*args = append(*args, encode(t, c, r[c]))
			ph = append(ph, fmt.Sprintf("$%d", len(*args)))
		}
		groups[i] = "(" + strings.Join(ph, ", ") + ")"
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES %s", quote(t.Name),
		quoted(append([]string{"tenant", "namespace"}, cols...)), strings.Join(groups, ", "))
}

// Insert writes rows and returns them as stored.
func (x *tx) Insert(ctx context.Context, t *db.Table, cols []string, rows []db.Row) ([]db.Row, error) {
	var out []db.Row
	for start := 0; start < len(rows); start += batch {
		var args []any
		sql := x.insertSQL(t, cols, rows[start:min(len(rows), start+batch)], &args) + " RETURNING " + whole(t)
		got, err := x.rows(ctx, sql, args, t.TypeOf)
		if err != nil {
			return nil, fmt.Errorf("insert into %s: %w", t.Name, plain(err))
		}
		out = append(out, got...)
	}
	return out, nil
}

// InsertNew writes the rows that break no key or unique index.
func (x *tx) InsertNew(ctx context.Context, t *db.Table, cols []string, rows []db.Row) (int, error) {
	n := 0
	for start := 0; start < len(rows); start += batch {
		var args []any
		sql := x.insertSQL(t, cols, rows[start:min(len(rows), start+batch)], &args) + " ON CONFLICT DO NOTHING"
		tag, err := x.pg.Exec(ctx, sql, args...)
		if err != nil {
			return n, fmt.Errorf("insert into %s: %w", t.Name, err)
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

// updateSQL builds an UPDATE.
func (x *tx) updateSQL(t *db.Table, w expr.Expr, vals db.Row, args *[]any) string {
	cols := make([]string, 0, len(vals))
	for c := range vals {
		cols = append(cols, c)
	}
	sort.Strings(cols)
	sets := make([]string, len(cols))
	for i, c := range cols {
		*args = append(*args, encode(t, c, vals[c]))
		sets[i] = fmt.Sprintf("%s = $%d", quote(c), len(*args))
	}
	return fmt.Sprintf("UPDATE %s SET %s WHERE %s", quote(t.Name), strings.Join(sets, ", "),
		where(scoped(x.scope, t, w), args))
}

// Update sets values on the matching rows and returns them.
func (x *tx) Update(ctx context.Context, t *db.Table, w expr.Expr, vals db.Row) ([]db.Row, error) {
	var args []any
	sql := x.updateSQL(t, w, vals, &args) + " RETURNING " + whole(t)
	rows, err := x.rows(ctx, sql, args, t.TypeOf)
	if err != nil {
		return nil, fmt.Errorf("update %s: %w", t.Name, plain(err))
	}
	return rows, nil
}

// Set sets values on the matching rows and counts them.
func (x *tx) Set(ctx context.Context, t *db.Table, w expr.Expr, vals db.Row) (int, error) {
	var args []any
	sql := x.updateSQL(t, w, vals, &args)
	tag, err := x.pg.Exec(ctx, sql, args...)
	if err != nil {
		return 0, fmt.Errorf("update %s: %w", t.Name, plain(err))
	}
	return int(tag.RowsAffected()), nil
}

// Delete removes the matching rows and returns their keys.
func (x *tx) Delete(ctx context.Context, t *db.Table, w expr.Expr) ([]string, error) {
	var args []any
	sql := fmt.Sprintf("DELETE FROM %s WHERE %s RETURNING %s::text", quote(t.Name),
		where(scoped(x.scope, t, w), &args), quote(t.KeyCol()))
	rows, err := x.pg.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("delete from %s: %w", t.Name, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Lock takes an advisory lock until the transaction ends.
func (x *tx) Lock(ctx context.Context, name string, shared bool) error {
	fn := "pg_advisory_xact_lock"
	if shared {
		fn = "pg_advisory_xact_lock_shared"
	}
	_, err := x.pg.Exec(ctx, "SELECT "+fn+"(hashtextextended($1, 0))", name)
	return err
}

// noLock is the code of a lock that did not come free within lock_timeout.
const noLock = "55P03"

// LockWithin takes an advisory lock alone within a wait. The try is a savepoint, so that running out of time leaves the
// transaction as it was, and the limit does not outlive it.
func (x *tx) LockWithin(ctx context.Context, name string, wait time.Duration) (bool, error) {
	err := pgx.BeginFunc(ctx, x.pg, func(try pgx.Tx) error {
		_, err := try.Exec(ctx, "SELECT set_config('lock_timeout', $1, true)",
			fmt.Sprintf("%dms", max(1, wait.Milliseconds())))
		if err != nil {
			return err
		}
		if err := (&tx{pg: try, scope: x.scope}).Lock(ctx, name, false); err != nil {
			return err
		}
		_, err = try.Exec(ctx, "SET LOCAL lock_timeout = DEFAULT")
		return err
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == noLock {
		return false, nil
	}
	return err == nil, err
}

// plain wraps a broken key or unique index in db.ErrDuplicate.
func plain(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return fmt.Errorf("%w: %w", db.ErrDuplicate, err)
	}
	return err
}

// collect reads every row of a result into maps.
func collect(rows pgx.Rows, kind kindOf) ([]db.Row, error) {
	defer rows.Close()
	fields := rows.FieldDescriptions()
	var out []db.Row
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		r := make(db.Row, len(fields))
		for i, f := range fields {
			r[f.Name] = decode(kind(f.Name), vals[i])
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// decode turns driver values into the value kinds rows hold.
func decode(kind db.ColType, v any) any {
	switch x := v.(type) {
	case int32:
		return int64(x)
	case int16:
		return int64(x)
	case float32:
		return float64(x)
	case time.Time:
		if db.Timed(kind) {
			return db.TimeText(kind, x)
		}
		return x.UTC()
	}
	return v
}

// encode prepares a value for a column. A string bound for a JSON column is sent as a JSON string, since the
// driver would take its text for JSON. Times travel as text too, and Postgres reads them in UTC. A text is cleaned.
func encode(t *db.Table, col string, v any) any {
	kind := t.TypeOf(col)
	if v == "" && db.Timed(kind) {
		return nil
	}
	if s, ok := v.(string); ok && kind == db.Text {
		return db.CleanText(s)
	}
	if v == nil || kind != db.JSON {
		return v
	}
	n := db.Normalize(v)
	if s, ok := n.(string); ok {
		b, _ := json.Marshal(s)
		return string(b)
	}
	return n
}
