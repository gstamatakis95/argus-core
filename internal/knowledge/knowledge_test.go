// The port of tests/test_knowledge.py: name evidence, locked and suggest-mode resolution, the rule wording,
// model-mode contradictions with a fake judge, facts current again when what ended them is removed, summaries
// with history and a person's wording, contradiction items decided by a person, and the LLM judge against a fake
// generator.

package knowledge

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
