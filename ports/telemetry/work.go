// The work of a feature: one call gives a step its span, its count and its duration, so that a new feature is on the
// dashboards from its first day. tools/gostyle refuses a domain that reports no work.

package telemetry

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// Work opens the span of one step of a feature, such as the drafting of taxonomies. Call the function it returns with
// the outcome when the step ends. Both names are fixed words of the code, never something a person typed.
//
// Requests, jobs, SQL, model calls and calls to other services are reported without it. It is for what a feature does
// inside them.
func Work(ctx context.Context, feature, step string) (context.Context, func(err error)) {
	start := time.Now()
	ctx, end := Span(ctx, "argus."+feature, step, map[string]string{"feature": feature, "step": step})
	return ctx, func(err error) {
		tags := map[string]string{"feature": feature, "step": step, "outcome": OutcomeOf(err)}
		if tags["outcome"] != "failed" {
			err = nil
		}
		end(err)
		Count("argus.work.runs", 1, tags)
		Timed("argus.work.duration", start, tags)
	}
}

// stopped is the outcome of work that nobody waits for any more, which is no failure.
const stopped = "stopped"

// OutcomeOf is how something ended, for a metric: ok, failed, stopped when whoever wanted it went away, or refused for
// an error that says so with a method Refused, such as a request for something that does not exist.
func OutcomeOf(err error) string {
	var no interface{ Refused() bool }
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return stopped
	case errors.As(err, &no) && no.Refused():
		return "refused"
	}
	return "failed"
}

// Linker is a sink that can point from one trace to another, such as from a job to the request that asked for it.
type Linker interface {
	// Link has the next span of the context point to the span whose headers these are.
	Link(ctx context.Context, h http.Header) context.Context
}

// parentHeader is the header of W3C Trace Context that names a span.
const parentHeader = "traceparent"

// Mark names the span of a context in a word that can be stored, empty when there is none.
func Mark(ctx context.Context) string {
	h := http.Header{}
	Inject(ctx, h)
	return h.Get(parentHeader)
}

// Link has the next span of the context point to a span that Mark named.
func Link(ctx context.Context, mark string) context.Context {
	l, ok := Current().(Linker)
	if !ok || mark == "" {
		return ctx
	}
	return l.Link(ctx, http.Header{http.CanonicalHeaderKey(parentHeader): {mark}})
}
