// Periods and cancellations: what a source says about itself, what others do to it, in whatever order they arrive.

package ingest

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// entry is a source of a test: when it is from, how long it holds and what it cancels.
type entry struct {
	ref, date, from, to string
	cancels             []any
}

// meta is the metadata of an entry.
func (e entry) meta() map[string]any {
	m := map[string]any{"date": e.date, "valid_from": e.from, "valid_to": e.to}
	if e.cancels != nil {
		m["cancels"] = e.cancels
	}
	return m
}

// put stores an entry and returns its id.
func (e *env) put(t *testing.T, s scope.Scope, x entry, body string) string {
	t.Helper()
	return must(must(e.g.For(e.ctx, s)).Ingest(e.ctx, parse.RawDoc{SourceRef: x.ref, SourceType: "entry", Title: x.ref,
		Body: body, Meta: x.meta()}))
}

// periods maps the sources of a scope to the period of their newest document.
func (e *env) periods(t *testing.T, s scope.Scope) map[string]documents.Period {
	t.Helper()
	out := map[string]documents.Period{}
	for _, d := range must(e.g.Library().List(e.ctx, s, documents.Query{Current: true})) {
		out[d.SourceRef] = d.Period
	}
	return out
}

// void is a cancellation that takes a source back.
func void(ref string) map[string]any {
	return map[string]any{"ref": ref, "void": true}
}

// orders lists every order of some entries.
func orders(xs []entry) [][]entry {
	if len(xs) < 2 {
		return [][]entry{xs}
	}
	var out [][]entry
	for i, x := range xs {
		rest := slices.Delete(slices.Clone(xs), i, i+1)
		for _, o := range orders(rest) {
			out = append(out, append([]entry{x}, o...))
		}
	}
	return out
}

// TestCancellationsDoNotDependOnTheOrder stores entries in every order and expects the same periods each time.
func TestCancellationsDoNotDependOnTheOrder(t *testing.T) {
	e := open(t)
	for name, c := range map[string]struct {
		in   []entry
		want map[string]documents.Period
	}{
		"its own period": {[]entry{{ref: "a", date: "2024-01-10", from: "2024-02", to: "2024-05-01T00:00:00Z"}},
			map[string]documents.Period{"a": {From: "2024-02-01", To: "2024-05-01"}}},
		"a chain of replacements": {[]entry{{ref: "a", date: "2024-01-01"},
			{ref: "b", date: "2024-02-01", cancels: []any{"a"}}, {ref: "c", date: "2024-03-01", cancels: []any{"b"}}},
			map[string]documents.Period{"a": {Ended: "2024-02-01"}, "b": {Ended: "2024-03-01"}, "c": {}}},
		"a day of its own": {[]entry{{ref: "a", date: "2024-01-01"},
			{ref: "b", date: "2024-02-01", cancels: []any{map[string]any{"ref": "a", "from": "2024-02-15"}}}},
			map[string]documents.Period{"a": {Ended: "2024-02-15"}, "b": {}}},
		"the earliest day counts": {[]entry{{ref: "a", date: "2024-01-01"},
			{ref: "b", date: "2024-03-01", cancels: []any{"a"}}, {ref: "c", date: "2024-02-01", cancels: []any{"a"}}},
			map[string]documents.Period{"a": {Ended: "2024-02-01"}, "b": {}, "c": {}}},
		"a cancellation that is taken back": {[]entry{{ref: "a", date: "2024-01-01"},
			{ref: "b", date: "2024-02-01", cancels: []any{"a"}},
			{ref: "c", date: "2024-02-02", cancels: []any{void("b")}}},
			map[string]documents.Period{"a": {}, "b": {Void: true}, "c": {}}},
		"taken back twice": {[]entry{{ref: "a", date: "2024-01-01"},
			{ref: "b", date: "2024-02-01", cancels: []any{void("a")}},
			{ref: "c", date: "2024-02-02", cancels: []any{void("b")}}, {ref: "d", date: "2024-02-03",
				cancels: []any{void("c")}}},
			map[string]documents.Period{"a": {Void: true}, "b": {}, "c": {Void: true}, "d": {}}},
	} {
		for i, order := range orders(c.in) {
			s := scope.Scope{Tenant: "periods", Namespace: fmt.Sprintf("%x-%d", name[:3], i)}
			for _, x := range order {
				e.put(t, s, x, "The text of "+x.ref)
			}
			got := e.periods(t, s)
			for ref, want := range c.want {
				if got[ref] != want {
					t.Errorf("%s, order %d: %s is %+v, want %+v", name, i, ref, got[ref], want)
				}
			}
		}
	}
}

