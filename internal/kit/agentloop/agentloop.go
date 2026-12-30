// Package agentloop is a model that works with tools until it can answer: it is asked, calls tools, reads what they
// found and is asked again, until it calls the tool that finishes the work. A step that needs such a loop describes
// it as a Task and gives it to a Runner. Loop is the Runner of core, and another one can take its place. The model is
// always reached through the LLM Gateway.
package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// ErrNoAnswer is the end of a loop whose model never gave its answer in the form asked for.
var ErrNoAnswer = errors.New("the model did not give an answer in the form asked for")

// ErrBudget is the end of a loop that used up its sum before the model answered.
var ErrBudget = errors.New("the budget of this question is used up")

// Runner runs loops. The outcome is there with an error too, so that what was paid is known.
type Runner interface {
	Run(ctx context.Context, t Task) (*Outcome, error)
}

// Task is one loop. The model may use Tools for as many rounds as the limits allow, and ends the loop by calling
// Finish.
type Task struct {
	Step   string // whose model settings count, and what the calls are booked on
	RunID  string // the run the calls are booked on, empty for the scope's month
	System string
	Prompt string
	Tools  []Tool
	Finish Tool
	Limits Limits
	Models *commonv1.Models
	// OnCall, when set, is told of every call of a tool as soon as it ends, in the order the calls ran.
	OnCall func(c Call)
	// OnRound, when set, is told of every round once the model has replied, before its calls run.
	OnRound func(r Round)
}

// Limits bound a loop. A limit of 0 is none, except for the rounds, of which there is at least one.
type Limits struct {
	Rounds        int     // how often the model may use tools before it has to finish
	ContextTokens int     // how much text the tools may add before the model has to finish
	Tokens        int     // the most tokens of all rounds together, read and written
	BudgetUSD     float64 // the model has to finish when another round could cost more than is left of this sum
}

// Tool is something the model may call. An error that Run returns ends the loop. What the model can put right, such as
// a wrong argument, is a Result that has Failed set.
type Tool struct {
	Name        string
	Description string
	Input       map[string]any // the JSON Schema of the arguments
	Run         func(ctx context.Context, args json.RawMessage) (Result, error)
}

// Result is what a call gives the model to read.
type Result struct {
	Text   string
	Failed bool
	Detail any // for the record of the call only, the model does not see it
}

// Call is one call of a tool as it went.
type Call struct {
	Round  int             `json:"round"`
	Tool   string          `json:"tool"`
	Args   json.RawMessage `json:"args"`
	Text   string          `json:"text"`
	Failed bool            `json:"failed,omitempty"`
	MS     float64         `json:"ms"`
	Detail any             `json:"detail,omitempty"`
}

// Round is one time the model was asked, with what it said and called.
type Round struct {
	N            int     `json:"round"`
	Model        string  `json:"model"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	MS           float64 `json:"ms"`
	Text         string  `json:"text,omitempty"`
	Calls        []Call  `json:"calls"`
}

// Outcome is the full record of a loop.
type Outcome struct {
	Rounds []Round `json:"rounds"`
}

// InputTokens is what the model read, all rounds together.
func (o *Outcome) InputTokens() int {
	n := 0
	for _, r := range o.Rounds {
		n += r.InputTokens
	}
	return n
}

// OutputTokens is what the model wrote, all rounds together.
func (o *Outcome) OutputTokens() int {
	n := 0
	for _, r := range o.Rounds {
		n += r.OutputTokens
	}
	return n
}

// CostUSD is what the loop cost.
func (o *Outcome) CostUSD() float64 {
	usd := 0.0
	for _, r := range o.Rounds {
		usd += r.CostUSD
	}
	return usd
}

// Model is the model that was asked last.
func (o *Outcome) Model() string {
	if len(o.Rounds) == 0 {
		return ""
	}
	return o.Rounds[len(o.Rounds)-1].Model
}

// Tokens is about how many tokens a text is, at four characters each.
func Tokens(text string) int {
	return (utf8.RuneCountInString(text) + 3) / 4
}

// The loop itself: ask the model, run the tools it calls, and ask again with what they found. When a limit is reached
// only the finishing tool is left, so a loop always ends with an answer or with an error. What a model gets wrong
// (plain text, a tool that does not exist, arguments or an answer that do not fit, a reply that was cut off) is told
// to it, and it goes on.

// closingRounds is how often the model is asked to finish once it may not use tools any more. A second and a third time
// come when its answer was cut off or did not fit the form.
const closingRounds = 3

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
	telemetry.Histogram(ctx, "argus.agent.rounds", float64(len(s.out.Rounds)), map[string]string{"step": t.Step,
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
		s.say(message("user", textPart(prompts.Fill("agentloop/cut_off", "finish", s.t.Finish.Name))))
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
		answers = append(answers, textPart(prompts.Fill("agentloop/use_finish", "finish", s.t.Finish.Name)))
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
	s.say(message("user", textPart(prompts.Fill("agentloop/finish_now", "finish", s.t.Finish.Name))))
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

// The token budget of a loop. What a model reads is known only after it was asked, so the next request is measured
// first, and corrected by how far the measure of the last one was off. Every round reads the whole conversation again.

const (
	// AnswerRoom is about how many tokens an answer takes. They are kept free for it.
	AnswerRoom = 800
	// LeastAnswer is the fewest tokens an answer can be written in.
	LeastAnswer = 200
)

// Room is how many tokens a model may write, out of a budget, a wish and what is used already. A budget of 0 is no
// limit. It returns false when too few are left for an answer.
func Room(budget, used int, wish int32) (int32, bool) {
	if budget <= 0 {
		return wish, true
	}
	left := budget - used
	if wish > 0 {
		left = min(left, int(wish))
	}
	return int32(left), left >= LeastAnswer
}

// used is how many tokens all rounds took so far.
func (s *session) used() int {
	return s.out.InputTokens() + s.out.OutputTokens()
}

// measure is about how many tokens the next request is.
func (s *session) measure(tools []Tool) int {
	n := Tokens(s.t.System)
	for _, t := range tools {
		b, _ := json.Marshal(t.Input)
		n += Tokens(t.Name + t.Description + string(b))
	}
	for _, m := range s.said {
		for _, p := range m.GetContent() {
			n += partTokens(p)
		}
	}
	if s.off > 1 {
		return int(float64(n) * s.off)
	}
	return n
}

// partTokens is about how many tokens a part of a message is.
func partTokens(p *gatewayv1.ContentPart) int {
	if u := p.GetToolUse(); u != nil {
		b, _ := json.Marshal(u.GetInput().AsMap())
		return Tokens(u.GetName() + string(b))
	}
	return Tokens(p.GetText() + p.GetToolResult().GetContent())
}

// outOfTokens tells whether another round, and an answer after it, could pass the budget.
func (s *session) outOfTokens() bool {
	budget := s.t.Limits.Tokens
	return budget > 0 && s.used()+2*(s.measure(append(s.t.Tools[:len(s.t.Tools):len(s.t.Tools)],
		s.t.Finish))+AnswerRoom) > budget
}
