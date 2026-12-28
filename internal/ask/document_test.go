// Tests of writing sections of live documents, and of live documents as a source, on the dated world.

package ask_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// plans is the section these tests write.
var plans = ask.Part{Document: "Juniper Retail", About: "What we know about Juniper Retail", Title: "Plan",
	Asks: "Which plan Juniper Retail is on and since when", Others: []string{"People"}}

// write writes the section at the day of the tests.
func write(t *testing.T, a *ask.Asker, ctx context.Context, req ask.Request) *ask.Written {
	t.Helper()
	req.Today = today
	out, err := a.Write(ctx, req, plans)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRulesWriteASection lists facts with their sources, those that hold first.
func TestRulesWriteASection(t *testing.T) {
	env, a := open(t)
	out := write(t, a, env.Ctx, ask.Request{Mode: "rules"})
	if out.Writer != "rules" || len(out.Statements) == 0 || len(out.Statements) != len(out.Citations) {
		t.Fatalf("%+v", out)
	}
	earlier := false
	for i, x := range out.Statements {
		over := strings.Contains(x.Text, "Earlier: ")
		if earlier && !over {
			t.Errorf("what holds comes after what is over: %s", x.Text)
		}
		earlier = earlier || over
		if len(x.Sources) != 1 || x.Sources[0] != out.Citations[i].N || !strings.Contains(x.Text, "Juniper") {
			t.Errorf("statement %+v", x)
		}
	}
	if long := write(t, a, env.Ctx, ask.Request{Mode: "rules", KnownAt: "2001-01-01"}); len(long.Citations) != 0 ||
		long.Statements[0].Kind != "missing" {
		t.Errorf("before anything was known: %+v", long)
	}
}

// TestASectionIsComparedWithoutAModel finds the same marks again, and the cited sources by their ids.
func TestASectionIsComparedWithoutAModel(t *testing.T) {
	env, a := open(t)
	req := ask.Request{Mode: "rules", Today: today}
	out := write(t, a, env.Ctx, req)
	again, err := a.Look(env.Ctx, req, plans)
	if err != nil || !reflect.DeepEqual(again, out.Read) || len(again) == 0 {
		t.Fatalf("%d marks, then %d, %v", len(out.Read), len(again), err)
	}
	cited := []ask.Mark{{Kind: "fact", ID: "gone"}, {Kind: "passage", ID: "x", Docs: []string{"gone"}}}
	n := 0
	for _, m := range out.Read {
		if m.Kind == "fact" || m.Kind == "passage" {
			cited, n = append(cited, m), n+1
		}
	}
	stand, err := a.Standing(env.Ctx, req, cited)
	if err != nil || len(stand) != n {
		t.Fatalf("%d of %d stand, %v", len(stand), n, err)
	}
	for _, m := range stand {
		for _, was := range cited {
			if m.ID == was.ID && m.Kind == was.Kind && m.Sum != was.Sum {
				t.Errorf("%s has another mark without a change", m.ID)
			}
		}
	}
}

// TestAModelWritesASection gives the model the description, the old text and the sources, and keeps what it cites.
func TestAModelWritesASection(t *testing.T) {
	env, a := open(t)
	g := &scripted{turns: []turn{call("search_facts", map[string]any{"query": "seats"}),
		call("answer", says("stated", 2))}}
	a.Loop = agentloop.Loop{Gen: g}
	p := plans
	p.Before = "It was on Basecamp."
	out, err := a.Write(env.Ctx, ask.Request{Mode: "model", Today: today}, p)
	if err != nil {
		t.Fatal(err)
	}
	if out.Writer != "model" || out.Model != "fake" || out.Failed != nil || out.CostUSD == 0 ||
		len(out.Citations) != 1 || out.Citations[0].N != 1 || len(out.Read) < 2 {
		t.Errorf("%+v", out)
	}
	for _, want := range []string{p.About, p.Asks, "People", p.Before, "Sources so far:\n[1]"} {
		if !strings.Contains(g.last[0], want) {
			t.Errorf("the model was not told %q", want)
		}
	}
}

// TestGuidanceForDocuments tells the model how documents should read, in the place of the standard text.
func TestGuidanceForDocuments(t *testing.T) {
	plain := ask.StepPrompt(t.Context(), "document").System
	greek := kset.WithOverrides(t.Context(), &settingsv1.Settings{Guidance: &settingsv1.Guidance{
		Documents: &settingsv1.Guide{Text: new("In Greek."), Replace: new(true)}}})
	own := ask.StepPrompt(greek, "document").System
	const standard = "new to the subject"
	if !strings.Contains(plain, standard) || strings.Contains(own, standard) || !strings.Contains(own, "In Greek.") {
		t.Errorf("without guidance:\n%s\n\nwith guidance:\n%s", plain, own)
	}
}

// TestMissingIsSearchedFor sends an answer back once that calls something missing without a search.
func TestMissingIsSearchedFor(t *testing.T) {
	env, a := open(t)
	g := &scripted{turns: []turn{call("answer", says("missing"))}}
	a.Loop = agentloop.Loop{Gen: g}
	out, err := a.Write(env.Ctx, ask.Request{Mode: "model", Today: today}, plans)
	if err != nil || out.Failed != nil || len(g.seen) != 2 || !strings.Contains(g.last[1], "without a search") {
		t.Errorf("%d rounds, %v, %+v", len(g.seen), err, out)
	}
}

// busy is a model that never answers.
type busy struct{ err error }

// Generate fails.
func (b busy) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	return nil, b.err
}

