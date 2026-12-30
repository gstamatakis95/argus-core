// Tests of the relay's lag: it is the time a change has waited, so it grows while the index cannot be written.

package search_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search/searchtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// flaky is an index that refuses writes while down is set.
type flaky struct {
	*docs.LocalIndex
	down atomic.Bool
}

// Put fails while the index is down.
func (f *flaky) Put(ctx context.Context, s port.Scope, kind string, docs []port.Doc) error {
	if f.down.Load() {
		return errors.New("the index is down")
	}
	return f.LocalIndex.Put(ctx, s, kind, docs)
}

// Replace fails while the index is down.
func (f *flaky) Replace(ctx context.Context, s port.Scope, kind string, docs []port.Doc) error {
	if f.down.Load() {
		return errors.New("the index is down")
	}
	return f.LocalIndex.Replace(ctx, s, kind, docs)
}

// lagOf runs the relay once, checks whether it failed and returns the lag it reports.
func lagOf(t *testing.T, env *searchtest.Env, svc *search.Service, fails bool) float64 {
	t.Helper()
	_, lag, err := svc.RelayOnce(env.Ctx)
	if (err != nil) != fails {
		t.Fatalf("relay: %v", err)
	}
	return lag
}

// TestLagGrowsWhileTheIndexIsDown takes the index away before the first build and again after it.
func TestLagGrowsWhileTheIndexIsDown(t *testing.T) {
	env := searchtest.Load(t)
	ix := &flaky{LocalIndex: docs.NewLocalIndex()}
	svc := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library, Index: ix})
	const wait = 30 * time.Millisecond
	for _, built := range []bool{false, true} {
		ix.down.Store(true)
		if built {
			if _, err := env.K.Store().Update(env.Ctx, knowledge.Entities, expr.Ge("id", ""), "",
				store.Row{"name": "Zenith Industrial"}); err != nil {
				t.Fatal(err)
			}
		}
		lagOf(t, env, svc, true)
		time.Sleep(wait)
		if lag := lagOf(t, env, svc, true); lag < wait.Seconds() || lag > 30 {
			t.Errorf("built %v: %v s behind after %v", built, lag, wait)
		}
		ix.down.Store(false)
		if lag := lagOf(t, env, svc, false); lag != 0 {
			t.Errorf("built %v: %v s behind once the index is back", built, lag)
		}
	}
}

// Tests of search on the dated world (tests/test_search.py): the hashing embedder, rank fusion, time filters, the
// flat recipe against the first version's answers, the anchored recipes, the follower and searches at a past point.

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
	e := docs.NewHashEmbedder(0)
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
	if sp := docs.Span("2026-01-01", nil); len(sp) != 1 || sp["gte"] != "2026-01-01" {
		t.Fatal(sp)
	}
	if docs.Span(nil, "2026-01-01")["lt"] != "2026-01-01" {
		t.Fatal("open start")
	}
	if _, ok := docs.Span("2026-05-01", "2026-01-01")["lt"]; ok || docs.Span("soon", nil)["gte"] != port.MinT {
		t.Fatal("bad input never breaks indexing")
	}
	tm := docs.Times(search.Doc{"created_at": "2026-01-01T10:00:00+00:00", "valid_from": "2026-01-01"})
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

// Tests of searches about a time, of the follower beside slow and large writes, and of what past indexes keep.

// asked is a document store that notes the time of every search and finds nothing.
type asked struct {
	documents.Store
	at []documents.At
}

// Search notes the time.
func (a *asked) Search(_ context.Context, _ scope.Scope, q documents.SearchQuery) ([]documents.Hit, error) {
	a.at = append(a.at, q.At)
	return nil, nil
}

