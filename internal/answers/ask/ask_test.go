// Tests of ask on the dated world: every recorded answer (tests/test_ask.py questions, the starter
// questions and their follow-ups) compared field by field on the rules path, and the starter questions.

package ask_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1/askv1connect"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search/searchtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// expected is the part of the first version's answers file the ask tests read.
type expected struct {
	Today       string           `json:"today"`
	Suggestions []map[string]any `json:"suggestions"`
	Cases       []struct {
		Q   string         `json:"q"`
		Kw  map[string]any `json:"kw"`
		Out map[string]any `json:"out"`
	} `json:"cases"`
}

// open loads the world and binds an asker to it.
func open(t *testing.T) (*searchtest.Env, *ask.Asker) {
	t.Helper()
	env := searchtest.Load(t)
	svc := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library})
	b, err := svc.For(env.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	return env, &ask.Asker{B: b}
}

// requestOf is a recorded case as a request.
func requestOf(q string, kw map[string]any, today time.Time) ask.Request {
	r := ask.Request{Question: q, Today: today, Mode: "rules"}
	str := func(k string) string { v, _ := kw[k].(string); return v }
	strs := func(k string) []string {
		var out []string
		xs, _ := kw[k].([]any)
		for _, x := range xs {
			out = append(out, x.(string))
		}
		return out
	}
	r.ValidAt, r.TxAt, r.World, r.KnownAt = str("valid_at"), str("tx_at"), str("world"), str("known_at")
	r.CtxEntities, r.CtxProperties = strs("ctx_entities"), strs("ctx_properties")
	return r
}

// normal is a value as JSON reads it back.
func normal(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// diff lists the paths where two JSON values differ.
func diff(path string, a, b any, out *[]string) {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		names := make([]string, 0, len(keys))
		for k := range keys {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			diff(path+"."+k, am[k], bm[k], out)
		}
		return
	}
	al, aok := a.([]any)
	bl, bok := b.([]any)
	if aok && bok && len(al) == len(bl) {
		for i := range al {
			diff(fmt.Sprintf("%s[%d]", path, i), al[i], bl[i], out)
		}
		return
	}
	if !reflect.DeepEqual(a, b) {
		*out = append(*out, fmt.Sprintf("%s: got %s, recorded %s", path, short(a), short(b)))
	}
}

// short writes a value in at most 400 characters.
func short(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 400 {
		return string(b[:400]) + "…"
	}
	return string(b)
}

// TestAnswersMatchTheRecording asks every recorded question and compares the whole answer but its timings.
func TestAnswersMatchTheRecording(t *testing.T) {
	env, a := open(t)
	var exp expected
	searchtest.ReadJSON(t, "expected.json", &exp)
	today, _ := time.Parse("2006-01-02", exp.Today)
	for i, c := range exp.Cases {
		got, err := a.Ask(env.Ctx, requestOf(c.Q, c.Kw, today))
		if err != nil {
			t.Errorf("#%d %q: %v", i, c.Q, err)
			continue
		}
		g := normal(t, got).(map[string]any)
		st := g["stats"].(map[string]any)
		delete(st, "took_ms")
		delete(st, "reads")
		delete(st, "engine")
		var out []string
		diff("", g, c.Out, &out)
		if len(out) > 0 {
			t.Errorf("#%d %q %v:\n  %s", i, c.Q, c.Kw, strings.Join(out, "\n  "))
		}
	}
}

// TestNamesInOtherAlphabets asks about names with accents, in another case and misspelt.
func TestNamesInOtherAlphabets(t *testing.T) {
	env, a := open(t)
	class := env.Schema.ActiveClasses()[0].ID
	for _, n := range []string{"Θεσσαλονίκη", "Γιώργος Παπαδόπουλος", "Café Zürich"} {
		if _, err := env.K.AddEntity(env.Ctx, knowledge.NewEntity{ClassID: class, Name: n}); err != nil {
			t.Fatal(err)
		}
	}
	for q, name := range map[string]string{"What do you know about Θεσσαλονίκη?": "Θεσσαλονίκη",
		"What do you know about ΘΕΣΣΑΛΟΝΙΚΗ?": "Θεσσαλονίκη", "Tell me about Θεσσαλονικι": "Θεσσαλονίκη",
		"Tell me about παπαδοπουλος": "Γιώργος Παπαδόπουλος", "Tell me about cafe zurich": "Café Zürich"} {
		out, err := a.Ask(env.Ctx, ask.Request{Question: q, Mode: "rules"})
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := json.Marshal(out); !strings.Contains(string(b), `"name":"`+name+`"`) {
			t.Errorf("%s: %s is not in the answer: %s", q, name, b)
		}
	}
}

