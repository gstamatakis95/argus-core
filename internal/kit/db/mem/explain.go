// A query in words, for the places that show a person how an answer was read.

package mem

import (
	"fmt"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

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
