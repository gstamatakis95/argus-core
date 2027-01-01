// Package llmgateway is the LLM port: providers, hooks and the router that every model call goes through.
//
// A provider is a typed Go value registered in code. It implements the capability interfaces it supports
// (Generator, Streamer, Embedder, Decider). An out-of-process plug-in that serves argus.llmgateway.v1.ProviderService
// is wrapped by Plugin and works the same way. Each call passes the hook chain: BeforeRequest may change the request
// or answer it (a cache), AfterResponse sees the answer (telemetry) and AfterBrokenStream what a stream that broke off
// has used. OnToolCall sees each tool use the model asks for. AfterAttempt ends every attempt (the budget). OnError
// decides whether to retry or fall back to the next provider of the route.
//
// The gateway knows providers by these interfaces and nothing else. Those that Argus brings are in the package
// providers, next to which stand the ones of a host or a plug-in. Every one passes porttest.Model.
package llmgateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Provider is an upstream model service.
type Provider interface {
	Info() *gatewayv1.ProviderInfo
}

// Generator answers chat requests, with tools and structured output.
type Generator interface {
	Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error)
}

// Streamer answers chat requests as a stream of events. The last event carries the full response. A stream that breaks
// off ends with an error instead, a *BrokenStream when the provider knows what it has used.
type Streamer interface {
	Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(*gatewayv1.StreamEvent) error) error
}

// Embedder turns texts into vectors.
type Embedder interface {
	Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error)
}

// Decider picks one of a closed set of options.
type Decider interface {
	Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error)
}

// Offerer is a provider that says itself which capabilities it serves (plug-ins do).
type Offerer interface {
	Offers(c gatewayv1.Capability) bool
}

// Supports tells whether a provider offers a capability.
func Supports(p Provider, c gatewayv1.Capability) bool {
	if o, ok := p.(Offerer); ok {
		return o.Offers(c)
	}
	switch c {
	case gatewayv1.Capability_CAPABILITY_GENERATE:
		_, ok := p.(Generator)
		return ok
	case gatewayv1.Capability_CAPABILITY_EMBED:
		_, ok := p.(Embedder)
		return ok
	case gatewayv1.Capability_CAPABILITY_DECIDE:
		_, ok := p.(Decider)
		return ok
	}
	return false
}

// The most a call can cost, worked out before it is made. The budget sets this much aside, so the figure errs on the
// high side: it counts more tokens than a text is likely to have, and an answer as long as the call allows.

const (
	// answerTokens is how long an answer may get when neither the request nor its model sets a limit.
	answerTokens = 4096
	// imageTokens is more than any provider counts for one image.
	imageTokens = 5000
	// hiddenTokens is what a provider adds to a prompt with tools or an output schema.
	hiddenTokens = 1000
	// turnTokens is what marks the start and end of one message, text or option.
	turnTokens = 10
)

// AtMost is the most the call can cost in USD. It is 0 when the price of its model is not known.
func (c *Call) AtMost() float64 {
	in, out := promptAtMost(c.Request), 0
	if c.Capability != gatewayv1.Capability_CAPABILITY_EMBED {
		out = answerAtMost(c.Request)
	}
	u := &gatewayv1.Usage{OutputTokens: tokens32(out)}
	if c.Capability == gatewayv1.Capability_CAPABILITY_EMBED {
		u.InputTokens = tokens32(in)
	} else {
		u.CacheWriteTokens = tokens32(in)
	}
	c.priced(u)
	return u.GetCostUsd()
}

// priced fills in the cost of a usage at the price of the model the request names now. A hook may have changed it.
func (c *Call) priced(u *gatewayv1.Usage) {
	if c.price != nil {
		c.price(c.ModelID(), u)
	}
}

// specOf returns the model settings any request carries.
func specOf(req proto.Message) *commonv1.ModelSpec {
	if r, ok := req.(interface{ GetModel() *commonv1.ModelSpec }); ok {
		return r.GetModel()
	}
	return nil
}

// tokens32 fits a count into a usage.
func tokens32(n int) int32 {
	return int32(min(n, math.MaxInt32))
}

// answerAtMost is the longest answer a request allows, in tokens.
func answerAtMost(req proto.Message) int {
	if g, ok := req.(*gatewayv1.GenerateRequest); ok && g.GetMaxTokens() > 0 {
		return int(g.GetMaxTokens())
	}
	if n := specOf(req).GetMaxTokens(); n > 0 {
		return int(n)
	}
	return answerTokens
}

// promptAtMost is more tokens than the prompt of a request is likely to have.
func promptAtMost(req proto.Message) int {
	switch r := req.(type) {
	case *gatewayv1.GenerateRequest:
		return chatAtMost(r)
	case *gatewayv1.EmbedRequest:
		n := 0
		for _, t := range r.GetTexts() {
			n += textAtMost(t)
		}
		return n
	case *gatewayv1.DecideRequest:
		n := hiddenTokens + textAtMost(r.GetQuestion()) + textAtMost(r.GetInput())
		for _, o := range r.GetOptions() {
			n += 2*textAtMost(o) + textAtMost(r.GetOptionsHelp()[o])
		}
		return n
	}
	return 0
}

// chatAtMost counts the system prompt, the messages, the tools and the output schema of a chat request.
func chatAtMost(r *gatewayv1.GenerateRequest) int {
	n := textAtMost(r.GetSystem())
	for _, m := range r.GetMessages() {
		n += turnTokens
		for _, part := range m.GetContent() {
			n += partAtMost(part)
		}
	}
	if r.GetOutputSchema() != nil || len(r.GetTools()) > 0 {
		n += hiddenTokens + proto.Size(r.GetOutputSchema())
	}
	for _, t := range r.GetTools() {
		n += proto.Size(t)
	}
	return n
}

// partAtMost counts one part of a message.
func partAtMost(part *gatewayv1.ContentPart) int {
	switch x := part.GetPart().(type) {
	case *gatewayv1.ContentPart_Text:
		return textAtMost(x.Text)
	case *gatewayv1.ContentPart_ToolUse:
		return turnTokens + proto.Size(x.ToolUse)
	case *gatewayv1.ContentPart_ToolResult:
		return textAtMost(x.ToolResult.GetToolUseId()) + textAtMost(x.ToolResult.GetContent())
	case *gatewayv1.ContentPart_ImagePng:
		return imageTokens
	}
	return 0
}

// textAtMost counts a token for every two ASCII characters and one for every byte of the others, about twice what
// English text has and as many as other scripts can have.
func textAtMost(s string) int {
	ascii := 0
	for i := range len(s) {
		if s[i] < 0x80 {
			ascii++
		}
	}
	return turnTokens + (ascii+1)/2 + len(s) - ascii
}

// What a stream that broke off has cost. The provider bills it all the same, but most of them say how many tokens were
// used only at the end. A provider that knows more than its caller puts it on the error, and the rest is estimated.

// BrokenStream is the error of a stream that broke off after the provider had started to work, with what it used by
// then. A Streamer returns it so that the spend is recorded. It never sends a done event for such a stream, which
// would look like an answer. Any other call that was paid but gave no answer to use returns it too.
type BrokenStream struct {
	Err   error
	Usage *gatewayv1.Usage
}

// Error describes the cause.
func (b *BrokenStream) Error() string { return b.Err.Error() }

// Unwrap returns the cause.
func (b *BrokenStream) Unwrap() error { return b.Err }

// charsPerToken is how many characters a token has, roughly.
const charsPerToken = 4

// EstimateTokens says roughly how many tokens a text has.
func EstimateTokens(s string) int32 {
	return tokensIn(utf8.RuneCountInString(s))
}

// tokensIn says roughly how many tokens a number of characters has.
func tokensIn(chars int) int32 {
	return int32((chars + charsPerToken - 1) / charsPerToken)
}

// EstimatePrompt says roughly how many tokens the prompt of a request has: the system prompt and the text and tool
// results of its messages.
func EstimatePrompt(req *gatewayv1.GenerateRequest) int32 {
	var b strings.Builder
	b.WriteString(req.GetSystem())
	for _, m := range req.GetMessages() {
		for _, part := range m.GetContent() {
			b.WriteString(part.GetText())
			b.WriteString(part.GetToolResult().GetContent())
		}
	}
	return EstimateTokens(b.String())
}

// The budget cap. Before a call is made, the ledger sets aside the most it can cost, and only if that still fits under
// the cap next to what was spent and what other calls have set aside. When the call ends, its real cost takes the place
// of what was set aside. So calls that run at the same time cannot pass the cap together.

// Ledger keeps what each run has spent on models, and what its calls under way may still cost.
type Ledger interface {
	// Spent returns a run's spend, without what is set aside.
	Spent(ctx context.Context, runID string) (float64, error)
	// Reserve sets usd aside for a call if the room of its run Fits it, and puts the name of the hold on the call. The
	// check and the hold are one step, for every process that shares the ledger. A call that may cost nothing needs no
	// hold.
	Reserve(ctx context.Context, call *Call, usd, limit float64) (Room, error)
	// Add records a call's cost and ends its hold, both or neither.
	Add(ctx context.Context, call *Call) error
	// Release ends the hold of a call that cost nothing.
	Release(ctx context.Context, call *Call) error
}

// Room is what a run had used of its cap when a call asked for its share.
type Room struct {
	Spent float64
	Held  float64
	OK    bool
}

// rounding is how far a sum of costs may be off.
const rounding = 1e-9

// Fits says whether a call that may cost usd stays within a limit, and returns the room with the answer in OK. Once the
// limit is spent, free calls are refused as well.
func (r Room) Fits(usd, limit float64) Room {
	r.OK = r.Spent < limit && (usd <= 0 || r.Spent+r.Held+usd <= limit+rounding)
	return r
}

// ErrBudget is returned when a call could go over the run's budget.
var ErrBudget = errors.New("llm: the budget cap is reached")

