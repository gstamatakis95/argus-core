// Tests of the options and of Reflect on the dated world. A scripted generator takes the place of the model.

package ask_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search/searchtest"
)

// planQ is the question these tests ask.
const planQ = "Which plan is Juniper Retail on?"

// turn is one reply of the scripted model: it sees the last message and calls a tool.
type turn func(last string) (string, map[string]any)

// scripted plays turns, and the last one again when there are no more.
type scripted struct {
	turns []turn
	seen  []*gatewayv1.GenerateRequest
	last  []string
}

// Generate plays the next turn.
func (g *scripted) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	msgs := r.GetMessages()
	last := ""
	for _, p := range msgs[len(msgs)-1].GetContent() {
		last += p.GetText() + p.GetToolResult().GetContent()
	}
	g.seen, g.last = append(g.seen, r), append(g.last, last)
	name, args := g.turns[min(len(g.seen), len(g.turns))-1](last)
	in, err := structpb.NewStruct(args)
	if err != nil {
		return nil, err
	}
	return &gatewayv1.GenerateResponse{Model: "fake", StopReason: "tool_use", Usage: &gatewayv1.Usage{InputTokens: 100,
		OutputTokens: 10, CostUsd: 0.001}, Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_ToolUse{
		ToolUse: &gatewayv1.ToolUse{Id: fmt.Sprint("u", len(g.seen)), Name: name, Input: in}}}}}, nil
}

// call is a turn that calls a tool whatever it sees.
func call(name string, args map[string]any) turn {
	return func(string) (string, map[string]any) { return name, args }
}

// says is an answer with one statement of a kind.
func says(kind string, sources ...any) map[string]any {
	return map[string]any{"enough": true, "statements": []any{map[string]any{"text": "It is so.", "kind": kind,
		"sources": sources}}}
}

