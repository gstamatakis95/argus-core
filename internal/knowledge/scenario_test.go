// The port of evals/knowledge.py: a small knowledge base with planted duplicates, contradictions and summaries, the
// three passes run over it and every gate checked, with the counts the first version run gives.

package knowledge

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
