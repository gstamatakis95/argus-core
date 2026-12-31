// Tests of the budget cap with calls that run at the same time, and of the holds that make it work.

package llmgateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// paid is a provider whose calls take a while and cost the same each. Its price is a dollar for a thousand
// tokens of an answer.
type paid struct {
	cost  float64
	takes time.Duration
	calls atomic.Int64
	fail  func(n int64) error
	tool  bool
}

// Info describes the provider.
func (*paid) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: "paid", Models: []*gatewayv1.Model{{Id: "m", OutputUsd: 1000}}}
}

// Generate answers after a while, or fails.
func (p *paid) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	n := p.calls.Add(1)
	time.Sleep(p.takes)
	if p.fail != nil {
		if err := p.fail(n); err != nil {
			return nil, err
		}
	}
	out := &gatewayv1.GenerateResponse{Provider: "paid", Usage: &gatewayv1.Usage{CostUsd: p.cost}}
	if p.tool {
		out.Content = []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_ToolUse{ToolUse: &gatewayv1.ToolUse{}}}}
	}
	return out, nil
}

// Decide always picks yes, at the same cost.
func (p *paid) Decide(context.Context, *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	p.calls.Add(1)
	return &gatewayv1.DecideResponse{Choice: "yes", Usage: &gatewayv1.Usage{CostUsd: p.cost}}, nil
}

// noTools refuses every tool use.
type noTools struct{}

// Name names the hook.
func (noTools) Name() string { return "no tools" }

// OnToolCall refuses.
func (noTools) OnToolCall(context.Context, *Call, *gatewayv1.ToolUse) error {
	return errors.New("no tools here")
}

// capped makes a gateway with one provider and a cap of a dollar.
func capped(p Provider, wait time.Duration, more ...Hook) (*Gateway, *MemoryLedger) {
	s, ledger := New(nil), &MemoryLedger{}
	s.Register(p)
	s.Use(append([]Hook{Backoff{Base: time.Millisecond, Max: 3},
		Budget{Ledger: ledger, DefaultCap: 1, Wait: wait}}, more...)...)
	return s, ledger
}

// ofRun is a request of run r that may cost up to a tenth of a cent for each token.
func ofRun(tokens int32) *gatewayv1.GenerateRequest {
	return &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{RunId: "r"}, MaxTokens: tokens,
		Model: &commonv1.ModelSpec{Model: "m"}}
}

// settled wants a spend of run r and nothing set aside.
func settled(t *testing.T, l *MemoryLedger, want float64) {
	t.Helper()
	spent, _ := l.Spent(context.Background(), "r")
	if held := l.holds.Sum("r"); math.Abs(spent-want) > 1e-9 || held != 0 {
		t.Errorf("spent $%v with $%v set aside, want $%v and nothing", spent, held, want)
	}
}

