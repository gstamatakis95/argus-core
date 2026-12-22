// Test helpers: the review domain over fresh schemas, wired to a real knowledge domain and a real registry, with a
// small seeded world of accounts, plans, features and contacts written straight to the stores.

package review

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// regOnto shows a registry ontology as the knowledge domain reads one.
type regOnto struct {
	o *registry.Ontology
}

// deref reads an optional string.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Class looks up a class.
func (r regOnto) Class(id string) (knowledge.Class, bool) {
	c, ok := r.o.Classes[id]
	if !ok {
		return knowledge.Class{}, false
	}
	return knowledge.Class{ID: c.ID, Label: c.Label, Parent: deref(c.Parent), Key: deref(c.Key),
		Status: c.Status}, true
}

// Property looks up a property.
func (r regOnto) Property(id string) (knowledge.Property, bool) {
	p, ok := r.o.Properties[id]
	if !ok {
		return knowledge.Property{}, false
	}
	return knowledge.Property{ID: p.ID, Label: p.Label, Kind: p.Kind, Domain: p.Domain, Range: p.Range,
		Cardinality: p.Cardinality, Aliases: p.Aliases, EnumValues: p.EnumValues, Status: p.Status}, true
}

// Properties lists the properties in order.
func (r regOnto) Properties() []knowledge.Property {
	var out []knowledge.Property
	for _, p := range r.o.PropertyList() {
		kp, _ := r.Property(p.ID)
		out = append(out, kp)
	}
	return out
}

// IsA tells subsumption.
func (r regOnto) IsA(class, ancestor string) bool {
	return r.o.IsA(class, ancestor)
}

// Ancestors lists a class's ancestors.
func (r regOnto) Ancestors(class string) []string {
	return r.o.Ancestors(class)
}

// Descendants lists a class's descendants.
func (r regOnto) Descendants(class string) []string {
	return r.o.Descendants(class)
}

// Classes lists the ids of the classes.
func (r regOnto) Classes() []string {
	var out []string
	for _, c := range r.o.ActiveClasses() {
		out = append(out, c.ID)
	}
	return out
}

// Version is the ontology version.
func (r regOnto) Version() string {
	return r.o.VersionString()
}

// regPort is the registry store as the knowledge domain's Registry port.
type regPort struct {
	s RegistrySchema
}

// Ontology reads the latest ontology.
func (p regPort) Ontology(ctx context.Context) (knowledge.Ontology, error) {
	o, err := p.s.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	return regOnto{o}, nil
}

// env is one test's wired domains and the seeded ids by name.
type env struct {
	t   *testing.T
	ctx context.Context
	r   *Review
	k   *knowledge.Knowledge
	reg *registry.Store
	ids map[string]string
}

// seedOps is the test ontology.
func seedOps() []registry.Op {
	return []registry.Op{
		{"op": "add_class", "id": "c_acc", "label": "account"},
		{"op": "add_class", "id": "c_plan", "label": "plan"},
		{"op": "add_class", "id": "c_feat", "label": "feature"},
		{"op": "add_class", "id": "c_contact", "label": "contact"},
		{"op": "add_property", "id": "p_uses", "kind": "object", "label": "uses", "domain": "c_acc",
			"range": "c_feat"},
		{"op": "add_property", "id": "p_sub", "kind": "object", "label": "subscribes to", "domain": "c_acc",
			"range": "c_plan", "cardinality": "one"},
		{"op": "add_property", "id": "p_seats", "kind": "data", "label": "seat count", "domain": "c_acc",
			"range": "integer", "cardinality": "one"},
		{"op": "add_property", "id": "p_works", "kind": "object", "label": "works for", "domain": "c_contact",
			"range": "c_acc"},
	}
}

