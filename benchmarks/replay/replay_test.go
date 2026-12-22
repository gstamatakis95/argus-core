// Tests of the kept answers and the budget, with a counting stand-in for the model.

package replay

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	port "github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// counter answers each call with its number, at a fixed price.
type counter struct {
	n    atomic.Int64
	cost float64
}

// Generate answers one call.
func (c *counter) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	return &gatewayv1.GenerateResponse{
		StopReason: fmt.Sprint(c.n.Add(1)), Usage: &gatewayv1.Usage{CostUsd: c.cost},
	}, nil
}

// ask sends one prompt from a run and returns the number of the answer.
func ask(t *testing.T, v *Session, run, prompt string) string {
	t.Helper()
	out, err := v.Generate(context.Background(), &gatewayv1.GenerateRequest{System: prompt,
		Model: &commonv1.ModelSpec{}, Context: &gatewayv1.CallContext{RunId: run}})
	if err != nil {
		t.Fatal(err)
	}
	return out.GetStopReason()
}

// open makes a store or fails the test.
func open(t *testing.T, dir string, live port.Generator, budget float64) *Store {
	t.Helper()
	s, err := Open(dir, live, budget)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestAnswersAreKept gives a second sample for a repeated request, and the same answers in the same places to another
// session and to another run, which pays nothing.
func TestAnswersAreKept(t *testing.T) {
	dir, live := t.TempDir(), &counter{cost: 0.01}
	s := open(t, dir, live, 1)
	for range 2 {
		v := s.Session()
		if a, b, c := ask(t, v, "x", "p"), ask(t, v, "y", "p"), ask(t, v, "x", "q"); a != "1" || b != "2" || c != "3" {
			t.Fatalf("answers %s %s %s", a, b, c)
		}
	}
	again := open(t, dir, live, 1)
	if a := ask(t, again.Session(), "z", "p"); a != "1" {
		t.Fatalf("answer %s after a restart", a)
	}
	used, hits := again.Used()
	if used.CostUSD != 0 || hits != 1 || live.n.Load() != 3 {
		t.Fatalf("used %+v, %d hits, %d calls", used, hits, live.n.Load())
	}
	if tot, err := Total(dir); err != nil || tot.Calls != 3 || tot.CostUSD < 0.0299 || tot.CostUSD > 0.0301 {
		t.Fatalf("total %+v, %v", tot, err)
	}
}

// TestBudget refuses the call that could go over, and a run without a budget.
func TestBudget(t *testing.T) {
	s := open(t, t.TempDir(), &counter{cost: 0.4}, 1)
	v := s.Session()
	ask(t, v, "", "a")
	ask(t, v, "", "b")
	_, err := v.Generate(context.Background(), &gatewayv1.GenerateRequest{System: "c"})
	if !errors.Is(err, port.ErrBudget) {
		t.Fatalf("a third call at $0.40 of $1: %v", err)
	}
	if _, err := Open(t.TempDir(), &counter{}, 0); err == nil {
		t.Fatal("a run without a budget was accepted")
	}
}