// TestParallelCallsStayUnderTheCap starts 40 calls of $0.60 at once with a cap of $1. One is made.
func TestParallelCallsStayUnderTheCap(t *testing.T) {
	p := &paid{cost: 0.6, takes: 20 * time.Millisecond}
	s, ledger := capped(p, 0)
	var refused atomic.Int64
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			if _, err := s.Generate(context.Background(), ofRun(600)); errors.Is(err, ErrBudget) {
				refused.Add(1)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if p.calls.Load() != 1 || refused.Load() != 39 {
		t.Errorf("%d calls were made and %d refused", p.calls.Load(), refused.Load())
	}
	settled(t, ledger, 0.6)
}

// TestACallWaitsForOthersToEnd starts seven calls that may cost $0.60 each and cost $0.05. All are made, in turn.
func TestACallWaitsForOthersToEnd(t *testing.T) {
	p := &paid{cost: 0.05, takes: 5 * time.Millisecond}
	s, ledger := capped(p, time.Minute)
	var wg sync.WaitGroup
	for range 7 {
		wg.Go(func() {
			if _, err := s.Generate(context.Background(), ofRun(600)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	settled(t, ledger, 0.35)
}

// TestAWaitEnds gives up when the others take too long, and when the caller goes away.
func TestAWaitEnds(t *testing.T) {
	p := &paid{}
	s, ledger := capped(p, 20*time.Millisecond)
	other := &Call{Context: &gatewayv1.CallContext{RunId: "r"}}
	if room, err := ledger.Reserve(context.Background(), other, 0.7, 1); err != nil || !room.OK {
		t.Fatal(room, err)
	}
	_, err := s.Generate(context.Background(), ofRun(600))
	if !errors.Is(err, ErrBudget) || !strings.Contains(err.Error(), "calls under way may cost $0.7") {
		t.Errorf("got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Generate(ctx, ofRun(600)); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	if p.calls.Load() != 0 {
		t.Errorf("%d calls were made", p.calls.Load())
	}
	if err := ledger.Release(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Generate(context.Background(), ofRun(600)); err != nil {
		t.Errorf("the money is free again: %v", err)
	}
}

// TestACallLargerThanTheCapIsRefused never makes a call that could pass the cap by itself.
func TestACallLargerThanTheCapIsRefused(t *testing.T) {
	p := &paid{cost: 0.1}
	s, ledger := capped(p, time.Minute)
	if _, err := s.Generate(context.Background(), ofRun(1001)); !errors.Is(err, ErrBudget) || p.calls.Load() != 0 {
		t.Errorf("got %v after %d calls", err, p.calls.Load())
	}
	if _, err := s.Generate(context.Background(), ofRun(1000)); err != nil {
		t.Errorf("a call of exactly the cap: %v", err)
	}
	settled(t, ledger, 0.1)
}

// TestWhatEndsAHold looks at the ledger after each way a call can end.
func TestWhatEndsAHold(t *testing.T) {
	broken := errors.New("broken")
	always := func(err error) func(int64) error { return func(int64) error { return err } }
	for name, c := range map[string]struct {
		p     *paid
		more  []Hook
		calls int64
		spent float64
		fails bool
	}{
		"answered":           {&paid{cost: 0.2}, nil, 1, 0.2, false},
		"failed":             {&paid{cost: 0.2, fail: always(broken)}, nil, 1, 0, true},
		"failed for a while": {&paid{cost: 0.2, fail: always(&Transient{Err: broken})}, nil, 3, 0, true},
		"paid without answer": {&paid{fail: always(&BrokenStream{broken, &gatewayv1.Usage{CostUsd: 0.3}})}, nil, 1,
			0.3, true},
		"answered at last": {&paid{cost: 0.2, fail: func(n int64) error {
			if n < 3 {
				return &Transient{Err: broken}
			}
			return nil
		}}, nil, 3, 0.2, false},
		"tool use refused": {&paid{cost: 0.2, tool: true}, []Hook{noTools{}}, 1, 0.2, true},
		"refused by a later cap": {&paid{cost: 0.2}, []Hook{Budget{Ledger: &MemoryLedger{}, DefaultCap: 0.1}}, 0,
			0, true},
	} {
		t.Run(name, func(t *testing.T) {
			s, ledger := capped(c.p, time.Minute, c.more...)
			_, err := s.Generate(context.Background(), ofRun(900))
			if (err != nil) != c.fails || c.p.calls.Load() != c.calls {
				t.Errorf("got %v after %d calls", err, c.p.calls.Load())
			}
			settled(t, ledger, c.spent)
		})
	}
}

// TestAStreamHoldsItsShare looks at the ledger while a stream runs and after it.
func TestAStreamHoldsItsShare(t *testing.T) {
	s, ledger := capped(&paid{cost: 0.2}, time.Minute)
	err := s.Stream(context.Background(), ofRun(900), func(*gatewayv1.StreamEvent) error {
		if got := ledger.holds.Sum("r"); got != 0.9 {
			t.Errorf("$%v is set aside", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	settled(t, ledger, 0.2)
	s, ledger = capped(&paid{fail: func(int64) error { return errLost }}, time.Minute)
	err = s.Stream(context.Background(), ofRun(900), func(*gatewayv1.StreamEvent) error { return nil })
	if !errors.Is(err, errLost) {
		t.Fatal(err)
	}
	settled(t, ledger, 0)
}

// TestADecisionOutsideTheSetIsPaid records what a choice cost that was none of the options.
func TestADecisionOutsideTheSetIsPaid(t *testing.T) {
	s, ledger := capped(&paid{cost: 0.2}, time.Minute)
	req := &gatewayv1.DecideRequest{Context: &gatewayv1.CallContext{RunId: "r"}, Options: []string{"no"},
		Model: &commonv1.ModelSpec{MaxTokens: 500}}
	if _, err := s.Decide(context.Background(), req); err == nil {
		t.Fatal("yes is not an option")
	}
	settled(t, ledger, 0.2)
}

// TestAtMostIsMoreThanACallUses compares the estimate with what texts and requests really have.
func TestAtMostIsMoreThanACallUses(t *testing.T) {
	price := func(_ string, u *gatewayv1.Usage) {
		u.CostUsd = float64(u.GetInputTokens() + u.GetCacheWriteTokens() + u.GetOutputTokens())
	}
	chat := func(text string) *gatewayv1.GenerateRequest {
		return &gatewayv1.GenerateRequest{MaxTokens: 100, Messages: []*gatewayv1.Message{{Role: "user",
			Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_Text{Text: text}}}}}}
	}
	picture := chat("")
	picture.Messages[0].Content[0].Part = &gatewayv1.ContentPart_ImagePng{ImagePng: []byte("x")}
	withTool := chat("")
	withTool.Tools = []*gatewayv1.Tool{{Name: "search", Description: strings.Repeat("d", 400)}}
	embed, decide := gatewayv1.Capability_CAPABILITY_EMBED, gatewayv1.Capability_CAPABILITY_DECIDE
	for name, c := range map[string]struct {
		call        Call
		least, most float64
	}{
		"english":  {Call{Request: chat(strings.Repeat("word ", 1000))}, 1350, 2700},
		"greek":    {Call{Request: chat(strings.Repeat("λ", 1000))}, 2100, 2200},
		"picture":  {Call{Request: picture}, 5000, 5200},
		"tool":     {Call{Request: withTool}, 1500, 1700},
		"no limit": {Call{Request: &gatewayv1.GenerateRequest{}}, 4096, 4200},
		"embed":    {Call{Capability: embed, Request: &gatewayv1.EmbedRequest{Texts: []string{"four", "five"}}}, 2, 30},
		"decide": {Call{Capability: decide, Request: &gatewayv1.DecideRequest{Question: "Which?",
			Options: []string{"a", "b"}, Model: &commonv1.ModelSpec{MaxTokens: 50}}}, 100, 1200},
	} {
		c.call.price = price
		if got := c.call.AtMost(); got < c.least || got > c.most {
			t.Errorf("%s: %v tokens at most, want between %v and %v", name, got, c.least, c.most)
		}
	}
	if got := (&Call{Request: chat("x")}).AtMost(); got != 0 {
		t.Errorf("without a price it costs %v", got)
	}
}

// Tests of the LLM port: routing per capability, fallback after transient errors, the budget cap, tool-call hooks
// and a provider served out of process.

// fake is a provider that answers when it does not fail. It keeps the last request.
type fake struct {
	name   string
	kind   string
	models []*gatewayv1.Model
	fails  int
	calls  int
	cost   float64
	got    *gatewayv1.GenerateRequest
}

// Info describes the fake provider.
func (f *fake) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: f.name, Kind: f.kind, Models: f.models}
}

// Generate fails the first f.fails times with a transient error, then answers with a tool use.
func (f *fake) Generate(_ context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	f.calls++
	f.got = req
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

// Tests of the HTTP helper: which answers are worth another try, what a lost one costs, and that no redirect is
// followed.

// TestRefusedForNow waits after 429, and after 402 only when the upstream says when to try again.
func TestRefusedForNow(t *testing.T) {
	for _, c := range []struct {
		status  int
		after   string
		again   bool
		limited bool
	}{{429, "", true, true}, {402, "20", true, true}, {402, "", false, false}, {503, "", true, false},
		{400, "20", false, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if c.after != "" {
				w.Header().Set("Retry-After", c.after)
			}
			w.WriteHeader(c.status)
		}))
		err := HTTP{BaseURL: srv.URL}.PostJSON(context.Background(), "/", map[string]any{}, nil)
		srv.Close()
		var again *Transient
		if errors.As(err, &again) != c.again || (c.again && again.Limited != c.limited) {
			t.Errorf("%d with %q: %v", c.status, c.after, err)
		}
		if c.after != "" && c.again && again.RetryAfter != 20*time.Second {
			t.Errorf("%d waits %s", c.status, again.RetryAfter)
		}
	}
}

// TestNoRedirectIsFollowed answers with a redirect to another host, which gets neither the key nor the prompt.
func TestNoRedirectIsFollowed(t *testing.T) {
	called := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer other.Close()
	up := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer up.Close()
	h := HTTP{BaseURL: up.URL, Headers: func(context.Context) (map[string]string, error) {
		return map[string]string{"X-Api-Key": "sk-secret"}, nil
	}}
	var busy *Transient
	err := h.PostJSON(t.Context(), "/x", map[string]any{"q": "words"}, &struct{}{})
	if err == nil || errors.As(err, &busy) || called {
		t.Errorf("error %v, the other host was called: %v", err, called)
	}
}

// lossy asks an upstream over HTTP, as the real adapters do. A thousand tokens of a prompt cost a dollar.
type lossy struct{ http HTTP }

// Info describes the provider.
func (*lossy) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: "lossy", Models: []*gatewayv1.Model{{Id: "m", InputUsd: 1000}}}
}

// Generate asks the upstream.
func (l *lossy) Generate(ctx context.Context, _ *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	out := &gatewayv1.GenerateResponse{}
	return out, l.http.PostJSON(ctx, "/x", map[string]any{"q": "words"}, &struct{}{})
}

// TestALostAnswerCosts asks an upstream that gets the request and answers too late, one that breaks off its answer, and
// one that nobody reaches. The first two are asked twice and recorded each time, the last costs nothing.
func TestALostAnswerCosts(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		calls  int64
		spent  float64
	}{
		"too late": {func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}, 2, 0.2},
		"broken off": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("{"))
		}, 2, 0.2},
		"not reached": {nil, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				c.answer(w, r)
			}))
			defer up.Close()
			to := up.URL
			if c.answer == nil {
				to = gone.URL
			}
			s, ledger := capped(&lossy{HTTP{BaseURL: to, Client: &http.Client{Timeout: 100 * time.Millisecond}}}, 0)
			req := ofRun(1)
			req.System = strings.Repeat("word", 100)
			if _, err := s.Generate(t.Context(), req); err == nil {
				t.Fatal("no error")
			}
			if calls.Load() != c.calls {
				t.Errorf("asked %d times, want %d", calls.Load(), c.calls)
			}
			settled(t, ledger, c.spent)
		})
	}
}