// TestSuggestionsMatchTheRecording compares the starter questions.
func TestSuggestionsMatchTheRecording(t *testing.T) {
	env, a := open(t)
	var exp expected
	searchtest.ReadJSON(t, "expected.json", &exp)
	got, err := a.Suggestions(env.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	diff("", normal(t, got.Questions), normal(t, exp.Suggestions), &out)
	if len(out) > 0 {
		t.Error(strings.Join(out, "\n"))
	}
}

// Tests of reading the time of a question (tests/test_ask.py: the time expressions land on the right axis).

// today is the fixed day of the first version's tests.
var today = time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

// TestTimeExpressionsLandOnTheRightAxis mirrors test_time_expressions_land_on_the_right_axis.
func TestTimeExpressionsLandOnTheRightAxis(t *testing.T) {
	cases := []struct {
		q     string
		valid map[string]string
		known string
	}{
		{"Which plan was Acme on in March?", map[string]string{"from": "2026-03-01", "to": "2026-04-01"}, ""},
		{"Which plan was Acme on last March?", map[string]string{"from": "2026-03-01", "to": "2026-04-01"}, ""},
		{"Which plan was Acme on in January 2025?", map[string]string{"from": "2025-01-01", "to": "2025-02-01"}, ""},
		{"How many seats did Acme have on 1 March 2026?", map[string]string{"at": "2026-03-01"}, ""},
		{"How many seats did Acme have on March 3rd, 2026?", map[string]string{"at": "2026-03-03"}, ""},
		{"seats on 2026-03-01", map[string]string{"at": "2026-03-01"}, ""},
		{"What was Acme's plan at the end of Q2?", map[string]string{"at": "2026-06-30"}, ""},
		{"What was Acme's plan before June 2026?", map[string]string{"at": "2026-05-31"}, ""},
		{"What was Acme's plan two weeks ago?", map[string]string{"at": "2026-12-03"}, ""},
		{"What was Acme's plan yesterday?", map[string]string{"at": "2026-12-16"}, ""},
		{"What did we believe last March about Acme's plan?", nil, "2026-03-31T23:59:59.999999+00:00"},
		{"What did we know on 1 April 2026?", nil, "2026-04-01T23:59:59.999999+00:00"},
		{"What did the system say in Q1 about Acme?", nil, "2026-03-31T23:59:59.999999+00:00"},
		{"In April, what did we believe Acme's plan was in February?",
			map[string]string{"from": "2026-02-01", "to": "2026-03-01"}, "2026-04-30T23:59:59.999999+00:00"},
		{"Acme may upgrade, which plan is it on?", nil, ""},
	}
	for _, c := range cases {
		got := ask.ReadTime(c.q, today)
		valid := map[string]string{}
		if v := got.Valid; v != nil {
			valid = map[string]string{"at": string(v.At), "from": string(v.From), "to": string(v.To)}
			maps.DeleteFunc(valid, func(_, x string) bool { return x == "" })
		}
		if !maps.Equal(valid, c.valid) {
			t.Errorf("%q: valid %v, want %v", c.q, valid, c.valid)
		}
		known := ""
		if got.Known != nil {
			known = string(got.Known.At)
		}
		if known != c.known {
			t.Errorf("%q: known %q, want %q", c.q, known, c.known)
		}
	}
}

// TestIntentsAndExplicitNow mirrors test_intents_and_explicit_now.
func TestIntentsAndExplicitNow(t *testing.T) {
	got := ask.ReadTime("What did we learn since June 2026?", today)
	if got.Intent != "changes" || !strings.HasPrefix(string(got.Known.From), "2026-06-01") {
		t.Errorf("learn since June: %v", got)
	}
	if ask.ReadTime("How did Acme's seat count change over time?", today).Intent != "history" {
		t.Error("change over time is history")
	}
	if now := ask.ReadTime("Which plan is Acme on today?", today).Valid; now == nil || now.At != "" ||
		now.Label != "now" {
		t.Error("today is an explicit now")
	}
}

// TestWhatNew tells a question about what our knowledge gained from one about something new in the world.
func TestWhatNew(t *testing.T) {
	for q, want := range map[string]string{"What is new since June 2026?": "changes", "What's new?": "changes",
		"What new facts came in last week?": "changes", "What new plan did Acme choose in June 2026?": "lookup",
		"What new hobby did Ann take up?": "lookup"} {
		if got := ask.ReadTime(q, today).Intent; got != want {
			t.Errorf("%q is read as %s, not %s", q, got, want)
		}
	}
}

// TestPeriodsOfAQuestion reads ranges between two times, a few units back or ahead, the end of a time and a month in
// digits, takes a verb for no month and "have" for no belief, and says which time it could not read.
func TestPeriodsOfAQuestion(t *testing.T) {
	const march = "2026-03-01"
	for _, c := range []struct{ q, from, to, at, known string }{
		{q: "Which plan was Acme on between March and May?", from: march, to: "2026-06-01"},
		{q: "Which plan was Acme on from November to January?", from: "2025-11-01", to: "2026-02-01"},
		{q: "Which plan was Acme on from January to March 2025?", from: "2025-01-01", to: "2025-04-01"},
		{q: "Which plans did Acme use between 2023 and 2025?", from: "2023-01-01", to: "2026-01-01"},
		{q: "Which plan was Acme on at the end of 2025?", at: "2025-12-31"},
		{q: "Which plan was Acme on since the end of March 2026?", from: "2026-03-31"},
		{q: "What happened in early 2025?", from: "2025-01-01", to: "2025-05-01"},
		{q: "What happened in late 2025?", from: "2025-09-01", to: "2026-01-01"},
		{q: "Which plan was Acme on in early Q2?", from: "2026-04-01", to: "2026-05-01"},
		{q: "Which plan was Acme on in late March 2026?", from: "2026-03-22", to: "2026-04-01"},
		{q: "Which plan was Acme on from late 2024 to early 2025?", from: "2024-09-01", to: "2025-05-01"},
		{q: "Which plan was Acme on by late 2025?", at: "2025-12-31"},
		{q: "What did we learn in early March 2026?", known: "2026-03-01T00:00:00.000000+00:00 " +
			"2026-03-10T23:59:59.999999+00:00"},
		{q: "Which calls did Acme have in the last 3 months?", from: "2026-09-17"},
		{q: "Which contracts end next year?", from: "2027-01-01", to: "2028-01-01"},
		{q: "Which plan was Acme on in 2026-03?", from: march, to: "2026-04-01"},
		{q: "Which plan did we have in March 2026?", from: march, to: "2026-04-01"},
		{q: "Which of the 2 may have changed plans?"},
		{q: "What did we learn between March and April 2026?", known: "2026-03-01T00:00:00.000000+00:00 " +
			"2026-04-30T23:59:59.999999+00:00"},
	} {
		got := ask.ReadTime(c.q, today)
		var from, to, at, known string
		if v := got.Valid; v != nil {
			from, to, at = string(v.From), string(v.To), string(v.At)
		}
		if k := got.Known; k != nil {
			known = string(k.From) + " " + string(k.At)
		}
		if from != c.from || to != c.to || at != c.at || known != c.known {
			t.Errorf("%q: from %q to %q at %q, known %q", c.q, from, to, at, known)
		}
		if len(got.Unread) > 0 {
			t.Errorf("%q: %q was not read", c.q, got.Unread)
		}
	}
	if got := ask.ReadTime("Which plan was Acme on in the winter of 2025?", today); len(got.Unread) == 0 {
		t.Errorf("nothing says that the winter was not read: %+v", got)
	}
}

// Tests of writing sections of live documents, and of live documents as a source, on the dated world.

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

// Tests of the options and of Reflect on the dated world. A scripted generator takes the place of the model.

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

// Tests of the model writer's guard with a fake generator (no model, no network), the agent tools against the
// contract snapshot, and the service over Connect.

// fakeGen answers every generate call with one reply, or fails.
type fakeGen struct {
	reply map[string]any
	err   error
	seen  []*gatewayv1.GenerateRequest
}

// Generate records the request and answers it.
func (g *fakeGen) Generate(_ context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.seen = append(g.seen, req)
	if g.err != nil {
		return nil, g.err
	}
	st, err := structpb.NewStruct(g.reply)
	if err != nil {
		return nil, err
	}
	return &gatewayv1.GenerateResponse{Structured: st, Model: "fake", Usage: &gatewayv1.Usage{CostUsd: 0.0004}}, nil
}

// wrote is a model's answer with one statement and the numbers of its sources.
func wrote(text string, sources ...any) map[string]any {
	return map[string]any{"enough": true, "statements": []any{map[string]any{"text": text, "sources": sources}}}
}

// seatsQ is the question the writer tests ask.
const seatsQ = "How many seats did Juniper Retail have on 1 March 2026?"

// askModel asks with a model writer.
func askModel(t *testing.T, env *searchtest.Env, a *ask.Asker, g *fakeGen, q string) *ask.Answer {
	t.Helper()
	a.Gen = g
	out, err := a.Ask(env.Ctx, ask.Request{Question: q, Today: today, Mode: "model"})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestModelWordingIsKeptWhenItCitesTheGivenFacts mirrors the first half of
// test_model_wording_is_kept_only_when_it_cites_the_given_facts.
func TestModelWordingIsKeptWhenItCitesTheGivenFacts(t *testing.T) {
	env, a := open(t)
	askWith := func(g *fakeGen, q string) *ask.Answer { return askModel(t, env, a, g, q) }
	q := seatsQ
	good := &fakeGen{reply: map[string]any{"enough": true, "statements": []any{
		map[string]any{"text": "On 1 March 2026 Juniper Retail had **96** seats.", "sources": []any{1}},
		map[string]any{"text": "Today it has 112 【2†L1-L3】.", "sources": []any{}}}}}
	got := askWith(good, q)
	want := "On 1 March 2026 Juniper Retail had **96** seats [1]. Today it has 112 [2]."
	if got.Writer != "model" || got.Answer != want ||
		got.CostUSD != 0.0004 {
		t.Errorf("good wording: %v %q %v", got.Writer, got.Answer, got.CostUSD)
	}
	user := good.seen[0].GetMessages()[0].GetContent()[0].GetText()
	if good.seen[0].GetContext().GetStep() != "answer" ||
		!strings.Contains(user, "[1] Juniper Retail | seat count | 96 | held from 8 Feb 2026 until 5 Jun 2026") ||
		!strings.Contains(user, "today") || !strings.Contains(good.seen[0].GetSystem(), "Use only the numbers given") {
		t.Errorf("writer input: %s", user)
	}
}

// TestGuidanceOfAnswers tells the model what the namespace says about answers, in the place of the standard text.
func TestGuidanceOfAnswers(t *testing.T) {
	env, a := open(t)
	g := &fakeGen{reply: wrote("**96**.", 1)}
	askModel(t, env, a, g, seatsQ)
	env.Ctx = guidance.ForAnswer(env.Ctx, &settingsv1.Guide{Text: new("Answer in Greek."), Replace: new(true)})
	askModel(t, env, a, g, seatsQ)
	const standard, rule = "Write one to three short sentences", "Use only the numbers given"
	was, now := g.seen[0].GetSystem(), g.seen[1].GetSystem()
	if !strings.Contains(was, standard) || strings.Contains(now, standard) || !strings.Contains(now, rule) ||
		!strings.Contains(now, "Answer in Greek.") {
		t.Errorf("the prompt became %s", now)
	}
}

// forgetful answers without a source number at first, and keeps to the rules once it is reminded.
type forgetful struct{ fakeGen }

// Generate gives a number only when the request shows the answer that had none.
func (g *forgetful) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.reply = wrote("It had **96** seats.")
	if strings.Contains(req.GetMessages()[0].GetContent()[0].GetText(), "It had **96** seats.") {
		g.reply = wrote("It had **96** seats.", 1)
	}
	return g.fakeGen.Generate(ctx, req)
}

// TestModelIsRemindedToCite asks once more when an answer names no source, before rules write it.
func TestModelIsRemindedToCite(t *testing.T) {
	env, a := open(t)
	g := &forgetful{}
	a.Gen = g
	out, err := a.Ask(env.Ctx, ask.Request{Question: seatsQ, Today: today, Mode: "model"})
	if err != nil || out.Writer != "model" || !strings.Contains(out.Answer, "[1]") || len(g.seen) != 2 ||
		out.CostUSD != 0.0008 {
		t.Errorf("%v %v after %d calls, cost %v: %v", out.Writer, out.Answer, len(g.seen), out.CostUSD, err)
	}
}

// givesUp asks for more with its first answer and says nothing in the second.
type givesUp struct {
	fakeGen
	first map[string]any
}

// Generate answers the first request with what is given, and the rest with nothing.
func (g *givesUp) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.reply = map[string]any{"enough": false, "statements": []any{}}
	if len(g.seen) == 0 {
		g.reply = g.first
	}
	return g.fakeGen.Generate(ctx, req)
}

