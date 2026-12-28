// Tests of the budget cap with calls that run at the same time, and of the holds that make it work.

package llmgateway

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// paid is a provider whose calls take a while and cost the same each. It knows its price: a dollar for a thousand
// tokens.
type paid struct {
	cost  float64
	takes time.Duration
	calls atomic.Int64
	fail  func(n int64) error
	tool  bool
}

// Info describes the provider.
func (*paid) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "paid"} }

// Price costs a dollar for a thousand tokens of output, and nothing for input.
func (*paid) Price(_ gatewayv1.Capability, _ string, u *gatewayv1.Usage) {
	u.CostUsd = float64(u.GetOutputTokens()) / 1000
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
