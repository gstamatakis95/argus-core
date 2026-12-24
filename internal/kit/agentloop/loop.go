// The loop itself: ask the model, run the tools it calls, and ask again with what they found. When a limit is reached
// only the finishing tool is left, so a loop always ends with an answer or with an error. What a model gets wrong
// (plain text, a tool that does not exist, arguments or an answer that do not fit, a reply that was cut off) is told
// to it, and it goes on.

package agentloop

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/tool"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// closingRounds is how often the model is asked to finish once it may not use tools any more. A second and a third time
// come when its answer was cut off or did not fit the form.
const closingRounds = 3

// prompts are what the loop itself says to a model.
//
//go:embed prompts/*.txt
var prompts embed.FS

// tell is a prompt of the loop, with the name of the finishing tool put in.
func (s *session) tell(name string) *gatewayv1.ContentPart {
	b, _ := prompts.ReadFile("prompts/" + name + ".txt")
	return textPart(strings.ReplaceAll(strings.TrimSpace(string(b)), "{finish}", s.t.Finish.Name))
}

// Loop runs loops on the models of a gateway.
type Loop struct {
	Gen llmgateway.Generator
}

var _ Runner = Loop{}

// session is one loop as it runs.
type session struct {
	t        Task
	gen      llmgateway.Generator
	out      *Outcome
	said     []*gatewayv1.Message
	read     int
	off      float64 // how many times more the last request was than it was measured to be
	closing  int
	mustEnd  bool
	finished bool
}

// Run runs one loop, reported to telemetry by its step.
func (l Loop) Run(ctx context.Context, t Task) (*Outcome, error) {
	s := &session{t: t, gen: l.Gen, out: &Outcome{}, said: []*gatewayv1.Message{message("user", textPart(t.Prompt))}}
	ctx, end := telemetry.Span(ctx, "argus.agent", t.Step, map[string]string{"step": t.Step})
	var err error
	for err == nil && !s.finished {
		err = s.round(ctx)
	}
	end(err)
	telemetry.Histogram("argus.agent.rounds", float64(len(s.out.Rounds)), map[string]string{"step": t.Step,
		"outcome": outcomeOf(err != nil)})
	return s.out, err
}

// round asks the model once and does what it says.
func (s *session) round(ctx context.Context) error {
	tools, err := s.offer()
	if err != nil {
		return err
	}
	res, err := s.ask(ctx, tools)
	if err != nil {
		return err
	}
	if res.GetStopReason() == "max_tokens" {
		s.mustEnd = true
		s.say(message("user", s.tell("cut-off")))
		return nil
	}
	var answers []*gatewayv1.ContentPart
	for _, p := range res.GetContent() {
		u := p.GetToolUse()
		if u == nil {
			continue
		}
		a, err := s.use(ctx, tools, u)
		if err != nil {
			return err
		}
		answers = append(answers, a)
	}
	if len(answers) == 0 {
		s.mustEnd = true
		answers = append(answers, s.tell("use-finish"))
	}
	if parts := spoken(res.GetContent()); len(parts) > 0 {
		s.say(message("assistant", parts...))
	}
	s.say(message("user", answers...))
	return nil
}

// offer settles what the model may do in the next round. When a limit is reached, only the finishing tool is left.
func (s *session) offer() ([]Tool, error) {
	if !s.mustEnd && !s.spent() {
		return append(s.t.Tools[:len(s.t.Tools):len(s.t.Tools)], s.t.Finish), nil
	}
	s.mustEnd = true
	s.closing++
	if s.closing > closingRounds {
		return nil, ErrNoAnswer
	}
	if b := s.t.Limits.BudgetUSD; b > 0 && s.out.CostUSD() >= b {
		return nil, ErrBudget
	}
	s.say(message("user", s.tell("finish-now")))
	return []Tool{s.t.Finish}, nil
}

// spent tells whether a limit is reached: the rounds, the text, the tokens, or a sum that another round like the
// last and an answer after it could pass.
func (s *session) spent() bool {
	l, n := s.t.Limits, len(s.out.Rounds)
	if n >= max(l.Rounds, 1) || l.ContextTokens > 0 && s.read >= l.ContextTokens ||
		s.outOfTokens() {
		return true
	}
	return l.BudgetUSD > 0 && n > 0 && s.out.CostUSD()+2*s.out.Rounds[n-1].CostUSD > l.BudgetUSD
}

// say adds to the conversation. What one side says in a row is one message.
func (s *session) say(m *gatewayv1.Message) {
	if n := len(s.said); s.said[n-1].Role == m.Role {
		s.said[n-1].Content = append(s.said[n-1].Content, m.Content...)
		return
	}
	s.said = append(s.said, m)
}