// Tests of the rate limits: how a rate gives out turns, and what a call does with the turn it gets.

// TestNoMinuteHasMoreThanTheLimit books a random crowd and counts every minute that starts with a call.
func TestNoMinuteHasMoreThanTheLimit(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, limit := range []Rate{1, 2, 9, 20, 35, 600} {
		now, full := time.Unix(1e9, 0), time.Time{}
		var at []time.Time
		for range 3000 {
			if r.IntN(3) == 0 {
				now = now.Add(time.Duration(r.Int64N(int64(3 * time.Minute / time.Duration(limit)))))
			}
			next := limit.Next(full, now, 1)
			full = limit.Book(full, next, 1)
			at = append(at, next)
		}
		most, first := 0, 0
		for i, x := range at {
			for !x.Before(at[first].Add(time.Minute)) {
				first++
			}
			most = max(most, i-first+1)
		}
		if most > int(limit) || float64(most) < 0.95*float64(limit)-1 {
			t.Errorf("limit %d: a minute with %d", limit, most)
		}
	}
}

// TestRateOfTokens lets a call larger than the limit through alone, and gives back what was not used.
func TestRateOfTokens(t *testing.T) {
	now, limit := time.Unix(1e9, 0), Rate(1000)
	if at := limit.Next(time.Time{}, now, 5000); !at.Equal(now) {
		t.Errorf("a large call after a quiet time waits %s", at.Sub(now))
	}
	full := limit.Book(time.Time{}, now, 5000)
	if wait := limit.Next(full, now, 1).Sub(now); wait < 50*time.Second || wait > 70*time.Second {
		t.Errorf("the next one waits %s", wait)
	}
	if at := limit.Next(limit.More(full, -1000), now, 1); !at.Equal(now) {
		t.Errorf("tokens given back still count for %s", at.Sub(now))
	}
}

