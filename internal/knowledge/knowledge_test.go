// Tests of swapping the algorithms of the knowledge passes: another algorithm is picked by name, parameters change
// what the standard one does, and what an algorithm decides is written down the same way for all of them.

package knowledge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// eager is a set of test algorithms that decide at once: every pair of accounts named Acme is one, the newer fact
// always ended the older, no facts are duplicates and a summary is one sentence.
type eager struct{ k *Knowledge }

// Candidates offers the two Acme accounts.
func (e eager) Candidates(ctx context.Context) ([]*Candidate, error) {
	rows, err := e.k.rows(ctx, Entities, nil)
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for _, r := range rows {
		ids[store.Str(r, "name")] = store.Str(r, "id")
	}
	return []*Candidate{{A: ids["Acme Corp"], B: ids["Acme Corporation"], Score: 1}}, nil
}

// Decision merges.
func (eager) Decision(*Candidate) string { return "merge" }

// Direction keeps the second.
func (eager) Direction(_ context.Context, a, b store.Row) (store.Row, store.Row, error) {
	return a, b, nil
}

// Judge says the older fact ended.
func (eager) Judge(context.Context, FactCard, FactCard) (verdict, error) {
	return verdict{Ended: true, Confidence: 1, Wording: "eager"}, nil
}

// Group finds nothing.
func (eager) Group([]store.Row) [][]store.Row { return nil }

// Name is the author of the summaries.
func (eager) Name() string { return "eager" }

// Write cites the first fact.
func (eager) Write(_ context.Context, _ map[string]any, facts []*SumFact) (Written, error) {
	return Written{Sentences: []Drafted{{Text: "One fact.", FactIDs: []string{facts[0].ID}}, {Text: "No source."}}}, nil
}

// init registers the test algorithms.
func init() {
	none := struct{}{}
	algo.Register(matchers, "test_eager", "", none,
		func(in matcherInput, _ struct{}) (Matcher, error) { return eager{k: in.Knowledge}, nil })
	algo.Register(contradictors, "test_eager", "", none,
		func(modelInput, struct{}) (contradictor, error) { return eager{}, nil })
	algo.Register(groupers, "test_eager", "", none, func(struct{}, struct{}) (grouper, error) { return eager{}, nil })
	algo.Register(writers, "test_eager", "", none, func(modelInput, struct{}) (Writer, error) { return eager{}, nil })
}

// chosen is the environment's context with algorithms chosen in the text form.
func chosen(t *testing.T, e *env, text string) context.Context {
	t.Helper()
	c, err := algo.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return must(kset.WithAlgorithms(e.ctx, c))
}

// TestAnotherAlgorithmForEachPass runs the passes with algorithms of the test's own.
func TestAnotherAlgorithmForEachPass(t *testing.T) {
	e, _, _ := build(t)
	ctx := chosen(t, e, "resolution=test_eager,contradiction=test_eager,dedupe=test_eager,summaries=test_eager")
	standard := must(e.k.Matcher(e.ctx))
	if _, ok := standard.(*Resolver); !ok {
		t.Fatalf("without a choice the matcher is %T", standard)
	}
	if out := must(e.k.Resolve(ctx)); out["merged"] != 1 || out["suggested"] != 0 {
		t.Fatalf("resolution did %v", out)
	}
	m := e.all(EntityMerges)
	failIf(t, len(m) != 1 || store.Str(m[0], "source_id") != e.ids["Acme Corp"], "merges %v", m)
	must(e.k.Contradictions(ctx, nil))
	found := false
	for _, it := range must(e.review.Items(e.ctx, "contradiction")) {
		found = found || it.Payload["detail"] == "eager"
	}
	for _, l := range must(e.k.Links(e.ctx, "", "")) {
		found = found || store.Str(l, "detail") == "eager"
	}
	failIf(t, !found, "no contradiction carries the test algorithm's wording")
	failIf(t, len(must(e.k.FindDuplicates(ctx, nil))) != 0, "the test algorithm finds no duplicates")
	sm := e.k.NewSummaries(ctx, nil)
	must(sm.Refresh(ctx, nil, false))
	row := must(sm.Get(ctx, e.ids["Globex"]))
	failIf(t, store.Str(row, "text") != "One fact." || store.Str(row, "author") != "eager", "summary %v", row)
}

// TestParametersChangeTheStandardMatcher raises the bar for a merge until none passes by its name.
func TestParametersChangeTheStandardMatcher(t *testing.T) {
	e, _, _ := build(t)
	out := must(e.k.Resolve(chosen(t, e, "resolution=:merge_name=2")))
	base, _, _ := build(t)
	was := must(base.k.Resolve(base.ctx))
	failIf(t, out["merged"] >= was["merged"] || out["suggested"] <= was["suggested"],
		"with a higher bar %v, with the standard one %v", out, was)
}

// TestTypoParameters checks both parameters of the near-duplicate grouper.
func TestTypoParameters(t *testing.T) {
	const a, b = "s:northwindco", "s:northwimdco"
	for p, want := range map[nearParams]bool{defaultNearParams(): true, {Typos: false, MinLength: 8}: false,
		{Typos: true, MinLength: 12}: false} {
		if p.near(a, b) != want {
			t.Errorf("%+v: near is %v", p, !want)
		}
	}
}

// TestModelAlgorithmNeedsAModel checks that the model algorithms give way to the plain ones when no model is there.
func TestModelAlgorithmNeedsAModel(t *testing.T) {
	e, _, _ := build(t)
	ctx := chosen(t, e, "contradiction=model:min_confidence=0.9,summaries=model")
	for stage, plain := range map[string]string{"contradiction": "rules", "summaries": "template"} {
		if got := e.k.choice(ctx, stage, plain, "contradict", plain); got.Name != plain || len(got.Params) != 0 {
			t.Errorf("%s runs %v", stage, got)
		}
	}
}

// Tests of the rules that keep two entities apart.

// TestOldRulesStillKeepNamesApart resolves two alike entities that a person kept apart, with rules as they are written
// now and as they were written before signs counted in names.
func TestOldRulesStillKeepNamesApart(t *testing.T) {
	for name, key := range map[string]func(string) string{"now": textutil.EntityKey, "before": unsigned} {
		e := accounts(t)
		a, b := e.entity("Acme 2.0", "c_acc"), e.entity("Acme 2.0 Ltd", "c_acc")
		shared := map[string]string{"SSO": "p_uses", "API": "p_uses", "T1": "p_int", "T2": "p_int"}
		for _, s := range []string{"Acme 2.0", "Acme 2.0 Ltd"} {
			for object, property := range shared {
				e.write(s, property, object, "2024-01-01", "", false)
			}
		}
		must(e.review.AddRule(e.ctx, "cannot_link", map[string]any{"a": key("Acme 2.0"), "b": b}, "ann", "review"))
		must(e.review.AddRule(e.ctx, "cannot_link", map[string]any{"a": key("Acme 2.0 Ltd"), "b": a}, "ann", "review"))
		must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
		for _, id := range []string{a, b} {
			errIf(t, store.Str(e.row(Entities, id), "status") != "active", "a rule of %s: %v was merged", name, id)
		}
	}
}

// TestAnOldRuleIsReadForItsOwnName checks that a key without signs stands for the name it was made for only.
func TestAnOldRuleIsReadForItsOwnName(t *testing.T) {
	names := map[string]string{"e1": "C++ Labs", "e2": "Labs of C", "e3": "C# Labs"}
	apart := ApartIn([]Rule{{Payload: map[string]any{"a": "clabs", "b": "e2"}},
		{Payload: map[string]any{"a": "labsofc", "b": "e1"}}}, func(id string) string { return names[id] })
	for id, want := range map[string]bool{"e1": true, "e3": false} {
		if got := apart[[2]string{textutil.EntityKey(names[id]), "e2"}]; got != want {
			t.Errorf("%s is kept apart: %v", names[id], got)
		}
	}
}

// Tests of merges and undos that start at the same moment. Without turns both of two succeed on Postgres, and leave
// entities that are gone for good or a graph that nobody made.

// atOnce runs two functions at the same moment and returns how many succeeded.
func atOnce(fn func(i int) error) int {
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { errs[i] = fn(i) })
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	return ok
}

// TestAMergeIsTakenBackOnce takes one merge back twice at once: one is told it was too late, and the world
// is as it was.
func TestAMergeIsTakenBackOnce(t *testing.T) {
	for round := range 8 {
		e := accounts(t, "Acme Inc", "Acme")
		f1 := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01", to: "2024-03-01",
			status: "superseded"})
		f2 := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-02-01"})
		for _, id := range []string{f1, f2} {
			must(e.k.AddEvidence(e.ctx, "assertion", id, Span{DocID: e.doc("2024-02-01"), Start: 5000, End: 5010,
				Quote: "shared"}))
		}
		base := e.world()
		mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
		ok := atOnce(func(int) error {
			_, _, err := e.k.UndoMerge(e.ctx, mid, "rev")
			return err
		})
		ops := 0
		for _, o := range must(e.k.st.Rows(e.ctx, Oplog, store.Query{})) {
			if store.Str(store.Map(o, "op"), "op") == "unmerge_entities" {
				ops++
			}
		}
		if ok != 1 || ops != 1 || e.world() != base {
			t.Fatalf("round %d: %d undos succeeded, %d in the log, the world is as before: %v", round, ok, ops,
				e.world() == base)
		}
	}
}

// TestAPairIsMergedOnce merges a pair at once, both ways and twice the same way: one merge is made, one entity is left.
func TestAPairIsMergedOnce(t *testing.T) {
	for round := range 16 {
		e := accounts(t, "Acme Inc", "Acme")
		e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01"})
		a, b := e.ids["Acme Inc"], e.ids["Acme"]
		atOnce(func(i int) error {
			src, dst := a, b
			if round%2 == 0 && i == 1 {
				src, dst = b, a
			}
			_, err := e.k.merge(e.ctx, src, dst, "agent", "x", nil)
			return err
		})
		active := 0
		for _, id := range []string{a, b} {
			if store.Str(e.row(Entities, id), "status") == "active" {
				active++
			}
		}
		applied := must(e.k.rows(e.ctx, EntityMerges, expr.Eq("status", "applied")))
		if active != 1 || len(applied) != 1 {
			t.Fatalf("round %d: %d entities are active and %d merges were made", round, active, len(applied))
		}
	}
}

