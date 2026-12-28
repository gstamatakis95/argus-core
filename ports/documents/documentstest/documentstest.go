// Package documentstest is the contract of a document store (ports/documents.Store) as tests: every store that the
// knowledge base may read from passes Run. A test that needs something the store says it cannot do is skipped.
package documentstest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Harness is a store under test with the two writes the contract needs.
type Harness struct {
	Store documents.Store
	// Put stores a text and returns its document id. Paragraphs are separated by empty lines.
	Put func(ctx context.Context, s documents.Scope, ref, title, date, body string) (string, error)
	// Delete removes every revision of a document's source.
	Delete func(ctx context.Context, s documents.Scope, id string, purge bool) error
}

const (
	first  = "Acme runs on the Summit plan.\n\nRenewal is due in März."
	second = "Acme runs on the Launch plan.\n\nRenewal is due in März."
	other  = "Globex asked for bulk export."
)

// here and there are two scopes that must not see each other.
var (
	here  = scope.Scope{Tenant: "doctest", Namespace: "here"}
	there = scope.Scope{Tenant: "doctest", Namespace: "there"}
)

// Run runs the contract against the stores that open makes, a fresh one for each test.
func Run(t *testing.T, open func(t *testing.T) Harness) {
	for _, c := range []struct {
		name string
		run  func(t *testing.T, h Harness)
	}{{"get", testGet}, {"list", testList}, {"passages", testPassages}, {"revisions", testRevisions},
		{"scopes", testScopes}, {"changes", testChanges}, {"compare", testCompare}, {"history", testHistory},
		{"check", testCheck}, {"search", testSearch}} {
		t.Run(c.name, func(t *testing.T) { c.run(t, open(t)) })
	}
}