// TestAnEmptySecondDraft keeps the first draft when the second is empty, and says that nothing is on record when no
// draft answers a question that the rules did not understand either.
func TestAnEmptySecondDraft(t *testing.T) {
	env, a := open(t)
	const q = "Why is Juniper Retail unhappy with the onboarding?"
	some := wrote("It is slow.", 1)
	some["enough"], some["look_for"] = false, []any{"onboarding call", "complaint", "delay"}
	none := map[string]any{"enough": false, "statements": []any{}, "look_for": some["look_for"]}
	for _, c := range []struct {
		first        map[string]any
		text, status string
		cited        int
	}{{some, "It is slow [", "partial", 1}, {none, "Nothing on record answers this question.", "none", 0}} {
		a.Gen = &givesUp{first: c.first}
		out, err := a.Ask(env.Ctx, ask.Request{Question: q, Today: today, Mode: "model"})
		if err != nil || out.Writer != "model" || !strings.HasPrefix(out.Answer, c.text) || out.Status != c.status ||
			len(out.Citations) < c.cited || c.cited == 0 && len(out.Citations) > 0 {
			t.Errorf("%s %s %q, %d citations (%s): %v", out.Writer, out.Status, out.Answer, len(out.Citations),
				out.WriterNote, err)
		}
	}
	a.Gen = &givesUp{first: none}
	if out, err := a.Ask(env.Ctx, ask.Request{Question: seatsQ, Today: today, Mode: "model"}); err != nil ||
		out.Writer != "rules" || !strings.Contains(out.Answer, "**96**") {
		t.Errorf("what the rules understood is gone: %v %v", out, err)
	}
}

