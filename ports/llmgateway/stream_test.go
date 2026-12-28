// Tests of streams that break off: what they had produced is spend, whoever ended them.

package llmgateway

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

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
			s.PriceWith(func(model string, u *gatewayv1.Usage) {
				if model == "m" {
					u.CostUsd = float64(u.GetInputTokens()+u.GetOutputTokens()) / 100
				}
			})
			c.p.name = "p"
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