// must fails the test on an error.
func must[T any](t *testing.T, v T, err error) T {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// put stores a text.
func (h Harness) put(t *testing.T, s documents.Scope, ref, title, date, body string) string {
	t.Helper()
	id, err := h.Put(context.Background(), s, ref, title, date, body)
	return must(t, id, err)
}

// ids lists the ids of documents.
func ids(docs []documents.Document) []string {
	out := []string{}
	for _, d := range docs {
		out = append(out, d.ID)
	}
	return out
}

// testGet reads a document back and asks for one that does not exist.
func testGet(t *testing.T, h Harness) {
	ctx := context.Background()
	if h.Store.Name() == "" {
		t.Error("a store has a name")
	}
	id := h.put(t, here, "call-1", "First call", "2026-03-01", first)
	got, err := h.Store.Get(ctx, here, id, documents.At{})
	d := must(t, got, err)
	if d.ID != id || d.SourceRef != "call-1" || d.Title != "First call" || d.Body != first || d.Date != "2026-03-01" ||
		d.Superseded || d.Stamp == "" || d.CreatedAt == "" {
		t.Errorf("document %+v", d)
	}
	if again := h.put(t, here, "call-1", "First call", "2026-03-01", first); again != id {
		t.Errorf("the same text again is the same document, got %s and %s", id, again)
	}
	if _, err := h.Store.Get(ctx, here, "no-such-id", documents.At{}); !errors.Is(err, documents.ErrNotFound) {
		t.Errorf("an unknown id: %v", err)
	}
}

// testList filters, orders and pages.
func testList(t *testing.T, h Harness) {
	ctx := context.Background()
	a := h.put(t, here, "call-1", "First call", "2026-03-01", first)
	b := h.put(t, here, "call-2", "Second call", "2026-01-01", other)
	for _, c := range []struct {
		name string
		q    documents.Query
		want []string
	}{
		{"all", documents.Query{}, []string{a, b}},
		{"newest", documents.Query{Order: documents.Newest}, []string{b, a}},
		{"latest date", documents.Query{Order: documents.LatestDate}, []string{a, b}},
		{"ids", documents.Query{IDs: []string{b, "x"}}, []string{b}},
		{"no ids", documents.Query{IDs: []string{}}, []string{}},
		{"source", documents.Query{SourceRef: "call-1"}, []string{a}},
		{"body text", documents.Query{Text: " BULK "}, []string{b}},
		{"title text", documents.Query{Text: "first"}, []string{a}},
		{"page", documents.Query{Offset: 1, Limit: 1}, []string{b}},
	} {
		got, err := h.Store.List(ctx, here, c.q)
		if docs := must(t, got, err); !slices.Equal(ids(docs), c.want) {
			t.Errorf("%s: %v, want %v", c.name, ids(docs), c.want)
		}
	}
	bare, err := h.Store.List(ctx, here, documents.Query{IDs: []string{a}})
	full, err2 := h.Store.List(ctx, here, documents.Query{IDs: []string{a}, Body: true})
	if must(t, bare, err)[0].Body != "" || must(t, full, err2)[0].Body != first {
		t.Error("the body comes only when asked for")
	}
	n, err := h.Store.Count(ctx, here, documents.Query{Limit: 1})
	if must(t, n, err) != 2 {
		t.Errorf("count %d", n)
	}
}

// testPassages reads the passages of one document and of all.
func testPassages(t *testing.T, h Harness) {
	ctx := context.Background()
	a := h.put(t, here, "call-1", "First call", "", first)
	b := h.put(t, here, "call-2", "Second call", "", other)
	got, err := h.Store.Passages(ctx, here, documents.PassageQuery{DocIDs: []string{a}, Segments: true})
	ps := must(t, got, err)
	var text strings.Builder
	for i, p := range ps {
		if p.DocID != a || p.Idx != i || p.ID == "" {
			t.Errorf("passage %+v", p)
		}
		if h.Store.Capabilities().Offsets && documents.Quote(first, p.Start, p.End) != p.Text {
			t.Errorf("passage %d is %q, its offsets cut %q", i, p.Text, documents.Quote(first, p.Start, p.End))
		}
		text.WriteString(p.Text)
	}
	if !strings.Contains(text.String(), "Summit") || !strings.Contains(text.String(), "März") {
		t.Errorf("the passages hold the text, got %q", text.String())
	}
	all, err := h.Store.Passages(ctx, here, documents.PassageQuery{})
	seen := map[string]bool{}
	for _, p := range must(t, all, err) {
		seen[p.DocID] = true
	}
	if !seen[a] || !seen[b] {
		t.Errorf("passages of every document, got %v", seen)
	}
	none, err := h.Store.Passages(ctx, here, documents.PassageQuery{DocIDs: []string{}})
	if len(must(t, none, err)) != 0 {
		t.Errorf("no documents, no passages: %v", none)
	}
}

// testRevisions changes the text of a source.
func testRevisions(t *testing.T, h Harness) {
	ctx := context.Background()
	a := h.put(t, here, "call-1", "First call", "", first)
	old, err := h.Store.Get(ctx, here, a, documents.At{})
	before := must(t, old, err).Stamp
	b := h.put(t, here, "call-1", "First call", "", second)
	got, err := h.Store.Get(ctx, here, b, documents.At{})
	d := must(t, got, err)
	if d.Body != second || d.Superseded {
		t.Errorf("the new text %+v", d)
	}
	now, err := h.Store.List(ctx, here, documents.Query{Current: true})
	if cur := ids(must(t, now, err)); !slices.Equal(cur, []string{b}) {
		t.Errorf("current %v, want %s", cur, b)
	}
	if !h.Store.Capabilities().Revisions {
		if a != b || d.Stamp == before {
			t.Errorf("without revisions the id stays and the stamp moves: %s %s", a, b)
		}
		return
	}
	got, err = h.Store.Get(ctx, here, a, documents.At{})
	if o := must(t, got, err); a == b || o.Body != first || !o.Superseded || d.Revision != o.Revision+1 {
		t.Errorf("the old revision %+v", o)
	}
}

// testScopes checks that one scope never shows in another.
func testScopes(t *testing.T, h Harness) {
	ctx := context.Background()
	id := h.put(t, here, "call-1", "First call", "", first)
	if _, err := h.Store.Get(ctx, there, id, documents.At{}); !errors.Is(err, documents.ErrNotFound) {
		t.Errorf("another scope reads it: %v", err)
	}
	docs, err := h.Store.List(ctx, there, documents.Query{})
	ps, err2 := h.Store.Passages(ctx, there, documents.PassageQuery{})
	if len(must(t, docs, err)) != 0 || len(must(t, ps, err2)) != 0 {
		t.Errorf("another scope lists %v %v", docs, ps)
	}
	if h.Store.Capabilities().Feed {
		cs, err := h.Store.Changes(ctx, there, "", 10)
		if len(must(t, cs, err)) != 0 {
			t.Errorf("another scope follows %v", cs)
		}
	}
}

// isPut tells whether a change is the arrival of a document in the place of another.
func isPut(c documents.Change, id, previous string) bool {
	return c.Kind == documents.Put && c.DocID == id && c.Previous == previous
}

// needFeed skips the test for a store without a feed, once it said so.
func (h Harness) needFeed(t *testing.T) {
	t.Helper()
	if h.Store.Capabilities().Feed {
		return
	}
	if _, err := h.Store.Changes(context.Background(), here, "", 1); !errors.Is(err, documents.ErrUnsupported) {
		t.Fatalf("a store without a feed says so: %v", err)
	}
	t.Skip("the store has no feed")
}

// steps follows the whole feed one change at a time.
func (h Harness) steps(t *testing.T) []documents.Change {
	t.Helper()
	var got []documents.Change
	for cursor := ""; ; cursor = got[len(got)-1].Cursor {
		cs, err := h.Store.Changes(context.Background(), here, cursor, 1)
		if len(must(t, cs, err)) == 0 {
			return got
		}
		got = append(got, cs...)
	}
}

// testChanges follows a store from the beginning, in steps of one.
func testChanges(t *testing.T, h Harness) {
	ctx := context.Background()
	h.needFeed(t)
	v0, err := h.Store.Version(ctx, here)
	must(t, v0, err)
	a := h.put(t, here, "call-1", "First call", "", first)
	v1, err := h.Store.Version(ctx, here)
	if must(t, v1, err) == v0 {
		t.Error("a document moves the version")
	}
	b := h.put(t, here, "call-1", "First call", "", second)
	if err := h.Delete(ctx, here, b, true); err != nil {
		t.Fatal(err)
	}
	got := h.steps(t)
	if len(got) < 3 || !isPut(got[0], a, "") || !isPut(got[1], b, a) {
		t.Fatalf("changes %+v", got)
	}
	for _, c := range got[2:] {
		if c.Kind != documents.Deleted || c.SourceRef != "call-1" || !c.Purged || c.By == "" {
			t.Errorf("deletion %+v", c)
		}
	}
	if _, err := h.Store.Get(ctx, here, b, documents.At{}); !errors.Is(err, documents.ErrNotFound) {
		t.Errorf("a deleted document: %v", err)
	}
}

// testCompare finds the changes of a store by comparing it with what was seen.
func testCompare(t *testing.T, h Harness) {
	ctx := context.Background()
	a := h.put(t, here, "call-1", "First call", "", first)
	b := h.put(t, here, "call-2", "Second call", "", other)
	docs, err := h.Store.List(ctx, here, documents.Query{})
	seen := map[string]documents.Seen{}
	for _, d := range must(t, docs, err) {
		seen[d.ID] = documents.Seen{SourceRef: d.SourceRef, Stamp: d.Stamp}
	}
	none, err := documents.Compare(ctx, h.Store, here, seen)
	if len(must(t, none, err)) != 0 {
		t.Errorf("nothing changed: %+v", none)
	}
	c := h.put(t, here, "call-1", "First call", "", second)
	if err := h.Delete(ctx, here, b, false); err != nil {
		t.Fatal(err)
	}
	got, err := documents.Compare(ctx, h.Store, here, seen)
	if must(t, got, err); len(got) != 2 || got[0].Kind != documents.Deleted || got[0].DocID != b ||
		got[1].Kind != documents.Put || got[1].DocID != c || got[1].Previous != a {
		t.Errorf("changes %+v", got)
	}
}

// testHistory reads a deleted document as of a time when it was there.
func testHistory(t *testing.T, h Harness) {
	ctx := context.Background()
	id := h.put(t, here, "call-1", "First call", "2026-03-01", first)
	d, err := h.Store.Get(ctx, here, id, documents.At{})
	at := documents.At{Recorded: must(t, d, err).CreatedAt}
	if !h.Store.Capabilities().History {
		if _, err := h.Store.Get(ctx, here, id, at); !errors.Is(err, documents.ErrUnsupported) {
			t.Fatalf("a store without history says so: %v", err)
		}
		t.Skip("the store keeps no history")
	}
	next := h.put(t, here, "call-2", "Second call", "", other)
	then, err := h.Store.Get(ctx, here, next, documents.At{})
	at.Recorded = must(t, then, err).CreatedAt
	if err := h.Delete(ctx, here, id, false); err != nil {
		t.Fatal(err)
	}
	past, err := h.Store.Get(ctx, here, id, at)
	if must(t, past, err).Body != first {
		t.Errorf("the past text %+v", past)
	}
	n, err := h.Store.Count(ctx, here, documents.Query{At: documents.At{Recorded: "2020-01-01T00:00:00Z"}})
	if must(t, n, err) != 0 {
		t.Errorf("%d documents before there were any", n)
	}
}

// testCheck checks quotes against the store.
func testCheck(t *testing.T, h Harness) {
	ctx := context.Background()
	id := h.put(t, here, "call-1", "First call", "", first)
	caps := h.Store.Capabilities()
	at := documents.Find(first, "due in März")
	for _, c := range []struct {
		name  string
		doc   string
		quote string
		start int
		want  documents.Verdict
	}{
		{"where it says", id, "due in März", at, documents.Holds},
		{"somewhere else", id, "due in März", 0, pick(caps.Offsets, documents.Moved, documents.Holds)},
		{"never said", id, "Launch", 0, pick(caps.Revisions, documents.Missing, documents.CannotCheck)},
		{"no such document", "gone", "Launch", 0, documents.CannotCheck},
	} {
		got, err := documents.Check(ctx, h.Store, here, c.doc, c.quote, c.start)
		if must(t, got, err) != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// find searches and returns the ids of the documents found, the best first and each once.
func (h Harness) find(t *testing.T, s documents.Scope, q documents.SearchQuery) []string {
	t.Helper()
	got, err := h.Store.Search(context.Background(), s, q)
	out := []string{}
	for i, x := range must(t, got, err) {
		if q.Whole != (x.Passage == nil) || len(x.Methods) == 0 || (i > 0 && x.Score > got[i-1].Score) {
			t.Errorf("%q: hit %d is %+v", q.Text, i, x)
		}
		if x.Passage != nil && (x.Passage.DocID != x.Document.ID || x.Passage.Text == "" || x.Passage.ID == "") {
			t.Errorf("%q: passage %+v of %s", q.Text, x.Passage, x.Document.ID)
		}
		if !slices.Contains(out, x.Document.ID) {
			out = append(out, x.Document.ID)
		}
	}
	return out
}

// testSearch ranks passages and documents, and follows what is stored, revised and purged.
func testSearch(t *testing.T, h Harness) {
	ctx := context.Background()
	words := func(text string) documents.SearchQuery {
		return documents.SearchQuery{Text: text, Methods: []string{documents.Lexical}}
	}
	if !h.Store.Capabilities().Search {
		if _, err := h.Store.Search(ctx, here, words("plan")); !errors.Is(err, documents.ErrUnsupported) {
			t.Fatalf("a store without search says so: %v", err)
		}
		t.Skip("the store does not rank")
	}
	a := h.put(t, here, "call-1", "First call", "", first)
	b := h.put(t, here, "call-2", "Second call", "", other)
	whole, only, best := words("bulk export"), words("call"), words("Summit plan")
	whole.Whole, only.DocIDs, best.Limit = true, []string{b}, 1
	for _, c := range []struct {
		name string
		q    documents.SearchQuery
		want []string
	}{{"passages", words("Summit plan"), []string{a}}, {"the best one", best, []string{a}},
		{"documents", whole, []string{b}}, {"one document", only, []string{b}},
		{"no documents", documents.SearchQuery{Text: "plan", DocIDs: []string{}}, []string{}},
		{"no words", words("  "), []string{}}} {
		if got := h.find(t, here, c.q); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if got := h.find(t, there, words("Summit plan")); len(got) != 0 {
		t.Errorf("another scope finds %v", got)
	}
	next := h.put(t, here, "call-1", "First call", "", second)
	if old, now := h.find(t, here, words("Summit")), h.find(t, here, words("Launch")); len(old) != 0 ||
		!slices.Equal(now, []string{next}) {
		t.Errorf("after a new text the old words find %v and the new ones %v, want only %s", old, now, next)
	}
	if err := h.Delete(ctx, here, next, true); err != nil {
		t.Fatal(err)
	}
	if got := h.find(t, here, words("Launch")); len(got) != 0 {
		t.Errorf("purged words find %v", got)
	}
}

// pick is a when the condition holds, else b.
func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