// bind binds search to a world with another document store.
func bind(t *testing.T, env *searchtest.Env, st documents.Store) *search.Bound {
	t.Helper()
	b, err := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: docs.Reader{Store: st}}).For(env.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestDocumentsAreAskedForTheTimeOfTheSearch checks the point that the document store gets.
func TestDocumentsAreAskedForTheTimeOfTheSearch(t *testing.T) {
	env := searchtest.Load(t)
	a := &asked{Store: env.Library.Store}
	b := bind(t, env, a)
	const end = "2026-04-30T23:59:59.999999+00:00"
	for _, c := range []struct {
		w    search.When
		want documents.At
	}{
		{search.When{}, documents.At{}},
		{search.When{ValidAt: "2026-03"}, documents.At{Valid: "2026-03-01"}},
		{search.When{ValidFrom: "2026-03-01"}, documents.At{}},
		{search.When{ValidFrom: "2026-03-01", ValidTo: "2026-05"}, documents.At{Valid: end}},
		{search.When{ValidAt: "2026-06-01", ValidTo: "2026-05-01"}, documents.At{Valid: end}},
		{search.When{ValidAt: "2026-03-01", TxAt: "2026-07-01T10:00:00+02:00"},
			documents.At{Valid: "2026-03-01", Recorded: "2026-07-01T08:00:00.000000+00:00"}},
	} {
		a.at = nil
		must(t, b, search.Request{Q: "plan", Kinds: []string{"chunks"}, When: c.w})
		if !slices.Equal(a.at, []documents.At{c.want}) {
			t.Errorf("%+v: asked for %+v, want %+v", c.w, a.at, c.want)
		}
	}
}

// TestAStoreWithoutHistoryLeavesLaterDocumentsOut searches the test world, whose documents keep no history.
func TestAStoreWithoutHistoryLeavesLaterDocumentsOut(t *testing.T) {
	_, b := open(t)
	count := func(w search.When) int {
		rows := must(t, b, search.Request{Q: "juniper retail", Kinds: []string{"chunks", "documents"}, When: w,
			Recipe: "flat", Limit: 50})["results"].([]map[string]any)
		return len(rows)
	}
	if n := count(search.When{ValidAt: "2001-01-01"}); n != 0 {
		t.Errorf("%d passages from before the first document", n)
	}
	if n := count(search.When{ValidFrom: "2001-01-01", ValidTo: "2002-01-01"}); n != 0 {
		t.Errorf("%d passages in a period before the first document", n)
	}
	if all, late := count(search.When{}), count(search.When{ValidAt: "2090-01-01"}); all == 0 || late != all {
		t.Errorf("%d passages, %d of them at a late day", all, late)
	}
}

// TestSearchRefusesDatesOffTheCalendar checks that a bad date is the caller's mistake, and that a month is a time.
func TestSearchRefusesDatesOffTheCalendar(t *testing.T) {
	_, b := open(t)
	for _, at := range []string{"2026-13", "2026-02-30", "0000-01-01"} {
		_, err := b.Search(context.Background(), search.Request{Q: "x", When: search.When{ValidAt: at}})
		if !errors.Is(err, fault.ErrInvalid) {
			t.Errorf("%s: %v", at, err)
		}
	}
	must(t, b, search.Request{Q: "juniper retail", When: search.When{ValidAt: "2026-05", TxAt: "2026-07"}})
}

// named tells whether a lexical search finds an entity.
func named(t *testing.T, b *search.Bound, q, id string, w search.When) bool {
	t.Helper()
	rows := must(t, b, search.Request{Q: q, Kinds: []string{"entities"}, Mode: "lexical", Recipe: "flat",
		When: w})["results"].([]map[string]any)
	return slices.ContainsFunc(rows, func(r map[string]any) bool { return r["id"] == id })
}

// rename gives an entity another name.
func rename(ctx context.Context, env *searchtest.Env, id, name string) error {
	_, err := env.K.Store().Update(ctx, knowledge.Entities, expr.Eq("id", id), "", store.Row{"name": name})
	return err
}

// twoOf are the ids of two entities.
func twoOf(t *testing.T, env *searchtest.Env) (string, string) {
	t.Helper()
	rows, err := env.K.Store().RawRows(env.Ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("id")}, Limit: 2})
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	return store.Str(rows[0], "id"), store.Str(rows[1], "id")
}

