// Tests of the pace: which models wait, and what an entry looks like.

package replay

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// TestPace spreads the requests to the named model and leaves the others alone.
func TestPace(t *testing.T) {
	p := Pace{}
	if err := p.Set("slow=1200"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"slow", "slow=0", "=3", "slow=x"} {
		if p.Set(bad) == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	g := p.Over(&counter{})
	took := func(model string) time.Duration {
		t0 := time.Now()
		for range 4 {
			if _, err := g.Generate(context.Background(),
				&gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: model}}); err != nil {
				t.Fatal(err)
			}
		}
		return time.Since(t0)
	}
	if d := took("slow"); d < 140*time.Millisecond {
		t.Errorf("four requests at 1200 a minute took %s", d)
	}
	if d := took("other"); d > 100*time.Millisecond {
		t.Errorf("a model without a limit took %s", d)
	}
}

// refusing refuses its first requests as busy.
type refusing struct {
	left  int
	asked int
}

// Generate refuses while refusals are left.
func (r *refusing) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	r.asked++
	if r.left--; r.left >= 0 {
		return nil, &port.Transient{Err: errors.New("too many requests")}
	}
	return &gatewayv1.GenerateResponse{}, nil
}

// TestPaceRests asks again after a rest when the provider is busy, and gives up in the end.
func TestPaceRests(t *testing.T) {
	req := &gatewayv1.GenerateRequest{Model: &commonv1.ModelSpec{Model: "m"}}
	r := &refusing{left: 2}
	t0 := time.Now()
	if _, err := (Pace{}).over(r, 20*time.Millisecond).Generate(context.Background(), req); err != nil || r.asked != 3 {
		t.Errorf("asked %d times, error %v", r.asked, err)
	}
	if d := time.Since(t0); d < 40*time.Millisecond {
		t.Errorf("rested only %s", d)
	}
	r = &refusing{left: 100}
	_, err := (Pace{}).over(r, time.Millisecond).Generate(context.Background(), req)
	if err == nil || r.asked != rests+1 {
		t.Errorf("asked %d times, error %v", r.asked, err)
	}
}

// Tests of the kept answers and the budget, with a counting stand-in for the model.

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

// script answers each call with the next of its lines: an error, or a stop reason.
type script struct {
	lines []string
	n     int
}

// Generate gives the next line.
func (s *script) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	s.n++
	if l := s.lines[s.n-1]; l != "error" {
		return &gatewayv1.GenerateResponse{StopReason: l, Usage: &gatewayv1.Usage{CostUsd: 0.01}}, nil
	}
	return nil, errors.New("the model is down")
}

// TestAFailedAskLeavesItsPlace asks again after an error, a refusal and a cut-off answer. None of them is kept, and the
// answer that came in the end is the first one for the next run, which pays nothing.
func TestAFailedAskLeavesItsPlace(t *testing.T) {
	dir, live := t.TempDir(), &script{lines: []string{"error", "refusal", "max_tokens", "good", "second"}}
	v := open(t, dir, live, 1).Session()
	if _, err := v.Generate(context.Background(), &gatewayv1.GenerateRequest{System: "p",
		Model: &commonv1.ModelSpec{}}); err == nil {
		t.Fatal("the error is gone")
	}
	for _, want := range []string{"refusal", "max_tokens", "good", "second"} {
		if a := ask(t, v, "x", "p"); a != want {
			t.Fatalf("answer %s, want %s", a, want)
		}
	}
	s := open(t, dir, live, 1)
	v = s.Session()
	if a, b := ask(t, v, "x", "p"), ask(t, v, "x", "p"); a != "good" || b != "second" {
		t.Fatalf("answers %s %s from disk", a, b)
	}
	if used, hits := s.Used(); used.Calls != 0 || hits != 2 {
		t.Fatalf("%d calls, %d hits", used.Calls, hits)
	}
}

// TestARefusalOnDiskIsAskedAgain meets an answer that an earlier version kept although it was cut off.
func TestARefusalOnDiskIsAskedAgain(t *testing.T) {
	dir := t.TempDir()
	k, err := key(&gatewayv1.GenerateRequest{System: "p", Model: &commonv1.ModelSpec{}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := write(filepath.Join(dir, k[:2], k+"-0.json"), []byte(`{"stopReason": "max_tokens"}`)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if a := ask(t, open(t, dir, &counter{}, 1).Session(), "x", "p"); a != "1" {
			t.Fatalf("answer %s", a)
		}
	}
}

// TestSamplesKeepTheirAnswers draws named samples of one request in two orders, and finds the first sample where the
// answers were kept before samples had names.
func TestSamplesKeepTheirAnswers(t *testing.T) {
	dir, live := t.TempDir(), &counter{}
	if a := ask(t, open(t, dir, live, 1).Session(), "x", "p"); a != "1" {
		t.Fatalf("answer %s", a)
	}
	draw := func(names ...string) map[string]string {
		out, v := map[string]string{}, open(t, dir, live, 1).Session()
		for _, n := range names {
			r, err := v.Generate(WithSample(context.Background(), n), &gatewayv1.GenerateRequest{System: "p",
				Model: &commonv1.ModelSpec{}})
			if err != nil {
				t.Fatal(err)
			}
			out[n] = r.GetStopReason()
		}
		return out
	}
	first, second := draw("seed1", "", "seed2"), draw("seed2", "seed1", "")
	if first[""] != "1" || first["seed1"] == first["seed2"] || !maps.Equal(first, second) || live.n.Load() != 3 {
		t.Fatalf("first %v, then %v, %d calls", first, second, live.n.Load())
	}
}
