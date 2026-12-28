// Tests of the loop with a scripted gateway: no model and no network.

package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// script answers each request with its next reply, and the last one again when there are no more.
type script struct {
	replies []*gatewayv1.GenerateResponse
	seen    []*gatewayv1.GenerateRequest
	err     error
}

// Generate records the request and answers it.
func (g *script) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.seen = append(g.seen, proto.Clone(r).(*gatewayv1.GenerateRequest))
	if g.err != nil {
		return nil, g.err
	}
	return g.replies[min(len(g.seen), len(g.replies))-1], nil
}

// use is a reply that calls a tool.
func use(name string, args map[string]any) *gatewayv1.GenerateResponse {
	in, _ := structpb.NewStruct(args)
	return &gatewayv1.GenerateResponse{StopReason: "tool_use", Model: "fake", Content: []*gatewayv1.ContentPart{{
		Part: &gatewayv1.ContentPart_ToolUse{ToolUse: &gatewayv1.ToolUse{Id: "x", Name: name, Input: in}}}},
		Usage: &gatewayv1.Usage{InputTokens: 10, CacheReadTokens: 5, OutputTokens: 2, CostUsd: 0.01}}
}

// say is a reply in plain text.
func say(text, stop string) *gatewayv1.GenerateResponse {
	return &gatewayv1.GenerateResponse{StopReason: stop, Content: []*gatewayv1.ContentPart{{
		Part: &gatewayv1.ContentPart_Text{Text: text}}}}
}

// task has a tool that finds things and one that finishes when it is given an answer.
func task(l Limits) Task {
	schema := func(name string) map[string]any {
		return map[string]any{"type": "object", "required": []any{name},
			"properties": map[string]any{name: map[string]any{"type": "string"}}}
	}
	return Task{Step: "reflect", System: "Be brief.", Prompt: "Who?", Limits: l,
		Tools: []Tool{{Name: "find", Input: schema("q"),
			Run: func(_ context.Context, args json.RawMessage) (Result, error) {
				if strings.Contains(string(args), "break") {
					return Result{}, errors.New("the store is down")
				}
				return Result{Text: strings.Repeat("found ", 20)}, nil
			}}},
		Finish: Tool{Name: "answer", Input: schema("text"),
			Run: func(_ context.Context, args json.RawMessage) (Result, error) {
				if !strings.Contains(string(args), "Ann") {
					return Result{Text: "name a person", Failed: true}, nil
				}
				return Result{Text: "thanks"}, nil
			}}}
}

// names are the tools a request offers.
func names(r *gatewayv1.GenerateRequest) string {
	var out []string
	for _, t := range r.GetTools() {
		out = append(out, t.GetName())
	}
	return strings.Join(out, " ")
}

// lastText is the text at the end of a request.
func lastText(r *gatewayv1.GenerateRequest) string {
	m := r.GetMessages()[len(r.GetMessages())-1]
	return m.GetContent()[len(m.GetContent())-1].GetText()
}

var (
	find   = use("find", map[string]any{"q": "who"})
	answer = use("answer", map[string]any{"text": "Ann"})
)

// TestLoop searches twice and answers, and every step is on record.
func TestLoop(t *testing.T) {
	g := &script{replies: []*gatewayv1.GenerateResponse{find, find, answer}}
	x := task(Limits{Rounds: 6})
	var heard []string
	x.OnCall = func(c Call) { heard = append(heard, c.Tool) }
	out, err := Loop{Gen: g}.Run(t.Context(), x)
	if err != nil || len(out.Rounds) != 3 || strings.Join(heard, " ") != "find find answer" {
		t.Fatalf("%v %+v %v", err, out, heard)
	}
	c := out.Rounds[1].Calls[0]
	if c.Round != 2 || string(c.Args) != `{"q":"who"}` || out.InputTokens() != 45 || out.OutputTokens() != 6 ||
		out.CostUSD() < 0.029 || out.Model() != "fake" {
		t.Errorf("record: %+v %d %v", c, out.InputTokens(), out.CostUSD())
	}
	last := g.seen[2]
	if last.GetSystem() != "Be brief." || last.GetContext().GetStep() != "reflect" || last.GetMaxTokens() == 0 {
		t.Errorf("request: %v", last)
	}
	checkTalk(t, last)
}

// checkTalk looks at the conversation of a third round: both sides take turns, and its end is kept by the provider.
func checkTalk(t *testing.T, last *gatewayv1.GenerateRequest) {
	t.Helper()
	var roles []string
	for _, m := range last.GetMessages() {
		roles = append(roles, m.GetRole())
	}
	end := last.GetMessages()[4].GetContent()[0]
	if strings.Join(roles, " ") != "user assistant user assistant user" || !end.GetCache() ||
		!strings.HasPrefix(end.GetToolResult().GetContent(), "found") {
		t.Errorf("conversation: %v %v", roles, end)
	}
}