// turns is a limiter that gives out a list of turns, then turns without a wait.
type turns struct {
	list    []Turn
	refused []time.Duration
	more    int
}

// Take gives the next turn.
func (l *turns) Take(_ context.Context, _ *Call, want Want) (Turn, error) {
	if len(l.list) == 0 {
		return Turn{Booked: true, Tokens: want.Tokens}, nil
	}
	next := l.list[0]
	l.list = l.list[1:]
	return next, nil
}

// Refused notes how long the provider asked to wait.
func (l *turns) Refused(_ context.Context, _ *Call, after time.Duration) error {
	l.refused = append(l.refused, after)
	return nil
}

// Answered sums the tokens.
func (l *turns) Answered(_ context.Context, _ *Call, more int) error {
	l.more += more
	return nil
}

// tooMany refuses the first calls because they are too many.
func tooMany(first int64) func(int64) error {
	return func(n int64) error {
		if n <= first {
			return &Transient{Err: errors.New("429"), RetryAfter: 7 * time.Second, Limited: true}
		}
		return nil
	}
}

// TestRefusedCallsGetInLineAgain has a provider refuse a call more often than the gateway would try it.
func TestRefusedCallsGetInLineAgain(t *testing.T) {
	p, l := &paid{cost: 0.1, fail: tooMany(9)}, &turns{}
	s := New(nil)
	s.Register(p)
	s.Use(Limits{Limiter: l}, Backoff{Base: time.Millisecond, Max: 2})
	if _, err := s.Generate(context.Background(), ofRun(10)); err != nil {
		t.Fatal(err)
	}
	if p.calls.Load() != 10 || len(l.refused) != 9 || l.refused[0] != 7*time.Second {
		t.Errorf("%d calls, refusals %v", p.calls.Load(), l.refused)
	}
}

// second is a provider with another name.
type second struct{ paid }

// Info describes the provider.
func (*second) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "second"} }

// TestTheNextProviderTakesOver moves a call on when the first provider refuses it, and when it has no turn in time.
func TestTheNextProviderTakesOver(t *testing.T) {
	for name, c := range map[string]struct {
		turns []Turn
		asked int64
	}{"refused": {nil, 1}, "no turn": {[]Turn{{Wait: time.Hour, Why: "busy"}}, 0}} {
		a, b := &paid{fail: tooMany(100)}, &second{}
		s := New(Routes{"generate": {"paid", "second"}})
		s.Register(a)
		s.Register(b)
		s.Use(Limits{Limiter: &turns{list: c.turns}})
		if _, err := s.Generate(context.Background(), ofRun(10)); err != nil || a.calls.Load() != c.asked ||
			b.calls.Load() != 1 {
			t.Errorf("%s: %d and %d calls: %v", name, a.calls.Load(), b.calls.Load(), err)
		}
	}
}

// TestACallWaitsOnlySoLong refuses a call without a turn, as a Transient that says when to come back.
func TestACallWaitsOnlySoLong(t *testing.T) {
	p, s := &paid{}, New(nil)
	s.Register(p)
	s.Use(Limits{Limiter: &turns{list: []Turn{{Wait: 20 * time.Millisecond, Booked: true}, {Wait: time.Hour}}}})
	start := time.Now()
	_, err := s.Generate(context.Background(), ofRun(10))
	var tr *Transient
	if !errors.Is(err, ErrLimited) || !errors.As(err, &tr) || tr.RetryAfter != time.Hour || p.calls.Load() != 0 {
		t.Errorf("%d calls: %v", p.calls.Load(), err)
	}
	if time.Since(start) < 20*time.Millisecond {
		t.Error("the first turn was not waited for")
	}
}

// TestPatience is short for a person, long for work in the background, and never longer than the call has.
func TestPatience(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for want, ctx := range map[time.Duration]context.Context{Patience: context.Background(),
		LongPatience: WithPatience(context.Background(), LongPatience), time.Second: WithPatience(ctx, time.Hour)} {
		if got := time.Until(waitsUntil(ctx)); got > want || got < want-time.Second {
			t.Errorf("waits %s, want %s", got, want)
		}
	}
}

