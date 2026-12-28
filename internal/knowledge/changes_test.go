// Tests of matching inside the save: which change each write is, that a match and its change are saved together or not
// at all, that a published rule counts from the next save on, and what is asked again after a wait.

package knowledge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// dayN is the day some days from now.
func dayN(n int) string {
	return time.Now().UTC().AddDate(0, 0, n).Format("2006-01-02")
}

// services is a knowledge domain with services that people own, and a count of the calls after a match.
type services struct {
	t     *testing.T
	ctx   context.Context
	k     *Knowledge
	calls int
	n     int
}

// newServices opens the domain with the rules given.
func newServices(t *testing.T, defs ...flow.Def) *services {
	t.Helper()
	o := NewMemOntology()
	o.AddClass(Class{ID: "Service"}).AddClass(Class{ID: "Api", Parent: "Service"}).AddClass(Class{ID: "Person"})
	o.AddProperty(Property{ID: "ownedBy", Kind: "object", Domain: "Service", Range: "Person", Cardinality: "one"})
	o.AddProperty(Property{ID: "uses", Kind: "object", Domain: "Service", Range: "Service"})
	o.AddProperty(Property{ID: "needs", Kind: "object", Domain: "Service", Range: "Service"})
	o.AddProperty(Property{ID: "seats", Kind: "data", Domain: "Service", Range: "integer", Cardinality: "one"})
	o.AddProperty(Property{ID: "ends", Kind: "data", Domain: "Service", Range: "date", Cardinality: "one"})
	s := &services{t: t, ctx: context.Background()}
	modes := Modes{Resolution: "off", Contradiction: "rules", Summaries: "off"}
	k, err := Open(s.ctx, dbtest.Schema(t, store.Migrations(), Migrations()), scope.Default, Options{Registry: o,
		Modes: &modes, Matched: func(context.Context, scope.Scope) { s.calls++ }})
	if err != nil {
		t.Fatal(err)
	}
	s.k = k
	if len(defs) > 0 {
		s.publish(defs...)
	}
	return s
}

// publish publishes rules.
func (s *services) publish(defs ...flow.Def) {
	s.t.Helper()
	if err := s.k.PublishRules(s.ctx, defs); err != nil {
		s.t.Fatal(err)
	}
}

// ent finds or adds a thing.
func (s *services) ent(class, name string) string {
	s.t.Helper()
	id, _, err := s.k.ResolveEntity(s.ctx, NewEntity{ClassID: class, Name: name})
	if err != nil {
		s.t.Fatal(err)
	}
	return id
}

// say writes a fact of the service Billing that began some days from now, and returns its id.
func (s *services) say(property string, value any, day int) string {
	s.t.Helper()
	s.n++
	f := FactIn{SubjectID: s.ent("Api", "Billing"), PropertyID: property, ValidFrom: dayN(day), Confidence: 0.9,
		Evidence: []Span{{DocID: fmt.Sprint("doc_", s.n), Quote: "q"}}}
	switch property {
	case "ownedBy":
		f.ObjectID = s.ent("Person", value.(string))
	case "uses":
		f.ObjectID = s.ent("Service", value.(string))
	default:
		f.Value = value
	}
	id, err := s.k.WriteFact(s.ctx, f, WriteStats{})
	if err != nil {
		s.t.Fatal(err)
	}
	return id
}

// taken takes the matches and describes each: the kind, and the values before and after.
func (s *services) taken() []string {
	s.t.Helper()
	ms, err := s.k.Matches(s.ctx, 100)
	if err != nil {
		s.t.Fatal(err)
	}
	out := []string{}
	for _, m := range ms {
		stands, err := s.k.Stands(s.ctx, m.Change)
		if err != nil {
			s.t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(fmt.Sprint(m.Change.Kind[strings.LastIndex(m.Change.Kind, ".")+1:], " ",
			shown(m.Data["before"]), ">", shown(m.Data["after"]), " ", stands, m.Fault)))
		if err := s.k.TakeMatch(s.ctx, m.ID); err != nil {
			s.t.Fatal(err)
		}
	}
	return out
}