// Tests of matching inside the save: which change each write is, that a match and its change are saved together or not
// at all, that a published rule counts from the next save on, and what is asked again after a wait.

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
	k, err := Open(s.ctx, dbtest.Schema(t, Migrations()...), scope.Default, Options{Registry: o,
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
	k, err := Open(t.Context(), dbtest.Schema(t, Migrations()...), scope.Default, Options{Registry: o,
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

// Dates said in words.

// TestDateValue reads values against Thursday 25 May 2023.
func TestDateValue(t *testing.T) {
	for in, want := range map[string]string{
		"last Friday": "2023-05-19", "Friday": "2023-05-19", "next Friday": "2023-05-26", "this Friday": "2023-05-26",
		"last Thursday": "2023-05-18", "Thursday": "2023-05-25", "last weekend": "2023-05-20 to 2023-05-21",
		"yesterday": "2023-05-24", "two days ago": "2023-05-23", "last week": "2023-05-15 to 2023-05-21",
		"last month": "2023-04", "next month": "2023-06",
		"Last year": "2022", "in 2019": "2019", "June 2023": "2023-06",
		"the week before last": "2023-05-08 to 2023-05-14", "3 June": "2023-06-03", "2023-05-07": "2023-05-07",
		"7 May 2023": "7 May 2023", "last summer or so": "last summer or so", "a few years": "a few years",
		"every Friday": "every Friday", "best day ever": "best day ever", "": "",
	} {
		if got := DateValue(in, "2023-05-25T13:00:00Z"); got != want {
			t.Errorf("%q is %q, want %q", in, got, want)
		}
	}
	if got := DateValue("last Friday", ""); got != "last Friday" {
		t.Errorf("without a day to count from: %q", got)
	}
}

// TestTextValue turns only a time that is counted from the day of the source into a date.
func TestTextValue(t *testing.T) {
	for in, want := range map[string]string{"yesterday": "2023-05-07", "last year": "2022", "Friday": "Friday",
		"June 2023": "June 2023", "two days ago": "2023-05-06", "last chance": "last chance", "": ""} {
		if got := TextValue(in, "2023-05-08"); got != want {
			t.Errorf("%q is %q, not %q", in, got, want)
		}
	}
}

// Regression tests of the logic review: merges that can be taken back whole, ends that stay where they were set,
// passes that settle in one run, and a person's word that no agent overwrites.

// raw is a fact written straight to the store.
type raw struct {
	s, p, o, status, from, to string
	locked, negated           bool
}

// put writes a fact straight to the store with one passage of its own as evidence.
func (e *env) put(f raw) string {
	e.t.Helper()
	ov := must(e.k.onto(e.ctx))
	n := len(e.all(Assertions))
	r := store.Row{"subject_id": e.ids[f.s], "property_id": f.p, "object_id": e.ids[f.o],
		"assertion_status": map[bool]string{false: "asserted", true: "negated"}[f.negated], "confidence": 0.9,
		"status": cmp.Or(f.status, "committed"), "valid_from": basic.NilIfBlank(f.from),
		"valid_to":         basic.NilIfBlank(f.to),
		"ontology_version": ov.Version(), "origin": "agent", "locked": f.locked,
		"features": map[string]any{"support": 1}}
	id := must(e.k.insert(e.ctx, Assertions, r))
	must(e.k.AddEvidence(e.ctx, "assertion", id, Span{DocID: e.doc(f.from), Start: n * 100, End: n*100 + 10,
		Quote: fmt.Sprintf("quote %d", n)}))
	return id
}

// write writes a fact as population does.
func (e *env) write(s, p, o, from, to string, negated bool) string {
	e.t.Helper()
	f := FactIn{SubjectID: e.ids[s], PropertyID: p, ObjectID: e.ids[o], ValidFrom: from, ValidTo: to, Confidence: 0.9}
	if negated {
		f.AssertionStatus = "negated"
	}
	return must(e.k.WriteFact(e.ctx, f, WriteStats{}))
}

// span is a fact's period and status in one string.
func (e *env) span(id string) string {
	a := e.row(Assertions, id)
	return fmt.Sprintf("%s..%s %s", store.Str(a, "valid_from"), store.Str(a, "valid_to"), a["status"])
}

// live lists the committed facts of a subject.
func (e *env) live(subject string) []store.Row {
	return must(e.k.rows(e.ctx, Assertions, expr.And(expr.Eq("subject_id", subject), expr.Eq("status", "committed"))))
}

// wantSpan fails unless a fact has the period and status given.
func (e *env) wantSpan(what, id, want string) {
	e.t.Helper()
	if got := e.span(id); got != want {
		e.t.Errorf("%s is %s, want %s", what, got, want)
	}
}

// world is the whole state of the graph that undoing a merge restores.
func (e *env) world() string {
	var parts []string
	for _, r := range e.all(Entities) {
		parts = append(parts, fmt.Sprint("E", r["id"], r["status"], store.Str(r, "merged_into"), aliasesOf(r),
			r["locked"]))
	}
	for _, r := range e.all(Assertions) {
		parts = append(parts, fmt.Sprint("A", r["id"], r["subject_id"], store.Str(r, "object_id"), r["status"],
			store.Str(r, "valid_from"), store.Str(r, "valid_to"), store.Str(r, "merged_into"), r["confidence"],
			store.Map(r, "features")))
	}
	for _, r := range e.all(Evidence) {
		parts = append(parts, fmt.Sprint("V", r["id"], r["target_id"], r["doc_id"], r["start"], r["quote"]))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// undo takes a merge back and fails the test when it cannot.
func (e *env) undo(id string) {
	e.t.Helper()
	if _, _, err := e.k.UndoMerge(e.ctx, id, "rev"); err != nil {
		e.t.Fatal(err)
	}
}

// accounts makes accounts, and the features SSO and API, the plans P0 to P3 and the tools T1 and T2.
func accounts(t *testing.T, names ...string) *env {
	e := newEnv(t, nil)
	for _, n := range names {
		e.entity(n, "c_acc")
	}
	for _, n := range []string{"SSO", "API"} {
		e.entity(n, "c_feature")
	}
	for _, n := range []string{"P0", "P1", "P2", "P3"} {
		e.entity(n, "c_plan")
	}
	for _, n := range []string{"T1", "T2"} {
		e.entity(n, "c_tool")
	}
	return e
}

// TestVetoedPairNeverMeetsInAThirdEntity has two accounts on different plans, each a clear match of a third.
func TestVetoedPairNeverMeetsInAThirdEntity(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme", "Acme Corp")
	for _, n := range []string{"F1", "F2", "F3"} {
		e.entity(n, "c_feature")
		e.put(raw{s: "Acme", p: "p_uses", o: n, from: "2024-01-01"})
	}
	for _, s := range []string{"Acme Inc", "Acme", "Acme Corp"} {
		e.put(raw{s: s, p: "p_int", o: "T1", from: "2024-01-01"})
		e.put(raw{s: s, p: "p_int", o: "T2", from: "2024-01-01"})
	}
	p1 := e.put(raw{s: "Acme Inc", p: "p_sub", o: "P1", from: "2024-01-01"})
	e.put(raw{s: "Acme Corp", p: "p_sub", o: "P2", from: "2024-02-01"})
	st := must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	a, c := must(e.k.Entity(e.ctx, e.ids["Acme Inc"])), must(e.k.Entity(e.ctx, e.ids["Acme Corp"]))
	failIf(t, a["id"] == c["id"], "a vetoed pair ended in one entity: %v", st)
	errIf(t, st["merged"] != 1 || st["suggested"] != 1, "resolution did %v, want one merge and one question", st)
	must(e.k.Contradictions(e.ctx, nil))
	e.wantSpan("the first plan", p1, "2024-01-01.. committed")
	again := must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	errIf(t, len(again) != 0, "a second run did %v", again)
}

// TestKeptApartHoldsThroughMerges keeps two entities apart and then merges each into another one.
func TestKeptApartHoldsThroughMerges(t *testing.T) {
	e := accounts(t, "Orion", "Orion Ltd", "Vega", "Orion Group")
	must(e.review.AddRule(e.ctx, "cannot_link", map[string]any{"a": textutil.EntityKey("Vega"),
		"b": e.ids["Orion"]}, "rev", ""))
	must(e.k.merge(e.ctx, e.ids["Orion"], e.ids["Orion Ltd"], "agent", "x", nil))
	must(e.k.merge(e.ctx, e.ids["Vega"], e.ids["Orion Group"], "agent", "x", nil))
	for _, c := range must(e.k.NewResolver(defaultResParams()).Candidates(e.ctx)) {
		t.Errorf("kept apart, yet a candidate: %+v", c)
	}
}

// TestUndoMergeTakesFoldsApart merges two accounts that share a fact, with one passage in common.
func TestUndoMergeTakesFoldsApart(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f1 := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01", to: "2024-03-01", status: "superseded"})
	f2 := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-02-01"})
	for _, id := range []string{f1, f2} {
		must(e.k.AddEvidence(e.ctx, "assertion", id, Span{DocID: e.doc("2024-02-01"), Start: 5000, End: 5010,
			Quote: "shared"}))
	}
	base := e.world()
	mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
	failIf(t, len(e.live(e.ids["Acme"])) != 1 || len(e.all(Evidence)) != 3, "the merge folded nothing")
	e.undo(mid)
	failIf(t, e.world() != base, "undo left\n%s\nwant\n%s", e.world(), base)
}

// TestUndoMergesInAnyOrder folds the fact of the first merge into one of the second, then undoes the first alone.
func TestUndoMergesInAnyOrder(t *testing.T) {
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		e := accounts(t, "Alpha", "Beta", "Gamma")
		for _, s := range []string{"Beta", "Alpha", "Gamma"} {
			id := e.put(raw{s: s, p: "p_uses", o: "SSO", from: "2024-01-01"})
			must(e.k.AddEvidence(e.ctx, "assertion", id, Span{DocID: e.doc("2024-01-01"), Start: 5000, End: 5010,
				Quote: "shared"}))
			if s == "Gamma" {
				must(e.k.update(e.ctx, Assertions, expr.Eq("id", id),
					store.Row{"features": map[string]any{"support": 9}}))
			}
		}
		base := e.world()
		var ids []string
		for _, s := range []string{"Alpha", "Gamma"} {
			ids = append(ids, must(e.k.merge(e.ctx, e.ids[s], e.ids["Beta"], "agent", "x", nil)))
		}
		e.undo(ids[order[0]])
		first := e.ids[[]string{"Alpha", "Gamma"}[order[0]]]
		failIf(t, len(e.live(first)) != 1 || len(e.live(e.ids["Beta"])) != 1,
			"after the first undo: %d and %d live facts", len(e.live(first)), len(e.live(e.ids["Beta"])))
		e.undo(ids[order[1]])
		for _, s := range []string{"Alpha", "Beta", "Gamma"} {
			live := e.live(e.ids[s])
			failIf(t, len(live) != 1 || len(must(e.k.EvidenceFor(e.ctx, store.Str(live[0], "id")))) != 2,
				"order %v: %s has %d live facts", order, s, len(live))
		}
		errIf(t, order[0] == 1 && e.world() != base, "newest first left\n%s\nwant\n%s", e.world(), base)
	}
}

// TestUndoMergeKeepsLaterWork undoes a merge after a person changed the surviving fact and a source was deleted.
func TestUndoMergeKeepsLaterWork(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f1 := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-03-01"})
	f2 := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-02-01"})
	mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
	keep, lost := f1, f2
	if store.Str(e.row(Assertions, f1), "status") == "merged" {
		keep, lost = f2, f1
	}
	must(e.k.SetValidity(e.ctx, keep, "2023-01-01", "", "rev", ""))
	gone := e.doc(store.Str(e.row(Assertions, lost), "valid_from"))
	must(e.k.SourcesRemoved(e.ctx, []string{gone}, "gone", "human", "rev", false))
	e.undo(mid)
	e.wantSpan("the fact a person dated", keep, "2023-01-01.. committed")
	errIf(t, store.Str(e.row(Assertions, lost), "status") != "retracted", "a fact without a source came back: %s",
		e.span(lost))
}

// TestUndoMergeAsksAgain brings back a fact that waited for a person, with its question.
func TestUndoMergeAsksAgain(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01", status: "pending"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	must(e.review.AddItem(e.ctx, Item{Kind: "violation", TargetID: f}))
	e.undo(must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil)))
	open := 0
	for _, it := range must(e.review.Items(e.ctx, "violation")) {
		if it.TargetID == f && it.Status == "open" {
			open++
		}
	}
	failIf(t, open != 1 || store.Str(e.row(Assertions, f), "status") != "pending", "%d open questions, %s", open,
		e.span(f))
}

// TestRetimeKeepsEndsSetOnPurpose moves a neighbour of values whose ends were stated or came from a denial.
func TestRetimeKeepsEndsSetOnPurpose(t *testing.T) {
	for _, denied := range []bool{false, true} {
		e := accounts(t, "Acme")
		p0 := e.write("Acme", "p_sub", "P0", "2023-01-01", "", false)
		p1 := e.write("Acme", "p_sub", "P1", "2024-01-01", map[bool]string{false: "2024-06-01"}[denied], false)
		if denied {
			e.write("Acme", "p_sub", "P1", "2024-06-01", "", true)
		}
		e.wantSpan("P1", p1, "2024-01-01..2024-06-01 superseded")
		must(e.k.SetValidity(e.ctx, p0, "2022-06-01", "2024-01-01", "rev", ""))
		e.wantSpan("P1 after its neighbour moved", p1, "2024-01-01..2024-06-01 superseded")
	}
}

// TestRetimeFollowsNeighbours moves ends that came from the next value, also one written before sources were recorded.
func TestRetimeFollowsNeighbours(t *testing.T) {
	e := accounts(t, "Acme", "Old")
	p0 := e.write("Acme", "p_sub", "P0", "2023-01-01", "2024-03-01", false)
	p1 := e.write("Acme", "p_sub", "P1", "2024-01-01", "", false)
	e.wantSpan("P0", p0, "2023-01-01..2024-01-01 superseded")
	must(e.k.SetValidity(e.ctx, p1, "2024-02-01", "", "rev", ""))
	e.wantSpan("P0 after P1 moved", p0, "2023-01-01..2024-02-01 superseded")
	must(e.k.SetValidity(e.ctx, p1, "2024-05-01", "", "rev", ""))
	e.wantSpan("P0 after P1 moved past its stated end", p0, "2023-01-01..2024-03-01 superseded")
	o0 := e.put(raw{s: "Old", p: "p_sub", o: "P0", from: "2023-01-01", to: "2024-01-01", status: "superseded"})
	ox := e.put(raw{s: "Old", p: "p_sub", o: "P2", from: "2021-01-01", to: "2021-06-01", status: "superseded"})
	o1 := e.put(raw{s: "Old", p: "p_sub", o: "P1", from: "2024-01-01"})
	must(e.k.SetValidity(e.ctx, o1, "2024-02-01", "", "rev", ""))
	e.wantSpan("an old end that followed P1", o0, "2023-01-01..2024-02-01 superseded")
	e.wantSpan("an old end of its own", ox, "2021-01-01..2021-06-01 superseded")
}

// TestAcceptedValueTakesItsPlace accepts values before, on and after the start of the value that holds.
func TestAcceptedValueTakesItsPlace(t *testing.T) {
	for _, c := range []struct{ from, accepted, current string }{
		{"2020-01-01", "2020-01-01..2024-01-01 superseded", "2024-01-01.. committed"},
		{"2024-01-01", "2024-01-01.. committed", "2024-01-01..2024-01-01 superseded"},
		{"2024-05-01", "2024-05-01.. committed", "2024-01-01..2024-05-01 superseded"},
	} {
		for _, edited := range []bool{false, true} {
			e := accounts(t, "Acme")
			cur := e.put(raw{s: "Acme", p: "p_sub", o: "P2", from: "2024-01-01", locked: true})
			id := e.put(raw{s: "Acme", p: "p_sub", o: "P1", from: c.from, status: "pending"})
			if edited {
				id = must(e.k.EditFact(e.ctx, id, FactEdit{ObjectID: e.ids["P3"]}, "rev", ""))
			} else if err := e.k.AcceptFact(e.ctx, id, "rev", ""); err != nil {
				t.Fatal(err)
			}
			e.wantSpan("the accepted value", id, c.accepted)
			e.wantSpan("the value that held", cur, c.current)
		}
	}
}

// TestAnAcceptedPastValueLeavesTheCurrentOne accepts and corrects values that are over and have no known start, next to
// an undated one that holds from today.
func TestAnAcceptedPastValueLeavesTheCurrentOne(t *testing.T) {
	today := store.Now()[:10]
	for _, c := range []struct{ to, accepted, current string }{
		{"2023-06-01", "..2023-06-01 superseded", "2024-01-01.. committed"},
		{"2024-06-01", "..2024-06-01 superseded", "2024-01-01.. committed"},
		{today, ".." + today + " superseded", "2024-01-01.. committed"},
		{"", ".. committed", "2024-01-01.." + today + " superseded"},
	} {
		for _, edited := range []bool{false, true} {
			e := accounts(t, "Acme")
			cur := e.put(raw{s: "Acme", p: "p_sub", o: "P2", from: "2024-01-01", locked: true})
			id := e.put(raw{s: "Acme", p: "p_sub", o: "P1", to: c.to, status: "pending"})
			if edited {
				id = must(e.k.EditFact(e.ctx, id, FactEdit{ObjectID: e.ids["P3"]}, "rev", ""))
			} else if err := e.k.AcceptFact(e.ctx, id, "rev", ""); err != nil {
				t.Fatal(err)
			}
			e.wantSpan("the accepted value", id, c.accepted)
			e.wantSpan("the value that held", cur, c.current)
		}
	}
}

// TestACorrectedStatusIsLearnedPerPolarity corrects the status of a fact and looks at which wording the rule is about:
// the one with its polarity, or the predicate of a fact from before the two were told apart.
func TestACorrectedStatusIsLearnedPerPolarity(t *testing.T) {
	for want, feats := range map[string]map[string]any{
		"not use": {"predicate": "use", "wording": "not use"},
		"use":     {"predicate": "use"},
	} {
		e := accounts(t, "Acme")
		id := e.put(raw{s: "Acme", p: "p_uses", o: "SSO"})
		must(e.k.update(e.ctx, Assertions, expr.Eq("id", id), store.Row{"features": feats}))
		must(e.k.EditFact(e.ctx, id, FactEdit{AssertionStatus: "negated"}, "rev", ""))
		var got []any
		for _, r := range must(e.k.review.ActiveRules(e.ctx, "predicate_status")) {
			got = append(got, r.Payload["predicate"])
		}
		failIf(t, len(got) != 1 || got[0] != want, "the rule is about %v, want %q", got, want)
	}
}

// TestUndoMergeTakesLaterFoldsApart merges two accounts whose facts have periods that do not touch, widens one so that
// the duplicate pass folds them, and undoes the merge.
func TestUndoMergeTakesLaterFoldsApart(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f1 := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01"})
	f2 := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2022-01-01", to: "2022-06-01", status: "superseded"})
	mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
	failIf(t, must(e.k.st.Count(e.ctx, factFolds, nil)) != 0, "the merge folded facts that do not touch")
	must(e.k.update(e.ctx, Assertions, expr.Eq("id", f1), store.Row{"valid_from": "2022-03-01"}))
	n, _ := must2(e.k.MergeDuplicates(e.ctx, nil, ""))
	failIf(t, n != 1 || must(e.k.st.Count(e.ctx, factFolds, nil)) != 1, "%d facts folded", n)
	e.undo(mid)
	e.wantSpan("the source's fact", f1, "2022-03-01.. committed")
	e.wantSpan("the target's fact", f2, "2022-01-01..2022-06-01 superseded")
	for name, f := range map[string]string{"Acme Inc": f1, "Acme": f2} {
		failIf(t, store.Str(e.row(Assertions, f), "subject_id") != e.ids[name] ||
			len(must(e.k.EvidenceFor(e.ctx, f))) != 1, "%s: %v", name, e.row(Assertions, f))
	}
}

// failsAt is a review that fails to close the questions of one fact.
type failsAt struct {
	Review
	at string
}

// SupersedeOpen closes the questions about a fact.
func (r failsAt) SupersedeOpen(ctx context.Context, id string) error {
	if id == r.at {
		return errors.New("boom")
	}
	return r.Review.SupersedeOpen(ctx, id)
}

// TestEachGroupOfDuplicatesFoldsOnItsOwn keeps the first fold of a pass when a later one fails, and takes back a whole
// entity merge when one of its folds does.
func TestEachGroupOfDuplicatesFoldsOnItsOwn(t *testing.T) {
	e := accounts(t, "Alpha", "Beta")
	e.put(raw{s: "Alpha", p: "p_uses", o: "SSO", from: "2024-01-01"})
	first := e.put(raw{s: "Alpha", p: "p_uses", o: "SSO", from: "2024-01-01"})
	e.put(raw{s: "Beta", p: "p_uses", o: "SSO", from: "2024-01-01"})
	last := e.put(raw{s: "Beta", p: "p_uses", o: "SSO", from: "2024-01-01"})
	real := e.k.review
	e.k.review = failsAt{real, last}
	n, folds, err := e.k.MergeDuplicates(e.ctx, nil, "")
	failIf(t, err == nil || n != 1 || len(folds) != 1, "%d folded, %v", n, err)
	failIf(t, store.Str(e.row(Assertions, first), "status") != "merged" ||
		store.Str(e.row(Assertions, last), "status") != "committed", "%s and %s", e.span(first), e.span(last))
	_, err = e.k.merge(e.ctx, e.ids["Alpha"], e.ids["Beta"], "agent", "x", nil)
	failIf(t, err == nil || store.Str(e.row(Entities, e.ids["Alpha"]), "status") != "active", "half a merge: %v", err)
	e.k.review = real
	n, _ = must2(e.k.MergeDuplicates(e.ctx, nil, ""))
	failIf(t, n != 1, "the next pass folded %d", n)
}

// TestMergeOfAMergedEntity repeats a merge and tries to merge a source that went somewhere else.
func TestMergeOfAMergedEntity(t *testing.T) {
	e := accounts(t, "Alpha", "Beta", "Gamma")
	a, b, c := e.ids["Alpha"], e.ids["Beta"], e.ids["Gamma"]
	e.put(raw{s: "Alpha", p: "p_uses", o: "SSO", from: "2024-01-01"})
	must(e.k.MergeByPerson(e.ctx, b, []string{a}, "rev"))
	again := must(e.k.MergeByPerson(e.ctx, b, []string{a}, "rev"))
	failIf(t, len(again.MergeIDs) != 0 || len(must(e.k.Merges(e.ctx, "applied"))) != 1, "a repeated merge was recorded")
	_, err := e.k.MergeByPerson(e.ctx, c, []string{a}, "rev")
	errIf(t, !errors.Is(err, fault.ErrInvalid), "merging an entity that is part of another: %v", err)
	err = e.k.MergeEntities(e.ctx, a, c, "human", "rev")
	errIf(t, !errors.Is(err, fault.ErrInvalid), "the same without a record: %v", err)
	errIf(t, e.row(Entities, a)["merged_into"] != b || len(e.live(b)) != 1, "the redirect moved")
}

// TestUndoMergeKeepsWhatOthersGave undoes merges into one target in the order they were made.
func TestUndoMergeKeepsWhatOthersGave(t *testing.T) {
	e := accounts(t, "Alpha", "Target", "Gamma")
	tid := e.ids["Target"]
	m1 := must(e.k.merge(e.ctx, e.ids["Alpha"], tid, "agent", "x", nil))
	m2 := must(e.k.MergeByPerson(e.ctx, tid, []string{e.ids["Gamma"]}, "rev")).MergeIDs[0]
	e.undo(m1)
	d := e.row(Entities, tid)
	failIf(t, !slices.Equal(aliasesOf(d), []string{"Gamma"}) || !store.Bool(d, "locked"), "after the first undo: %v", d)
	e.undo(m2)
	d = e.row(Entities, tid)
	failIf(t, len(aliasesOf(d)) != 0 || store.Bool(d, "locked"), "after both: %v %v", aliasesOf(d), d["locked"])
	m3 := must(e.k.MergeByPerson(e.ctx, tid, []string{e.ids["Alpha"]}, "rev")).MergeIDs[0]
	must(e.k.Retype(e.ctx, tid, "c_org", "rev"))
	e.undo(m3)
	errIf(t, !store.Bool(e.row(Entities, tid), "locked"), "the lock of a new class was lost")
}

// TestSingleValuedSettlesInOneRun has two values on one day before a third.
func TestSingleValuedSettlesInOneRun(t *testing.T) {
	e := accounts(t, "Acme")
	for i, from := range []string{"2024-01-01", "2024-01-01", "2024-02-01"} {
		e.put(raw{s: "Acme", p: "p_sub", o: fmt.Sprintf("P%d", i+1), from: from})
	}
	first := must(e.k.Contradictions(e.ctx, nil))
	second := must(e.k.Contradictions(e.ctx, nil))
	failIf(t, first["retired"] != 2 || second["retired"] != 0 || len(e.live(e.ids["Acme"])) != 1, "runs did %v and %v",
		first, second)
}

// TestDuplicatesDoNotDependOnOrder folds periods that only touch through a third, in every order.
func TestDuplicatesDoNotDependOnOrder(t *testing.T) {
	spans := [][2]string{{"2020-01-01", "2021-01-01"}, {"2023-01-01", "2024-01-01"}, {"2021-01-01", "2023-01-01"}}
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		e := accounts(t, "Acme")
		for _, i := range order {
			e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: spans[i][0], to: spans[i][1], status: "superseded"})
		}
		n, _ := must2(e.k.MergeDuplicates(e.ctx, nil, ""))
		again, _ := must2(e.k.MergeDuplicates(e.ctx, nil, ""))
		errIf(t, n != 2 || again != 0, "order %v folded %d, then %d", order, n, again)
	}
}

// TestLockedFactTakesOnlyWhatItCovers has a person's ended fact, one inside it and two that go on after it.
func TestLockedFactTakesOnlyWhatItCovers(t *testing.T) {
	e := accounts(t, "Acme")
	l := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2020-01-01", to: "2022-01-01", status: "superseded",
		locked: true})
	in := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2020-06-01", to: "2021-01-01", status: "superseded"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2021-06-01"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2021-09-01"})
	n, _ := must2(e.k.MergeDuplicates(e.ctx, nil, ""))
	live := e.live(e.ids["Acme"])
	failIf(t, n != 2 || len(live) != 1 || store.Str(live[0], "valid_from") != "2021-06-01", "folded %d, live %v", n,
		live)
	e.wantSpan("the person's fact", l, "2020-01-01..2022-01-01 superseded")
	errIf(t, e.row(Assertions, in)["merged_into"] != l, "the covered fact was not folded into it")
}

// TestReplacedByNamesTheNewValue reads who replaced whom.
func TestReplacedByNamesTheNewValue(t *testing.T) {
	for q, ended := range map[string]string{"Teams was replaced by Slack.": "Teams",
		"We replaced Teams with Slack.": "Teams", "Teams has been superseded by Slack.": "Teams",
		"Teams was recently replaced by Slack.": "Teams", "We dropped Teams in favour of Slack.": "Teams",
		"Slack replaced Teams.": "Teams", "We are on Slack instead of Teams.": "Teams",
		"They no longer use Teams.": "Teams"} {
		for _, name := range []string{"Teams", "Slack"} {
			v, _, w := ruleContradicts(FactCard{Quotes: []string{q}}, FactCard{Names: []string{name}})
			errIf(t, (v == "contradicts") != (name == ended), "%q says %s about %s (%q)", q, v, name, w)
		}
	}
}

// TestDecisionThatCannotEndTheFact accepts a contradiction with a day before the older fact starts.
func TestDecisionThatCannotEndTheFact(t *testing.T) {
	e := accounts(t, "Acme")
	o := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	n := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2024-02-01"})
	it := Item{Payload: map[string]any{"pair": []any{n, o}}}
	id, _, err := e.k.DecideContradiction(e.ctx, it, "accept", "rev", "2023-01-01")
	failIf(t, id != "" || !errors.Is(err, fault.ErrInvalid) || len(e.all(FactLinks)) != 0, "retired %q, %v", id, err)
	e.wantSpan("the older fact", o, "2024-01-01.. committed")
}

// TestSummaryOfAFutureEndAndAMovedStart checks the tense of a fact that ends later and that a new start is noticed.
func TestSummaryOfAFutureEndAndAMovedStart(t *testing.T) {
	e := accounts(t, "Acme")
	x := e.ids["Acme"]
	f := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2024-01-01", to: "2099-01-01"})
	s := e.k.NewSummaries(e.ctx, nil)
	must(s.Refresh(e.ctx, nil, false))
	text := store.Str(must(s.Get(e.ctx, x)), "text")
	errIf(t, text != "Acme uses API (since 2024-01-01).", "summary %q", text)
	must(e.k.update(e.ctx, Assertions, expr.Eq("id", f), store.Row{"valid_from": "2023-01-01"}))
	errIf(t, !store.Bool(must(s.Get(e.ctx, x)), "stale"), "the summary is not stale after the start moved")
	must(s.Refresh(e.ctx, nil, false))
	text = store.Str(must(s.Get(e.ctx, x)), "text")
	errIf(t, text != "Acme uses API (since 2023-01-01).", "summary after the move %q", text)
	old := signature(must(s.Facts(e.ctx, x)), "Acme", false)
	must(e.k.update(e.ctx, EntitySummaries, expr.Eq("entity_id", x), store.Row{"locked": true, "source_hash": old}))
	st := must(s.Refresh(e.ctx, []string{x}, false))
	errIf(t, st["marked_stale"] != 0, "an upgrade marked a person's summary stale")
}

