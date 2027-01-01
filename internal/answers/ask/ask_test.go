// Tests of ask on the dated world: every recorded answer compared field by field on the rules path, and the starter
// questions.

package ask_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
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
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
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

// Tests of reading the time of a question.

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
	for want, o := range map[string]ask.Options{"goes up to 500": {MaxFacts: 501},
		"groups goes up to 24": {Groups: 25}, "goes up to 20": {Rounds: 21},
		"between 0 and 1": {MinConfidence: 2}, "to rest on": {Facts: &off, Passages: &off},
		"unknown search recipe": {Ranking: &settingsv1.Ranking{Recipe: new("x")}},
		"search.reranker":       {Ranking: &settingsv1.Ranking{Reranker: new("x")}},
		"search.max_hops":       {Ranking: &settingsv1.Ranking{MaxHops: new(int32(7))}}} {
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

// TestService answers over Connect: the stream ends with the answer, and the other calls work.
func TestService(t *testing.T) {
	env := searchtest.Load(t)
	svc := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library})
	calls := rpc.NewServer(nil)
	calls.Mount((&ask.Handler{S: svc, Loop: agentloop.Loop{Gen: &scripted{turns: []turn{
		call("answer", says("stated", 1))}}}}).Calls()...)
	mux := httptest.NewServer(calls.Mux)
	defer mux.Close()
	c := askv1connect.NewAskServiceClient(mux.Client(), mux.URL)
	res, err := c.Ask(env.Ctx, connect.NewRequest(&askv1.AskRequest{Question: "Which plan is Juniper Retail on?",
		Today: "2026-12-17"}))
	if err != nil {
		t.Fatal(err)
	}
	if a := res.Msg; !strings.Contains(a.GetAnswer(), "**Summit**") || a.GetStatus() != "answered" ||
		len(a.GetCitations()) == 0 || a.GetInterpretation().GetEntities()[0].GetName() != "Juniper Retail" {
		t.Fatalf("answer: %v", a)
	}
	checkService(t, env, c)
	checkReflect(t, env, c)
}

