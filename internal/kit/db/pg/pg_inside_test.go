// Tests of what a file may do that says older programs can go on after it.

package pg

import (
	"testing"
	"testing/fstest"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
)

// TestAdditive reads files that only add and files that an older argus would notice.
func TestAdditive(t *testing.T) {
	for sql, fine := range map[string]bool{
		"CREATE TABLE a (id text PRIMARY KEY, n int NOT NULL);\nSELECT scope_wall('a');\n": true,
		"CREATE INDEX a_n ON a (n);": true,
		"ALTER TABLE a ADD b text;\nALTER TABLE a ADD COLUMN c int NOT NULL DEFAULT 0; -- a count": true,
		"ALTER TABLE a ADD b text NOT NULL;":             false,
		"ALTER TABLE a ADD b text, DROP COLUMN c;":       false,
		"ALTER TABLE a ADD CONSTRAINT x CHECK (n > 0);":  false,
		"ALTER TABLE a ADD b text REFERENCES c;":         false,
		"ALTER TABLE a RENAME TO b;":                     false,
		"CREATE UNIQUE INDEX a_n ON a (n);":              false,
		"UPDATE a SET n = 1;":                            false,
		"CREATE TABLE b (id text);\n\nDROP TABLE a;\n":   false,
		"CREATE OR REPLACE FUNCTION f() RETURNS integer": false,
	} {
		text := "-- additive: nobody reads it yet\n" + sql
		m, err := readMigration(fstest.MapFS{"00101_a.sql": {Data: []byte(text)}}, "00101_a.sql")
		if (err == nil) != fine || !m.additive {
			t.Errorf("%s gave %v", sql, err)
		}
		if m, err = readMigration(fstest.MapFS{"1_a.sql": {Data: []byte(sql)}}, "1_a.sql"); err != nil || m.additive {
			t.Errorf("without the mark %s gave %v %v", sql, m.additive, err)
		}
	}
}

// The sort keys of a query, and when nulls are left out of them.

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
