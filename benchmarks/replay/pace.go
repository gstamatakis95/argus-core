// Pacing: at most so many requests a minute to a model whose provider limits them. When a provider refuses all the
// same, because something else uses the model too, everything that asks the model rests for a minute and tries again.
// The gateway's own retries are over in seconds, which a limit per minute outlasts.

package replay

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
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

// rests is how often a request rests before its error counts.
const rests = 5

// paced is a model whose requests are spread evenly over time.
type paced struct {
	live port.Generator
	by   map[string]*rate.Limiter
	rest time.Duration

	mu    sync.Mutex
	until map[string]time.Time
}

// Over puts the pace in front of a model.
func (p Pace) Over(live port.Generator) port.Generator {
	return p.over(live, time.Minute)
}

// over is Over with the length of a rest.
func (p Pace) over(live port.Generator, rest time.Duration) *paced {
	g := &paced{live: live, by: map[string]*rate.Limiter{}, rest: rest, until: map[string]time.Time{}}
	for model, rpm := range p {
		g.by[model] = rate.NewLimiter(rate.Every(time.Minute/time.Duration(rpm)), 1)
	}
	return g
}

// Generate waits for the model's turn, then asks it, again after a rest while the provider is busy.
func (g *paced) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	model := req.GetModel().GetModel()
	for i := 0; ; i++ {
		if err := g.turn(ctx, model); err != nil {
			return nil, err
		}
		resp, err := g.live.Generate(ctx, req)
		var busy *port.Transient
		if !errors.As(err, &busy) || i == rests {
			return resp, err
		}
		g.mu.Lock()
		g.until[model] = time.Now().Add(g.rest)
		g.mu.Unlock()
	}
}

// turn waits until the model has rested and it is the request's turn.
func (g *paced) turn(ctx context.Context, model string) error {
	for {
		g.mu.Lock()
		left := time.Until(g.until[model])
		g.mu.Unlock()
		if left <= 0 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(left):
		}
	}
	if l := g.by[model]; l != nil {
		return l.Wait(ctx)
	}
	return nil
}