// TestRetryAfter reads what upstreams send.
func TestRetryAfter(t *testing.T) {
	now := time.Unix(1.8e9, 0)
	for _, c := range []struct {
		name, value string
		want        time.Duration
	}{{"Retry-After", "3", 3 * time.Second}, {"Retry-After", "0.5", time.Second / 2}, {"Retry-After", "soon", 0},
		{"Retry-After", now.Add(time.Minute).UTC().Format(http.TimeFormat), time.Minute},
		{"X-RateLimit-Reset", "1800000020000", 20 * time.Second}, {"X-RateLimit-Reset", "58", 0}} {
		if got := retryAfter(http.Header{http.CanonicalHeaderKey(c.name): {c.value}}, now); got != c.want {
			t.Errorf("%s %s: %s, want %s", c.name, c.value, got, c.want)
		}
	}
}

// TestTokensOfTheAnswerCount corrects the estimate once the usage is known.
func TestTokensOfTheAnswerCount(t *testing.T) {
	l, s := &turns{list: []Turn{{Booked: true, Tokens: 100}}}, New(nil)
	s.Register(used{})
	s.Use(Limits{Limiter: l})
	if _, err := s.Generate(context.Background(), ofRun(10)); err != nil || l.more != 250 {
		t.Errorf("%d more tokens: %v", l.more, err)
	}
}

// used is a provider that reports its tokens.
type used struct{}

// Info describes the provider.
func (used) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "used"} }

// Generate answers with a usage.
func (used) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	return &gatewayv1.GenerateResponse{Usage: &gatewayv1.Usage{InputTokens: 100, CacheReadTokens: 50,
		OutputTokens: 200}}, nil
}

// Tests of model choice: defaults per step, then the deployment, the tenant and the request, field by field.

// TestResolveLayers checks every layer and that an unset field keeps the value below it.
func TestResolveLayers(t *testing.T) {
	if m := Resolve(context.Background(), "judge", nil); m.GetModel() != judge || m.GetEffort() != "" {
		t.Fatalf("judge default %v", m)
	}
	if m := Resolve(context.Background(), "unknown_step", nil); m.GetModel() != fast || m.GetMaxTokens() != 4000 {
		t.Fatalf("fallback default %v", m)
	}
	SetScopeModels(func(_ context.Context, s scope.Scope, step string) *commonv1.ModelSpec {
		if s.Tenant == "acme" && step == "extract" {
			return &commonv1.ModelSpec{Model: strong, Effort: "high"}
		}
		return nil
	}, nil)
	defer SetScopeModels(nil, nil)
	ctx := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "default"})
	m := Resolve(ctx, "extract", nil)
	if m.GetModel() != strong || m.GetEffort() != "high" || m.GetMaxTokens() != 16000 {
		t.Fatalf("deployment + tenant %v", m)
	}
	req := &commonv1.Models{All: &commonv1.ModelSpec{Effort: "low"},
		Steps: map[string]*commonv1.ModelSpec{"extract": {Model: "my-model", Options: map[string]string{"k": "v"}}}}
	m = Resolve(ctx, "extract", req)
	if m.GetModel() != "my-model" || m.GetEffort() != "low" || m.GetOptions()["k"] != "v" {
		t.Fatalf("request overrides %v", m)
	}
	if Defaults["extract"].GetModel() != fast {
		t.Fatal("resolving changed the defaults")
	}
}

// TestSpecPicksProviderAndModel checks that a request's spec routes to its provider and reaches it resolved.
func TestSpecPicksProviderAndModel(t *testing.T) {
	a, b := &fake{name: "a"}, &fake{name: "b"}
	s := New(Routes{"generate": {"a", "b"}})
	s.Register(a)
	s.Register(b)
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "answer"},
		Model: &commonv1.ModelSpec{Provider: "b", Effort: "high"}}
	got, err := s.Generate(context.Background(), req)
	if err != nil || got.GetProvider() != "b" || a.calls != 0 {
		t.Fatalf("spec did not pick provider b: %v %v", got, err)
	}
	if req.GetModel().GetModel() != fast || req.GetModel().GetEffort() != "high" || req.GetMaxTokens() != 4000 {
		t.Fatalf("resolved spec %v, max tokens %d", req.GetModel(), req.GetMaxTokens())
	}
}

// Tests of streams that break off: what they had produced is spend, whoever ended them.

var (
	errGone = errors.New("the caller is gone")
	errLost = errors.New("the provider is gone")
)

// speaker streams some text and an answer that costs money, unless it breaks off before that.
type speaker struct {
	fake
	text []string
	lost bool
	used *gatewayv1.Usage
}

// Stream sends the text in parts, then the answer.
func (s *speaker) Stream(_ context.Context, _ *gatewayv1.GenerateRequest,
	emit func(*gatewayv1.StreamEvent) error) error {
	for _, x := range s.text {
		if err := emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_TextDelta{TextDelta: x}}); err != nil {
			return err
		}
	}
	if s.used != nil {
		return &BrokenStream{Err: errLost, Usage: s.used}
	}
	if s.lost {
		return errLost
	}
	done := &gatewayv1.GenerateResponse{Usage: &gatewayv1.Usage{OutputTokens: 30, CostUsd: 0.5}}
	return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: done}})
}

// books is a ledger that notes each call. It fails when its context has ended.
type books struct {
	MemoryLedger
	calls []Call
}