// TestTheFollowerSeesASlowWrite commits an action behind changes that began after it and were indexed before it ended.
func TestTheFollowerSeesASlowWrite(t *testing.T) {
	env, b := open(t)
	slow, fast := twoOf(t, env)
	st := env.K.Store()
	must(t, b, search.Request{Q: "x"})
	wrote, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ctx := st.Acting(env.Ctx, "human", "ann", "slow", true)
		done <- st.InTx(ctx, func(ctx context.Context) error {
			err := rename(ctx, env, slow, "Quetzalcoatl Slow")
			close(wrote)
			<-release
			return err
		})
	}()
	<-wrote
	others := make(chan error, 1)
	go func() {
		err := rename(env.Ctx, env, fast, "Xylophone Fast")
		if err == nil {
			_, err = b.Refresh(env.Ctx, false)
		}
		others <- err
	}()
	time.Sleep(200 * time.Millisecond)
	close(release)
	if err := errors.Join(<-done, <-others); err != nil {
		t.Fatal(err)
	}
	if !named(t, b, "xylophone", fast, search.When{}) || !named(t, b, "quetzalcoatl", slow, search.When{}) {
		t.Error("the index misses a write")
	}
}

// TestTheFollowerReadsALargeActionToItsEnd changes more rows at one transaction time than one page holds, then deletes
// them, which only closes versions.
func TestTheFollowerReadsALargeActionToItsEnd(t *testing.T) {
	env, b := open(t)
	id, _ := twoOf(t, env)
	st := env.K.Store()
	must(t, b, search.Request{Q: "x"})
	rows := make([]store.Row, 4100)
	for i := range rows {
		rows[i] = store.Row{"key": fmt.Sprintf("k%d", i), "value": i}
	}
	act := func(fn func(ctx context.Context) error) {
		t.Helper()
		if err := st.InTx(st.Acting(env.Ctx, "human", "ann", "large", true), fn); err != nil {
			t.Fatal(err)
		}
	}
	act(func(ctx context.Context) error {
		return errors.Join(st.InsertMany(ctx, store.KV, rows), rename(ctx, env, id, "Quetzalcoatl"))
	})
	if !named(t, b, "quetzalcoatl", id, search.When{}) {
		t.Error("a rename in a large action is missed")
	}
	act(func(ctx context.Context) error {
		_, err := st.Delete(ctx, store.KV, expr.Ge("key", "k"))
		_, gone := st.Delete(ctx, knowledge.Entities, expr.Eq("id", id))
		return errors.Join(err, gone)
	})
	if named(t, b, "quetzalcoatl", id, search.When{}) {
		t.Error("a deletion in a large action is missed")
	}
}

// TestATimeToComeIsNotKept searches as of tomorrow, writes and searches again.
func TestATimeToComeIsNotKept(t *testing.T) {
	env, b := open(t)
	id, _ := twoOf(t, env)
	w := search.When{TxAt: bitemporal.Micros(time.Now().Add(24 * time.Hour))}
	if named(t, b, "quetzalcoatl", id, w) {
		t.Fatal("found before it was written")
	}
	if err := rename(env.Ctx, env, id, "Quetzalcoatl"); err != nil {
		t.Fatal(err)
	}
	if !named(t, b, "quetzalcoatl", id, w) {
		t.Error("a write is hidden by an index that was kept")
	}
}

