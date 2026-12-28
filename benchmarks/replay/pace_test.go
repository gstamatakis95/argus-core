// Tests of the pace: which models wait, and what an entry looks like.

package replay

import (
	"context"
	"errors"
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