// TestAModelThatFailsLeavesTheRules writes by rules and says why, and whether to try again.
func TestAModelThatFailsLeavesTheRules(t *testing.T) {
	env, a := open(t)
	for _, err := range []error{&llmgateway.Transient{Err: errors.New("busy")}, errors.New("no credit")} {
		a.Loop = agentloop.Loop{Gen: busy{err}}
		out := write(t, a, env.Ctx, ask.Request{Mode: "model"})
		var passing *llmgateway.Transient
		if out.Writer != "rules" || out.Failed == nil || len(out.Citations) == 0 ||
			ask.Passing(out.Failed) != errors.As(err, &passing) {
			t.Errorf("%v: %+v", err, out)
		}
	}
}

// shelf is a set of written sections.
type shelf []ask.WrittenSection

// Sections returns them.
func (s shelf) Sections(context.Context, string) ([]ask.WrittenSection, error) { return s, nil }

// TestDocumentsAreASource starts Reflect from the sections that fit, with the statements the options allow.
func TestDocumentsAreASource(t *testing.T) {
	env, a := open(t)
	fact := ""
	for _, c := range write(t, a, env.Ctx, ask.Request{Mode: "rules"}).Citations {
		if c.CitedFact != nil {
			fact = c.ID
		}
	}
	a.Docs = shelf{
		{ID: "d1/a", Name: "Customers, Juniper", Lines: []ask.WrittenLine{
			{Text: "Juniper Retail is on a plan.", Facts: []string{fact}},
			{Text: "They like it.", Other: true},
			{Text: "Gone.", Facts: []string{"gone"}}}},
		{ID: "d2/a", Name: "Weather", Lines: []ask.WrittenLine{{Text: "It rains.", Other: true}}}}
	get := func(o ask.Options, valid string) string {
		t.Helper()
		o.Reflect = true
		out, err := a.Ask(env.Ctx, ask.Request{Question: planQ, Today: today, Mode: "rules", Options: o,
			ValidAt: valid})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range out.Citations {
			if c.Kind == "document" {
				return c.ID + " " + c.Text
			}
		}
		return ""
	}
	off := false
	for want, got := range map[string]string{
		"d1/a Juniper Retail is on a plan. They like it.": get(ask.Options{}, ""),
		"d1/a Juniper Retail is on a plan.":               get(ask.Options{Passages: &off}, ""),
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got := get(ask.Options{Documents: &off}, "") + get(ask.Options{}, "2026-03-01"); got != "" {
		t.Errorf("ruled out and cited: %q", got)
	}
	out, g := reflectOn(t, env, a, ask.Request{Question: planQ}, call("answer", says("stated", 1)))
	if len(g.last) == 0 || !strings.Contains(g.last[0], "from the document \"Customers, Juniper\"") {
		t.Errorf("the model does not see the document: %+v", out)
	}
	for _, m := range write(t, a, env.Ctx, ask.Request{Mode: "rules"}).Read {
		if m.Kind == "document" {
			t.Error("a live document rests on a live document")
		}
	}
}