// TestAnAnswerAboutWhatIsMissing shows what a model says about the silence of the sources, without a source and as a
// partial answer. The same words are not shown when the model does not say that they are about that.
func TestAnAnswerAboutWhatIsMissing(t *testing.T) {
	env, a := open(t)
	reply := wrote("Probably not, nothing on record suggests it.")
	statement := reply["statements"].([]any)[0].(map[string]any)
	statement["absent"] = true
	const q = "Would Juniper Retail buy a yacht?"
	if out := askModel(t, env, a, &fakeGen{reply: reply}, q); out.Writer != "model" || out.Status != "partial" ||
		out.Answer != statement["text"] || len(out.Citations) > 0 {
		t.Errorf("%s %s %q (%s)", out.Writer, out.Status, out.Answer, out.WriterNote)
	}
	statement["absent"] = false
	if out := askModel(t, env, a, &fakeGen{reply: reply}, q); out.Answer == statement["text"] {
		t.Errorf("a statement without a source is shown: %q", out.Answer)
	}
}

// TestAStatementWithoutASourceIsLeftOut keeps what a model names a source for, or says is missing, and nothing else.
func TestAStatementWithoutASourceIsLeftOut(t *testing.T) {
	env, a := open(t)
	bare := map[string]any{"text": "Its owner is Elvis Presley.", "sources": []any{}}
	for text, first := range map[string]map[string]any{
		"It is on Summit":                    {"text": "It is on Summit.", "sources": []any{1}},
		"Nothing on record says who runs it": {"text": "Nothing on record says who runs it.", "absent": true},
	} {
		reply := map[string]any{"enough": true, "statements": []any{first, bare}}
		out := askModel(t, env, a, &fakeGen{reply: reply}, "What do we know about Juniper Retail?")
		if out.Writer != "model" || out.Status != "partial" || !strings.HasPrefix(out.Answer, text) ||
			strings.Contains(out.Answer, "Elvis") {
			t.Errorf("%s %s %q", out.Writer, out.Status, out.Answer)
		}
	}
}