// TestLimits takes the tools away when the rounds, the text or the money run out.
func TestLimits(t *testing.T) {
	for name, l := range map[string]Limits{"rounds": {Rounds: 2}, "text": {Rounds: 9, ContextTokens: 50},
		"money": {Rounds: 9, BudgetUSD: 0.035}, "tokens": {Rounds: 9, Tokens: 1830}} {
		g := &script{replies: []*gatewayv1.GenerateResponse{find, find, answer}}
		out, err := Loop{Gen: g}.Run(t.Context(), task(l))
		if err != nil || len(out.Rounds) != 3 {
			t.Fatalf("%s: %v, %d rounds", name, err, len(out.Rounds))
		}
		if names(g.seen[1]) != "find answer" || names(g.seen[2]) != "answer" ||
			!strings.Contains(lastText(g.seen[2]), "Call answer now") {
			t.Errorf("%s: %q then %q, told %q", name, names(g.seen[1]), names(g.seen[2]), lastText(g.seen[2]))
		}
	}
}

// TestPutRight goes on after an answer that does not fit, a tool that does not exist, plain text and a cut-off reply.
func TestPutRight(t *testing.T) {
	cut := use("answer", map[string]any{"text": "An"})
	cut.StopReason = "max_tokens"
	for name, first := range map[string]*gatewayv1.GenerateResponse{"unfit": use("answer", map[string]any{"text": "?"}),
		"no such tool": use("google", nil), "wrong argument": use("find", map[string]any{"query": "who"}),
		"text": say("It is Ann.", "end_turn"), "empty": say("", "end_turn"), "cut off": cut} {
		g := &script{replies: []*gatewayv1.GenerateResponse{first, answer}}
		out, err := Loop{Gen: g}.Run(t.Context(), task(Limits{Rounds: 3}))
		if err != nil || len(out.Rounds) != 2 {
			t.Errorf("%s: %v, %d rounds", name, err, len(out.Rounds))
			continue
		}
		calls := out.Rounds[0].Calls
		if (name == "no such tool" || name == "wrong argument") && (len(calls) != 1 || !calls[0].Failed) {
			t.Errorf("%s is not on record: %+v", name, out.Rounds[0])
		}
		if name == "cut off" && len(g.seen[1].GetMessages()) != 1 {
			t.Errorf("the cut-off reply is still in the conversation: %v", g.seen[1].GetMessages())
		}
	}
}

// TestGivesUp ends with an error, and with what was paid, when no answer comes.
func TestGivesUp(t *testing.T) {
	g := &script{replies: []*gatewayv1.GenerateResponse{find}}
	out, err := Loop{Gen: g}.Run(t.Context(), task(Limits{Rounds: 2}))
	if !errors.Is(err, ErrNoAnswer) || len(out.Rounds) != 2+closingRounds {
		t.Errorf("never answers: %v, %d rounds", err, len(out.Rounds))
	}
	g = &script{replies: []*gatewayv1.GenerateResponse{find}}
	out, err = Loop{Gen: g}.Run(t.Context(), task(Limits{Rounds: 9, BudgetUSD: 0.02}))
	if !errors.Is(err, ErrBudget) || out.CostUSD() > 0.021 {
		t.Errorf("no money left: %v, $%v", err, out.CostUSD())
	}
	refused := errors.New("no budget")
	if _, err := (Loop{Gen: &script{err: refused}}).Run(t.Context(), task(Limits{})); !errors.Is(err,
		refused) {
		t.Errorf("the error of the gateway is lost: %v", err)
	}
	g = &script{replies: []*gatewayv1.GenerateResponse{find, use("find", map[string]any{"q": "break"})}}
	out, err = Loop{Gen: g}.Run(t.Context(), task(Limits{Rounds: 9}))
	if err == nil || err.Error() != "the store is down" || len(out.Rounds) != 2 {
		t.Errorf("the error of a tool is lost: %v", err)
	}
}

// TestTokenBudget caps what the model may write, and ends the loop when nothing is left for an answer.
func TestTokenBudget(t *testing.T) {
	g := &script{replies: []*gatewayv1.GenerateResponse{answer}}
	if _, err := (Loop{Gen: g}).Run(t.Context(), task(Limits{Rounds: 3, Tokens: 600})); err != nil {
		t.Fatal(err)
	}
	if n := g.seen[0].GetMaxTokens(); n < LeastAnswer || n >= 600 || names(g.seen[0]) != "answer" {
		t.Errorf("may write %d tokens with %q", n, names(g.seen[0]))
	}
	g = &script{replies: []*gatewayv1.GenerateResponse{answer}}
	_, err := Loop{Gen: g}.Run(t.Context(), task(Limits{Rounds: 3, Tokens: 100}))
	if !errors.Is(err, ErrBudget) || len(g.seen) > 0 {
		t.Errorf("no room: %v after %d requests", err, len(g.seen))
	}
}
