// The service every domain calls: it routes a call to a provider, runs the hook chain around it, retries and falls
// back as the error hooks decide, and checks each tool use the model asks for.

package llm

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
)

// ErrNoProvider is returned when no registered provider serves a call.
var ErrNoProvider = errors.New("llm: no provider serves this call; register one or set ARGUS_LLM_ROUTES")

// Service holds the providers, the hooks and the routes.
type Service struct {
	mu        sync.RWMutex
	providers map[string]Provider
	hooks     []Hook
	routes    Routes
	routeFn   RouteFunc
	maxTries  int
}

// New makes a service with static routes.
func New(routes Routes) *Service {
	return &Service{providers: map[string]Provider{}, routes: routes, maxTries: 4}
}

// Register adds a provider under its name.
func (s *Service) Register(p Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers[p.Info().GetName()] = p
}

// Use appends hooks to the chain.
func (s *Service) Use(h ...Hook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, h...)
}

// RouteWith installs a dynamic route function, consulted before the static routes.
func (s *Service) RouteWith(fn RouteFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routeFn = fn
}

// Generate answers a chat request.
func (s *Service) Generate(ctx context.Context, req *llmv1.GenerateRequest) (*llmv1.GenerateResponse, error) {
	resp, err := s.do(ctx, llmv1.Capability_CAPABILITY_GENERATE, s.prepareGenerate(ctx, req), req,
		func(ctx context.Context, p Provider, r proto.Message) (proto.Message, error) {
			return p.(Generator).Generate(ctx, r.(*llmv1.GenerateRequest))
		})
	if err != nil {
		return nil, err
	}
	return resp.(*llmv1.GenerateResponse), nil
}

// Embed turns texts into vectors.
func (s *Service) Embed(ctx context.Context, req *llmv1.EmbedRequest) (*llmv1.EmbedResponse, error) {
	resp, err := s.do(ctx, llmv1.Capability_CAPABILITY_EMBED, s.prepareEmbed(ctx, req), req,
		func(ctx context.Context, p Provider, r proto.Message) (proto.Message, error) {
			return p.(Embedder).Embed(ctx, r.(*llmv1.EmbedRequest))
		})
	if err != nil {
		return nil, err
	}
	return resp.(*llmv1.EmbedResponse), nil
}