// TestRescoreLeavesDecidedFactsAlone rescores an open fact, a locked one, a tagged one and a rejected one.
func TestRescoreLeavesDecidedFactsAlone(t *testing.T) {
	e := accounts(t, "Acme", "Beta", "Gamma", "Delta")
	conf, ids := map[string]float64{}, []string{}
	for _, s := range []string{"Acme", "Beta", "Gamma", "Delta"} {
		ids = append(ids, e.put(raw{s: s, p: "p_uses", o: "SSO", from: "2024-01-01"}))
		conf[ids[len(ids)-1]] = 0.4
	}
	for _, err := range []error{e.k.AcceptFact(e.ctx, ids[1], "rev", ""),
		e.review.SetTag(e.ctx, "fact", ids[2], "REVIEWED", "rev"), e.k.RejectFact(e.ctx, ids[3], "rev", "", "")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	n := must(e.k.Rescore(e.ctx, conf, ids, "learner", "x"))
	errIf(t, n != 1, "%d facts changed, want 1", n)
	for i, want := range []float64{0.4, 1, 0.9, 0.9} {
		errIf(t, store.Float(e.row(Assertions, ids[i]), "confidence") != want, "fact %d has confidence %v", i,
			e.row(Assertions, ids[i])["confidence"])
	}
}

// TestDenialAfterAnotherDenial denies a value, asserts it and denies it again. The last denial ends the assertion.
func TestDenialAfterAnotherDenial(t *testing.T) {
	e := accounts(t, "Acme")
	d := e.write("Acme", "p_uses", "SSO", "2024-01-01", "", true)
	a := e.write("Acme", "p_uses", "SSO", "2024-03-01", "", false)
	d2 := e.write("Acme", "p_uses", "SSO", "2024-06-01", "", true)
	failIf(t, d2 == d, "the second denial was taken for the first")
	e.wantSpan("the first denial", d, "2024-01-01..2024-03-01 superseded")
	e.wantSpan("the assertion", a, "2024-03-01..2024-06-01 superseded")
	a2 := e.write("Acme", "p_uses", "SSO", "2024-09-01", "", false)
	failIf(t, a2 == a, "the second assertion was added to the one that had ended")
	must(e.k.Contradictions(e.ctx, nil))
	e.wantSpan("the second denial", d2, "2024-06-01..2024-09-01 superseded")
	e.wantSpan("the second assertion", a2, "2024-09-01.. committed")
}

// TestMergedNamesAndIdsStillLead resolves a name and writes and edits facts by the ids of a merged entity.
func TestMergedNamesAndIdsStillLead(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	a, b := e.ids["Acme Inc"], e.ids["Acme"]
	must(e.k.merge(e.ctx, a, b, "agent", "x", nil))
	id, isNew := must2(e.k.ResolveEntity(e.ctx, NewEntity{ClassID: "c_acc", Name: "Acme Inc"}))
	errIf(t, id != b || isNew, "the merged name leads to %s, new %v", id, isNew)
	f := e.write("Acme Inc", "p_uses", "SSO", "2024-01-01", "", false)
	errIf(t, e.row(Assertions, f)["subject_id"] != b, "the fact was written on the merged entity")
	must(e.k.merge(e.ctx, e.ids["API"], e.ids["SSO"], "agent", "x", nil))
	f = must(e.k.EditFact(e.ctx, f, FactEdit{ObjectID: e.ids["API"]}, "rev", ""))
	errIf(t, e.row(Assertions, f)["object_id"] != e.ids["SSO"], "the correction points at the merged entity")
}

// TestMergedFactCannotBeDecided edits and accepts a fact that was folded into another.
func TestMergedFactCannotBeDecided(t *testing.T) {
	e := accounts(t, "Acme")
	keep := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	lost := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	must(e.k.MergeFacts(e.ctx, keep, []string{lost}, "x"))
	_, err := e.k.EditFact(e.ctx, lost, FactEdit{ObjectID: e.ids["API"]}, "rev", "")
	errIf(t, !errors.Is(err, fault.ErrInvalid), "edit: %v", err)
	errIf(t, !errors.Is(e.k.AcceptFact(e.ctx, lost, "rev", ""), fault.ErrInvalid), "a merged fact was accepted")
}

// TestReopenAFutureEnd takes back a link that ended a fact on a day still to come.
func TestReopenAFutureEnd(t *testing.T) {
	e := accounts(t, "Acme")
	o := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	n := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2099-01-01"})
	if err := e.k.closeFact(e.ctx, e.row(Assertions, o), e.row(Assertions, n), "replacement", "", 1, "agent", "x",
		""); err != nil {
		t.Fatal(err)
	}
	e.wantSpan("the ended fact", o, "2024-01-01..2099-01-01 committed")
	must(e.k.UndoLink(e.ctx, store.Str(e.all(FactLinks)[0], "id"), "rev"))
	e.wantSpan("the fact after undo", o, "2024-01-01.. committed")
}

// TestFoldKeepsWhatWasSettled folds each fact of a settled pair into a new one and runs the pass again.
func TestFoldKeepsWhatWasSettled(t *testing.T) {
	e := accounts(t, "Acme")
	older := planted{s: "Acme", p: "p_int", o: "T1", status: "asserted", date: "2024-01-01", quote: "Acme is on T1."}
	newer := planted{s: "Acme", p: "p_int", o: "T2", status: "asserted", date: "2024-05-01",
		quote: "Acme moved from T1 to T2."}
	o1, n1 := e.fact(older), e.fact(newer)
	must(e.k.Contradictions(e.ctx, nil))
	must(e.k.UndoLink(e.ctx, store.Str(e.all(FactLinks)[0], "id"), "rev"))
	must(e.k.update(e.ctx, Assertions, expr.In("id", o1, n1), store.Row{"locked": false}))
	o2, n2 := e.fact(older), e.fact(newer)
	must(e.k.MergeFacts(e.ctx, o2, []string{o1}, "x"))
	must(e.k.MergeFacts(e.ctx, n2, []string{n1}, "x"))
	st := must(e.k.Contradictions(e.ctx, nil))
	errIf(t, st["retired"]+st["asked"] != 0, "a settled pair was judged again: %v", st)
	errIf(t, len(must(e.k.Links(e.ctx, o2, ""))) != 1, "the survivor does not show the link")
}

// TestRemovedFactReopensThroughFolds removes a fact into which the one that ended another was folded.
func TestRemovedFactReopensThroughFolds(t *testing.T) {
	e := accounts(t, "Acme")
	o := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	n1 := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2024-05-01"})
	n2 := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2024-05-01"})
	if err := e.k.closeFact(e.ctx, e.row(Assertions, o), e.row(Assertions, n1), "replacement", "", 1, "agent", "x",
		""); err != nil {
		t.Fatal(err)
	}
	must(e.k.MergeFacts(e.ctx, n2, []string{n1}, "x"))
	errIf(t, must(e.k.OnFactsRemoved(e.ctx, []string{n2}, "")) != 1, "nothing was reopened")
	e.wantSpan("the older fact", o, "2024-01-01.. committed")
}

// failingReview is a review store that refuses to close items and to set tags.
type failingReview struct{ *MemReview }

// errRefused is what failingReview answers.
var errRefused = errors.New("refused")

// SupersedeOpen refuses.
func (failingReview) SupersedeOpen(context.Context, string) error { return errRefused }

// SetTag refuses.
func (failingReview) SetTag(context.Context, string, string, string, string) error { return errRefused }

// TestGroupedWritesAreAllOrNothing breaks each operation half way. Nothing of it may stay.
func TestGroupedWritesAreAllOrNothing(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	base := e.world()
	e.k.review = failingReview{e.review}
	for name, run := range map[string]func() error{
		"SetValidity": func() error {
			_, err := e.k.SetValidity(e.ctx, f, "2023-01-01", "", "rev", "")
			return err
		},
		"MergeDuplicates": func() error {
			_, _, err := e.k.MergeDuplicates(e.ctx, nil, "")
			return err
		},
		"MergeEntities": func() error {
			return e.k.MergeEntities(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "human", "rev")
		},
	} {
		if err := run(); !errors.Is(err, errRefused) {
			t.Fatalf("%s: %v", name, err)
		}
		errIf(t, e.world() != base, "%s left a half-done change", name)
	}
}

// TestUndoMergeIsOneMoment checks that every version an undo writes has the same transaction time.
func TestUndoMergeIsOneMoment(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
	at := txNow()
	e.undo(mid)
	times := map[string]bool{}
	for _, v := range must(e.k.st.Rows(e.ctx, store.Versions, store.Query{Where: expr.Gt("tx_from", at)})) {
		times[store.Str(v, "tx_from")] = true
	}
	failIf(t, len(times) != 1, "the undo is spread over %d moments", len(times))
}

// TestRejectingAFactBringsBackWhatItEnded checks that what held before a wrong fact holds again when a person rejects
// that fact or says it was a denial, also when a person had confirmed the earlier value.
func TestRejectingAFactBringsBackWhatItEnded(t *testing.T) {
	reject := func(e *env, id string) { errIf(t, e.k.RejectFact(e.ctx, id, "ann", "", "") != nil, "reject") }
	deny := func(e *env, id string) {
		must(e.k.EditFact(e.ctx, id, FactEdit{AssertionStatus: "negated"}, "ann", ""))
	}
	for name, c := range map[string]struct {
		property, before, after string
		denial, locked          bool
		settle                  func(*env, string)
	}{
		"a newer value": {property: "p_sub", before: "Basic", after: "Pro", settle: reject},
		"a newer value after a confirmed": {property: "p_sub", before: "Basic", after: "Pro", locked: true,
			settle: reject},
		"a denial": {property: "p_uses", before: "SSO", after: "SSO", denial: true,
			settle: reject},
		"a value that was a denial": {property: "p_sub", before: "Basic", after: "Pro", settle: deny},
	} {
		t.Run(name, func(t *testing.T) {
			e := accounts(t, "Acme")
			e.entity("Basic", "c_plan")
			e.entity("Pro", "c_plan")
			old := e.write("Acme", c.property, c.before, "2024-01-01", "", false)
			wrong := e.write("Acme", c.property, c.after, "2025-01-01", "", c.denial)
			if c.locked {
				errIf(t, e.k.AcceptFact(e.ctx, old, "ann", "") != nil, "accept")
			}
			failIf(t, e.span(old) != "2024-01-01..2025-01-01 superseded", "before: %s", e.span(old))
			c.settle(e, wrong)
			errIf(t, e.span(old) != "2024-01-01.. committed", "after: %s", e.span(old))
		})
	}
}

// TestRejectingAReplacementReopensWhatItEnded checks the values that the pass over contradictions had ended, which a
// corrected value still ends.
func TestRejectingAReplacementReopensWhatItEnded(t *testing.T) {
	for name, want := range map[string]string{"reject": "2024-01-01.. committed",
		"correct": "2024-01-01..2025-01-01 superseded"} {
		e := accounts(t, "Acme")
		e.entity("Audit", "c_feature")
		old := e.write("Acme", "p_uses", "SSO", "2024-01-01", "", false)
		wrong := e.write("Acme", "p_uses", "Audit", "2025-01-01", "", false)
		if err := e.k.closeFact(e.ctx, e.row(Assertions, old), e.row(Assertions, wrong), "replacement",
			"instead of SSO", 0.9, "agent", "contradiction", ""); err != nil {
			t.Fatal(err)
		}
		if name == "reject" {
			errIf(t, e.k.RejectFact(e.ctx, wrong, "ann", "", "") != nil, "reject")
		} else {
			id := must(e.k.EditFact(e.ctx, wrong, FactEdit{ObjectID: e.entity("Export", "c_feature")}, "ann", ""))
			errIf(t, len(must(e.k.Links(e.ctx, id, "applied"))) != 1, "the correction ends nothing")
		}
		errIf(t, e.span(old) != want, "%s: %s", name, e.span(old))
	}
}

// KnowledgeService end to end over Connect, in process: every call on the planted scenario.

// client serves the domain and returns a client of it.
func client(t *testing.T, e *env) knowledgev1connect.KnowledgeServiceClient {
	srv := rpc.NewServer(nil)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return knowledgev1connect.NewKnowledgeServiceHandler(&Handler{K: e.k}, opts...)
	})
	ts := httptest.NewServer(srv.Mux)
	t.Cleanup(ts.Close)
	return knowledgev1connect.NewKnowledgeServiceClient(ts.Client(), ts.URL)
}

// call runs a unary call and fails the test on an error.
func call[Req, Res any](t *testing.T, fn func(context.Context, *connect.Request[Req]) (*connect.Response[Res], error),
	req *Req) *Res {
	t.Helper()
	r, err := fn(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	return r.Msg
}

// TestHandlerWriteAndRead writes facts over the service and reads them back every way.
func TestHandlerWriteAndRead(t *testing.T) {
	e := newEnv(t, nil)
	c := client(t, e)
	day := func(s string) *timestamppb.Timestamp { return bitemporal.Stamp(s) }
	w := call(t, c.WriteFacts, &knowledgev1.WriteFactsRequest{
		Entities: []*knowledgev1.Entity{{Id: "x1", Name: "Globex", ClassIri: "c_acc"},
			{Id: "x2", Name: "SSO", ClassIri: "c_feature"}, {Id: "x3", Name: "Dana Rahimi", ClassIri: "c_contact"}},
		Facts: []*knowledgev1.Fact{
			{SubjectId: "x1", PropertyIri: "p_uses", Object: &knowledgev1.Value{V: &knowledgev1.Value_EntityId{
				EntityId: "x2"}}, Validity: &commonv1.Validity{From: day("2026-02-01")},
				Provenance: &commonv1.Provenance{Confidence: 0.9, Evidence: []*commonv1.Span{{DocId: "d1", Start: 0,
					End: 16, Quote: "Globex uses SSO."}}}},
			{SubjectId: "x3", PropertyIri: "p_works", Object: &knowledgev1.Value{V: &knowledgev1.Value_EntityId{
				EntityId: "x1"}}, Validity: &commonv1.Validity{From: day("2026-02-05")},
				Provenance: &commonv1.Provenance{Confidence: 0.9}},
			{SubjectId: "x3", PropertyIri: "p_email", Object: &knowledgev1.Value{V: &knowledgev1.Value_Text{
				Text: "dana@globex.example"}}, Provenance: &commonv1.Provenance{Confidence: 0.9}}},
		Models: &commonv1.Models{All: &commonv1.ModelSpec{Model: "claude-opus-5-5", Effort: "high"}}})
	failIf(t, len(w.EntityIds) != 3 || len(w.FactIds) != 3 || w.EntityIds[0] != "x1", "write %v", w)
	view := call(t, c.GetEntity, &knowledgev1.GetEntityRequest{Id: "x1"})
	failIf(t, view.Entity.GetName() != "Globex" || len(view.Facts) != 1 || len(view.Incoming) != 1 ||
		!strings.Contains(view.Summary, "Globex uses SSO (since 2026-02-01)."), "view %v", view)
	f := view.Facts[0]
	from := f.GetValidity().GetFrom().AsTime().Format("2006-01-02")
	failIf(t, f.GetObject().GetEntityId() != "x2" || from != "2026-02-01" ||
		f.GetReview() != commonv1.ReviewStatus_REVIEW_STATUS_UNREVIEWED || len(f.GetProvenance().GetEvidence()) != 1,
		"fact %v", f)
	ents := call(t, c.ListEntities, &knowledgev1.ListEntitiesRequest{ClassIri: "c_person",
		Page: &commonv1.PageRequest{Size: 1}})
	failIf(t, len(ents.Entities) != 1 || ents.Entities[0].GetName() != "Dana Rahimi" || ents.Page.GetTotal() != 1,
		"entities %v", ents)
	facts := call(t, c.ListFacts, &knowledgev1.ListFactsRequest{SubjectId: "x3", Page: &commonv1.PageRequest{Size: 1}})
	failIf(t, len(facts.Facts) != 1 || facts.Page.GetNext() != "1" || facts.Page.GetTotal() != 2, "facts %v", facts)
	editCalls(t, c, w)
	graphCalls(t, c)
}

// editCalls checks a person's edits on what TestHandlerWriteAndRead wrote.
func editCalls(t *testing.T, c knowledgev1connect.KnowledgeServiceClient, w *knowledgev1.WriteFactsResponse) {
	t.Helper()
	human := &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "dana"}
	day := func(s string) *timestamppb.Timestamp { return bitemporal.Stamp(s) }
	email := w.FactIds[2]
	ed := call(t, c.EditFact, &knowledgev1.EditFactRequest{FactId: email, Author: human,
		Object: &knowledgev1.Value{V: &knowledgev1.Value_Text{Text: "dana.rahimi@globex.example"}}})
	failIf(t, ed.GetId() == email || ed.GetObject().GetText() != "dana.rahimi@globex.example" || !ed.GetLocked() ||
		ed.GetReview() != commonv1.ReviewStatus_REVIEW_STATUS_REVIEWED, "edited %v", ed)
	h := call(t, c.FactHistory, &knowledgev1.FactHistoryRequest{FactId: email})
	failIf(t, len(h.Versions) != 2 || h.Versions[1].GetStatus() != "rejected", "history %v", h.Versions)
	_, err := c.EditFact(context.Background(), connect.NewRequest(&knowledgev1.EditFactRequest{FactId: email,
		Author: human, Object: &knowledgev1.Value{V: &knowledgev1.Value_Text{Text: "x"}}}))
	failIf(t, rpc.CodeOf(err) != connect.CodeInvalidArgument ||
		!strings.Contains(err.Error(), "this fact is rejected and can no longer be edited"),
		"edit of a rejected fact: %v", err)
	sv := call(t, c.SetValidity, &knowledgev1.SetValidityRequest{FactId: w.FactIds[0], Author: human,
		Validity: &commonv1.Validity{From: day("2026-01-01")}})
	failIf(t, !sv.GetLocked() || sv.GetValidity().GetFrom().AsTime().Format("2006-01-02") != "2026-01-01",
		"validity %v", sv)
	_, err = c.SetValidity(context.Background(), connect.NewRequest(&knowledgev1.SetValidityRequest{
		FactId: w.FactIds[0], Validity: &commonv1.Validity{From: day("2026-05-01"), To: day("2026-04-01")}}))
	failIf(t, rpc.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(),
		"valid_from must be before valid_to"), "bad interval: %v", err)
	rt := call(t, c.Retype, &knowledgev1.RetypeRequest{EntityId: "x1", ClassIri: "c_org", Author: human})
	failIf(t, rt.GetClassIri() != "c_org" || !rt.GetLocked() ||
		rt.GetReview() != commonv1.ReviewStatus_REVIEW_STATUS_REVIEWED,
		"retyped %v", rt)
	_, err = c.GetEntity(context.Background(), connect.NewRequest(&knowledgev1.GetEntityRequest{Id: "nope"}))
	failIf(t, rpc.CodeOf(err) != connect.CodeNotFound, "missing entity: %v", err)
}

// graphCalls checks neighbours, paths, timeline, snapshot and diff on what TestHandlerWriteAndRead wrote.
func graphCalls(t *testing.T, c knowledgev1connect.KnowledgeServiceClient) {
	t.Helper()
	nb := call(t, c.Neighbours, &knowledgev1.NeighboursRequest{EntityId: "x3", Depth: 2})
	failIf(t, len(nb.Entities) != 3 || nb.Entities[0].GetId() != "x3" || len(nb.Edges) != 2, "neighbours %v", nb)
	ps := call(t, c.Paths, &knowledgev1.PathsRequest{From: "x3", To: "x2"})
	failIf(t, len(ps.Paths) != 1 || len(ps.Paths[0].Edges) != 2 || ps.Paths[0].Edges[1].GetTo() != "x2", "paths %v", ps)
	tl := call(t, c.Timeline, &knowledgev1.TimelineRequest{EntityId: "x1"})
	failIf(t, tl.Entity.GetId() != "x1" || len(tl.Bands) != 2 || tl.Bands[0].GetPropertyIri() != "p_uses" ||
		len(tl.Bands[0].Versions) != 2, "timeline %v", tl)
	before := &commonv1.TimePoint{KnownAt: tl.Bands[0].Versions[0].GetRecordedAt()}
	snap := call(t, c.Snapshot, &knowledgev1.SnapshotRequest{At: before})
	if len(snap.Facts) == 0 {
		t.Fatal("empty snapshot")
	}
	early := &commonv1.TimePoint{KnownAt: timestamppb.New(time.Unix(0, 0))}
	d := call(t, c.Diff, &knowledgev1.DiffRequest{From: early, To: &commonv1.TimePoint{}})
	failIf(t, len(d.Added) != 4 || len(d.Removed) != 0, "diff added %d removed %d", len(d.Added), len(d.Removed))
}

// TestHandlerPasses runs resolution, merges, contradictions, duplicates, summaries and watch over the service.
func TestHandlerPasses(t *testing.T) {
	e, _, _ := build(t)
	c := client(t, e)
	human := &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "george"}
	mc := call(t, c.MergeCandidates, &knowledgev1.MergeCandidatesRequest{Limit: 3})
	failIf(t, len(mc.Candidates) != 3 || mc.Candidates[0].GetScore() < mc.Candidates[2].GetScore(), "candidates %v", mc)
	m := call(t, c.Merge, &knowledgev1.MergeRequest{Survivor: e.ids["Acme Corporation"],
		Merged: []string{e.ids["Acme Corp"]}, Author: human})
	failIf(t, m.GetMergeId() == "" || m.Survivor.GetId() != e.ids["Acme Corporation"] || m.GetFactsMoved() == 0,
		"merge %v", m)
	u := call(t, c.UndoMerge, &knowledgev1.UndoMergeRequest{MergeId: m.GetMergeId(), Author: human})
	failIf(t, u.Survivor.GetId() != e.ids["Acme Corp"] || u.GetFactsMoved() != m.GetFactsMoved(), "undo %v", u)
	_, err := c.UndoMerge(context.Background(), connect.NewRequest(&knowledgev1.UndoMergeRequest{
		MergeId: m.GetMergeId()}))
	failIf(t, rpc.CodeOf(err) != connect.CodeInvalidArgument ||
		!strings.Contains(err.Error(), "merge is already undone"),
		"second undo: %v", err)
	con := call(t, c.Contradictions, &knowledgev1.ContradictionsRequest{})
	applied, open := 0, 0
	for _, it := range con.Items {
		switch it.GetResolution() {
		case "applied":
			applied++
		case "open":
			open++
		}
		failIf(t, it.A.GetId() == "" || it.B.GetId() == "", "item %v", it)
	}
	failIf(t, applied != 5 || open != 2 || con.Page.GetTotal() != 7,
		"contradictions applied %d open %d total %d", applied, open, con.Page.GetTotal())
	dup := call(t, c.Duplicates, &knowledgev1.DuplicatesRequest{})
	failIf(t, len(dup.Groups) != 0, "duplicates %v", dup)
	s := call(t, c.Summary, &knowledgev1.SummaryRequest{EntityId: e.ids["Globex"]})
	failIf(t, !strings.Contains(s.GetText(), "Earlier: Globex uses SSO (until 2026-05-01).") || len(s.FactIds) == 0,
		"summary %v", s)
	watch(t, c)
}