const (
	// budgetWait is how long a call waits for others of its run to end, when it would fit without them.
	budgetWait = 2 * time.Minute
	// firstLook and longestLook are the waits between two looks at the ledger, which double from one to the other.
	firstLook   = 50 * time.Millisecond
	longestLook = 2 * time.Second
)

// Budget refuses the calls of a run that could take it over its cap, and records the cost of every call that was paid,
// also of one that broke off or whose answer was refused. Use it as the last hook that can refuse a call.
type Budget struct {
	Ledger     Ledger
	DefaultCap float64
	// Wait is how long a call waits for others of its run to end when only they stand in its way, 2 minutes when 0.
	Wait time.Duration
}

// Name names the hook.
func (Budget) Name() string { return "budget" }

// BeforeRequest sets aside the most a call can cost. A call that does not fit waits while others of its run are under
// way, since most cost less than was set aside for them. It is refused when it would not fit after them either.
func (b Budget) BeforeRequest(ctx context.Context, call *Call) error {
	limit := call.Context.GetBudgetUsd()
	if limit <= 0 {
		limit = b.DefaultCap
	}
	if limit <= 0 {
		return nil
	}
	usd := 0.0
	if call.Response == nil {
		usd = call.AtMost()
	}
	wait := b.Wait
	if wait <= 0 {
		wait = budgetWait
	}
	end := time.Now().Add(wait)
	for look := firstLook; ; look = min(2*look, longestLook) {
		room, err := b.Ledger.Reserve(ctx, call, usd, limit)
		if err != nil || room.OK {
			return err
		}
		alone := Room{Spent: room.Spent}.Fits(usd, limit)
		if !alone.OK || !time.Now().Before(end) {
			return refused(call, room, usd, limit)
		}
		if err := basic.Sleep(ctx, look); err != nil {
			return err
		}
	}
}

// refused counts a refusal and words it.
func refused(call *Call, room Room, usd, limit float64) error {
	telemetry.Count("argus.llm.budget_exceeded", 1, map[string]string{"step": call.Context.GetStep()})
	if room.Spent >= limit {
		return fmt.Errorf("%w: spent $%.4g of $%.4g", ErrBudget, room.Spent, limit)
	}
	return fmt.Errorf("%w: spent $%.4g of $%.4g, calls under way may cost $%.4g and this one up to $%.4g", ErrBudget,
		room.Spent, limit, room.Held, usd)
}

// AfterAttempt puts the real cost in the place of what was set aside, or gives it back when nothing was paid.
func (b Budget) AfterAttempt(ctx context.Context, call *Call) error {
	var err error
	switch {
	case call.Response != nil || call.Usage != nil:
		err = b.Ledger.Add(ctx, call)
	case call.Hold != "":
		err = b.Ledger.Release(ctx, call)
	}
	call.Hold = ""
	return err
}

// Holds are the sums set aside in memory, for ledgers that keep them there. The owner guards it with its lock.
type Holds[K comparable] struct {
	last int64
	by   map[K]map[string]float64
}

// Sum is what is set aside under a key.
func (h *Holds[K]) Sum(key K) float64 {
	total := 0.0
	for _, usd := range h.by[key] {
		total += usd
	}
	return total
}

// Take sets a sum aside and returns its name.
func (h *Holds[K]) Take(key K, usd float64) string {
	if h.by == nil {
		h.by = map[K]map[string]float64{}
	}
	if h.by[key] == nil {
		h.by[key] = map[string]float64{}
	}
	h.last++
	id := strconv.FormatInt(h.last, 10)
	h.by[key][id] = usd
	return id
}

// End gives back what a name stands for.
func (h *Holds[K]) End(key K, id string) {
	delete(h.by[key], id)
	if len(h.by[key]) == 0 {
		delete(h.by, key)
	}
}

// MemoryLedger is a ledger in memory, for tests and one-off runs.
type MemoryLedger struct {
	mu     sync.Mutex
	byRun  map[string]float64
	byStep map[string]float64
	holds  Holds[string]
}

// Spent returns a run's spend.
func (m *MemoryLedger) Spent(_ context.Context, runID string) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byRun[runID], nil
}

// Reserve sets a call's share aside when it fits.
func (m *MemoryLedger) Reserve(_ context.Context, call *Call, usd, limit float64) (Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := call.Context.GetRunId()
	room := Room{Spent: m.byRun[run], Held: m.holds.Sum(run)}.Fits(usd, limit)
	if room.OK && usd > 0 {
		call.Hold = m.holds.Take(run, usd)
	}
	return room, nil
}

// Add records a call's cost and ends its hold.
func (m *MemoryLedger) Add(_ context.Context, call *Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byRun == nil {
		m.byRun, m.byStep = map[string]float64{}, map[string]float64{}
	}
	cost, run := call.Usage.GetCostUsd(), call.Context.GetRunId()
	m.byRun[run] += cost
	m.byStep[call.Context.GetStep()] += cost
	m.holds.End(run, call.Hold)
	return nil
}

// Release ends a call's hold.
func (m *MemoryLedger) Release(_ context.Context, call *Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holds.End(call.Context.GetRunId(), call.Hold)
	return nil
}

// Totals returns the spend by step.
func (m *MemoryLedger) Totals() *gatewayv1.SpendResponse {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &gatewayv1.SpendResponse{ByStep: map[string]float64{}}
	for k, v := range m.byStep {
		out.ByStep[k] = v
		out.TotalUsd += v
	}
	return out
}

// Hooks every binary installs: telemetry for each call, and retries with backoff for errors a provider marks as
// transient. The third, the budget cap, is in llmgateway.go.

// Telemetry reports every call to the telemetry port.
type Telemetry struct{}

// Name names the hook.
func (Telemetry) Name() string { return "telemetry" }

// AfterResponse records a successful call. OnError records the others.
func (Telemetry) AfterResponse(ctx context.Context, call *Call) error {
	telemetry.Call(ctx, record(call, "ok"))
	return nil
}

// OnError records a failed call and leaves the decision to other hooks.
func (Telemetry) OnError(ctx context.Context, call *Call) (Decision, time.Duration) {
	telemetry.Call(ctx, record(call, "error"))
	return Fail, 0
}

// record turns a call into a telemetry record.
func record(call *Call, outcome string) telemetry.LLMCall {
	u, op := call.Usage, ""
	if call.Capability == gatewayv1.Capability_CAPABILITY_EMBED {
		op = telemetry.Embed
	}
	return telemetry.LLMCall{Operation: op, Step: call.Context.GetStep(), Model: call.Model, Provider: call.Provider,
		LatencyS: time.Since(call.Started).Seconds(), Outcome: outcome, InputTokens: int(u.GetInputTokens()),
		CacheReadTokens: int(u.GetCacheReadTokens()), CacheWriteTokens: int(u.GetCacheWriteTokens()),
		OutputTokens: int(u.GetOutputTokens()), CostUSD: u.GetCostUsd(), Tenant: call.Context.GetScope().GetTenant()}
}

// Transient marks an error worth retrying (rate limits, overload, timeouts). Limited says that the provider refused the
// call because it gets too many, so others would be refused as well. Lost says that the provider got the request and no
// answer came back. It may have done the work, so the call is recorded at the price of its prompt.
type Transient struct {
	Err        error
	RetryAfter time.Duration
	Limited    bool
	Lost       bool
}

// Error describes the error.
func (t *Transient) Error() string { return "transient: " + t.Err.Error() }

// Unwrap returns the cause.
func (t *Transient) Unwrap() error { return t.Err }

// Why says in plain words why a call to a model failed, for whoever waits for its answer. A limit, a budget and a
// missing provider say what they are. Of any other error it tells neither the address nor the answer of the provider,
// which the log has.
func Why(err error) string {
	for _, known := range []error{ErrLimited, ErrBudget, ErrNoProvider} {
		if errors.Is(err, known) {
			_, said, _ := strings.Cut(err.Error(), "llm: ")
			return said
		}
	}
	var t *Transient
	switch {
	case errors.As(err, &t) && t.Limited:
		return "the provider gets too many calls at the moment"
	case errors.As(err, &t), errors.Is(err, context.DeadlineExceeded):
		return "the provider did not answer"
	}
	return "the provider did not accept the call"
}

// CodeOf gives an error its Connect code: no provider is unavailable, a budget cap and a rate limit are
// resource exhausted, and a transient upstream error is unavailable.
func CodeOf(err error) error {
	var ce *connect.Error
	var tr *Transient
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ce):
		return err
	case errors.Is(err, ErrNoProvider):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, ErrBudget), errors.Is(err, ErrLimited):
		return connect.NewError(connect.CodeResourceExhausted, err)
	case errors.As(err, &tr):
		return connect.NewError(connect.CodeUnavailable, err)
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, err)
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, err)
	}
	return connect.NewError(connect.CodeUnknown, err)
}

// lost tells whether an error is a call that the provider got and did not answer.
func lost(err error) bool {
	var t *Transient
	return errors.As(err, &t) && t.Lost
}

// lostTries is how often a call is made when its answer gets lost, since each time may be paid.
const lostTries = 2

// Backoff retries transient errors with exponential backoff, then falls back to the next provider.
type Backoff struct {
	Base time.Duration
	Max  int
}

// Name names the hook.
func (Backoff) Name() string { return "retry" }

// OnError retries a transient error after base * 2^(attempt-1), or later when the provider asked for a longer wait. One
// that asks for a second each time would otherwise use up every attempt within a few seconds. A call whose answer got
// lost is tried once more at most.
func (r Backoff) OnError(_ context.Context, call *Call) (Decision, time.Duration) {
	var t *Transient
	if !errors.As(call.Err, &t) {
		return Fail, 0
	}
	most := max(1, r.Max)
	if t.Lost {
		most = min(most, lostTries)
	}
	if call.Attempt >= most {
		return Fallback, 0
	}
	return Retry, max(t.RetryAfter, r.Base<<(call.Attempt-1))
}

