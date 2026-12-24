// Traces: requests, the work core reports, SQL, and model calls under the names OpenTelemetry has for generative AI.
// Those names are still marked as in development there, so they are used in this file and in metrics.go only.

package otlp

import (
	"context"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// sqlSpan is what core calls the span of a statement.
const sqlSpan = "postgres.query"

// Request opens the span of a request, in the trace that the caller sent along. It is named by the route that
// answered, never by the path.
func (s *sink) Request(r *http.Request) (context.Context, func(method, route string, code int)) {
	ctx, sp := s.tracer.Start(headers.Extract(r.Context(), propagation.HeaderCarrier(r.Header)), "HTTP",
		trace.WithSpanKind(trace.SpanKindServer))
	return ctx, func(method, route string, code int) {
		sp.SetName(method + " " + route)
		sp.SetAttributes(semconv.HTTPRequestMethodKey.String(method), semconv.HTTPRoute(route),
			semconv.HTTPResponseStatusCode(code))
		if code >= http.StatusInternalServerError {
			sp.SetStatus(codes.Error, http.StatusText(code))
		}
		sp.End()
	}
}

// Span opens a span. SQL gets one only as part of something else, since the workers ask the database all the time
// whether there is something to do.
func (s *sink) Span(ctx context.Context, name, res string, tags map[string]string) (context.Context, func(error)) {
	o := []trace.SpanStartOption{}
	if name == sqlSpan {
		if !trace.SpanContextFromContext(ctx).IsValid() {
			return ctx, func(error) {}
		}
		o = append(o, trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(semconv.DBSystemNamePostgreSQL, semconv.DBQueryText(res)))
	} else if res != "" {
		name += " " + res
	}
	ctx, sp := s.tracer.Start(ctx, name, append(o, trace.WithAttributes(attributes("argus.", tags)...))...)
	return ctx, func(err error) {
		if err != nil {
			sp.RecordError(err)
			sp.SetStatus(codes.Error, err.Error())
		}
		sp.End()
	}
}

// attributes turns tags into attributes whose names start with prefix.
func attributes(prefix string, tags map[string]string) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(tags))
	for k, v := range tags {
		out = append(out, attribute.String(prefix+k, v))
	}
	return out
}

// LLM records a model call that just ended, inside the span of the work that made it. It carries the numbers, never
// the prompt or the answer.
func (s *sink) LLM(ctx context.Context, c telemetry.LLMCall) {
	end := time.Now()
	call := described(c)
	op := call[0].Value.AsString()
	_, sp := s.tracer.Start(ctx, op+" "+c.Model, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithTimestamp(end.Add(-time.Duration(c.LatencyS*float64(time.Second)))), trace.WithAttributes(call...))
	sp.SetAttributes(semconv.GenAIUsageInputTokens(allInput(c)), semconv.GenAIUsageOutputTokens(c.OutputTokens),
		semconv.GenAIUsageCacheReadInputTokens(c.CacheReadTokens),
		semconv.GenAIUsageCacheCreationInputTokens(c.CacheWriteTokens),
		attribute.String("argus.step", c.Step), attribute.Float64("argus.cost_usd", c.CostUSD))
	if c.Tenant != "" {
		sp.SetAttributes(attribute.String("argus.tenant", c.Tenant))
	}
	if failed(c) {
		sp.SetStatus(codes.Error, "the model call failed")
	}
	sp.End(trace.WithTimestamp(end))
	s.called(ctx, c, call)
}

// described says which call it was: the operation first, then the provider and the model.
func described(c telemetry.LLMCall) []attribute.KeyValue {
	op, provider := semconv.GenAIOperationNameChat, semconv.GenAIProviderNameKey.String(c.Provider)
	if c.Operation == telemetry.Embed {
		op = semconv.GenAIOperationNameEmbeddings
	}
	if c.Provider == "bedrock" {
		provider = semconv.GenAIProviderNameAWSBedrock
	}
	out := []attribute.KeyValue{op, provider, semconv.GenAIRequestModel(c.Model)}
	if failed(c) {
		out = append(out, semconv.ErrorTypeOther)
	}
	return out
}

// allInput counts every token the model read, those of the cache too, as OpenTelemetry wants it.
func allInput(c telemetry.LLMCall) int {
	return c.InputTokens + c.CacheReadTokens + c.CacheWriteTokens
}

// failed tells whether a call ended without a good answer.
func failed(c telemetry.LLMCall) bool { return c.Outcome != "ok" }
