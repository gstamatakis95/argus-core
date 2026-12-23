// Tests of the model writer's guard with a fake generator (no model, no network), the agent tools against the
// contract snapshot, and the service over Connect.

package ask_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	askv1 "github.com/gstamatakis95/argus-core/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/ask/v1/askv1connect"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/search"
	"github.com/gstamatakis95/argus-core/internal/search/searchtest"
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

// seatsQ is the question the writer tests ask.
const seatsQ = "How many seats did Juniper Retail have on 1 March 2026?"

// askModel asks with a model writer.
func askModel(t *testing.T, env *searchtest.Env, a *ask.Asker, g *fakeGen, q string) map[string]any {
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
	askWith := func(g *fakeGen, q string) map[string]any { return askModel(t, env, a, g, q) }
	q := seatsQ
	good := &fakeGen{reply: map[string]any{"answer": "On 1 March 2026 Juniper Retail had **96** seats [1]. " +
		"Today it has 112 [2].", "enough": true}}
	got := askWith(good, q)
	if got["writer"] != "model" || !strings.HasPrefix(got["answer"].(string), "On 1 March 2026") ||
		got["cost_usd"] != 0.0004 {
		t.Errorf("good wording: %v %q %v", got["writer"], got["answer"], got["cost_usd"])
	}
	user := good.seen[0].GetMessages()[0].GetContent()[0].GetText()
	if good.seen[0].GetContext().GetStep() != "answer" ||
		!strings.Contains(user, "[1] Juniper Retail | seat count | 96 | held from 8 Feb 2026 until 5 Jun 2026") ||
		!strings.Contains(user, "today") || !strings.Contains(good.seen[0].GetSystem(), "Use only the numbers given") {
		t.Errorf("writer input: %s", user)
	}
}

// TestModelWordingIsThrownAwayOtherwise mirrors the second half of
// test_model_wording_is_kept_only_when_it_cites_the_given_facts.
func TestModelWordingIsThrownAwayOtherwise(t *testing.T) {
	env, a := open(t)
	askWith := func(g *fakeGen, q string) map[string]any { return askModel(t, env, a, g, q) }
	q := seatsQ
	for _, bad := range []*fakeGen{{reply: map[string]any{"answer": "It had 96 seats [7].", "enough": true}},
		{reply: map[string]any{"answer": "It had 96 seats.", "enough": true}}, {reply: map[string]any{}},
		{err: errors.New("budget $1.00 reached")}} {
		b := askWith(bad, q)
		if b["writer"] != "rules" || !strings.Contains(b["answer"].(string), "**96**") || b["writer_note"] == nil {
			t.Errorf("bad wording kept: %v %v", b["answer"], b["writer_note"])
		}
	}
	none := askWith(&fakeGen{reply: map[string]any{"answer": "x [1]", "enough": true}}, "who is the ceo of acme")
	if none["writer"] != "rules" {
		t.Error("nothing retrieved, yet the model wrote")
	}
	part := &fakeGen{reply: map[string]any{"answer": "x [1]", "enough": true}}
	p := askWith(part, "What did we believe on 1 April 2026 about what Juniper Retail uses?")
	if p["status"] != "partial" || p["writer"] != "rules" || len(part.seen) > 0 {
		t.Errorf("nothing fits, yet the model was asked: %v %v %d", p["status"], p["writer"], len(part.seen))
	}
	a.Gen = nil
	n, err := a.Ask(env.Ctx, ask.Request{Question: "Which plan is Juniper Retail on?", Today: today, Mode: "model"})
	if err != nil || n["writer"] != "rules" || !strings.Contains(n["writer_note"].(string), "No model is configured") {
		t.Errorf("no model: %v %v", n["writer"], n["writer_note"])
	}
}

// TestRefusals mirrors the validation of the ask route.
func TestRefusals(t *testing.T) {
	env, a := open(t)
	for q, want := range map[string]string{"  ": "ask a question",
		strings.Repeat("x", 601): "the question is too long (600 characters at most)"} {
		_, err := a.Ask(env.Ctx, ask.Request{Question: q})
		if !errors.Is(err, ask.ErrInvalid) || ask.Message(err) != want {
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
	if err != nil || !strings.Contains(g.(map[string]any)["answer"].(string), "**Summit**") {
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
	if nf.(map[string]any)["error"] != "no such fact" {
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
	_, h := (&ask.Handler{S: svc}).Mount()
	mux := httptest.NewServer(h)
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
}

// checkService checks the refusal of an empty question, the starter questions and the tools over Connect.
func checkService(t *testing.T, env *searchtest.Env, c askv1connect.AskServiceClient) {
	t.Helper()
	st, _ := c.Ask(env.Ctx, connect.NewRequest(&askv1.AskRequest{Question: ""}))
	for st.Receive() {
		t.Error("an empty question streamed")
	}
	if connect.CodeOf(st.Err()) != connect.CodeInvalidArgument {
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
