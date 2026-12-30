// Tests of the model writer's guard with a fake generator (no model, no network), the agent tools against the
// contract snapshot, and the service over Connect.

package ask_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1/askv1connect"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search/searchtest"
)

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
	b, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "contracts", "agent-tools.json"))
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
