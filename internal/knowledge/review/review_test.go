// Tests of the review order: a verdict is taken in, recorded and re-scored without blocking
// anything, and the learner writes nothing when nothing is new. Also the calibrator's floor.

package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// learnerVersions counts the knowledge versions the learner wrote, and all of them.
func (e *env) learnerVersions() (mine, all int) {
	e.t.Helper()
	st := e.k.Store()
	return must(st.Count(e.ctx, store.Versions, expr.Eq("author", learnerAuthor))),
		must(st.Count(e.ctx, store.Versions, nil))
}

// firstLook reads the active queue before any verdict and checks its shape against the classic one.
func (e *env) firstLook() *QueueResult {
	t := e.t
	t.Helper()
	q := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact", Limit: 200}))
	failIf(t, q.Order != "active" || q.Learned["labels"] != 0 || len(q.Items) == 0, "queue %v %v", q.Order, q.Learned)
	first := q.Items[0]
	for _, k := range []string{"fix", "learn", "risk", "wrong", "impact"} {
		_, ok := first.Parts[k]
		failIf(t, !ok, "part %s missing: %v", k, first.Parts)
	}
	failIf(t, first.Learn["p"] < 0 || first.Learn["p"] > 1, "p %v", first.Learn)
	for i := 1; i < len(q.Items); i++ {
		failIf(t, q.Items[i].Score > q.Items[i-1].Score, "scores fall")
	}
	classic := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact", Limit: 200, Order: "classic"}))
	failIf(t, classic.Order != "classic" || classic.Items[0].Learn != nil || classic.Total != q.Total, "classic")
	empty := must(e.r.Overview(e.ctx))
	failIf(t, empty["labels"] != 0 || empty["unchecked"] != q.Total, "empty overview %v %v", empty["labels"],
		empty["unchecked"])

	return q
}

// TestAVerdictIsTakenInRecordedAndRescored ports
// test_a_verdict_is_taken_in_recorded_and_rescored_without_blocking_anything.
func TestAVerdictIsTakenInRecordedAndRescored(t *testing.T) {
	e := newEnv(t)
	e.world()
	q := e.firstLook()
	first := q.Items[0]
	mine0, before := e.learnerVersions()
	said := first.Learn["p"]
	must(e.r.Tag(e.ctx, "fact", first.ID, "REJECTED", "Tom"))
	q2 := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact", Limit: 200}))
	failIf(t, q2.Learned["labels"] != 1 || q2.Total != q.Total-1, "after a verdict %v %d", q2.Learned, q2.Total)
	for _, it := range q2.Items {
		failIf(t, it.ID == first.ID, "the rejected fact left the queue")
	}
	ev := must(e.r.Store().Rows(e.ctx, learnEvents, store.Query{}))
	failIf(t, len(ev) != 1 || store.Str(ev[0], "fact_id") != first.ID || store.Bool(ev[0], "label") ||
		store.Str(ev[0], "verdict") != "rejected" || store.Str(ev[0], "reviewer") != "Tom", "event %v", ev)
	failIf(t, math.Abs(store.Float(ev[0], "p")-said) > 1e-3 || store.Float(ev[0], "n_before") != 0,
		"what it believed before the verdict: %v vs %v", ev[0], said)
	d := must(e.r.Overview(e.ctx))
	failIf(t, d["labels"] != 1 || d["wrong"] != 1, "overview %v %v", d["labels"], d["wrong"])
	last := d["last"].(map[string]any)
	failIf(t, last["because"].(*factBrief).ID != first.ID || toInt(last["verdicts"]) != 1, "last %v", last)
	mine, all := e.learnerVersions()
	failIf(t, mine-mine0 != toInt(last["moved"]) || all <= before, "versions by the learner %d, moved %v", mine-mine0,
		last["moved"])
	live := must(e.k.Store().Count(e.ctx, knowledge.Assertions, expr.In("status", knowledge.LiveFactStates...)))
	failIf(t, live < q2.Total, "facts stay live")

	second := q2.Items[0]
	must(e.r.Tag(e.ctx, "fact", second.ID, "ACCEPTED", "Tom"))
	failIf(t, must(e.r.Overview(e.ctx))["labels"] != 2, "two labels")
	a := e.row(second.ID)
	failIf(t, store.Float(a, "confidence") != 1 || !store.Bool(a, "locked"), "an accepted fact keeps 1.0: %v", a)
	_, n := e.learnerVersions()
	must(e.r.WorkQueue(e.ctx, QueueQuery{}))
	must(e.r.Overview(e.ctx))
	_, n2 := e.learnerVersions()
	failIf(t, n2 != n || len(must(e.r.Store().Rows(e.ctx, learnEvents, store.Query{}))) != 2,
		"nothing new writes nothing: %d then %d", n, n2)
}

// TestAnAgentRejectsOnlyWhatNoPersonConfirmed lets an agent reject facts and entities. It may not when a person
// accepted or reviewed them, nor when an entity would take a fact with it that a person accepted.
func TestAnAgentRejectsOnlyWhatNoPersonConfirmed(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	agent := access.Through(e.ctx, false)
	who := store.Str(e.row(facts[0]), "subject_id")
	must(e.r.Tag(e.ctx, "fact", facts[0], "ACCEPTED", "Tom"))
	must(e.r.Tag(e.ctx, "fact", facts[1], "REVIEWED", "Tom"))
	must(e.r.Tag(e.ctx, "entity", e.ids["SSO"], "REVIEWED", "Tom"))
	for _, x := range [][2]string{{"fact", facts[0]}, {"fact", facts[1]}, {"entity", who}, {"entity", e.ids["SSO"]}} {
		_, err := e.r.Tag(agent, x[0], x[1], "REJECTED", "Hermes")
		failIf(t, err == nil || !strings.Contains(err.Error(), "a person made or confirmed this"), "%v: %v", x, err)
	}
	failIf(t, store.Str(e.row(facts[0]), "status") != "committed", "the accepted fact is gone")
	last := facts[len(facts)-1]
	must(e.r.Tag(agent, "fact", last, "REJECTED", "Hermes"))
	failIf(t, store.Str(e.row(last), "status") != "rejected", "an agent takes back a fact that nobody looked at")
	must(e.r.Tag(agent, "entity", e.entity("Umbrella", "c_plan"), "REJECTED", "Hermes"))
	must(e.r.Tag(e.ctx, "entity", who, "REJECTED", "Tom"))
}

// TestLookingAtThePastNeverWrites ports test_looking_at_the_past_never_writes.
func TestLookingAtThePastNeverWrites(t *testing.T) {
	e := newEnv(t)
	e.world()
	first := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact"})).Items[0]
	must(e.r.Tag(e.ctx, "fact", first.ID, "REJECTED", "Tom"))
	past := store.WithView(e.ctx, bitemporal.Point{ValidAt: "2026-05-02"})
	r := must(e.r.WorkQueue(past, QueueQuery{Kind: "fact"}))
	failIf(t, r.Order != "classic", "the past is in the classic order: %s", r.Order)
	failIf(t, len(must(e.r.Store().Rows(e.ctx, learnEvents, store.Query{}))) != 0, "the past writes no event")
	failIf(t, must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact"})).Learned["labels"] != 1,
		"the next look at the present takes the verdict in")
}

// TestTheCalibratorIsKeptWhereExtractionReadsIt fits on sixteen decided items and finds the weights in the
// knowledge store.
func TestTheCalibratorIsKeptWhereExtractionReadsIt(t *testing.T) {
	e := newEnv(t)
	for i, id := range e.world() {
		status := []string{"accepted", "accepted", "rejected"}[i%3]
		must(e.r.Store().Insert(e.ctx, Items, store.Row{"id": "rev_" + id, "kind": "assertion", "target_id": id,
			"payload": map[string]any{}, "status": status, "created_at": "2026-05-01T00:00:00+00:00"}))
	}
	res := must(e.r.Calibrate(e.ctx))
	kept, _ := must(e.k.Store().KVGet(e.ctx, "calibrator", nil)).([]any)
	failIf(t, res["fitted"] != true || res["verdicts"] != 16, "fitted: %v", res)
	failIf(t, len(kept) != len(res["weights"].([]float64)), "the knowledge store holds %v", kept)
}

// toInt reads a JSON-ish number.
func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return -1
}

// Tests of what a process that dies in the middle of a decision leaves behind, and of what people see meanwhile.

// leftBehind puts a row in the state that a decision leaves while it runs, begun some time ago.
func (e *env) leftBehind(t *store.Table, id string, ago time.Duration) {
	e.t.Helper()
	n := must(e.r.update(e.ctx, t, expr.Eq("id", id), store.Row{"status": deciding, "decided_by": "Tom",
		"decided_at": bitemporal.Micros(time.Now().Add(-ago))}))
	failIf(e.t, n != 1, "no row %s", id)
}

// wantOpen checks that a row waits for a decision again.
func (e *env) wantOpen(what string, t *store.Table, id string) {
	e.t.Helper()
	row := must(e.r.st.Get(e.ctx, t, id))
	failIf(e.t, store.Str(row, "status") != "open" || row["decided_by"] != nil || row["decided_at"] != nil,
		"%s: %v", what, row)
}

