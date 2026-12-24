// Pacing: at most so many requests a minute to a model whose provider limits them. Without it a run asks faster than
// the provider allows, and fails once the retries of the gateway are used up.

package replay

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	port "github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// Pace holds the requests per minute allowed for each model. A model without an entry is not slowed down.
type Pace map[string]int

// Set reads one entry, model=requests per minute.
func (p Pace) Set(s string) error {
	model, n, _ := strings.Cut(s, "=")
	rpm, err := strconv.Atoi(n)
	if err != nil || rpm < 1 || model == "" {
		return fmt.Errorf("%q is not model=requests per minute", s)
	}
	p[model] = rpm
	return nil
}

// paced is a model whose requests are spread evenly over time.
type paced struct {
	live port.Generator
	by   map[string]*rate.Limiter
}

// Over puts the pace in front of a model.
func (p Pace) Over(live port.Generator) port.Generator {
	g := &paced{live: live, by: map[string]*rate.Limiter{}}
	for model, rpm := range p {
		g.by[model] = rate.NewLimiter(rate.Every(time.Minute/time.Duration(rpm)), 1)
	}
	return g
}

// Generate waits for the model's turn, then asks it.
func (g *paced) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	if l := g.by[req.GetModel().GetModel()]; l != nil {
		if err := l.Wait(ctx); err != nil {
			return nil, err
		}
	}
	return g.live.Generate(ctx, req)
}
