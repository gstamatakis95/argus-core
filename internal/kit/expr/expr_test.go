// Tests of filters and sort keys on rows in memory. The adapters' contract checks the same against databases.

package expr

import (
	"testing"
)

// TestMatch checks a compound filter.
func TestMatch(t *testing.T) {
	e := And(Eq("status", "committed"), Or(IsNull("tx_to"), Gt("seq", 3)), In("kind", "a", "b"), nil)
	rows := []Row{{"status": "committed", "tx_to": nil, "seq": int64(1), "kind": "a"},
		{"status": "committed", "tx_to": "x", "seq": 2.0, "kind": "a"},
		{"status": "committed", "tx_to": "x", "seq": int64(9), "kind": "b"},
		{"status": "proposed", "tx_to": nil, "seq": int64(9), "kind": "a"}}
	if got := Filter(rows, e); len(got) != 2 {
		t.Fatalf("Filter kept %d rows", len(got))
	}
	Sort(rows, []Order{Desc("seq"), Asc("tx_to")})
	if rows[0]["status"] != "proposed" || rows[3]["seq"] != int64(1) {
		t.Fatalf("Sort gave %v", rows)
	}
	r := Row{"x": "a"}
	if In[string]("x").Match(r) || Eq("x", nil).Match(r) || !Not(Eq("x", "b")).Match(r) {
		t.Fatal("edge cases")
	}
}

// TestFast gives the same answers as the expression it was made from.
func TestFast(t *testing.T) {
	many := make([]string, 20)
	for i := range many {
		many[i] = string(rune('a' + i))
	}
	rows := []Row{{"x": "c"}, {"x": "z"}, {"x": nil}, {}, {"x": 3}, {"x": map[string]any{"f": "c"}}, {"x": "c", "y": 1}}
	for i, e := range []Expr{In("x", many...), Not(In("x", many...)), Or(In("x", many...), Eq("x", 3)),
		And(In("x", many...), Eq("y", 1)), InField("x", "f", many...),
		In("x", 1, 2, 3, 4, 5, 6, 7, 8, 9), IsNull("x")} {
		for _, r := range rows {
			if Fast(e).Match(r) != e.Match(r) {
				t.Errorf("expression %d and row %v", i, r)
			}
		}
	}
	if Fast(nil) != nil {
		t.Error("no expression stays none")
	}
}
