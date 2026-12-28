// Tests of the LLM port: routing per capability, fallback after transient errors, the budget cap, tool-call hooks
// and a provider served out of process.

package llmgateway

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
)

type fake struct {
	name  string
	fails int
	calls int
	cost  float64
}

// Info describes the fake provider.
func (f *fake) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: f.name} }

// Generate fails the first f.fails times with a transient error, then answers with a tool use.
func (f *fake) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	f.calls++
	if f.calls <= f.fails {
		return nil, &Transient{Err: errors.New("overloaded")}
	}
	return &gatewayv1.GenerateResponse{Provider: f.name, Usage: &gatewayv1.Usage{CostUsd: f.cost},
		Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_ToolUse{
			ToolUse: &gatewayv1.ToolUse{Name: "search"}}}}}, nil
}

type decider struct{ choice string }

// Info describes the fake decider.
func (d decider) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "decider"} }

// Decide always picks the same choice.
func (d decider) Decide(context.Context, *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	return &gatewayv1.DecideResponse{Choice: d.choice}, nil
}

type toolLog struct{ names []string }

// Name names the hook.
func (t *toolLog) Name() string { return "tools" }

// OnToolCall remembers each tool use.
func (t *toolLog) OnToolCall(_ context.Context, _ *Call, use *gatewayv1.ToolUse) error {
	t.names = append(t.names, use.GetName())
	return nil
}

// TestMoreRetriesThanAreMadeStillFallBack allows a provider more tries than the gateway makes. The next one answers.
func TestMoreRetriesThanAreMadeStillFallBack(t *testing.T) {
	a, b := &fake{name: "a", fails: 100}, &fake{name: "b"}
	s := New(Routes{"generate": {"a", "b"}})
	s.Register(a)
	s.Register(b)
	s.Use(Backoff{Base: time.Nanosecond, Max: 6})
	got, err := s.Generate(context.Background(), &gatewayv1.GenerateRequest{})
	if err != nil || got.GetProvider() != "b" || a.calls != 4 || b.calls != 1 {
		t.Fatalf("got %v err %v after %d and %d calls", got, err, a.calls, b.calls)
	}
}

// TestRoutingFallbackBudget checks a route with a failing first provider, the budget and the tool hook.
func TestRoutingFallbackBudget(t *testing.T) {
	a, b := &fake{name: "a", fails: 10}, &fake{name: "b", cost: 0.6}
	s := New(Routes{"generate": {"a", "b"}, "decide": {"decider"}})
	s.Register(a)
	s.Register(b)
	s.Register(decider{choice: "yes"})
	tools := &toolLog{}
	ledger := &MemoryLedger{}
	s.Use(Telemetry{}, Backoff{Base: time.Millisecond, Max: 2}, Budget{Ledger: ledger, DefaultCap: 1}, tools)
	ctx := context.Background()
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{RunId: "r1", Step: "extract"}}
	got, err := s.Generate(ctx, req)
	if err != nil || got.GetProvider() != "b" || a.calls != 2 || len(tools.names) != 1 {
		t.Fatalf("got %v err %v, a called %d times", got, err, a.calls)
	}
	if _, err := s.Generate(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Generate(ctx, req); !errors.Is(err, ErrBudget) {
		t.Fatalf("the third call is over the $1 cap: %v", err)
	}
	d, err := s.Decide(ctx, &gatewayv1.DecideRequest{Options: []string{"yes", "no"}})
	if err != nil || d.GetChoice() != "yes" {
		t.Fatalf("decide %v %v", d, err)
	}
	if _, err := s.Decide(ctx, &gatewayv1.DecideRequest{Options: []string{"no"}}); err == nil {
		t.Fatal("a choice outside the options is an error")
	}
}

type pluginServer struct {
	llmgatewayv1connect.UnimplementedProviderServiceHandler
}

// Describe says the plug-in embeds.
func (pluginServer) Describe(context.Context, *connect.Request[gatewayv1.DescribeRequest]) (
	*connect.Response[gatewayv1.ProviderInfo], error) {
	return connect.NewResponse(&gatewayv1.ProviderInfo{Name: "plug",
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_EMBED}}), nil
}

// Embed returns one vector per text.
func (pluginServer) Embed(_ context.Context, r *connect.Request[gatewayv1.EmbedRequest]) (
	*connect.Response[gatewayv1.EmbedResponse], error) {
	out := &gatewayv1.EmbedResponse{Provider: "plug"}
	for range r.Msg.GetTexts() {
		out.Vectors = append(out.Vectors, &gatewayv1.Vector{Values: []float32{1, 0}})
	}
	return connect.NewResponse(out), nil
}

// TestPlugin serves a provider over Connect and calls it through the router.
func TestPlugin(t *testing.T) {
	_, h := llmgatewayv1connect.NewProviderServiceHandler(pluginServer{})
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx := context.Background()
	p, err := DialPlugin(ctx, srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s := New(nil)
	s.Register(p)
	got, err := s.Embed(ctx, &gatewayv1.EmbedRequest{Texts: []string{"a", "b"}})
	if err != nil || len(got.GetVectors()) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := s.Generate(ctx, &gatewayv1.GenerateRequest{}); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("the plug-in does not generate: %v", err)
	}
}

// TestServes tells whether a model is set up: not without a provider, not for the built-in hash of words, and for a
// step only when the provider of its route can.
func TestServes(t *testing.T) {
	ctx := t.Context()
	s := New(nil)
	s.Register(&fake{name: HashProvider})
	if s.Serves(ctx, "answer") || s.Serves(ctx, EmbedStep) {
		t.Error("the hash of words counts as a model")
	}
	s.Register(&fake{name: "real"})
	if !s.Serves(ctx, "answer") {
		t.Error("a model that is set up does not count")
	}
	if s.Serves(ctx, EmbedStep) {
		t.Error("a model that cannot embed counts as one that can")
	}
}

// TestWaitsGrowPastAShortRequest waits longer each time although the provider asks for a second every time, and as long
// as it asks for when that is more.
func TestWaitsGrowPastAShortRequest(t *testing.T) {
	b := Backoff{Base: time.Second, Max: 5}
	for _, c := range []struct {
		attempt  int
		asked    time.Duration
		decision Decision
		wait     time.Duration
	}{
		{1, 0, Retry, time.Second},
		{3, time.Second, Retry, 4 * time.Second},
		{4, time.Second, Retry, 8 * time.Second},
		{1, 30 * time.Second, Retry, 30 * time.Second},
		{5, time.Second, Fallback, 0},
	} {
		call := &Call{Attempt: c.attempt, Err: &Transient{Err: errors.New("busy"), RetryAfter: c.asked}}
		if d, wait := b.OnError(context.Background(), call); d != c.decision || wait != c.wait {
			t.Errorf("attempt %d, asked for %v: %v after %v, want %v", c.attempt, c.asked, d, wait, c.wait)
		}
	}
}