// The gateway every domain calls. It routes a call to a provider, runs the hook chain around it, retries and falls
// back as the error hooks decide, and checks each tool use the model asks for.

// HashProvider is the name of the built-in provider that embeds with a hash of words. It is no model.
const HashProvider = "hash"

// EmbedStep is the step that turns text into vectors. Every other step generates text.
const EmbedStep = "embed"

// ErrNoProvider is returned when no registered provider serves a call.
var ErrNoProvider = errors.New("llm: no provider serves this call, " +
	"add one on the screen Models, under models.providers or a route under models.routes")

// Gateway holds the providers, the hooks and the routes.
type Gateway struct {
	mu        sync.RWMutex
	providers map[string]*entry
	hooks     []Hook
	routes    Routes
	routeFn   RouteFunc
	ownFn     OwnProviders
	maxTries  int
}

// New makes a gateway with static routes.
func New(routes Routes) *Gateway {
	return &Gateway{providers: map[string]*entry{}, routes: routes, maxTries: 4}
}

// Register adds a provider of the operator under its name, with the models that its Info registers.
func (s *Gateway) Register(p Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info := p.Info()
	s.providers[info.GetName()] = &entry{Provider: p, info: info}
}

// Has tells whether the operator registered a provider under a name.
func (s *Gateway) Has(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.providers[name] != nil
}

// Use appends hooks to the chain.
func (s *Gateway) Use(h ...Hook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, h...)
}

// RouteWith installs a dynamic route function, consulted before the static routes.
func (s *Gateway) RouteWith(fn RouteFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routeFn = fn
}

// Generate answers a chat request.
func (s *Gateway) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	resp, err := s.do(ctx, gatewayv1.Capability_CAPABILITY_GENERATE, s.prepareGenerate(ctx, req), req,
		func(ctx context.Context, p Provider, r proto.Message) (proto.Message, error) {
			return p.(Generator).Generate(ctx, r.(*gatewayv1.GenerateRequest))
		})
	if err != nil {
		return nil, err
	}
	return resp.(*gatewayv1.GenerateResponse), nil
}

// Embed turns texts into vectors.
func (s *Gateway) Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	resp, err := s.do(ctx, gatewayv1.Capability_CAPABILITY_EMBED, s.prepareEmbed(ctx, req), req,
		func(ctx context.Context, p Provider, r proto.Message) (proto.Message, error) {
			return p.(Embedder).Embed(ctx, r.(*gatewayv1.EmbedRequest))
		})
	if err != nil {
		return nil, err
	}
	return resp.(*gatewayv1.EmbedResponse), nil
}

// Decide picks one of a closed set of options. A provider's choice outside the set is an error.
func (s *Gateway) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	resp, err := s.do(ctx, gatewayv1.Capability_CAPABILITY_DECIDE, s.prepareDecide(ctx, req), req,
		func(ctx context.Context, p Provider, r proto.Message) (proto.Message, error) {
			out, err := p.(Decider).Decide(ctx, r.(*gatewayv1.DecideRequest))
			if err == nil && !inSet(out.GetChoice(), req.GetOptions()) {
				return nil, &BrokenStream{Usage: out.GetUsage(), Err: fmt.Errorf(
					"llm: provider chose %q, which is not one of the options", out.GetChoice())}
			}
			return out, err
		})
	if err != nil {
		return nil, err
	}
	return resp.(*gatewayv1.DecideResponse), nil
}

// inSet tells whether a value is one of the options.
func inSet(v string, options []string) bool {
	for _, o := range options {
		if o == v {
			return true
		}
	}
	return false
}

type invoke func(ctx context.Context, p Provider, req proto.Message) (proto.Message, error)

// do runs one call along its route, with hooks, retries and fallback.
func (s *Gateway) do(ctx context.Context, c gatewayv1.Capability, m *commonv1.ModelSpec, req proto.Message,
	fn invoke) (proto.Message, error) {
	cc := withProvider(contextOf(req), m)
	route, err := s.route(ctx, cc, c, m.GetModel())
	if err != nil {
		return nil, err
	}
	asked := longest(req)
	var last error
	for i, w := range route {
		w.settle(req, m, cc.GetStep(), asked)
		call := callOf(w, c, cc, req)
		call.More = i < len(route)-1
		resp, decision, err := s.tryProvider(ctx, call, w.Provider, fn)
		if err == nil {
			return resp, nil
		}
		last = err
		if decision != Fallback {
			return nil, err
		}
	}
	return nil, last
}

// callOf is a call to one provider of a route.
func callOf(w way, c gatewayv1.Capability, cc *gatewayv1.CallContext, req proto.Message) *Call {
	return &Call{Capability: c, Context: cc, Model: NameOf(w.model), Provider: w.info.GetName(), Owner: w.owner,
		About: w.info, Settings: w.model, Request: req, price: w.price}
}

// longest is the longest answer that a request asks for, 0 when it does not say.
func longest(req proto.Message) int32 {
	if g, ok := req.(*gatewayv1.GenerateRequest); ok {
		return g.GetMaxTokens()
	}
	return 0
}

// tryProvider calls one provider, retrying while the error hooks ask for it. Once it was tried as often as the gateway
// allows, a call that a hook would try again moves on to the next provider. So does one that found no turn in time.
func (s *Gateway) tryProvider(ctx context.Context, call *Call, p Provider, fn invoke) (proto.Message, Decision,
	error) {
	for call.Attempt = 1; ; call.Attempt++ {
		if err := s.attempt(ctx, call, p, fn); errors.Is(err, ErrLimited) {
			return nil, Fallback, err
		} else if err != nil {
			return nil, Fail, err
		}
		if call.Err == nil {
			return call.Response, Fail, nil
		}
		d, wait := s.onError(ctx, call)
		if d == Again {
			call.Attempt--
			continue
		}
		if d == Retry && call.Attempt >= s.maxTries {
			d = Fallback
		}
		if d != Retry {
			return nil, d, call.Err
		}
		if err := basic.Sleep(ctx, wait); err != nil {
			return nil, Fail, err
		}
	}
}

// attempt makes one attempt. What came of it is on the call: a response, or the error for the error hooks. The error it
// returns itself ends the call: a hook refused it before the provider was asked, or could not close its books.
func (s *Gateway) attempt(ctx context.Context, call *Call, p Provider, fn invoke) error {
	call.Started, call.Err, call.Response, call.Usage = time.Now(), nil, nil, nil
	if err := s.before(ctx, call); err != nil {
		call.Err, call.Response = err, nil
		return errors.Join(err, s.finished(ctx, call))
	}
	if call.Response == nil {
		call.Started = time.Now()
		if resp, err := fn(ctx, p, call.Request); err != nil {
			call.Err, call.Usage = err, usedBy(call, &produced{}, err)
		} else {
			call.Response = resp
		}
	}
	if call.Err == nil {
		call.Err = s.after(ctx, call)
	}
	return s.finished(ctx, call)
}

// paidFor is the usage an error carries, nil when the provider named none.
func paidFor(err error) *gatewayv1.Usage {
	var broken *BrokenStream
	if errors.As(err, &broken) {
		return broken.Usage
	}
	return nil
}

// finished runs the AfterAttempt hooks, all of them, also when the caller has gone away.
func (s *Gateway) finished(ctx context.Context, call *Call) error {
	ctx = context.WithoutCancel(ctx)
	var errs []error
	for _, h := range s.chain() {
		if a, ok := h.(AfterAttempt); ok {
			if err := a.AfterAttempt(ctx, call); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", h.Name(), err))
			}
		}
	}
	return errors.Join(errs...)
}

// The registry: which providers there are, which models each may use, and the settings of each model. The operator
// registers providers for everybody, and a workspace registers its own. The gateway asks no provider what it has: a
// model that nobody registered does not exist here.

// entry is a registered provider. Owner is the workspace that registered it, empty when the operator did.
type entry struct {
	Provider
	info  *gatewayv1.ProviderInfo
	owner string
}

// way is a provider and the model of it that takes a call.
type way struct {
	*entry
	model *gatewayv1.Model
}

// NameOf is what requests call a registered model.
func NameOf(m *gatewayv1.Model) string { return cmp.Or(m.GetName(), m.GetId()) }

// isSize tells whether a name stands for a size of model rather than for one of them. Each step asks for a size until
// somebody names a model.
func isSize(model string) bool { return slices.Contains([]string{"", fast, strong, judge}, model) }

// model is the registered model of the provider that takes a call of a kind, nil when it has none. Name is what the
// request says: a model by its name or its id, or a size, which the first model takes that stands for it, else the
// first that there is. A provider that is registered without models, as in tests, takes every name as it is.
func (e *entry) model(c gatewayv1.Capability, name string) *gatewayv1.Model {
	if len(e.info.GetModels()) == 0 {
		return &gatewayv1.Model{Id: name}
	}
	embeds := c == gatewayv1.Capability_CAPABILITY_EMBED
	all := slices.DeleteFunc(slices.Clone(e.info.GetModels()), func(m *gatewayv1.Model) bool {
		return m.GetEmbeds() != embeds
	})
	for _, fits := range []func(*gatewayv1.Model) bool{
		func(m *gatewayv1.Model) bool { return NameOf(m) == name },
		func(m *gatewayv1.Model) bool { return m.GetId() == name },
		func(m *gatewayv1.Model) bool { return slices.Contains(m.GetStandsFor(), name) },
		func(*gatewayv1.Model) bool { return isSize(name) },
	} {
		if i := slices.IndexFunc(all, fits); i >= 0 {
			return all[i]
		}
	}
	return nil
}

// capable tells whether a provider can take a call of a kind at all.
func (e *entry) capable(c gatewayv1.Capability) bool { return Supports(e.Provider, c) }