// Add notes the call.
func (b *books) Add(ctx context.Context, call *Call) error {
	b.calls = append(b.calls, *call)
	return errors.Join(ctx.Err(), b.MemoryLedger.Add(ctx, call))
}

// expect wants one call with some output tokens and a cost, or no call when tokens is negative.
func (b *books) expect(t *testing.T, tokens int32, cost float64) {
	t.Helper()
	if tokens < 0 {
		if len(b.calls) != 0 {
			t.Errorf("recorded %v", b.calls)
		}
		return
	}
	spent, _ := b.Spent(context.Background(), "r")
	if len(b.calls) != 1 || b.calls[0].Usage.GetOutputTokens() != tokens || math.Abs(spent-cost) > 1e-9 {
		t.Errorf("recorded %v, spent %v", b.calls, spent)
	}
}

// answers is a hook of a cache or an audit: it notes what the gateway calls a successful answer.
type answers struct{ seen []Call }

// Name names the hook.
func (*answers) Name() string { return "answers" }

// AfterResponse notes the call.
func (a *answers) AfterResponse(_ context.Context, call *Call) error {
	a.seen = append(a.seen, *call)
	return nil
}

// TestABrokenStreamIsRecorded breaks streams off at each place and looks at the ledger.
func TestABrokenStreamIsRecorded(t *testing.T) {
	text := []string{strings.Repeat("a", 30), strings.Repeat("é", 11)}
	for name, c := range map[string]struct {
		p      *speaker
		until  int
		want   error
		tokens int32
		cost   float64
	}{
		"to the end":                 {&speaker{text: text}, 9, nil, 30, 0.5},
		"the caller goes at the end": {&speaker{text: text}, 2, errGone, 30, 0.5},
		"the caller goes before":     {&speaker{text: text}, 1, errGone, 11, 0.13},
		"the provider breaks off":    {&speaker{text: text, lost: true}, 9, errLost, 11, 0.13},
		"the provider knows more": {&speaker{text: text, used: &gatewayv1.Usage{OutputTokens: 40, CostUsd: 0.7}}, 9,
			errLost, 40, 0.7},
		"nothing came": {&speaker{lost: true}, 9, errLost, -1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, ledger, good := New(Routes{"generate": {"p"}}), &books{}, &answers{}
			c.p.name, c.p.models = "p", []*gatewayv1.Model{{Id: "m", InputUsd: 10_000, OutputUsd: 10_000}}
			s.Register(c.p)
			s.Use(Telemetry{}, good, Budget{Ledger: ledger, DefaultCap: 50})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			seen, finals := 0, 0
			req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{RunId: "r"}, System: "Be brief",
				Model: &commonv1.ModelSpec{Model: "m"}}
			err := s.Stream(ctx, req, func(ev *gatewayv1.StreamEvent) error {
				if ev.GetDone() != nil {
					finals++
				}
				if seen++; seen > c.until {
					cancel()
					return errGone
				}
				return nil
			})
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			if c.want != nil && len(good.seen) > 0 || c.want == nil && len(good.seen) != 1 {
				t.Errorf("%d successful answers", len(good.seen))
			}
			if errors.Is(err, errLost) && finals > 0 {
				t.Error("the caller got a final answer of a broken stream")
			}
			ledger.expect(t, c.tokens, c.cost)
		})
	}
}

// failing is a provider whose streams fail, some after their first word.
type failing struct {
	fake
	says string
	err  error
}

// Stream says its word and fails.
func (f *failing) Stream(_ context.Context, _ *gatewayv1.GenerateRequest,
	emit func(*gatewayv1.StreamEvent) error) error {
	if f.says == "" {
		return f.err
	}
	return errors.Join(emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_TextDelta{TextDelta: f.says}}), f.err)
}

// TestAStreamMovesOnBeforeItsFirstEvent goes to the next provider when the first is overloaded, and not when the
// request is wrong or a part of an answer has arrived.
func TestAStreamMovesOnBeforeItsFirstEvent(t *testing.T) {
	busy := &Transient{Err: errors.New("overloaded")}
	for name, c := range map[string]struct {
		first  Provider
		events int
		ok     bool
	}{
		"overloaded":   {&failing{fake{name: "a"}, "", busy}, 1, true},
		"wrong":        {&failing{fake{name: "a"}, "", errors.New("wrong")}, 0, false},
		"broken after": {&failing{fake{name: "a"}, "He", busy}, 1, false},
	} {
		s := New(Routes{"generate": {"a", "b"}})
		s.Register(c.first)
		s.Register(&fake{name: "b"})
		s.Use(Backoff{Max: 2})
		events := 0
		err := s.Stream(t.Context(), &gatewayv1.GenerateRequest{}, func(*gatewayv1.StreamEvent) error {
			events++
			return nil
		})
		if (err == nil) != c.ok || events != c.events {
			t.Errorf("%s: %d events, error %v", name, events, err)
		}
	}
}

// Tests of the registry: which registered model of which provider takes a call, with which settings and at what price.

// vectors is a provider that makes them.
type vectors struct{ info *gatewayv1.ProviderInfo }

// Info describes it.
func (v *vectors) Info() *gatewayv1.ProviderInfo { return v.info }

// Embed gives one vector per text.
func (v *vectors) Embed(_ context.Context, r *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	out := &gatewayv1.EmbedResponse{Provider: v.info.Name, Model: r.GetModel().GetModel()}
	for range r.GetTexts() {
		out.Vectors = append(out.Vectors, &gatewayv1.Vector{Values: []float32{1}})
	}
	return out, nil
}

