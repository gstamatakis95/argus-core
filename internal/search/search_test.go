// Tests of search on the dated world (tests/test_search.py): the hashing embedder, rank fusion, time filters, the
// flat recipe against the first version's answers, the anchored recipes, the follower and searches at a past point.

package search_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search/searchtest"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// cos is the dot product of two vectors.
func cos(a, b []float32) float64 {
	s := 0.0
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

// TestHashEmbedderPutsSpellingVariantsClose mirrors test_hash_embedder_puts_spelling_variants_close.
func TestHashEmbedderPutsSpellingVariantsClose(t *testing.T) {
	e := index.NewHashEmbedder(0)
	vs, _ := e.Embed(context.Background(), []string{"Acme Corporation", "Acme Corporaton", "Borealis Shipping", ""})
	acme, typo, other, empty := vs[0], vs[1], vs[2], vs[3]
	if len(acme) != 256 || math.Abs(cos(acme, acme)-1) > 1e-3 {
		t.Fatal("not a unit vector of 256", len(acme), cos(acme, acme))
	}
	if !(cos(acme, typo) > 0.6 && 0.6 > cos(acme, other)) || empty[0] != 1 {
		t.Fatal(cos(acme, typo), cos(acme, other))
	}
	e64, err := search.MakeEmbedder(context.Background(), "hash-64", nil, nil)
	if err != nil || e64.Dims() != 64 {
		t.Fatal(err)
	}
	if _, err := search.MakeEmbedder(context.Background(), "word2vec", nil, nil); err == nil {
		t.Fatal("an unknown embedder is refused")
	}
}

// TestReciprocalRankFusion mirrors test_reciprocal_rank_fusion.
func TestReciprocalRankFusion(t *testing.T) {
	out := search.RRF([]string{"lexical", "vector"}, map[string][]string{"lexical": {"a", "b", "c"},
		"vector": {"c", "a", "d"}}, nil)
	var ids []string
	for _, f := range out {
		ids = append(ids, f.ID)
	}
	if strings.Join(ids, "") != "acbd" {
		t.Fatal(ids)
	}
	if out[0].Ranks["lexical"] != 1 || out[0].Ranks["vector"] != 2 ||
		math.Abs(out[0].Score-(1.0/61+1.0/62)) > 1e-6 {
		t.Fatal(out[0])
	}
}

// TestTimeFilters mirrors test_time_filters_point_and_period_on_both_axes.
func TestTimeFilters(t *testing.T) {
	w := search.When{ValidAt: "2026-03-01", TxFrom: "2026-01-01", TxTo: "2026-02-01"}
	if !w.Travels() || !w.Any() {
		t.Fatal("a period of transaction time travels")
	}
	doc := search.Doc{"valid_from": "2026-01-01", "valid_to": "2026-06-01", "tx_from": "2026-01-15"}
	if !w.Holds(doc) || (search.When{ValidAt: "2026-06-01"}).Holds(doc) ||
		(search.When{TxAt: "2026-01-10"}).Holds(doc) {
		t.Fatal("half-open intervals")
	}
	if !(search.When{ValidFrom: "2026-05-01", ValidTo: "2026-09-01"}).Holds(doc) ||
		(search.When{ValidFrom: "2026-06-01"}).Holds(doc) {
		t.Fatal("periods overlap")
	}
	if (search.When{}).Any() || (search.When{ValidAt: "2026-01-01"}).Travels() {
		t.Fatal("no time")
	}
}

// TestRangesNeverBreakIndexing checks the range values of projected documents.
func TestRangesNeverBreakIndexing(t *testing.T) {
	if err := (search.When{TxAt: "last tuesday"}).Check(); err == nil {
		t.Fatal("not a time")
	}
	if sp := index.Span("2026-01-01", nil); len(sp) != 1 || sp["gte"] != "2026-01-01" {
		t.Fatal(sp)
	}
	if index.Span(nil, "2026-01-01")["lt"] != "2026-01-01" {
		t.Fatal("open start")
	}
	if _, ok := index.Span("2026-05-01", "2026-01-01")["lt"]; ok || index.Span("soon", nil)["gte"] != port.MinT {
		t.Fatal("bad input never breaks indexing")
	}
	tm := index.Times(search.Doc{"created_at": "2026-01-01T10:00:00+00:00", "valid_from": "2026-01-01"})
	if tm["current"] != true || tm["tx_from"] != "2026-01-01T10:00:00+00:00" {
		t.Fatal(tm)
	}
}

// expected is the first version's side of the fixture.
type expected struct {
	Searches []struct {
		Q       string   `json:"q"`
		Kinds   []string `json:"kinds"`
		Mode    string   `json:"mode"`
		Results []struct {
			Kind  string         `json:"kind"`
			ID    string         `json:"id"`
			Label string         `json:"label"`
			Score float64        `json:"score"`
			Ranks map[string]int `json:"ranks"`
		} `json:"results"`
	} `json:"searches"`
}

// open loads the world and binds search to it.
func open(t *testing.T) (*searchtest.Env, *search.Bound) {
	t.Helper()
	env := searchtest.Load(t)
	svc := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library})
	b, err := svc.For(env.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	return env, b
}

