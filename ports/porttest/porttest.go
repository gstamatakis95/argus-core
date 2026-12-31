// Package porttest holds the questions that every implementation of a port has to answer alike, one function for each
// port. The implementations of this repository pass them, and so must one that a host plugs in.
package porttest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
)

// grants are those of the workspace every case is about: ann reads everywhere and edits calls, the team sales reviews
// calls, and bob holds nothing himself.
var grants = []access.Grant{
	{ID: "g1", SubjectKind: access.SubjectUser, SubjectID: "ann", Role: "viewer",
		Actions: []string{access.OntologyRead, access.WorkspaceRead}},
	{ID: "g2", SubjectKind: access.SubjectUser, SubjectID: "ann", Role: "editor", Namespace: "calls",
		Actions: []string{access.OntologyRead, access.OntologyEdit}},
	{ID: "g3", SubjectKind: access.SubjectTeam, SubjectID: "sales", Role: "reviewer", Namespace: "calls",
		Actions: []string{access.ReviewDecide}},
	{ID: "g4", SubjectKind: access.SubjectTeam, SubjectID: "ann", Role: "owner",
		Actions: []string{access.MembersManage}},
	{ID: "g5", SubjectKind: access.SubjectUser, SubjectID: "sales", Role: "admin",
		Actions: []string{access.SettingsManage}},
}

// AccessCase is one question and the grants that answer it, none for no.
type AccessCase struct {
	Name, Subject, Namespace, Action string
	Teams, Want                      []string
}

// Cases are the questions.
var Cases = []AccessCase{
	{"a right on the workspace", "ann", "", access.WorkspaceRead, nil, []string{"g1"}},
	{"a right on the workspace covers each namespace", "ann", "notes", access.OntologyRead, nil, []string{"g1"}},
	{"rights add up", "ann", "calls", access.OntologyRead, nil, []string{"g1", "g2"}},
	{"a right on one namespace", "ann", "calls", access.OntologyEdit, nil, []string{"g2"}},
	{"a right on one namespace stays there", "ann", "notes", access.OntologyEdit, nil, nil},
	{"a right on one namespace is none on the workspace", "ann", "", access.OntologyEdit, nil, nil},
	{"a right through a team", "bob", "calls", access.ReviewDecide, []string{"ops", "sales"}, []string{"g3"}},
	{"a team's right stays in its namespace", "bob", "", access.ReviewDecide, []string{"sales"}, nil},
	{"nobody outside the team has it", "bob", "calls", access.ReviewDecide, []string{"ops"}, nil},
	{"a person with the name of a team", "ann", "", access.MembersManage, nil, nil},
	{"a team with the name of a person", "bob", "", access.SettingsManage, []string{"sales"}, nil},
	{"an action nobody holds", "ann", "calls", access.SourcesDelete, nil, nil},
	{"a stranger", "eve", "calls", access.OntologyRead, nil, nil},
	{"an empty name", "", "", access.WorkspaceRead, []string{""}, nil},
}

// Access asks an engine every question.
func Access(t *testing.T, e access.Engine) {
	t.Helper()
	for _, c := range Cases {
		t.Run(c.Name, func(t *testing.T) {
			got, err := e.Decide(context.Background(), access.Question{Tenant: "acme", Namespace: c.Namespace,
				Subject: c.Subject, Email: c.Subject + "@example.org", Action: c.Action, Teams: c.Teams, Grants: grants,
				Synced: true})
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(got.Grants)
			if got.Allowed != (len(c.Want) > 0) || !slices.Equal(got.Grants, c.Want) {
				t.Errorf("allowed %v by %v, want %v", got.Allowed, got.Grants, c.Want)
			}
		})
	}
}

// Documentstest is the contract of a document store (ports/documents.Store) as tests: every store that the
// knowledge base may read from passes Run. A test that needs something the store says it cannot do is skipped.