// OwnProviders gives the providers that a workspace has registered itself, in the order of their names.
type OwnProviders func(ctx context.Context, tenant string) ([]Provider, error)

// OwnWith installs the source of the providers of each workspace.
func (s *Gateway) OwnWith(fn OwnProviders) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ownFn = fn
}

// tenantOf is the workspace that a call belongs to: that of the context, else of the call.
func tenantOf(ctx context.Context, cc *gatewayv1.CallContext) string {
	if sc, ok := scope.From(ctx); ok {
		return sc.Tenant
	}
	return cmp.Or(cc.GetScope().GetTenant(), scope.Default.Tenant)
}

// own are the providers of a workspace.
func (s *Gateway) own(ctx context.Context, tenant string) ([]*entry, error) {
	s.mu.RLock()
	fn := s.ownFn
	s.mu.RUnlock()
	if fn == nil {
		return nil, nil
	}
	all, err := fn(ctx, tenant)
	out := make([]*entry, len(all))
	for i, p := range all {
		out[i] = &entry{Provider: p, info: p.Info(), owner: tenant}
	}
	return out, err
}

// shared are the providers of the operator under some names, all of them by name when there are none. The hash of words
// is then the last, so that a registered model that makes vectors comes before it.
func (s *Gateway) shared(names []string) []*entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(names) == 0 {
		names = SortedKeys(s.providers)
		if i := slices.Index(names, HashProvider); i >= 0 {
			names = append(slices.Delete(names, i, i+1), HashProvider)
		}
	}
	var out []*entry
	for _, n := range names {
		if e, ok := s.providers[n]; ok {
			out = append(out, e)
		}
	}
	return out
}

// named are the providers that the operator's routes have for a step.
func (s *Gateway) named(cc *gatewayv1.CallContext, c gatewayv1.Capability) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.routeFn != nil {
		if names := s.routeFn(cc.GetScope(), c, cc.GetStep()); len(names) > 0 {
			return names
		}
	}
	return s.routes.pick(c, cc.GetStep())
}

// fitting are the ways that some providers have to a model.
func fitting(from []*entry, c gatewayv1.Capability, model string) []way {
	var out []way
	for _, e := range from {
		if !e.capable(c) {
			continue
		}
		if m := e.model(c, model); m != nil {
			out = append(out, way{e, m})
		}
	}
	return out
}

// route returns the ways to answer a call, best first. The provider that the call names is the only one. Otherwise the
// workspace's own come before those on the operator's route, which take only what no own one can, so that nobody pays
// for a call that somebody else's key was meant for. A model that a request names and that is not on the route is
// looked for with every provider. Vectors always come from the operator's, since all of an index has to be of one
// model.
func (s *Gateway) route(ctx context.Context, cc *gatewayv1.CallContext, c gatewayv1.Capability, model string) ([]way,
	error) {
	own, err := s.own(ctx, tenantOf(ctx, cc))
	if err != nil {
		return nil, fmt.Errorf("the providers of the workspace cannot be read: %w", err)
	}
	if name := cc.GetProvider(); name != "" {
		all := slices.DeleteFunc(append(own, s.shared([]string{name})...), func(e *entry) bool {
			return e.info.GetName() != name
		})
		return whyNone(fitting(all[:min(1, len(all))], c, model), model, all, c)
	}
	if c != gatewayv1.Capability_CAPABILITY_EMBED {
		if out := fitting(own, c, model); len(out) > 0 {
			return out, nil
		}
	}
	all := s.shared(s.named(cc, c))
	out := fitting(all, c, model)
	if len(out) == 0 && !isSize(model) {
		all = s.shared(nil)
		out = fitting(all, c, model)
	}
	return whyNone(out, model, all, c)
}

// whyNone adds the reason when there is no way to answer a call.
func whyNone(out []way, model string, all []*entry, c gatewayv1.Capability) ([]way, error) {
	if len(out) > 0 {
		return out, nil
	}
	if !isSize(model) && slices.ContainsFunc(all, func(e *entry) bool { return e.capable(c) }) {
		return nil, fmt.Errorf("%w: nobody registered the model %q for it", ErrNoProvider, model)
	}
	return nil, ErrNoProvider
}

// settle writes the registered model with its settings into a request, for the provider that is asked next. What the
// request or the settings say wins over the registration, and that over what the step asks for by itself. Only the
// longest answer of the model is a limit for all of them. Asked is the longest answer that the request asked for.
func (w way) settle(req proto.Message, spec *commonv1.ModelSpec, step string, asked int32) {
	m := w.settled(spec, step)
	switch r := req.(type) {
	case *gatewayv1.GenerateRequest:
		r.Model, r.MaxTokens = m, least(asked, w.model.GetAnswerTokens())
	case *gatewayv1.EmbedRequest:
		r.Model = m
	case *gatewayv1.DecideRequest:
		r.Model = m
	}
}

// settled are the settings of a call to the registered model.
func (w way) settled(spec *commonv1.ModelSpec, step string) *commonv1.ModelSpec {
	own := &commonv1.ModelSpec{Effort: w.model.GetEffort(), Temperature: w.model.Temperature,
		Options: w.model.GetOptions()}
	out := &commonv1.ModelSpec{}
	if step != EmbedStep {
		out.Effort = cmp.Or(Defaults[step].GetEffort(), Defaults["default"].GetEffort())
	}
	merge(out, own)
	merge(out, spec)
	out.Model, out.MaxTokens = w.model.GetId(), least(out.GetMaxTokens(), w.model.GetAnswerTokens())
	if own.Effort == NoEffort || out.Effort == NoEffort {
		out.Effort = ""
	}
	return out
}

// NoEffort is the effort of a model that takes none.
const NoEffort = "none"

// least is the smaller of two limits, where 0 is none.
func least(a, b int32) int32 {
	if a <= 0 || b <= 0 {
		return max(a, b)
	}
	return min(a, b)
}

// price fills in what a usage costs with the registered prices, unless the provider said what it cost. Model is the one
// that answered, which may be another registered one than was asked, or the same under a longer name with a date.
func (w way) price(model string, u *gatewayv1.Usage) {
	if u == nil || u.CostUsd != 0 {
		return
	}
	best := w.model
	for _, m := range w.info.GetModels() {
		if strings.HasPrefix(model, m.GetId()) && (len(m.GetId()) > len(best.GetId()) ||
			!strings.HasPrefix(model, best.GetId())) {
			best = m
		}
	}
	Cost(best, u)
}

// Serves tells whether a model is set up for a step in the scope of the context: a provider that is more than the
// built-in hash of words. It calls nobody.
func (s *Gateway) Serves(ctx context.Context, step string) bool {
	return slices.ContainsFunc(s.serving(ctx, step, Resolve(ctx, step, nil)), func(w way) bool {
		return w.info.GetName() != HashProvider
	})
}

// Choices are the models that a request may name for a step in the scope of the context: every registered one that
// writes, the standard one first and then those of the workspace. A vector fits only others of the same model, so the
// step that makes them has no more than its standard.
func (s *Gateway) Choices(ctx context.Context, step string) []*gatewayv1.ModelChoice {
	first := s.serving(ctx, step, Resolve(ctx, step, nil))
	if len(first) == 0 || first[0].info.GetName() == HashProvider {
		return nil
	}
	out := []*gatewayv1.ModelChoice{first[0].choice()}
	if step == EmbedStep {
		return out
	}
	own, err := s.own(ctx, tenantOf(ctx, nil))
	if err != nil {
		slog.WarnContext(ctx, "the model providers of a workspace cannot be read", "err", err)
	}
	for _, e := range append(own, s.shared(nil)...) {
		for _, m := range e.info.GetModels() {
			w := way{e, m}
			if e.capable(gatewayv1.Capability_CAPABILITY_GENERATE) && !m.GetEmbeds() && !w.is(first[0]) {
				out = append(out, w.choice())
			}
		}
	}
	return out
}

// is tells whether two ways lead to the same registered model.
func (w way) is(o way) bool {
	return w.owner == o.owner && w.info.GetName() == o.info.GetName() && NameOf(w.model) == NameOf(o.model)
}

// choice describes the registered model for whoever picks one.
func (w way) choice() *gatewayv1.ModelChoice {
	return &gatewayv1.ModelChoice{Provider: w.info.GetName(), Kind: w.info.GetKind(), Model: NameOf(w.model),
		Id: w.model.GetId(), About: w.model}
}

// Offers tells whether what a request names for a step is one of its choices. What the request leaves out is that of
// the standard.
func (s *Gateway) Offers(ctx context.Context, step string, spec *commonv1.ModelSpec) bool {
	all := s.Choices(ctx, step)
	if len(all) == 0 {
		return false
	}
	name, model := spec.GetProvider(), cmp.Or(spec.GetModel(), all[0].Model)
	return isSize(model) && name == "" || slices.ContainsFunc(all, func(c *gatewayv1.ModelChoice) bool {
		return (name == "" || c.Provider == name) && (c.Model == model || c.Id == model)
	})
}

// EmbedsWith names the provider that makes vectors for a scope first, and its own name for the model, as far as they
// are known without a call.
func (s *Gateway) EmbedsWith(ctx context.Context, spec *commonv1.ModelSpec) (provider, model string) {
	ways := s.serving(ctx, EmbedStep, spec)
	if len(ways) == 0 {
		return spec.GetProvider(), spec.GetModel()
	}
	return ways[0].info.GetName(), ways[0].model.GetId()
}

// Settle says which registered model takes a step, with the settings that hold for it. It is the spec itself when none
// does.
func (s *Gateway) Settle(ctx context.Context, step string, spec *commonv1.ModelSpec) *commonv1.ModelSpec {
	ways := s.serving(ctx, step, spec)
	if len(ways) == 0 {
		return spec
	}
	out := ways[0].settled(spec, step)
	out.Provider = ways[0].info.GetName()
	return out
}