// watch reads the ABox log from the start and stops when the call times out.
func watch(t *testing.T, c knowledgev1connect.KnowledgeServiceClient) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	st, err := c.Watch(ctx, connect.NewRequest(&knowledgev1.WatchRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	n, last := 0, int64(0)
	for st.Receive() {
		ev := st.Msg()
		failIf(t, ev.GetSeq() <= last || ev.GetKind() == "", "event %v after %d", ev, last)
		last = ev.GetSeq()
		n++
	}
	if err := st.Err(); err != nil && !errors.Is(err, context.DeadlineExceeded) &&
		rpc.CodeOf(err) != connect.CodeDeadlineExceeded {
		t.Fatal(err)
	}
	failIf(t, n < 34, "%d events", n)
}

// Test helpers: a knowledge domain over a fresh schema with the scenario ontology, and builders for entities,
// documents and facts written straight to the store (so a test does not depend on extraction).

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
		"status": "committed", "valid_from": basic.NilIfBlank(f.date), "valid_to": nil, "ontology_version": o.Version(),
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

// Tests of facts that wait only because their ends are of other kinds than their relation was made for.

// TestOneQuestionPerRelation writes facts whose relation was made for other kinds. All of them wait and are kept, but
// the list of doubts asks once for each relation and kinds. What a person wrote always asks for itself.
func TestOneQuestionPerRelation(t *testing.T) {
	e := accounts(t, "Acme")
	person, sso := e.entity("Ana", "c_contact"), e.entity("SSO", "c_feature")
	tool, api := e.entity("Jira", "c_tool"), e.entity("API", "c_feature")
	stats := WriteStats{}
	write := func(s, p, o, origin string) string {
		return must(e.k.WriteFact(e.ctx, FactIn{SubjectID: s, PropertyID: p, ObjectID: o, Origin: origin,
			Confidence: 0.9}, stats))
	}
	open := func() int {
		n := 0
		for _, it := range must(e.review.Items(e.ctx, "violation")) {
			if it.Status == "open" {
				n++
			}
		}
		return n
	}
	first := write(person, "p_uses", sso, "agent")
	second := write(person, "p_uses", api, "agent")
	failIf(t, open() != 1, "%d questions for one relation and one kind", open())
	for _, id := range []string{first, second} {
		failIf(t, store.Str(e.row(Assertions, id), "status") != "pending", "a fact does not wait: %s", e.span(id))
	}
	write(e.ids["Acme"], "p_uses", tool, "agent")
	failIf(t, open() != 2, "%d questions once another kind came", open())
	write(person, "p_int", tool, "agent")
	failIf(t, open() != 3, "%d questions once another relation came", open())
	errIf(t, stats["queued"] != 4, "%d facts wait, not 4", stats["queued"])
	must(0, e.review.SupersedeOpen(e.ctx, first))
	write(tool, "p_int", tool, "agent")
	write(person, "p_uses", tool, "human")
	write(person, "p_uses", e.entity("Slack", "c_tool"), "human")
	failIf(t, open() != 5, "%d questions, a person's facts ask for themselves", open())
}

// TestOnlyKinds tells a doubt about the ontology from one about the value.
func TestOnlyKinds(t *testing.T) {
	kinds := []any{"domain: tool is not a account", "range: plan is not a tool"}
	errIf(t, !OnlyKinds(kinds), "kinds alone")
	errIf(t, OnlyKinds(append(kinds, "datatype: expected date, got string")), "a wrong value too")
	errIf(t, OnlyKinds(nil), "nothing is wrong")
}

// The port of tests/test_knowledge.py: name evidence, locked and suggest-mode resolution, the rule wording,
// model-mode contradictions with a fake judge, facts current again when what ended them is removed, summaries
// with history and a person's wording, contradiction items decided by a person, and the LLM judge against a fake
// generator.

// TestNameEvidence checks the name scores and that they are symmetric.
func TestNameEvidence(t *testing.T) {
	cases := []struct {
		a, b      string
		low, high float64
	}{
		{"Acme Corp", "Acme Corporation", 0.95, 1.0}, {"Acme, Inc.", "ACME", 0.95, 1.0},
		{"International Business Machines", "IBM", 0.85, 0.85}, {"J. Smith", "John Smith", 0.85, 0.85},
		{"Juniper", "Juniper Labs", 0.8, 0.8}, {"Juniper Labs", "Juniper Retail", 0, 0},
		{"John Smith", "Jane Smith", 0, 0.84}, {"Summit", "Apex", 0, 0},
		{"C++", "C#", 0, 0}, {"C", "C++", 0, 0}, {"Paramount", "Paramount+", 0, 0}, {"C++", "c++", 0.95, 1.0},
		{"Αθήνα", "ΑΘΗΝΑ", 0.95, 1.0}, {"Αθήνα", "Πάτρα", 0, 0}, {"Café Zürich", "cafe zurich", 0.95, 1.0},
		{"Δημόσια Επιχείρηση Ηλεκτρισμού", "ΔΕΗ", 0.85, 0.85}, {"Γ. Παπαδόπουλος", "Γιώργος Παπαδόπουλος", 0.85, 0.85},
		{"東京", "大阪", 0, 0},
	}
	for _, c := range cases {
		s, _ := nameEvidence(c.a, c.b)
		r, _ := nameEvidence(c.b, c.a)
		errIf(t, s < c.low || s > c.high || s != r,
			"NameEvidence(%q, %q) = %v (reverse %v), want in [%v, %v]", c.a, c.b, s, r, c.low, c.high)
	}
}

// TestValuesInOtherAlphabets checks that values are one when only accents, case or a letter differ, and else are not.
func TestValuesInOtherAlphabets(t *testing.T) {
	cases := []struct {
		a, b string
		same bool
	}{
		{"Ηλεκτρονικό εμπόριο", "ΗΛΕΚΤΡΟΝΙΚΟ ΕΜΠΟΡΙΟ", true}, {"Ηλεκτρονικό εμπόριο", "Ηλεκτρονικό εμπόρια", true},
		{"Αθήνα", "Πάτρα", false}, {"Αθήνα", "Αθήνη", false}, {"★★★", "★", false}, {"café", "caf", false},
		{"electronic commerce", "electronic comerce", true}, {"electronic commerce", "electronic trade", false},
	}
	for _, c := range cases {
		got := defaultNearParams().near(valueKey(store.Row{"value": c.a}), valueKey(store.Row{"value": c.b}))
		errIf(t, got != c.same, "%q and %q are the same value: %v, want %v", c.a, c.b, got, c.same)
	}
}

// TestValuesWithNumbersAndSigns checks that a point, a sign or a currency tells two values apart, and that spacing,
// case and a comma between thousands do not.
func TestValuesWithNumbersAndSigns(t *testing.T) {
	cases := []struct {
		a, b string
		same bool
	}{
		{"$1.5M", "$15M", false}, {"1.5%", "15%", false}, {"1.11.2", "11.1.2", false}, {"C", "C++", false},
		{"C#", "C++", false}, {"2-10 people", "210 people", false}, {"2 10 people", "210 people", false},
		{"A+", "A-", false}, {"A", "A-", false}, {"-5 °C", "5 °C", false}, {"$5M", "€5M", false},
		{"enterprise+", "enterprise", false}, {"1,500 seats", "1500 Seats", true}, {"5 GB", "5GB.", true},
		{"e-mail", "Email", true}, {"1.50", "1.5", true}, {"“Gold”", "gold", true},
	}
	for _, c := range cases {
		got := defaultNearParams().near(valueKey(store.Row{"value": c.a}), valueKey(store.Row{"value": c.b}))
		errIf(t, got != c.same, "%q and %q are the same value: %v, want %v", c.a, c.b, got, c.same)
	}
}

// TestNamesThatDifferInASignStayApart checks that a name finds the entity called exactly that.
func TestNamesThatDifferInASignStayApart(t *testing.T) {
	e := newEnv(t, nil)
	seen := map[string]bool{}
	for _, n := range []string{"C++", "C#", "C", "Release 1.5", "Release 15"} {
		id, _, err := e.k.ResolveEntity(e.ctx, NewEntity{ClassID: "c_acc", Name: n})
		again, _, _ := e.k.ResolveEntity(e.ctx, NewEntity{ClassID: "c_acc", Name: strings.ToLower(n)})
		errIf(t, err != nil || seen[id] || again != id, "%s is %s, then %s (%v)", n, id, again, err)
		seen[id] = true
	}
}

// TestStrongNameWithoutContextIsSuggestedAndLockedPairsNeverMerge checks that names alone only suggest and two
// locked entities are never merged.
func TestStrongNameWithoutContextIsSuggestedAndLockedPairsNeverMerge(t *testing.T) {
	e, _, _ := build(t)
	a, b := e.entity("Zephyr Corp", "c_acc"), e.entity("Zephyr Corporation", "c_acc")
	must(e.k.update(e.ctx, Entities, expr.In("id", e.ids["Acme Corp"], e.ids["Acme Corporation"]),
		store.Row{"locked": true}))
	must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	merged := map[[2]string]bool{}
	for _, m := range e.all(EntityMerges) {
		merged[pairOf(store.Str(m, "source_id"), store.Str(m, "target_id"))] = true
	}
	asked := map[[2]string]bool{}
	for _, it := range must(e.review.Items(e.ctx, "duplicate")) {
		p := store.Strings(it.Payload, "pair")
		asked[pairOf(p[0], p[1])] = true
	}
	for _, p := range [][2]string{pairOf(a, b), pairOf(e.ids["Acme Corp"], e.ids["Acme Corporation"])} {
		errIf(t, merged[p] || !asked[p], "pair %v: merged %v asked %v, want only asked", p, merged[p], asked[p])
	}
}

// TestSuggestModeNeverMerges checks that without auto merge every pair is only suggested.
func TestSuggestModeNeverMerges(t *testing.T) {
	e, _, _ := build(t)
	p := defaultResParams()
	p.AutoMerge = false
	out := must(e.k.NewResolver(p).Run(e.ctx, ""))
	failIf(t, out["merged"] != 0 || out["suggested"] < 5 || len(e.all(EntityMerges)) != 0,
		"suggest mode: %v, %d merges", out, len(e.all(EntityMerges)))
}

// TestRuleWording checks which wordings say the older value ended.
func TestRuleWording(t *testing.T) {
	old := FactCard{Names: []string{"Slack"}}
	yes := []string{"We moved from Slack to Teams.", "They are on Teams now instead of Slack.",
		"Slack was replaced by Teams.", "They used to use Slack.", "We dropped Slack last quarter."}
	no := []string{"We also added Teams alongside Slack.", "We moved from Berlin to Paris and use Teams.",
		"Teams works well with Slackline."}
	for _, q := range yes {
		if v, _, _ := ruleContradicts(FactCard{Quotes: []string{q}}, old); v != "contradicts" {
			t.Errorf("%q: %s, want contradicts", q, v)
		}
	}
	for _, q := range no {
		if v, _, _ := ruleContradicts(FactCard{Quotes: []string{q}}, old); v != "compatible" {
			t.Errorf("%q: %s, want compatible", q, v)
		}
	}
}

// countingJudge says Zendesk ends Jira and counts its calls.
type countingJudge struct {
	calls  int
	models []*commonv1.Models
}

// Name names the judge.
func (j *countingJudge) Name() string { return "counting" }

// Contradicts answers contradicts for Zendesk after Jira.
func (j *countingJudge) Contradicts(_ context.Context, m *commonv1.Models, newF, oldF FactCard) (string, float64,
	error) {
	j.calls++
	j.models = append(j.models, m)
	if newF.Value == "Zendesk" && oldF.Value == "Jira" {
		return "contradicts", 0.9, nil
	}
	return "compatible", 0.9, nil
}

// Summarize writes nothing.
func (j *countingJudge) Summarize(context.Context, *commonv1.Models, map[string]any, []map[string]any) (
	[]Drafted, error) {
	return nil, nil
}

// TestModelModeAsksOnlyWhenTheWordingSignalsAChange checks the model is asked only about pairs with change wording,
// with the request's models, and that its verdict retires the older fact.
func TestModelModeAsksOnlyWhenTheWordingSignalsAChange(t *testing.T) {
	j := &countingJudge{}
	e, _, _ := build(t, func(o *Options) { o.Judge = j })
	doc := e.doc("2026-09-01")
	for _, f := range [][3]string{{"Jira", "2026-01-01", "Initech integrates with Jira."},
		{"Zendesk", "2026-09-01", "Initech changed its ticketing tool and now integrates with Zendesk."}} {
		aid := must(e.k.insert(e.ctx, Assertions, store.Row{"subject_id": e.ids["Initech"], "property_id": "p_int",
			"object_id": e.ids[f[0]], "assertion_status": "asserted", "confidence": 0.9, "status": "committed",
			"valid_from": f[1], "origin": "agent", "locked": false, "features": map[string]any{}}))
		must(e.k.AddEvidence(e.ctx, "assertion", aid, Span{DocID: doc, End: len(f[2]), Quote: f[2]}))
	}
	must(e.k.Contradictions(e.ctx, nil))
	failIf(t, j.calls != 0, "rules mode asked the model %d times", j.calls)
	models := &commonv1.Models{All: &commonv1.ModelSpec{Model: "claude-opus-5-5", Effort: "high"}}
	e.k.SetModes(Modes{Resolution: "auto", Contradiction: "model", Summaries: "template"})
	out := must(e.k.Contradictions(e.ctx, models))
	failIf(t, j.calls == 0 || j.calls != out["model_calls"] || j.calls > 6, "model calls %d, stats %v", j.calls, out)
	for _, m := range j.models {
		if m != models {
			t.Fatal("the judge did not get the request's models")
		}
	}
	for _, a := range must(e.k.rows(e.ctx, Assertions, expr.Eq("subject_id", e.ids["Initech"]))) {
		if store.Str(a, "object_id") == e.ids["Jira"] {
			failIf(t, store.Str(a, "status") != "superseded" || store.Str(a, "valid_to") != "2026-09-01",
				"Jira: %v until %v", a["status"], a["valid_to"])
		}
	}
}

// TestFactIsCurrentAgainWhenWhatEndedItIsRemoved checks OnFactsRemoved.
func TestFactIsCurrentAgainWhenWhatEndedItIsRemoved(t *testing.T) {
	e, _, _ := build(t)
	must(e.k.Contradictions(e.ctx, nil))
	l := must(e.k.Links(e.ctx, "", "applied"))[0]
	if st := store.Str(e.row(Assertions, store.Str(l, "b_id")), "status"); st != "superseded" {
		t.Fatalf("status %s", st)
	}
	if n := must(e.k.OnFactsRemoved(e.ctx, []string{store.Str(l, "a_id")}, "")); n != 1 {
		t.Fatalf("reopened %d", n)
	}
	a := e.row(Assertions, store.Str(l, "b_id"))
	links := must(e.k.Links(e.ctx, store.Str(l, "b_id"), "applied"))
	failIf(t, store.Str(a, "status") != "committed" || store.Str(a, "valid_to") != "" || len(links) != 0,
		"after removal: %v %v links %d", a["status"], a["valid_to"], len(links))
}

// TestSummaryFollowsTheFactsKeepsHistoryAndRespectsAPersonsWording follows one summary through its versions.
func TestSummaryFollowsTheFactsKeepsHistoryAndRespectsAPersonsWording(t *testing.T) {
	e, _, _ := build(t)
	sm := e.k.NewSummaries(e.ctx, nil)
	if w := must(sm.Refresh(e.ctx, nil, false))["written"]; w <= 20 {
		t.Fatalf("written %d", w)
	}
	if w := must(e.k.NewSummaries(e.ctx, nil).Refresh(e.ctx, nil, false))["written"]; w != 0 {
		t.Fatalf("second refresh wrote %d", w)
	}
	g := e.ids["Globex"]
	v1 := must(sm.Get(e.ctx, g))
	failIf(t, store.Int(v1, "version") != 1 || store.Bool(v1, "stale"), "v1 %v stale %v", v1["version"], v1["stale"])
	for _, s := range store.List(v1, "sentences") {
		m := s.(map[string]any)
		failIf(t, len(store.List(m, "quotes")) == 0 || len(store.List(m, "fact_ids")) == 0,
			"unsupported sentence %v", m["text"])
	}
	wantIn(t, store.Str(v1, "text"), "Globex uses SSO and Sandbox.", "Denied: Globex uses Sandbox and SSO.")
	must(e.k.Contradictions(e.ctx, nil))
	if !store.Bool(must(sm.Get(e.ctx, g)), "stale") {
		t.Fatal("summary not stale after the facts moved on")
	}
	must(e.k.NewSummaries(e.ctx, nil).Refresh(e.ctx, nil, false))
	v2 := must(sm.Get(e.ctx, g))
	failIf(t, store.Int(v2, "version") != 2 || store.Bool(v2, "stale"), "v2 %v stale %v", v2["version"], v2["stale"])
	text := store.Str(v2, "text")
	wantIn(t, text, "Earlier: Globex uses SSO (until 2026-05-01).",
		"Earlier: Globex integrates with Slack (until 2026-06-01).", "Globex integrates with Teams",
		"Denied earlier: Globex uses Sandbox (until 2026-03-10).")
	failIf(t, strings.Contains(text, "Earlier: Globex uses Sandbox"), "text %q", text)
	summaryByPerson(t, e, sm, g)
}

// summaryByPerson continues the summary test: history, a person's wording, rejection staleness and release.
func summaryByPerson(t *testing.T, e *env, sm *Summaries, g string) {
	t.Helper()
	var vs []int64
	for _, h := range must(sm.History(e.ctx, g)) {
		vs = append(vs, store.Int(h, "version"))
	}
	failIf(t, len(vs) != 2 || vs[0] != 2 || vs[1] != 1, "history %v", vs)
	mine := must(sm.Write(e.ctx, g, "Globex is our reference customer in the Nordics.", "george"))
	failIf(t, !store.Bool(mine, "locked") || store.Str(mine, "origin") != "human" || store.Int(mine, "version") != 3,
		"written %v", mine)
	must(e.k.NewSummaries(e.ctx, nil).Refresh(e.ctx, nil, true))
	if !strings.HasPrefix(store.Str(must(sm.Get(e.ctx, g)), "text"), "Globex is our reference") {
		t.Fatal("a person's summary was overwritten")
	}
	must(e.k.update(e.ctx, Assertions, expr.Eq("subject_id", g), store.Row{"confidence": 0.5}))
	if store.Bool(must(sm.Get(e.ctx, g)), "stale") {
		t.Fatal("confidence made the summary stale")
	}
	one := must(e.k.rows(e.ctx, Assertions, expr.And(expr.Eq("subject_id", g), expr.Eq("status", "committed"))))[0]
	must(0, e.review.SetTag(e.ctx, "assertion", store.Str(one, "id"), "REJECTED", "george"))
	must(e.k.NewSummaries(e.ctx, nil).Refresh(e.ctx, nil, false))
	got := must(sm.Get(e.ctx, g))
	failIf(t, !store.Bool(got, "stale") || store.Int(got, "version") != 3,
		"after rejection: stale %v version %v", got["stale"], got["version"])
	back := must(sm.Release(e.ctx, g, "george"))
	failIf(t, store.Int(back, "version") != 4 || store.Bool(back, "locked") || store.Bool(back, "stale") ||
		store.Str(back, "origin") != "agent", "released %v", back)
}

// wantIn fails unless every part is in the text.
func wantIn(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		errIf(t, !strings.Contains(text, p), "%q not in %q", p, text)
	}
}

// TestContradictionItemCanBeAcceptedWithADateOrRejected decides the two items the scenario asks about.
func TestContradictionItemCanBeAcceptedWithADateOrRejected(t *testing.T) {
	e, _, _ := build(t)
	must(e.k.Contradictions(e.ctx, nil))
	items := map[string]Item{}
	for _, it := range must(e.review.Items(e.ctx, "contradiction")) {
		items[store.Str(it.Payload, "reason")] = it
	}
	rep, den := items["replacement"], items["denial"]
	failIf(t, len(items) != 2 || rep.ID == "" || den.ID == "", "items %v", items)
	older := e.row(Assertions, store.Strings(rep.Payload, "pair")[1])
	failIf(t, !store.Bool(older, "locked") || store.Str(rep.Payload, "valid_to") != "2026-08-01" ||
		!strings.Contains(store.Str(rep.Payload, "detail"), "switched from Jira"), "replacement item %v", rep.Payload)
	id, when := must2(e.k.DecideContradiction(e.ctx, rep, "edit", "george", "2026-07-15"))
	a := e.row(Assertions, id)
	failIf(t, id != store.Str(older, "id") || when != "2026-07-15" || store.Str(a, "status") != "superseded" ||
		store.Str(a, "valid_to") != "2026-07-15", "decided %s %s: %v %v", id, when, a["status"], a["valid_to"])
	must2(e.k.DecideContradiction(e.ctx, den, "reject", "george", ""))
	for _, it := range []Item{rep, den} {
		must(0, e.review.SupersedeOpen(e.ctx, it.TargetID))
	}
	again := must(e.k.Contradictions(e.ctx, nil))
	failIf(t, again["retired"]+again["asked"] != 0, "second run %v", again)
}

// must2 panics on an error of a call with two results.
func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// fakeGen answers by the start of the system prompt and records the requests.
type fakeGen struct {
	answers map[string]map[string]any
	reqs    []*gatewayv1.GenerateRequest
}

