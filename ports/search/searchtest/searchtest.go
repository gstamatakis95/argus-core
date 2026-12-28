// Package searchtest is the contract of a search index as tests: core runs it against its in-process index, and an
// adapter in another module runs it against its engine.
package searchtest

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// a and b are two scopes of two tenants, c is another namespace of a's tenant.
var (
	a = search.Scope{Tenant: "ta", Namespace: "n1"}
	b = search.Scope{Tenant: "tb", Namespace: "n1"}
	c = search.Scope{Tenant: "ta", Namespace: "n2"}
)

// Run checks an empty index against the contract.
func Run(t *testing.T, ix search.Index) {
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
