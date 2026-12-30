// Tests of searches about a time, of the follower beside slow and large writes, and of what past indexes keep.

package search_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search/searchtest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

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
