// Traces: requests, the work core reports, SQL, and model calls under the names OpenTelemetry has for generative AI.
// Those names are still marked as in development there, so they are used in this file and in metrics.go only.

package otlp

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// sqlSpan is what core calls the span of a statement.
const sqlSpan = "postgres.query"

const (
	waiting = 2048            // how many spans wait to be sent. While there is no room, those that end are dropped
	batch   = 512             // the most spans of a request
	soon    = 5 * time.Second // how long a span waits for others
)

// span is one that did not end yet.
type span struct {
	s    *sink
	at   place
	once sync.Once
	json spanJSON
}

// begin opens a span in the trace of the context, or a new trace. A trace that its caller does not keep goes on too,
// but nothing of it is sent.
func (s *sink) begin(ctx context.Context, name string, kind int, attrs ...attribute) (context.Context, *span) {
	parent := placeOf(ctx)
	sp := &span{s: s, at: parent.child()}
	sp.json = spanJSON{TraceID: sp.at.trace, SpanID: sp.at.span, TraceState: sp.at.state, Parent: parent.span,
		Flags: sp.at.flags | flagKnowsRemote, Name: name, Kind: kind, Start: nanos(time.Now()), Attributes: attrs}
	if parent.remote {
		sp.json.Flags |= flagRemoteParent
	}
	return context.WithValue(ctx, placeKey{}, sp.at), sp
}

// add says more about a span.
func (sp *span) add(attrs ...attribute) {
	sp.json.Attributes = append(sp.json.Attributes, attrs...)
}

// fail marks a span as failed.
func (sp *span) fail(why string) {
	sp.json.Status = statusJSON{Code: statusError, Message: why}
}

// end hands a span over to be sent. It never waits: when too many wait already, this one is dropped.
func (sp *span) end(at time.Time) {
	sp.once.Do(func() {
		if sp.at.flags&flagSampled == 0 {
			return
		}
		sp.json.End = nanos(at)
		select {
		case sp.s.ended <- sp.json:
		default:
			sp.s.lost.Add(1)
		}
	})
}

// shipSpans sends the spans in batches, and what is left when the sink closes.
func (s *sink) shipSpans(ctx context.Context) {
	t := time.NewTicker(soon)
	defer t.Stop()
	var ready []spanJSON
	for {
		select {
		case sp := <-s.ended:
			if ready = append(ready, sp); len(ready) < batch {
				continue
			}
		case <-t.C:
		case <-s.stop:
			s.shipRest(ctx, ready)
			return
		}
		s.sendSpans(ctx, ready)
		ready = nil
	}
}

// shipRest sends the spans that are ready and those that still wait.
func (s *sink) shipRest(ctx context.Context, ready []spanJSON) {
	for n := len(s.ended); n > 0; n-- {
		ready = append(ready, <-s.ended)
	}
	for some := range slices.Chunk(ready, batch) {
		s.sendSpans(ctx, some)
	}
}

// sendSpans sends one batch, and says in the log how many spans were dropped since the last one.
func (s *sink) sendSpans(ctx context.Context, some []spanJSON) {
	if n := s.lost.Swap(0); n > 0 {
		s.out.complain(fmt.Errorf("%d spans were dropped, since too many waited", n))
	}
	if len(some) > 0 {
		s.out.send(ctx, "/v1/traces", tracesJSON{[]resourceSpans{{Resource: s.who, SchemaURL: schemaURL,
			ScopeSpans: []scopeSpans{{Scope: scope{scopeName}, SchemaURL: schemaURL, Spans: some}}}}})
	}
}

// Request opens the span of a request, in the trace that the caller sent along. It is named by the route that
// answered, never by the path.
func (s *sink) Request(r *http.Request) (context.Context, func(method, route string, code int)) {
	ctx, sp := s.begin(extract(r.Context(), r.Header), "HTTP", kindServer)
	return ctx, func(method, route string, code int) {
		sp.json.Name = method + " " + route
		sp.add(text("http.request.method", method), text("http.route", route),
			number("http.response.status_code", code))
		if code >= http.StatusInternalServerError {
			sp.fail(http.StatusText(code))
		}
		sp.end(time.Now())
	}
}

// Span opens a span. SQL gets one only as part of something else, since the workers ask the database all the time
// whether there is something to do.
func (s *sink) Span(ctx context.Context, name, res string, tags map[string]string) (context.Context, func(error)) {
	kind, attrs := kindInternal, attributes("argus.", tags)
	if name == sqlSpan {
		if placeOf(ctx).trace == "" {
			return ctx, func(error) {}
		}
		kind = kindClient
		attrs = append(attrs, text("db.system.name", "postgresql"), text("db.query.text", res))
	} else if res != "" {
		name += " " + res
	}
	ctx, sp := s.begin(ctx, name, kind, attrs...)
	return ctx, func(err error) {
		now := time.Now()
		if err != nil {
			sp.json.Events = []eventJSON{{Time: nanos(now), Name: "exception", Attributes: []attribute{
				text("exception.type", fmt.Sprintf("%T", err)), text("exception.message", err.Error())}}}
			sp.fail(err.Error())
		}
		sp.end(now)
	}
}

// LLM records a model call that just ended, inside the span of the work that made it. It carries the numbers, never
// the prompt or the answer.
func (s *sink) LLM(ctx context.Context, c telemetry.LLMCall) {
	end := time.Now()
	call := described(c)
	_, sp := s.begin(ctx, *call[0].Value.String+" "+c.Model, kindClient, slices.Clone(call)...)
	sp.json.Start = nanos(end.Add(-time.Duration(c.LatencyS * float64(time.Second))))
	sp.add(number("gen_ai.usage.input_tokens", allInput(c)), number("gen_ai.usage.output_tokens", c.OutputTokens),
		number("gen_ai.usage.cache_read.input_tokens", c.CacheReadTokens),
		number("gen_ai.usage.cache_creation.input_tokens", c.CacheWriteTokens), text("argus.step", c.Step),
		decimal("argus.cost_usd", c.CostUSD))
	if c.Tenant != "" {
		sp.add(text("argus.tenant", c.Tenant))
	}
	if failed(c) {
		sp.fail("the model call failed")
	}
	sp.end(end)
	s.called(c, call)
}

// described says which call it was: the operation first, then the provider and the model.
func described(c telemetry.LLMCall) []attribute {
	op, provider := "chat", c.Provider
	if c.Operation == telemetry.Embed {
		op = "embeddings"
	}
	if provider == "bedrock" {
		provider = "aws.bedrock"
	}
	out := []attribute{text("gen_ai.operation.name", op), text("gen_ai.provider.name", provider),
		text("gen_ai.request.model", c.Model)}
	if failed(c) {
		out = append(out, text("error.type", "_OTHER"))
	}
	return out
}

// allInput counts every token the model read, those of the cache too, as OpenTelemetry wants it.
func allInput(c telemetry.LLMCall) int {
	return c.InputTokens + c.CacheReadTokens + c.CacheWriteTokens
}

// failed tells whether a call ended without a good answer.
func failed(c telemetry.LLMCall) bool { return c.Outcome != "ok" }