// Generate answers one request.
func (f *fakeGen) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	f.reqs = append(f.reqs, r)
	for k, v := range f.answers {
		if strings.HasPrefix(r.GetSystem(), k) {
			s, err := structpb.NewStruct(v)
			return &gatewayv1.GenerateResponse{Structured: s}, err
		}
	}
	return &gatewayv1.GenerateResponse{}, nil
}

// TestLLMJudgeStepsAgainstAFakeGenerator checks both model steps, the default model and an override.
func TestLLMJudgeStepsAgainstAFakeGenerator(t *testing.T) {
	gen := &fakeGen{answers: map[string]map[string]any{
		"Two facts about the same subject": {"verdict": "contradicts", "confidence": 0.9},
		"Write a short summary": {"sentences": []any{
			map[string]any{"text": "Globex integrates with Teams.", "fact_ids": []any{"KEEP"}},
			map[string]any{"text": "Globex is about to churn.", "fact_ids": []any{}}}}}}
	j := llmJudge{Gen: gen}
	v, c := must2(j.Contradicts(context.Background(), nil, FactCard{Subject: "Globex", Property: "integrates with",
		Value: "Teams", Quotes: []string{"We moved to Teams."}}, FactCard{Subject: "Globex",
		Property: "integrates with", Value: "Slack", Quotes: []string{}}))
	failIf(t, v != "contradicts" || c != 0.9, "contradicts = %s %v", v, c)
	if m := gen.reqs[0].GetModel(); m.GetModel() != "claude-haiku-5-5" || gen.reqs[0].GetContext().GetStep() !=
		"contradict" {
		t.Fatalf("default model %v step %s", m, gen.reqs[0].GetContext().GetStep())
	}
	e, _, _ := build(t, func(o *Options) { o.LLM = gen })
	over := &commonv1.Models{Steps: map[string]*commonv1.ModelSpec{"summarize": {Model: "claude-opus-5-5",
		Effort: "high"}}}
	sm := e.k.NewSummaries(e.ctx, over).WithMode("model")
	c2 := must(sm.context(e.ctx))
	facts := sm.facts(e.ids["Globex"], c2)
	gen.answers["Write a short summary"]["sentences"].([]any)[0].(map[string]any)["fact_ids"] = []any{facts[0].ID}
	b := must(sm.Build(e.ctx, map[string]any{"name": "Globex", "class": "account"}, facts))
	failIf(t, len(b.Sentences) != 1 || b.Sentences[0]["text"] != "Globex integrates with Teams." || b.Dropped != 1,
		"built %v dropped %d", b.Sentences, b.Dropped)
	failIf(t, len(store.List(b.Sentences[0], "quotes")) == 0 || len(gen.reqs) != 2,
		"quotes %v calls %d", b.Sentences[0]["quotes"], len(gen.reqs))
	if m := gen.reqs[1].GetModel(); m.GetModel() != "claude-opus-5-5" || m.GetEffort() != "high" ||
		m.GetMaxTokens() != 6000 {
		t.Fatalf("override not applied: %v", m)
	}
}

// Tests of whether a document names a thing.

// TestWhatADocumentNames asks for names that a text holds in some form, and for some that it does not.
func TestWhatADocumentNames(t *testing.T) {
	for _, c := range []struct {
		text, name string
		want       bool
	}{
		{"They moved to Leeds. Acme's office closed.", "Acme Corp", true},
		{"We use DataDog.", "Data Dog", true},
		{"IBM opened an office.", "International Business Machines", true},
		{"International Business Machines opened an office.", "IBM", true},
		{"Ana said that she left.", "Ana Silva", true},
		{"Η Μαρία μένει στην Αθήνα.", "Αθήνας", true},
		{"Η εταιρεία μετακόμισε στην πόλη.", "Athens", true},
		{"HP ships printers.", "HP", true},
		{"The company moved to Paris last year.", "Umbrella Inc", false},
		{"Initech Inc moved to Paris last year.", "Umbrella Inc", false},
		{"The shop ships printers.", "HP", false},
		{"Η εταιρεία μετακόμισε στην πόλη.", "Αθήνα", false},
		{"We spoke about the weather and the prices for next year.", "Zorblax Weather for Health and Sons", false},
		{"We spoke to the people of Health.", "Zorblax for Health", true},
		{"we spoke to the northwind people", "Zorblax Northwind", true},
	} {
		if got := NamingOf(c.text).Has(c.name); got != c.want {
			t.Errorf("%q in %q: %v", c.name, c.text, got)
		}
	}
	if !NamingOf("Paris").Has("Umbrella", "Paris SA") || !NamingOf("Paris").Has("") {
		t.Error("one of several names, or none asked for, is enough")
	}
}

// Tests of the numbers in names, which keep alike names apart.

// TestNumbersKeepNamesApart compares names that differ in little but a number, and names without one.
func TestNumbersKeepNamesApart(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"Artemis II", "Artemis III", false}, {"Artemis IV", "Artemis V", false}, {"Artemis XIV", "Artemis XV", false},
		{"TCK-1041", "TCK-1042", false}, {"Artemis II", "artemis program II", true}, {"Mix", "Six", true},
		{"Vitamin C", "Vitamin D", true}, {"Olivia Novak", "Olivia Nowak", true},
	} {
		if SameNumbers(c.a, c.b) != c.same {
			t.Errorf("%s and %s", c.a, c.b)
		}
	}
	if s, why := nameEvidence("Artemis II", "Artemis III"); s != 0 {
		t.Errorf("two missions look like one: %v, %s", s, why)
	}
	if s, _ := nameEvidence("Olivia Novak", "Olivia Nowak"); s == 0 {
		t.Error("a slip of the pen no longer counts")
	}
}

// Tests of what the writing of one record reads, and of mentions that two runs write at once.

// countingDocs counts how often documents are read.
type countingDocs struct {
	*MemDocs
	reads int
}

// Documents reads documents by id.
func (d *countingDocs) Documents(ctx context.Context, ids []string) (map[string]Document, error) {
	d.reads++
	return d.MemDocs.Documents(ctx, ids)
}

// countingOntology counts how often the ontology is read.
type countingOntology struct {
	*MemOntology
	reads int
}

// Ontology reads the ontology.
func (o *countingOntology) Ontology(ctx context.Context) (Ontology, error) {
	o.reads++
	return o.MemOntology.Ontology(ctx)
}

// TestARecordReadsOnce writes two records and counts the reads: one for each record, and the next record sees what
// changed in between.
func TestARecordReadsOnce(t *testing.T) {
	docs, onto := &countingDocs{MemDocs: NewMemDocs()}, &countingOntology{MemOntology: scenarioOntology()}
	e := newEnv(t, nil, func(o *Options) { o.Docs, o.Registry = docs, onto })
	write := func(doc, name, date string) {
		docs.Put(Document{ID: doc, Title: name, SourceRef: doc, Date: date})
		docs.reads, onto.reads = 0, 0
		must(e.k.WriteRecord(e.ctx, RecordIn{DocID: doc, SourceRef: doc, Kind: "k", ClassID: "c_acc",
			Names: []string{name}, At: Span{DocID: doc, Start: 0, End: 4, Quote: name},
			Things: []RecordThing{{ClassID: "c_feature", Name: "SSO", At: Span{DocID: doc, Start: 10, End: 13,
				Quote: "SSO"}}},
			Facts: []RecordFact{{PropertyID: "p_uses", Subject: Itself, Object: 0, At: Span{DocID: doc, Start: 5,
				End: 13, Quote: "uses SSO"}}}}, "tester"))
		if docs.reads != 1 || onto.reads != 1 {
			t.Errorf("%s: the document was read %d times and the ontology %d times", name, docs.reads, onto.reads)
		}
	}
	write("doc_1", "Acme", "2024-01-01")
	write("doc_2", "Bolt", "2024-02-01")
	facts := must(e.k.rows(e.ctx, Assertions, nil))
	if len(facts) != 2 {
		t.Fatalf("%d facts were written", len(facts))
	}
	for _, f := range facts {
		if ev := must(e.k.rows(e.ctx, Evidence, expr.Eq("target_id", store.Str(f, "id")))); len(ev) != 1 ||
			store.Str(ev[0], "quote") != "uses SSO" {
			t.Errorf("the evidence is %v", ev)
		}
	}
}

