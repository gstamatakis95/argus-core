// Tests of searches about a time, of the follower beside slow and large writes, and of what past indexes keep.

package search_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/docs"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/search"
	"github.com/gstamatakis95/argus-core/internal/search/searchtest"
	"github.com/gstamatakis95/argus-core/ports/documents"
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
		if !errors.Is(err, search.ErrInvalid) {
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