// DocumentsHarness is a store under test with the two writes the contract needs.
type DocumentsHarness struct {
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

// Documents runs the contract against the stores that open makes, a fresh one for each test.
func Documents(t *testing.T, open func(t *testing.T) DocumentsHarness) {
	for _, c := range []struct {
		name string
		run  func(t *testing.T, h DocumentsHarness)
	}{{"get", testGet}, {"list", testList}, {"passages", testPassages}, {"revisions", testRevisions},
		{"scopes", testScopes}, {"changes", testChanges}, {"compare", testCompare}, {"history", testHistory},
		{"search", testSearch}} {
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
func (h DocumentsHarness) put(t *testing.T, s documents.Scope, ref, title, date, body string) string {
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
func testGet(t *testing.T, h DocumentsHarness) {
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
func testList(t *testing.T, h DocumentsHarness) {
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
func testPassages(t *testing.T, h DocumentsHarness) {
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
func testRevisions(t *testing.T, h DocumentsHarness) {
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
func testScopes(t *testing.T, h DocumentsHarness) {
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
func (h DocumentsHarness) needFeed(t *testing.T) {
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
func (h DocumentsHarness) steps(t *testing.T) []documents.Change {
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
func testChanges(t *testing.T, h DocumentsHarness) {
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
func testCompare(t *testing.T, h DocumentsHarness) {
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
func testHistory(t *testing.T, h DocumentsHarness) {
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

// find searches and returns the ids of the documents found, the best first and each once.
func (h DocumentsHarness) find(t *testing.T, s documents.Scope, q documents.SearchQuery) []string {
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
func testSearch(t *testing.T, h DocumentsHarness) {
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

// Identitytest is the contract of an identity provider (ports/identity) as tests. Every provider passes Run,
// core's example too, by itself and as a plug-in in another process.

// Callback is the address that Run has people come back to.
const Callback = "https://argus.example.org/sign-in/test/callback"

// IdentityCase is a provider under test, with what only its author knows. What stays empty is not tested.
type IdentityCase struct {
	Provider identity.Provider
	// Known are the headers of a request the provider knows somebody by, and Want is who that is.
	Known http.Header
	Want  identity.Login
	// Wrong are the headers of requests that are meant for the provider and have to be refused, such as one with an
	// expired token.
	Wrong map[string]http.Header
	// Visit does what a person and the sign-in page do, for a provider that is a Browser: from the address that Start
	// gave to the query parameters the person comes back with. Want is who signs in.
	Visit func(redirect string) url.Values
}

// Identity runs the contract against a provider, and against the same one as a plug-in.
func Identity(t *testing.T, c IdentityCase) {
	t.Run("in the binary", func(t *testing.T) { run(t, c) })
	t.Run("as a plug-in", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.Handle(identity.Handler(c.Provider))
		srv := httptest.NewServer(mux)
		defer srv.Close()
		p, err := identity.Dial(t.Context(), srv.Client(), srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		if _, was := c.Provider.(identity.Browser); was {
			if _, is := p.(identity.Browser); !is {
				t.Fatal("nobody can sign in with a browser any more")
			}
		}
		c.Provider = p
		run(t, c)
	})
}

// run runs every part of the contract.
func run(t *testing.T, c IdentityCase) {
	t.Run("name", func(t *testing.T) { name(t, c.Provider) })
	t.Run("strangers", func(t *testing.T) { strangers(t, c.Provider) })
	t.Run("known", func(t *testing.T) { known(t, c) })
	t.Run("wrong", func(t *testing.T) { wrong(t, c) })
	if b, ok := c.Provider.(identity.Browser); ok {
		t.Run("browser", func(t *testing.T) { browser(t, c, b) })
	}
}

// name checks that a provider has a name that logins can be kept under.
func name(t *testing.T, p identity.Provider) {
	if n := p.Name(); !identity.NamePattern.MatchString(n) || n != p.Name() {
		t.Errorf("%q is no name: use lower case, digits and dashes, and always the same", n)
	}
}

// strangers checks that a request the provider knows nothing about is left to the others.
func strangers(t *testing.T, p identity.Provider) {
	for what, h := range map[string]http.Header{
		"nothing":                     {},
		"an access token of Argus":    {"Authorization": {"Bearer argus_0123456789abcdef_00"}},
		"a scheme nobody knows":       {"Authorization": {"Something else"}},
		"a cookie of somebody else's": {"Cookie": {"theme=dark"}},
	} {
		if l, err := p.Identify(t.Context(), h); !errors.Is(err, identity.ErrNotMine) {
			t.Errorf("a request with %s: %+v, %v, not ErrNotMine", what, l, err)
		}
	}
}

// known checks that a provider says who somebody is, and the same each time.
func known(t *testing.T, c IdentityCase) {
	if c.Known == nil {
		t.Skip("no request that the provider knows somebody by")
	}
	for range 2 {
		l, err := c.Provider.Identify(t.Context(), c.Known.Clone())
		if err != nil {
			t.Fatal(err)
		}
		same(t, l, c.Want)
	}
}

// same checks a login against the one that is wanted.
func same(t *testing.T, got, want identity.Login) {
	t.Helper()
	switch {
	case !reflect.DeepEqual(got, want):
		t.Errorf("it is %+v, not %+v", got, want)
	case got.Subject == "":
		t.Error("somebody without an id of the provider's")
	case got.EmailVerified && got.Email == "":
		t.Error("an address that was checked, and is not there")
	}
}

// wrong checks that a bad sign-in is refused, and not left to the other providers.
func wrong(t *testing.T, c IdentityCase) {
	for what, h := range c.Wrong {
		if l, err := c.Provider.Identify(t.Context(), h.Clone()); !errors.Is(err, identity.ErrRefused) {
			t.Errorf("%s: %+v, %v, not ErrRefused", what, l, err)
		}
	}
}

// browser checks the way to the provider and back.
func browser(t *testing.T, c IdentityCase, b identity.Browser) {
	if b.Title() == "" {
		t.Error("the button to sign in says nothing")
	}
	to, keep, err := b.Start(t.Context(), Callback)
	if err != nil {
		t.Fatal(err)
	}
	if u, err := url.Parse(to); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		t.Fatalf("%q is no address to send somebody to", to)
	}
	for what, answer := range map[string]url.Values{"nothing": {}, "an error": {"error": {"access_denied"}}} {
		if l, err := b.Finish(t.Context(), Callback, answer, keep); !errors.Is(err, identity.ErrRefused) {
			t.Errorf("somebody who came back with %s: %+v, %v, not ErrRefused", what, l, err)
		}
	}
	if c.Visit == nil {
		return
	}
	l, err := b.Finish(t.Context(), Callback, c.Visit(to), keep)
	if err != nil {
		t.Fatal(err)
	}
	same(t, l, c.Want)
}

// The contract of a reranker (ports/rerank.Reranker) as tests. Every reranker passes Reranker.

// Candidates are a few of each kind, best first, as a search hands them over. All have a vector and two have no path.
func Candidates() []rerank.Candidate {
	return []rerank.Candidate{
		{ID: "e1", Kind: "entities", Title: "Acme Corp", Text: "Acme Corp is an account.", Score: 0.05,
			Vector: []float32{1, 0}},
		{ID: "f1", Kind: "facts", Title: "Acme Corp uses Bulk Export", Text: "Acme Corp uses Bulk Export", Score: 0.04,
			Hops: 1, Vector: []float32{0.8, 0.6}},
		{ID: "f2", Kind: "facts", Title: "Acme Corp subscribes to Summit", Text: "Acme Corp subscribes to Summit",
			Score: 0.03, Hops: 1, Vector: []float32{0, 1}},
		{ID: "c1", Kind: "chunks", Title: "Call with Globex", Text: "Globex asked about seats.", Score: 0.02, Hops: -1,
			Vector: []float32{0.6, 0.8}},
		{ID: "c2", Kind: "chunks", Title: "", Text: "", Score: 0.02, Hops: -1, Vector: []float32{1, 0}},
	}
}

// Reranker checks what every search relies on. The reranker must be able to answer, a model or a service behind it
// is faked.
func Reranker(t *testing.T, r rerank.Reranker) {
	t.Helper()
	if r.Info().Name == "" {
		t.Error("a reranker has a name")
	}
	for name, cs := range map[string][]rerank.Candidate{"none": nil, "one": Candidates()[:1], "all": Candidates()} {
		t.Run(name, func(t *testing.T) { check(t, r, cs) })
	}
}

// check asks twice about some candidates and looks at the scores.
func check(t *testing.T, r rerank.Reranker, cs []rerank.Candidate) {
	req := rerank.Request{Query: "Which plan does Acme Corp subscribe to?", Candidates: slices.Clone(cs)}
	first, err := r.Rerank(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(req.Candidates, slices.Clone(cs)) {
		t.Error("the request was changed")
	}
	again, err := r.Rerank(context.Background(), req)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Errorf("the same question gave %v and then %v (%v)", first, again, err)
	}
	seen := map[string]bool{}
	for _, s := range first {
		known := slices.ContainsFunc(cs, func(c rerank.Candidate) bool { return c.ID == s.ID })
		if !known || seen[s.ID] || math.IsNaN(s.Relevance) || math.IsInf(s.Relevance, 0) {
			t.Errorf("%+v is not one score of one candidate", s)
		}
		seen[s.ID] = true
	}
	if got := rerank.Order(cs, first); len(got) != len(cs) {
		t.Errorf("%d candidates became %d", len(cs), len(got))
	}
}

// Searchtest is the contract of a search index as tests: core runs it against its in-process index, and an
// adapter in another module runs it against its engine.

// a and b are two scopes of two tenants, c is another namespace of a's tenant.
var (
	a = search.Scope{Tenant: "ta", Namespace: "n1"}
	b = search.Scope{Tenant: "tb", Namespace: "n1"}
	c = search.Scope{Tenant: "ta", Namespace: "n2"}
)

// Search checks an empty index against the contract.
func Search(t *testing.T, ix search.Index) {
	t.Run("ranks and filters", func(t *testing.T) { ranks(t, ix) })
	t.Run("languages", func(t *testing.T) { languages(t, ix) })
	t.Run("time", func(t *testing.T) { times(t, ix) })
	t.Run("scopes never meet", func(t *testing.T) { scopes(t, ix) })
	t.Run("replace and remove", func(t *testing.T) { replaces(t, ix) })
	if k, ok := ix.(search.Keeper); ok {
		t.Run("state", func(t *testing.T) { states(t, k) })
	}
}

// entity makes an entity document.
func entity(id, name, class string, vec ...float32) search.Doc {
	return search.Doc{"id": id, "name": name, "aliases": []string{}, "status": "active", "class_id": class,
		"class_path": []string{class}, "review": "UNREVIEWED", "facts": 1, "vector": vec, "valid_from": nil,
		"valid_to": nil, "summary": nil}
}

// fact makes a fact document that holds from one day to another.
func fact(id, text, from, to string, ends ...string) search.Doc {
	d := search.Doc{"id": id, "text": text, "live": true, "ends": ends, "property_id": "p", "valid_from": nil,
		"valid_to": nil, "quotes": []string{"quoted " + text}, "vector": []float32{1, 0, 0}}
	if from != "" {
		d["valid_from"] = from
	}
	if to != "" {
		d["valid_to"] = to
	}
	return d
}

// put writes documents or fails the test.
func put(t *testing.T, ix search.Index, s search.Scope, kind string, docs ...search.Doc) {
	t.Helper()
	if err := ix.Put(context.Background(), s, kind, docs); err != nil {
		t.Fatal(err)
	}
}

// list ranks and returns one list, sorted when the order does not matter to the caller.
func list(t *testing.T, ix search.Index, s search.Scope, name string, q search.Query) []string {
	t.Helper()
	if q.Size == 0 {
		q.Size = 10
	}
	got, err := ix.Rank(context.Background(), s, q)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range got.Lists[name] {
		if got.Docs[id].Str("id") != id {
			t.Fatalf("%s is ranked but its document is %v", id, got.Docs[id])
		}
	}
	return got.Lists[name]
}

// want fails the test unless the ids are the wanted ones, in any order.
func want(t *testing.T, what string, got []string, ids ...string) {
	t.Helper()
	g := slices.Sorted(slices.Values(got))
	slices.Sort(ids)
	if !slices.Equal(g, ids) {
		t.Errorf("%s: got %v, want %v", what, g, ids)
	}
}

// ranks checks both lists, the live rule, filters, ids and the subgraph.
func ranks(t *testing.T, ix search.Index) {
	gone := entity("e3", "Acme Old", "Company", 1, 0, 0)
	gone["status"] = "merged"
	put(t, ix, a, "entities", entity("e1", "Acme Corp", "Company", 1, 0, 0),
		entity("e2", "Globex", "Company", 0, 1, 0), entity("e4", "Acme Summit", "Product", 0.6, 0.8, 0), gone)
	put(t, ix, a, "facts", fact("f1", "Acme Corp uses Summit", "", "", "e1", "e4"),
		fact("f2", "Globex uses Summit", "", "", "e2", "e4"))
	want(t, "lexical", list(t, ix, a, "lexical", search.Query{Kind: "entities", Text: "acme"}), "e1", "e4")
	want(t, "prefix", list(t, ix, a, "lexical", search.Query{Kind: "entities", Text: "glob"}), "e2")
	vec := list(t, ix, a, "vector", search.Query{Kind: "entities", Vec: []float32{1, 0, 0}})
	if !slices.Equal(vec, []string{"e1", "e4"}) {
		t.Errorf("vector: got %v, want e1 then e4 (e2 is orthogonal, e3 is merged)", vec)
	}
	want(t, "filter", list(t, ix, a, "lexical", search.Query{Kind: "entities", Text: "acme",
		Filters: map[string]any{"class_path": "Product"}}), "e4")
	want(t, "filter list", list(t, ix, a, "lexical", search.Query{Kind: "entities", Text: "acme",
		Filters: map[string]any{"class_id": []string{"Product", "Company"}}}), "e1", "e4")
	want(t, "ids", list(t, ix, a, "lexical", search.Query{Kind: "entities", Text: "acme",
		IDs: map[string]bool{"e1": true}}), "e1")
	want(t, "near entities", list(t, ix, a, "vector", search.Query{Kind: "entities", Vec: []float32{1, 0, 0},
		Near: map[string]bool{"e4": true}}), "e4")
	want(t, "near facts", list(t, ix, a, "lexical", search.Query{Kind: "facts", Text: "uses",
		Near: map[string]bool{"e2": true}}), "f2")
	want(t, "nothing near", list(t, ix, a, "lexical", search.Query{Kind: "facts", Text: "uses",
		Near: map[string]bool{}}))
	methods(t, ix)
}

// languages checks that words of any alphabet are found, with or without their accents and in either case.
func languages(t *testing.T, ix search.Index) {
	s := search.Scope{Tenant: "ta", Namespace: "languages"}
	put(t, ix, s, "entities", entity("g1", "Αθήνα", "City", 1, 0, 0), entity("g2", "Θεσσαλονίκη", "City", 1, 0, 0),
		entity("g3", "Γιώργος Παπαδόπουλος", "Person", 1, 0, 0), entity("l1", "Café Zürich", "Company", 1, 0, 0),
		entity("c1", "Москва", "City", 1, 0, 0))
	for text, id := range map[string]string{"Αθήνα": "g1", "αθηνα": "g1", "ΑΘΗΝΑ": "g1", "θεσσαλ": "g2",
		"γιωργος": "g3", "ΠΑΠΑΔΟΠΟΥΛΟΣ": "g3", "cafe": "l1", "CAFÉ": "l1", "zurich": "l1", "Cafe\u0301": "l1",
		"москва": "c1"} {
		want(t, text, list(t, ix, s, "lexical", search.Query{Kind: "entities", Text: text}), id)
	}
	want(t, "part of an accented word", list(t, ix, s, "lexical", search.Query{Kind: "entities", Text: "rich"}))
}

// methods checks that only the methods asked for run, and that vector scores are cosines.
func methods(t *testing.T, ix search.Index) {
	got, err := ix.Rank(context.Background(), a, search.Query{Kind: "entities", Text: "acme", Size: 5,
		Vec: []float32{1, 0, 0}, Methods: []string{"vector"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Order, []string{"vector"}) || got.Lists["lexical"] != nil {
		t.Errorf("only vectors were asked for: %v", got.Order)
	}
	if s := got.Scores["vector"]["e4"]; s < 0.59 || s > 0.61 {
		t.Errorf("the score of e4 is %v, want its cosine 0.6", s)
	}
}

// times checks points and periods of valid time.
func times(t *testing.T, ix search.Index) {
	put(t, ix, a, "facts", fact("t1", "tier gold", "2024-01-01", "2024-06-01", "e1"),
		fact("t2", "tier silver", "2024-06-01", "", "e1"), fact("t3", "tier always", "", "", "e1"))
	q := func(w search.When) []string {
		return list(t, ix, a, "lexical", search.Query{Kind: "facts", Text: "tier", When: w})
	}
	want(t, "no time", q(search.When{}), "t1", "t2", "t3")
	want(t, "a point", q(search.When{ValidAt: "2024-03-01"}), "t1", "t3")
	want(t, "the end is open", q(search.When{ValidAt: "2024-06-01"}), "t2", "t3")
	want(t, "before", q(search.When{ValidAt: "2020-01-01"}), "t3")
	want(t, "a period", q(search.When{ValidFrom: "2024-05-01", ValidTo: "2024-07-01"}), "t1", "t2", "t3")
	want(t, "from a day", q(search.When{ValidFrom: "2024-07-01"}), "t2", "t3")
	want(t, "until a day", q(search.When{ValidTo: "2024-02-01"}), "t1", "t3")
}

// scopes checks that the same id in three scopes is three documents and that nothing crosses.
func scopes(t *testing.T, ix search.Index) {
	ctx := context.Background()
	for i, s := range []search.Scope{a, b, c} {
		put(t, ix, s, "schema", search.Doc{"id": "x", "kind": "class", "label": fmt.Sprintf("Widget %d", i),
			"aliases": []string{}, "definition": "", "active": true, "vector": []float32{1, 0, 0}})
	}
	for i, s := range []search.Scope{a, b, c} {
		got, err := ix.Rank(ctx, s, search.Query{Kind: "schema", Text: "widget", Vec: []float32{1, 0, 0}, Size: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Lists["lexical"]) != 1 || len(got.Lists["vector"]) != 1 ||
			got.Docs["x"].Str("label") != fmt.Sprintf("Widget %d", i) {
			t.Errorf("scope %v sees %v %v", s, got.Lists, got.Docs)
		}
	}
	if err := ix.Remove(ctx, b, "schema", []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if err := ix.Replace(ctx, c, "schema", nil); err != nil {
		t.Fatal(err)
	}
	for s, n := range map[search.Scope]int{a: 1, b: 0, c: 0} {
		counts, err := ix.Counts(ctx, s)
		if err != nil || counts["schema"] != n {
			t.Errorf("scope %v counts %v (%v), want %d", s, counts, err, n)
		}
	}
}

// replaces checks that Replace leaves exactly its documents and that removing what is not there is fine.
func replaces(t *testing.T, ix search.Index) {
	ctx := context.Background()
	doc := func(id, title, status string) search.Doc {
		return search.Doc{"id": id, "title": title, "body": "about " + title, "status": status}
	}
	put(t, ix, a, "documents", doc("d1", "Notes one", "ingested"), doc("d2", "Notes two", "ingested"))
	if err := ix.Replace(ctx, a, "documents", []search.Doc{doc("d2", "Notes zwei", "extracted"),
		doc("d3", "Notes three", "superseded")}); err != nil {
		t.Fatal(err)
	}
	want(t, "after replace", list(t, ix, a, "lexical", search.Query{Kind: "documents", Text: "notes"}), "d2")
	want(t, "the new text", list(t, ix, a, "lexical", search.Query{Kind: "documents", Text: "zwei"}), "d2")
	if err := ix.Remove(ctx, a, "documents", []string{"d2", "never"}); err != nil {
		t.Fatal(err)
	}
	counts, err := ix.Counts(ctx, a)
	if err != nil || counts["documents"] != 1 || len(counts) != len(search.Kinds) {
		t.Errorf("counts %v (%v), want the superseded one left and every kind named", counts, err)
	}
}

// states checks that a scope's state is kept and read back, one per scope and layer.
func states(t *testing.T, k search.Keeper) {
	ctx := context.Background()
	if _, ok, err := k.State(ctx, b, search.KnowledgeLayer); ok || err != nil {
		t.Fatalf("a scope never built has a state (%v)", err)
	}
	st := search.State{Cursor: "2024-01-01T00:00:00.000001+00:00", Sources: "s", Schema: "1/2", Embedder: "hash-256"}
	if err := k.Keep(ctx, a, search.KnowledgeLayer, st); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := k.State(ctx, a, search.KnowledgeLayer); err != nil || !ok || got != st {
		t.Fatalf("state %+v %v %v", got, ok, err)
	}
	if _, ok, _ := k.State(ctx, c, search.KnowledgeLayer); ok {
		t.Fatal("another namespace sees the state")
	}
	if _, ok, _ := k.State(ctx, a, search.DocumentLayer); ok {
		t.Fatal("the other layer sees the state")
	}
}

// Streamtest is the contract of a queue that Argus reads from (ports/stream) as tests. The one in memory and
// the one in Kafka pass Run, and so should yours.

// patience is how long a message may take to come.
const patience = 30 * time.Second

// Stream runs the contract against an empty source. send writes a message with a key to its queue.
func Stream(t *testing.T, s stream.Source, send func(key, value string)) {
	var want []string
	write := func(n int) {
		for range n {
			v := fmt.Sprintf(`{"n":%d}`, len(want))
			send("k", v)
			want = append(want, v)
		}
	}
	write(3)
	first := read(t, s, 3, false)
	streamtestCheck(t, "the first time", first, want)
	again := read(t, s, 3, true)
	streamtestCheck(t, "again, since nobody was done with them", again, want)
	if first[0].Place != again[0].Place || first[0].Place == first[1].Place {
		t.Errorf("the places are %q and then %q", first, again)
	}
	if a, b := first[0], first[1]; a.Line == "" || a.Line != b.Line || a.Rank >= b.Rank ||
		a.Line != again[0].Line || a.Rank != again[0].Rank {
		t.Errorf("messages with one key are not in order: %+v and %+v, and again %+v", a, b, again[0])
	}
	if first[0].Key != "k" || first[0].At.IsZero() {
		t.Errorf("a message came as %+v", first[0])
	}
	write(2)
	streamtestCheck(t, "after the ones that were done", read(t, s, 2, true), want[3:])
	quiet(t, s)
}

// read opens the source, reads n messages and says whether they are done.
func read(t *testing.T, s stream.Source, n int, done bool) []stream.Message {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), patience)
	defer stop()
	r, err := s.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var out []stream.Message
	for len(out) < n {
		some, err := r.Next(ctx)
		if err != nil {
			t.Fatalf("after %d of %d messages: %v", len(out), n, err)
		}
		out = append(out, some...)
		if !done {
			continue
		}
		if err := r.Done(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// streamtestCheck compares what came with what was written.
func streamtestCheck(t *testing.T, when string, got []stream.Message, want []string) {
	t.Helper()
	have := make([]string, len(got))
	for i, m := range got {
		have[i] = string(m.Value)
	}
	if !slices.Equal(have, want) {
		t.Fatalf("%s: %q, want %q", when, have, want)
	}
}

// quiet checks that waiting ends with the context when there is no message.
func quiet(t *testing.T, s stream.Source) {
	t.Helper()
	r, err := s.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if some, err := r.Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("with nothing to read: %q %v", some, err)
	}
}

// Adaptertest helps adapter tests check the JSON bodies they send: Expect compares values at dotted paths
// ("output_config.effort", "tools.0.name") with what a test wants.

// Absent is wanted at a path that must not be in the body.
var Absent = absent{}

type absent struct{}

// dig returns the value at a dotted path of decoded JSON, and whether it is there.
func dig(v any, path string) (any, bool) {
	for key := range strings.SplitSeq(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			next, ok := x[key]
			if !ok {
				return nil, false
			}
			v = next
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			v = x[i]
		default:
			return nil, false
		}
	}
	return v, true
}

// Expect fails the test for every path whose value is not the wanted one, numbers compare as float64.
func Expect(t *testing.T, body any, want map[string]any) {
	t.Helper()
	for path, w := range want {
		got, ok := dig(body, path)
		if w == Absent {
			if ok {
				t.Errorf("%s: want absent, got %v", path, got)
			}
			continue
		}
		if !ok || !reflect.DeepEqual(got, normal(w)) {
			t.Errorf("%s: got %v, want %v", path, got, w)
		}
	}
}

// normal turns Go numbers into the float64 that decoded JSON holds.
func normal(v any) any {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int32:
		return float64(x)
	case float32:
		return float64(x)
	}
	return v
}

// Helpers for tests of streams that break off.

// NoAnswer takes the events of a stream that breaks off and fails the test when one is a final answer.
func NoAnswer(t *testing.T) func(*gatewayv1.StreamEvent) error {
	t.Helper()
	return func(ev *gatewayv1.StreamEvent) error {
		if ev.GetDone() != nil {
			t.Errorf("a broken stream gave an answer: %v", ev.GetDone())
		}
		return nil
	}
}

// Used returns the usage on the error of a broken stream, nil when there is none.
func Used(err error) *gatewayv1.Usage {
	var broken *llmgateway.BrokenStream
	if !errors.As(err, &broken) {
		return nil
	}
	return broken.Usage
}

// Model asks a model provider what every one has to answer alike, for each capability it has. It makes about ten small
// calls, so give it a stand-in of the upstream or a model that costs nothing. The provider needs no more than a name
// and one capability.
func Model(t *testing.T, p llmgateway.Provider) {
	t.Helper()
	can := func(c gatewayv1.Capability) bool { return llmgateway.Supports(p, c) }
	t.Run("info", func(t *testing.T) { modelInfo(t, p) })
	if g, ok := p.(llmgateway.Generator); ok && can(gatewayv1.Capability_CAPABILITY_GENERATE) {
		t.Run("generate", func(t *testing.T) { modelText(t, p.Info().GetName(), g) })
		if st, ok := p.(llmgateway.Streamer); ok {
			t.Run("stream", func(t *testing.T) { modelStream(t, st) })
		}
	}
	if e, ok := p.(llmgateway.Embedder); ok && can(gatewayv1.Capability_CAPABILITY_EMBED) {
		t.Run("embed", func(t *testing.T) { modelVectors(t, e) })
	}
	if d, ok := p.(llmgateway.Decider); ok && can(gatewayv1.Capability_CAPABILITY_DECIDE) {
		t.Run("decide", func(t *testing.T) { modelChoice(t, d) })
	}
}

// modelInfo wants a name that stays and at least one capability, and none that is only claimed.
func modelInfo(t *testing.T, p llmgateway.Provider) {
	info := p.Info()
	if info.GetName() == "" || info.GetName() != p.Info().GetName() {
		t.Errorf("the name is %q and then %q", info.GetName(), p.Info().GetName())
	}
	for _, c := range info.GetCapabilities() {
		if !llmgateway.Supports(p, c) {
			t.Errorf("it names %v and does not have it", c)
		}
	}
	for _, m := range info.GetModels() {
		if m.GetId() == "" || m.GetContextTokens() < 0 || m.GetAnswerTokens() < 0 || m.GetInputUsd() < 0 ||
			m.GetOutputUsd() < 0 {
			t.Errorf("not a model: %v", m)
		}
	}
	if !slices.ContainsFunc([]gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
		gatewayv1.Capability_CAPABILITY_EMBED, gatewayv1.Capability_CAPABILITY_DECIDE},
		func(c gatewayv1.Capability) bool { return llmgateway.Supports(p, c) }) {
		t.Error("it can do nothing")
	}
}

// greeting is a small request.
func greeting() *gatewayv1.GenerateRequest {
	return &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "answer"}, System: "Be brief.",
		MaxTokens: 100, Messages: []*gatewayv1.Message{{Role: "user",
			Content: []*gatewayv1.ContentPart{llmgateway.TextPart("Say hello.")}}}}
}

// modelText wants an answer with its usage and the name of the provider, one in a given form when that is asked for,
// and the request left as it was. Calls at the same time do not disturb each other.
func modelText(t *testing.T, name string, g llmgateway.Generator) {
	var all sync.WaitGroup
	for range 3 {
		all.Go(func() {
			req := greeting()
			got, err := g.Generate(t.Context(), req)
			switch {
			case err != nil:
				t.Error(err)
			case llmgateway.TextOf(got.GetContent()) == "" || got.GetProvider() != name || got.GetUsage() == nil ||
				got.GetUsage().GetCostUsd() < 0:
				t.Errorf("answered %v", got)
			case !proto.Equal(req, greeting()):
				t.Errorf("the request was changed to %v", req)
			}
		})
	}
	all.Wait()
	req := greeting()
	req.OutputSchema = llmgateway.MapStruct(map[string]any{"type": "object", "additionalProperties": false,
		"required": []any{"choice"}, "properties": map[string]any{
			"choice": map[string]any{"type": "string", "enum": []any{"yes", "no"}}}})
	got, err := g.Generate(t.Context(), req)
	if v := got.GetStructured().GetFields()["choice"].GetStringValue(); err != nil || v != "yes" && v != "no" {
		t.Errorf("asked for a form it answered %v: %v", got, err)
	}
	gone(t, func(ctx context.Context) error { _, err := g.Generate(ctx, greeting()); return err })
}

// modelStream wants the whole answer once, at the end, with the same text as the pieces before it.
func modelStream(t *testing.T, s llmgateway.Streamer) {
	var pieces, whole string
	done := 0
	err := s.Stream(t.Context(), greeting(), func(ev *gatewayv1.StreamEvent) error {
		if done > 0 {
			t.Errorf("after the end came %v", ev)
		}
		pieces += ev.GetTextDelta()
		if ev.GetDone() != nil {
			done, whole = done+1, llmgateway.TextOf(ev.GetDone().GetContent())
		}
		return nil
	})
	if err != nil || done != 1 || whole == "" || pieces != "" && pieces != whole {
		t.Errorf("%d ends, pieces %q, whole %q: %v", done, pieces, whole, err)
	}
	stop := errors.New("enough")
	if err := s.Stream(t.Context(), greeting(), func(*gatewayv1.StreamEvent) error { return stop }); err == nil {
		t.Error("it goes on when nobody listens any more")
	}
}

// modelVectors wants one vector for each text, in their order and of one length.
func modelVectors(t *testing.T, e llmgateway.Embedder) {
	ask := func(texts ...string) [][]float32 {
		got, err := e.Embed(t.Context(), &gatewayv1.EmbedRequest{Texts: texts, Purpose: "document"})
		if err != nil || len(got.GetVectors()) != len(texts) {
			t.Fatalf("%d texts gave %d vectors: %v", len(texts), len(got.GetVectors()), err)
		}
		var out [][]float32
		for _, v := range got.GetVectors() {
			out = append(out, v.GetValues())
		}
		return out
	}
	both, last := ask("one", "another"), ask("another")
	if len(both[0]) == 0 || len(both[0]) != len(both[1]) || len(last[0]) != len(both[1]) {
		t.Fatalf("lengths %d, %d and %d", len(both[0]), len(both[1]), len(last[0]))
	}
	for i := range last[0] {
		if math.Abs(float64(last[0][i]-both[1][i])) > 0.01 {
			t.Fatal("the vectors are not in the order of the texts")
		}
	}
}

// modelChoice wants one of the options.
func modelChoice(t *testing.T, d llmgateway.Decider) {
	options := []string{"yes", "no"}
	got, err := d.Decide(t.Context(), &gatewayv1.DecideRequest{Question: "Is water wet?", Options: options})
	if err != nil || !slices.Contains(options, got.GetChoice()) {
		t.Errorf("chose %v: %v", got, err)
	}
}

// gone wants an error, and soon, when the caller has already left.
func gone(t *testing.T, call func(context.Context) error) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if call(ctx) == nil {
		t.Error("it answers a caller that has left")
	}
}