// TestADocumentMentionsAClusterOnce has a second run come with the same documents before the first one is done: each
// document mentions the cluster once.
func TestADocumentMentionsAClusterOnce(t *testing.T) {
	e := newEnv(t, nil)
	id := e.entity("Locked accounts", "c_feature")
	var at []Span
	for _, d := range []string{"2024-01-01", "2024-01-02", "2024-01-03"} {
		at = append(at, Span{DocID: e.doc(d), Start: 0, End: 6, Quote: "locked"})
	}
	second := make(chan error, 1)
	err := e.k.st.InTx(e.ctx, func(ctx context.Context) error {
		if err := e.k.Mention(ctx, id, "c_feature", "clusters", at); err != nil {
			return err
		}
		go func() { second <- e.k.Mention(e.ctx, id, "c_feature", "clusters", at) }()
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	if err := errors.Join(err, <-second); err != nil {
		t.Fatal(err)
	}
	if got := must(e.k.rows(e.ctx, Mentions, expr.Eq("entity_id", id))); len(got) != len(at) {
		t.Fatalf("%d mentions of %d documents", len(got), len(at))
	}
}

// Facts that follow the periods of their sources, against a plain model of what should hold when.

// source stores a document with a period.
func (e *env) source(id, date string, p documents.Period) {
	e.docs.Put(Document{ID: id, SourceRef: id, Title: id, Date: date, Period: p})
}

// timed tells knowledge that the period of a document changed.
func (e *env) timed(id, date string, p documents.Period) {
	e.t.Helper()
	e.source(id, date, p)
	must(e.k.SourceTimed(e.ctx, []string{id}, id, "agent", "test"))
}

// say writes what a document says, as population does.
func (e *env) say(doc, s, p, o, status string) string {
	e.t.Helper()
	d := must(e.docs.Documents(e.ctx, []string{doc}))[doc]
	f := FactIn{SubjectID: e.ids[s], PropertyID: p, ObjectID: e.ids[o], AssertionStatus: status, ValidFrom: d.Start(),
		Confidence: 0.9, Evidence: []Span{{DocID: doc, End: 5, Quote: doc, Dated: true}}}
	if d.Period.Set() {
		f.Source = &d
	}
	return must(e.k.WriteFact(e.ctx, f, WriteStats{}))
}

// held lists when a believed statement holds, joined and in order.
func (e *env) held(s, p, o, status string) []bitemporal.Interval {
	e.t.Helper()
	var out []bitemporal.Interval
	for _, a := range e.all(Assertions) {
		st := store.Str(a, "status")
		if (st == "committed" || st == "superseded") && store.Str(a, "subject_id") == e.ids[s] &&
			store.Str(a, "property_id") == p && store.Str(a, "object_id") == e.ids[o] &&
			store.Str(a, "assertion_status") == status {
			out = append(out, bitemporal.Interval{From: store.Str(a, "valid_from"), To: store.Str(a, "valid_to")})
		}
	}
	return bitemporal.Coalesce(out)
}

// acme is an environment with an account, features and plans.
func acme(t *testing.T) *env {
	e := newEnv(t, nil)
	e.entity("Acme", "c_acc")
	for _, f := range []string{"Export", "Search"} {
		e.entity(f, "c_feature")
	}
	for _, p := range []string{"Summit", "Launch", "Scale"} {
		e.entity(p, "c_plan")
	}
	return e
}

// want compares when a statement holds.
func (e *env) want(what, s, p, o, status string, want ...bitemporal.Interval) {
	e.t.Helper()
	if got := e.held(s, p, o, status); !slices.Equal(got, want) {
		e.t.Errorf("%s: %s %s holds %v, want %v", what, s, o, got, want)
	}
}

// jan is a day of January 2024.
func jan(n int) string { return fmt.Sprintf("2024-01-%02d", n) }

// TestAFactHoldsAsLongAsASourceSaysSo makes random documents about one fact and random changes of their periods. After
// each, the fact holds on exactly the days on which one of the documents does.
func TestAFactHoldsAsLongAsASourceSaysSo(t *testing.T) {
	for seed := range uint64(25) {
		e, r := acme(t), rand.New(rand.NewPCG(seed, 7))
		period := func(start int) documents.Period {
			p := documents.Period{Void: r.IntN(5) == 0}
			if r.IntN(2) == 0 {
				p.To = jan(start + 1 + r.IntN(6))
			}
			if r.IntN(3) == 0 {
				p.Ended = jan(max(1, start-1+r.IntN(6)))
			}
			return p
		}
		docs := map[string]Document{}
		check := func(step string) {
			var want []bitemporal.Interval
			for _, d := range docs {
				if to := d.Period.Until(); !d.Never() {
					want = append(want, bitemporal.Interval{From: d.Start(), To: to})
				}
			}
			e.want(fmt.Sprintf("seed %d, %s", seed, step), "Acme", "p_uses", "Export", "asserted",
				bitemporal.Coalesce(want)...)
		}
		for i := range 5 {
			id, start := fmt.Sprintf("d%d", i), 1+r.IntN(20)
			docs[id] = Document{ID: id, Date: jan(start), Period: period(start)}
			e.source(id, jan(start), docs[id].Period)
			e.say(id, "Acme", "p_uses", "Export", "asserted")
			check("written " + id)
		}
		for i := range 8 {
			id := fmt.Sprintf("d%d", r.IntN(5))
			d, start := docs[id], 0
			must(fmt.Sscanf(d.Date, "2024-01-%d", &start))
			d.Period = period(start)
			docs[id] = d
			e.timed(id, d.Date, d.Period)
			check(fmt.Sprintf("change %d, %s is %+v", i, id, d.Period))
		}
		if t.Failed() {
			return
		}
	}
}

// TestAPlanFollowsItsTimeline checks a single-valued property: a cancelled value gives the time back to the one before
// it, and an entry that is over ends its value.
func TestAPlanFollowsItsTimeline(t *testing.T) {
	e := acme(t)
	iv := func(from, to string) bitemporal.Interval { return bitemporal.Interval{From: from, To: to} }
	plan := func(what, plan string, want ...bitemporal.Interval) {
		t.Helper()
		e.want(what, "Acme", "p_sub", plan, "asserted", want...)
	}
	e.source("a", jan(1), documents.Period{})
	e.source("b", jan(5), documents.Period{To: jan(20)})
	e.source("c", jan(10), documents.Period{})
	e.say("a", "Acme", "p_sub", "Summit", "asserted")
	e.say("b", "Acme", "p_sub", "Launch", "asserted")
	plan("the next value ends the first", "Summit", iv(jan(1), jan(5)))
	plan("the entry ends its value", "Launch", iv(jan(5), jan(20)))
	e.say("c", "Acme", "p_sub", "Scale", "asserted")
	plan("a later value comes first", "Launch", iv(jan(5), jan(10)))
	e.timed("c", jan(10), documents.Period{Void: true})
	plan("taken back", "Scale")
	plan("the own end is back", "Launch", iv(jan(5), jan(20)))
	e.timed("b", jan(5), documents.Period{Void: true})
	plan("both taken back", "Launch")
	plan("the first is open again", "Summit", iv(jan(1), ""))
	e.timed("b", jan(5), documents.Period{Ended: jan(8)})
	plan("back for three days", "Launch", iv(jan(5), jan(8)))
	plan("cut again", "Summit", iv(jan(1), jan(5)))
	e.timed("c", jan(10), documents.Period{})
	plan("back too", "Scale", iv(jan(10), ""))
}

// TestADenialThatIsTakenBack checks that what a denial ended is open again once the denial's document is taken back.
func TestADenialThatIsTakenBack(t *testing.T) {
	e := acme(t)
	e.source("a", jan(1), documents.Period{To: jan(25)})
	e.source("b", jan(5), documents.Period{})
	e.say("a", "Acme", "p_uses", "Export", "asserted")
	e.say("b", "Acme", "p_uses", "Export", "negated")
	e.want("denied", "Acme", "p_uses", "Export", "asserted", bitemporal.Interval{From: jan(1), To: jan(5)})
	e.timed("b", jan(5), documents.Period{Void: true})
	e.want("denial gone", "Acme", "p_uses", "Export", "asserted", bitemporal.Interval{From: jan(1), To: jan(25)})
}

// TestAPersonsFactStays checks that a cancelled source moves nothing a person locked, and asks about it.
func TestAPersonsFactStays(t *testing.T) {
	e := acme(t)
	e.source("a", jan(1), documents.Period{})
	id := e.say("a", "Acme", "p_uses", "Export", "asserted")
	must(e.k.SetValidity(e.ctx, id, jan(2), "", "George", ""))
	e.timed("a", jan(1), documents.Period{Void: true})
	e.want("locked", "Acme", "p_uses", "Export", "asserted", bitemporal.Interval{From: jan(2)})
	if items := must(e.review.Items(e.ctx, "orphaned")); len(items) != 1 || items[0].TargetID != id {
		t.Errorf("the reviewers were asked %+v", items)
	}
}

// Tests of publishing rules and of following the log beside writes that are under way: nothing is missed, and nothing
// starts twice.

// TestWhatASaveFoundDoesNotStartAgain changes the graph between the publishing of a rule and its start for what holds.
// Each thing is matched once, by the save or by the start.
func TestWhatASaveFoundDoesNotStartAgain(t *testing.T) {
	s := newServices(t)
	s.say("uses", "Mail", -5)
	ends := s.say("seats", 5, -5)
	defs := []flow.Def{every("uses"), {Rule: "ends", Version: 1, Type: flow.Ended, Property: "seats"},
		{Rule: "things", Version: 1, Type: flow.EntityAdded}}
	s.publish(defs...)
	s.say("uses", "Search", -1)
	if _, err := s.k.SetValidity(s.ctx, ends, "", dayN(9), "ana", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.k.StartNow(s.ctx, defs, 100); err != nil {
		t.Fatal(err)
	}
	ms, err := s.k.Matches(s.ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	seen, held := map[string]int{}, 0
	for _, m := range ms {
		seen[m.Rule+" "+m.Change.Subject+" "+m.Change.After+m.Change.Before]++
		if m.Holds {
			held++
		}
	}
	for what, n := range seen {
		if n != 1 {
			t.Errorf("%s started %d times", what, n)
		}
	}
	if len(seen) != 6 || held != 3 {
		t.Errorf("%d things started, %d of them held already: %v", len(seen), held, seen)
	}
}

// TestChangesWaitForLowerNumbers has a slow transaction take a number of the log and a fast one the next. A follower
// sees neither before the slow one ends, and then both.
func TestChangesWaitForLowerNumbers(t *testing.T) {
	s := newServices(t)
	st := s.k.Store()
	if st.DB().Engine() == "memory" {
		t.Skip("writers take turns in memory")
	}
	entry := func(ctx context.Context, op string) error {
		_, err := st.Insert(ctx, Oplog, store.Row{"op": map[string]any{"op": op},
			"author_kind": "human", "author": "ana"})
		return err
	}
	wrote, finish, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- st.InTx(s.ctx, func(ctx context.Context) error {
			err := entry(ctx, "slow")
			close(wrote)
			<-finish
			return err
		})
	}()
	<-wrote
	if err := entry(s.ctx, "fast"); err != nil {
		t.Fatal(err)
	}
	log := &store.Patience{}
	if evs, err := s.k.Changes(s.ctx, log, 0, 10); err != nil || len(evs) != 0 {
		t.Errorf("read past a write under way: %v %v", evs, err)
	}
	close(finish)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	var got []string
	for range 500 {
		if len(got) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
		evs, err := s.k.Changes(s.ctx, log, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs {
			got = append(got, ev.GetKind())
		}
	}
	if len(got) != 2 || got[0] != "slow" || got[1] != "fast" {
		t.Errorf("read %v", got)
	}
}

// Tests of what a purge erases, and of what it leaves.

// TestPurgeErasesTheWordsOfADocument checks that no table and no version holds words of a purged document, while a
// value that another document gives too stays.
func TestPurgeErasesTheWordsOfADocument(t *testing.T) {
	o := scenarioOntology()
	o.AddProperty(Property{ID: "p_note", Kind: "data", Label: "note", Domain: "c_acc", Range: "string"})
	e := newEnv(t, o)
	acme := e.entity("Acme", "c_acc")
	gone, stays := e.doc("2024-01-01"), e.doc("2024-02-01")
	say := func(value string, docs ...string) string {
		id := ""
		for i, d := range docs {
			id = must(e.k.WriteFact(e.ctx, FactIn{SubjectID: acme, PropertyID: "p_note", Value: value,
				ValidFrom: "2024-01-01", Confidence: 0.9, Features: map[string]any{"sentence": "SECRET sentence",
					"temporal": map[string]any{"rule": "on", "phrase": "SECRET day"}},
				Evidence: []Span{{DocID: d, Start: i, End: i + 5, Quote: "SECRET quote",
					Speaker: "SECRET"}}}, WriteStats{}))
		}
		return id
	}
	say("SECRET value", gone)
	both := say("shared value", gone, stays)
	wrong := say("SECRET mistake", gone)
	errIf(t, e.k.RejectFact(e.ctx, wrong, "ann", "", "") != nil, "reject")
	must(e.review.AddItem(e.ctx, Item{Kind: "assertion", TargetID: both, Payload: map[string]any{"doc_id": gone,
		"quote": "SECRET quote"}}))
	must(e.k.NewSummaries(e.ctx, nil).Refresh(e.ctx, nil, false))
	must(e.k.st.Insert(e.ctx, FactLinks, store.Row{"kind": "contradicts", "a_id": both, "b_id": wrong,
		"reason": "replacement", "detail": "instead of SECRET", "status": "applied"}))
	c := &contradictions{k: e.k, stats: map[string]int{}}
	errIf(t, c.ask(e.ctx, e.row(Assertions, wrong), e.row(Assertions, both), "replacement", "instead of SECRET", 0.5,
		"") != nil, "ask")

	out := must(e.k.SourcesRemoved(e.ctx, []string{gone}, "x", "human", "ann", true))
	errIf(t, out.PurgedVersions == 0, "no version was erased")
	for _, tab := range append([]*store.Table{store.Versions}, tables...) {
		for _, r := range must(e.k.st.RawRows(e.ctx, tab, store.Query{})) {
			row := fmt.Sprint(r)
			of := store.Str(store.Map(r, "data"), "doc_id") + store.Str(r, "doc_id")
			errIf(t, strings.Contains(strings.ToUpper(row), "SECRET") && of != stays, "%s still says %s", tab.Name, row)
		}
	}
	rules, items := must(e.review.ActiveRules(e.ctx, "fact_example")), must(e.review.Items(e.ctx, ""))
	errIf(t, strings.Contains(strings.ToUpper(fmt.Sprint(rules, items)), "SECRET"), "review still says %v %v",
		rules, items)
	a := e.row(Assertions, both)
	errIf(t, a["value"] != "shared value" || a["status"] != "committed", "the shared fact is %v", a)
}

// The port of evals/knowledge.py: a small knowledge base with planted duplicates, contradictions and summaries, the
// three passes run over it and every gate checked, with the counts the first version run gives.

// scenarioEntities are name, class and the real-world group (same group, same thing).
var scenarioEntities = [][3]string{
	{"Acme Corp", "c_acc", "acme"}, {"Acme Corporation", "c_acc", "acme"},
	{"International Business Machines", "c_acc", "ibm"}, {"IBM", "c_acc", "ibm"},
	{"Juniper Labs", "c_acc", "jl"}, {"Juniper Retail", "c_acc", "jr"},
	{"Northwind Ltd", "c_acc", "nw"}, {"Northwind Limited", "c_acc", "nw"},
	{"Globex", "c_acc", "globex"}, {"Initech", "c_acc", "initech"},
	{"John Smith", "c_contact", "jsmith"}, {"J. Smith", "c_contact", "jsmith"},
	{"Dana Rahimi", "c_contact", "dana"}, {"D. Rahimi", "c_contact", "dana"},
	{"Alex Kim", "c_contact", "alex1"}, {"Alex Kim.", "c_contact", "alex2"},
	{"Maria Lopez", "c_contact", "maria"}, {"Mario Lopez", "c_contact", "mario"},
	{"TCK-4666", "c_ticket", "t1"}, {"TCK-4664", "c_ticket", "t2"},
	{"Summit", "c_plan", "summit"}, {"Apex", "c_plan", "apex"},
	{"Audit Log", "c_feature", "audit"}, {"SSO", "c_feature", "sso"}, {"Bulk Export", "c_feature", "bulk"},
	{"Custom Roles", "c_feature", "roles"}, {"Sandbox", "c_feature", "sandbox"},
	{"Slack", "c_tool", "slack"}, {"Teams", "c_tool", "teams"}, {"Jira", "c_tool", "jira"},
	{"Zendesk", "c_tool", "zendesk"}, {"HipChat", "c_tool", "hipchat"}, {"Salesforce", "c_tool", "sf"},
	{"HubSpot", "c_tool", "hubspot"},
}

// scenarioPairs are the planted pairs and what resolution should do: merge, find (merge or suggest) or apart.
var scenarioPairs = [][3]string{
	{"Acme Corp", "Acme Corporation", "merge"}, {"International Business Machines", "IBM", "merge"},
	{"John Smith", "J. Smith", "merge"}, {"Dana Rahimi", "D. Rahimi", "find"},
	{"Northwind Ltd", "Northwind Limited", "find"}, {"Juniper Labs", "Juniper Retail", "apart"},
	{"Alex Kim", "Alex Kim.", "apart"}, {"Maria Lopez", "Mario Lopez", "apart"}, {"TCK-4666", "TCK-4664", "apart"},
}

// pf builds a planted fact.
func pf(s, p, o, status, date, quote, fate string, locked bool) planted {
	return planted{s: s, p: p, o: o, status: status, date: date, quote: quote, fate: fate, locked: locked}
}

// scenarioFacts are the facts of the scenario with the fate each should meet.
var scenarioFacts = []planted{
	pf("Acme Corp", "p_uses", "Audit Log", "asserted", "2026-02-01", "Acme Corp uses Audit Log.", "", false),
	pf("Acme Corp", "p_uses", "Bulk Export", "asserted", "2026-02-01", "Acme Corp uses Bulk Export.", "", false),
	pf("Acme Corporation", "p_uses", "Audit Log", "asserted", "2026-03-01", "Acme Corporation relies on Audit Log.",
		"", false),
	pf("Acme Corporation", "p_uses", "Bulk Export", "asserted", "2026-03-01",
		"Acme Corporation relies on Bulk Export.", "", false),
	pf("Acme Corporation", "p_sub", "Summit", "asserted", "2026-03-01", "Acme Corporation is on Summit.", "", false),
	pf("International Business Machines", "p_uses", "Custom Roles", "asserted", "2026-02-03",
		"International Business Machines uses Custom Roles.", "", false),
	pf("International Business Machines", "p_int", "Salesforce", "asserted", "2026-02-03",
		"International Business Machines integrates with Salesforce.", "", false),
	pf("IBM", "p_uses", "Custom Roles", "asserted", "2026-04-03", "IBM uses Custom Roles.", "", false),
	pf("IBM", "p_int", "Salesforce", "asserted", "2026-04-03", "IBM integrates with Salesforce.", "", false),
	pf("John Smith", "p_email", "john.smith@acme.example", "asserted", "2026-02-01",
		"John Smith, john.smith@acme.example.", "", false),
	pf("J. Smith", "p_email", "john.smith@acme.example", "asserted", "2026-03-01",
		"J. Smith (john.smith@acme.example).", "", false),
	pf("John Smith", "p_works", "Acme Corp", "asserted", "2026-02-01", "John Smith works for Acme Corp.", "", false),
	pf("Dana Rahimi", "p_works", "Globex", "asserted", "2026-02-05", "Dana Rahimi works at Globex.", "", false),
	pf("D. Rahimi", "p_works", "Globex", "asserted", "2026-03-05", "D. Rahimi is with Globex.", "", false),
	pf("Maria Lopez", "p_works", "Globex", "asserted", "2026-02-05", "Maria Lopez works at Globex.", "", false),
	pf("Maria Lopez", "p_email", "maria@globex.example", "asserted", "2026-02-05",
		"Maria Lopez, maria@globex.example.", "", false),
	pf("Mario Lopez", "p_works", "Initech", "asserted", "2026-02-06", "Mario Lopez works at Initech.", "", false),
	pf("Mario Lopez", "p_email", "mario@initech.example", "asserted", "2026-02-06",
		"Mario Lopez, mario@initech.example.", "", false),
	pf("Alex Kim", "p_email", "alex.kim@globex.example", "asserted", "2026-02-07",
		"Alex Kim, alex.kim@globex.example.", "", false),
	pf("Alex Kim.", "p_email", "akim@initech.example", "asserted", "2026-02-08", "Alex Kim, akim@initech.example.",
		"", false),
	pf("Northwind Ltd", "p_sub", "Summit", "asserted", "2026-02-09", "Northwind Ltd is on Summit.", "", false),
	pf("Northwind Limited", "p_sub", "Apex", "asserted", "2026-02-09", "Northwind Limited is on Apex.", "", false),
	pf("Northwind Ltd", "p_uses", "Sandbox", "asserted", "2026-02-09", "Northwind Ltd uses Sandbox.", "", false),
	pf("Northwind Limited", "p_uses", "Sandbox", "asserted", "2026-02-09", "Northwind Limited uses Sandbox.", "",
		false),
	pf("Northwind Ltd", "p_int", "HubSpot", "asserted", "2026-02-09", "Northwind Ltd integrates with HubSpot.", "",
		false),
	pf("Northwind Limited", "p_int", "HubSpot", "asserted", "2026-02-09",
		"Northwind Limited integrates with HubSpot.", "", false),
	pf("Juniper Labs", "p_uses", "Audit Log", "asserted", "2026-02-10", "Juniper Labs uses Audit Log.", "", false),
	pf("Juniper Retail", "p_uses", "Audit Log", "asserted", "2026-02-10", "Juniper Retail uses Audit Log.", "",
		false),
	pf("Juniper Labs", "p_uses", "SSO", "asserted", "2026-02-10", "Juniper Labs uses SSO.", "", false),
	pf("Juniper Retail", "p_uses", "SSO", "asserted", "2026-02-10", "Juniper Retail uses SSO.", "", false),
	pf("TCK-4666", "p_raised", "Globex", "asserted", "2026-02-11", "Globex opened TCK-4666.", "", false),
	pf("TCK-4664", "p_raised", "Globex", "asserted", "2026-02-11", "Globex opened TCK-4664.", "", false),
	pf("Globex", "p_uses", "SSO", "asserted", "2026-02-01", "Globex uses SSO.", "2026-05-01", false),
	pf("Globex", "p_uses", "SSO", "negated", "2026-05-01", "Globex no longer uses SSO.", "", false),
	pf("Globex", "p_uses", "Sandbox", "negated", "2026-01-10", "Globex does not use Sandbox.", "2026-03-10", false),
	pf("Globex", "p_uses", "Sandbox", "asserted", "2026-03-10", "Globex now uses Sandbox.", "", false),
	pf("Initech", "p_uses", "Bulk Export", "asserted", "", "Initech uses Bulk Export.", "ask", false),
	pf("Initech", "p_uses", "Bulk Export", "negated", "", "Initech does not use Bulk Export.", "", false),
	pf("Globex", "p_int", "Slack", "asserted", "2026-02-01", "Globex integrates with Slack.", "2026-06-01", false),
	pf("Globex", "p_int", "Teams", "asserted", "2026-06-01", "We moved from Slack to Teams last month.", "", false),
	pf("Initech", "p_int", "HipChat", "asserted", "2026-01-15", "Initech integrates with HipChat.", "2026-04-15",
		false),
	pf("Initech", "p_int", "Slack", "asserted", "2026-04-15", "HipChat was replaced by Slack in April.", "", false),
	pf("Juniper Labs", "p_int", "Jira", "asserted", "2026-02-20", "Juniper Labs integrates with Jira.", "2026-07-20",
		false),
	pf("Juniper Labs", "p_int", "Zendesk", "asserted", "2026-07-20", "They are on Zendesk now instead of Jira.", "",
		false),
	pf("Juniper Retail", "p_int", "Jira", "asserted", "2026-02-20", "Juniper Retail integrates with Jira.", "", false),
	pf("Juniper Retail", "p_int", "Zendesk", "asserted", "2026-07-20",
		"Juniper Retail also added Zendesk alongside Jira.", "", false),
	pf("Acme Corp", "p_int", "Jira", "asserted", "2026-02-01", "Acme Corp integrates with Jira.", "", false),
	pf("Acme Corp", "p_int", "Slack", "asserted", "2026-06-01",
		"Acme Corp moved from Berlin to Paris and integrates with Slack.", "", false),
	pf("IBM", "p_int", "Teams", "asserted", "2026-09-01", "IBM integrates with Teams.", "", false),
	pf("IBM", "p_int", "Slack", "asserted", "2026-03-01", "IBM moved from Teams to Slack.", "", false),
	pf("Northwind Ltd", "p_int", "Jira", "asserted", "2026-02-01", "Northwind Ltd integrates with Jira.", "ask", true),
	pf("Northwind Ltd", "p_int", "Zendesk", "asserted", "2026-08-01", "Northwind Ltd switched from Jira to Zendesk.",
		"", false),
}

// build writes the scenario and returns the facts with their ids.
func build(t *testing.T, opts ...func(*Options)) (*env, []planted, []string) {
	e := newEnv(t, nil, opts...)
	for _, en := range scenarioEntities {
		e.entity(en[0], en[1])
	}
	ids := make([]string, len(scenarioFacts))
	for i, f := range scenarioFacts {
		ids[i] = e.fact(f)
	}
	return e, scenarioFacts, ids
}

// pairOf is an unordered pair of names.
func pairOf(a, b string) [2]string {
	if a > b {
		a, b = b, a
	}
	return [2]string{a, b}
}

// snapshotOf is what undoing must restore: entities, facts and mentions with where they point.
func snapshotOf(e *env) string {
	var parts []string
	for _, r := range e.all(Entities) {
		parts = append(parts, fmt.Sprint("E", r["id"], r["status"], store.Str(r, "merged_into"), aliasesOf(r)))
	}
	for _, r := range e.all(Assertions) {
		parts = append(parts, fmt.Sprint("A", r["id"], r["subject_id"], store.Str(r, "object_id")))
	}
	for _, r := range e.all(Mentions) {
		parts = append(parts, fmt.Sprint("M", r["id"], r["entity_id"]))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// state is what a second run must leave alone.
func state(e *env) string {
	var parts []string
	for _, r := range e.all(Entities) {
		parts = append(parts, fmt.Sprint("E", r["id"], r["status"], store.Str(r, "merged_into"), aliasesOf(r)))
	}
	for _, r := range e.all(Assertions) {
		parts = append(parts, fmt.Sprint("A", r["id"], r["subject_id"], store.Str(r, "object_id"), r["status"],
			store.Str(r, "valid_to")))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// TestScenarioResolution checks the resolution gates: three correct merges, two correct suggestions, nothing
// kept apart merged, and undo restoring the state exactly.
func TestScenarioResolution(t *testing.T) {
	e, _, _ := build(t)
	group := map[string]string{}
	for _, en := range scenarioEntities {
		group[en[0]] = en[2]
	}
	nameOf := map[string]string{}
	for n, id := range e.ids {
		nameOf[id] = n
	}
	res := must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	failIf(t, res["merged"] != 3 || res["suggested"] != 2, "resolution = %v, want 3 merged and 2 suggested", res)
	merged := map[[2]string]bool{}
	for _, m := range must(e.k.Merges(e.ctx, "applied")) {
		merged[pairOf(nameOf[store.Str(m, "source_id")], nameOf[store.Str(m, "target_id")])] = true
	}
	suggested := map[[2]string]bool{}
	for _, it := range must(e.review.Items(e.ctx, "duplicate")) {
		ns := store.Strings(it.Payload, "names")
		suggested[pairOf(ns[0], ns[1])] = true
	}
	for p := range merged {
		errIf(t, group[p[0]] != group[p[1]], "wrong merge %v", p)
	}
	for p := range suggested {
		errIf(t, group[p[0]] != group[p[1]], "wrong suggestion %v", p)
	}
	for _, p := range scenarioPairs {
		k := pairOf(p[0], p[1])
		switch p[2] {
		case "merge":
			errIf(t, !merged[k], "not merged: %v", k)
		case "find":
			errIf(t, !merged[k] && !suggested[k], "not found: %v", k)
		case "apart":
			errIf(t, merged[k], "merged but should be apart: %v", k)
		}
	}
}

// TestScenarioUndoMerges undoes every merge, newest first: the state is the one before, and the pairs stay apart.
func TestScenarioUndoMerges(t *testing.T) {
	e, _, _ := build(t)
	base := snapshotOf(e)
	must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	ms := must(e.k.Merges(e.ctx, "applied"))
	for _, m := range slices.Backward(ms) {
		if _, _, err := e.k.UndoMerge(e.ctx, store.Str(m, "id"), "eval"); err != nil {
			t.Fatal(err)
		}
	}
	if got := snapshotOf(e); got != base {
		t.Fatalf("undo did not restore the state:\n%s\nwant\n%s", got, base)
	}
	again := must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	failIf(t, again["merged"] != 0, "undone pairs merged again: %v", again)
}

// TestScenarioPasses runs resolution, contradictions and summaries and checks the remaining gates.
func TestScenarioPasses(t *testing.T) {
	e, facts, ids := build(t)
	must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	con := must(e.k.Contradictions(e.ctx, nil))
	want := map[string]int{"retired": 5, "retired_denial": 2, "asked": 2, "retired_replacement": 3}
	for k, v := range want {
		errIf(t, con[k] != v, "contradictions[%s] = %d, want %d (%v)", k, con[k], v, con)
	}
	checkRetired(t, e, facts, ids)
	checkLinkUndo(t, e)
	checkSummaries(t, e)
	snap := state(e)
	r2 := must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	c2 := must(e.k.Contradictions(e.ctx, nil))
	s2 := must(e.k.NewSummaries(e.ctx, nil).Refresh(e.ctx, nil, false))
	failIf(t, state(e) != snap || r2["merged"]+r2["suggested"]+c2["retired"]+c2["asked"]+s2["written"] != 0,
		"a second run changed something: %v %v %v", r2, c2, s2)
}

// checkRetired compares what was retired and asked with the planted fates.
func checkRetired(t *testing.T, e *env, facts []planted, ids []string) {
	t.Helper()
	asks := map[string]bool{}
	for _, it := range must(e.review.Items(e.ctx, "contradiction")) {
		asks[it.TargetID] = true
	}
	for i, f := range facts {
		a := e.row(Assertions, ids[i])
		retired := store.Str(a, "status") == "superseded"
		switch f.fate {
		case "":
			errIf(t, retired, "wrongly retired: %s / %s (%s)", f.s, f.o, f.status)
		case "ask":
			errIf(t, retired || !asks[ids[i]], "should be asked about, not retired: %s / %s", f.s, f.o)
		default:
			errIf(t, !retired || store.Str(a, "valid_to") != f.fate,
				"%s / %s: status %s valid_to %s, want superseded at %s", f.s, f.o, a["status"],
				a["valid_to"], f.fate)
		}
		errIf(t, retired && store.Bool(a, "locked"), "a fact a person confirmed was retired: %s / %s", f.s, f.o)
	}
	errIf(t, len(asks) != 2, "asked about %d facts, want 2", len(asks))
}

// checkLinkUndo undoes the first retirement: the fact is current again and stays so on the next run.
func checkLinkUndo(t *testing.T, e *env) {
	t.Helper()
	links := must(e.k.Links(e.ctx, "", "applied"))
	if len(links) == 0 {
		t.Fatal("no contradiction links")
	}
	l := links[0]
	must(e.k.UndoLink(e.ctx, store.Str(l, "id"), "eval"))
	a := e.row(Assertions, store.Str(l, "b_id"))
	failIf(t, store.Str(a, "status") != "committed" || store.Str(a, "valid_to") != "",
		"undo left %v %v", a["status"], a["valid_to"])
	must(e.k.Contradictions(e.ctx, nil))
	if st := store.Str(e.row(Assertions, store.Str(l, "b_id")), "status"); st != "committed" {
		t.Fatalf("undone retirement retired again: %s", st)
	}
	ctx := e.k.acting(e.ctx, "human", "eval", "", false)
	if err := e.k.closeFact(ctx, a, e.row(Assertions, store.Str(l, "a_id")), store.Str(l, "reason"), "", 0, "human",
		"eval", store.Str(l, "ended_at")); err != nil {
		t.Fatal(err)
	}
}

// inventing is a backend whose summaries include sentences with nothing behind them. They must not get in.
type inventing struct{}

// Name names the backend.
func (inventing) Name() string { return "inventing" }

// Contradicts is never asked.
func (inventing) Contradicts(context.Context, *commonv1.Models, FactCard, FactCard) (string, float64, error) {
	return "compatible", 0, nil
}

// Summarize restates two facts and invents two sentences.
func (inventing) Summarize(_ context.Context, _ *commonv1.Models, entity map[string]any,
	facts []map[string]any) ([]Drafted, error) {
	var out []Drafted
	for _, f := range facts[:min(2, len(facts))] {
		out = append(out, Drafted{Text: fmt.Sprintf("%v %v %v.", entity["name"], f["property"], f["other"]),
			FactIDs: []string{f["id"].(string)}})
	}
	return append(out, Drafted{Text: fmt.Sprintf("%v is about to churn.", entity["name"]), FactIDs: []string{}},
		Drafted{Text: fmt.Sprintf("%v was founded in 1999.", entity["name"]),
			FactIDs: []string{"asr_does_not_exist"}}), nil
}

// checkSummaries writes the summaries and checks support, coverage and that invented sentences are dropped.
func checkSummaries(t *testing.T, e *env) {
	t.Helper()
	must(e.k.NewSummaries(e.ctx, nil).Refresh(e.ctx, nil, false))
	cur := must(e.k.rows(e.ctx, EntitySummaries, expr.Eq("current", true)))
	errIf(t, len(cur) != 31, "%d summaries, want 31", len(cur))
	cited, n := map[string]map[string]bool{}, 0
	for _, r := range cur {
		cited[store.Str(r, "entity_id")] = map[string]bool{}
		for _, s := range store.List(r, "sentences") {
			m := s.(map[string]any)
			n++
			errIf(t, len(store.List(m, "quotes")) == 0 || len(store.List(m, "fact_ids")) == 0,
				"unsupported sentence %v", m["text"])
			for _, id := range store.Strings(m, "fact_ids") {
				cited[store.Str(r, "entity_id")][id] = true
			}
		}
	}
	errIf(t, n != 62, "%d sentences, want 62", n)
	for _, a := range must(e.k.rows(e.ctx, Assertions, expr.Eq("status", "committed"))) {
		if store.Str(a, "valid_to") != "" {
			continue
		}
		subj := must(e.k.Entity(e.ctx, store.Str(a, "subject_id")))
		errIf(t, !cited[store.Str(subj, "id")][store.Str(a, "id")],
			"fact %s not covered by the summary of %s", a["id"], subj["name"])
	}
	checkInventing(t, e, cur)
}

// checkInventing builds a summary with the inventing backend: the two invented sentences are dropped.
func checkInventing(t *testing.T, e *env, cur []store.Row) {
	t.Helper()
	e.k.judge = inventing{}
	defer func() { e.k.judge = nil }()
	inv := e.k.NewSummaries(e.ctx, nil).WithMode("model")
	var some string
	for _, r := range cur {
		if store.Int(r, "fact_count") >= 2 {
			some = store.Str(r, "entity_id")
			break
		}
	}
	ent := must(e.k.Entity(e.ctx, some))
	c := must(inv.context(e.ctx))
	b := must(inv.Build(e.ctx, ent, inv.facts(some, c)))
	for _, s := range b.Sentences {
		if txt := s["text"].(string); strings.Contains(txt, "churn") || strings.Contains(txt, "1999") {
			t.Errorf("unsupported sentence got in: %s", txt)
		}
	}
	errIf(t, b.Dropped != 2, "dropped %d, want 2", b.Dropped)
}

// Times said in a text, and the days they stand for.

// TestSpokenDays reads a text of Wednesday 3 May 2023, and leaves out what has no fixed meaning.
func TestSpokenDays(t *testing.T) {
	for _, x := range []struct{ text, want string }{
		{"Last week I hiked, and last week I ran.", "Last week: 2023-04-24 to 2023-04-30"},
		{"We met yesterday, not last Friday.", "yesterday: 2023-05-02, last Friday: 2023-04-28"},
		{"Last weekend was fun.", "Last weekend: 2023-04-29 to 2023-04-30"},
		{"two weeks ago or 3 days ago", "two weeks ago: 2023-04-17 to 2023-04-23, 3 days ago: 2023-04-30"},
		{"a month ago, five years ago", "a month ago: 2023-04, five years ago: 2018"},
		{"next month we move", "next month: 2023-06"},
		{"a few weeks ago, this Friday, next Friday, today, on Monday, in May", ""},
	} {
		var got []string
		for _, y := range SpokenDays(x.text, "2023-05-03T10:00:00Z") {
			got = append(got, y.Phrase+": "+y.Days)
		}
		if strings.Join(got, ", ") != x.want {
			t.Errorf("%q: %v, want %v", x.text, got, x.want)
		}
	}
	if got := SpokenDays("yesterday", ""); got != nil {
		t.Errorf("without a day: %v", got)
	}
}

// TestSpokenStart gives the first day of a phrase that is only a time, and nothing for the others.
func TestSpokenStart(t *testing.T) {
	for phrase, want := range map[string]string{
		"last week": "2023-04-24", "Last weekend": "2023-04-29", "since last month": "2023-04-01",
		"last year": "2022-01-01", "yesterday": "2023-05-02", "two weeks ago": "2023-04-19",
		"last Friday": "2023-04-28", "the week before last": "2023-04-17", "until last week": "", "March": "",
		"last week's call": "", "a few weeks ago": "", "": "",
	} {
		if got := SpokenStart(phrase, "2023-05-03"); got != want {
			t.Errorf("%q: %q, want %q", phrase, got, want)
		}
	}
	if got := SpokenStart("yesterday", ""); got != "" {
		t.Errorf("without a day: %q", got)
	}
}

// The knowledge side of tests/test_bitemporal.py: facts written as population writes them land on their timelines
// on both axes, a correction differs from a change in the world, a person's interval is locked against agents,
// deleting a source cascades and keeps history, near-duplicate facts merge with all their sources, and the time
// expressions resolve exactly as the first version's resolver does.

const acc, other = "Brightwater Energy", "Juniper Labs"

// timeOntology is the part of the gold ontology the time tests use.
func timeOntology() *MemOntology {
	o := NewMemOntology()
	for _, c := range []string{"Account", "Plan", "Feature"} {
		o.AddClass(Class{ID: c, Label: strings.ToLower(c)})
	}
	o.AddProperty(Property{ID: "subscribesTo", Kind: "object", Label: "subscribes to", Domain: "Account",
		Range: "Plan", Cardinality: "one"})
	o.AddProperty(Property{ID: "seatCount", Kind: "data", Label: "seat count", Domain: "Account", Range: "integer",
		Cardinality: "one"})
	o.AddProperty(Property{ID: "uses", Kind: "object", Label: "uses", Domain: "Account", Range: "Feature"})
	return o
}

// line is one statement of a call: subject, property, object or value, negated, the date it states.
type line struct {
	s, p, o string
	neg     bool
	stated  string
}

// timeEnv makes the time scenario's entities.
func timeEnv(t *testing.T) *env {
	e := newEnv(t, timeOntology())
	for _, n := range [][2]string{{acc, "Account"}, {other, "Account"}, {"Launch", "Plan"}, {"Scale", "Plan"},
		{"Summit", "Plan"}, {"Smart Routing", "Feature"}, {"Audit Log", "Feature"}} {
		e.entity(n[0], n[1])
	}
	return e
}

// read writes a call of a day as population would: each line a fact valid from the date it states, else the
// call's date, with its quote as evidence.
func (e *env) read(ref, day string, lines ...line) string {
	e.t.Helper()
	doc := "doc_" + ref
	e.docs.Put(Document{ID: doc, Title: ref, SourceRef: ref, Date: day})
	for i, l := range lines {
		o := must(e.k.onto(e.ctx))
		p, _ := o.Property(l.p)
		f := FactIn{SubjectID: e.ids[l.s], PropertyID: l.p, AssertionStatus: "asserted", ValidFrom: day,
			Confidence: 0.9, Features: map[string]any{}, Evidence: []Span{{DocID: doc, Start: i * 100,
				End: i*100 + 10, Quote: fmt.Sprintf("%s %s %s", l.s, l.p, l.o)}}}
		if p.Kind == "object" {
			f.ObjectID = e.ids[l.o]
		} else {
			f.Value = l.o
		}
		if l.neg {
			f.AssertionStatus = "negated"
		}
		if l.stated != "" {
			f.ValidFrom = l.stated
			f.Features["temporal"] = map[string]any{"rule": "since", "phrase": l.stated}
		}
		must(e.k.WriteFact(e.ctx, f, WriteStats{}))
	}
	return doc
}

// facts lists the asserted committed or superseded facts at a point as (subject, property, object, from, to).
func (e *env) facts(p bitemporal.Point) []string {
	e.t.Helper()
	ctx := store.WithView(e.ctx, p)
	names := map[string]string{}
	for _, en := range must(e.k.rows(ctx, Entities, nil)) {
		names[store.Str(en, "id")] = store.Str(en, "name")
	}
	var out []string
	for _, a := range must(e.k.rows(ctx, Assertions, nil)) {
		st := store.Str(a, "status")
		if (st != "committed" && st != "superseded") || store.Str(a, "assertion_status") != "asserted" {
			continue
		}
		if p.ValidAt != "" && !store.Holds(ctx, a, "") {
			continue
		}
		obj := cmp.Or(names[store.Str(a, "object_id")], store.Str(a, "value_norm"))
		out = append(out, fmt.Sprintf("%s|%s|%s|%s|%s", names[store.Str(a, "subject_id")], a["property_id"], obj,
			store.Str(a, "valid_from"), store.Str(a, "valid_to")))
	}
	sort.Strings(out)
	return out
}

// only keeps the facts of one property, as (object, from, to).
func only(facts []string, prop string) []string {
	var out []string
	for _, f := range facts {
		parts := strings.Split(f, "|")
		if parts[1] == prop {
			out = append(out, strings.Join(parts[2:], "|"))
		}
	}
	return out
}

// txNow is the current transaction time, a moment after the last write.
func txNow() string {
	time.Sleep(2 * time.Millisecond)
	return bitemporal.Today()
}

// equal fails unless two lists are the same.
func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestValidTimeFromWordingAndTimeline places values on their timelines on both axes.
func TestValidTimeFromWordingAndTimeline(t *testing.T) {
	e := timeEnv(t)
	e.read("c1", "2026-03-03", line{s: acc, p: "subscribesTo", o: "Launch"}, line{s: acc, p: "seatCount", o: "40"},
		line{s: acc, p: "uses", o: "Smart Routing"})
	t1 := txNow()
	e.read("c2", "2026-06-09", line{s: acc, p: "subscribesTo", o: "Scale", stated: "2026-04-12"},
		line{s: acc, p: "seatCount", o: "80"}, line{s: acc, p: "uses", o: "Smart Routing", neg: true,
			stated: "2026-05-01"})
	equal(t, "now", e.facts(bitemporal.Point{}), []string{
		acc + "|seatCount|40|2026-03-03|2026-06-09", acc + "|seatCount|80|2026-06-09|",
		acc + "|subscribesTo|Launch|2026-03-03|2026-04-12", acc + "|subscribesTo|Scale|2026-04-12|",
		acc + "|uses|Smart Routing|2026-03-03|2026-05-01"})
	equal(t, "valid 04-01", only(e.facts(bitemporal.Point{ValidAt: "2026-04-01"}), "subscribesTo"),
		[]string{"Launch|2026-03-03|2026-04-12"})
	equal(t, "valid 04-20", only(e.facts(bitemporal.Point{ValidAt: "2026-04-20"}), "subscribesTo"),
		[]string{"Scale|2026-04-12|"})
	equal(t, "valid 05-02", only(e.facts(bitemporal.Point{ValidAt: "2026-05-02"}), "uses"), nil)
	equal(t, "tx t1", only(e.facts(bitemporal.Point{TxAt: t1}), "subscribesTo"), []string{"Launch|2026-03-03|"})
	equal(t, "valid 04-20 tx t1", only(e.facts(bitemporal.Point{ValidAt: "2026-04-20", TxAt: t1}), "subscribesTo"),
		[]string{"Launch|2026-03-03|"})
	e.read("c0", "2026-01-15", line{s: acc, p: "subscribesTo", o: "Summit"})
	equal(t, "late source", only(e.facts(bitemporal.Point{}), "subscribesTo"), []string{
		"Launch|2026-03-03|2026-04-12", "Scale|2026-04-12|", "Summit|2026-01-15|2026-03-03"})
}

// TestWritesAreRefusedInThePastAndSnapshotsAreStable checks a view is read-only and does not move.
func TestWritesAreRefusedInThePastAndSnapshotsAreStable(t *testing.T) {
	e := timeEnv(t)
	e.read("c1", "2026-03-03", line{s: acc, p: "subscribesTo", o: "Launch"})
	t1 := txNow()
	past := store.WithView(e.ctx, bitemporal.Point{TxAt: t1})
	n := len(must(e.k.rows(past, Assertions, nil)))
	if _, err := e.k.AddEntity(past, NewEntity{ClassID: "Plan", Name: "X"}); err == nil {
		t.Fatal("a write in the past was accepted")
	}
	e.read("c2", "2026-06-09", line{s: acc, p: "seatCount", o: "80"})
	if got := len(must(e.k.rows(past, Assertions, nil))); got != n {
		t.Fatalf("snapshot moved: %d, want %d", got, n)
	}
	if got := len(e.all(Assertions)); got != n+1 {
		t.Fatalf("now %d, want %d", got, n+1)
	}
}

// TestCorrectionVersusChangeInTheWorld checks a correction rewrites the past and a change splits the timeline.
func TestCorrectionVersusChangeInTheWorld(t *testing.T) {
	e := timeEnv(t)
	eid := must(e.k.AddEntity(e.ctx, NewEntity{ClassID: "Account", Name: "Acme", Origin: "human"}))
	must(e.k.st.Update(e.k.acting(e.ctx, "human", "dana", "typo", false), Entities, expr.Eq("id", eid), "",
		store.Row{"name": "Acme Ltd"}))
	must(e.k.st.Update(e.k.acting(e.ctx, "human", "dana", "rebrand", false), Entities, expr.Eq("id", eid),
		"2026-05-01", store.Row{"name": "Acme Group"}))
	var open []string
	for _, v := range must(e.k.st.History(e.ctx, Entities.Name, eid)) {
		if store.Str(v, "tx_to") == "" {
			open = append(open, fmt.Sprintf("%s|%s|%s", store.Map(v, "data")["name"], store.Str(v, "valid_from"),
				store.Str(v, "valid_to")))
		}
	}
	sort.Strings(open)
	equal(t, "open versions", open, []string{"Acme Group|2026-05-01|", "Acme Ltd||2026-05-01"})
	for at, want := range map[string]string{"2026-04-01": "Acme Ltd", "2026-06-01": "Acme Group", "": "Acme Group"} {
		got := must(e.k.get(store.WithView(e.ctx, bitemporal.Point{ValidAt: at}), Entities, eid))
		if store.Str(got, "name") != want {
			t.Errorf("at %q: %v, want %s", at, got["name"], want)
		}
	}
	bad := must(e.k.st.Invariants(e.ctx, Entities))
	for k, v := range bad {
		if len(v) > 0 {
			t.Errorf("invariant %s: %v", k, v)
		}
	}
	if _, err := e.k.st.Update(e.ctx, Entities, expr.Eq("id", eid), "2999-01-01",
		store.Row{"name": "Future"}); err == nil {
		t.Fatal("a change in the future was accepted")
	}
}

// TestHumanIntervalIsLockedAgainstAgents checks a person's interval holds against a newer agent value.
func TestHumanIntervalIsLockedAgainstAgents(t *testing.T) {
	e := timeEnv(t)
	e.read("c1", "2026-03-03", line{s: acc, p: "subscribesTo", o: "Launch"})
	fid := store.Str(e.all(Assertions)[0], "id")
	must(e.k.SetValidity(e.ctx, fid, "2026-01-01", "", "dana", ""))
	e.read("c2", "2026-06-09", line{s: acc, p: "subscribesTo", o: "Scale"}, line{s: acc, p: "subscribesTo",
		o: "Launch"})
	a := e.row(Assertions, fid)
	if store.Str(a, "valid_from") != "2026-01-01" || store.Str(a, "valid_to") != "" ||
		store.Str(a, "status") != "committed" || !store.Bool(a, "locked") {
		t.Fatalf("person's fact moved: %v", a)
	}
	for _, x := range e.all(Assertions) {
		if store.Str(x, "id") != fid && store.Str(x, "status") != "pending" {
			t.Fatalf("the agent's newer value is %s, want pending", x["status"])
		}
	}
	var by []string
	for _, v := range must(e.k.st.History(e.ctx, Assertions.Name, fid)) {
		if _, ok := store.Map(v, "changed")["valid"]; ok {
			by = append(by, store.Str(v, "author"))
		}
	}
	equal(t, "who moved the interval", by, []string{"dana"})
}

// TestSourceDeletionCascadesAndHistoryStays deletes sources and checks the facts, the timelines and the purge.
func TestSourceDeletionCascadesAndHistoryStays(t *testing.T) {
	e := timeEnv(t)
	d1 := e.read("c1", "2026-03-03", line{s: acc, p: "subscribesTo", o: "Launch"},
		line{s: acc, p: "seatCount", o: "40"})
	d2 := e.read("c2", "2026-06-09", line{s: acc, p: "subscribesTo", o: "Scale"},
		line{s: acc, p: "seatCount", o: "40"}, line{s: other, p: "subscribesTo", o: "Summit"})
	d3 := e.read("c3", "2026-07-01", line{s: other, p: "uses", o: "Audit Log"})
	tx := txNow()
	before := e.facts(bitemporal.Point{})
	out := must(e.k.SourcesRemoved(e.ctx, []string{d1}, "c1", "human", "dana", false))
	if out.FactsRetracted != 1 || out.FactsKept != 1 || out.TimelinesRejoined != 0 {
		t.Fatalf("removal %+v", out)
	}
	equal(t, "after c1", e.facts(bitemporal.Point{}), []string{acc + "|seatCount|40|2026-06-09|",
		acc + "|subscribesTo|Scale|2026-06-09|", other + "|subscribesTo|Summit|2026-06-09|",
		other + "|uses|Audit Log|2026-07-01|"})
	if n := len(must(e.k.rows(e.ctx, Evidence, expr.Eq("doc_id", d1)))); n != 0 {
		t.Fatalf("%d evidence rows of the deleted source", n)
	}
	equal(t, "before, as believed then", e.facts(bitemporal.Point{TxAt: tx}), before)
	e.read("c4", "2026-02-01", line{s: acc, p: "subscribesTo", o: "Launch"})
	equal(t, "c4", only(e.facts(bitemporal.Point{}), "subscribesTo")[:2], []string{"Launch|2026-02-01|2026-06-09",
		"Scale|2026-06-09|"})
	out = must(e.k.SourcesRemoved(e.ctx, []string{d2}, "c2", "human", "dana", false))
	if out.TimelinesRejoined != 1 {
		t.Fatalf("removal %+v", out)
	}
	var plans []string
	for _, f := range e.facts(bitemporal.Point{}) {
		if strings.HasPrefix(f, acc+"|subscribesTo|") {
			plans = append(plans, f)
		}
	}
	equal(t, "rejoined", plans, []string{acc + "|subscribesTo|Launch|2026-02-01|"})
	out = must(e.k.SourcesRemoved(e.ctx, []string{d3}, "c3", "human", "dana", true))
	if out.PurgedVersions == 0 {
		t.Fatalf("nothing purged: %+v", out)
	}
	for _, kind := range []string{"evidence", "mentions"} {
		for _, v := range must(e.k.st.Range(e.ctx, store.Window{Kind: kind})) {
			if strings.Contains(fmt.Sprint(v["data"]), "Audit Log") {
				t.Fatalf("purged words still in the log: %v", v["data"])
			}
		}
	}
}

// liveAndMerged are the facts that hold or held, by their ids, and those that were merged into another.
func (e *env) liveAndMerged() (map[string]store.Row, []store.Row) {
	live, merged := map[string]store.Row{}, []store.Row{}
	for _, a := range e.all(Assertions) {
		switch store.Str(a, "status") {
		case "committed", "superseded":
			live[store.Str(a, "id")] = a
		case "merged":
			merged = append(merged, a)
		}
	}
	return live, merged
}

// TestNearDuplicateFactsMergeWithAllSources merges two entities and checks their facts merged with every source.
func TestNearDuplicateFactsMergeWithAllSources(t *testing.T) {
	e := timeEnv(t)
	e.read("c1", "2026-03-03", line{s: acc, p: "uses", o: "Audit Log"}, line{s: other, p: "uses", o: "Audit Log"},
		line{s: acc, p: "seatCount", o: "40"})
	e.read("c2", "2026-04-03", line{s: other, p: "uses", o: "Audit Log"}, line{s: other, p: "seatCount", o: "40"})
	ev := len(e.all(Evidence))
	must(e.k.MergeByPerson(e.ctx, e.ids[other], []string{e.ids[acc]}, "dana"))
	live, merged := e.liveAndMerged()
	if len(merged) != 2 {
		t.Fatalf("%d merged facts, want 2", len(merged))
	}
	for _, m := range merged {
		if live[store.Str(m, "merged_into")] == nil {
			t.Fatalf("merged into %v, not a live fact", m["merged_into"])
		}
	}
	if d := must(e.k.FindDuplicates(e.ctx, nil)); len(d) != 0 {
		t.Fatalf("duplicates left: %d", len(d))
	}
	for _, a := range live {
		if store.Str(a, "property_id") != "uses" {
			continue
		}
		n := len(must(e.k.EvidenceFor(e.ctx, store.Str(a, "id"))))
		support := store.Float(store.Map(a, "features"), "support")
		if n != 3 || support != 3 || store.Str(a, "valid_from") != "2026-03-03" {
			t.Fatalf("uses: %d evidence, features %v, from %v", n, a["features"], a["valid_from"])
		}
	}
	if len(e.all(Evidence)) != ev {
		t.Fatal("evidence was lost or copied")
	}
	if n, _ := must2(e.k.MergeDuplicates(e.ctx, nil, "")); n != 0 {
		t.Fatalf("second pass merged %d", n)
	}
}

// TestTimeExpressions compares every expression with what the first version's resolver gives
// (testdata/temporal.json).
func TestTimeExpressions(t *testing.T) {
	b, err := os.ReadFile("testdata/temporal.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases [][]any
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	str := func(v any) string { s, _ := v.(string); return s }
	for _, c := range cases {
		var ex []string
		for _, x := range c[2].([]any) {
			ex = append(ex, x.(string))
		}
		h := Resolve(str(c[0]), str(c[1]), ex...)
		ended, _ := c[7].(bool)
		got := []any{h.ValidFrom, h.ValidTo, h.Rule, h.Phrase, h.Ended}
		want := []any{str(c[3]), str(c[4]), str(c[5]), str(c[6]), ended}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("Resolve(%q, %q, %v) = %v, want %v", c[0], c[1], ex, got, want)
		}
	}
	if Resolve("The renewal date is 3 March 2027.", "2026-06-09").Found() {
		t.Error("a future renewal date was read as valid time")
	}
	h := Resolve("renewal on 3 March 2027, on Scale since 2026-04-12", "2026-06-09", "3 March 2027")
	if h.ValidFrom != "2026-04-12" {
		t.Errorf("excluded phrase: %+v", h)
	}
}

// TestValues compares value detection and normalisation with what the first version's module gives
// (testdata/values.json).
func TestValues(t *testing.T) {
	f, err := os.Open("testdata/values.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(f)
	dec.UseNumber()
	var data map[string][][]any
	if err := dec.Decode(&data); err != nil {
		t.Fatal(err)
	}
	str := func(v any) string { s, _ := v.(string); return s }
	for _, c := range data["normalize"] {
		raw := c[0]
		if n, ok := raw.(json.Number); ok {
			raw = numberOf(n)
		}
		if dt, norm := Normalize(raw, str(c[1])); dt != str(c[2]) || norm != str(c[3]) {
			t.Errorf("Normalize(%v, %q) = %s %s, want %s %s", raw, c[1], dt, norm, c[2], c[3])
		}
	}
	for _, c := range data["find"] {
		got := fmt.Sprint(FindValues(str(c[0])))
		var want []Literal
		for _, x := range c[1].([]any) {
			l := x.([]any)
			want = append(want, Literal{int(numberOf(l[0].(json.Number)).(int64)),
				int(numberOf(l[1].(json.Number)).(int64)), str(l[2]), str(l[3])})
		}
		if got != fmt.Sprint(want) {
			t.Errorf("FindValues(%q) = %s, want %v", c[0], got, want)
		}
	}
	for _, c := range data["tolerant"] {
		if TolerantEqual(str(c[0]), str(c[1]), str(c[2])) != c[3].(bool) {
			t.Errorf("TolerantEqual%v", c)
		}
	}
	for _, c := range data["compatible"] {
		if Compatible(str(c[0]), str(c[1])) != c[2].(bool) {
			t.Errorf("Compatible%v", c)
		}
	}
}

// numberOf reads a JSON number as the first version would: an int without a point, else a float.
func numberOf(n json.Number) any {
	if strings.ContainsAny(n.String(), ".eE") {
		f, _ := n.Float64()
		return f
	}
	i, _ := n.Int64()
	return i
}

// TestReplacedAtOnce reads while facts are written: at every moment a single-valued property that has a value shows
// exactly one current value, never the gap between ending the old one and writing the new one.
func TestReplacedAtOnce(t *testing.T) {
	e := newEnv(t, nil)
	acme := e.entity("Acme", "c_acc")
	plans := []string{e.entity("Launch", "c_plan"), e.entity("Scale", "c_plan")}
	write := func(day int) error {
		_, err := e.k.WriteFact(e.ctx, FactIn{SubjectID: acme, PropertyID: "p_sub", ObjectID: plans[day%2],
			ValidFrom: fmt.Sprintf("2025-01-%02d", day), Confidence: 0.9}, WriteStats{})
		return err
	}
	if err := write(1); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for day := 2; day <= 28; day++ {
			if err := write(day); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for {
		rows := must(e.k.rows(e.ctx, Assertions, expr.And(expr.Eq("subject_id", acme), expr.Eq("status", "committed"))))
		if len(rows) != 1 {
			t.Errorf("%d current plans, want 1", len(rows))
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
	}
}

// Tests of the ends that follow from the timeline when a person corrects or rejects a value, and when a source goes.

// plans is an account with four plans and what a person does with them.
func plans(t *testing.T) *env {
	e := accounts(t, "Acme")
	for _, n := range []string{"Basic", "Pro", "Team", "Enterprise"} {
		e.entity(n, "c_plan")
	}
	return e
}

// accept has a person accept a fact.
func (e *env) accept(id string) {
	e.t.Helper()
	failIf(e.t, e.k.AcceptFact(e.ctx, id, "ann", "") != nil, "accept")
}

// reject has a person reject a fact.
func (e *env) reject(id string) {
	e.t.Helper()
	failIf(e.t, e.k.RejectFact(e.ctx, id, "ann", "", "") != nil, "reject")
}

// TestACorrectionEndsTheConfirmedValueBeforeIt corrects the value after a confirmed one, in one step and by rejecting
// it and accepting another.
func TestACorrectionEndsTheConfirmedValueBeforeIt(t *testing.T) {
	for _, steps := range []int{1, 2} {
		e := plans(t)
		basic := e.write("Acme", "p_sub", "Basic", "2024-01-01", "", false)
		wrong := e.write("Acme", "p_sub", "Pro", "2025-01-01", "", false)
		e.write("Acme", "p_sub", "Enterprise", "2099-01-01", "", false)
		e.accept(basic)
		right := ""
		if steps == 1 {
			right = must(e.k.EditFact(e.ctx, wrong, FactEdit{ObjectID: e.ids["Team"]}, "ann", ""))
		} else {
			e.reject(wrong)
			e.wantSpan("Basic in between", basic, "2024-01-01..2099-01-01 committed")
			right = e.write("Acme", "p_sub", "Team", "2025-01-01", "", false)
			e.accept(right)
		}
		e.wantSpan("Basic", basic, "2024-01-01..2025-01-01 superseded")
		e.wantSpan("Team", right, "2025-01-01..2099-01-01 committed")
	}
}

// TestAValueWithoutADateKeepsItsPlace takes a value away, by hand or with its source, next to one without a date that
// a person accepted and that ended the one before it.
func TestAValueWithoutADateKeepsItsPlace(t *testing.T) {
	today := store.Now()[:10]
	for name, c := range map[string]struct{ first, second string }{
		"before": {"2024-01-01", "2023-01-01"}, "between": {"2024-01-01", "2025-01-01"},
	} {
		for _, deleted := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				e := plans(t)
				basic := e.write("Acme", "p_sub", "Basic", c.first, "", false)
				gone := e.doc(c.second)
				wrong := must(e.k.WriteFact(e.ctx, FactIn{SubjectID: e.ids["Acme"], PropertyID: "p_sub",
					ObjectID: e.ids["Team"], ValidFrom: c.second, Confidence: 0.9,
					Evidence: []Span{{DocID: gone, End: 4, Quote: "Team"}}}, WriteStats{}))
				now := e.write("Acme", "p_sub", "Pro", "", "", false)
				e.accept(now)
				if deleted {
					must(e.k.SourcesRemoved(e.ctx, []string{gone}, "x", "human", "ann", false))
				} else {
					e.reject(wrong)
				}
				e.wantSpan("Basic", basic, c.first+".."+today+" superseded")
				e.wantSpan("Pro", now, ".. committed")
				e.reject(now)
				e.wantSpan("Basic without Pro", basic, c.first+".. committed")
			})
		}
	}
}

// TestCorrectingAValueWithoutADateMovesNoEnd corrects one that was accepted earlier.
func TestCorrectingAValueWithoutADateMovesNoEnd(t *testing.T) {
	e := plans(t)
	basic := e.write("Acme", "p_sub", "Basic", "2024-01-01", "", false)
	wrong := e.write("Acme", "p_sub", "Pro", "", "", false)
	e.accept(wrong)
	must(e.k.update(e.ctx, Assertions, expr.Eq("id", basic), store.Row{"valid_to": "2025-03-01"}))
	right := must(e.k.EditFact(e.ctx, wrong, FactEdit{ObjectID: e.ids["Team"]}, "ann", ""))
	e.wantSpan("Basic", basic, "2024-01-01..2025-03-01 superseded")
	e.wantSpan("Team", right, ".. committed")
}

// TestACorrectedDenialEndsWhatItDenies corrects a denial to the same thing and to another one.
func TestACorrectedDenialEndsWhatItDenies(t *testing.T) {
	const ended, open = "2024-01-01..2025-01-01 superseded", "2024-01-01.. committed"
	for object, want := range map[string][2]string{"SSO": {ended, open}, "API": {open, ended}} {
		e := accounts(t, "Acme")
		sso := e.write("Acme", "p_uses", "SSO", "2024-01-01", "", false)
		api := e.write("Acme", "p_uses", "API", "2024-01-01", "", false)
		no := e.write("Acme", "p_uses", "SSO", "2025-01-01", "", true)
		must(e.k.EditFact(e.ctx, no, FactEdit{ObjectID: e.ids[object], AssertionStatus: "negated"}, "ann", ""))
		e.wantSpan("SSO, denied "+object, sso, want[0])
		e.wantSpan("API, denied "+object, api, want[1])
	}
}

// Tests of what a sentence says about one fact: whether it ended, whether it is denied, or neither. The table holds
// what reviews of these rules found, next to the plain cases.

// TestWhatAWordingSaysAboutAFact reads each sentence for one fact, and once more as part of its valid time.
func TestWhatAWordingSaysAboutAFact(t *testing.T) {
	works := Statement{Subject: "Alice", Predicate: "works for", Objects: []string{"Acme"}}
	uses := func(object string) Statement {
		return Statement{Subject: "Acme", Predicate: "uses", Objects: []string{object}}
	}
	for _, c := range []struct {
		text string
		s    Statement
		want string
	}{
		{"Alice works for Acme.", works, ""},
		{"Alice, formerly of Globex, works for Acme.", works, ""},
		{"Globex cancelled the offer and Alice works for Acme.", works, ""},
		{"Alice previously said she works for Acme.", works, ""},
		{"Alice was at the summit and works for Acme.", works, ""},
		{"Alice was with Bob when she said she works for Acme.", works, ""},
		{"Alice stopped by the office because she works for Acme.", works, ""},
		{"Alice no longer works for Globex and works for Acme.", works, ""},
		{"Alice no longer works for Globex, she works for Acme.", works, ""},
		{"Alice no longer works for Globex but works for Acme.", works, ""},
		{"Alice stopped working for Globex and now works for Acme.", works, ""},
		{"Alice moved away from Globex to Acme.", works, ""},
		{"Does Alice work for Acme anymore?", works, ""},
		{"Doesn't Alice work for Acme?", works, ""},
		{"Alice doesn't work for Acme?", works, ""},
		{"Alice no longer works for Acme, right?", works, ""},
		{`Bob said "Alice no longer works for Acme", which is wrong: Alice works for Acme.`, works, ""},
		{"Alice doesn't just work for Acme, she owns it.", works, ""},
		{"Alice not only works for Acme, she owns it.", works, ""},
		{"Alice can't wait to tell you she works for Acme.", works, ""},
		{"Alice works for Acme and never complains.", works, ""},
		{"Alice works for Acme and stopped smoking.", works, ""},
		{"Alice works for Acme, which cancelled the offer.", works, ""},
		{"Everyone who works for Acme no longer smokes.", works, ""},
		{"Alice works for the formerly independent Acme.", works, ""},
		{"Alice is used to working for Acme.", works, ""},
		{"Alice never stopped working for Acme.", works, ""},
		{"Alice hasn't stopped working for Acme.", works, ""},
		{"Alice works for Acme since Globex stopped using Acme.", works, ""},
		{"Bob no longer works for Globex and Acme hired Alice.", works, ""},
		{"Acme cancelled Slack and bought Teams.", uses("Teams"), ""},
		{"Acme cancelled Slack, bought Jira and Teams.", uses("Teams"), ""},
		{"Teams is used since Slack was cancelled by Acme.", uses("Teams"), ""},
		{"Acme moved away from Slack in favour of Teams.", uses("Teams"), ""},

		{"Acme cancelled Slack and bought Teams.", uses("Slack"), "ended"},
		{"Acme no longer uses Slack and Teams.", uses("Teams"), "ended"},
		{"Acme no longer uses Slack or Teams.", uses("Teams"), "ended"},
		{"Acme no longer uses Slack, Jira, or Teams.", uses("Teams"), "ended"},
		{"Slack is no longer used by Acme.", uses("Slack"), "ended"},
		{"The Slack contract was cancelled last week.", uses("Slack"), "ended"},
		{"They no longer use it.", uses("Slack"), "ended"},
		{"As of May, they stopped using it.", uses("Slack"), "ended"},
		{"Acme uses Slack but stopped in March.", uses("Slack"), "ended"},
		{"Alice no longer works for Acme.", works, "ended"},
		{"As of today, Alice no longer works for Acme.", works, "ended"},
		{"Alice used to work for Acme.", works, "ended"},
		{"Alice stopped working for Acme.", works, "ended"},
		{"Alice moved away from Globex to Acme.", Statement{Subject: "Alice", Predicate: "works for",
			Objects: []string{"Globex"}}, "ended"},
		{"Alice, formerly of Acme, works for Globex.", works, "ended"},
		{"Previously, Alice worked for Acme.", works, "ended"},
		{"Alice was at Acme.", works, "ended"},
		{"Alice worked for Acme but no longer does.", works, "ended"},
		{"Alice left Globex and no longer works for Acme.", works, "ended"},
		{"Alice worked for Acme Inc. and no longer works for Acme.", works, "ended"},

		{"Alice doesn't work for Acme.", works, "denied"},
		{"Alice doesn’t work for Acme.", works, "denied"},
		{"Alice isn't working for Acme.", works, "denied"},
		{"Alice isn’t working for Acme.", works, "denied"},
		{"Alice cannot work for Acme.", works, "denied"},
		{"Alice can't currently work for Acme.", works, "denied"},
		{"Alice never worked for Acme.", works, "denied"},
		{"Alice works for neither Acme.", works, "denied"},
		{"Alice works for Globex, not Acme.", works, "denied"},
		{"Alice doesn't work for Globex or Acme.", works, "denied"},
		{"Alice is not an employee of Acme.", Statement{Subject: "Alice", Predicate: "employee of",
			Objects: []string{"Acme"}}, "denied"},
	} {
		_, ended := c.s.Ended(c.text)
		denied := c.s.Denied(c.text)
		got := map[bool]string{true: "ended"}[ended] + map[bool]string{true: "denied"}[denied]
		errIf(t, got != c.want, "%q says %q about %v, want %q", c.text, got, c.s, c.want)
		h := ResolveFact(c.text, "2026-05-01", c.s)
		errIf(t, h.Ended != ended, "%q: the time says ended %v, the wording %v", c.text, h.Ended, ended)
	}
	_, both := works.Ended("Alice doesn't work for Acme any more.")
	errIf(t, !both || !works.Denied("Alice doesn't work for Acme any more."), "not any more ends and denies")
}

// TestSinceWhenAFactIsGone tells a start that is the day a fact stopped from one that is when it began.
func TestSinceWhenAFactIsGone(t *testing.T) {
	s := Statement{Subject: "Acme", Predicate: "uses", Objects: []string{"Slack"}}
	for text, want := range map[string]string{
		"As of 1 April 2026, Acme no longer uses Slack.":         "..2026-04-01",
		"As of today, Acme no longer uses Slack.":                "..2026-05-01",
		"Acme no longer uses Slack since 1 April 2026.":          "..2026-04-01",
		"Acme used Slack since 1 April 2024 but no longer does.": "2024-04-01..2026-05-01",
		"Acme was using Slack since 1 April 2024.":               "2024-04-01..2026-05-01",
	} {
		h := ResolveFact(text, "2026-05-01", s)
		errIf(t, h.ValidFrom+".."+h.ValidTo != want, "%q: %+v, want %s", text, h, want)
	}
}

// TestPredicatesInOtherAlphabets checks that predicates have a key in every alphabet, and one key for their forms.
func TestPredicatesInOtherAlphabets(t *testing.T) {
	seen := map[string]string{}
	for _, w := range []string{"εργάζεται σε", "αγόρασε", "работает в", "купил", "所属", "works for"} {
		k := PredKey(w)
		errIf(t, k == "" || seen[k] != "", "%q has the key %q, like %q", w, k, seen[k])
		seen[k] = w
	}
	errIf(t, PredKey("créé par") != PredKey("CREE PAR"), "créé par is %q", PredKey("créé par"))
	errIf(t, PredKey("Moved to") != PredKey("moves to"), "moved to is %q", PredKey("Moved to"))
}

// What a fact looks like in an answer: its ends follow merges, and unknown parts read as null.

// words knows one class and one property.
type words struct{}

// Class returns the class "c".
func (words) Class(id string) (Class, bool) {
	return Class{ID: id, Label: "Customer"}, id == "c"
}

// Property returns the property "p".
func (words) Property(id string) (Property, bool) {
	return Property{ID: id, Label: "uses", Kind: "relation", Range: "c", Cardinality: "many"}, id == "p"
}

// graph holds Acme, its merged spelling, and a tag on one fact.
func graph() *GraphView {
	return &GraphView{Words: words{}, Tags: map[string]string{"f1": "ACCEPTED"}, Entities: map[string]store.Row{
		"acme": {"id": "acme", "name": "Acme", "class_id": "c", "status": "active"},
		"acne": {"id": "acne", "name": "Acne", "class_id": "c", "status": "merged", "merged_into": "acme"}}}
}

// TestAFactFollowsMerges shows a fact about a merged entity under the entity that stands for it now.
func TestAFactFollowsMerges(t *testing.T) {
	f := graph().Fact(store.Row{"id": "f1", "subject_id": "acne", "object_id": "acme", "property_id": "p",
		"status": "committed", "confidence": 0.8})
	if f.SubjectName() != "Acme" || f.ObjectID() != "acme" || f.Subject.Class != "Customer" || f.Says() != "Acme" {
		t.Errorf("ends: %+v %+v", f.Subject, f.Object)
	}
	if f.Property.Label != "uses" || f.Review != "ACCEPTED" || !f.Live() {
		t.Errorf("fact: %+v", f)
	}
	if !f.TouchesClass(nil) || !f.TouchesClass(map[string]bool{"c": true}) ||
		f.TouchesClass(map[string]bool{"d": true}) {
		t.Error("the classes a fact touches are wrong")
	}
}

// TestUnknownPartsReadAsNull shows a fact with a value whose subject is gone and whose property nobody knows.
func TestUnknownPartsReadAsNull(t *testing.T) {
	f := graph().Fact(store.Row{"id": "f2", "subject_id": "gone", "property_id": "x", "value_norm": "10",
		"status": "rejected"})
	if f.SubjectName() != "" || f.ObjectName() != "" || f.Says() != "10" || f.Review != "REJECTED" || f.Live() {
		t.Errorf("fact: %+v", f)
	}
	b, err := json.Marshal(f.Cite(nil))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"subject", "object", "speaker", "valid_to"} {
		if v, ok := m[part]; !ok || v != nil {
			t.Errorf("%s: %s", part, b)
		}
	}
	if e, ok := m["evidence"].([]any); !ok || len(e) != 0 || m["evidence_count"] != 0.0 {
		t.Errorf("evidence: %s", b)
	}
}

// TestAListShowsSomeEvidence cuts the passages of a list and counts all of them.
func TestAListShowsSomeEvidence(t *testing.T) {
	all := make([]EvidenceView, 6)
	c, whole := FactView{}.Cite(all), FactView{}.CiteAll(all)
	if len(c.Evidence) != maxShown || c.EvidenceCount != 6 || len(whole.Evidence) != 6 {
		t.Errorf("shown %d and %d of %d", len(c.Evidence), len(whole.Evidence), c.EvidenceCount)
	}
}

// TestValueKeepsTheWordsOfTheSource shows a value as written when only its case was changed to compare it.
func TestValueKeepsTheWordsOfTheSource(t *testing.T) {
	for _, c := range []struct{ value, norm, want any }{
		{"Sept. 3", "sept. 3", "Sept. 3"},
		{"3 April 2026", "2026-04-03", "2026-04-03"},
		{"soon", nil, "soon"},
		{nil, "310", "310"},
	} {
		if got := FactValue(map[string]any{"value": c.value, "value_norm": c.norm}); got != c.want {
			t.Errorf("%v and %v read as %v", c.value, c.norm, got)
		}
	}
}

// TestSourceDay tells a start that is only the day of the source from one that the source or a person gave.
func TestSourceDay(t *testing.T) {
	for name, c := range map[string]struct {
		row  store.Row
		want bool
	}{
		"said on a day": {store.Row{"valid_from": "2026-06-10"}, true},
		"no day":        {store.Row{}, false},
		"stated": {store.Row{"valid_from": "2026-06-10",
			"features": map[string]any{"temporal": map[string]any{"rule": "backend"}}}, false},
		"set by a person": {store.Row{"valid_from": "2026-06-10", "locked": true}, false},
	} {
		if got := graph().Fact(c.row).SourceDay; got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
