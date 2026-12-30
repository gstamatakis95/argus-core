// Test helpers: a knowledge domain over a fresh schema with the scenario ontology, and builders for entities,
// documents and facts written straight to the store (so a test does not depend on extraction).

package knowledge

import (
	"cmp"
	"context"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// env is one test's knowledge domain and its in-memory ports.
type env struct {
	t      *testing.T
	ctx    context.Context
	k      *Knowledge
	onto   *MemOntology
	review *MemReview
	docs   *MemDocs
	ids    map[string]string
	docOf  map[string]string
	body   map[string]string
}

// scenarioOntology is the ontology of evals/knowledge.py.
func scenarioOntology() *MemOntology {
	o := NewMemOntology()
	o.AddClass(Class{ID: "c_org", Label: "organization"})
	o.AddClass(Class{ID: "c_acc", Label: "account", Parent: "c_org"})
	o.AddClass(Class{ID: "c_person", Label: "person"}).AddClass(Class{ID: "c_contact", Label: "contact",
		Parent: "c_person"})
	for _, c := range [][2]string{{"c_feature", "feature"}, {"c_tool", "tool"}, {"c_plan", "plan"},
		{"c_ticket", "ticket"}} {
		o.AddClass(Class{ID: c[0], Label: c[1]})
	}
	o.AddProperty(Property{ID: "p_uses", Kind: "object", Label: "uses", Domain: "c_acc", Range: "c_feature"})
	o.AddProperty(Property{ID: "p_int", Kind: "object", Label: "integrates with", Domain: "c_acc", Range: "c_tool"})
	o.AddProperty(Property{ID: "p_sub", Kind: "object", Label: "subscribes to", Domain: "c_acc", Range: "c_plan",
		Cardinality: "one"})
	o.AddProperty(Property{ID: "p_works", Kind: "object", Label: "works for", Domain: "c_contact", Range: "c_acc",
		Cardinality: "one"})
	o.AddProperty(Property{ID: "p_raised", Kind: "object", Label: "raised by", Domain: "c_ticket", Range: "c_acc",
		Cardinality: "one"})
	o.AddProperty(Property{ID: "p_email", Kind: "data", Label: "email", Domain: "c_person", Range: "string",
		Cardinality: "one"})
	o.SetKey("c_person", "p_email")
	return o
}

// newEnv opens a knowledge domain over a fresh schema.
func newEnv(t *testing.T, o *MemOntology, opts ...func(*Options)) *env {
	t.Helper()
	d := dbtest.Schema(t, Migrations()...)
	if o == nil {
		o = scenarioOntology()
	}
	e := &env{t: t, ctx: context.Background(), onto: o, review: NewMemReview(), docs: NewMemDocs(),
		ids: map[string]string{}, docOf: map[string]string{}, body: map[string]string{}}
	modes := Modes{Resolution: "auto", Contradiction: "rules", Summaries: "template"}
	op := Options{Registry: o, Review: e.review, Docs: e.docs, Modes: &modes}
	for _, f := range opts {
		f(&op)
	}
	k, err := Open(e.ctx, d, scope.Default, op)
	if err != nil {
		t.Fatal(err)
	}
	e.k = k
	return e
}

// must panics on an error, which fails the test with its stack.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// entity adds an agent entity and remembers its id by name.
func (e *env) entity(name, class string) string {
	e.t.Helper()
	id := must(e.k.AddEntity(e.ctx, NewEntity{ClassID: class, Name: name}))
	e.ids[name] = id
	return id
}

// doc returns the document of a date ("" is undated), making it when it is new.
func (e *env) doc(date string) string {
	key := cmp.Or(date, "undated")
	if id, ok := e.docOf[key]; ok {
		return id
	}
	id := "doc_" + strings.ReplaceAll(key, "-", "")
	e.docs.Put(Document{ID: id, Title: "Call of " + key, SourceRef: "scenario-" + key, Date: date})
	e.docOf[key] = id
	return id
}

// planted is a fact as the scenario writes it.
type planted struct {
	s, p, o, status, date, quote, fate string
	locked                             bool
}

// fact writes a committed fact straight to the store with its evidence and mentions, as evals/knowledge.build.
func (e *env) fact(f planted) string {
	e.t.Helper()
	o := must(e.k.onto(e.ctx))
	prop, _ := o.Property(f.p)
	doc := e.doc(f.date)
	start := len([]rune(e.body[doc]))
	e.body[doc] += f.quote + "\n"
	r := store.Row{"subject_id": e.ids[f.s], "property_id": f.p, "assertion_status": f.status, "confidence": 0.9,
		"status": "committed", "valid_from": loose.NilIfBlank(f.date), "valid_to": nil, "ontology_version": o.Version(),
		"origin": "agent", "locked": f.locked, "features": map[string]any{"support": 1}}
	if prop.Kind == "object" {
		r["object_id"] = e.ids[f.o]
	} else {
		r["value"], r["value_norm"] = f.o, f.o
	}
	aid := must(e.k.insert(e.ctx, Assertions, r))
	must(e.k.AddEvidence(e.ctx, "assertion", aid, Span{DocID: doc, Start: start,
		End: start + len([]rune(f.quote)), Quote: f.quote}))
	seen := map[string]bool{}
	for _, name := range []string{f.s, f.o} {
		if _, ok := e.ids[name]; !ok || seen[name] {
			continue
		}
		seen[name] = true
		n := strings.TrimRight(name, ".")
		at := strings.Index(f.quote, n)
		if at < 0 {
			continue
		}
		at = len([]rune(f.quote[:at]))
		cls := must(e.k.get(e.ctx, Entities, e.ids[name]))
		must(e.k.insert(e.ctx, Mentions, store.Row{"doc_id": doc, "start": start + at,
			"end": start + at + len([]rune(n)), "text": n, "entity_id": e.ids[name], "class_id": cls["class_id"]}))
	}
	return aid
}

// row reads one row.
func (e *env) row(t *store.Table, id string) store.Row {
	e.t.Helper()
	return must(e.k.get(e.ctx, t, id))
}

// all reads every row of a table.
func (e *env) all(t *store.Table) []store.Row {
	e.t.Helper()
	return must(e.k.rows(e.ctx, t, nil))
}

// failIf stops the test when cond holds.
func failIf(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

// errIf marks the test failed when cond holds.
func errIf(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}