// TestASearchOfThePastStartsFromTheNamesOfThen gives an entity another name. The new one anchors a search of today
// only, the old one a search of the past, whether the request or the context says so.
func TestASearchOfThePastStartsFromTheNamesOfThen(t *testing.T) {
	env, b := open(t)
	id, other := twoOf(t, env)
	if err := rename(env.Ctx, env, id, "Quetzalcoatl"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	then := bitemporal.Point{TxAt: bitemporal.Today()}
	time.Sleep(5 * time.Millisecond)
	for id, name := range map[string]string{id: "Xylophone", other: "Xylophones"} {
		if err := rename(env.Ctx, env, id, name); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		q    string
		ctx  context.Context
		w    search.When
		want bool
	}{{"xylophone", env.Ctx, search.When{}, true}, {"quetzalcoatl", env.Ctx, search.When{}, false},
		{"xylophone", env.Ctx, search.When{TxAt: then.TxAt}, false},
		{"quetzalcoatl", env.Ctx, search.When{TxAt: then.TxAt}, true},
		{"xylophone", store.WithView(env.Ctx, then), search.When{}, false},
		{"quetzalcoatl", store.WithView(env.Ctx, then), search.When{}, true}} {
		out, err := b.Search(c.ctx, search.Request{Q: c.q, When: c.w})
		if err != nil {
			t.Fatal(err)
		}
		if got := len(out["anchors"].([]map[string]any)) > 0; got != c.want {
			t.Errorf("%s at %+v starts from %v", c.q, c.w, out["anchors"])
		}
	}
}

// TestAnEntityIsIndexedTheSameAlone builds the document of each entity by itself and with all others.
func TestAnEntityIsIndexedTheSameAlone(t *testing.T) {
	env, b := open(t)
	all, err := b.P.Build(env.Ctx, "entities", nil)
	if err != nil || len(all) == 0 {
		t.Fatal(all, err)
	}
	for _, d := range all {
		one, err := b.P.Build(env.Ctx, "entities", []string{d.Str("id")})
		if err != nil || len(one) != 1 || !reflect.DeepEqual(one[0], d) {
			t.Errorf("alone %v, with the others %v: %v", one, d, err)
		}
	}
}

// TestTheWalkOfTodayLeavesOutWhatHasNotBegun dates a fact into the future. A walk from its subject does not take it.
func TestTheWalkOfTodayLeavesOutWhatHasNotBegun(t *testing.T) {
	env, _ := open(t)
	st := env.K.Store()
	g := search.RowGraph{St: st}
	facts, err := st.RawRows(env.Ctx, knowledge.Assertions, store.Query{Where: expr.And(expr.Eq("status", "committed"),
		expr.NotNull("object_id"), expr.IsNull("valid_to")), Limit: 1})
	if err != nil || len(facts) != 1 {
		t.Fatal(facts, err)
	}
	id, from := store.Str(facts[0], "id"), []string{store.Str(facts[0], "subject_id")}
	for _, c := range []struct {
		begins time.Duration
		want   bool
	}{{-time.Hour, true}, {48 * time.Hour, false}} {
		if _, err := st.Update(env.Ctx, knowledge.Assertions, expr.Eq("id", id), "",
			store.Row{"valid_from": bitemporal.Micros(time.Now().Add(c.begins))}); err != nil {
			t.Fatal(err)
		}
		r, err := g.Expand(env.Ctx, from, bitemporal.Point{}, 1, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := r.Facts[id]; ok != c.want {
			t.Errorf("begins in %v: walked %v", c.begins, ok)
		}
	}
}

// embeds counts the texts that are embedded.
type embeds struct {
	search.Embedder
	n int
}

// Embed counts.
func (e *embeds) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	e.n += len(texts)
	return e.Embedder.Embed(ctx, texts)
}

// TestThePastIsIndexedOnce searches at one moment long ago again after an upload, at a moment to come, and at the first
// one after a purge. Only the first and the last embed what the scope held.
func TestThePastIsIndexedOnce(t *testing.T) {
	env := searchtest.Load(t)
	lib := documents.NewMemory()
	b := bind(t, env, &asked{Store: lib})
	e := &embeds{Embedder: b.P.Embedder}
	b.P.Embedder = e
	old := store.Backdated(env.Ctx, "seed", "2021-01-01T00:00:00.000000+00:00")
	if _, err := env.K.Store().Insert(old, knowledge.Entities, store.Row{"id": "ent_old", "name": "Quetzalcoatl",
		"status": "active"}); err != nil {
		t.Fatal(err)
	}
	must(t, b, search.Request{Q: "x"})
	look := func(what, at string, indexed bool) {
		t.Helper()
		before := e.n
		if !named(t, b, "quetzalcoatl", "ent_old", search.When{TxAt: at}) {
			t.Errorf("%s: not found", what)
		}
		if got := e.n > before; got != indexed {
			t.Errorf("%s: %d texts embedded", what, e.n-before)
		}
	}
	look("the first look", "2022-01-01", true)
	lib.Put(env.K.Store().Scope(), documents.Input{SourceRef: "new", Body: "new"})
	look("after an upload", "2022-01-01", false)
	look("a moment to come", "2099-01-01", false)
	n, err := env.K.Store().Redact(env.Ctx, expr.Eq("id", "ent_old"), func(_ string, d map[string]any) (map[string]any,
		[]string) {
		return d, nil
	})
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	must(t, b, search.Request{Q: "x"})
	look("after a purge", "2022-01-01", true)
}

// TestARefreshIsNotHeldUpByASlowWrite keeps a write open: a search answers from the index as it is, and finds what was
// written beside it once the write is over.
func TestARefreshIsNotHeldUpByASlowWrite(t *testing.T) {
	env, b := open(t)
	slow, fast := twoOf(t, env)
	st := env.K.Store()
	if st.DB().Engine() == "memory" {
		t.Skip("writers take turns in memory")
	}
	must(t, b, search.Request{Q: "x"})
	wrote, finish, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- st.InTx(env.Ctx, func(ctx context.Context) error {
			err := rename(ctx, env, slow, "Quetzalcoatl")
			close(wrote)
			<-finish
			return err
		})
	}()
	<-wrote
	if err := rename(env.Ctx, env, fast, "Xylophone"); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	for range 5 {
		must(t, b, search.Request{Q: "x"})
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("five searches took %v beside a slow write", took)
	}
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	both := func() bool {
		return named(t, b, "xylophone", fast, search.When{}) && named(t, b, "quetzalcoatl", slow, search.When{})
	}
	for end := time.Now().Add(5 * time.Second); !both(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the index never caught up")
		}
	}
}