// Decide picks one of a closed set of options; a provider's choice outside the set is an error.
func (s *Service) Decide(ctx context.Context, req *llmv1.DecideRequest) (*llmv1.DecideResponse, error) {
	resp, err := s.do(ctx, llmv1.Capability_CAPABILITY_DECIDE, s.prepareDecide(ctx, req), req,
		func(ctx context.Context, p Provider, r proto.Message) (proto.Message, error) {
			out, err := p.(Decider).Decide(ctx, r.(*llmv1.DecideRequest))
			if err == nil && !inSet(out.GetChoice(), req.GetOptions()) {
				return nil, fmt.Errorf("llm: provider chose %q, which is not one of the options", out.GetChoice())
			}
			return out, err
		})
	if err != nil {
		return nil, err
	}
	return resp.(*llmv1.DecideResponse), nil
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
func (s *Service) do(ctx context.Context, c llmv1.Capability, m *commonv1.ModelSpec, req proto.Message,
	fn invoke) (proto.Message, error) {
	cc := withProvider(contextOf(req), m)
	model := m.GetModel()
	route := s.route(cc, c)
	if len(route) == 0 {
		return nil, ErrNoProvider
	}
	var last error
	for _, p := range route {
		call := &Call{Capability: c, Context: cc, Model: model, Provider: p.Info().GetName(), Request: req}
		resp, decision, err := s.tryProvider(ctx, call, p, fn)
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

// tryProvider calls one provider, retrying while the error hooks ask for it.
func (s *Service) tryProvider(ctx context.Context, call *Call, p Provider, fn invoke) (proto.Message, Decision,
	error) {
	for call.Attempt = 1; ; call.Attempt++ {
		call.Started, call.Err, call.Response = time.Now(), nil, nil
		if err := s.before(ctx, call); err != nil {
			return nil, Fail, err
		}
		if call.Response == nil {
			call.Response, call.Err = fn(ctx, p, call.Request)
		}
		if call.Err == nil {
			call.Err = s.after(ctx, call)
		}
		if call.Err == nil {
			return call.Response, Fail, nil
		}
		d, wait := s.onError(ctx, call)
		if d != Retry || call.Attempt >= s.maxTries {
			return nil, d, call.Err
		}
		if err := sleep(ctx, wait); err != nil {
			return nil, Fail, err
		}
	}
}

// sleep waits, or stops early when the context ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// route returns the providers for a call, keeping only those that offer the capability.
func (s *Service) route(cc *llmv1.CallContext, c llmv1.Capability) []Provider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := []string{}
	switch {
	case cc.GetProvider() != "":
		names = []string{cc.GetProvider()}
	case s.routeFn != nil:
		names = s.routeFn(cc.GetScope(), c, cc.GetStep())
	}
	if len(names) == 0 {
		names = s.routes.pick(c, cc.GetStep())
	}
	if len(names) == 0 {
		names = s.sortedNames()
	}
	var out []Provider
	for _, n := range names {
		if p, ok := s.providers[n]; ok && Supports(p, c) {
			out = append(out, p)
		}
	}
	return out
}

// sortedNames lists the registered providers by name.
func (s *Service) sortedNames() []string {
	out := make([]string, 0, len(s.providers))
	for n := range s.providers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// before runs the BeforeRequest hooks.
func (s *Service) before(ctx context.Context, call *Call) error {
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
func (s *Service) after(ctx context.Context, call *Call) error {
	call.Usage = usageOf(call.Response)
	if g, ok := call.Response.(*llmv1.GenerateResponse); ok {
		if err := s.toolCalls(ctx, call, g); err != nil {
			return err
		}
	}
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
func (s *Service) toolCalls(ctx context.Context, call *Call, g *llmv1.GenerateResponse) error {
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

// onError asks the OnError hooks what to do; the first that does not say Fail wins.
func (s *Service) onError(ctx context.Context, call *Call) (Decision, time.Duration) {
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
func (s *Service) chain() []Hook {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Hook(nil), s.hooks...)
}

// usageOf reads the usage of any response.
func usageOf(m proto.Message) *llmv1.Usage {
	switch r := m.(type) {
	case *llmv1.GenerateResponse:
		return r.GetUsage()
	case *llmv1.EmbedResponse:
		return r.GetUsage()
	case *llmv1.DecideResponse:
		return r.GetUsage()
	}
	return nil
}

// Providers describes the registered providers and the static routes.
func (s *Service) Providers() *llmv1.ProvidersResponse {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := &llmv1.ProvidersResponse{Routes: map[string]string{}}
	for _, n := range s.sortedNames() {
		out.Providers = append(out.Providers, s.providers[n].Info())
	}
	for k, v := range s.routes {
		out.Routes[k] = fmt.Sprint(v)
	}
	return out
}

// prepareGenerate resolves a chat request's model settings in place and returns them.
func (s *Service) prepareGenerate(ctx context.Context, req *llmv1.GenerateRequest) *commonv1.ModelSpec {
	req.Model = ResolveSpec(ctx, req.GetContext().GetStep(), req.GetModel())
	if req.GetMaxTokens() == 0 {
		req.MaxTokens = req.GetModel().GetMaxTokens()
	}
	return req.GetModel()
}

// prepareEmbed resolves an embedding request's model settings in place and returns them.
func (s *Service) prepareEmbed(ctx context.Context, req *llmv1.EmbedRequest) *commonv1.ModelSpec {
	step := req.GetContext().GetStep()
	if step == "" {
		step = "embed"
	}
	req.Model = ResolveSpec(ctx, step, req.GetModel())
	return req.GetModel()
}

// prepareDecide resolves a decision request's model settings in place and returns them.
func (s *Service) prepareDecide(ctx context.Context, req *llmv1.DecideRequest) *commonv1.ModelSpec {
	req.Model = ResolveSpec(ctx, req.GetContext().GetStep(), req.GetModel())
	return req.GetModel()
}

// contextOf returns the call context any request carries.
func contextOf(req proto.Message) *llmv1.CallContext {
	if r, ok := req.(interface{ GetContext() *llmv1.CallContext }); ok {
		return r.GetContext()
	}
	return nil
}

// withProvider pins the route to the provider a model spec names, unless the call context already names one.
func withProvider(cc *llmv1.CallContext, m *commonv1.ModelSpec) *llmv1.CallContext {
	if m.GetProvider() == "" || cc.GetProvider() != "" {
		return cc
	}
	out := &llmv1.CallContext{}
	if cc != nil {
		out = proto.Clone(cc).(*llmv1.CallContext)
	}
	out.Provider = m.GetProvider()
	return out
}
