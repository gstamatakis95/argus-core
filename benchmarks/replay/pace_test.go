// Tests of the pace: which models wait, and what an entry looks like.

package replay

import (
	"context"
	"testing"
	"time"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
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