// serving are the ways to a step in the scope of the context, with the model settled for it.
func (s *Gateway) serving(ctx context.Context, step string, spec *commonv1.ModelSpec) []way {
	c := gatewayv1.Capability_CAPABILITY_GENERATE
	if step == EmbedStep {
		c = gatewayv1.Capability_CAPABILITY_EMBED
	}
	sc, ok := scope.From(ctx)
	if !ok {
		sc = scope.Default
	}
	cc := withProvider(&gatewayv1.CallContext{Step: step, Scope: &commonv1.Scope{Tenant: sc.Tenant,
		Namespace: sc.Namespace}}, spec)
	out, err := s.route(ctx, cc, c, spec.GetModel())
	if err != nil && !errors.Is(err, ErrNoProvider) {
		slog.WarnContext(ctx, "no model can be found for a step", "step", step, "err", err)
	}
	return out
}

// before runs the BeforeRequest hooks.
func (s *Gateway) before(ctx context.Context, call *Call) error {
	for _, h := range s.chain() {
		if b, ok := h.(BeforeRequest); ok {
			if err := b.BeforeRequest(ctx, call); err != nil {
				return fmt.Errorf("%s: %w", h.Name(), err)
			}
		}
	}
	return nil
}

// after fills the usage, runs OnToolCall for each tool use, then the AfterResponse hooks.
func (s *Gateway) after(ctx context.Context, call *Call) error {
	call.Usage = usageOf(call.Response)
	g, ok := call.Response.(*gatewayv1.GenerateResponse)
	if call.price != nil && !g.GetCached() {
		call.price(cmp.Or(g.GetModel(), call.ModelID()), call.Usage)
	}
	if ok {
		if err := s.toolCalls(ctx, call, g); err != nil {
			return err
		}
	}
	return s.answered(ctx, call)
}

// notesKey is the context key of the notes about which models answered.
type notesKey struct{}

// notes are the models that answered in a context, by the step they took.
type notes struct {
	mu sync.Mutex
	by map[string]string
}

// Noting returns a context in which the gateway notes which model took each step, and what reads the notes.
func Noting(ctx context.Context) (context.Context, func() map[string]string) {
	n := &notes{by: map[string]string{}}
	return context.WithValue(ctx, notesKey{}, n), func() map[string]string {
		n.mu.Lock()
		defer n.mu.Unlock()
		return maps.Clone(n.by)
	}
}

// note writes down the model behind an answer: the one the provider says it was, else the one that was asked for.
func note(ctx context.Context, call *Call) {
	n, ok := ctx.Value(notesKey{}).(*notes)
	if !ok || call.Capability == gatewayv1.Capability_CAPABILITY_EMBED {
		return
	}
	model := call.ModelID()
	if g, ok := call.Response.(*gatewayv1.GenerateResponse); ok {
		model = cmp.Or(g.GetModel(), model)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.by[call.Context.GetStep()] = model
}

// answered notes the model and runs the AfterResponse hooks.
func (s *Gateway) answered(ctx context.Context, call *Call) error {
	note(ctx, call)
	for _, h := range s.chain() {
		if a, ok := h.(AfterResponse); ok {
			if err := a.AfterResponse(ctx, call); err != nil {
				return fmt.Errorf("%s: %w", h.Name(), err)
			}
		}
	}
	return nil
}

// toolCalls runs the OnToolCall hooks for every tool use of an answer.
func (s *Gateway) toolCalls(ctx context.Context, call *Call, g *gatewayv1.GenerateResponse) error {
	for _, part := range g.GetContent() {
		use := part.GetToolUse()
		if use == nil {
			continue
		}
		for _, h := range s.chain() {
			if t, ok := h.(OnToolCall); ok {
				if err := t.OnToolCall(ctx, call, use); err != nil {
					return fmt.Errorf("%s: %w", h.Name(), err)
				}
			}
		}
	}
	return nil
}

// onError asks the OnError hooks what to do. The first that does not say Fail wins.
func (s *Gateway) onError(ctx context.Context, call *Call) (Decision, time.Duration) {
	for _, h := range s.chain() {
		if e, ok := h.(OnError); ok {
			if d, wait := e.OnError(ctx, call); d != Fail {
				return d, wait
			}
		}
	}
	return Fail, 0
}

// chain is a copy of the hooks.
func (s *Gateway) chain() []Hook {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Hook(nil), s.hooks...)
}

// usageOf reads the usage of any response.
func usageOf(m proto.Message) *gatewayv1.Usage {
	switch r := m.(type) {
	case *gatewayv1.GenerateResponse:
		return r.GetUsage()
	case *gatewayv1.EmbedResponse:
		return r.GetUsage()
	case *gatewayv1.DecideResponse:
		return r.GetUsage()
	}
	return nil
}

// Providers describes the registered providers, those of the context's workspace first, and the operator's routes. The
// address of an operator's provider stays with the operator.
func (s *Gateway) Providers(ctx context.Context) (*gatewayv1.ProvidersResponse, error) {
	own, err := s.own(ctx, tenantOf(ctx, nil))
	out := &gatewayv1.ProvidersResponse{Routes: map[string]string{}}
	for _, e := range own {
		info := proto.CloneOf(e.info)
		info.Own = true
		out.Providers = append(out.Providers, info)
	}
	for _, e := range s.shared(nil) {
		info := proto.CloneOf(e.info)
		info.Url = ""
		out.Providers = append(out.Providers, info)
	}
	for k, v := range s.routes {
		out.Routes[k] = fmt.Sprint(v)
	}
	return out, err
}

// prepareGenerate resolves a chat request's model settings in place and returns them.
func (s *Gateway) prepareGenerate(ctx context.Context, req *gatewayv1.GenerateRequest) *commonv1.ModelSpec {
	req.Model = ResolveSpec(ctx, req.GetContext().GetStep(), req.GetModel())
	if req.GetMaxTokens() == 0 {
		req.MaxTokens = req.GetModel().GetMaxTokens()
	}
	return req.GetModel()
}

// prepareEmbed resolves an embedding request's model settings in place and returns them.
func (s *Gateway) prepareEmbed(ctx context.Context, req *gatewayv1.EmbedRequest) *commonv1.ModelSpec {
	step := req.GetContext().GetStep()
	if step == "" {
		step = "embed"
	}
	req.Model = ResolveSpec(ctx, step, req.GetModel())
	return req.GetModel()
}

// prepareDecide resolves a decision request's model settings in place and returns them.
func (s *Gateway) prepareDecide(ctx context.Context, req *gatewayv1.DecideRequest) *commonv1.ModelSpec {
	req.Model = ResolveSpec(ctx, req.GetContext().GetStep(), req.GetModel())
	return req.GetModel()
}

// contextOf returns the call context any request carries.
func contextOf(req proto.Message) *gatewayv1.CallContext {
	if r, ok := req.(interface{ GetContext() *gatewayv1.CallContext }); ok {
		return r.GetContext()
	}
	return nil
}

// withProvider pins the route to the provider a model spec names, unless the call context already names one.
func withProvider(cc *gatewayv1.CallContext, m *commonv1.ModelSpec) *gatewayv1.CallContext {
	if m.GetProvider() == "" || cc.GetProvider() != "" {
		return cc
	}
	out := &gatewayv1.CallContext{}
	if cc != nil {
		out = proto.Clone(cc).(*gatewayv1.CallContext)
	}
	out.Provider = m.GetProvider()
	return out
}

// The hook chain. A hook implements any of the hook interfaces, the service calls them in registration order.

// Call is one model call as the hooks see it.
type Call struct {
	Capability gatewayv1.Capability
	Context    *gatewayv1.CallContext
	Model      string // what people call it
	Provider   string
	// Owner is the workspace that registered the provider, empty when the operator did.
	Owner string
	// About is the provider as it is registered, and Settings the model of it that is asked.
	About    *gatewayv1.ProviderInfo
	Settings *gatewayv1.Model
	Request  proto.Message
	Response proto.Message
	Usage    *gatewayv1.Usage
	Started  time.Time
	Attempt  int
	Err      error
	// Hold names what the ledger has set aside for this attempt, empty when it set nothing aside.
	Hold string
	// Turn is the turn that the limits gave this attempt, nil when it needed none.
	Turn *Turn
	// More says that the route has another provider after this one.
	More bool

	price func(model string, u *gatewayv1.Usage)
	until time.Time
}

// ModelID is the name under which the provider knows the model of the call.
func (c *Call) ModelID() string {
	return cmp.Or(specOf(c.Request).GetModel(), c.Settings.GetId(), c.Model)
}

// Hook is anything in the chain, it implements one or more of the interfaces below.
type Hook interface {
	Name() string
}

// BeforeRequest runs before the provider is called. It may change call.Request, or set call.Response to answer
// without calling the provider. An error refuses the call (a budget cap, a policy).
type BeforeRequest interface {
	BeforeRequest(ctx context.Context, call *Call) error
}

// AfterResponse runs after a successful answer.
type AfterResponse interface {
	AfterResponse(ctx context.Context, call *Call) error
}

// AfterAttempt runs once at the end of every attempt that got as far as BeforeRequest, whether it was answered, refused
// by a hook or failed, and before a failed one is tried again. The call has its usage when it cost something, and its
// error when it failed. The context has not ended, also when the caller's has. An error fails the call.
type AfterAttempt interface {
	AfterAttempt(ctx context.Context, call *Call) error
}

// AfterBrokenStream runs after a stream that broke off once the provider had started to work, which costs money too.
// The call has its error and no response, and its usage as far as it is known, with an estimate for the rest. OnError
// runs after it, as for every failure.
type AfterBrokenStream interface {
	AfterBrokenStream(ctx context.Context, call *Call) error
}

// OnToolCall runs for each tool use in an answer. An error refuses the tool use, and the call fails.
type OnToolCall interface {
	OnToolCall(ctx context.Context, call *Call, use *gatewayv1.ToolUse) error
}

