// Tests that SQL rendering and in-memory evaluation agree.

package expr

import "testing"

// TestMatchAndSQL checks a compound filter both ways.
func TestMatchAndSQL(t *testing.T) {
	e := And(Eq("status", "committed"), Or(IsNull("tx_to"), Gt("seq", 3)), In("kind", "a", "b"), nil)
	var args []any
	sql := e.SQL(&args)
	want := `("status" = $1) AND (("tx_to" IS NULL) OR ("seq" > $2)) AND ("kind" = ANY($3))`
	if sql != want || len(args) != 3 {
		t.Fatalf("SQL = %s %v", sql, args)
	}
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
