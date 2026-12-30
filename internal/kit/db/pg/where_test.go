// The sort keys of a query, and when nulls are left out of them.

package pg

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
)

// TestOrder leaves nulls out only for columns that have a value in every row that is asked for, because only then an
// index gives the rows in their order.
func TestOrder(t *testing.T) {
	step, id := expr.Asc("step"), expr.Asc("id")
	after := expr.Or(expr.Gt("step", 7), expr.Gt("id", "a"))
	for _, c := range []struct {
		where expr.Expr
		keys  []expr.Order
		want  string
	}{
		{nil, nil, ""},
		{nil, []expr.Order{step, id}, ` ORDER BY "step" ASC NULLS FIRST, "id" ASC`},
		{after, []expr.Order{step, id}, ` ORDER BY "step" ASC NULLS FIRST, "id" ASC`},
		{expr.And(expr.And(expr.Ge("step", 7)), after), []expr.Order{step, id}, ` ORDER BY "step" ASC, "id" ASC`},
		{expr.Le("step", 7), []expr.Order{expr.Desc("step")}, ` ORDER BY "step" DESC`},
		{expr.IsNull("step"), []expr.Order{expr.Desc("step")}, ` ORDER BY "step" DESC NULLS LAST`},
		{expr.Not(expr.Ge("step", 7)), []expr.Order{step}, ` ORDER BY "step" ASC NULLS FIRST`},
	} {
		if got := order(c.keys, filled("id", c.where)); got != c.want {
			t.Errorf("order %q, want %q", got, c.want)
		}
	}
}
