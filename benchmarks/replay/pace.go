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

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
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
	pace Pace
	rest time.Duration

	mu   sync.Mutex
	free map[string]time.Time // when the next request to a model may be sent
}

// Over puts the pace in front of a model.
func (p Pace) Over(live port.Generator) port.Generator {
	return p.over(live, time.Minute)
}

// over is Over with the length of a rest.
func (p Pace) over(live port.Generator, rest time.Duration) *paced {
	return &paced{live: live, pace: p, rest: rest, free: map[string]time.Time{}}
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
		g.book(model, g.rest, 0)
	}
}

// turn waits until the model has rested and it is the request's turn.
func (g *paced) turn(ctx context.Context, model string) error {
	var every time.Duration
	if rpm := g.pace[model]; rpm > 0 {
		every = time.Minute / time.Duration(rpm)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(g.book(model, 0, every))):
		return nil
	}
}

// book gives out the next moment that a model is free, at least so far from now, and keeps it busy for a while from
// then on.
func (g *paced) book(model string, from, busy time.Duration) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	at := time.Now().Add(from)
	if free := g.free[model]; free.After(at) {
		at = free
	}
	g.free[model] = at.Add(busy)
	return at
}