// reflectOn asks with Reflect and a scripted model.
func reflectOn(t *testing.T, env *searchtest.Env, a *ask.Asker, req ask.Request, turns ...turn) (*ask.Answer,
	*scripted) {
	t.Helper()
	g := &scripted{turns: turns}
	a.Loop = agentloop.Loop{Gen: g}
	req.Reflect = true
	if req.Today.IsZero() {
		req.Today = today
	}
	out, err := a.Ask(env.Ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	return out, g
}

// logic is a reasoner that has one thing to say, resting on the facts it is given.
type logic struct{ facts []string }

// Inferred says it.
func (l logic) Inferred(context.Context, string, bitemporal.Point, int) ([]ask.Inference, error) {
	return []ask.Inference{{ID: "x", Text: "Juniper Retail is a customer", Reason: "by the ontology",
		FactIDs: l.facts}}, nil
}

// kindsOf counts the citations of an answer by kind.
func kindsOf(a *ask.Answer) map[string]int {
	out := map[string]int{}
	for _, c := range a.Citations {
		out[c.Kind]++
	}
	return out
}

// reflected asks with a model that searches twice, is corrected once and answers. It returns the steps too.
func reflected(t *testing.T) (*ask.Answer, *scripted, string) {
	t.Helper()
	env, a := open(t)
	var steps []string
	watch := ask.Watch{Read: func(r ask.Read) {
		if tool, ok := r["tool"].(string); ok {
			steps = append(steps, fmt.Sprint(r["round"], " ", tool))
		}
	}}
	out, g := reflectOn(t, env, a, ask.Request{Question: planQ, Watch: watch},
		call("search_facts", map[string]any{"query": "seats", "entity": "Juniper Retail"}),
		call("read_around", map[string]any{"source": 1}),
		call("answer", says("stated", 999)),
		call("answer", map[string]any{"enough": false, "statements": []any{
			map[string]any{"text": "Juniper Retail is on Summit [2].", "kind": "stated", "sources": []any{2, 2}},
			map[string]any{"text": "It grew.", "kind": "concluded", "sources": []any{1, 2}},
			map[string]any{"text": "Why is not known.", "kind": "missing", "sources": []any{}}}}))
	return out, g, strings.Join(steps, ", ")
}

// TestReflect ends with statements that are marked and numbered anew.
func TestReflect(t *testing.T) {
	out, _, _ := reflected(t)
	if out.Writer != "model" || out.Answer != "Juniper Retail is on Summit [1]. It grew [2] [1]. Why is not known." {
		t.Errorf("answer by %s: %s (%s)", out.Writer, out.Answer, out.WriterNote)
	}
	if out.Status != "partial" || len(out.Citations) != 2 || out.Citations[1].N != 2 || len(out.Statements) != 3 ||
		out.Statements[1].Kind != "concluded" || !slices.Equal(out.Statements[1].Sources, []int{2, 1}) {
		t.Errorf("status %s, statements %+v, %d citations", out.Status, out.Statements, len(out.Citations))
	}
}

// TestReflectFollowsGuidance tells the model what people say about answers, or about another text when one is named.
func TestReflectFollowsGuidance(t *testing.T) {
	env, a := open(t)
	env.Ctx = kset.WithOverrides(env.Ctx, &settingsv1.Settings{Guidance: &settingsv1.Guidance{
		Answers:   &settingsv1.Guide{Text: new("Answer in Greek.")},
		Documents: &settingsv1.Guide{Text: new("One page.")}}})
	for want, part := range map[string]*guidance.Part{"Answer in Greek.": nil, "One page.": guidance.Documents} {
		_, g := reflectOn(t, env, a, ask.Request{Question: planQ, Guide: part}, call("answer", says("stated", 1)))
		if got := g.seen[0].GetSystem(); !strings.Contains(got, want) || !strings.Contains(got, "`concluded`") {
			t.Errorf("without %q the model is told %s", want, got)
		}
	}
}

// TestReflectSteps shows the model every kind of source, and records its steps and what they cost.
func TestReflectSteps(t *testing.T) {
	out, g, steps := reflected(t)
	if out.Rounds != 4 || out.InputTokens != 400 || out.OutputTokens != 40 || out.CostUSD < 0.0039 {
		t.Errorf("paid: %d rounds, %d and %d tokens, $%v", out.Rounds, out.InputTokens, out.OutputTokens, out.CostUSD)
	}
	if want := "0 first_look, 1 search_facts, 2 read_around, 3 answer, 4 answer"; steps != want {
		t.Errorf("steps: %v", steps)
	}
	if !strings.Contains(g.last[0], "] passage | ") ||
		!strings.Contains(g.last[0], "summary of what is on record") ||
		!strings.Contains(g.last[1], "Found again: [11]") || !strings.Contains(g.last[3], "source 999") {
		t.Errorf("the model read: %s / %s / %s", g.last[0], g.last[1], g.last[3])
	}
}

// TestReflectKeepsRules leaves the rules answer when the model gives none, and asks no model for a name with two
// meanings or when there is none.
func TestReflectKeepsRules(t *testing.T) {
	env, a := open(t)
	out, g := reflectOn(t, env, a, ask.Request{Question: planQ, Options: ask.Options{Rounds: 1}},
		call("search_facts", map[string]any{"query": "plan"}))
	if out.Writer != "rules" || !strings.Contains(out.Answer, "**Summit**") || out.WriterNote == "" ||
		out.CostUSD == 0 {
		t.Errorf("no answer: %s %q %q", out.Writer, out.Answer, out.WriterNote)
	}
	if n := len(g.seen[1].GetTools()); n != 1 {
		t.Errorf("after the last round the model still has %d tools", n)
	}
	a.Loop = nil
	req := ask.Request{Question: planQ, Today: today, Options: ask.Options{Reflect: true}}
	out, err := a.Ask(env.Ctx, req)
	if k := kindsOf(out); err != nil || out.Writer != "rules" || k["fact"] == 0 || k["passage"] == 0 ||
		k["summary"] == 0 || !strings.Contains(out.WriterNote, "No model is configured") {
		t.Errorf("without a model: %v %v %q", err, k, out.WriterNote)
	}
}

// TestReflectHoldsTheTimes finds nothing learned after the moment asked about, whatever the model asks for.
func TestReflectHoldsTheTimes(t *testing.T) {
	env, a := open(t)
	look := []turn{call("search_facts", map[string]any{"query": "Juniper Retail plan seats"}),
		call("read_entity", map[string]any{"entity": "Juniper Retail"}),
		call("search_passages", map[string]any{"query": "Juniper Retail"}), call("answer", says("missing"))}
	now, _ := reflectOn(t, env, a, ask.Request{Question: planQ}, look...)
	past, g := reflectOn(t, env, a, ask.Request{Question: planQ, KnownAt: "2026-03-01"}, look...)
	if seen(now) <= seen(past) {
		t.Errorf("as much was found then as now: %d and %d", seen(past), seen(now))
	}
	if !strings.Contains(g.last[0], "Only what was known at") {
		t.Errorf("the model is not told: %s", g.last[0])
	}
	day, _ := reflectOn(t, env, a, ask.Request{Question: planQ, World: "2026-03-01"},
		call("read_entity", map[string]any{"entity": "Juniper Retail"}), call("answer", says("missing")))
	for _, s := range sourcesOf(day) {
		f, err := a.B.Explorer().Fact(env.Ctx, s)
		if err != nil || f == nil {
			continue
		}
		if string(f.ValidFrom) > "2026-03-01" || f.ValidTo != "" && string(f.ValidTo) <= "2026-03-01" {
			t.Errorf("found on that day: %s from %s to %s", s, f.ValidFrom, f.ValidTo)
		}
	}
}

// seen counts the sources that the steps of an answer brought.
func seen(a *ask.Answer) int {
	return len(sourcesOf(a))
}

// sourcesOf are the ids of the sources the tools brought.
func sourcesOf(a *ask.Answer) []string {
	var out []string
	for _, r := range a.Stats.Reads {
		if r["round"] != 0 && r["sources"] != nil {
			for _, x := range strings.Split(fmt.Sprintf("%+v", r["sources"]), "ID:")[1:] {
				id, _, _ := strings.Cut(x, " ")
				out = append(out, id)
			}
		}
	}
	return out
}

// aboutJuniper asks what is known about one customer.
func aboutJuniper(t *testing.T, env *searchtest.Env, a *ask.Asker, o ask.Options) *ask.Answer {
	t.Helper()
	out, err := a.Ask(env.Ctx, ask.Request{Question: "What do we know about Juniper Retail?", Today: today, Options: o})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestOptions changes what a quick answer rests on, one option at a time.
func TestOptions(t *testing.T) {
	env, a := open(t)
	on, off := true, false
	get := func(o ask.Options) *ask.Answer { return aboutJuniper(t, env, a, o) }
	plain := get(ask.Options{})
	a.Infer = logic{facts: []string{plain.Citations[0].ID}}
	if again := get(ask.Options{}); again.Answer != plain.Answer || len(plain.Citations) != 4 {
		t.Errorf("without options: %d citations", len(plain.Citations))
	}
	if k := kindsOf(get(ask.Options{MaxFacts: 3})); k["fact"] != 3 {
		t.Errorf("three facts at most: %v", k)
	}
	k := kindsOf(get(ask.Options{Passages: &on, Summaries: &on, Inferred: &on, MaxPassages: 2}))
	if k["passage"] != 2 || k["summary"] != 1 || k["inferred"] != 1 {
		t.Errorf("every kind: %v", k)
	}
	if k := kindsOf(get(ask.Options{Facts: &off})); k["fact"] != 0 || k["passage"] == 0 {
		t.Errorf("no facts: %v", k)
	}
	for _, c := range get(ask.Options{Pending: &off, MinConfidence: 0.9}).Citations {
		if c.CitedFact != nil && (c.State == "pending" || c.Confidence < 0.9) {
			t.Errorf("ruled out and cited: %+v", c.CitedFact)
		}
	}
	a.Infer = logic{facts: []string{"gone"}}
	if k := kindsOf(get(ask.Options{Inferred: &on})); k["inferred"] != 0 {
		t.Errorf("follows from a fact the answer may not use: %v", k)
	}
}

// TestOptionsRefused refuses what makes no sense.
func TestOptionsRefused(t *testing.T) {
	env, a := open(t)
	off := false
	for want, o := range map[string]ask.Options{"goes up to 200": {MaxFacts: 201}, "goes up to 20": {Rounds: 21},
		"between 0 and 1": {MinConfidence: 2}, "to rest on": {Facts: &off, Passages: &off},
		"unknown search recipe": {Recipe: "x"}, "x": {Reranker: "x"}} {
		_, err := a.Ask(env.Ctx, ask.Request{Question: planQ, Today: today, Options: o})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	if err := new(ask.Options).Choose([]string{"rumours"}, true); !errors.Is(err, fault.ErrInvalid) {
		t.Errorf("unknown source: %v", err)
	}
}

// TestTokenBudget shows a model fewer sources when tokens are short, and leaves the answer to rules when they are out.
func TestTokenBudget(t *testing.T) {
	env, a := open(t)
	ask1 := func(tokens int) (*ask.Answer, *fakeGen) {
		g := &fakeGen{reply: map[string]any{"answer": "Summit [1].", "enough": true}}
		a.Gen = g
		out, err := a.Ask(env.Ctx, ask.Request{Question: planQ, Today: today, Mode: "model",
			Options: ask.Options{Tokens: tokens}})
		if err != nil {
			t.Fatal(err)
		}
		return out, g
	}
	size := func(g *fakeGen) int {
		return agentloop.Tokens(g.seen[0].GetSystem() + g.seen[0].GetMessages()[0].GetContent()[0].GetText())
	}
	_, free := ask1(0)
	_, tight := ask1(1600)
	if a, b := size(free), size(tight); b >= a || b+int(tight.seen[0].GetMaxTokens()) > 1600 {
		t.Errorf("read %d without a budget, %d and may write %d with one", a, b, tight.seen[0].GetMaxTokens())
	}
	if out, g := ask1(300); out.Writer != "rules" || len(g.seen) > 0 || !strings.Contains(out.WriterNote, "too small") {
		t.Errorf("too small: %s, %d requests, %q", out.Writer, len(g.seen), out.WriterNote)
	}
	out, g := reflectOn(t, env, a, ask.Request{Question: planQ, Options: ask.Options{Tokens: 500}},
		call("answer", says("stated", 1)))
	if out.Writer != "rules" || len(g.seen) > 0 || out.WriterNote == "" {
		t.Errorf("reflect, too small: %s, %d requests, %q", out.Writer, len(g.seen), out.WriterNote)
	}
	out, g = reflectOn(t, env, a, ask.Request{Question: planQ, Options: ask.Options{Tokens: 5000}},
		call("search_facts", map[string]any{"query": "seats"}), call("answer", says("stated", 1)))
	if out.Writer != "model" || len(g.seen) == 0 {
		t.Errorf("reflect: %s, %d requests, %q", out.Writer, len(g.seen), out.WriterNote)
	}
}
