// Tests of the suggestions of agents: nothing changes before a person says yes, a yes does what the agent asked for and
// names the agent, a no keeps the suggestion away, and an agent is told what is wrong with a claim it cannot make.

package review

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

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

// TestSuggestedFactWaitsForAPerson follows one suggestion from the agent to the graph.
func TestSuggestedFactWaitsForAPerson(t *testing.T) {
	e := suggestEnv(t)
	old := e.fact("Acme", "p_sub", "Basic", 0.9)
	before := must(e.r.graph.Stamp(e.ctx))
	args := `{"subject": "acme", "property": "Subscribes to", "object": "Pro", "valid_from": "2026-03",
		"agent": "Scout", "why": "they said so", "quote": "Acme moved to Pro", "doc_id": "doc_1"}`
	id := e.waiting("suggest_fact", args)
	if after := must(e.r.graph.Stamp(e.ctx)); after != before {
		t.Fatal("a suggestion changed the graph")
	}
	if again := e.waiting("suggest_fact", args); again != id {
		t.Error("the same suggestion was kept twice")
	}
	l := must(e.r.SuggestionsList(e.ctx, "open", 0, 20))
	if l.Total != 1 || l.Items[0].Times != 2 || len(l.Items[0].Replaces) != 1 {
		t.Fatalf("list: %v", l.Items)
	}
	if ev := l.Items[0].Evidence; ev.Start != 18 || !ev.Checked {
		t.Errorf("evidence: %v", ev)
	}
	f := e.accept(id)
	if st := store.Str(e.row(old), "status"); st != "superseded" {
		t.Errorf("the old plan is %s", st)
	}
	e.movedToPro(f)
	e.settled(id, args, f)
}

// movedToPro checks the fact that the accepted suggestion made.
func (e *env) movedToPro(f store.Row) {
	t := e.t
	t.Helper()
	if store.Str(f, "status") != "committed" || store.Str(f, "origin") != "suggested" || !store.Bool(f, "locked") ||
		store.Str(f, "object_id") != e.ids["Pro"] || store.Str(f, "valid_from") != "2026-03-01" {
		t.Errorf("fact: %v", f)
	}
	if store.Str(store.Map(f, "features"), "suggested_by") != "Scout" {
		t.Errorf("the fact does not name the agent: %v", f["features"])
	}
}

// settled checks what an accepted suggestion leaves behind: its quote, its status, and that it cannot come again.
func (e *env) settled(id, args string, f store.Row) {
	t := e.t
	t.Helper()
	if tag := must(e.r.Tags(e.ctx))[store.Str(f, "id")]; tag != "ACCEPTED" {
		t.Errorf("tag %s", tag)
	}
	ev := must(e.k.EvidenceFor(e.ctx, store.Str(f, "id")))
	if len(ev) != 1 || store.Int(ev[0], "start") != 18 || store.Int(ev[0], "revision") != 2 {
		t.Errorf("evidence: %v", ev)
	}
	got := e.call("suggestion_status", `{"id": "`+id+`"}`)["items"].([]any)[0].(map[string]any)
	if got["status"] != "accepted" || got["fact_id"] != f["id"] {
		t.Errorf("status: %v", got)
	}
	if out := e.call("suggest_fact", args); out["status"] != "already_known" || out["fact_id"] != f["id"] {
		t.Errorf("again: %v", out)
	}
	if _, _, err := e.r.DecideSuggestion(e.ctx, id, "reject", "", "Dana"); !errors.Is(err, fault.ErrInvalid) {
		t.Errorf("a decided suggestion was decided again: %v", err)
	}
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

// TestRejectedSuggestionStaysAway rejects a suggestion, sees it refused when it comes back, and accepts it after all.
func TestRejectedSuggestionStaysAway(t *testing.T) {
	e := suggestEnv(t)
	wish := e.fact("Acme", "p_uses", "Alerts", 0.9)
	st := e.k.Store()
	must(st.Update(st.Acting(e.ctx, "agent", "population", "", false), knowledge.Assertions, expr.Eq("id", wish), "",
		store.Row{"assertion_status": "hypothetical"}))
	args := `{"subject": "Acme", "property": "uses", "object": "Alerts", "why": "seen in a demo"}`
	id := e.waiting("suggest_fact", args)
	before := must(e.r.graph.Stamp(e.ctx))
	if st, _, err := e.r.DecideSuggestion(e.ctx, id, "reject", "only a demo", "Dana"); err != nil || st != "rejected" {
		t.Fatal(st, err)
	}
	if must(e.r.graph.Stamp(e.ctx)) != before {
		t.Error("a rejection changed the graph")
	}
	if out := e.call("suggest_fact", args); out["status"] != "rejected" || out["note"] != "only a demo" {
		t.Errorf("came back: %v", out)
	}
	if f := e.accept(id); store.Str(f, "status") != "committed" {
		t.Errorf("fact: %v", f)
	}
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