// newEnv wires review, knowledge and registry over three fresh schemas and seeds the ontology.
func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	rd := dbtest.Schema(t, store.Migrations(), Migrations())
	kd := dbtest.Schema(t, store.Migrations(), knowledge.Migrations())
	gd := dbtest.Schema(t, store.Migrations(), registry.Migrations())
	gst := must(store.Open(ctx, gd, scope.Default, registry.Tables()...))
	reg := registry.NewStore(gst)
	if _, failed, _, err := reg.ApplyOps(ctx, seedOps(), "agent", "discovery", ""); err != nil || len(failed) > 0 {
		t.Fatalf("seed: %v %v", err, failed)
	}
	r := must(Open(ctx, rd, scope.Default, Options{}))
	schema := RegistrySchema{St: gst}
	modes := knowledge.Modes{Resolution: "auto", Contradiction: "rules", Summaries: "template"}
	k := must(knowledge.Open(ctx, kd, scope.Default, knowledge.Options{Registry: regPort{schema}, Review: r,
		Docs: knowledge.NewMemDocs(), Modes: &modes}))
	r.SetPorts(KnowledgeGraph{K: k}, schema)
	return &env{t: t, ctx: ctx, r: r, k: k, reg: reg, ids: map[string]string{}}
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
	id := must(e.k.AddEntity(e.ctx, knowledge.NewEntity{ClassID: class, Name: name}))
	e.ids[name] = id
	return id
}

// fact writes a committed agent fact with one piece of evidence; o names an entity, or is a value for a data
// property.
func (e *env) fact(s, p, o string, conf float64) string {
	e.t.Helper()
	st := e.k.Store()
	ctx := st.Acting(e.ctx, "agent", "population", "", false)
	row := store.Row{"subject_id": e.ids[s], "property_id": p, "assertion_status": "asserted", "confidence": conf,
		"status": "committed", "valid_from": nil, "valid_to": nil, "ontology_version": "0.1.0", "origin": "agent",
		"locked": false, "features": map[string]any{"support": 1, "quote_hit": true}}
	if id, ok := e.ids[o]; ok {
		row["object_id"] = id
	} else {
		row["value"], row["value_norm"] = o, o
	}
	id := must(st.Insert(ctx, knowledge.Assertions, row))
	quote := s + " " + p + " " + o
	must(e.k.AddEvidence(ctx, "assertion", id, knowledge.Span{DocID: "doc_1", Start: 0, End: len(quote),
		Quote: quote}))
	return id
}

// world seeds four accounts with plans, features, seats and contacts, and returns the fact ids in order.
func (e *env) world() []string {
	e.t.Helper()
	for _, n := range []string{"Starter", "Enterprise"} {
		e.entity(n, "c_plan")
	}
	for _, n := range []string{"SSO", "Audit Log"} {
		e.entity(n, "c_feat")
	}
	var ids []string
	accounts := []string{"Acme Corp", "Globex", "Initech", "Umbrella"}
	for i, a := range accounts {
		e.entity(a, "c_acc")
		c := "Contact " + a
		e.entity(c, "c_contact")
		conf := 0.5 + 0.1*float64(i)
		ids = append(ids, e.fact(a, "p_sub", []string{"Starter", "Enterprise"}[i%2], conf),
			e.fact(a, "p_uses", []string{"SSO", "Audit Log"}[i%2], conf+0.05),
			e.fact(a, "p_seats", []string{"120", "40", "8", "300"}[i], 0.7),
			e.fact(c, "p_works", a, 0.85))
	}
	return ids
}

// team adds George (admin, first), Maria (steward), Tom (curator) and Lena (viewer).
func (e *env) team() store.Row {
	e.t.Helper()
	first := must(e.r.AddMember(e.ctx, "George", "viewer", "", "George"))
	for _, m := range [][2]string{{"Maria", "steward"}, {"Tom", "curator"}, {"Lena", "viewer"}} {
		must(e.r.AddMember(e.ctx, m[0], m[1], "", "George"))
	}
	return first
}

// failIf stops the test when cond holds.
func failIf(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

// row reads a fact through the graph port.
func (e *env) row(id string) store.Row {
	e.t.Helper()
	return must(e.r.graph.Fact(e.ctx, id))
}

// decide decides a review item and fails the test on an error.
func (e *env) decide(id, action, reviewer, reason string, edit EditIn) map[string]any {
	e.t.Helper()
	_, res, err := e.r.DecideItem(e.ctx, id, action, reviewer, reason, edit)
	if err != nil {
		e.t.Fatalf("decide %s %s: %v", id, action, err)
	}
	return res
}

// ok fails the test on an error.
func (e *env) ok(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}
