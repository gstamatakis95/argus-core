// Test helpers: a knowledge domain and an alerts domain over fresh schemas, the team of the first version's tests,
// and dated calls written straight to the knowledge domain (so a test does not depend on extraction), followed by
// the knowledge passes, as the pipeline runs them.

package alerts

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// world is one test's domains and in-memory ports.
type world struct {
	t      *testing.T
	ctx    context.Context
	k      *knowledge.Knowledge
	al     *Alerts
	onto   *knowledge.MemOntology
	review *knowledge.MemReview
	docs   *knowledge.MemDocs
	team   *memTeam
	n      int
}

// ontology is the part of the SaaS support ontology the tests use.
func ontology() *knowledge.MemOntology {
	o := knowledge.NewMemOntology()
	o.AddClass(knowledge.Class{ID: "Organization", Label: "organization"})
	o.AddClass(knowledge.Class{ID: "Account", Label: "account", Parent: "Organization"})
	o.AddClass(knowledge.Class{ID: "Plan", Label: "plan"})
	o.AddClass(knowledge.Class{ID: "Feature", Label: "feature"})
	o.AddProperty(knowledge.Property{ID: "subscribesTo", Kind: "object", Label: "subscribes to", Domain: "Account",
		Range: "Plan", Cardinality: "one"})
	o.AddProperty(knowledge.Property{ID: "uses", Kind: "object", Label: "uses", Domain: "Account",
		Range: "Feature"})
	o.AddProperty(knowledge.Property{ID: "seatCount", Kind: "data", Label: "seat count", Domain: "Account",
		Range: "integer", Cardinality: "one"})
	return o
}

// dayN is today moved by n days.
func dayN(n int) string {
	return time.Now().AddDate(0, 0, n).Format("2006-01-02")
}

// newWorld opens both domains and adds the team of the first version's tests.
func newWorld(t *testing.T) *world {
	t.Helper()
	kd := dbtest.Schema(t, knowledge.Migrations()...)
	ad := dbtest.Schema(t, Migrations()...)
	w := &world{t: t, ctx: context.Background(), onto: ontology(), review: knowledge.NewMemReview(),
		docs: knowledge.NewMemDocs(), team: newMemTeam()}
	modes := knowledge.Modes{Resolution: "off", Contradiction: "rules", Summaries: "off"}
	k, err := knowledge.Open(w.ctx, kd, scope.Default, knowledge.Options{Registry: w.onto, Review: w.review,
		Docs: w.docs, Modes: &modes})
	if err != nil {
		t.Fatal(err)
	}
	w.k = k
	if w.al, err = Open(w.ctx, ad, scope.Default, Options{Knowledge: k, Team: w.team}); err != nil {
		t.Fatal(err)
	}
	w.team.AddMember("George").AddMember("Maria").AddMember("Tom").
		AddMember("Lena")
	return w
}

// must panics on an error, which fails the test with its stack.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// stmt is one statement of a call: subject, property, object (an entity name) or value, denied, until.
type stmt struct {
	s, p, o, v string
	neg        bool
	until      string
}

// classOf is the class an object of a property is.
var classOf = map[string]string{"subscribesTo": "Plan", "uses": "Feature"}

// say reads a call of a day: each statement is written as the pipeline would, then the knowledge passes run.
func (w *world) say(date string, ss ...stmt) {
	w.t.Helper()
	w.n++
	did := "doc_" + strconv.Itoa(w.n)
	w.docs.Put(knowledge.Document{ID: did, Title: "t-" + strconv.Itoa(w.n), SourceRef: "t-" + strconv.Itoa(w.n),
		Date: date})
	pos := 0
	for _, s := range ss {
		w.write(did, date, s, &pos)
	}
	must(w.k.AfterPopulation(w.ctx, nil))
}

// quoteOf is the sentence a statement was read from.
func quoteOf(s stmt) string {
	switch {
	case s.p == "seatCount":
		return s.s + " has " + s.v + " seats."
	case s.p == "subscribesTo" && s.until != "":
		return s.s + " is on " + s.o + " until " + s.until + "."
	case s.p == "subscribesTo":
		return s.s + " is on " + s.o + "."
	case s.neg:
		return s.s + " does not use " + s.o + "."
	}
	return s.s + " uses " + s.o + "."
}