// shown is one side of a change in short.
func shown(side any) string {
	m, ok := side.(map[string]any)
	if !ok {
		return ""
	}
	if thing, ok := m["value"].(map[string]any); ok {
		return fmt.Sprint(thing["name"])
	}
	return fmt.Sprint(m["value"])
}

// want compares the matches with what is expected and takes them.
func (s *services) want(what string, want ...string) {
	s.t.Helper()
	if got := s.taken(); !slices.Equal(got, append([]string{}, want...)) {
		s.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// every is a rule on every change of a property of services.
func every(property string) flow.Def {
	return flow.Def{Rule: "every " + property, Version: 1, Type: "argus.fact..*", Class: "Service", Property: property}
}

// TestChanges writes to the graph in every way and looks at the change each write is.
func TestChanges(t *testing.T) {
	s := newServices(t, every("ownedBy"))
	s.say("ownedBy", "George", -50)
	s.want("a first owner", "added >George true")
	s.say("ownedBy", "George", -40)
	s.want("the same again")
	maria := s.say("ownedBy", "Maria", -10)
	s.want("a hand-over", "replaced George>Maria true")
	s.say("ownedBy", "Tom", -30)
	s.want("an owner of the past")
	nick := s.say("ownedBy", "Nick", -10)
	s.want("another owner on the same day", "disputed Maria>Nick true")
	if err := s.k.RejectFact(s.ctx, nick, "Ann", "wrong", ""); err != nil {
		t.Fatal(err)
	}
	s.want("the claim is refused")
	eve := s.ent("Person", "Eve")
	fixed, err := s.k.EditFact(s.ctx, maria, FactEdit{ObjectID: eve}, "Ann", "a typing mistake")
	if err != nil {
		t.Fatal(err)
	}
	s.want("a person corrects it", "corrected Maria>Eve true")
	if err := s.k.RejectFact(s.ctx, fixed, "Ann", "wrong", ""); err != nil {
		t.Fatal(err)
	}
	s.want("a person takes it back", "withdrawn Eve> true")
	s.say("uses", "Search", -3)
	s.want("another property")
	if s.calls != 5 {
		t.Errorf("%d calls after a match", s.calls)
	}
}

// TestFutureAndEnds dates changes ahead and ends a fact with nothing in its place.
func TestFutureAndEnds(t *testing.T) {
	s := newServices(t, every("seats"), every("uses"))
	s.say("seats", 10, -50)
	s.want("seats", "added >10 true")
	s.say("seats", 8, 20)
	ms, err := s.k.Matches(s.ctx, 10)
	if err != nil || len(ms) != 1 || ms[0].Due.Format("2006-01-02") != dayN(20) || ms[0].Change.Kind != flow.Replaced {
		t.Fatalf("%+v %v", ms, err)
	}
	s.want("fewer seats in 20 days", "replaced 10>8 true")
	uses := s.say("uses", "Search", -5)
	s.want("uses", "added >Search true")
	if err := s.k.KeepHolding(s.ctx, uses, dayN(-1), "Ann", "gone"); err != nil {
		t.Fatal(err)
	}
	s.want("not used any more", "ended Search> true")
}

// TestThings starts rules on a new thing and stops believing in a hand-over between two names of one person.
func TestThings(t *testing.T) {
	s := newServices(t, flow.Def{Rule: "new", Version: 1, Type: flow.EntityAdded, Class: "Service"},
		flow.Def{Rule: "moved", Version: 2, Type: flow.Replaced, Property: "ownedBy",
			When: `.after.value.name == "George S." and (.subject.classes | index("Service") != null)`})
	s.say("ownedBy", "George", -50)
	s.want("a new service", "added > true")
	s.say("ownedBy", "Maria", -20)
	s.want("the condition does not hold")
	s.say("ownedBy", "George", -10)
	s.taken()
	s.say("ownedBy", "George S.", -5)
	ms, err := s.k.Matches(s.ctx, 10)
	if err != nil || len(ms) != 1 || ms[0].Version != 2 {
		t.Fatalf("%+v %v", ms, err)
	}
	from, into := s.ent("Person", "George S."), s.ent("Person", "George")
	if err := s.k.MergeEntities(s.ctx, from, into, "human", "Ann"); err != nil {
		t.Fatal(err)
	}
	s.want("both names are one person", "replaced George>George S. false")
}

// errStop undoes a transaction.
var errStop = errors.New("stop")

// TestTogether undoes a save after its match, and publishes a rule between two saves.
func TestTogether(t *testing.T) {
	s := newServices(t)
	s.say("ownedBy", "George", -50)
	s.want("no rules yet")
	s.publish(every("ownedBy"))
	service, person := s.ent("Api", "Billing"), s.ent("Person", "Maria")
	err := s.k.Store().InTx(s.ctx, func(ctx context.Context) error {
		if _, err := s.k.WriteFact(ctx, FactIn{SubjectID: service, PropertyID: "ownedBy", ObjectID: person,
			ValidFrom: dayN(-9)}, WriteStats{}); err != nil {
			return err
		}
		return errStop
	})
	if !errors.Is(err, errStop) {
		t.Fatal(err)
	}
	s.want("the save was undone")
	s.say("ownedBy", "Maria", -9)
	s.want("the first save after publishing", "replaced George>Maria true")
	s.publish()
	s.say("ownedBy", "Nick", -4)
	s.want("no rules any more")
}

// TestKnown reads what a rule can ask of the graph.
func TestKnown(t *testing.T) {
	s := newServices(t)
	s.say("ownedBy", "George", -50)
	s.say("ownedBy", "Maria", -9)
	s.say("uses", "Search", -9)
	s.say("ends", "2030-01-31", -9)
	id := s.ent("Api", "Billing")
	got, err := s.k.Known(s.ctx, id)
	if err != nil || got["ownedBy"].(map[string]any)["name"] != "Maria" || got["seats"] != nil ||
		len(got["uses"].([]any)) != 1 || got["ends"] != "2030-01-31T00:00:00Z" {
		t.Errorf("%+v %v", got, err)
	}
	for person, n := range map[string]int{"George": 0, "Maria": 1} {
		into, err := s.k.Pointing(s.ctx, s.ent("Person", person), "ownedBy")
		if err != nil || len(into) != n {
			t.Errorf("%s: %v %v", person, into, err)
		}
	}
	v, err := s.k.Vocabulary(s.ctx)
	if err != nil || len(v.Properties()) != 5 || !slices.Equal(v.Classes(), []string{"Api", "Person", "Service"}) ||
		!slices.Equal(v.Above("Api"), []string{"Api", "Service"}) {
		t.Errorf("%+v %v", v, err)
	}
}

// TestPast reads the changes back after they happened, and starts a rule on what holds already.
func TestPast(t *testing.T) {
	s := newServices(t)
	s.say("ownedBy", "George", -50)
	maria := s.say("ownedBy", "Maria", -10)
	if _, err := s.k.EditFact(s.ctx, maria, FactEdit{ObjectID: s.ent("Person", "Eve")}, "Ann", "typo"); err != nil {
		t.Fatal(err)
	}
	for _, entity := range []string{"", s.ent("Api", "Billing")} {
		past, err := s.k.Past(s.ctx, entity, 50)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range past {
			if p.Change.Property == "ownedBy" {
				got = append(got, p.Change.Kind+" "+shown(p.Data["before"])+">"+shown(p.Data["after"]))
			}
		}
		want := []string{"argus.fact.corrected Maria>Eve", "argus.fact.replaced George>Maria",
			"argus.fact.added >George"}
		if !slices.Equal(got, want) {
			t.Errorf("%q", got)
		}
	}
	if _, err := s.k.StartNow(s.ctx, []flow.Def{every("ownedBy")}, 0); err == nil {
		t.Error("more matches than allowed")
	}
	s.want("nothing was written")
	if n, err := s.k.StartNow(s.ctx, []flow.Def{every("ownedBy")}, 10); err != nil || n != 1 {
		t.Errorf("%d %v", n, err)
	}
	s.want("the owner of today", "replaced George>Eve true")
}

// unnamed is an ontology whose ids are no names, and a knowledge base over it.
func unnamed(t *testing.T) (*Knowledge, *MemOntology) {
	t.Helper()
	o := NewMemOntology()
	o.AddClass(Class{ID: "cls_1", Label: "customer account"}).AddClass(Class{ID: "cls_2", Label: "Customer Account"})
	o.AddProperty(Property{ID: "prp_1", Kind: "data", Domain: "cls_1", Range: "integer", Label: "number of seats",
		Cardinality: "one"})
	k, err := Open(t.Context(), dbtest.Schema(t, store.Migrations(), Migrations()), scope.Default, Options{Registry: o,
		Modes:   &Modes{Resolution: "off", Contradiction: "rules", Summaries: "off"},
		Matched: func(context.Context, scope.Scope) {}})
	if err != nil {
		t.Fatal(err)
	}
	return k, o
}

// TestNames gives readable names to ids that are not, keeps them when a label changes, and matches by them.
func TestNames(t *testing.T) {
	k, o := unnamed(t)
	ctx := t.Context()
	for _, label := range []string{"number of seats", "seats"} {
		o.AddProperty(Property{ID: "prp_1", Kind: "data", Domain: "cls_1", Range: "integer", Label: label,
			Cardinality: "one"})
		v, err := k.Vocabulary(ctx)
		if err != nil || v.Properties()[0].ID != "numberOfSeats" || v.Properties()[0].Domain != "CustomerAccount" ||
			!slices.Equal(v.Classes(), []string{"CustomerAccount", "CustomerAccount2"}) {
			t.Fatalf("%+v %v", v, err)
		}
	}
	if err := k.PublishRules(ctx, []flow.Def{{Rule: "seats", Version: 1, Type: flow.Added, Class: "CustomerAccount",
		Property: "numberOfSeats"}}); err != nil {
		t.Fatal(err)
	}
	id, _, err := k.ResolveEntity(ctx, NewEntity{ClassID: "cls_1", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.WriteFact(ctx, FactIn{SubjectID: id, PropertyID: "prp_1", Value: 5}, WriteStats{}); err != nil {
		t.Fatal(err)
	}
	ms, err := k.Matches(ctx, 10)
	if err != nil || len(ms) != 1 || ms[0].Data["property"] != "numberOfSeats" {
		t.Fatalf("%+v %v", ms, err)
	}
	facts, err := k.Known(ctx, id)
	if err != nil || facts["numberOfSeats"] != 5.0 {
		t.Errorf("%v %v", facts, err)
	}
}

// TestMerge finds out that two services are one. What the other one had is new for the one that stays, and starts
// rules, unless both had an owner of their own.
func TestMerge(t *testing.T) {
	own := func(s *services, service, person string) {
		if _, err := s.k.WriteFact(s.ctx, FactIn{SubjectID: s.ent("Api", service), PropertyID: "ownedBy",
			ObjectID: s.ent("Person", person), ValidFrom: dayN(-9)}, WriteStats{}); err != nil {
			s.t.Fatal(err)
		}
	}
	for _, both := range []bool{false, true} {
		s := newServices(t)
		into := s.ent("Api", "Billing")
		want := "added >Maria true"
		if both {
			own(s, "Billing", "George")
			want = "disputed George>Maria true"
		}
		own(s, "Invoices", "Maria")
		s.publish(every("ownedBy"))
		if err := s.k.MergeEntities(s.ctx, s.ent("Api", "Invoices"), into, "human", "Ann"); err != nil {
			t.Fatal(err)
		}
		s.want("the merge", want)
	}
}

// TestOtherProperty corrects a fact by moving it to another property, for a rule on each of the two.
func TestOtherProperty(t *testing.T) {
	s := newServices(t)
	id := s.say("uses", "Search", -9)
	s.publish(every("uses"), every("needs"))
	if _, err := s.k.EditFact(s.ctx, id, FactEdit{PropertyID: "needs"}, "Ann", "wrong word"); err != nil {
		t.Fatal(err)
	}
	s.want("the correction", "corrected Search>Search true")
	if n, err := s.k.WouldStart(s.ctx, []flow.Def{every("needs")}); err != nil || n != 1 {
		t.Errorf("%d %v", n, err)
	}
	s.want("only counted")
}