// TestPeriodsFollowEveryChange makes random changes and compares the periods with those of the same sources stored
// once in a fresh scope.
func TestPeriodsFollowEveryChange(t *testing.T) {
	e := open(t)
	for seed := range uint64(12) {
		r := rand.New(rand.NewPCG(seed, 1))
		live, fresh := scope.Scope{Tenant: "live", Namespace: fmt.Sprint(seed)},
			scope.Scope{Tenant: "fresh", Namespace: fmt.Sprint(seed)}
		now, ids, text := map[string]entry{}, map[string]string{}, map[string]string{}
		for step := range 40 {
			n := r.IntN(8)
			x := entry{ref: fmt.Sprintf("e%d", n), date: fmt.Sprintf("2024-01-%02d", 1+n*3)}
			if _, there := now[x.ref]; there && r.IntN(4) == 0 {
				must(must(e.g.For(e.ctx, live)).DeleteDocument(e.ctx, ids[x.ref], "", "", false))
				delete(now, x.ref)
				continue
			}
			for range r.IntN(3) {
				if n == 0 {
					break
				}
				x.cancels = append(x.cancels, map[string]any{"ref": fmt.Sprintf("e%d", r.IntN(n)),
					"void": r.IntN(2) == 0})
			}
			if text[x.ref] == "" || r.IntN(2) == 0 {
				text[x.ref] = fmt.Sprint("text ", step)
			}
			ids[x.ref], now[x.ref] = e.put(t, live, x, text[x.ref]), x
		}
		for ref, x := range now {
			e.put(t, fresh, x, text[ref])
		}
		got, want := e.periods(t, live), e.periods(t, fresh)
		for ref := range now {
			if got[ref] != want[ref] {
				t.Errorf("seed %d: %s is %+v, want %+v", seed, ref, got[ref], want[ref])
			}
		}
	}
}

// TestTheFeedTellsOfPeriods checks that a cancelled document is announced once, and that a source which comes again
// with the same text and another period keeps its id.
func TestTheFeedTellsOfPeriods(t *testing.T) {
	e := open(t)
	a := e.put(t, scope.Default, entry{ref: "a", date: "2024-01-01"}, "one")
	b := entry{ref: "b", date: "2024-02-01", cancels: []any{"a"}}
	id := e.put(t, scope.Default, b, "two")
	if again := e.put(t, scope.Default, b, "two"); again != id {
		t.Errorf("the same entry again is %s, not %s", again, id)
	}
	b.to = "2024-06-01"
	if again := e.put(t, scope.Default, b, "two"); again != id {
		t.Errorf("another period makes a new document %s", again)
	}
	var got [][2]string
	for _, c := range must(e.g.Library().Changes(e.ctx, scope.Default, "", 0)) {
		got = append(got, [2]string{c.Kind, c.DocID})
	}
	want := [][2]string{{documents.Put, a}, {documents.Put, id}, {documents.Timed, a}, {documents.Timed, id}}
	if !slices.Equal(got, want) {
		t.Errorf("the feed says %v, want %v", got, want)
	}
}

// TestSearchKnowsPeriods asks for passages of a day: a cancelled entry is found before its end and one that was taken
// back is never found.
func TestSearchKnowsPeriods(t *testing.T) {
	e := open(t)
	a := e.put(t, scope.Default, entry{ref: "a", date: "2024-01-01"}, "The harbour is open.")
	e.put(t, scope.Default, entry{ref: "x", date: "2024-01-01"}, "The harbour is haunted.")
	find := func(day string) []string {
		out := []string{}
		for _, h := range must(e.g.Library().Search(e.ctx, scope.Default, documents.SearchQuery{Text: "harbour",
			Methods: []string{documents.Lexical}, At: documents.At{Valid: day}})) {
			out = append(out, h.Document.ID)
		}
		slices.Sort(out)
		return out
	}
	if got := find("2024-03-01"); len(got) != 2 {
		t.Fatalf("before the cancellation: %v", got)
	}
	b := e.put(t, scope.Default, entry{ref: "b", date: "2024-02-01", cancels: []any{"a", void("x")}},
		"The harbour is closed.")
	for day, want := range map[string][]string{"2023-12-31": {}, "2024-01-15": {a}, "2024-02-01": {b},
		"2024-03-01": {b}} {
		if got := find(day); !slices.Equal(got, want) {
			t.Errorf("on %s: %v, want %v", day, got, want)
		}
	}
}

// TestCancellersAtOnce stores entries that cancel each other from many goroutines.
func TestCancellersAtOnce(t *testing.T) {
	e := open(t)
	const n = 24
	errs := make(chan error, n)
	for i := range n {
		go func() {
			x := entry{ref: fmt.Sprintf("e%02d", i), date: fmt.Sprintf("2024-01-%02d", i+1)}
			if i > 0 {
				x.cancels = []any{fmt.Sprintf("e%02d", i-1)}
			}
			_, err := e.g.Ingest(e.ctx, parse.RawDoc{SourceRef: x.ref, SourceType: "entry", Title: x.ref,
				Body: "text of " + x.ref, Meta: x.meta()})
			errs <- err
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	for ref, p := range e.periods(t, scope.Default) {
		var i int
		must(fmt.Sscanf(ref, "e%d", &i))
		if want := fmt.Sprintf("2024-01-%02d", i+2); i < n-1 && p.Ended != want {
			t.Errorf("%s ends %q, want %s", ref, p.Ended, want)
		}
	}
}
