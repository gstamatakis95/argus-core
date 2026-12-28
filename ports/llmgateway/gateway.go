// The gateway every domain calls. It routes a call to a provider, runs the hook chain around it, retries and falls
// back as the error hooks decide, and checks each tool use the model asks for.

package llmgateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// HashProvider is the name of the built-in provider that embeds with a hash of words. It is no model.
const HashProvider = "hash"

// EmbedStep is the step that turns text into vectors. Every other step generates text.
const EmbedStep = "embed"

// ErrNoProvider is returned when no registered provider serves a call.
var ErrNoProvider = errors.New("llm: no provider serves this call, " +
	"add one under models.providers or a route under models.routes")

// Gateway holds the providers, the hooks and the routes.
type Gateway struct {
	mu        sync.RWMutex
	providers map[string]Provider
	hooks     []Hook
	routes    Routes
	routeFn   RouteFunc
	priceFn   PriceFunc
	maxTries  int
}

// New makes a gateway with static routes.
func New(routes Routes) *Gateway {
	return &Gateway{providers: map[string]Provider{}, routes: routes, maxTries: 4}
}

// Register adds a provider under its name.
func (s *Gateway) Register(p Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers[p.Info().GetName()] = p
}

// Has tells whether a provider is registered under a name.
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

// PriceFunc fills in the cost of a usage at the price of a model, and leaves it when the model is not known.
type PriceFunc func(model string, u *gatewayv1.Usage)

// PriceWith installs the prices for usage that the gateway estimates itself, for providers that are no Pricer.
// Providers price what they report.
func (s *Gateway) PriceWith(fn PriceFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.priceFn = fn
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
	model := m.GetModel()
	route := s.route(cc, c)
	if len(route) == 0 {
		return nil, ErrNoProvider
	}
	var last error
	for i, p := range route {
		call := s.callOf(p, c, cc, model, req)
		call.More = i < len(route)-1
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

// callOf is a call to one provider of a route.
func (s *Gateway) callOf(p Provider, c gatewayv1.Capability, cc *gatewayv1.CallContext, model string,
	req proto.Message) *Call {
	return &Call{Capability: c, Context: cc, Model: model, Provider: p.Info().GetName(), Request: req,
		price: s.priceOf(p, c), named: namerOf(p)}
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
		if err := sleep(ctx, wait); err != nil {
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

// priceOf is how the usage of a provider's calls is priced: by the provider when it is a Pricer, else by the prices of
// the gateway.
func (s *Gateway) priceOf(p Provider, c gatewayv1.Capability) PriceFunc {
	if own, ok := p.(Pricer); ok {
		return func(model string, u *gatewayv1.Usage) { own.Price(c, model, u) }
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.priceFn
}

// namerOf is how a provider names the models of requests, nil when it sends the names as they are.
func namerOf(p Provider) func(gatewayv1.Capability, string) string {
	if n, ok := p.(Namer); ok {
		return n.ModelID
	}
	return nil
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
func (s *Gateway) route(cc *gatewayv1.CallContext, c gatewayv1.Capability) []Provider {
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

// Serves tells whether a model is set up for a step in the scope of the context: a provider on the route of the step
// that is more than the built-in hash of words. It calls nobody.
func (s *Gateway) Serves(ctx context.Context, step string) bool {
	return slices.ContainsFunc(s.serving(ctx, step, Resolve(ctx, step, nil)), func(p Provider) bool {
		return p.Info().GetName() != HashProvider
	})
}

// EmbedsWith names the provider that makes vectors for a scope first, and its own name for the model, as far as they
// are known without a call.
func (s *Gateway) EmbedsWith(ctx context.Context, spec *commonv1.ModelSpec) (provider, model string) {
	ps := s.serving(ctx, EmbedStep, spec)
	if len(ps) == 0 {
		return spec.GetProvider(), spec.GetModel()
	}
	model = spec.GetModel()
	if own := namerOf(ps[0]); own != nil {
		model = own(gatewayv1.Capability_CAPABILITY_EMBED, model)
	}
	return ps[0].Info().GetName(), model
}

// serving are the providers on the route of a step in the scope of the context, with the model settled for it.
func (s *Gateway) serving(ctx context.Context, step string, spec *commonv1.ModelSpec) []Provider {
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
	return s.route(cc, c)
}

// sortedNames lists the registered providers by name.
func (s *Gateway) sortedNames() []string {
	out := make([]string, 0, len(s.providers))
	for n := range s.providers {
		out = append(out, n)
	}
	sort.Strings(out)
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
	if g, ok := call.Response.(*gatewayv1.GenerateResponse); ok {
		if err := s.toolCalls(ctx, call, g); err != nil {
			return err
		}
	}
	return s.answered(ctx, call)
}

// answered runs the AfterResponse hooks.
func (s *Gateway) answered(ctx context.Context, call *Call) error {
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

// Providers describes the registered providers and the static routes.
func (s *Gateway) Providers() *gatewayv1.ProvidersResponse {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := &gatewayv1.ProvidersResponse{Routes: map[string]string{}}
	for _, n := range s.sortedNames() {
		out.Providers = append(out.Providers, s.providers[n].Info())
	}
	for k, v := range s.routes {
		out.Routes[k] = fmt.Sprint(v)
	}
	return out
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