// Decision is what an error hook wants done after a failure.
type Decision int

const (
	// Fail returns the error to the caller.
	Fail Decision = iota
	// Retry calls the same provider again after the wait.
	Retry
	// Fallback moves on to the next provider of the route.
	Fallback
	// Again calls the same provider again and does not count the attempt. The hook that asks for it has to refuse the
	// call at some point, before the provider is asked.
	Again
)

// OnError runs after a failure and says what to do next, and how long to wait first.
type OnError interface {
	OnError(ctx context.Context, call *Call) (Decision, time.Duration)
}

// A small HTTP helper for typed provider adapters: JSON in and out, auth headers, and transient errors for rate
// limits and overload, so an adapter for an HTTP-and-JSON upstream is mostly its request and response types.

// Timeout is how long one request to a provider may take, stream included.
const Timeout = 10 * time.Minute

// upstream is the client for providers.
var upstream = &http.Client{Timeout: Timeout}

// stay is the rule of a client that follows no redirect.
func stay(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// HTTP posts JSON to one upstream. It follows no redirect, whatever the client: the key and the prompt go to the
// address that the operator gave and to no other.
type HTTP struct {
	BaseURL string
	Client  *http.Client // one that waits up to Timeout when nil
	Headers func(ctx context.Context) (map[string]string, error)
}

// PostJSON sends in as JSON to path and decodes the answer into out. 429 and 5xx answers, and 402 with a time to try
// again, are Transient errors that carry the upstream's Retry-After. So are failed connections, and those that failed
// after the request was sent are Lost.
func (h HTTP) PostJSON(ctx context.Context, path string, in, out any) error {
	body, err := h.post(ctx, path, in)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, 64<<20))
	if err != nil {
		return &Transient{Err: err, Lost: true}
	}
	return json.Unmarshal(data, out)
}

// PostStream sends in as JSON to path and returns the answer's body for the caller to read as a stream (server-sent
// events, JSON lines). Errors are as for PostJSON, the caller closes the body.
func (h HTTP) PostStream(ctx context.Context, path string, in any) (io.ReadCloser, error) {
	return h.post(ctx, path, in)
}

// post sends one JSON request and returns the body of a successful answer.
func (h HTTP) post(ctx context.Context, path string, in any) (io.ReadCloser, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	var sent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(w httptrace.WroteRequestInfo) { sent.Store(w.Err == nil) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := h.setHeaders(ctx, req); err != nil {
		return nil, err
	}
	client := *cmp.Or(h.Client, upstream)
	client.CheckRedirect = stay
	resp, err := client.Do(req)
	if err != nil {
		return nil, &Transient{Err: err, Lost: sent.Load()}
	}
	if resp.StatusCode < 300 {
		return resp.Body, nil
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	limited := isLimit(resp)
	if limited || resp.StatusCode >= 500 {
		return nil, &Transient{Err: fmt.Errorf("upstream answered %d: %.300s", resp.StatusCode, data),
			RetryAfter: retryAfter(resp.Header, time.Now()), Limited: limited}
	}
	return nil, fmt.Errorf("upstream answered %d: %.300s", resp.StatusCode, data)
}

// isLimit tells whether an upstream refused a request only for now: with 429, or with 402 and a time to try again.
// OpenRouter sends the latter when the requests that are still open hold the rest of the credit.
func isLimit(resp *http.Response) bool {
	return resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusPaymentRequired && resp.Header.Get("Retry-After") != "")
}

// setHeaders adds the adapter's headers (auth, versions) to a request.
func (h HTTP) setHeaders(ctx context.Context, req *http.Request) error {
	if h.Headers == nil {
		return nil
	}
	hs, err := h.Headers(ctx)
	if err != nil {
		return err
	}
	for k, v := range hs {
		req.Header.Set(k, v)
	}
	return nil
}

// retryAfter is how long an upstream asks to wait: its Retry-After header, in seconds or as a date, else the
// X-RateLimit-Reset header as milliseconds since 1970, as OpenRouter sends it. It is 0 when neither can be read.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := h.Get("Retry-After")
	if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 && n < maxWait.Seconds() {
		return time.Duration(n * float64(time.Second))
	}
	if at, err := http.ParseTime(v); err == nil {
		return min(max(0, at.Sub(now)), maxWait)
	}
	if ms, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && ms > 1e12 {
		return min(max(0, time.UnixMilli(ms).Sub(now)), maxWait)
	}
	return 0
}

// maxWait is the longest wait that is read from an upstream.
const maxWait = 24 * time.Hour

// The rate limits. A provider refuses calls that come too fast, and one user of Argus can ask so much that the others
// get nothing. So before a call is made, a Limiter gives it a turn, and the call waits until then. The turns are given
// out in one place for every process that shares the Limiter. When a provider still says that it gets too many calls,
// all calls to that model pause.

// Limiter gives calls their turns.
type Limiter interface {
	// Take books the next turn of a call. When the turn is too far away it books nothing and says when it would be.
	// A call that had to wait comes back when its turn has come, since it may have to wait for something else too.
	Take(ctx context.Context, call *Call, want Want) (Turn, error)
	// Refused pauses the model of a call that its provider refused, for as long as the provider asked, or a time that
	// grows with every refusal when it asked for none.
	Refused(ctx context.Context, call *Call, after time.Duration) error
	// Answered counts the tokens that an answered call used on top of those its turn counted, which may be fewer.
	Answered(ctx context.Context, call *Call, more int) error
}

// Want is what a call asks a Limiter for.
type Want struct {
	Tokens int
	// Within is how far away the turn may be.
	Within time.Duration
	// Moving is a call that goes to another provider rather than wait for the end of a pause.
	Moving bool
	// After is the turn that the call has waited for, nil when it asks for the first time.
	After *Turn
}

// Turn is when a call may be made. One without a wait means now.
type Turn struct {
	Wait   time.Duration
	Booked bool
	// Why names what the call waits for.
	Why string
	// Tokens is what was counted for the call.
	Tokens int
	// State is for the Limiter that gave the turn.
	State any
}

// ErrLimited is wrapped by the error of a call that found no turn in time. That error is a Transient.
var ErrLimited = errors.New("llm: too many calls to models at the moment")

// Patience is how long a call waits for its turn when its context names no other time. Somebody may be watching.
const Patience = time.Minute

// LongPatience is how long the calls of work in the background wait, such as jobs and extraction runs.
const LongPatience = 15 * time.Minute

// patienceKey is the context key of the patience.
type patienceKey struct{}

// WithPatience returns a context whose calls wait up to d for their turn.
func WithPatience(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, patienceKey{}, d)
}

// waitsUntil is when a call that starts now gives up. A turn after the context's deadline is of no use.
func waitsUntil(ctx context.Context) time.Time {
	d, ok := ctx.Value(patienceKey{}).(time.Duration)
	if !ok {
		d = Patience
	}
	until := time.Now().Add(d)
	if end, ok := ctx.Deadline(); ok && end.Before(until) {
		return end
	}
	return until
}

// Limits makes every call wait for its turn. Use it before the Budget, so that no money is set aside for a call that
// waits, and before Backoff, whose waits are too short for a limit.
type Limits struct {
	Limiter Limiter
}

// Name names the hook.
func (Limits) Name() string { return "limits" }

// BeforeRequest waits until the call may be made. The built-in hash of words asks nobody and needs no turn.
func (l Limits) BeforeRequest(ctx context.Context, call *Call) error {
	call.Turn = nil
	if call.Response != nil || call.Provider == HashProvider {
		return nil
	}
	if call.until.IsZero() {
		call.until = waitsUntil(ctx)
	}
	want := Want{Tokens: promptTokens(call.Request), Moving: call.More}
	for {
		want.Within = max(0, time.Until(call.until))
		turn, err := l.Limiter.Take(ctx, call, want)
		if err != nil {
			return fmt.Errorf("the turn of a call cannot be booked: %w", err)
		}
		if !turn.Booked {
			countWait(call, "refused", 0)
			return &Transient{RetryAfter: turn.Wait, Err: fmt.Errorf("%w: %s, the next turn is in %s", ErrLimited,
				turn.Why, turn.Wait.Round(time.Second))}
		}
		if turn.Wait <= 0 {
			call.Turn = &turn
			return nil
		}
		countWait(call, "waited", turn.Wait)
		if err := basic.Sleep(ctx, turn.Wait); err != nil {
			return err
		}
		want.After = &turn
	}
}

// countWait reports a call that could not be made at once.
func countWait(call *Call, outcome string, d time.Duration) {
	tags := map[string]string{"provider": call.Provider, "model": call.ModelID()}
	if d > 0 {
		telemetry.Count("argus.llm.rate_limit_wait_s", d.Seconds(), tags)
	}
	telemetry.Count("argus.llm.rate_limited", 1, map[string]string{"provider": tags["provider"],
		"model": tags["model"], "outcome": outcome})
}

// AfterAttempt counts what an answered call really used. The call is paid by then, so a failure is only logged.
func (l Limits) AfterAttempt(ctx context.Context, call *Call) error {
	if call.Turn == nil || call.Usage == nil {
		return nil
	}
	u := call.Usage
	used := int(u.GetInputTokens()) + int(u.GetCacheReadTokens()) + int(u.GetCacheWriteTokens()) +
		int(u.GetOutputTokens())
	if err := l.Limiter.Answered(ctx, call, used-call.Turn.Tokens); err != nil {
		slog.WarnContext(ctx, "the tokens of a model call are missing from the rate limits", "error", err,
			"provider", call.Provider, "model", call.ModelID())
	}
	return nil
}