// ask sends the conversation to the model and records the round. The provider is asked to keep the prompt up to its
// end, since the next round begins with the same text.
func (s *session) ask(ctx context.Context, tools []Tool) (*gatewayv1.GenerateResponse, error) {
	spec := llmgateway.Resolve(ctx, s.t.Step, s.t.Models)
	sc, _ := scope.From(ctx)
	size := s.measure(tools)
	room, ok := Room(s.t.Limits.Tokens, s.used()+size, spec.GetMaxTokens())
	if !ok {
		return nil, ErrBudget
	}
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: s.t.Step, RunId: s.t.RunID,
		Scope: &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}}, Model: spec, System: s.t.System,
		Messages: s.said, MaxTokens: room}
	for _, t := range tools {
		schema, err := structpb.NewStruct(t.Input)
		if err != nil {
			return nil, fmt.Errorf("the arguments of %s: %w", t.Name, err)
		}
		req.Tools = append(req.Tools, &gatewayv1.Tool{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	last := s.said[len(s.said)-1].Content
	last[len(last)-1].Cache = true
	start := time.Now()
	res, err := s.gen.Generate(ctx, req)
	last[len(last)-1].Cache = false
	if err != nil {
		return nil, err
	}
	s.asked(res, spec.GetModel(), since(start))
	s.off = max(s.off, 1) * float64(s.out.Rounds[len(s.out.Rounds)-1].InputTokens) / float64(max(size, 1))
	return res, nil
}

// asked records a round.
func (s *session) asked(res *gatewayv1.GenerateResponse, model string, ms float64) {
	u := res.GetUsage()
	r := Round{N: len(s.out.Rounds) + 1, Model: res.GetModel(), CostUSD: u.GetCostUsd(), MS: ms,
		InputTokens:  int(u.GetInputTokens() + u.GetCacheReadTokens() + u.GetCacheWriteTokens()),
		OutputTokens: int(u.GetOutputTokens()), Calls: []Call{}}
	if r.Model == "" {
		r.Model = model
	}
	var text []string
	for _, p := range res.GetContent() {
		if t := p.GetText(); t != "" {
			text = append(text, t)
		}
	}
	r.Text = strings.Join(text, "\n")
	s.out.Rounds = append(s.out.Rounds, r)
	if s.t.OnRound != nil {
		s.t.OnRound(r)
	}
}

// use runs one call, records it and gives the model its result. A call that finishes the work ends the loop.
func (s *session) use(ctx context.Context, tools []Tool, u *gatewayv1.ToolUse) (*gatewayv1.ContentPart, error) {
	start := time.Now()
	args, err := json.Marshal(u.GetInput().AsMap())
	if err != nil {
		return nil, err
	}
	ctx, end := telemetry.Span(ctx, "argus.agent.tool", u.GetName(), map[string]string{"step": s.t.Step})
	res, name, err := s.run(ctx, tools, u.GetName(), args)
	end(err)
	telemetry.Count("argus.agent.calls", 1, map[string]string{"step": s.t.Step, "tool": name,
		"outcome": outcomeOf(res.Failed || err != nil)})
	if err != nil {
		return nil, err
	}
	r := &s.out.Rounds[len(s.out.Rounds)-1]
	c := Call{Round: r.N, Tool: u.GetName(), Args: args, Text: res.Text, Failed: res.Failed, Detail: res.Detail,
		MS: since(start)}
	r.Calls = append(r.Calls, c)
	s.read += Tokens(c.Text)
	if s.t.OnCall != nil {
		s.t.OnCall(c)
	}
	return &gatewayv1.ContentPart{Part: &gatewayv1.ContentPart_ToolResult{ToolResult: &gatewayv1.ToolResult{
		ToolUseId: u.GetId(), Content: res.Text, IsError: res.Failed}}}, nil
}

// run finds the tool of a call, checks the arguments and runs it. It also returns the name to count the call under,
// which is never one a model made up.
func (s *session) run(ctx context.Context, tools []Tool, name string, args []byte) (Result, string, error) {
	if s.finished {
		return Result{Text: "The work is finished.", Failed: true}, "none", nil
	}
	var known []string
	for _, t := range tools {
		known = append(known, t.Name)
		if t.Name != name {
			continue
		}
		if why := (tool.Tool{Name: t.Name, InputSchema: t.Input}).Check(args); why != "" {
			return Result{Text: why, Failed: true}, name, nil
		}
		res, err := t.Run(ctx, args)
		s.finished = err == nil && !res.Failed && name == s.t.Finish.Name
		return res, name, err
	}
	return Result{Text: fmt.Sprintf("There is no tool %q now. You may call: %s.", name, strings.Join(known, ", ")),
		Failed: true}, "none", nil
}

// spoken is a reply without empty texts, which providers refuse to read back.
func spoken(parts []*gatewayv1.ContentPart) []*gatewayv1.ContentPart {
	var out []*gatewayv1.ContentPart
	for _, p := range parts {
		if p.GetToolUse() != nil || strings.TrimSpace(p.GetText()) != "" {
			out = append(out, p)
		}
	}
	return out
}

// message is one message of a conversation.
func message(role string, parts ...*gatewayv1.ContentPart) *gatewayv1.Message {
	return &gatewayv1.Message{Role: role, Content: parts}
}

// textPart is a text in a message.
func textPart(text string) *gatewayv1.ContentPart {
	return &gatewayv1.ContentPart{Part: &gatewayv1.ContentPart_Text{Text: text}}
}

// outcomeOf names an outcome for telemetry.
func outcomeOf(failed bool) string {
	if failed {
		return "failed"
	}
	return "ok"
}

// since is the time since a moment, in milliseconds.
func since(t time.Time) float64 {
	return float64(time.Since(t).Microseconds()) / 1000
}