// TestFlatRecipeMatchesTheRecording runs the recorded searches with the flat recipe and compares the ranking.
func TestFlatRecipeMatchesTheRecording(t *testing.T) {
	env, b := open(t)
	var exp expected
	searchtest.ReadJSON(t, "expected.json", &exp)
	for _, c := range exp.Searches {
		got, err := b.Search(env.Ctx, search.Request{Q: c.Q, Kinds: c.Kinds, Mode: c.Mode, Limit: 10, Recipe: "flat",
			Trace: true})
		if err != nil {
			t.Fatal(err)
		}
		rows := got["results"].([]map[string]any)
		if len(rows) != len(c.Results) {
			t.Errorf("%q: %d results, recorded has %d", c.Q, len(rows), len(c.Results))
			continue
		}
		for i, r := range rows {
			want := c.Results[i]
			if r["id"] != want.ID || math.Abs(r["score"].(float64)-want.Score) > 2e-6 {
				t.Errorf("%q #%d: %v %v (%v), recorded %s %s %v (%v)", c.Q, i, r["kind"], r["label"], r["score"],
					want.Kind, want.Label, want.Score, want.Ranks)
			}
		}
	}
}

// TestAnchoredSearchFollowsTheData mirrors test_hybrid_search_runs_in_process_on_the_embedded_store on the default
// recipe: anchors, explanations, filters, prefixes, misspellings, budgets, validation and the follower.
func TestAnchoredSearchFollowsTheData(t *testing.T) {
	env, b := open(t)
	st, err := b.Status(env.Ctx)
	if err != nil || st["engine"] != "in-process" || st["documents"].(map[string]int)["entities"] == 0 {
		t.Fatal(st, err)
	}
	jid := checkAnchored(t, b)
	checkFactsOf(t, b, jid)
	checkTops(t, b, jid)
	checkBudgetAndRefusals(t, b)
	sim, err := b.Similar(env.Ctx, jid, 5, nil)
	if err != nil || len(sim) == 0 || sim[0]["id"] == jid {
		t.Fatal(sim, err)
	}
	if _, err := env.K.Store().Update(env.Ctx, knowledge.Entities, expr.Eq("id", jid), "",
		store.Row{"name": "Zenith Industrial"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Refresh(env.Ctx, true); err != nil {
		t.Fatal(err)
	}
	if top(t, b, search.Request{Q: "zenith", Kinds: []string{"entities"}})["id"] != jid {
		t.Fatal("the index follows the version log")
	}
}

// checkAnchored searches a name: anchored in Postgres, the entity first, with its explanation.
func checkAnchored(t *testing.T, b *search.Bound) string {
	r := must(t, b, search.Request{Q: "juniper retail", Trace: true})
	ents := r["by_kind"].(map[string]any)["entities"].([]map[string]any)
	if len(ents) == 0 || ents[0]["label"] != "Juniper Retail" {
		t.Fatal(ents)
	}
	if as := r["anchors"].([]map[string]any); len(as) == 0 || as[0]["name"] != "Juniper Retail" {
		t.Fatal("anchored in Postgres", as)
	}
	ex := ents[0]["explain"].(*search.Explain)
	if ex.Recipe != "default" || len(ex.Methods) == 0 || ex.Anchor == "" {
		t.Fatal(ex)
	}
	return ents[0]["id"].(string)
}

// checkFactsOf filters facts to one entity: each has evidence, both time axes and its path from the anchor.
func checkFactsOf(t *testing.T, b *search.Bound, jid string) {
	facts := must(t, b, search.Request{Q: "juniper retail", Kinds: []string{"facts"},
		Filters: map[string]map[string]any{"facts": {"ends": jid}}})["results"].([]map[string]any)
	if len(facts) == 0 || len(facts[0]["evidence"].([]map[string]any)) == 0 {
		t.Fatal(facts)
	}
	for _, f := range facts {
		if f["subject_id"] != jid && f["object_id"] != jid || f["tx_from"] == nil {
			t.Fatal(f)
		}
		if e := f["explain"].(*search.Explain); len(e.Path) == 0 {
			t.Fatal("a fact found from the anchor carries its path", e)
		}
	}
}

// top is the first result of a search.
func top(t *testing.T, b *search.Bound, req search.Request) map[string]any {
	rows := must(t, b, req)["results"].([]map[string]any)
	if len(rows) == 0 {
		t.Fatal("nothing for", req.Q)
	}
	return rows[0]
}

// checkTops checks prefixes, misspellings, passages and the schema.
func checkTops(t *testing.T, b *search.Bound, jid string) {
	if l := top(t, b, search.Request{Q: "junip", Kinds: []string{"entities"}, Mode: "lexical"})["label"]; l !=
		"Juniper Labs" && l != "Juniper Retail" {
		t.Fatal("a typed prefix finds the entity")
	}
	if top(t, b, search.Request{Q: "Junipr Retale", Kinds: []string{"entities"}, Mode: "vector"})["id"] != jid {
		t.Fatal("a misspelt name finds the entity")
	}
	if top(t, b, search.Request{Q: "custom roles", Kinds: []string{"chunks"}})["kind"] != "passage" {
		t.Fatal("passages")
	}
	if top(t, b, search.Request{Q: "plan", Kinds: []string{"schema"}})["label"] != "plan" {
		t.Fatal("schema")
	}
}

// checkBudgetAndRefusals checks the token budget and the requests that are refused.
func checkBudgetAndRefusals(t *testing.T, b *search.Bound) {
	all := must(t, b, search.Request{Q: "juniper", Limit: 50})["results"].([]map[string]any)
	small := must(t, b, search.Request{Q: "juniper", Limit: 50, BudgetTokens: 12})
	if n := len(small["results"].([]map[string]any)); n < 1 || n >= len(all) {
		t.Fatal("a budget keeps fewer results", n, len(all))
	}
	for _, bad := range []search.Request{{Q: "x", Kinds: []string{"nope"}},
		{Q: "x", When: search.When{ValidAt: "soon"}},
		{Q: "x", When: search.When{TxFrom: "2026-01-01"}}, {Q: "x", Mode: "fuzzy"}} {
		if _, err := b.Search(context.Background(), bad); !errors.Is(err, fault.ErrInvalid) {
			t.Fatal("refused", bad, err)
		}
	}
}

// must runs a search that has to succeed.
func must(t *testing.T, b *search.Bound, r search.Request) map[string]any {
	t.Helper()
	out, err := b.Search(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestSearchAtAPastPointOfTransactionTime mirrors test_search_at_a_past_point_of_transaction_time.
func TestSearchAtAPastPointOfTransactionTime(t *testing.T) {
	env, b := open(t)
	first := must(t, b, search.Request{Q: "juniper retail", Kinds: []string{"entities"}})
	jid := first["results"].([]map[string]any)[0]["id"]
	time.Sleep(5 * time.Millisecond)
	mid := bitemporal.Today()
	time.Sleep(5 * time.Millisecond)
	if _, err := env.K.Store().Update(env.Ctx, knowledge.Entities, expr.Eq("id", jid), "",
		store.Row{"name": "Zenith Industrial"}); err != nil {
		t.Fatal(err)
	}
	found := func(q string, w search.When) []string {
		rows := must(t, b, search.Request{Q: q, Kinds: []string{"entities"}, Mode: "lexical", When: w,
			Recipe: "flat"})["results"].([]map[string]any)
		var ids []string
		for _, r := range rows {
			ids = append(ids, r["id"].(string))
		}
		return ids
	}
	if got := found("zenith", search.When{}); len(got) == 0 || got[0] != jid {
		t.Fatal("read your own write at once", got)
	}
	if got := found("juniper retail", search.When{TxAt: mid}); len(got) == 0 || got[0] != jid {
		t.Fatal("what we believed before", got)
	}
	for _, id := range found("zenith", search.When{TxAt: mid}) {
		if id == jid {
			t.Fatal("the new name was not yet believed")
		}
	}
}