// company registers two accounts with one company for everybody, and one that the workspace acme brings.
func company() (s *Gateway, first, second, own *fake) {
	first = &fake{name: "first", kind: "anthropic", models: []*gatewayv1.Model{
		{Id: "small", StandsFor: []string{"fast"}, Effort: "low", AnswerTokens: 2000, InputUsd: 1, OutputUsd: 2},
		{Id: "large", Name: "careful", StandsFor: []string{"strong"}, Effort: "high", InputUsd: 10, OutputUsd: 20},
		{Id: "large", Name: "hasty", Effort: NoEffort}}}
	second = &fake{name: "second", kind: "anthropic", models: []*gatewayv1.Model{{Id: "small", InputUsd: 1},
		{Id: "only-here"}}}
	own = &fake{name: "ours", kind: "anthropic", models: []*gatewayv1.Model{{Id: "small", InputUsd: 1}}}
	s = New(Routes{"generate": {"first", "second"}})
	s.Register(&vectors{&gatewayv1.ProviderInfo{Name: HashProvider}})
	s.Register(&vectors{&gatewayv1.ProviderInfo{Name: "vectors",
		Models: []*gatewayv1.Model{{Id: "embed", Embeds: true}}}})
	s.Register(first)
	s.Register(second)
	s.OwnWith(func(_ context.Context, tenant string) ([]Provider, error) {
		if tenant != "acme" {
			return nil, nil
		}
		return []Provider{own}, nil
	})
	return s, first, second, own
}

// at is the context of a workspace.
func at(tenant string) context.Context {
	return scope.With(context.Background(), scope.Scope{Tenant: tenant, Namespace: "main"})
}

// TestWhichModelTakesACall names models in every way there is, in a workspace with an own provider and in one without.
func TestWhichModelTakesACall(t *testing.T) {
	s, _, _, _ := company()
	for _, c := range []struct {
		tenant, step, provider, model string
		want                          string
	}{
		{"other", "answer", "", "", "first small low 2000"},
		{"other", "canon_types", "", "", "first large high 16000"},
		{"other", "answer", "", "careful", "first large high 4000"},
		{"other", "answer", "", "hasty", "first large  4000"},
		{"other", "answer", "second", "", "second small low 4000"},
		{"other", "answer", "", "only-here", "second only-here low 4000"},
		{"other", "answer", "", "nowhere", "nobody registered the model"},
		{"other", "answer", "second", "careful", "nobody registered the model"},
		{"other", "answer", "ours", "small", "no provider"},
		{"acme", "answer", "", "", "ours small low 4000"},
		{"acme", "canon_types", "", "", "ours small high 16000"},
		{"acme", "answer", "", "careful", "first large high 4000"},
		{"acme", "answer", "first", "small", "first small low 2000"},
	} {
		got := s.Settle(at(c.tenant), c.step, ResolveSpec(at(c.tenant), c.step,
			&commonv1.ModelSpec{Provider: c.provider, Model: c.model}))
		out, err := s.Generate(at(c.tenant), &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: c.step},
			Model: &commonv1.ModelSpec{Provider: c.provider, Model: c.model}})
		said := fmt.Sprint(err)
		if err == nil {
			said = fmt.Sprintf("%s %s %s %d", out.Provider, got.Model, got.Effort, got.MaxTokens)
			if got.Provider != out.Provider {
				t.Errorf("%+v: shown is %s, asked was %s", c, got.Provider, out.Provider)
			}
		}
		if !strings.Contains(said, c.want) {
			t.Errorf("%+v: got %s", c, said)
		}
	}
}

// TestSettingsOfAModel sends what is registered for a model, which a request can change, up to its longest answer.
func TestSettingsOfAModel(t *testing.T) {
	s, first, _, _ := company()
	first.models[0].Temperature, first.models[0].Options = new(0.5), map[string]string{"speed": "fast"}
	for _, c := range []struct {
		req    *gatewayv1.GenerateRequest
		effort string
		tokens int32
	}{
		{&gatewayv1.GenerateRequest{}, "low", 2000},
		{&gatewayv1.GenerateRequest{MaxTokens: 100}, "low", 100},
		{&gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Effort: "max", MaxTokens: 90_000}}, "max", 2000},
	} {
		if _, err := s.Generate(at("other"), c.req); err != nil {
			t.Fatal(err)
		}
		m := first.got.GetModel()
		if m.GetModel() != "small" || m.GetEffort() != c.effort || first.got.GetMaxTokens() != c.tokens ||
			m.GetTemperature() != 0.5 || m.GetOptions()["speed"] != "fast" {
			t.Errorf("asked %v with %d tokens, want %s and %d", m, first.got.GetMaxTokens(), c.effort, c.tokens)
		}
	}
}

