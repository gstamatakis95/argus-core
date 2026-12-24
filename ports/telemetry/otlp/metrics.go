// Metrics: every one of the catalogue under its own name, and the two of OpenTelemetry for model calls, which
// dashboards made for generative AI look for.

package otlp

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"

	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// seconds are the steps in which durations are counted, from a quick query to a run of half an hour.
var seconds = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 1800}

// items are the steps in which anything else is counted.
var items = []float64{0, 1, 2, 5, 10, 20, 50, 100, 200, 500, 1000}

// tokens are the steps that OpenTelemetry advises for the tokens of a call.
var tokens = []float64{1, 4, 16, 64, 256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304, 16777216, 67108864}

// units are the units of the catalogue that UCUM, the standard for them, has a name for.
var units = map[string]string{"second": "s", "byte": "By"}

// record takes one value of a metric.
type record func(ctx context.Context, value float64, tags metric.MeasurementOption)

// instruments are the open metrics.
type instruments struct {
	byName    map[string]record
	usage     metric.Int64Histogram
	durations metric.Float64Histogram
}

// newInstruments opens every metric of the catalogue, a host's own among them when it added those before.
func newInstruments(m metric.Meter) (*instruments, error) {
	in := &instruments{byName: map[string]record{}}
	for name, d := range telemetry.Metrics {
		r, err := instrument(m, name, d)
		if err != nil {
			return nil, err
		}
		in.byName[name] = r
	}
	var err error
	if in.usage, err = m.Int64Histogram("gen_ai.client.token.usage", metric.WithUnit("{token}"),
		metric.WithDescription("Tokens of a model call"), metric.WithExplicitBucketBoundaries(tokens...)); err != nil {
		return nil, err
	}
	in.durations, err = m.Float64Histogram("gen_ai.client.operation.duration", metric.WithUnit("s"),
		metric.WithDescription("Duration of a model call"), metric.WithExplicitBucketBoundaries(seconds...))
	return in, err
}

// instrument opens one metric.
func instrument(m metric.Meter, name string, d telemetry.Metric) (record, error) {
	unit, ok := units[d.Unit]
	if !ok {
		unit = "{" + d.Unit + "}"
	}
	switch d.Kind {
	case "count":
		c, err := m.Float64Counter(name, metric.WithUnit(unit), metric.WithDescription(d.Description))
		return func(ctx context.Context, v float64, o metric.MeasurementOption) { c.Add(ctx, v, o) }, err
	case "gauge":
		g, err := m.Float64Gauge(name, metric.WithUnit(unit), metric.WithDescription(d.Description))
		return func(ctx context.Context, v float64, o metric.MeasurementOption) { g.Record(ctx, v, o) }, err
	}
	steps := items
	if unit == "s" {
		steps = seconds
	}
	h, err := m.Float64Histogram(name, metric.WithUnit(unit), metric.WithDescription(d.Description),
		metric.WithExplicitBucketBoundaries(steps...))
	return func(ctx context.Context, v float64, o metric.MeasurementOption) { h.Record(ctx, v, o) }, err
}

// Metric records one value. A metric that came into the catalogue after the start is left out.
func (in *instruments) Metric(name, _ string, value float64, tags map[string]string) {
	if r, ok := in.byName[name]; ok {
		r(context.Background(), value, metric.WithAttributes(attributes("", tags)...))
	}
}

// called records the two metrics of a model call.
func (in *instruments) called(ctx context.Context, c telemetry.LLMCall, call []attribute.KeyValue) {
	in.durations.Record(ctx, c.LatencyS, metric.WithAttributes(call...))
	if n := allInput(c); n > 0 {
		in.usage.Record(ctx, int64(n), metric.WithAttributes(call...),
			metric.WithAttributes(semconv.GenAITokenTypeInput))
	}
	if c.OutputTokens > 0 {
		in.usage.Record(ctx, int64(c.OutputTokens), metric.WithAttributes(call...),
			metric.WithAttributes(semconv.GenAITokenTypeOutput))
	}
}