// proposal opens a proposal to rename the class of plans.
func (e *env) proposal() string {
	e.t.Helper()
	p, _ := must2(e.r.Propose(e.ctx, "Rename", "", []registry.Op{{"op": "rename", "target": "c_plan",
		"label": "subscription"}}, "Lena"))
	return store.Str(p, "id")
}

// TestAnUnfinishedDecisionIsOpenedAgain leaves an item, a suggestion and a proposal in the middle of a decision, reads
// each queue, and decides them.
func TestAnUnfinishedDecisionIsOpenedAgain(t *testing.T) {
	e := suggestEnv(t)
	item := e.openItem("retype", "gone", nil)
	sug := e.waiting("suggest_fact", `{"subject": "Acme", "property": "uses", "object": "Alerts", "agent": "Scout",
		"why": "they said so", "quote": "Acme uses Alerts"}`)
	prop := e.proposal()
	reads := []struct {
		name string
		t    *store.Table
		id   string
		read func() error
	}{
		{"work queue", Items, item, func() error { _, err := e.r.WorkQueue(e.ctx, QueueQuery{}); return err }},
		{"every queue", Items, item, func() error { return e.r.Reopen(e.ctx) }},
		{"suggestions", Suggestions, sug, func() error {
			_, err := e.r.SuggestionsList(e.ctx, "open", 0, 10)
			return err
		}},
		{"count of suggestions", Suggestions, sug, func() error { _, err := e.r.OpenSuggestions(e.ctx); return err }},
		{"proposals", Proposals, prop, func() error { _, err := e.r.ProposalsList(e.ctx, ""); return err }},
		{"one proposal", Proposals, prop, func() error { _, err := e.r.Proposal(e.ctx, prop); return err }},
	}
	for _, c := range reads {
		e.leftBehind(c.t, c.id, time.Minute)
		e.ok(c.read())
		now := store.Str(must(e.r.st.Get(e.ctx, c.t, c.id)), "status")
		failIf(t, now != deciding, "%s: a decision that still runs is %s", c.name, now)
		e.leftBehind(c.t, c.id, time.Hour)
		e.ok(c.read())
		e.wantOpen(c.name, c.t, c.id)
	}
	e.leftBehind(Items, item, time.Hour)
	e.decide(item, "reject", "Maria", "", EditIn{})
	e.leftBehind(Suggestions, sug, time.Hour)
	failIf(t, e.accept(sug) == nil, "no fact came of the suggestion")
	e.leftBehind(Proposals, prop, time.Hour)
	done, _ := must2(e.r.DecideProposal(e.ctx, prop, "apply", "", "Maria"))
	failIf(t, store.Str(done, "status") != "applied" || store.Str(done, "changeset_id") == "", "%v", done)
}

// Tests of what counts as a disagreement between facts.

// Test helpers: the review domain over fresh schemas, wired to a real knowledge domain and a real registry, with a
// small seeded world of accounts, plans, features and contacts written straight to the stores.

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
	return knowledge.OntologyView{O: o}, nil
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
	rd := dbtest.Schema(t, Migrations()...)
	kd := dbtest.Schema(t, knowledge.Migrations()...)
	gd := dbtest.Schema(t, registry.Migrations()...)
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

// fact writes a committed agent fact with one piece of evidence, o names an entity, or is a value for a data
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

// roster is a team that stands still.
type roster []Member

// Members is everybody.
func (r roster) Members(context.Context, scope.Scope) ([]Member, error) {
	return slices.Clone(r), nil
}