// TestTheNextAccountTakesOver goes to the second account when the first is busy, with the settings that hold there.
func TestTheNextAccountTakesOver(t *testing.T) {
	s, first, second, _ := company()
	ledger := &books{}
	s.Use(Backoff{Base: time.Nanosecond, Max: 1}, Budget{Ledger: ledger, DefaultCap: 5})
	first.fails, second.models[0].Effort = 9, "high"
	out, err := s.Generate(at("other"), &gatewayv1.GenerateRequest{})
	if err != nil || out.GetProvider() != "second" {
		t.Fatalf("%v %v", out, err)
	}
	if m := second.got; m.GetModel().GetEffort() != "high" || m.GetMaxTokens() != 4000 {
		t.Errorf("the second got the settings of the first: %v", m)
	}
	if c := ledger.calls[len(ledger.calls)-1]; c.Provider != "second" || c.Owner != "" {
		t.Errorf("booked for %s of %q", c.Provider, c.Owner)
	}
}

// TestPricesAreRegistered counts what the model that answered costs, unless the provider says so itself.
func TestPricesAreRegistered(t *testing.T) {
	w := way{entry: &entry{info: &gatewayv1.ProviderInfo{Models: []*gatewayv1.Model{
		{Id: "claude-opus-5", InputUsd: 5}, {Id: "claude-opus-5-6", InputUsd: 4, OutputUsd: 20, CachedUsd: 0.2},
		{Id: "claude-haiku-5-5", InputUsd: 0.1, OutputUsd: 0.5, CachedUsd: 0.01, LongPromptTimes: 5}}}}}
	w.model = w.info.Models[0]
	for _, c := range []struct {
		model string
		u     *gatewayv1.Usage
		want  float64
	}{
		{"claude-opus-5-6-20261101", &gatewayv1.Usage{InputTokens: 1e5, CacheReadTokens: 1e6, CacheWriteTokens: 1e5,
			OutputTokens: 1e5}, 0.4 + 0.2 + 0.5 + 2},
		{"claude-haiku-5-5", &gatewayv1.Usage{InputTokens: 1e5, OutputTokens: 1e5}, 0.01 + 0.05},
		{"claude-haiku-5-5", &gatewayv1.Usage{InputTokens: 1e5, CacheReadTokens: 1e5, OutputTokens: 1e5},
			0.05 + 0.005 + 0.25},
		{"something else", &gatewayv1.Usage{InputTokens: 1e6}, 5},
		{"claude-opus-5-6", &gatewayv1.Usage{InputTokens: 1e6, CostUsd: 7}, 7},
	} {
		if w.price(c.model, c.u); math.Abs(c.u.CostUsd-c.want) > 1e-9 {
			t.Errorf("%s costs %v, want %v", c.model, c.u.CostUsd, c.want)
		}
	}
}

// TestChoicesAreWhatIsRegistered offers each registered model once, also when two accounts have the same one, and
// nothing of another workspace.
func TestChoicesAreWhatIsRegistered(t *testing.T) {
	s, _, _, _ := company()
	list := func(tenant, step string) string {
		var out []string
		for _, c := range s.Choices(at(tenant), step) {
			out = append(out, c.Provider+":"+c.Model)
		}
		return strings.Join(out, " ")
	}
	rest := " first:careful first:hasty second:small second:only-here"
	for tenant, want := range map[string]string{"other": "first:small" + rest,
		"acme": "ours:small first:small" + rest} {
		if got := list(tenant, "answer"); got != want {
			t.Errorf("%s: got %s, want %s", tenant, got, want)
		}
	}
	if got := list("acme", EmbedStep); got != "vectors:embed" {
		t.Errorf("vectors: %s", got)
	}
	for _, c := range []struct {
		tenant, provider, model string
		want                    bool
	}{{"other", "second", "small", true}, {"other", "second", "careful", false}, {"other", "", "hasty", true},
		{"other", "ours", "small", false}, {"acme", "ours", "small", true}, {"acme", "", "embed", false}} {
		if s.Offers(at(c.tenant), "answer", &commonv1.ModelSpec{Provider: c.provider, Model: c.model}) != c.want {
			t.Errorf("%+v", c)
		}
	}
}

// Tests of the shared adapter helpers: the event reader and the words of a failure.

// TestReadSSE reads named events, multi-line data and a last event without a blank line.
func TestReadSSE(t *testing.T) {
	var got []Event
	err := ReadSSE(strings.NewReader(": comment\nevent: a\ndata: 1\ndata: 2\n\n\ndata: last"), func(e Event) (
		bool, error) {
		got = append(got, e)
		return false, nil
	})
	if err != nil || len(got) != 2 || got[0].Name != "a" || got[0].Data != "1\n2" || got[1].Data != "last" {
		t.Fatalf("%v %v", got, err)
	}
}

// TestWhyACallFailed keeps the address and the answer of a provider out of what people read.
func TestWhyACallFailed(t *testing.T) {
	for said, err := range map[string]error{
		"too many calls to models at the moment: one a minute": fmt.Errorf("limits: %w",
			&Transient{Err: fmt.Errorf("%w: one a minute", ErrLimited)}),
		"the budget cap is reached: spent $1 of $1":      fmt.Errorf("budget: %w: spent $1 of $1", ErrBudget),
		"the provider did not answer":                    &Transient{Err: errors.New("dial tcp 10.0.0.7:80: refused")},
		"the provider gets too many calls at the moment": &Transient{Err: errors.New("429"), Limited: true},
		"the provider did not accept the call":           errors.New("upstream answered 401: key sk-1"),
	} {
		if got := Why(err); got != said {
			t.Errorf("%v: %q, want %q", err, got, said)
		}
	}
}
