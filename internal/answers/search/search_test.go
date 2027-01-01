// Tests of the relay's lag: it is the time a change has waited, so it grows while the index cannot be written.

package search_test

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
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

// Tests of search on the dated world: the hashing embedder, rank fusion, time filters, the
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
			Ranking: &settingsv1.Ranking{Recipe: new("flat")}})["results"].([]map[string]any)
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

// TestAStoreWithoutHistoryLeavesLaterDocumentsOut searches the test world, whose documents keep no history.
func TestAStoreWithoutHistoryLeavesLaterDocumentsOut(t *testing.T) {
	_, b := open(t)
	count := func(w search.When) int {
		rows := must(t, b, search.Request{Q: "juniper retail", Kinds: []string{"chunks", "documents"}, When: w,
			Ranking: &settingsv1.Ranking{Recipe: new("flat")}, Limit: 50})["results"].([]map[string]any)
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
	rows := must(t, b, search.Request{Q: q, Kinds: []string{"entities"}, Mode: "lexical",
		Ranking: &settingsv1.Ranking{Recipe: new("flat")}, When: w})["results"].([]map[string]any)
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

// ranked opens the gold graph for searches with a ranking, and gives the name of the entity with the most facts.
func ranked(t *testing.T) (*search.Bound, context.Context, string) {
	t.Helper()
	env := searchtest.Load(t)
	svc := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library})
	b, err := svc.For(env.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	ents, err := env.K.Store().Rows(env.Ctx, knowledge.Entities, store.Query{})
	if err != nil || len(ents) == 0 {
		t.Fatal(len(ents), err)
	}
	facts, err := env.K.Store().Rows(env.Ctx, knowledge.Assertions, store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]int{}
	for _, f := range facts {
		has[store.Str(f, "subject_id")]++
	}
	most := slices.MaxFunc(ents, func(x, y map[string]any) int {
		return cmp.Or(cmp.Compare(has[store.Str(x, "id")], has[store.Str(y, "id")]),
			cmp.Compare(store.Str(x, "id"), store.Str(y, "id")))
	})
	return b, env.Ctx, store.Str(most, "name")
}

// TestARankingTunesTheWalk sets each part of a ranking for one search: the request wins over the recipe, and what it
// does not name stays.
func TestARankingTunesTheWalk(t *testing.T) {
	b, ctx, name := ranked(t)
	find := func(k *settingsv1.Ranking) (found, anchors int, methods []string, used *settingsv1.Ranking) {
		t.Helper()
		res, err := b.Search(ctx, search.Request{Q: name, Kinds: []string{"entities"},
			Limit: 200, Trace: true, Ranking: k})
		if err != nil {
			t.Fatal(err)
		}
		tr := res["trace"].(map[string]any)
		for _, r := range tr["retrievers"].([]map[string]any) {
			methods = append(methods, r["retriever"].(string))
		}
		return len(res["results"].([]map[string]any)), len(res["anchors"].([]map[string]any)), methods,
			tr["ranking"].(*settingsv1.Ranking)
	}
	one := new(int32(1))
	near, from, _, used := find(&settingsv1.Ranking{MaxHops: new(int32(0)), Anchors: one})
	if near != 1 || from != 1 || used.GetMaxHops() != 0 || used.GetFanOut() != 50 || used.GetRecipe() != "default" {
		t.Errorf("without a hop: %d from %d, %v", near, from, used)
	}
	far, _, methods, _ := find(&settingsv1.Ranking{MaxHops: new(int32(6)), Anchors: one})
	if far <= near || slices.Contains(methods, "graph") {
		t.Errorf("six hops find %d, none %d, %v", far, near, methods)
	}
	if narrow, _, _, _ := find(&settingsv1.Ranking{MaxHops: one, Anchors: one, FanOut: one}); narrow > 2 {
		t.Errorf("one link out of one entity reaches %d", narrow)
	}
	if _, from, _, _ := find(&settingsv1.Ranking{Anchors: new(int32(0))}); from != 0 {
		t.Errorf("starts from %d", from)
	}
	if all, _, _, _ := find(&settingsv1.Ranking{MaxHops: new(int32(0)), KeepNear: new("none")}); all <= near {
		t.Errorf("nothing is left out, and %d are found", all)
	}
	if _, _, m, _ := find(&settingsv1.Ranking{GraphWeight: new(0.5)}); !slices.Contains(m, "graph") {
		t.Errorf("being close does not count: %v", m)
	}
}

// TestAskedForAllTheWorkStaysTheSame gives a number of candidates and a high limit: the limit shows more of what was
// looked at, and does not look at more. It asks for a name of its own, since which entity is first depends on the
// store, and that one may have no more than two facts.
func TestAskedForAllTheWorkStaysTheSame(t *testing.T) {
	b, ctx, _ := ranked(t)
	hits := func(k *settingsv1.Ranking) (most int) {
		t.Helper()
		res, err := b.Search(ctx, search.Request{Q: "Juniper Labs", Kinds: []string{"facts"},
			Limit: 200, Trace: true, Ranking: k})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res["trace"].(map[string]any)["retrievers"].([]map[string]any) {
			most = max(most, r["hits"].(int))
		}
		return most
	}
	if few := hits(&settingsv1.Ranking{Candidates: new(int32(2))}); few != 2 {
		t.Errorf("each method brings %d, asked for 2", few)
	}
	if all := hits(nil); all <= 2 {
		t.Errorf("a limit of 200 is filled with %d", all)
	}
}

// TestARankingOutOfRange refuses values that no search can have.
func TestARankingOutOfRange(t *testing.T) {
	b, ctx, _ := ranked(t)
	for _, k := range []*settingsv1.Ranking{{MaxHops: new(int32(7))}, {FanOut: new(int32(0))}, {KeepNear: new("x")},
		{GraphWeight: new(3.0)}, {Candidates: new(int32(0))}, {Recipe: new("x")}, {VectorWeight: new(math.NaN())}} {
		if _, err := b.Search(ctx, search.Request{Q: "x", Ranking: k}); !errors.Is(err, fault.ErrInvalid) {
			t.Errorf("%v: %v", k, err)
		}
	}
}

// TestATraceShowsTheWork times each step of a search, lists who the walk reached and over which fact, and says at which
// place a result stood before the reranker.
func TestATraceShowsTheWork(t *testing.T) {
	b, ctx, name := ranked(t)
	res, err := b.Search(ctx, search.Request{Q: name, Limit: 50, Trace: true,
		Ranking: &settingsv1.Ranking{MaxHops: new(int32(2)), Recipe: new("ask")}})
	if err != nil {
		t.Fatal(err)
	}
	tr := res["trace"].(map[string]any)
	var steps []string
	for _, s := range tr["steps"].([]map[string]any) {
		steps = append(steps, s["step"].(string))
	}
	if !slices.Equal(steps, []string{"question", "graph", "find", "join", "rerank"}) {
		t.Errorf("steps %v", steps)
	}
	walk := tr["walk"].(map[string]any)
	hops := map[int]int{}
	for _, n := range walk["nodes"].([]map[string]any) {
		h := n["hops"].(int)
		hops[h]++
		if (h == 0) != (n["from"] == nil) || (h == 0) != (n["fact"] == nil) {
			t.Errorf("a node %d links away: %v", h, n)
		}
	}
	for h, n := range walk["entities"].([]int) {
		if hops[h] != n {
			t.Errorf("%d links away: %d entities, %d nodes", h, n, hops[h])
		}
	}
	rows := res["results"].([]map[string]any)
	if len(rows) == 0 || rows[0]["joined"].(int) < 1 {
		t.Errorf("no place before the reranker: %v", rows)
	}
}

// slow is an index that answers, or takes what is written, only when the caller gives up or the gate opens.
type slow struct {
	*docs.LocalIndex
	reads, writes chan struct{} // nil for no wait
}

// pass waits for a gate.
func pass(ctx context.Context, gate chan struct{}) error {
	if gate == nil {
		return nil
	}
	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Rank waits before it ranks.
func (x *slow) Rank(ctx context.Context, s port.Scope, q port.Query) (port.Ranked, error) {
	if err := pass(ctx, x.reads); err != nil {
		return port.Ranked{}, fault.Away(err, "search does not answer")
	}
	return x.LocalIndex.Rank(ctx, s, q)
}

// Replace waits before it writes.
func (x *slow) Replace(ctx context.Context, s port.Scope, kind string, ds []port.Doc) error {
	if err := pass(ctx, x.writes); err != nil {
		return err
	}
	return x.LocalIndex.Replace(ctx, s, kind, ds)
}

// over binds the dated world to an index.
func over(t *testing.T, ix search.Index) (context.Context, *search.Bound) {
	t.Helper()
	env := searchtest.Load(t)
	b, err := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library, Index: ix}).For(env.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	return env.Ctx, b
}

// TestASearchRunsOutOfTime says so in words, whatever the index made of it, and leaves a caller who went away alone.
func TestASearchRunsOutOfTime(t *testing.T) {
	ctx, b := over(t, &slow{LocalIndex: docs.NewLocalIndex(), reads: make(chan struct{})})
	req := search.Request{Q: "Juniper", Kinds: []string{"facts"}, Timeout: 20 * time.Millisecond}
	_, err := b.Search(ctx, req)
	if !errors.Is(err, fault.ErrTimeout) || !strings.Contains(fault.Says(err), "20 milliseconds") {
		t.Errorf("out of time: %v", err)
	}
	gone, leave := context.WithCancel(ctx)
	time.AfterFunc(20*time.Millisecond, leave)
	req.Timeout = time.Minute
	if _, err := b.Search(gone, req); !errors.Is(err, context.Canceled) || errors.Is(err, fault.ErrTimeout) {
		t.Errorf("the caller left: %v", err)
	}
}

// TestTheIndexIsBuiltAfterASearchGaveUp goes on with the work that a search did not wait for, so that the next one
// finds it done.
func TestTheIndexIsBuiltAfterASearchGaveUp(t *testing.T) {
	gate := make(chan struct{})
	ctx, b := over(t, &slow{LocalIndex: docs.NewLocalIndex(), writes: gate})
	req := search.Request{Q: "Juniper", Kinds: []string{"facts"}, Timeout: 20 * time.Millisecond}
	for range 2 {
		if _, err := b.Search(ctx, req); !errors.Is(err, fault.ErrTimeout) {
			t.Fatalf("while the index is built: %v", err)
		}
	}
	close(gate)
	req.Timeout = 30 * time.Second
	out, err := b.Search(ctx, req)
	if err != nil || len(out["results"].([]map[string]any)) == 0 {
		t.Errorf("once it is built: %v %v", out, err)
	}
}