// TestAWrongFirstDraft leaves the answer of the rules when the second draft is as wrong, or never comes.
func TestAWrongFirstDraft(t *testing.T) {
	env, a := open(t)
	bad := wrote("It is on Summit.", 99)
	bad["enough"], bad["look_for"] = false, []any{}
	for name, err := range map[string]error{"as wrong": nil, "never comes": errors.New("the provider is down")} {
		a.Gen = &failsLater{fakeGen: fakeGen{reply: bad}, then: err}
		out, err := a.Ask(env.Ctx, ask.Request{Question: "What do we know about Juniper Retail?", Today: today,
			Mode: "model"})
		if err != nil || out.Writer != "rules" || len(out.Citations) == 0 {
			t.Errorf("%s: %v %v", name, out, err)
		}
	}
}

// failsLater answers the first request, and fails those after it when it has an error for them.
type failsLater struct {
	fakeGen
	then error
}

// Generate answers with the reply and then sets the error.
func (g *failsLater) Generate(ctx context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	defer func() { g.err = g.then }()
	return g.fakeGen.Generate(ctx, r)
}

// TestModelWordingIsThrownAwayOtherwise mirrors the second half of
// test_model_wording_is_kept_only_when_it_cites_the_given_facts.
func TestModelWordingIsThrownAwayOtherwise(t *testing.T) {
	env, a := open(t)
	askWith := func(g *fakeGen, q string) *ask.Answer { return askModel(t, env, a, g, q) }
	q := seatsQ
	for _, bad := range []*fakeGen{{reply: wrote("It had 96 seats.", 99)},
		{reply: wrote("It had 96 seats.")}, {reply: map[string]any{}},
		{err: errors.New("budget $1.00 reached")}} {
		b := askWith(bad, q)
		if b.Writer != "rules" || !strings.Contains(b.Answer, "**96**") || b.WriterNote == "" {
			t.Errorf("bad wording kept: %v %v", b.Answer, b.WriterNote)
		}
	}
	a.Gen = nil
	n, err := a.Ask(env.Ctx, ask.Request{Question: "Which plan is Juniper Retail on?", Today: today, Mode: "model"})
	if err != nil || n.Writer != "rules" || !strings.Contains(n.WriterNote, "No model is configured") {
		t.Errorf("no model: %v %v", n.Writer, n.WriterNote)
	}
}