// OnError pauses the model that a provider refused because it gets too many calls. The call then moves on to the next
// provider, or gets in line again when there is none.
func (l Limits) OnError(ctx context.Context, call *Call) (Decision, time.Duration) {
	var t *Transient
	if !errors.As(call.Err, &t) || !t.Limited {
		return Fail, 0
	}
	countWait(call, "paused", 0)
	if err := l.Limiter.Refused(context.WithoutCancel(ctx), call, t.RetryAfter); err != nil {
		slog.WarnContext(ctx, "a model that gets too many calls cannot be paused", "error", err, "provider",
			call.Provider, "model", call.ModelID())
		return Fail, 0
	}
	if call.More {
		return Fallback, 0
	}
	return Again, 0
}

// promptTokens says roughly how many tokens a request sends. The answer is counted once it is there.
func promptTokens(req proto.Message) int {
	n := 0
	switch r := req.(type) {
	case *gatewayv1.GenerateRequest:
		return int(EstimatePrompt(r))
	case *gatewayv1.EmbedRequest:
		for _, t := range r.GetTexts() {
			n += int(EstimateTokens(t))
		}
	case *gatewayv1.DecideRequest:
		n = int(EstimateTokens(r.GetQuestion()) + EstimateTokens(r.GetInput()))
		for _, o := range r.GetOptions() {
			n += int(EstimateTokens(o) + EstimateTokens(r.GetOptionsHelp()[o]))
		}
	}
	return n
}

// Rate is a limit of so many a minute, kept with one moment: when everything booked so far is used up. Limiters store
// that moment, however many calls there are.
type Rate int

// burst is how many may come at once after a quiet time: a tenth of the limit.
func (r Rate) burst() float64 { return math.Max(1, math.Floor(float64(r)/10)) }

// span is the time that n take. What may come at once is taken off the rate, so that no minute has more than the limit.
func (r Rate) span(n float64) time.Duration {
	return time.Duration(math.Ceil(n * float64(window) / (float64(r) - r.burst() + 1)))
}

// window is the minute of a limit. It has a second to spare, since calls do not all take the same time to arrive.
const window = time.Minute + time.Second

// Next is when n more may come, given the stored moment. More than a whole minute allows counts as a whole minute.
func (r Rate) Next(full, now time.Time, n int) time.Time {
	at := full.Add(r.span(math.Min(float64(n), float64(r)) - r.burst()))
	if at.Before(now) {
		return now
	}
	return at
}

// Book is the moment to store once n were booked to come at a time.
func (r Rate) Book(full, at time.Time, n int) time.Time {
	if full.Before(at) {
		full = at
	}
	return full.Add(r.span(math.Min(float64(n), float64(r))))
}

// More is the moment to store when a call that was booked turns out to need n more, or fewer when n is negative.
func (r Rate) More(full time.Time, n int) time.Time { return full.Add(r.span(float64(n))) }

// Model choice for every call: good defaults per step, which a deployment, a tenant, a request and a step override in
// turn. A ModelSpec is merged field by field, so a request that sets only effort keeps the default model. The built-in
// defaults are the ones the backend was tuned and evaluated with.

const (
	fast   = "fast"
	strong = "strong"
	judge  = "judge"
)

// spec builds a default ModelSpec.
func spec(model, effort string, maxTokens int32) *commonv1.ModelSpec {
	return &commonv1.ModelSpec{Model: model, Effort: effort, MaxTokens: maxTokens}
}

// Defaults are the built-in settings per step. "default" covers any step not listed.
var Defaults = map[string]*commonv1.ModelSpec{
	"default":          spec(fast, "low", 4000),
	"extract":          spec(fast, "medium", 16000),
	"verify":           spec(fast, "low", 2000),
	"cluster":          spec(fast, "low", 4000),
	"define":           spec(fast, "low", 2000),
	"same_concept":     spec(strong, "medium", 3000),
	"choose_parent":    spec(strong, "medium", 3000),
	"curate":           spec(strong, "medium", 6000),
	"canon_types":      spec(strong, "high", 16000),
	"canon_preds":      spec(strong, "high", 16000),
	"taxonomy":         spec(strong, "high", 16000),
	"questions":        spec(fast, "low", 8000),
	"repair":           spec(fast, "medium", 2000),
	"judge":            spec(judge, "high", 6000),
	"contradict":       spec(fast, "low", 2000),
	"summarize":        spec(fast, "low", 6000),
	"name_topics":      spec(fast, "low", 6000),
	"read_pattern":     spec(fast, "medium", 6000),
	"explain_cluster":  spec(fast, "low", 3000),
	"check_clusters":   spec(fast, "medium", 6000),
	"regroup_clusters": spec(fast, "medium", 6000),
	"report_clusters":  spec(fast, "low", 3000),
	"label_documents":  spec(fast, "low", 6000),
	"draft_labels":     spec(strong, "medium", 12000),
	"answer":           spec(fast, "low", 4000),
	"reflect":          spec(fast, "medium", 8000),
	"weigh":            spec(fast, "low", 6000),
	"theme_report":     spec(fast, "medium", 6000),
	"document":         spec(fast, "medium", 8000),
	"grade":            spec(strong, "low", 4000),
	"rerank":           spec(fast, "low", 2000),
	"ask_model":        spec(fast, "low", 2000),
	"investigate":      spec(strong, "medium", 6000),
	"subjects":         spec(strong, "medium", 12000),
	"file_documents":   spec(fast, "low", 4000),
	EmbedStep:          {}, // the embedding model of whichever provider serves it
}

// ScopeModels returns the settings a scope adds for a step (the tenant's, the namespace's and the request's
// settings overrides, already layered), or nil, internal/kit/settings installs one.
type ScopeModels func(ctx context.Context, s scope.Scope, step string) *commonv1.ModelSpec

// Settler says which registered model takes a step, with its settings. The gateway is one.
type Settler func(ctx context.Context, step string, spec *commonv1.ModelSpec) *commonv1.ModelSpec

var (
	scopeMu  sync.RWMutex
	scopeFn  ScopeModels
	settleFn Settler
)

// SetScopeModels installs the source of per-scope settings, and what knows the registered models.
func SetScopeModels(fn ScopeModels, settle Settler) {
	scopeMu.Lock()
	defer scopeMu.Unlock()
	scopeFn, settleFn = fn, settle
}

// Settled is Resolve with the size of the step replaced by the registered model that takes it, for whoever says which
// model it is. A request takes what Resolve gives, so that each provider on its route can put in a model of its own.
func Settled(ctx context.Context, step string, req *commonv1.Models) *commonv1.ModelSpec {
	spec := Resolve(ctx, step, req)
	scopeMu.RLock()
	fn := settleFn
	scopeMu.RUnlock()
	if fn == nil {
		return spec
	}
	return fn(ctx, step, spec)
}

// Resolve gives the settings for one step: built-in defaults, then the scope's settings (deployment, tenant,
// namespace, request overrides), then the request's settings for every step, then the request's settings for this
// step. Later layers win field by field. What is set for every step names a model that writes, so the step that makes
// vectors takes only what is set for itself. The effort is empty while nobody says anything else than the built-in
// default, since the registered model may have one of its own.
func Resolve(ctx context.Context, step string, req *commonv1.Models) *commonv1.ModelSpec {
	out := &commonv1.ModelSpec{}
	if step != EmbedStep {
		merge(out, Defaults["default"])
	}
	merge(out, Defaults[step])
	out.Effort = ""
	scopeMu.RLock()
	fn := scopeFn
	scopeMu.RUnlock()
	if fn != nil {
		s, ok := scope.From(ctx)
		if !ok {
			s = scope.Default
		}
		merge(out, fn(ctx, s, step))
	}
	if step != EmbedStep {
		merge(out, req.GetAll())
	}
	merge(out, req.GetSteps()[step])
	return out
}

// ResolveSpec is Resolve for a call that carries a single spec instead of per-step settings.
func ResolveSpec(ctx context.Context, step string, req *commonv1.ModelSpec) *commonv1.ModelSpec {
	return Resolve(ctx, step, &commonv1.Models{Steps: map[string]*commonv1.ModelSpec{step: req}})
}

// merge copies the fields src sets onto dst.
func merge(dst, src *commonv1.ModelSpec) {
	if src == nil {
		return
	}
	if src.GetProvider() != "" {
		dst.Provider = src.GetProvider()
	}
	if src.GetModel() != "" {
		dst.Model = src.GetModel()
	}
	if src.GetEffort() != "" {
		dst.Effort = src.GetEffort()
	}
	if src.GetMaxTokens() > 0 {
		dst.MaxTokens = src.GetMaxTokens()
	}
	if src.Temperature != nil {
		dst.Temperature = new(src.GetTemperature())
	}
	if src.GetThinkingBudgetTokens() > 0 {
		dst.ThinkingBudgetTokens = src.GetThinkingBudgetTokens()
	}
	if len(src.GetOptions()) > 0 {
		if dst.Options == nil {
			dst.Options = map[string]string{}
		}
		maps.Copy(dst.Options, src.GetOptions())
	}
}

// Out-of-process providers. A plug-in is any server, in any language, that serves argus.llmgateway.v1.ProviderService
// (gRPC, gRPC-Web or Connect JSON). Plugin wraps its client so the router treats it like a provider in the binary.

// Plugin is a provider served by another process.
type Plugin struct {
	client llmgatewayv1connect.ProviderServiceClient
	info   *gatewayv1.ProviderInfo
}

// DialPlugin connects to a plug-in at baseURL and asks what it offers. Without a client it uses one that follows no
// redirect.
func DialPlugin(ctx context.Context, httpClient connect.HTTPClient, baseURL string, opts ...connect.ClientOption) (
	*Plugin, error) {
	if httpClient == nil {
		httpClient = telemetry.Client("model-plugin", &http.Client{CheckRedirect: stay})
	}
	p := NewPlugin(httpClient, baseURL, &gatewayv1.ProviderInfo{Url: baseURL}, opts...)
	return p, p.Describe(ctx)
}

