// Filters and sort keys as SQL.

package pg

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
)

// where renders a filter, appending its values to args. A nil filter is true.
func where(e expr.Expr, args *[]any) string {
	switch x := e.(type) {
	case nil:
		return "TRUE"
	case expr.Cmp:
		*args = append(*args, x.Val)
		return fmt.Sprintf("%s %s $%d", quote(x.Col), x.Op, len(*args))
	case expr.Null:
		if x.Not {
			return quote(x.Col) + " IS NOT NULL"
		}
		return quote(x.Col) + " IS NULL"
	case expr.OneOf:
		return oneOf(x, args)
	case expr.Listed:
		return listed(x, args)
	case expr.Junction:
		return junction(x, args)
	case expr.Negation:
		return "(" + where(x.Of, args) + ") IS NOT TRUE"
	}
	panic(fmt.Sprintf("pg: no SQL for filter %T", e))
}

// oneOf renders a membership test as = ANY of an array parameter. A field of a JSON column compares as text, with its
// name written out, so that an index on it is used.
func oneOf(x expr.OneOf, args *[]any) string {
	if len(x.Vals) == 0 {
		return "FALSE"
	}
	col := quote(x.Col)
	if x.Field != "" {
		col = fmt.Sprintf("(%s->>'%s')", col, strings.ReplaceAll(x.Field, "'", "''"))
	}
	*args = append(*args, x.Vals)
	return fmt.Sprintf("%s = ANY($%d)", col, len(*args))
}

// listed renders a test of the texts under a name in a JSON column. Whether there are any, and whether one is a value
// letter for letter, a GIN index on the column answers.
func listed(x expr.Listed, args *[]any) string {
	arg := func(v any) string {
		*args = append(*args, v)
		return fmt.Sprintf("$%d", len(*args))
	}
	col := quote(x.Col)
	if x.Name != "" && x.Test == expr.Has {
		return col + " ? " + arg(x.Name)
	}
	parts := make([]string, 0, len(x.Vals))
	if x.Name != "" && x.Test == expr.Is {
		for _, v := range x.Vals {
			parts = append(parts, fmt.Sprintf("%s @> jsonb_build_object(%s::text, jsonb_build_array(%s::text))", col,
				arg(x.Name), arg(v)))
		}
		return "(" + cmp.Or(strings.Join(parts, " OR "), "FALSE") + ")"
	}
	if x.Test == expr.Has {
		parts = append(parts, "TRUE")
	}
	for _, v := range x.Vals {
		parts = append(parts, passes(x.Test, v, arg))
	}
	texts := "jsonb_each(" + col + ") n, jsonb_array_elements_text(n.value) t"
	if x.Name != "" {
		texts = "jsonb_array_elements_text(" + col + " -> " + arg(x.Name) + ") t"
	}
	return "EXISTS (SELECT 1 FROM " + texts + " WHERE " + cmp.Or(strings.Join(parts, " OR "), "FALSE") + ")"
}

// passes renders the test of one text t against a value.
func passes(test expr.Test, v string, arg func(v any) string) string {
	op := ">="
	if test == expr.UpTo {
		op = "<="
	}
	switch {
	case test == expr.Is:
		return "t = " + arg(v)
	case test == expr.Contains:
		return "strpos(lower(t), lower(" + arg(v) + ")) > 0"
	case expr.IsNumber(v):
		return fmt.Sprintf("CASE WHEN t ~ '%s' THEN t::numeric %s %s::text::numeric ELSE FALSE END", expr.NumberShape,
			op, arg(v))
	case expr.IsDate(v):
		return fmt.Sprintf(`(t ~ '%s' AND left(t, %d) COLLATE "C" %s %s)`, expr.DateShape, len(v), op, arg(v))
	}
	return "FALSE"
}

// junction renders AND or OR over the parts.
func junction(j expr.Junction, args *[]any) string {
	op, none := " AND ", "TRUE"
	if j.Any {
		op, none = " OR ", "FALSE"
	}
	if len(j.Items) == 0 {
		return none
	}
	parts := make([]string, len(j.Items))
	for i, e := range j.Items {
		parts[i] = "(" + where(e, args) + ")"
	}
	return strings.Join(parts, op)
}

// order renders sort keys the way expr.Sort orders rows: nulls first ascending, last descending. An index has them the
// other way round, so Postgres cannot read rows in its order and sorts them all, for every page anew. That is why nulls
// are left out for a column that has none in the rows that are asked for.
func order(keys []expr.Order, filled map[string]bool) string {
	if len(keys) == 0 {
		return ""
	}
	parts := make([]string, len(keys))
	for i, o := range keys {
		way, nulls := " ASC", " NULLS FIRST"
		if o.Desc {
			way, nulls = " DESC", " NULLS LAST"
		}
		if filled[o.Col] {
			nulls = ""
		}
		parts[i] = quote(o.Col) + way + nulls
	}
	return " ORDER BY " + strings.Join(parts, ", ")
}

// filled are the columns that have a value in every row that passes a filter: the key, and those that the filter
// compares with a value.
func filled(key string, e expr.Expr) map[string]bool {
	out := map[string]bool{key: true}
	mark(e, out)
	return out
}

// mark notes the columns that a filter compares with a value, in each part that a row has to pass.
func mark(e expr.Expr, out map[string]bool) {
	switch x := e.(type) {
	case expr.Cmp:
		out[x.Col] = true
	case expr.Null:
		if x.Not {
			out[x.Col] = true
		}
	case expr.Junction:
		if x.Any {
			return
		}
		for _, part := range x.Items {
			mark(part, out)
		}
	}
}