// TestModelAnswersFromPassages has no fact to go by: the model gets passages, may ask for more once, and the answer
// keeps the ones it cites, numbered from 1.
func TestModelAnswersFromPassages(t *testing.T) {
	env, a := open(t)
	g := &fakeGen{reply: wrote("They asked for it.", 20, 25)}
	g.reply["enough"], g.reply["look_for"] = false, []any{"seats", " "}
	out := askModel(t, env, a, g, "who is the ceo of acme")
	if out.Writer != "model" || out.Status != "partial" || out.Answer != "They asked for it [1] [2]." {
		t.Fatalf("%s %s %q (%s)", out.Writer, out.Status, out.Answer, out.WriterNote)
	}
	if len(out.Citations) != 2 || out.Citations[1].Kind != "passage" || out.Citations[1].N != 2 {
		t.Errorf("citations %+v", out.Citations)
	}
	user := g.seen[0].GetMessages()[0].GetContent()[0].GetText()
	if len(g.seen) > 2 || !strings.Contains(user, "] passage | ") || !strings.Contains(user, "Today: ") {
		t.Errorf("%d calls, input: %s", len(g.seen), user)
	}
	ctx := kset.WithOverrides(env.Ctx, &settingsv1.Settings{Ask: &settingsv1.Ask{Passages: proto.Int32(0)}})
	alone := &fakeGen{reply: g.reply}
	a.Gen = alone
	none, err := a.Ask(ctx, ask.Request{Question: "who is the ceo of acme", Today: today, Mode: "model"})
	if err != nil || strings.Contains(alone.seen[0].String(), "] passage | ") {
		t.Errorf("passages are off, yet the model got some: %v %v", none, err)
	}
}

// TestFactsBringTheirPassages has room for one passage in the settings. The passages that the facts were read from come
// with it, unless the question itself limits the passages.
func TestFactsBringTheirPassages(t *testing.T) {
	env, a := open(t)
	ctx := kset.WithOverrides(env.Ctx, &settingsv1.Settings{Ask: &settingsv1.Ask{Passages: proto.Int32(1)}})
	for most, few := range map[int]bool{0: false, 1: true} {
		g := &fakeGen{reply: wrote("x")}
		a.Gen = g
		if _, err := a.Ask(ctx, ask.Request{Question: "Which features do our customers use?", Today: today,
			Mode: "model", Options: ask.Options{MaxPassages: most}}); err != nil || len(g.seen) == 0 {
			t.Fatal(err, len(g.seen))
		}
		input := g.seen[0].GetMessages()[0].GetContent()[0].GetText()
		undated := strings.Contains(input, "January 0001")
		if n := strings.Count(input, "] passage | "); few != (n == 1) || undated {
			t.Errorf("at most %d: %d passages in %s", most, n, input)
		}
	}
}

// TestASecondSearchBringsFacts has a model that misses something: what it asks to look for is searched among the facts
// too, not only among the passages.
func TestASecondSearchBringsFacts(t *testing.T) {
	env, a := open(t)
	g := &fakeGen{reply: wrote("x")}
	g.reply["enough"], g.reply["look_for"] = false, []any{"Brightwater Energy seat count"}
	a.Gen = g
	if _, err := a.Ask(env.Ctx, ask.Request{Question: "Which plan is Juniper Retail on?", Today: today, Mode: "model",
		Options: ask.Options{MaxFacts: 2}}); err != nil || len(g.seen) < 2 {
		t.Fatalf("%d calls, %v", len(g.seen), err)
	}
	fact := "Brightwater Energy | seat count | 849"
	first, second := g.seen[0].GetMessages()[0].String(), g.seen[1].GetMessages()[0].String()
	if strings.Contains(first, fact) || !strings.Contains(second, fact) {
		t.Errorf("first %s\nsecond %s", first, second)
	}
}

// TestModelReadsPassages gives the model the passages found for a question no fact answers, and keeps those it cites.
func TestModelReadsPassages(t *testing.T) {
	env, a := open(t)
	q := "Why is Juniper Retail unhappy with the onboarding?"
	g := &fakeGen{reply: wrote("x")}
	rules := askModel(t, env, a, g, q)
	input := g.seen[0].GetMessages()[0].GetContent()[0].GetText()
	n := strings.Count(input, "] passage | ")
	if n == 0 || !strings.Contains(input, "(dated ") {
		t.Fatalf("no dated passages: %s", input)
	}
	if rules.Writer != "rules" || len(rules.Citations) >= strings.Count(input, "\n[") {
		t.Errorf("what the model read is cited though its answer was not kept: %d", len(rules.Citations))
	}
	last := citeOf(input)
	g = &fakeGen{reply: wrote("It is slow " + last + ".")}
	got := askModel(t, env, a, g, q)
	c := got.Citations[len(got.Citations)-1]
	if got.Writer != "model" || got.Status != "answered" || c.Kind != "passage" ||
		!strings.Contains(got.Answer, fmt.Sprintf("[%d]", c.N)) {
		t.Errorf("answer %q (%s), last citation %d %s", got.Answer, got.Status, c.N, c.Kind)
	}
}