// NewPlugin is a plug-in at baseURL as it is registered. It asks nothing: what the registration does not say about the
// plug-in, Describe finds out.
func NewPlugin(httpClient connect.HTTPClient, baseURL string, info *gatewayv1.ProviderInfo,
	opts ...connect.ClientOption) *Plugin {
	return &Plugin{client: llmgatewayv1connect.NewProviderServiceClient(httpClient, baseURL, opts...), info: info}
}

// Describe asks the plug-in what it can do. Its own name and models count where the registration has none.
func (p *Plugin) Describe(ctx context.Context) error {
	said, err := p.client.Describe(ctx, connect.NewRequest(&gatewayv1.DescribeRequest{}))
	if err != nil {
		return err
	}
	info := proto.CloneOf(p.info)
	info.Name, info.Version = cmp.Or(info.Name, said.Msg.GetName()), said.Msg.GetVersion()
	info.Kind, info.Capabilities = cmp.Or(info.Kind, "plugin"), said.Msg.GetCapabilities()
	if len(info.Models) == 0 {
		info.Models = said.Msg.GetModels()
	}
	p.info = info
	return nil
}

// Info describes the plug-in as it is registered.
func (p *Plugin) Info() *gatewayv1.ProviderInfo { return p.info }

// Offers tells whether the plug-in said it serves a capability.
func (p *Plugin) Offers(c gatewayv1.Capability) bool {
	return slices.Contains(p.info.GetCapabilities(), c)
}

// errNotOffered is returned for a capability the plug-in did not declare.
var errNotOffered = errors.New("llm: the plug-in does not offer this capability")

// Generate forwards a chat request.
func (p *Plugin) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	if !p.Offers(gatewayv1.Capability_CAPABILITY_GENERATE) {
		return nil, errNotOffered
	}
	r, err := p.client.Generate(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, transientIf(err)
	}
	return r.Msg, nil
}

// Stream forwards a chat request as a stream. A plug-in that does not implement Stream answers once, through
// Generate, as a single done event.
func (p *Plugin) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	if !p.Offers(gatewayv1.Capability_CAPABILITY_GENERATE) {
		return errNotOffered
	}
	st, err := p.client.Stream(ctx, connect.NewRequest(req))
	if err != nil {
		return transientIf(err)
	}
	defer func() { _ = st.Close() }()
	sent := false
	for st.Receive() {
		sent = true
		if err := emit(st.Msg()); err != nil {
			return err
		}
	}
	err = st.Err()
	if !sent && connect.CodeOf(err) == connect.CodeUnimplemented {
		r, gerr := p.Generate(ctx, req)
		if gerr != nil {
			return gerr
		}
		return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: r}})
	}
	return broken(err)
}

// broken is the error of a stream with the usage the plug-in sent with it, as an argus.llmgateway.v1.Usage detail.
func broken(err error) error {
	var coded *connect.Error
	if !errors.As(err, &coded) {
		return err
	}
	for _, d := range coded.Details() {
		if v, bad := d.Value(); bad == nil {
			if u, ok := v.(*gatewayv1.Usage); ok {
				return &BrokenStream{Err: transientIf(err), Usage: u}
			}
		}
	}
	return transientIf(err)
}

// Embed forwards an embedding request.
func (p *Plugin) Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	if !p.Offers(gatewayv1.Capability_CAPABILITY_EMBED) {
		return nil, errNotOffered
	}
	r, err := p.client.Embed(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, transientIf(err)
	}
	return r.Msg, nil
}

// Decide forwards a decision request.
func (p *Plugin) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	if !p.Offers(gatewayv1.Capability_CAPABILITY_DECIDE) {
		return nil, errNotOffered
	}
	r, err := p.client.Decide(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, transientIf(err)
	}
	return r.Msg, nil
}

// transientIf marks unavailable and rate-limited plug-in errors as transient.
func transientIf(err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeResourceExhausted:
		return &Transient{Err: err, Limited: true}
	case connect.CodeUnavailable:
		return &Transient{Err: err}
	case connect.CodeDeadlineExceeded:
		return &Transient{Err: err, Lost: true}
	}
	return err
}

// Routing: which providers serve a capability, for a step and a scope. A route is an ordered list of provider
// names. The first is used and the rest are fallbacks. The key is a capability, such as generate, embed or decide, or
// the name of a step, which overrides its capability. The platform installs a per-tenant RouteFunc.

// RouteFunc returns the providers for a capability and step in a scope, or nil to use the static routes.
type RouteFunc func(scope *commonv1.Scope, c gatewayv1.Capability, step string) []string

// Routes is the static routing table.
type Routes map[string][]string

// capabilityKey is the route key of a capability.
func capabilityKey(c gatewayv1.Capability) string {
	return strings.ToLower(strings.TrimPrefix(c.String(), "CAPABILITY_"))
}

// pick returns the providers for a call: the step's route, else the capability's.
func (r Routes) pick(c gatewayv1.Capability, step string) []string {
	if step != "" {
		if names, ok := r[step]; ok {
			return names
		}
	}
	return r[capabilityKey(c)]
}

// Streaming calls. The hooks run before the first event and after the last. A stream that failed before its first event
// moves on to the next provider of the route when an error hook would try the call again. Once it has sent an event it
// is never moved or tried again, since the caller has already seen part of an answer. One that breaks off ends with its
// error and no done event. What it had used by then is still recorded as spend.

// Stream answers a chat request as events, providers that cannot stream answer once, as a single done event.
func (s *Gateway) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	m := s.prepareGenerate(ctx, req)
	cc := withProvider(req.GetContext(), m)
	route, err := s.route(ctx, cc, gatewayv1.Capability_CAPABILITY_GENERATE, m.GetModel())
	if err != nil {
		return err
	}
	asked := req.GetMaxTokens()
	for i, w := range route {
		w.settle(req, m, cc.GetStep(), asked)
		call, got := callOf(w, gatewayv1.Capability_CAPABILITY_GENERATE, cc, req), &produced{}
		call.Attempt, call.More = 1, i < len(route)-1
		var next Decision
		if next, err = s.streamOnce(ctx, w.Provider, call, got, emit); next == Fail || got.some || ctx.Err() != nil {
			return err
		}
	}
	return err
}

// streamOnce streams from one provider. When it fails, the decision is what the error hooks want done.
func (s *Gateway) streamOnce(ctx context.Context, p Provider, call *Call, got *produced,
	emit func(*gatewayv1.StreamEvent) error) (Decision, error) {
	call.Started = time.Now()
	if err := s.before(ctx, call); err != nil {
		call.Err, call.Response = err, nil
		next := Fail
		if errors.Is(err, ErrLimited) {
			next = Fallback
		}
		return next, errors.Join(err, s.finished(ctx, call))
	}
	call.Started = time.Now()
	err := s.streamFrom(ctx, p, call, func(ev *gatewayv1.StreamEvent) error {
		got.note(ev)
		return emit(ev)
	})
	if err != nil {
		return s.brokeOff(ctx, call, got, err)
	}
	call.Response = got.done
	call.Err = s.after(ctx, call)
	return Fail, errors.Join(call.Err, s.finished(ctx, call))
}

// brokeOff ends a call whose stream failed, or whose caller went away. What the provider had used by then is recorded
// also when the caller's context has ended.
func (s *Gateway) brokeOff(ctx context.Context, call *Call, got *produced, err error) (Decision, error) {
	ctx = context.WithoutCancel(ctx)
	call.Err, call.Response, call.Usage = err, nil, usedBy(call, got, err)
	var failed error
	if call.Usage != nil {
		failed = s.afterBroken(ctx, call)
	}
	failed = errors.Join(failed, s.finished(ctx, call))
	next, _ := s.onError(ctx, call)
	if failed != nil {
		return Fail, errors.Join(err, failed)
	}
	return next, err
}

// afterBroken runs the AfterBrokenStream hooks.
func (s *Gateway) afterBroken(ctx context.Context, call *Call) error {
	for _, h := range s.chain() {
		if a, ok := h.(AfterBrokenStream); ok {
			if err := a.AfterBrokenStream(ctx, call); err != nil {
				return fmt.Errorf("%s: %w", h.Name(), err)
			}
		}
	}
	return nil
}

// usedBy is what a failed call has used: what the provider said, in its answer or on the error, else an estimate at the
// price of the model. It is nil when nothing came out, unless the provider had the request and its answer got lost.
func usedBy(call *Call, got *produced, err error) *gatewayv1.Usage {
	paid := paidFor(err)
	switch {
	case got.done != nil:
		paid = got.done.GetUsage()
		fallthrough
	case paid != nil:
		call.priced(paid)
		return paid
	case !got.some && !lost(err):
		return nil
	}
	u := &gatewayv1.Usage{InputTokens: tokens32(promptTokens(call.Request)), OutputTokens: tokensIn(got.chars)}
	call.priced(u)
	return u
}

// produced is what came out of a stream so far.
type produced struct {
	done  *gatewayv1.GenerateResponse
	some  bool
	chars int
}

// note counts one event.
func (g *produced) note(ev *gatewayv1.StreamEvent) {
	g.some = true
	g.chars += utf8.RuneCountInString(ev.GetTextDelta())
	if d := ev.GetDone(); d != nil {
		g.done = d
	}
}

// streamFrom streams from one provider. The last event is the final response.
func (s *Gateway) streamFrom(ctx context.Context, p Provider, call *Call,
	emit func(*gatewayv1.StreamEvent) error) error {
	req := call.Request.(*gatewayv1.GenerateRequest)
	if r, ok := call.Response.(*gatewayv1.GenerateResponse); ok {
		return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: r}})
	}
	st, ok := p.(Streamer)
	if !ok {
		r, err := p.(Generator).Generate(ctx, req)
		if err != nil {
			return err
		}
		return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: r}})
	}
	return st.Stream(ctx, req, emit)
}