// checkService checks the refusal of an empty question, the starter questions and the tools over Connect.
func checkService(t *testing.T, env *searchtest.Env, c askv1connect.AskServiceClient) {
	t.Helper()
	st, _ := c.Follow(env.Ctx, connect.NewRequest(&askv1.AskRequest{Question: ""}))
	for st.Receive() {
		t.Error("an empty question streamed")
	}
	if rpc.CodeOf(st.Err()) != connect.CodeInvalidArgument {
		t.Errorf("empty question: %v", st.Err())
	}
	sg, err := c.Suggest(env.Ctx, connect.NewRequest(&askv1.SuggestRequest{}))
	if err != nil || len(sg.Msg.GetQuestions()) < 6 || !sg.Msg.GetWriter().GetAvailable() {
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
	st, err := c.Follow(env.Ctx, connect.NewRequest(&askv1.AskRequest{Question: planQ, Today: "2026-12-17",
		Mode: "reflect", Include: &askv1.Include{Inferred: &off},
		Limits: &askv1.Limits{Facts: 5, Rounds: 3}, Ranking: &settingsv1.Ranking{Recipe: new("diverse")}}))
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	var final *askv1.Answer
	for st.Receive() {
		order = append(order, fmt.Sprintf("%T", st.Msg().GetE()))
		final = st.Msg().GetAnswer()
	}
	if st.Err() != nil || final == nil {
		t.Fatalf("no answer: %v", st.Err())
	}
	if order[0] != "*askv1.AskEvent_Reading" || order[1] != "*askv1.AskEvent_Read" {
		t.Errorf("events: %v", order)
	}
	if len(final.GetStatements()) != 1 || final.GetRounds() != 1 || final.GetInputTokens() != 100 ||
		final.GetStatements()[0].GetKind() != "stated" ||
		final.GetStatements()[0].GetSources()[0] != 1 || final.GetCitations()[0].GetN() != 1 {
		t.Errorf("final: %v", final)
	}
}

// byKind groups facts apart from passages, as far as it is asked for more than one group.
type byKind struct{ asked int }

// Group tells them apart by the speaker that passages begin with.
func (b *byKind) Group(_ context.Context, hits []ask.Hit, groups int) ([]int, [][]string, error) {
	b.asked = groups
	of := make([]int, len(hits))
	for i, h := range hits {
		if strings.Contains(h.Text, "Agent:") != strings.Contains(hits[0].Text, "Agent:") {
			of[i] = 1
		}
	}
	return of, [][]string{{"first", "words"}, {"second"}}[:1+slices.Max(of)], nil
}

// answered asks a question in a mode, as the API does.
func answered(ctx context.Context, t *testing.T, a *ask.Asker, q, mode string, o ask.Options) *ask.Answer {
	t.Helper()
	r := ask.Request{Question: q, Today: today, Options: o}
	if err := r.ReadMode(mode); err != nil {
		t.Fatal(err)
	}
	out, err := a.Ask(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// aboutAll is a question that names nothing on record.
const aboutAll = "What do the sources say about seats?"

// TestOverviewIsOffered offers an overview for a question that names nothing, and for no other.
func TestOverviewIsOffered(t *testing.T) {
	env, a := open(t)
	if plain := answered(env.Ctx, t, a, aboutAll, "", ask.Options{}); !plain.Broad || plain.Overview != nil {
		t.Errorf("a question about everything gets no offer of an overview: %+v", plain)
	}
	if named := answered(env.Ctx, t, a, planQ, "", ask.Options{}); named.Broad {
		t.Error("a question that names an entity is offered an overview")
	}
}

// TestOverview reads many sources for a question that names nothing, and shows all of them in groups.
func TestOverview(t *testing.T) {
	env, a := open(t)
	g := &byKind{}
	a.Groups = g
	out := answered(env.Ctx, t, a, aboutAll, "overview", ask.Options{Groups: 2})
	o := out.Overview
	if o == nil || out.Broad || g.asked != 2 || len(o.Groups) != 2 || o.Facts == 0 || o.Passages == 0 {
		t.Fatalf("the overview is %+v, asked for %d groups", o, g.asked)
	}
	for _, x := range out.Stats.Reads {
		if x["step"] == "hybrid search" && x["query"] != "seats seat count" {
			t.Errorf("it searched for %q, not for the subject and what the ontology calls it", x["query"])
		}
	}
	citesInOrder(t, out)
}

// TestOverviewLimits keeps to what a question asks for: how many sources, and which kinds.
func TestOverviewLimits(t *testing.T) {
	env, a := open(t)
	a.Groups = &byKind{}
	get := func(o ask.Options) *ask.Overview {
		return answered(env.Ctx, t, a, aboutAll, "overview", o).Overview
	}
	if less := get(ask.Options{MaxFacts: 2, MaxPassages: 2}); !less.More || less.Facts > 2 {
		t.Errorf("a short overview does not say that there is more: %+v", less)
	}
	off := false
	if only := get(ask.Options{Facts: &off}); only.Facts != 0 || only.Passages == 0 {
		t.Errorf("without facts the overview read %+v", only)
	}
}

// citesInOrder checks that the groups of an overview hold all of its sources, each once and in order.
func citesInOrder(t *testing.T, out *ask.Answer) {
	t.Helper()
	o := out.Overview
	at := 0
	for _, x := range o.Groups {
		if x.Facts+x.Passages != len(x.Citations) {
			t.Errorf("group %s counts %d and %d, and cites %d", x.Name, x.Facts, x.Passages, len(x.Citations))
		}
		for _, n := range x.Citations {
			if at++; n != at {
				t.Errorf("citation %d stands where %d is expected", n, at)
			}
		}
	}
	if at != len(out.Citations) || at != o.Facts+o.Passages {
		t.Errorf("%d sources in groups, %d cited, %d and %d counted", at, len(out.Citations), o.Facts, o.Passages)
	}
}

// TestOverviewOfTheUnknown says so when the sources do not have the words of a question.
func TestOverviewOfTheUnknown(t *testing.T) {
	env, a := open(t)
	out, err := a.Ask(env.Ctx, ask.Request{Question: "What do people say about penguins?", Today: today,
		Mode: "overview"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status == "answered" || !strings.Contains(out.Answer, "may not be covered") &&
		!strings.Contains(out.Answer, "say nothing") {
		t.Errorf("%s: %s", out.Status, out.Answer)
	}
}

// TestOverviewOfThePast cites nothing that was learned after the moment asked about.
func TestOverviewOfThePast(t *testing.T) {
	env, a := open(t)
	const then = "2026-04-15"
	out, err := a.Ask(env.Ctx, ask.Request{Question: "What do the sources say about seats?", Today: today,
		Mode: "overview", KnownAt: then})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Citations) == 0 {
		t.Fatal("nothing was known then")
	}
	for _, c := range out.Citations {
		if c.CitedFact != nil && string(c.LearnedAt)[:10] > then {
			t.Errorf("%s was learned on %s", c.Text, c.LearnedAt)
		}
	}
}

// graphThemes reads the themes of the test graph.
type graphThemes struct{ k *knowledge.Knowledge }

// Themes lists them.
func (g graphThemes) Themes(ctx context.Context, at bitemporal.Point, q knowledge.ThemeQuery) (*knowledge.ThemeList,
	error) {
	return g.k.ListThemes(store.WithView(ctx, at), q)
}

// Theme reports on one.
func (g graphThemes) Theme(ctx context.Context, at bitemporal.Point, id string) (*knowledge.ThemeReport, error) {
	return g.k.Theme(store.WithView(ctx, at), id)
}

// Within finds those of some entities.
func (g graphThemes) Within(ctx context.Context, at bitemporal.Point, level int, ids []string) (map[string]string,
	error) {
	return g.k.ThemesAt(store.WithView(ctx, at), level, ids)
}

// TestThemes answers from the groups of linked entities: with the facts found for the question, scored from 0 to 100,
// and with what the themes say when the question has no subject.
func TestThemes(t *testing.T) {
	env, a := open(t)
	a.Themes = graphThemes{env.K}
	for _, q := range []string{aboutAll, "What are the main themes?"} {
		out := answered(env.Ctx, t, a, q, "themes", ask.Options{})
		o := out.Overview
		if o == nil || len(o.Groups) == 0 || len(o.Levels) == 0 || o.Facts == 0 || o.Passages != 0 || out.Broad {
			t.Fatalf("%s: the themes are %+v, %v", q, o, out.Answer)
		}
		if g := o.Groups[0]; g.ThemeID == "" || g.Score != 100 || g.Size < 2 || g.Name == "" {
			t.Errorf("%s: the first theme is %+v", q, g)
		}
		citesInOrder(t, out)
	}
}

// TestThemesLimits keeps to the level and the number of themes that a question asks for, and refuses what makes no
// sense.
func TestThemesLimits(t *testing.T) {
	env, a := open(t)
	deep, below, off := 9, -1, false
	r := ask.Request{Question: "What are the main themes?", Today: today, Mode: "themes"}
	refused := func(o ask.Options) bool {
		r.Options = o
		_, err := a.Ask(env.Ctx, r)
		return errors.Is(err, fault.ErrInvalid)
	}
	if !refused(ask.Options{}) {
		t.Error("themes are read where there are none")
	}
	a.Themes = graphThemes{env.K}
	if !refused(ask.Options{Level: &below}) || !refused(ask.Options{Facts: &off}) {
		t.Error("a level below 0 or an answer without facts is taken")
	}
	out := answered(env.Ctx, t, a, r.Question, "themes", ask.Options{Level: &deep, Groups: 1})
	if o := out.Overview; len(o.Groups) != 1 || o.Level != len(o.Levels)-1 {
		t.Errorf("one theme of the finest level: %+v", o)
	}
}

// weigher stands in for a model that judges groups. Score is what a group gets, by its text. It rests each point on the
// first source of the group, and the answer on the sources of the best point.
type weigher struct {
	score   func(group string) int
	join    map[string]any // what it answers in the second stage, nil for the best point
	lies    bool           // it names a source that it was not given
	fails   string         // the step that fails
	slow    string         // the step that works until the time is over
	mu      sync.Mutex
	weighed []string // the groups it was shown
	joined  int
}

// Generate judges groups or writes the answer.
func (g *weigher) Generate(ctx context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	step, text := r.GetContext().GetStep(), r.GetMessages()[0].GetContent()[0].GetText()
	if step == g.slow {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if step == g.fails {
		return nil, errors.New("no")
	}
	first := func(s string) any {
		n, _ := strconv.Atoi(regexp.MustCompile(`\[(\d+)\]`).FindStringSubmatch(s)[1])
		return n
	}
	reply := g.join
	if step == "weigh" {
		points := []any{}
		for _, x := range strings.Split("\n"+text, "\nGroup ")[1:] {
			no, body, _ := strings.Cut(x, ": ")
			n, _ := strconv.Atoi(no)
			g.weighed = append(g.weighed, body)
			source := first(body)
			if g.lies {
				source = 9999
			}
			points = append(points, map[string]any{"group": n, "text": "Point of " + strings.Split(body, "\n")[0],
				"score": g.score(body), "sources": []any{source}})
		}
		reply = map[string]any{"points": points}
	} else {
		g.joined++
		if reply == nil {
			reply = wrote("All in all it is so.", first(text))
		}
	}
	st, err := structpb.NewStruct(reply)
	return &gatewayv1.GenerateResponse{Structured: st, Model: "fake",
		Usage: &gatewayv1.Usage{InputTokens: 100, OutputTokens: 10, CostUsd: 0.001}}, err
}

// judged asks with a stand-in for the model.
func judged(t *testing.T, mode string, g *weigher, o ask.Options) *ask.Answer {
	t.Helper()
	env, a := open(t)
	a.Gen, a.Groups, a.Themes, o.Judge = g, &byKind{}, graphThemes{env.K}, true
	return answered(env.Ctx, t, a, aboutAll, mode, o)
}

// always gives every group the same score.
func always(n int) func(string) int { return func(string) int { return n } }

// TestJudgedOverview has a model score the groups, drop one and write the answer from the best points.
func TestJudgedOverview(t *testing.T) {
	g := &weigher{}
	g.score = func(string) int { return 40 * (len(g.weighed) - 1) }
	out := judged(t, "overview", g, ask.Options{Groups: 2})
	o := out.Overview
	got := fmt.Sprint(out.Writer, " ", out.Model, " ", out.Status, " ", o.Weighed, len(o.Groups), g.joined, out.Rounds,
		" ", out.CostUSD)
	if got != "model fake answered 2 1 1 2 0.002" {
		t.Fatalf("%s: %q, %+v", got, out.Answer, o)
	}
	if x := o.Groups[0]; x.Score != 40 || fmt.Sprint(x.Points[0].Citations) != "[1]" ||
		out.Answer != "All in all it is so [1]." {
		t.Errorf("%q from %+v", out.Answer, x)
	}
	citesInOrder(t, out)
	if all := strings.Join(out.Notes, " "); strings.Contains(all, "No model") || !strings.Contains(all, "kept 1") {
		t.Errorf("the notes say %q", out.Notes)
	}
}

// nested puts one broad theme above those of the test graph.
type nested struct{ graphThemes }

// Themes lists the broad one, or those inside it.
func (n nested) Themes(ctx context.Context, at bitemporal.Point, q knowledge.ThemeQuery) (*knowledge.ThemeList,
	error) {
	level := q.Level
	q.Level = 0
	l, err := n.graphThemes.Themes(ctx, at, q)
	if err != nil {
		return nil, err
	}
	l.Levels = append([]int{1}, l.Levels...)
	if level == 0 {
		l.Items, l.Total = []knowledge.Theme{{ID: "all", Title: "All of it"}}, 1
	}
	return l, nil
}

// Theme reports on the broad one with the findings of the first inside it.
func (n nested) Theme(ctx context.Context, at bitemporal.Point, id string) (*knowledge.ThemeReport, error) {
	if id != "all" {
		return n.graphThemes.Theme(ctx, at, id)
	}
	l, err := n.graphThemes.Themes(ctx, at, knowledge.ThemeQuery{})
	if err != nil {
		return nil, err
	}
	t, err := n.graphThemes.Theme(ctx, at, l.Items[0].ID)
	t.ID, t.Title, t.Inside = "all", "All of it", l.Items
	return t, err
}

// Within finds everything in the broad one.
func (n nested) Within(ctx context.Context, at bitemporal.Point, level int, ids []string) (map[string]string, error) {
	if level > 0 {
		return n.graphThemes.Within(ctx, at, 0, ids)
	}
	out := map[string]string{}
	for _, id := range ids {
		out[id] = "all"
	}
	return out, nil
}

// TestJudgedThemes opens only the themes that help, and puts the finer ones in their place.
func TestJudgedThemes(t *testing.T) {
	env, a := open(t)
	a.Themes = nested{graphThemes{env.K}}
	get := func(level *int, score func(string) int) (*ask.Answer, *weigher) {
		g := &weigher{score: score}
		a.Gen = g
		return answered(env.Ctx, t, a, aboutAll, "themes", ask.Options{Judge: true, Level: level}), g
	}
	if out, g := get(nil, always(0)); out.Status != "none" || out.Overview != nil || len(g.weighed)+g.joined != 1 {
		t.Errorf("nothing helps, but it read %d themes and says %q", len(g.weighed), out.Answer)
	}
	out, g := get(nil, always(70))
	o := out.Overview
	if len(g.weighed) != 1+o.Levels[1] || o.Weighed != len(g.weighed) || o.Level != 1 || len(o.Groups) != o.Levels[1] {
		t.Errorf("%d themes were judged of levels %v, and %d kept", len(g.weighed), o.Levels, len(o.Groups))
	}
	citesInOrder(t, out)
	broad := func(text string) int {
		if strings.HasPrefix(text, "All of it") {
			return 50
		}
		return 0
	}
	if o := first(get(nil, broad)).Overview; len(o.Groups) != 1 || o.Groups[0].ThemeID != "all" {
		t.Errorf("only the broad theme helps, and it kept %+v", o.Groups)
	}
	level := 0
	if out, g := get(&level, always(70)); len(g.weighed) != 1 || len(out.Overview.Groups) != 1 {
		t.Errorf("one level was asked for, and %d themes were judged", len(g.weighed))
	}
}

// first is the first of two values.
func first[A, B any](a A, _ B) A { return a }

// TestJudgeFailures keeps the answer by rules when the model fails or makes up sources, and the best points when only
// the answer does not come.
func TestJudgeFailures(t *testing.T) {
	for name, c := range map[string]struct {
		g      *weigher
		o      ask.Options
		writer string
		says   string
	}{
		"no points":    {&weigher{score: always(50), fails: "weigh"}, ask.Options{}, "rules", "could not be used"},
		"small budget": {&weigher{score: always(50)}, ask.Options{Tokens: 10}, "rules", "token budget"},
		"no answer":    {&weigher{score: always(50), fails: "answer"}, ask.Options{}, "model", "best points"},
		"made up":      {&weigher{score: always(50), join: wrote("So.", 9999)}, ask.Options{}, "model", "did not keep"},
	} {
		out := judged(t, "overview", c.g, c.o)
		if out.Writer != c.writer || !strings.Contains(out.WriterNote, c.says) || len(out.Citations) == 0 {
			t.Errorf("%s: written by %s, %q", name, out.Writer, out.WriterNote)
		}
		citesInOrder(t, out)
	}
	if lied := judged(t, "overview", &weigher{score: always(50), lies: true}, ask.Options{}); lied.Status != "none" {
		t.Errorf("points without a source are believed: %q", lied.Answer)
	}
	env, a := open(t)
	a.Groups = &byKind{}
	if out := answered(env.Ctx, t, a, aboutAll, "overview", ask.Options{Judge: true}); out.Writer != "rules" ||
		!strings.Contains(out.WriterNote, "No model is configured") {
		t.Errorf("without a model: %s, %q", out.Writer, out.WriterNote)
	}
}

// TestStandings puts things in order over every fact: counted, compared by a value or a date, for each, and the fewest.
func TestStandings(t *testing.T) {
	env, a := open(t)
	for _, c := range []struct {
		q, status string
		says      []string
		rows      int
	}{
		{"Which account has the most seats?", "answered", []string{"**Brightwater Energy** comes first", "849 [1]",
			"And 3 more", "Every value of"}, 5},
		{"top 2 accounts by seats", "answered", []string{"**Oakhaven Analytics**: 690 [2]", "And 6 more"}, 2},
		{"Which account has the fewest seats?", "answered", []string{"comes last by “seat count”"}, 5},
		{"What is the most common plan?", "answered", []string{"**Scale**: 3 [1] [2] [3]", "**Launch**: 1"}, 4},
		{"Which plan do the fewest accounts have?", "answered", []string{"**Launch** comes last by number of"}, 4},
		{"How many features per account?", "answered", []string{"accounts with any feature:"}, 6},
		{"Which account uses the most features in March 2026?", "answered", []string{"in March 2026",
			"different features"}, 4},
		{"Which account has the most tickets?", "none", []string{"No account on record has any ticket."}, 0},
		{"Which account has the most unhappy tickets?", "none", []string{"No account on record has any ticket."}, 0},
		{"Which accounts have at least 500 seats?", "answered", []string{"690"}, 0},
	} {
		out := answered(env.Ctx, t, a, c.q, "", ask.Options{})
		rows := 0
		if out.Standing != nil {
			rows = len(out.Standing.Rows)
		}
		if out.Status != c.status || rows != c.rows {
			t.Errorf("%s: %s with %d rows, %s", c.q, out.Status, rows, out.Answer)
		}
		if out.Broad {
			t.Errorf("%s: an overview is offered, which counts nothing better", c.q)
		}
		for _, says := range c.says {
			if !strings.Contains(out.Answer+strings.Join(out.Notes, " "), says) {
				t.Errorf("%s: no %q in %s %q", c.q, says, out.Answer, out.Notes)
			}
		}
	}
}

// endless is a model that works until its caller gives up.
type endless struct{}

// Generate waits for the end of the context.
func (endless) Generate(ctx context.Context, _ *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestAModelThatIsTooSlowLeavesTheRules gives the answer by rules when the time is over, and says why, with a model and
// with Reflect.
func TestAModelThatIsTooSlowLeavesTheRules(t *testing.T) {
	env, a := open(t)
	a.Gen, a.Loop = endless{}, agentloop.Loop{Gen: endless{}}
	for _, o := range []ask.Options{{}, {Reflect: true}} {
		o.Timeout = time.Second
		out, err := a.Ask(env.Ctx, ask.Request{Question: planQ, Mode: "model", Today: today, Options: o})
		if err != nil {
			t.Fatalf("reflect %v: %v", o.Reflect, err)
		}
		if out.Writer != "rules" || len(out.Citations) == 0 || !strings.Contains(out.WriterNote, "time") ||
			out.Stats.TookMS < 1000 {
			t.Errorf("reflect %v: %+v", o.Reflect, out)
		}
	}
}

// TestAQuestionRunsOutOfTime fails in words when there is no answer yet, and a tool refuses a limit out of range.
func TestAQuestionRunsOutOfTime(t *testing.T) {
	env, a := open(t)
	_, err := a.Ask(env.Ctx, ask.Request{Question: planQ, Today: today, Options: ask.Options{Timeout: 1}})
	if !errors.Is(err, fault.ErrTimeout) {
		t.Errorf("no time at all: %v", err)
	}
	for _, limit := range []string{"-1", "600001"} {
		for _, tool := range []string{"search", "ask_graph"} {
			args := `{"query": "Juniper", "question": "Juniper", "timeout_ms": ` + limit + `}`
			out, err := a.Call(env.Ctx, tool, []byte(args), nil)
			if said := fmt.Sprint(out); err != nil || !strings.Contains(said, "timeout_ms is between") {
				t.Errorf("%s with %s: %v %v", tool, limit, out, err)
			}
		}
	}
}

// TestStandingsMatchTheFacts counts the same as going through all facts one by one.
func TestStandingsMatchTheFacts(t *testing.T) {
	env, a := open(t)
	out := answered(env.Ctx, t, a, "How many features per account?", "", ask.Options{})
	facts, _, err := a.B.Explorer().Facts(env.Ctx, search.FactQuery{PropertyID: "uses"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]bool{}
	for _, f := range facts {
		if to := string(f.ValidTo); f.AssertionStatus == "asserted" && (to == "" || to > today.Format(time.DateOnly)) {
			if want[f.Subject.Name] == nil {
				want[f.Subject.Name] = map[string]bool{}
			}
			want[f.Subject.Name][f.Object.ID] = true
		}
	}
	if len(out.Standing.Rows) != len(want) {
		t.Fatalf("%d rows, want %d", len(out.Standing.Rows), len(want))
	}
	for _, r := range out.Standing.Rows {
		if int(r.N) != len(want[r.Name]) {
			t.Errorf("%s has %v, want %d", r.Name, r.N, len(want[r.Name]))
		}
	}
}

// TestCount counts by a class, a value and time, and says what it cannot count.
func TestCount(t *testing.T) {
	env, a := open(t)
	for args, want := range map[string]string{
		`{"of": "account"}`:                                `"counted":8`,
		`{"of": "feature", "by": "account"}`:               `"with_none":2`,
		`{"of": "feature", "by": "account", "limit": 1}`:   `"total_rows":6`,
		`{"by": "value", "property_ids": ["plan_region"]}`: `"rows":[]`,
		`{"every": "month", "property_ids": ["uses"]}`:     `{"when":"2026-02","n":3}`,
		`{"by": "value"}`:                                  "needs property_ids",
		`{"by": "moon"}`:                                   "Unknown class",
		`{"valid_at": "2026-01-01", "valid_to": "2026"}`:   "not both",
		`{"valid_from": "2026-02", "valid_to": "2026-01"}`: "comes after valid_from",
	} {
		out, err := a.Call(env.Ctx, "count", []byte(args), nil)
		b, _ := json.Marshal(out)
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s: no %s in %s, %v", args, want, b, err)
		}
	}
}

// TestReflectCounts lets a model count over every fact instead of over what it found.
func TestReflectCounts(t *testing.T) {
	env, a := open(t)
	out, g := reflectOn(t, env, a, ask.Request{Question: "Who is the largest customer?"},
		call("count_facts", map[string]any{"count": "seats", "by": "account", "order": "highest", "limit": 1}),
		call("count_facts", map[string]any{"count": "moons"}), call("answer", says("stated", 1)))
	if said := strings.Join(g.last, "\n"); !strings.Contains(said, "Brightwater Energy: 849, sources [") ||
		!strings.Contains(said, "Name a kind of thing") {
		t.Errorf("the model was told %s", said)
	}
	if out.Writer != "model" || out.Standing != nil {
		t.Errorf("answer by %s with %+v", out.Writer, out.Standing)
	}
}

// TestAJudgeThatIsTooSlow keeps what was there when the time is over: the order of the rules, or the best points.
func TestAJudgeThatIsTooSlow(t *testing.T) {
	for slow, writer := range map[string]string{"weigh": "rules", "answer": "model"} {
		out := judged(t, "overview", &weigher{score: always(50), slow: slow}, ask.Options{Timeout: time.Second})
		if out.Writer != writer || len(out.Citations) == 0 || !strings.Contains(out.WriterNote, "time") ||
			out.Stats.TookMS < 1000 {
			t.Errorf("slow at %s: %+v", slow, out)
		}
	}
}
