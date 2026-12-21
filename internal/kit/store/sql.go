// SQL against the live tables. Every statement names the scope; values are encoded by column kind.

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
)

// Query selects rows: a filter, sort keys, a limit (0 is none) and the columns to return (empty is all).
type Query struct {
	Where expr.Expr
	Order []expr.Order
	Limit int
	Cols  []string
}

// scoped adds the scope to a filter.
func (s *Store) scoped(where expr.Expr) expr.Expr {
	return expr.And(expr.Eq("tenant", s.scope.Tenant), expr.Eq("namespace", s.scope.Namespace), where)
}

// selectSQL builds a SELECT for a table.
func (s *Store) selectSQL(t *Table, q Query, args *[]any) string {
	cols := q.Cols
	if len(cols) == 0 {
		cols = t.names()
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = expr.Quote(c)
	}
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s%s", strings.Join(quoted, ", "), expr.Quote(t.Name),
		s.scoped(q.Where).SQL(args), expr.OrderSQL(q.Order))
	if q.Limit > 0 {
		sql += fmt.Sprintf(" LIMIT %d", q.Limit)
	}
	return sql
}

// liveRows reads rows from the live table.
func (s *Store) liveRows(ctx context.Context, t *Table, q Query) ([]Row, error) {
	var args []any
	sql := s.selectSQL(t, q, &args)
	var out []Row
	err := s.tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		out, err = collect(rows)
		return err
	})
	return out, err
}

// collect reads every row of a result into maps.
func collect(rows pgx.Rows) ([]Row, error) {
	defer rows.Close()
	fields := rows.FieldDescriptions()
	var out []Row
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		r := make(Row, len(fields))
		for i, f := range fields {
			r[f.Name] = decode(vals[i])
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// decode turns driver values into the value kinds rows hold.
func decode(v any) any {
	switch x := v.(type) {
	case int32:
		return int64(x)
	case int16:
		return int64(x)
	case float32:
		return float64(x)
	}
	return v
}

// encode prepares a value for a column of the given kind. A string bound for a JSON column is sent as a JSON
// string, since the driver would take its text for JSON.
func encode(t *Table, col string, v any) any {
	if v == nil {
		return nil
	}
	if t.colType(col) != JSON {
		return v
	}
	n := Normalize(v)
	if str, ok := n.(string); ok {
		b, _ := json.Marshal(str)
		return string(b)
	}
	return n
}

// insertSQL builds an INSERT of rows that share the same columns, returning the stored rows.
func (s *Store) insertSQL(t *Table, cols []string, rows []Row, args *[]any) string {
	all := append([]string{"tenant", "namespace"}, cols...)
	quoted := make([]string, len(all))
	for i, c := range all {
		quoted[i] = expr.Quote(c)
	}
	groups := make([]string, len(rows))
	for i, r := range rows {
		ph := make([]string, len(all))
		*args = append(*args, s.scope.Tenant, s.scope.Namespace)
		ph[0], ph[1] = fmt.Sprintf("$%d", len(*args)-1), fmt.Sprintf("$%d", len(*args))
		for j, c := range cols {
			*args = append(*args, encode(t, c, r[c]))
			ph[j+2] = fmt.Sprintf("$%d", len(*args))
		}
		groups[i] = "(" + strings.Join(ph, ", ") + ")"
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES %s RETURNING *", expr.Quote(t.Name), strings.Join(quoted, ", "),
		strings.Join(groups, ", "))
}

// execInsert writes rows (all with the same columns) and returns them as stored.
func (s *Store) execInsert(ctx context.Context, tx pgx.Tx, t *Table, cols []string, rows []Row) ([]Row, error) {
	var out []Row
	for start := 0; start < len(rows); start += 500 {
		var args []any
		chunk := rows[start:min(len(rows), start+500)]
		res, err := tx.Query(ctx, s.insertSQL(t, cols, chunk, &args), args...)
		if err != nil {
			return nil, fmt.Errorf("insert into %s: %w", t.Name, err)
		}
		got, err := collect(res)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// execUpdate sets values on the matching rows and returns them as they are after the change.
func (s *Store) execUpdate(ctx context.Context, tx pgx.Tx, t *Table, where expr.Expr, vals Row) ([]Row, error) {
	var args []any
	sets := make([]string, 0, len(vals))
	for _, c := range sortedKeys(vals) {
		args = append(args, encode(t, c, vals[c]))
		sets = append(sets, fmt.Sprintf("%s = $%d", expr.Quote(c), len(args)))
	}
	sql := fmt.Sprintf("UPDATE %s SET %s WHERE %s RETURNING *", expr.Quote(t.Name), strings.Join(sets, ", "),
		s.scoped(where).SQL(&args))
	res, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("update %s: %w", t.Name, err)
	}
	return collect(res)
}

// execDelete removes the matching rows and returns their keys.
func (s *Store) execDelete(ctx context.Context, tx pgx.Tx, t *Table, where expr.Expr) ([]string, error) {
	var args []any
	sql := fmt.Sprintf("DELETE FROM %s WHERE %s RETURNING %s::text", expr.Quote(t.Name), s.scoped(where).SQL(&args),
		expr.Quote(t.KeyCol()))
	res, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("delete from %s: %w", t.Name, err)
	}
	defer res.Close()
	var ids []string
	for res.Next() {
		var id string
		if err := res.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, res.Err()
}