// write writes one statement.
func (w *world) write(did, date string, s stmt, pos *int) {
	w.t.Helper()
	sid, _ := must2(w.t)(w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: "Account", Name: s.s}))
	q := quoteOf(s)
	f := knowledge.FactIn{SubjectID: sid, PropertyID: s.p, ValidFrom: date, ValidTo: s.until, Confidence: 0.9,
		Evidence: []knowledge.Span{{DocID: did, Start: *pos, End: *pos + len(q), Quote: q}}}
	*pos += len(q) + 1
	if s.until != "" {
		f.Features = map[string]any{"temporal": map[string]any{"rule": "until"}}
	}
	if s.neg {
		f.AssertionStatus = "negated"
	}
	if s.o != "" {
		oid, _ := must2(w.t)(w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: classOf[s.p], Name: s.o}))
		f.ObjectID = oid
	} else {
		f.Value = s.v
	}
	must(w.k.WriteFact(w.ctx, f, knowledge.WriteStats{}))
}

// must2 fails the test on the error of a call returning two values.
func must2(t *testing.T) func(string, bool, error) (string, bool) {
	return func(a string, b bool, err error) (string, bool) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return a, b
	}
}

// ent is the active entity of a name.
func (w *world) ent(name string) store.Row {
	w.t.Helper()
	rows := must(w.k.Store().Rows(w.ctx, knowledge.Entities, store.Query{Where: expr.And(
		expr.Eq("name", name), expr.Eq("status", "active"))}))
	if len(rows) == 0 {
		w.t.Fatalf("no entity %s", name)
	}
	return rows[0]
}

// fact is the last fact of a subject and property (with the object or value when given), live ones only.
func (w *world) fact(subject, prop, value string) store.Row {
	w.t.Helper()
	rows := must(w.k.Store().Rows(w.ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("subject_id", w.ent(subject)["id"]), expr.Eq("property_id", prop), expr.Eq("status", "committed")),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}}))
	var out store.Row
	for _, r := range rows {
		if value == "" || store.Str(r, "value_norm") == value ||
			(store.Str(r, "object_id") != "" && store.Str(w.entByID(store.Str(r, "object_id")), "name") == value) {
			out = r
		}
	}
	if out == nil {
		w.t.Fatalf("no fact %s %s %s", subject, prop, value)
	}
	return out
}

// entByID reads an entity.
func (w *world) entByID(id string) store.Row {
	return must(w.k.Store().Get(w.ctx, knowledge.Entities, id))
}

// watch has a person watch an entity by name.
func (w *world) watch(who, name, scope string, props ...string) store.Row {
	w.t.Helper()
	return must(w.al.Watch(w.ctx, who, WatchIn{Kind: "entity", ID: store.Str(w.ent(name), "id"), Scope: scope,
		Properties: props}))
}

// scan runs a scan.
func (w *world) scan(o ScanOptions) ScanResult {
	w.t.Helper()
	return must(w.al.Scan(w.ctx, o))
}

// mine lists a person's alerts after looking for changes, as the route does.
func (w *world) mine(who string, q ListQuery) Listing {
	w.t.Helper()
	w.scan(ScanOptions{IfChanged: true})
	return must(w.al.List(w.ctx, who, q))
}

// events lists the (event, title) pairs of a person's open alerts.
func (w *world) events(who string) []string {
	w.t.Helper()
	var out []string
	for _, a := range w.mine(who, ListQuery{}).Items {
		out = append(out, store.Str(a, "event")+"|"+store.Str(a, "title"))
	}
	return out
}

// eventNames lists the events of a person's open alerts.
func (w *world) eventNames(who string) []string {
	var out []string
	for _, e := range w.events(who) {
		name, _, _ := strings.Cut(e, "|")
		out = append(out, name)
	}
	return out
}

// baseWorld is the fixture of the first version's tests: two accounts read long ago.
func baseWorld(t *testing.T) *world {
	w := newWorld(t)
	w.say(dayN(-60), stmt{s: "Acme Corp", p: "subscribesTo", o: "Launch"}, stmt{s: "Acme Corp", p: "seatCount",
		v: "40"}, stmt{s: "Acme Corp", p: "uses", o: "Audit Log"})
	w.say(dayN(-50), stmt{s: "Globex", p: "subscribesTo", o: "Scale"}, stmt{s: "Globex", p: "uses",
		o: "Smart Routing"})
	return w
}