// TestPassagesToldLater gives the model what was told after the day a question names, with the date of each passage. A
// day that a person set holds back what came later.
func TestPassagesToldLater(t *testing.T) {
	env, a := open(t)
	read := func(q, at string) int {
		g := &fakeGen{reply: wrote("x")}
		a.Gen = g
		if _, err := a.Ask(env.Ctx, ask.Request{Question: q, Today: today, Mode: "model", ValidAt: at,
			Options: ask.Options{Facts: proto.Bool(false), Passages: proto.Bool(true)}}); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, seen := range g.seen[:min(1, len(g.seen))] {
			n = strings.Count(seen.String(), "] passage | ")
		}
		return n
	}
	const q = "Why was Juniper Retail unhappy with the onboarding"
	all, named, set := read(q+"?", ""), read(q+" on 2 January 2024?", ""), read(q+"?", "2024-01-02")
	if all == 0 || named < all || set >= all {
		t.Errorf("%d passages without a day, %d with one in the question, %d with one set", all, named, set)
	}
}

// citeOf is the number of the last passage of a writer's input, in brackets.
func citeOf(input string) string {
	input = input[:strings.LastIndex(input, "] passage | ")]
	head, _, _ := strings.Cut(input[strings.LastIndex(input, "\n[")+1:]+"] ", " ")
	return head
}

// TestRefusals mirrors the validation of the ask route.
func TestRefusals(t *testing.T) {
	env, a := open(t)
	for q, want := range map[string]string{"  ": "ask a question",
		strings.Repeat("x", 2001): "the question is too long (2000 characters at most)"} {
		_, err := a.Ask(env.Ctx, ask.Request{Question: q})
		if !errors.Is(err, fault.ErrInvalid) || err.Error() != want {
			t.Errorf("%.10q: %v", q, err)
		}
	}
}

// TestAgentToolsMatchTheirSnapshot checks the tools against the first version's contract and calls each one.
func TestAgentToolsMatchTheirSnapshot(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "..", "contracts", "agent-tools.json"))
	if err != nil {
		t.Fatal(err)
	}
	var contract []ask.Tool
	if err := json.Unmarshal(b, &contract); err != nil {
		t.Fatal(err)
	}
	byName := map[string]ask.Tool{}
	for _, c := range contract {
		byName[c.Name] = c
	}
	for _, tool := range ask.Tools() {
		want, ok := byName[tool.Name]
		tool.Action = ""
		x, _ := json.Marshal(tool)
		y, _ := json.Marshal(want)
		if !ok || string(x) != string(y) {
			t.Errorf("%s differs from the contract", tool.Name)
		}
	}
}

// TestAgentToolsAnswer calls every tool on the dated world.
func TestAgentToolsAnswer(t *testing.T) {
	env, a := open(t)
	calls := map[string]string{"ask_graph": `{"question": "Which plan is Juniper Retail on?"}`,
		"search": `{"query": "summit"}`, "search_facts": `{"query": "seats"}`,
		"facts_as_of": `{"valid_at": "2026-03-10", "query": "juniper"}`, "search_entities": `{"query": "juniper"}`,
		"what_changed": `{"tx_from": "2026-06-01"}`, "facts_in_range": `{"valid_from": "2026-03-01"}`,
		"diff_points": `{"from_tx": "2026-03-01T00:00:00Z"}`}
	for name, args := range calls {
		out, err := a.Call(env.Ctx, name, []byte(args), nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if m, ok := out.(map[string]any); ok && m["error"] != nil {
			t.Errorf("%s: %v", name, m["error"])
		}
	}
	g, err := a.Call(env.Ctx, "ask_graph", []byte(`{"question": "Which plan is Juniper Retail on?"}`), nil)
	if err != nil || !strings.Contains(normal(t, g).(map[string]any)["answer"].(string), "**Summit**") {
		t.Errorf("ask_graph: %v %v", g, err)
	}
	ents, _ := a.Call(env.Ctx, "search_entities", []byte(`{"query": "juniper"}`), nil)
	eid := ents.([]any)[0].(map[string]any)["id"].(string)
	for _, name := range []string{"neighbours", "entity_timeline"} {
		out, err := a.Call(env.Ctx, name, []byte(`{"entity_id": "`+eid+`"}`), nil)
		if err != nil || out.(map[string]any)["error"] != nil {
			t.Errorf("%s: %v %v", name, out, err)
		}
	}
	nf, _ := a.Call(env.Ctx, "fact_history", []byte(`{"fact_id": "nope"}`), nil)
	if why, _ := nf.(map[string]any)["error"].(string); !strings.Contains(why, `No fact has the id "nope"`) {
		t.Errorf("fact_history of nothing: %v", nf)
	}
	if _, err := a.Call(env.Ctx, "sparql", nil, nil); !errors.Is(err, ask.ErrNoTool) {
		t.Errorf("unknown tool: %v", err)
	}
}

// TestService answers over Connect: the stream ends with the final answer, and the other calls work.
func TestService(t *testing.T) {
	env := searchtest.Load(t)
	svc := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library})
	calls := rpc.NewServer(nil)
	calls.Mount((&ask.Handler{S: svc, Loop: agentloop.Loop{Gen: &scripted{turns: []turn{
		call("answer", says("stated", 1))}}}}).Mount)
	mux := httptest.NewServer(calls.Mux)
	defer mux.Close()
	c := askv1connect.NewAskServiceClient(mux.Client(), mux.URL)
	st, err := c.Ask(env.Ctx, connect.NewRequest(&askv1.AskRequest{Question: "Which plan is Juniper Retail on?",
		Today: "2026-12-17"}))
	if err != nil {
		t.Fatal(err)
	}
	var final *askv1.Final
	for st.Receive() {
		final = st.Msg().GetFinal()
	}
	if st.Err() != nil || final == nil || !strings.Contains(final.GetAnswer(), "**Summit**") ||
		final.GetStatus() != "answered" || len(final.GetCitations()) == 0 || final.GetResultJson() == "" {
		t.Fatalf("final: %v %v", final, st.Err())
	}
	checkService(t, env, c)
	checkReflect(t, env, c)
}

