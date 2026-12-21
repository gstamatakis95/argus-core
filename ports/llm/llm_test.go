// Tests of the LLM port: routing per capability, fallback after transient errors, the budget cap, tool-call hooks
// and a provider served out of process.

package llm

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"

	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1/llmv1connect"
)

type fake struct {
	name  string
	fails int
	calls int
	cost  float64
}

// Info describes the fake provider.
func (f *fake) Info() *llmv1.ProviderInfo { return &llmv1.ProviderInfo{Name: f.name} }

// Generate fails the first f.fails times with a transient error, then answers with a tool use.
func (f *fake) Generate(context.Context, *llmv1.GenerateRequest) (*llmv1.GenerateResponse, error) {
	f.calls++
	if f.calls <= f.fails {
		return nil, &Transient{Err: errors.New("overloaded")}
	}
	return &llmv1.GenerateResponse{Provider: f.name, Usage: &llmv1.Usage{CostUsd: f.cost},
		Content: []*llmv1.ContentPart{{Part: &llmv1.ContentPart_ToolUse{ToolUse: &llmv1.ToolUse{Name: "search"}}}}}, nil
}

type decider struct{ choice string }

// Info describes the fake decider.
func (d decider) Info() *llmv1.ProviderInfo { return &llmv1.ProviderInfo{Name: "decider"} }

// Decide always picks the same choice.
func (d decider) Decide(context.Context, *llmv1.DecideRequest) (*llmv1.DecideResponse, error) {
	return &llmv1.DecideResponse{Choice: d.choice}, nil
}

type toolLog struct{ names []string }

// Name names the hook.
func (t *toolLog) Name() string { return "tools" }

// OnToolCall remembers each tool use.
func (t *toolLog) OnToolCall(_ context.Context, _ *Call, use *llmv1.ToolUse) error {
	t.names = append(t.names, use.GetName())
	return nil
}

// TestRoutingFallbackBudget checks a route with a failing first provider, the budget and the tool hook.
func TestRoutingFallbackBudget(t *testing.T) {
	a, b := &fake{name: "a", fails: 10}, &fake{name: "b", cost: 0.6}
	s := New(ParseRoutes("generate=a,b; decide=decider"))
	s.Register(a)
	s.Register(b)
	s.Register(decider{choice: "yes"})
	tools := &toolLog{}
	ledger := &MemoryLedger{}
	s.Use(Telemetry{}, Backoff{Base: time.Millisecond, Max: 2}, Budget{Ledger: ledger, DefaultCap: 1}, tools)
	ctx := context.Background()
	req := &llmv1.GenerateRequest{Context: &llmv1.CallContext{RunId: "r1", Step: "extract"}}
	got, err := s.Generate(ctx, req)
	if err != nil || got.GetProvider() != "b" || a.calls != 2 || len(tools.names) != 1 {
		t.Fatalf("got %v err %v; a called %d times", got, err, a.calls)
	}
	if _, err := s.Generate(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Generate(ctx, req); !errors.Is(err, ErrBudget) {
		t.Fatalf("the third call is over the $1 cap: %v", err)
	}
	d, err := s.Decide(ctx, &llmv1.DecideRequest{Options: []string{"yes", "no"}})
	if err != nil || d.GetChoice() != "yes" {
		t.Fatalf("decide %v %v", d, err)
	}
	if _, err := s.Decide(ctx, &llmv1.DecideRequest{Options: []string{"no"}}); err == nil {
		t.Fatal("a choice outside the options is an error")
	}
}

type pluginServer struct {
	llmv1connect.UnimplementedProviderServiceHandler
}

// Describe says the plug-in embeds.
func (pluginServer) Describe(context.Context, *connect.Request[llmv1.DescribeRequest]) (
	*connect.Response[llmv1.ProviderInfo], error) {
	return connect.NewResponse(&llmv1.ProviderInfo{Name: "plug",
		Capabilities: []llmv1.Capability{llmv1.Capability_CAPABILITY_EMBED}}), nil
}

// Embed returns one vector per text.
func (pluginServer) Embed(_ context.Context, r *connect.Request[llmv1.EmbedRequest]) (
	*connect.Response[llmv1.EmbedResponse], error) {
	out := &llmv1.EmbedResponse{Provider: "plug"}
	for range r.Msg.GetTexts() {
		out.Vectors = append(out.Vectors, &llmv1.Vector{Values: []float32{1, 0}})
	}
	return connect.NewResponse(out), nil
}

// TestPlugin serves a provider over Connect and calls it through the router.
func TestPlugin(t *testing.T) {
	_, h := llmv1connect.NewProviderServiceHandler(pluginServer{})
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx := context.Background()
	p, err := DialPlugin(ctx, srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s := New(nil)
	s.Register(p)
	got, err := s.Embed(ctx, &llmv1.EmbedRequest{Texts: []string{"a", "b"}})
	if err != nil || len(got.GetVectors()) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := s.Generate(ctx, &llmv1.GenerateRequest{}); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("the plug-in does not generate: %v", err)
	}
}
