// Tests of streams that break off: what they had produced is spend, whoever ended them.

package llmgateway

import (
	"context"
	"errors"
	"strings"
	"testing"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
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
}

// Stream sends the text in parts, then the answer.
func (s *speaker) Stream(_ context.Context, _ *gatewayv1.GenerateRequest,
	emit func(*gatewayv1.StreamEvent) error) error {
	for _, x := range s.text {
		if err := emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_TextDelta{TextDelta: x}}); err != nil {
			return err
		}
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
		"the caller goes before":     {&speaker{text: text}, 1, errGone, 11, 0},
		"the provider breaks off":    {&speaker{text: text, lost: true}, 9, errLost, 11, 0},
		"nothing came":               {&speaker{lost: true}, 9, errLost, -1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, ledger := New(ParseRoutes("generate=p")), &books{}
			c.p.name = "p"
			s.Register(c.p)
			s.Use(Telemetry{}, Budget{Ledger: ledger, DefaultCap: 1})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			seen := 0
			req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{RunId: "r"}}
			err := s.Stream(ctx, req, func(*gatewayv1.StreamEvent) error {
				if seen++; seen > c.until {
					cancel()
					return errGone
				}
				return nil
			})
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			if c.tokens < 0 {
				if len(ledger.calls) != 0 {
					t.Errorf("recorded %v", ledger.calls)
				}
				return
			}
			spent, _ := ledger.Spent(ctx, "r")
			if len(ledger.calls) != 1 || ledger.calls[0].Usage.GetOutputTokens() != c.tokens || spent != c.cost {
				t.Errorf("recorded %v, spent %v", ledger.calls, spent)
			}
		})
	}
}