// Tests of facts about things that nothing links to what a question names, and of the passages that places are in.

// TestAskFindsFactsNothingLinksToTheName asks with the name of a thing that no fact links to anything and the words of
// other facts. The recipe of Ask finds those facts, the standard one keeps to the neighbourhood, which has none.
func TestAskFindsFactsNothingLinksToTheName(t *testing.T) {
	env, b := open(t)
	if _, err := env.K.Store().Insert(env.Ctx, knowledge.Entities, store.Row{"id": "ent_alone",
		"name": "Quetzalcoatl", "norm": "quetzalcoatl", "status": "active"}); err != nil {
		t.Fatal(err)
	}
	for recipe, found := range map[string]bool{"ask": true, "default": false} {
		got := must(t, b, search.Request{Q: "Quetzalcoatl seat count", Kinds: []string{"facts"}, Recipe: recipe,
			Trace: true})
		if as := got["anchors"].([]map[string]any); len(as) != 1 || as[0]["id"] != "ent_alone" {
			t.Fatal("the walk starts from the name", as)
		}
		if n := len(got["results"].([]map[string]any)); (n > 0) != found {
			t.Errorf("%s: %d facts", recipe, n)
		}
	}
}

// TestPassagesAtPlaces finds the passage around a place once, in the order asked, and leaves out what is not there.
func TestPassagesAtPlaces(t *testing.T) {
	env, b := open(t)
	c := env.World.Chunks
	doc, other := c[1]["doc_id"].(string), c[0]["doc_id"].(string)
	got, err := b.P.X.PassagesAt(env.Ctx, []search.Place{{DocID: doc}, {DocID: "doc_none"}, {DocID: other},
		{DocID: doc}, {DocID: other, Start: 1 << 20}})
	if err != nil || len(got) != 2 || got[0]["doc_id"] != doc || got[1]["doc_id"] != other || got[0]["text"] == "" {
		t.Fatal(got, err)
	}
}
