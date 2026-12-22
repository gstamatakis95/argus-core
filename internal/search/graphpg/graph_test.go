// The two graphs must agree: Postgres' own statements and the one that reads rows find the same anchors and walk to
// the same places, now and in the past.

package graphpg

import (
	"reflect"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/search"
	"github.com/gstamatakis95/argus-core/internal/search/searchtest"
)

// TestGraphsAgree asks both graphs about every entity of the test world.
func TestGraphsAgree(t *testing.T) {
	dbtest.Server(t)
	env := searchtest.Load(t)
	st := env.K.Store()
	own, rows := New(st), search.RowGraph{St: st}
	if _, ok := own.(*Graph); !ok {
		t.Fatalf("Postgres is served by %T", own)
	}
	ents, err := st.RawRows(env.Ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active")})
	if err != nil || len(ents) == 0 {
		t.Fatalf("%d entities %v", len(ents), err)
	}
	vs, err := st.RawRows(env.Ctx, store.Versions, store.Query{Order: []expr.Order{expr.Asc("tx_from")}})
	if err != nil || len(vs) == 0 {
		t.Fatalf("%d versions %v", len(vs), err)
	}
	past := bitemporal.Point{ValidAt: "2026-05-01", TxAt: store.Str(vs[len(vs)/2], "tx_from")}
	reached := 0
	for _, e := range ents {
		q := "what about " + store.Str(e, "name") + "?"
		a, err := own.Anchor(env.Ctx, q, 5)
		if err != nil {
			t.Fatal(err)
		}
		b, err := rows.Anchor(env.Ctx, q, 5)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: Postgres anchors %v, rows anchor %v", q, a, b)
		}
		for _, p := range []bitemporal.Point{{}, past} {
			reached += sameWalk(t, env, own, rows, store.Str(e, "id"), p)
		}
	}
	if reached <= 2*len(ents) {
		t.Fatalf("the walks went nowhere: %d places", reached)
	}
}

// sameWalk walks two hops from an entity with both graphs and returns how many places they reached.
func sameWalk(t *testing.T, env *searchtest.Env, own, rows search.Graph, id string, p bitemporal.Point) int {
	t.Helper()
	a, err := own.Expand(env.Ctx, []string{id}, p, 2, 50)
	if err != nil {
		t.Fatal(err)
	}
	b, err := rows.Expand(env.Ctx, []string{id}, p, 2, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.Nodes, b.Nodes) || !reflect.DeepEqual(a.Facts, b.Facts) {
		t.Errorf("%s at %v: Postgres reaches %v %v, rows reach %v %v", id, p, a.Nodes, a.Facts, b.Nodes, b.Facts)
	}
	return len(a.Nodes)
}
