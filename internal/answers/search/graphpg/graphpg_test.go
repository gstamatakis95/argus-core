// The two graphs must agree: Postgres' own statements and the one that reads rows find the same anchors and walk to
// the same places, now and in the past.

package graphpg

import (
	"reflect"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search/searchtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// TestGraphsAgree asks both graphs about every entity of the test world, in which one fact has not begun.
func TestGraphsAgree(t *testing.T) {
	dbtest.Server(t)
	env := searchtest.Load(t)
	st := env.K.Store()
	own, rows := New(st), search.RowGraph{St: st}
	if _, ok := own.(*graph); !ok {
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
	future := bitemporal.Micros(time.Now().Add(48 * time.Hour))
	if n, err := st.Update(env.Ctx, knowledge.Assertions, expr.Eq("id", env.World.Assertions[0]["id"]), "",
		store.Row{"valid_from": future, "valid_to": nil, "status": "committed"}); err != nil || n != 1 {
		t.Fatalf("%d facts begin later, %v", n, err)
	}
	aside := store.Str(env.World.Assertions[1], "subject_id")
	if n, err := st.Update(env.Ctx, knowledge.Entities, expr.Eq("id", aside), "",
		store.Row{"status": knowledge.Waiting}); err != nil || n != 1 {
		t.Fatalf("%d entities wait, %v", n, err)
	}
	past := bitemporal.Point{ValidAt: "2026-05-01", TxAt: store.Str(vs[len(vs)/2], "tx_from")}
	reached := 0
	for _, e := range ents {
		sameAnchors(t, env, own, rows, "what about "+store.Str(e, "name")+"?")
		for _, p := range []bitemporal.Point{{}, past} {
			reached += sameWalk(t, env, own, rows, store.Str(e, "id"), p)
		}
	}
	if reached <= 2*len(ents) {
		t.Fatalf("the walks went nowhere: %d places", reached)
	}
}

// TestGraphsAgreeOnAccents asks both graphs for names in other alphabets, written with and without their accents.
func TestGraphsAgreeOnAccents(t *testing.T) {
	dbtest.Server(t)
	env := searchtest.Load(t)
	own, rows := New(env.K.Store()), search.RowGraph{St: env.K.Store()}
	class := env.Schema.ActiveClasses()[0].ID
	for name, aliases := range map[string][]string{"Θεσσαλονίκη": {"Συμπρωτεύουσα"}, "Γιώργος Παπαδόπουλος": nil,
		"Café Zürich": {"Kaffeehaus Größe"}} {
		if _, err := env.K.AddEntity(env.Ctx, knowledge.NewEntity{ClassID: class, Name: name,
			Aliases: aliases}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range [][3]string{{"ΘΕΣΣΑΛΟΝΙΚΗ", "Θεσσαλονίκη", "name"}, {"που είναι η θεσσαλονικη;", "Θεσσαλονίκη",
		"name"}, {"συμπρωτευουσα", "Θεσσαλονίκη", "alias"}, {"παπαδόπουλος", "Γιώργος Παπαδόπουλος", "prefix"},
		{"cafe zurich", "Café Zürich", "name"}, {"zurich", "Café Zürich", "prefix"},
		{"CAFÉ", "Café Zürich", "prefix"}} {
		a, err := own.Anchor(env.Ctx, c[0], 5)
		if err != nil {
			t.Fatal(err)
		}
		b, err := rows.Anchor(env.Ctx, c[0], 5)
		if err != nil {
			t.Fatal(err)
		}
		if len(a) != 1 || a[0].Name != c[1] || a[0].Via != c[2] || !reflect.DeepEqual(a, b) {
			t.Errorf("%s: Postgres anchors %v, rows anchor %v, want %s by %s", c[0], a, b, c[1], c[2])
		}
	}
}

// sameAnchors asks both graphs where a question starts.
func sameAnchors(t *testing.T, env *searchtest.Env, own, rows search.Graph, q string) {
	t.Helper()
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