// checkService checks the refusal of an empty question, the starter questions and the tools over Connect.
func checkService(t *testing.T, env *searchtest.Env, c askv1connect.AskServiceClient) {
	t.Helper()
	st, _ := c.Ask(env.Ctx, connect.NewRequest(&askv1.AskRequest{Question: ""}))
	for st.Receive() {
		t.Error("an empty question streamed")
	}
	if rpc.CodeOf(st.Err()) != connect.CodeInvalidArgument {
		t.Errorf("empty question: %v", st.Err())
	}
	sg, err := c.Suggest(env.Ctx, connect.NewRequest(&askv1.SuggestRequest{}))
	if err != nil || len(sg.Msg.GetQuestions()) < 6 {
		t.Errorf("suggest: %v %v", sg, err)
	}
	tl, err := c.ListTools(env.Ctx, connect.NewRequest(&askv1.ListToolsRequest{}))
	if err != nil || !slices.ContainsFunc(tl.Msg.GetTools(),
		func(x *askv1.Tool) bool { return x.GetName() == "ask_graph" }) {
		t.Errorf("tools: %v %v", tl, err)
	}
	ct, err := c.CallTool(env.Ctx, connect.NewRequest(&askv1.CallToolRequest{Name: "search_entities",
		ArgumentsJson: `{"query": "juniper"}`}))
	if err != nil || ct.Msg.GetIsError() || !strings.Contains(ct.Msg.GetResultJson(), "Juniper") {
		t.Errorf("call tool: %v %v", ct, err)
	}
}

// checkReflect asks over the service with options and Reflect, and reads the steps as they come.
func checkReflect(t *testing.T, env *searchtest.Env, c askv1connect.AskServiceClient) {
	t.Helper()
	off := false
	st, err := c.Ask(env.Ctx, connect.NewRequest(&askv1.AskRequest{Question: planQ, Today: "2026-12-17",
		Mode: askv1.AnswerMode_ANSWER_MODE_REFLECT, Include: &askv1.Include{Inferred: &off},
		Limits: &askv1.Limits{Facts: 5, Rounds: 3}, Ranking: &askv1.Ranking{Recipe: "diverse"}}))
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	var final *askv1.Final
	for st.Receive() {
		order = append(order, fmt.Sprintf("%T", st.Msg().GetE()))
		final = st.Msg().GetFinal()
	}
	if st.Err() != nil || final == nil {
		t.Fatalf("no answer: %v", st.Err())
	}
	if order[0] != "*askv1.AskEvent_Plan" || order[1] != "*askv1.AskEvent_Tool" {
		t.Errorf("events: %v", order)
	}
	if len(final.GetStatements()) != 1 || final.GetRounds() != 1 || final.GetInputTokens() != 100 ||
		final.GetStatements()[0].GetKind() != askv1.StatementKind_STATEMENT_KIND_STATED ||
		final.GetStatements()[0].GetCitations()[0] != 1 || final.GetCitations()[0].GetN() != 1 {
		t.Errorf("final: %v", final)
	}
}