// team has George (admin), Maria (who also edits the ontology), Tom (who decides reviews) and Lena (who reads).
func (e *env) team() {
	read := []string{access.OntologyRead}
	decide := append(slices.Clone(read), access.ReviewDecide)
	edit := append(slices.Clone(decide), access.OntologyEdit)
	e.r.SetTeam(roster{{Name: "George", Role: "Admin", Actions: append(slices.Clone(edit), access.MembersManage)},
		{Name: "Maria", Role: "Editor", Actions: edit}, {Name: "Tom", Role: "Reviewer", Actions: decide},
		{Name: "Lena", Role: "Viewer", Actions: read}})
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

// The learner and the review order: before any verdict the
// learner repeats the out-of-the-box confidence, rejections of one wording move only that wording, suspects do
// not drag the baseline down, spot checks take every fifth place, examples spread over properties, and the scores.

// fact is a fact row as the first version's tests build it.
func fact(i int, prop, pred string, conf float64) FactRow {
	return FactRow{ID: fmt.Sprintf("f%03d", i), Features: map[string]any{"backend_conf": conf, "predicate": pred,
		"support": 1.0, "verify_conf": 0.0}, PropertyID: prop, AssertionStatus: "asserted", ClassID: "c1",
		Impact: 0.5}
}

// TestMetrics ports test_metrics.
func TestMetrics(t *testing.T) {
	eq := func(p *float64, v float64) bool { return p != nil && *p == v }
	if !eq(Brier([]float64{1, 0}, []bool{true, false}), 0) || !eq(Brier([]float64{0.5}, []bool{true}), 0.25) {
		t.Fatal("brier")
	}
	if !eq(AUROC([]float64{0.9, 0.8, 0.2}, []bool{true, true, false}), 1) ||
		!eq(AUROC([]float64{0.5, 0.5}, []bool{true, false}), 0.5) {
		t.Fatal("auroc")
	}
	y := []bool{true, true, true, true, true, true, true, true, false, false}
	p := []float64{0.8, 0.8, 0.8, 0.8, 0.8, 0.8, 0.8, 0.8, 0.8, 0.8}
	if !eq(ECE(p, y, 10), 0) {
		t.Fatalf("ece %v", *ECE(p, y, 10))
	}
	if Brier(nil, nil) != nil || AUROC([]float64{0.4}, []bool{true}) != nil {
		t.Fatal("empty scores")
	}
}

// TestTiedPatternsKeepOneOrder checks that groups which taught equally much are listed in the same order every time.
func TestTiedPatternsKeepOneOrder(t *testing.T) {
	var labels []Labelled
	var rows []FactRow
	o := &registry.Ontology{Properties: map[string]*registry.PropertyDef{}}
	a := &Active{groups: map[string]*[2]int{}}
	for i := range 120 {
		prop := fmt.Sprintf("p%02d", i%20)
		o.Properties[prop] = &registry.PropertyDef{ID: prop, Label: prop}
		row := fact(i, prop, "has", 0.9)
		row.ClassID = ""
		rows = append(rows, row)
		labels = append(labels, Labelled{Row: row, Kept: i%2 == 0})
		a.groups["prop:"+prop] = &[2]int{6 * (1 - i%2), 6 * (i % 2)}
	}
	a.model = Fit(labels, rows, nil)
	keys := func() []string {
		var out []string
		for _, p := range a.patterns(&view{o: o}, nil, nil, nil) {
			out = append(out, p.(map[string]any)["key"].(string))
		}
		return out
	}
	first := keys()
	if len(first) != 12 {
		t.Fatalf("patterns %v", first)
	}
	for range 20 {
		if again := keys(); !slices.Equal(first, again) {
			t.Fatalf("%v, then %v", first, again)
		}
	}
}

// TestWeightsOutOfRangeAreRefused checks that settings the score cannot be worked out with are refused at the start,
// and that the edges of the ranges are not.
func TestWeightsOutOfRangeAreRefused(t *testing.T) {
	for _, bad := range []string{"learn_scale=0", "learn_scale=-1", "fix=-0.1", "learn=-1", "risk=-1",
		"impact_floor=1.5", "impact_floor=-0.5", "spot_every=-1"} {
		if _, err := algo.Parse("review_order=:" + bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
		if _, err := algo.Parse("review_order=learned:" + bad); err == nil {
			t.Errorf("learned with %s was accepted", bad)
		}
	}
	const edges = "review_order=:fix=0,learn=0,risk=1,impact_floor=0,learn_scale=0.1,spot_every=0"
	if _, err := algo.Parse(edges); err != nil {
		t.Error(err)
	}
}

// Tests of what happens when two people, or two processes, work at the same moment: one decision wins, no vote or
// verdict is lost, and the learner never writes over a person. A hooked graph runs the second action in the middle of
// the first, so nothing here depends on timing.

// hooked is a graph that runs a function once, just before a named call goes through.
type hooked struct {
	Graph
	at   string
	once func() error
}

// run runs the function when the call is the one it waits for.
func (h *hooked) run(call string) error {
	if h.at != call || h.once == nil {
		return nil
	}
	f := h.once
	h.once = nil
	return f()
}

// AcceptFact accepts a fact after the hook.
func (h *hooked) AcceptFact(ctx context.Context, id, reviewer, reason string) error {
	if err := h.run("accept"); err != nil {
		return err
	}
	return h.Graph.AcceptFact(ctx, id, reviewer, reason)
}

// Corrected reads the corrected facts after the hook.
func (h *hooked) Corrected(ctx context.Context) (map[string]bool, error) {
	if err := h.run("corrected"); err != nil {
		return nil, err
	}
	return h.Graph.Corrected(ctx)
}

// Rescore writes new confidences after the hook, apart from facts locked by then, as the knowledge domain does.
func (h *hooked) Rescore(ctx context.Context, conf map[string]float64, ids []string, author, reason string) error {
	if err := h.run("rescore"); err != nil {
		return err
	}
	var open []string
	for _, id := range ids {
		f, err := h.Fact(ctx, id)
		if err != nil {
			return err
		}
		if !store.Bool(f, "locked") {
			open = append(open, id)
		}
	}
	return h.Graph.Rescore(ctx, conf, open, author, reason)
}

// AddSuggested adds a suggested fact after the hook.
func (h *hooked) AddSuggested(ctx context.Context, s knowledge.Suggested, in knowledge.SuggestedFact,
	reviewer string) (string, error) {
	if err := h.run("suggested"); err != nil {
		return "", err
	}
	return h.Graph.AddSuggested(ctx, s, in, reviewer)
}

// hookedSchema is a schema port that runs a function once, just before a change goes through.
type hookedSchema struct {
	Schema
	once func() error
}

// Change changes the ontology after the hook.
func (h *hookedSchema) Change(ctx context.Context, ops []registry.Op, kind, author, why string) (*registry.Result,
	error) {
	if f := h.once; f != nil {
		h.once = nil
		if err := f(); err != nil {
			return nil, err
		}
	}
	return h.Schema.Change(ctx, ops, kind, author, why)
}

// hook makes the graph run f once, just before the named call.
func (e *env) hook(at string, f func() error) {
	e.r.graph = &hooked{Graph: e.r.graph, at: at, once: f}
}

// openItem adds an open review item about a target.
func (e *env) openItem(kind, target string, payload map[string]any) string {
	e.t.Helper()
	return must(e.r.AddItem(e.ctx, knowledge.Item{Kind: kind, TargetID: target, Payload: payload}))
}

// TestOneDecisionOnAnItemWins decides an item while another decision on it is being carried out.
func TestOneDecisionOnAnItemWins(t *testing.T) {
	e := newEnv(t)
	fact := e.world()[0]
	id := e.openItem("assertion", fact, nil)
	var second error
	e.hook("accept", func() error {
		_, _, second = e.r.DecideItem(e.ctx, id, "reject", "Maria", "", EditIn{})
		return nil
	})
	st, _, err := e.r.DecideItem(e.ctx, id, "accept", "Tom", "", EditIn{})
	failIf(t, err != nil || st != "accepted", "the first decision: %s %v", st, err)
	failIf(t, !errors.Is(second, fault.ErrInvalid) || !strings.Contains(second.Error(), "is deciding this item"),
		"the second decision: %v", second)
	it := must(e.r.Item(e.ctx, id))
	failIf(t, store.Str(it, "status") != "accepted" || store.Str(it, "decided_by") != "Tom", "item %v", it)
	failIf(t, store.Str(e.row(fact), "status") != "committed", "fact %v", e.row(fact))
}

// TestOneDecisionOnAProposalWins declines a proposal while it is being applied, and checks that one that cannot be
// applied stays open.
func TestOneDecisionOnAProposalWins(t *testing.T) {
	e := newEnv(t)
	e.team()
	ops := []registry.Op{{"op": "rename", "target": "c_plan", "label": "subscription"}}
	p, _ := must2(e.r.Propose(e.ctx, "Rename", "", ops, "Lena"))
	pid := store.Str(p, "id")
	real := e.r.schema
	var second error
	e.r.schema = &hookedSchema{Schema: real, once: func() error {
		_, _, second = e.r.DecideProposal(e.ctx, pid, "decline", "", "George")
		return nil
	}}
	done, _ := must2(e.r.DecideProposal(e.ctx, pid, "apply", "", "Maria"))
	failIf(t, store.Str(done, "status") != "applied" || store.Str(done, "decided_by") != "Maria", "%v", done)
	failIf(t, second == nil || !strings.Contains(second.Error(), "is deciding this proposal"), "second %v", second)

	p, _ = must2(e.r.Propose(e.ctx, "Again", "", []registry.Op{{"op": "rename", "target": "c_feat",
		"label": "capability"}}, "Lena"))
	pid = store.Str(p, "id")
	boom := errors.New("boom")
	e.r.schema = &hookedSchema{Schema: real, once: func() error { return boom }}
	_, _, err := e.r.DecideProposal(e.ctx, pid, "apply", "", "Maria")
	now := must(e.r.Store().Get(e.ctx, Proposals, pid))
	failIf(t, !errors.Is(err, boom) || store.Str(now, "status") != "open" || now["decided_by"] != nil, "%v %v",
		err, now)
}

// TestOneDecisionOnASuggestionWins accepts a suggestion while it is being accepted.
func TestOneDecisionOnASuggestionWins(t *testing.T) {
	e := suggestEnv(t)
	id := e.waiting("suggest_fact", `{"subject": "Acme", "property": "uses", "object": "Alerts", "agent": "Scout",
		"why": "they said so", "quote": "Acme uses Alerts"}`)
	var second error
	e.hook("suggested", func() error {
		_, _, second = e.r.DecideSuggestion(e.ctx, id, "accept", "", "Maria")
		return nil
	})
	fact := e.accept(id)
	failIf(t, !errors.Is(second, fault.ErrInvalid), "the second decision: %v", second)
	s := must(e.r.Store().Get(e.ctx, Suggestions, id))
	failIf(t, store.Str(s, "decided_by") != "Dana" || store.Str(s, "result_id") != store.Str(fact, "id"), "%v", s)
}

// TestAcceptedFactsLeaveTheOthersAlone accepts facts and looks at one of another kind that was handed in as certain,
// without how sure its reader was. It keeps its confidence, however often the learner looks.
func TestAcceptedFactsLeaveTheOthersAlone(t *testing.T) {
	e := newEnv(t)
	ids := e.world()
	sure := e.fact("Acme Corp", "p_uses", "Audit Log", 1)
	for _, id := range ids[:6] {
		must(e.r.Tag(e.ctx, "fact", id, "ACCEPTED", "Maria"))
		must(e.r.active().Sync(e.ctx, e.r, true))
	}
	got := store.Float(e.row(sure), "confidence")
	failIf(t, got < 0.95, "accepting others took a certain fact to %v", got)
}

// TestAnOlderFactKeepsWhereItsReaderStood scores a fact that does not say how sure its reader was twice. The second
// score starts from the same place as the first.
func TestAnOlderFactKeepsWhereItsReaderStood(t *testing.T) {
	e := newEnv(t)
	id := e.world()[0]
	before := store.Float(e.row(id), "confidence")
	for _, to := range []float64{0.3, 0.2} {
		must(e.k.Rescore(e.ctx, map[string]float64{id: to}, []string{id}, learnerAuthor, "test"))
		f := e.row(id)
		failIf(t, store.Float(f, "confidence") != to || signals(f)[knowledge.ReaderSure] != before,
			"scored to %v: %v", to, f)
	}
}

// events counts the learner's events.
func (e *env) events() int {
	e.t.Helper()
	return must(e.r.Store().Count(e.ctx, learnEvents, nil))
}

// TestTwoProcessesRecordAVerdictOnce syncs a second process in the middle of the sync of the first.
func TestTwoProcessesRecordAVerdictOnce(t *testing.T) {
	e := newEnv(t)
	ids := e.world()
	other := must(Open(e.ctx, e.r.Store().DB(), scope.Default, Options{Graph: e.r.graph, Schema: e.r.schema}))
	must(e.r.Tag(e.ctx, "fact", ids[0], "REJECTED", "Maria"))
	e.hook("corrected", func() error {
		_, err := other.active().Sync(e.ctx, other, false)
		return err
	})
	must(e.r.active().Sync(e.ctx, e.r, false))
	failIf(t, e.events() != 1, "%d events for one verdict", e.events())
	failIf(t, len(e.r.active().labels) != 1, "both processes know the verdict")
}

// TestFirstWritesAtOnce has many callers make the first tag of a target, the first sighting and the same claim at once.
func TestFirstWritesAtOnce(t *testing.T) {
	e := suggestEnv(t)
	var wg sync.WaitGroup
	for _, n := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		wg.Go(func() {
			if err := e.r.SetTag(e.ctx, "class", "c_acc", "ACCEPTED", n); err != nil {
				t.Error(err)
			}
			if err := e.r.Seen(e.ctx, "Lena", n); err != nil {
				t.Error(err)
			}
			_, err := e.r.keep(e.ctx, suggestAdd, Claim{Agent: "Scout", Quote: "q"}, "", map[string]any{})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	seen := must(e.r.Store().Count(e.ctx, presence, nil))
	failIf(t, seen != 1, "%d sightings of one member", seen)
	tags := must(e.r.Store().Count(e.ctx, ReviewTags, expr.Eq("target_id", "c_acc")))
	failIf(t, tags != 1, "%d tags", tags)
	ss := must(e.r.Store().Rows(e.ctx, Suggestions, store.Query{}))
	failIf(t, len(ss) != 1 || store.Int(ss[0], "times") != 8, "suggestions %v", ss)
}

// Ported review tests: tags follow what people do on facts, entities and the schema. Bulk tags fail one by one.
// review items are decided, edited and deferred. The gated mode reads the settings.

// TestTagsFollowWhatPeopleDo tags a fact, an entity, a class and a property, and reads the tags back.
func TestTagsFollowWhatPeopleDo(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	must(e.r.Tag(e.ctx, "fact", facts[0], "ACCEPTED", "Tom"))
	a := e.row(facts[0])
	failIf(t, store.Float(a, "confidence") != 1 || !store.Bool(a, "locked"), "accepted fact: %v", a)
	must(e.r.Tag(e.ctx, "fact", facts[1], "REJECTED", "Tom"))
	b := e.row(facts[1])
	failIf(t, store.Str(b, "status") != "rejected", "rejected fact: %v", b)
	must(e.r.Tag(e.ctx, "entity", e.ids["Acme Corp"], "ACCEPTED", "Tom"))
	ent := must(e.r.graph.Entity(e.ctx, e.ids["Acme Corp"]))
	failIf(t, !store.Bool(ent, "locked"), "accepted entity is not locked: %v", ent)
	must(e.r.Tag(e.ctx, "class", "c_acc", "ACCEPTED", "Maria"))
	o := must(e.reg.Ontology(e.ctx, ""))
	failIf(t, !o.Classes["c_acc"].Locked, "accepted class is not locked")
	res := must(e.r.Tag(e.ctx, "property", "p_works", "REJECTED", "Maria"))
	failIf(t, res["applied"] == nil, "rejecting a property deprecates it: %v", res)
	o = must(e.reg.Ontology(e.ctx, ""))
	failIf(t, o.Properties["p_works"].Status != "deprecated", "status %s", o.Properties["p_works"].Status)
	tags := must(e.r.Tags(e.ctx))
	failIf(t, tags[facts[0]] != "ACCEPTED" || tags[facts[1]] != "REJECTED" || tags[e.ids["Acme Corp"]] != "ACCEPTED",
		"tags %v", tags)
	st := must(e.r.SchemaTags(e.ctx))
	failIf(t, st["c_acc"].Tag != "ACCEPTED" || st["c_acc"].By != "Maria", "schema tags %v", st)
	_, err := e.r.Tag(e.ctx, "fact", facts[2], "MAYBE", "Tom")
	failIf(t, err == nil, "an unknown tag is refused")
	_, err = e.r.Tag(e.ctx, "widget", facts[2], "ACCEPTED", "Tom")
	failIf(t, !errors.Is(err, fault.ErrInvalid), "an unknown kind is refused: %v", err)
}

// TestARejectedItemBlocksTheFactAndHumanEditsHold decides open review items by accept, reject, edit and defer.
func TestARejectedItemBlocksTheFactAndHumanEditsHold(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	add := func(target string) string {
		return must(e.r.AddItem(e.ctx, knowledge.Item{Kind: "assertion", TargetID: target,
			Payload: map[string]any{"reason": "low confidence"}, Priority: 0.5, Confidence: 0.4}))
	}
	rej, ed, def := add(facts[0]), add(facts[2]), add(facts[3])
	e.decide(rej, "reject", "Tom", "wrong plan", EditIn{})
	failIf(t, store.Str(e.row(facts[0]), "status") != "rejected", "the rejected fact is blocked")
	_, _, err := e.r.DecideItem(e.ctx, rej, "accept", "Tom", "", EditIn{})
	failIf(t, !errors.Is(err, fault.ErrInvalid) || !strings.HasSuffix(err.Error(), "item is already rejected"),
		"a decided item stays decided: %v", err)
	e.decide(ed, "edit", "Tom", "", EditIn{Fact: knowledge.FactEdit{Value: "125", HasValue: true}})
	edited := must(e.k.Store().Rows(e.ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("subject_id", e.ids["Acme Corp"]), expr.Eq("property_id", "p_seats"), expr.Eq("origin", "human"))}))
	failIf(t, len(edited) != 1 || store.Str(edited[0], "value") != "125" || !store.Bool(edited[0], "locked"),
		"the edit is a locked human fact: %v", edited)
	e.decide(def, "defer", "Tom", "", EditIn{})
	it := must(e.r.Item(e.ctx, def))
	failIf(t, store.Str(it, "status") != "deferred", "a deferred item is set aside: %v", it)
	_, _, err = e.r.DecideItem(e.ctx, add(facts[5]), "shrug", "Tom", "", EditIn{})
	failIf(t, !strings.HasSuffix(fmt.Sprint(err), "unknown action shrug"), "unknown action: %v", err)
}

// TestAnEditThatClashesWithAPlanWaits decides an agent's edit that a planned change stands in the way of.
func TestAnEditThatClashesWithAPlanWaits(t *testing.T) {
	e := newEnv(t)
	must(e.reg.Change(e.ctx, []registry.Op{{"op": "rename", "target": "c_acc", "label": "patron",
		"effective": "2099-01-01"}}, "human", "Tom", ""))
	add := func(label string) string {
		return must(e.r.AddItem(e.ctx, knowledge.Item{Kind: "planned_conflict", Payload: map[string]any{
			"op": map[string]any{"op": "add_class", "id": "c_" + label, "label": label}}}))
	}
	clash, free := add("patron"), add("harbour")
	_, _, err := e.r.DecideItem(e.ctx, clash, "accept", "Tom", "", EditIn{})
	failIf(t, !errors.Is(err, fault.ErrInvalid) || !strings.Contains(err.Error(), "planned for 2099-01-01"),
		"accept: %v", err)
	it := must(e.r.Item(e.ctx, clash))
	failIf(t, store.Str(it, "status") != "open", "the item stays open: %v", it)
	e.decide(clash, "reject", "Tom", "", EditIn{})
	e.decide(free, "accept", "Tom", "", EditIn{})
	o := must(e.reg.Ontology(e.ctx, ""))
	failIf(t, o.Classes["c_harbour"] == nil || o.Classes["c_patron"] != nil, "classes %v", o.Classes)
}

// TestAPurgeTakesTheWordingOutOfQuestions checks a question that a fact read from a purged document raised, now and in
// its versions, and one that such a fact is only the older side of.
func TestAPurgeTakesTheWordingOutOfQuestions(t *testing.T) {
	e := newEnv(t)
	ask := func(newer, older string) string {
		return must(e.r.AddItem(e.ctx, knowledge.Item{Kind: "contradiction", TargetID: older, Payload: map[string]any{
			"pair": []any{newer, older}, "reason": "replacement", "detail": "instead of SECRET"}}))
	}
	raised, other := ask("fact_gone", "fact_left"), ask("fact_left", "fact_gone")
	e.ok(e.r.PurgeQuotes(e.ctx, []string{"doc_gone"}, []string{"fact_gone"}, nil))
	for id, want := range map[string]bool{raised: false, other: true} {
		row := must(e.r.st.Get(e.ctx, Items, id))
		past := must(e.r.st.VersionsOf(e.ctx, Items.Name, id))
		if got := strings.Contains(fmt.Sprint(row, past), "SECRET"); got != want {
			t.Errorf("the wording is there: %v, want %v: %v", got, want, row)
		}
	}
}

// Tests of the pairs of classes and properties that may be one: the signs that find them and what never makes a pair.

// found lists the pairs as "loser>winner: reason".
func (e *env) found() string {
	e.t.Helper()
	var out []string
	for _, p := range must(e.r.SchemaPairs(e.ctx)) {
		out = append(out, p.B.Label+">"+p.A.Label+": "+p.Why)
	}
	return strings.Join(out, "\n")
}

// change applies ops to the ontology.
func (e *env) change(ops ...registry.Op) {
	e.t.Helper()
	if _, failed, _, err := e.reg.ApplyOps(e.ctx, ops, "agent", "discovery", ""); err != nil || len(failed) > 0 {
		e.t.Fatalf("change: %v %v", err, failed)
	}
}

// TestSchemaPairs adds one look-alike after another to a world without any.
func TestSchemaPairs(t *testing.T) {
	e := newEnv(t)
	e.world()
	failIf(t, e.found() != "", "a clean ontology has pairs: %s", e.found())
	e.change(registry.Op{"op": "add_class", "id": "c_accs", "label": "acount"},
		registry.Op{"op": "add_class", "id": "c_firm", "label": "firm"})
	failIf(t, !strings.Contains(e.found(), "acount>account"), "a misspelling is not found: %q", e.found())
	failIf(t, strings.Contains(e.found(), "firm"), "firm is like nothing yet: %q", e.found())
	e.entity("Acme Corp", "c_firm")
	e.entity("Globex", "c_firm")
	failIf(t, !strings.Contains(e.found(), "firm>account"), "two that hold the same are not found: %q", e.found())
	must(e.r.AddRule(e.ctx, "cannot_merge", map[string]any{"kind": "class", "a": "firm", "b": "account",
		"a_id": "c_firm", "b_id": "c_acc"}, "Maria", "review"))
	failIf(t, strings.Contains(e.found(), "firm>"), "kept apart and still offered: %q", e.found())
}

// TestInventedDefinitionsMakeNoPair leaves out definitions that only quote one use of a property.
func TestInventedDefinitionsMakeNoPair(t *testing.T) {
	e := newEnv(t)
	e.change(registry.Op{"op": "set_definition", "target": "p_uses", "definition": madeUp + " Acme works with SSO."},
		registry.Op{"op": "set_definition", "target": "p_sub", "definition": madeUp + " Acme works with SSO."})
	failIf(t, e.found() != "", "pairs: %s", e.found())
}

// Tests of the suggestions of agents: nothing changes before a person says yes, a yes does what the agent asked for and
// names the agent, a no keeps the suggestion away, and an agent is told what is wrong with a claim it cannot make.

// memSources serves source texts from memory. A document with an empty text cannot be read.
type memSources map[string]string

// Source reads one document.
func (m memSources) Source(_ context.Context, id string) (Source, error) {
	body, ok := m[id]
	switch {
	case !ok:
		return Source{}, fault.Missing(id)
	case body == "":
		return Source{}, ErrNoText
	}
	return Source{Title: "Call with Acme", About: "Call with Acme", Body: body, Revision: 2}, nil
}

// suggestEnv is a small graph: Acme subscribes to Basic and uses Alerts, and Ann works for Acme.
func suggestEnv(t *testing.T) *env {
	e := newEnv(t)
	e.entity("Acme", "c_acc")
	e.entity("Basic", "c_plan")
	e.entity("Pro", "c_plan")
	e.entity("Alerts", "c_feat")
	e.entity("Ann", "c_contact")
	e.r.SetSources(memSources{"doc_1": "Hello. Año nuevo: Acme moved to Pro in March.", "doc_2": ""})
	return e
}

// call runs a tool and returns its answer.
func (e *env) call(name, args string) map[string]any {
	e.t.Helper()
	out, err := Toolset{R: e.r}.Call(e.ctx, name, []byte(args))
	if err != nil {
		e.t.Fatalf("%s %s: %v", name, args, err)
	}
	return out.(map[string]any)
}

// waiting runs a tool that must leave a suggestion, and returns its id.
func (e *env) waiting(name, args string) string {
	e.t.Helper()
	out := e.call(name, args)
	if out["status"] != "waiting" {
		e.t.Fatalf("%s %s: %v", name, args, out)
	}
	return out["id"].(string)
}

// accept accepts a suggestion as Dana and returns the fact that came of it.
func (e *env) accept(id string) store.Row {
	e.t.Helper()
	st, fact, err := e.r.DecideSuggestion(e.ctx, id, "accept", "", "Dana")
	if err != nil || st != "accepted" {
		e.t.Fatalf("accept: %s %v", st, err)
	}
	if fact == "" {
		return nil
	}
	return e.row(fact)
}

// TestASuggestionFollowsTheOntology accepts a suggestion made before its property was merged, and one made before it
// was retired.
func TestASuggestionFollowsTheOntology(t *testing.T) {
	e := suggestEnv(t)
	claim := func(object string) string {
		return e.waiting("suggest_fact", `{"subject": "Acme", "property": "uses", "object": "`+object+`", "why": "w"}`)
	}
	e.entity("Chat", "c_feat")
	first, second := claim("Alerts"), claim("Chat")
	must(e.r.HumanOps(e.ctx, []registry.Op{{"op": "add_property", "id": "p_runs", "kind": "object", "label": "runs",
		"domain": "c_acc", "range": "c_feat"}, {"op": "merge", "source": "p_uses", "target": "p_runs"}}, "Ada", ""))
	if f := e.accept(first); store.Str(f, "property_id") != "p_runs" {
		t.Errorf("the fact is on %v", f["property_id"])
	}
	must(e.r.HumanOps(e.ctx, []registry.Op{{"op": "deprecate", "target": "p_runs"}}, "Ada", ""))
	_, _, err := e.r.DecideSuggestion(e.ctx, second, "accept", "", "Dana")
	if !errors.Is(err, fault.ErrInvalid) || !strings.Contains(err.Error(), "runs") {
		t.Errorf("onto a retired property: %v", err)
	}
}

// TestASplitAsksWithAGuess splits a class: the part that a quote names is suggested, and the undo closes the questions.
func TestASplitAsksWithAGuess(t *testing.T) {
	e := suggestEnv(t)
	e.fact("Ann", "p_works", "Acme", 0.9)
	res := must(e.r.HumanOps(e.ctx, []registry.Op{{"op": "deprecate", "target": "p_works"}, {"op": "split",
		"source": "c_contact", "into": []any{map[string]any{"id": "c_ann", "label": "ann"},
			map[string]any{"id": "c_other", "label": "somebody"}}}}, "Ada", ""))
	open := must(e.r.rows(e.ctx, Items, expr.Eq("kind", "retype")))
	if res.Migration.Queued != 1 || len(open) != 1 || store.Map(open[0], "payload")["suggested"] != "c_ann" {
		t.Fatalf("migration %v, items %v", res, open)
	}
	was := must(e.reg.Ontology(e.ctx, ""))
	must(e.reg.Revert(e.ctx, res.ChangesetID, "Ada", false))
	must(e.r.FollowUndo(e.ctx, was, res.ChangesetID, "Ada"))
	if it := must(e.r.Item(e.ctx, store.Str(open[0], "id"))); store.Str(it, "status") != "superseded" {
		t.Errorf("the question is %v", it["status"])
	}
}

// class is the class of an entity now.
func (e *env) class(name string) string {
	e.t.Helper()
	return store.Str(must(e.r.graph.Entity(e.ctx, e.ids[name])), "class_id")
}

// undo takes a change set back and brings the graph in line.
func (e *env) undo(cs string) Migration {
	e.t.Helper()
	was := must(e.reg.Ontology(e.ctx, ""))
	must(e.reg.Revert(e.ctx, cs, "Ada", false))
	return must(e.r.FollowUndo(e.ctx, was, cs, "Ada"))
}

// into are the parts of a split.
func into(parts ...map[string]any) []any {
	out := make([]any, len(parts))
	for i, p := range parts {
		out[i] = p
	}
	return out
}

// TestASplitClassMovesItsMembersAndTheUndoReturnsThem splits a class that stays and one that goes, with entities
// named for one part and a part that takes the rest.
func TestASplitClassMovesItsMembersAndTheUndoReturnsThem(t *testing.T) {
	for _, keep := range []bool{true, false} {
		e := suggestEnv(t)
		e.entity("Team", "c_plan")
		named := map[string]any{"id": "c_one", "label": "one", "members": []any{e.ids["Pro"]}}
		other := map[string]any{"id": "c_two", "label": "two"}
		if !keep {
			other["rest"], other["takes"] = true, []any{"p_sub"}
		}
		res := must(e.r.HumanOps(e.ctx, []registry.Op{{"op": "split", "source": "c_plan", "keep_source": keep,
			"into": into(named, other)}}, "Ada", ""))
		if len(res.Failed) > 0 {
			t.Fatalf("keep %v: refused %v", keep, res.Failed)
		}
		left := map[bool]string{true: "c_plan", false: "c_two"}[keep]
		failIf(t, e.class("Pro") != "c_one" || e.class("Basic") != left || e.class("Team") != left ||
			res.Migration.Queued != 0, "keep %v: %s %s, %+v", keep, e.class("Pro"), e.class("Basic"), res.Migration)
		e.undo(res.ChangesetID)
		failIf(t, e.class("Pro") != "c_plan" || e.class("Basic") != "c_plan", "keep %v: after the undo %s %s", keep,
			e.class("Pro"), e.class("Basic"))
	}
}

// TestASplitPropertyMovesItsFacts splits a property: a named fact goes to its part, one whose source names a part
// follows it, and what is left goes to the first part. The undo brings all of them back.
func TestASplitPropertyMovesItsFacts(t *testing.T) {
	e := suggestEnv(t)
	for _, name := range []string{"trial", "Chat"} {
		e.entity(name, "c_feat")
	}
	named, said, left := e.fact("Acme", "p_uses", "Alerts", 0.9), e.fact("Acme", "p_uses", "trial", 0.9),
		e.fact("Acme", "p_uses", "Chat", 0.9)
	where := func() [3]string {
		return [3]string{store.Str(e.row(named), "property_id"), store.Str(e.row(said), "property_id"),
			store.Str(e.row(left), "property_id")}
	}
	res := must(e.r.HumanOps(e.ctx, []registry.Op{{"op": "split", "source": "p_uses", "into": into(
		map[string]any{"id": "p_pays", "label": "pays for"}, map[string]any{"id": "p_trial", "label": "trial"},
		map[string]any{"id": "p_was", "label": "looked at", "members": []any{named}})}}, "Ada", ""))
	failIf(t, len(res.Failed) > 0 || where() != [3]string{"p_was", "p_trial", "p_pays"}, "%v %v", res.Failed, where())
	failIf(t, res.Migration.Repointed != 3, "%+v", res.Migration)
	e.undo(res.ChangesetID)
	failIf(t, where() != [3]string{"p_uses", "p_uses", "p_uses"}, "after the undo %v", where())
	failIf(t, store.Str(e.row(left), "status") != "committed", "a fact is %v", e.row(left)["status"])
}

// TestSuggestedEntityIsMadeOnAcceptance suggests a fact about something the graph does not know.
func TestSuggestedEntityIsMadeOnAcceptance(t *testing.T) {
	e := suggestEnv(t)
	n := len(must(e.r.graph.Entities(e.ctx)))
	id := e.waiting("suggest_fact", `{"subject": "Globex", "subject_class": "account", "property": "seat count",
		"object": 40, "why": "their order form"}`)
	if len(must(e.r.graph.Entities(e.ctx))) != n {
		t.Fatal("the entity was made before anyone accepted it")
	}
	f := e.accept(id)
	s := must(e.r.graph.Entity(e.ctx, store.Str(f, "subject_id")))
	if store.Str(s, "name") != "Globex" || store.Str(f, "value_norm") != "40" {
		t.Errorf("%v %v", s, f)
	}
}

// TestReportsChangeTheFactOnlyWhenAccepted corrects, ends and removes a fact, and hands in a wrong answer.
func TestReportsChangeTheFactOnlyWhenAccepted(t *testing.T) {
	e := suggestEnv(t)
	plan, uses := e.fact("Acme", "p_sub", "Basic", 0.9), e.fact("Acme", "p_uses", "Alerts", 0.9)
	works := e.fact("Ann", "p_works", "Acme", 0.9)
	fix := e.waiting("report_wrong_answer", `{"fact_id": "`+plan+`", "correct_to": "Pro", "why": "wrong plan",
		"agent": "Scout", "quote": "Acme moved to Pro", "doc_id": "doc_1"}`)
	end := e.waiting("report_wrong_answer", `{"fact_id": "`+uses+`", "ended_on": "2026-05-01", "why": "switched off"}`)
	gone := e.waiting("report_wrong_answer", `{"fact_id": "`+works+`", "why": "another Ann"}`)
	answer := e.waiting("report_wrong_answer", `{"question": "Who runs Acme?", "answer": "Ann", "why": "it is Bo"}`)
	for _, id := range []string{plan, uses, works} {
		if st := store.Str(e.row(id), "status"); st != "committed" {
			t.Fatalf("a report made a fact %s", st)
		}
	}
	if l := must(e.r.SuggestionsList(e.ctx, "open", 0, 2)); l.Total != 4 || len(l.Items) != 2 {
		t.Errorf("page: %d of %d", len(l.Items), l.Total)
	}
	f := e.accept(fix)
	if store.Str(f, "object_id") != e.ids["Pro"] || store.Str(f, "origin") != "suggested" ||
		store.Str(e.row(plan), "status") != "rejected" {
		t.Errorf("corrected: %v", f)
	}
	if n := len(must(e.k.EvidenceFor(e.ctx, store.Str(f, "id")))); n != 2 {
		t.Errorf("the correction has %d quotes", n)
	}
	if f := e.accept(end); store.Str(f, "valid_to") != "2026-05-01" || store.Str(f, "status") != "superseded" {
		t.Errorf("ended: %v", f)
	}
	if f := e.accept(gone); store.Str(f, "status") != "rejected" {
		t.Errorf("removed: %v", f)
	}
	if f := e.accept(answer); f != nil {
		t.Errorf("an answer became a fact: %v", f)
	}
	if n := must(e.r.OpenSuggestions(e.ctx)); n != 0 {
		t.Errorf("%d left", n)
	}
}

// TestAcceptingBringsAnOlderFactBack accepts suggestions that say what an ended and a rejected fact said.
func TestAcceptingBringsAnOlderFactBack(t *testing.T) {
	e := suggestEnv(t)
	ended := e.fact("Acme", "p_uses", "Alerts", 0.9)
	if _, err := e.k.CloseValid(e.ctx, ended, "2026-05-01", "", ""); err != nil {
		t.Fatal(err)
	}
	args := `{"subject": "Acme", "property": "uses", "object": "Alerts", "why": "back on"}`
	if f := e.accept(e.waiting("suggest_fact", args)); store.Str(f, "id") != ended || store.Str(f, "status") !=
		"committed" || store.Str(f, "valid_to") != "" {
		t.Errorf("ended fact: %v", f)
	}
	no := e.fact("Ann", "p_works", "Acme", 0.9)
	if err := e.r.graph.RejectFact(e.ctx, no, "Dana", "other", ""); err != nil {
		t.Fatal(err)
	}
	args = `{"subject": "Ann", "property": "works for", "object": "Acme", "why": "her badge",
		"valid_from": "2026-01-01"}`
	if f := e.accept(e.waiting("suggest_fact", args)); store.Str(f, "id") != no || store.Str(f, "status") !=
		"committed" || store.Str(f, "valid_from") != "2026-01-01" {
		t.Errorf("rejected fact: %v", f)
	}
}

// TestPastValueKeepsTheCurrentOne accepts a value that held before the one that holds now.
func TestPastValueKeepsTheCurrentOne(t *testing.T) {
	e := suggestEnv(t)
	now := e.fact("Acme", "p_sub", "Pro", 0.9)
	from := store.Str(e.row(now), "valid_from")
	f := e.accept(e.waiting("suggest_fact", `{"subject": "Acme", "property": "subscribes to", "object": "Basic",
		"valid_from": "2019-01-01", "valid_to": "2020-01-01", "why": "an old invoice"}`))
	if store.Str(f, "status") != "superseded" || store.Str(f, "valid_to") != "2020-01-01" {
		t.Errorf("past value: %v (the current one starts %q, today is %s)", f, from, bitemporal.Today())
	}
	if st := store.Str(e.row(now), "status"); st != "committed" {
		t.Errorf("the current value is %s", st)
	}
}

// TestAgentsReadWhatIsWrong sends claims that cannot be taken and looks for words in the answer.
func TestAgentsReadWhatIsWrong(t *testing.T) {
	e := suggestEnv(t)
	acme := e.ids["Acme"]
	id := e.fact("Ann", "p_works", "Acme", 0.9)
	e.entity("Acme", "c_contact")
	for _, c := range []struct{ name, args, want string }{
		{"suggest_fact", `{"subject": "Ann", "property": "works for", "object": "Acme"}`, "say why"},
		{"suggest_fact", `{"subject": "Acme", "property": "uses", "object": "Alerts", "why": "x"}`, "several things"},
		{"suggest_fact", `{"subject": "Aler", "property": "uses", "object": "Pro", "why": "x"}`, "Did you mean ent_"},
		{"suggest_fact", `{"subject": "Ann", "property": "likes", "object": "Pro", "why": "x"}`, "it has works for"},
		{"suggest_fact", `{"subject": "Ann", "property": "uses", "object": "Pro", "why": "x"}`, "does not belong"},
		{"suggest_fact", `{"subject": "Ann", "property": "works for", "object": "Pro", "why": "x"}`,
			"points to the class account"},
		{"suggest_fact", `{"subject": "Ann", "property": "works for", "object": ["Pro"], "why": "x"}`,
			"one name or one"},
		{"suggest_fact", `{"subject": "Acme", "subject_class": "account", "property": "seat count", "object": "many",
			"why": "x"}`, "takes a value of type integer"},
		{"suggest_fact", `{"subject": "Hooli", "subject_class": "account", "property": "seat count", "object": 3,
			"valid_from": "2026-02-01", "valid_to": "2026-01-01", "why": "x"}`, "must be before"},
		{"suggest_fact", `{"subject": "Hooli", "subject_class": "account", "property": "seat count", "object": 3,
			"why": "x", "quote": "Acme has 3", "doc_id": "doc_1"}`, "not in that document"},
		{"suggest_fact", `{"subject": "Hooli", "subject_class": "account", "property": "seat count", "object": 3,
			"why": "x", "quote": "Acme has 3", "doc_id": "doc_9"}`, "no document has"},
		{"suggest_fact", `{"subject": "Hooli", "subject_class": "account", "property": "seat count", "object": 3,
			"why": "x", "quote": "Acme has 3", "doc_id": "doc_2"}`, `"waiting"`},
		{"suggest_fact", `{"subject": 7}`, "do not fit the tool"},
		{"report_wrong_answer", `{"why": "x"}`, "name the wrong fact"},
		{"report_wrong_answer", `{"why": "x", "fact_id": "ass_1"}`, "no fact has the id"},
		{"report_wrong_answer", `{"why": "x", "fact_id": "` + id + `", "ended_on": "soon"}`, "must be a day"},
		{"report_wrong_answer", `{"why": "x", "fact_id": "` + id + `", "ended_on": "2026-05-01", "correct_to": "Pro"}`,
			"never true"},
		{"report_wrong_answer", `{"why": "x", "fact_id": "` + id + `", "correct_to": "` + acme + `"}`,
			"says that already"},
		{"suggestion_status", `{"id": "sug_1"}`, "no suggestion has"},
		{"suggestion_status", ``, `"total":1`},
	} {
		b, _ := json.Marshal(e.call(c.name, c.args))
		if !strings.Contains(strings.ReplaceAll(string(b), `\"`, `"`), c.want) {
			t.Errorf("%s %s:\n%s\nwant %s", c.name, c.args, b, c.want)
		}
	}
	if _, err := (Toolset{R: e.r}).Call(e.ctx, "nope", nil); !errors.Is(err, tool.ErrNoTool) {
		t.Error(err)
	}
}

// TestNeighboursOfASuggestedValue checks which live values a person is shown next to a suggested one.
func TestNeighboursOfASuggestedValue(t *testing.T) {
	e := suggestEnv(t)
	now := e.fact("Acme", "p_sub", "Basic", 0.9)
	st := e.k.Store()
	must(st.Update(st.Acting(e.ctx, "agent", "population", "", false), knowledge.Assertions, expr.Eq("id", now), "",
		store.Row{"valid_from": "2026-06-01"}))
	for _, c := range []struct {
		dates           string
		replaces, later bool
	}{
		{`"valid_from": "2026-07-01"`, true, false},
		{`"valid_from": "2026-05-01"`, false, true},
		{`"valid_from": "2026-05-01", "valid_to": "2026-05-20"`, false, false},
		{`"valid_to": "2026-05-20"`, false, false},
	} {
		id := e.waiting("suggest_fact", `{"subject": "Acme", "property": "subscribes to", "object": "Pro",
			"why": "x", `+c.dates+`}`)
		for _, s := range must(e.r.SuggestionsList(e.ctx, "open", 0, 20)).Items {
			if s.ID == id && (len(s.Replaces) == 1 != c.replaces || s.FollowedBy != nil != c.later) {
				t.Errorf("%s: replaces %v, followed by %v", c.dates, s.Replaces, s.FollowedBy)
			}
		}
	}
}

// Tests of working as a team: roles and the team, discussion with
// mentions, assignment and ownership, the classic queue, conflicts, proposals and the quality report.

// TestConflictsInTheDataAreFoundAndSettled ports test_conflicts_in_the_data_are_found_and_settled.
func TestConflictsInTheDataAreFoundAndSettled(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	failIf(t, must(e.r.Conflicts(e.ctx))["values"] != 0, "no conflicts at first")
	second := e.fact("Acme Corp", "p_seats", "95", 0.6)
	e.entity("Acme Corp.", "c_plan")
	con := must(e.r.Conflicts(e.ctx))
	failIf(t, con["values"] != 1 || con["duplicates"] < 1, "conflicts %v", con)
	top := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact", Limit: 1, Order: "classic"})).Items[0]
	failIf(t, !slices.Contains(top.Reasons, "conflicts with another fact"), "top reasons %v", top.Reasons)
	_, failed, err := e.r.TagMany(e.ctx, []TagTarget{{"fact", facts[2]}}, "ACCEPTED", "Tom")
	failIf(t, err != nil || len(failed) > 0, "%v %v", failed, err)
	must(e.r.Tag(e.ctx, "fact", second, "REJECTED", "Tom"))
	failIf(t, must(e.r.Conflicts(e.ctx))["values"] != 0, "settled")
}

// TestAProposalIsVotedOnAndApplied ports test_a_proposal_is_discussed_voted_on_and_applied.
func TestAProposalIsVotedOnAndApplied(t *testing.T) {
	e := newEnv(t)
	e.world()
	e.team()
	before := must(e.reg.Ontology(e.ctx, "")).VersionString()
	ops := []registry.Op{{"op": "rename", "target": "c_plan", "label": "subscription plan"},
		{"op": "add_class", "label": "partner", "definition": "A company that resells our product.",
			"parent": "account"}}
	p, _ := must2(e.r.Propose(e.ctx, "Clearer plan name, and partners", "Sales asked.", ops, "Lena"))
	pid := store.Str(p, "id")
	_, _, err := e.r.Propose(e.ctx, "", "", ops, "Lena")
	failIf(t, !errors.Is(err, fault.ErrInvalid), "a proposal needs a title: %v", err)
	failIf(t, must(e.reg.Ontology(e.ctx, "")).VersionString() != before, "nothing changed yet")
	added := store.List(p, "ops")[1].(map[string]any)
	failIf(t, added["parent"] != "c_acc" || !strings.HasPrefix(store.Str(added, "id"), "cls_"),
		"label resolved, id fixed at proposal time: %v", added)
	_, _, err = e.r.Propose(e.ctx, "x", "", []registry.Op{{"op": "rename", "target": "nothing-like-this",
		"label": "x"}}, "Lena")
	failIf(t, err == nil, "an unknown target is refused")
	must(e.r.Vote(e.ctx, pid, "approve", "Tom"))
	must(e.r.Vote(e.ctx, pid, "changes", "George"))
	_, _, err = e.r.DecideProposal(e.ctx, pid, "withdraw", "", "Tom")
	failIf(t, !errors.Is(err, fault.ErrForbidden), "only its author can withdraw: %v", err)
	done, _ := must2(e.r.DecideProposal(e.ctx, pid, "apply", "agreed in standup", "Maria"))
	failIf(t, store.Str(done, "status") != "applied" || store.Str(done, "decided_by") != "Maria", "%v", done)
	o := must(e.reg.Ontology(e.ctx, ""))
	failIf(t, o.VersionString() == before || store.Str(done, "version_after") != o.VersionString(), "version")
	plan := o.Classes["c_plan"]
	failIf(t, plan.Label != "subscription plan" || !slices.Contains(plan.Aliases, "plan") || !plan.Locked,
		"renamed %v", plan)
	_, _, err = e.r.DecideProposal(e.ctx, pid, "apply", "", "Maria")
	failIf(t, err == nil || !strings.HasSuffix(err.Error(), "this proposal is already applied"), "%v", err)
	told := false
	for _, x := range must(e.r.Notifications(e.ctx, "Lena")) {
		told = told || strings.Contains(store.Str(x, "text"), "applied your proposal")
	}
	failIf(t, !told, "the author hears it was applied")
	d, _ := must2(e.r.Propose(e.ctx, "Call accounts clients", "", []registry.Op{{"op": "rename", "target": "c_acc",
		"label": "client org"}}, "Lena"))
	dec, _ := must2(e.r.DecideProposal(e.ctx, store.Str(d, "id"), "decline", "still needed", "Maria"))
	failIf(t, store.Str(dec, "status") != "declined", "%v", dec)
}

// TestAReplyToAReplyJoinsTheThread answers the second comment of a thread, which was resolved.
func TestAReplyToAReplyJoinsTheThread(t *testing.T) {
	e := newEnv(t)
	e.world()
	e.team()
	acme := e.ids["Acme Corp"]
	root := must(e.r.Comment(e.ctx, "entity", acme, "One", "", "Maria"))
	reply := must(e.r.Comment(e.ctx, "entity", acme, "Two", store.Str(root, "id"), "Tom"))
	must(e.r.Resolve(e.ctx, store.Str(root, "id"), true, "Maria"))
	must(e.r.Comment(e.ctx, "entity", acme, "Three", store.Str(reply, "id"), "George"))
	th := must(e.r.Threads(e.ctx, acme))
	failIf(t, len(th) != 1 || len(th[0].Comments) != 3 || th[0].Resolved, "threads %v", th)
	_, err := e.r.Comment(e.ctx, "entity", e.ids["Globex"], "Elsewhere", store.Str(reply, "id"), "George")
	failIf(t, !errors.Is(err, fault.ErrNotFound), "a thread of another target: %v", err)
}

// TestThePastShowsNoClosedAssignment reads the queue at a past point while an assignment is waiting to be closed.
func TestThePastShowsNoClosedAssignment(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	e.team()
	must(e.r.Assign(e.ctx, []TagTarget{{"fact", facts[0]}, {"fact", facts[1]}}, "Tom", "", "Maria"))
	must(e.r.Tag(e.ctx, "fact", facts[0], "ACCEPTED", "Tom"))
	past := store.WithView(e.ctx, bitemporal.Point{TxAt: store.Now()})
	must(e.r.WorkQueue(past, QueueQuery{Order: "classic"}))
	open := must(e.r.OpenAssignments(past))
	failIf(t, len(open) != 1 || store.Str(open[0], "target_id") != facts[1], "open %v", open)
	n := must(e.r.Store().Count(e.ctx, Assignments, expr.Eq("status", "open")))
	failIf(t, n != 2, "looking at the past closed an assignment")
}

// TestARefusedChangeCannotBeEdited checks that an edit verdict on a refused change teaches no rule.
func TestARefusedChangeCannotBeEdited(t *testing.T) {
	e := newEnv(t)
	for _, kind := range []string{"lock_conflict", "planned_conflict"} {
		id := e.openItem(kind, "c_plan", map[string]any{"op": map[string]any{"op": "rename", "target": "c_plan",
			"label": "tier"}})
		_, _, err := e.r.DecideItem(e.ctx, id, "edit", "Maria", "", EditIn{})
		failIf(t, !errors.Is(err, fault.ErrInvalid), "%s: %v", kind, err)
		failIf(t, store.Str(must(e.r.Item(e.ctx, id)), "status") != "open", "%s stays open", kind)
	}
	failIf(t, len(must(e.r.ActiveRules(e.ctx, "rejected_op"))) != 0, "a rule was taught")
}

// must2 is must for calls with two results.
func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// Tests of the checkup and of facts that need a fresh look.

// problems are the problems of the checkup by kind and element.
func (e *env) problems() map[string]*Problem {
	e.t.Helper()
	out := map[string]*Problem{}
	for _, p := range must(e.r.Checkup(e.ctx)).Items {
		out[p.Kind+" "+p.ID] = p
	}
	return out
}

// applied applies the change of a problem and fails the test when a part of it is refused.
func (e *env) applied(p *Problem) {
	e.t.Helper()
	res := must(e.r.HumanOps(e.ctx, p.Ops, "Ada", p.Title))
	failIf(e.t, len(res.Failed) > 0 || res.Applied == 0, "%s: %v", p.Kind, res.Failed)
}

// TestTheCheckupFindsWhatTheFactsShow seeds one problem of each kind. Each names what is behind it, the change it
// offers settles it, and a small or mixed sample raises none.
func TestTheCheckupFindsWhatTheFactsShow(t *testing.T) {
	e := newEnv(t)
	failIf(t, len(e.problems()) != 0, "an empty graph has problems")
	e.change(registry.Op{"op": "add_class", "id": "c_org", "label": "organization"},
		registry.Op{"op": "set_parent", "target": "c_acc", "parent": "c_org"},
		registry.Op{"op": "add_class", "id": "c_partner", "label": "partner", "parent": "c_org"},
		registry.Op{"op": "add_property", "id": "p_tier", "kind": "data", "label": "tier", "domain": "c_org",
			"range": "string", "cardinality": "one"},
		registry.Op{"op": "add_property", "id": "p_state", "kind": "data", "label": "state", "domain": "c_org",
			"range": "enum", "enum_values": []any{"new"}, "cardinality": "one"},
		registry.Op{"op": "add_property", "id": "p_boss", "kind": "object", "label": "reports to",
			"domain": "c_contact", "range": "c_contact"},
		registry.Op{"op": "add_property", "id": "p_owner", "kind": "object", "label": "owned by", "domain": "c_acc",
			"range": "c_acc"})
	e.entity("SSO", "c_feat")
	for i := range 24 {
		acc := fmt.Sprintf("Account %02d", i)
		e.entity(acc, "c_acc")
		e.entity(fmt.Sprintf("Partner %02d", i), "c_partner")
		e.fact(acc, "p_tier", []string{"gold", "Silver"}[i%2], 0.9)
		if i < 12 {
			e.fact(acc, "p_seats", strconv.Itoa(i), 0.9)
		} else {
			e.fact(acc, "p_uses", "SSO", 0.9)
		}
	}
	for i := range 12 {
		who := fmt.Sprintf("Person %02d", i)
		e.entity(who, "c_contact")
		first := e.fact(who, "p_works", fmt.Sprintf("Account %02d", i), 0.9)
		must(e.k.AddEvidence(e.ctx, "assertion", first, knowledge.Span{DocID: "doc_2", End: 2, Quote: "so"}))
	}
	for i := range 5 {
		id := e.fact(fmt.Sprintf("Account %02d", i), "p_owner", fmt.Sprintf("Partner %02d", i), 0.9)
		must(e.k.Store().Update(e.ctx, knowledge.Assertions, expr.Eq("id", id), "", store.Row{"status": "pending"}))
	}
	for i := range 3 {
		id := e.fact(fmt.Sprintf("Account %02d", i), "p_state", "Paused", 0.9)
		must(e.k.Store().Update(e.ctx, knowledge.Assertions, expr.Eq("id", id), "", store.Row{"status": "pending"}))
	}

	got := e.problems()
	for _, want := range []string{twoKinds + " c_acc", oneValue + " p_works", shortList + " p_tier",
		narrower + " p_tier", wider + " p_owner", missingValue + " p_state"} {
		failIf(t, got[want] == nil, "%s is not found in %v", want, basic.SortedKeys(got))
	}
	failIf(t, len(got) != 6, "found %v", basic.SortedKeys(got))
	kinds := got[twoKinds+" c_acc"]
	failIf(t, len(kinds.Parts[0].Members) != 12 || len(kinds.Parts[1].Members) != 12 || len(kinds.Ops) != 0,
		"the parts %+v", kinds.Parts)
	failIf(t, !strings.Contains(got[shortList+" p_tier"].Why, "“gold”") || len(got[wider+" p_owner"].Examples) != 4,
		"%+v", got[shortList+" p_tier"])

	key := kinds.Key
	rule := must(e.r.SetAside(e.ctx, key, "Ada"))
	failIf(t, e.problems()[twoKinds+" c_acc"] != nil, "it is shown again")
	failIf(t, must(e.r.SetAside(e.ctx, key, "Ada")) != rule, "it is set aside twice")
	e.ok(e.r.DeactivateRule(e.ctx, rule))
	_, err := e.r.SetAside(e.ctx, "no such key", "Ada")
	failIf(t, !errors.Is(err, fault.ErrNotFound), "an unknown problem: %v", err)
	_, err = e.r.SetAside(access.WithPrincipal(e.ctx, access.Principal{Kind: "agent"}), key, "Bot")
	failIf(t, err == nil, "an agent set a problem aside")

	for _, p := range got {
		if len(p.Ops) > 0 {
			e.applied(p)
		}
	}
	left := e.problems()
	failIf(t, len(left) != 1 || left[twoKinds+" c_acc"] == nil, "left %v", basic.SortedKeys(left))
}

// TestWhatIsPhasedOutAsksToGo waits until nothing is left or the day has come, and then offers the merge.
func TestWhatIsPhasedOutAsksToGo(t *testing.T) {
	e := suggestEnv(t)
	e.fact("Acme", "p_sub", "Basic", 0.9)
	e.change(registry.Op{"op": "add_property", "id": "p_plan", "kind": "object", "label": "is on plan",
		"domain": "c_acc", "range": "c_plan", "cardinality": "one"},
		registry.Op{"op": "phase_out", "target": "p_sub", "reason": "It says the same.", "use": "p_plan",
			"until": "2999-01-01"})
	failIf(t, len(e.problems()) != 0, "too early: %v", e.problems())
	out := e.call("suggest_fact", `{"subject":"Acme","property":"subscribes to","object":"Pro","why":"The call says so",
		"quote":"Acme moved to Pro in March"}`)
	failIf(t, !strings.Contains(fmt.Sprint(out), "is on plan"), "an agent filed under it: %v", out)
	e.change(registry.Op{"op": "phase_out", "target": "p_sub", "reason": "It says the same.", "use": "p_plan",
		"until": "2020-01-01"})
	p := e.problems()[leaving+" p_sub"]
	failIf(t, p == nil || p.Count != 1, "its day has come: %+v", p)
	e.applied(p)
	failIf(t, len(e.problems()) != 0, "merged and still there")
}

// TestAnOldValueComesBackToTheQueue lets a value stay good for 30 days. A confirmed one comes back after that, and
// confirming it again takes it off for as long.
func TestAnOldValueComesBackToTheQueue(t *testing.T) {
	e := suggestEnv(t)
	past := store.Backdated(e.ctx, "population", "2026-01-05T10:00:00.000000+00:00")
	now := e.ctx
	e.ctx = past
	id := e.fact("Acme", "p_sub", "Basic", 0.9)
	other := e.fact("Acme", "p_uses", "Alerts", 0.9)
	e.ok(e.r.tagFact(e.ctx, id, "ACCEPTED", "Ada"))
	e.ok(e.r.tagFact(e.ctx, other, "ACCEPTED", "Ada"))
	e.ctx = now
	queued := func() *QueueItem {
		for _, it := range must(e.r.WorkQueue(e.ctx, QueueQuery{Limit: 100})).Items {
			failIf(t, it.ID == other, "a value that is good for ever is asked about")
			if it.ID == id {
				return it
			}
		}
		return nil
	}
	failIf(t, queued() != nil, "a confirmed fact is in the queue")
	e.change(registry.Op{"op": "set_good_for", "target": "p_sub", "days": 30.0})
	it := queued()
	failIf(t, it == nil || !strings.HasPrefix(it.Reasons[0], "nothing has confirmed it for "), "queued %+v", it)
	only := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: Aged}))
	failIf(t, only.Aged != 1 || only.Total != 1 || only.Items[0].ID != id, "asked for what is past its time: %+v", only)
	e.ok(e.r.tagFact(e.ctx, id, "ACCEPTED", "Ada"))
	failIf(t, queued() != nil, "confirmed today and asked about")
}
