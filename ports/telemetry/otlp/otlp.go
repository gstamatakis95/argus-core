// Package otlp is the sink of the telemetry port that speaks OTLP, the protocol of OpenTelemetry: whatever takes OTLP
// over HTTP can show what Argus does, which is a Collector or most monitoring services. It sends a trace of every
// request, run, answer, search and tool call with the SQL and the model calls in it, and the argus.* metrics.
//
// It is one adapter among others. Nothing else in core knows OpenTelemetry, and a program that does not register this
// package does not link it.
package otlp

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// Name is what telemetry in argus.yaml says to choose this sink.
const Name = "otlp"

// Local is where a Collector on the same machine listens.
const Local = "http://localhost:4318"

// scopeName says in the data that core reported it.
const scopeName = "github.com/gstamatakis95/argus-core"

const (
	// every is how often metrics are sent and gauges are asked for.
	every = time.Minute
	// last is how long a program that stops waits for what is left to be sent.
	last = 5 * time.Second
)

// Options say who reports and where to.
type Options struct {
	Service string            // the name of the program (argus)
	Version string            // its version
	URL     string            // where OTLP over HTTP is taken, without /v1/traces (Local)
	Headers map[string]string // sent along, such as the key of a monitoring service
}

// Register makes the sink available under Name.
func Register(o Options) {
	telemetry.Register(Name, func() (telemetry.Sink, error) { return Open(context.Background(), o) })
}

// Open starts a sink. Nobody has to listen yet: what cannot be sent is dropped, and the log says so.
func Open(ctx context.Context, o Options) (telemetry.Sink, error) {
	base := strings.TrimRight(cmp.Or(o.URL, Local), "/")
	if u, err := url.Parse(base); err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("otlp: the url must start with http:// or https:// and name a host")
	}
	spans, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(base+"/v1/traces"),
		otlptracehttp.WithHeaders(o.Headers))
	if err != nil {
		return nil, err
	}
	points, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(base+"/v1/metrics"),
		otlpmetrichttp.WithHeaders(o.Headers))
	if err != nil {
		return nil, err
	}
	otel.SetErrorHandler(&complaints{})
	who := resource.NewWithAttributes(semconv.SchemaURL, semconv.ServiceName(cmp.Or(o.Service, "argus")),
		semconv.ServiceVersion(cmp.Or(o.Version, "dev")))
	return newSink(sdktrace.NewTracerProvider(sdktrace.WithBatcher(spans), sdktrace.WithResource(who)),
		sdkmetric.NewMeterProvider(sdkmetric.WithResource(who),
			sdkmetric.WithReader(sdkmetric.NewPeriodicReader(points, sdkmetric.WithInterval(every)))))
}

// complaints logs what OpenTelemetry could not do, at most once a minute: while nobody listens, every batch fails.
type complaints struct{ next atomic.Int64 }

// Handle logs an error, or leaves it out when there was one just now.
func (c *complaints) Handle(err error) {
	now, next := time.Now(), c.next.Load()
	if now.UnixNano() < next || !c.next.CompareAndSwap(next, now.Add(time.Minute).UnixNano()) {
		return
	}
	slog.Warn("telemetry was not sent", "err", err)
}

// sink sends to whoever takes OTLP.
type sink struct {
	traces *sdktrace.TracerProvider
	points *sdkmetric.MeterProvider
	tracer trace.Tracer
	*instruments
	stop chan struct{}
}

// headers carries a trace in the headers of a request, in the format of W3C Trace Context.
var headers = propagation.TraceContext{}

// newSink reports to two open providers and asks for the gauges from time to time.
func newSink(traces *sdktrace.TracerProvider, points *sdkmetric.MeterProvider) (*sink, error) {
	in, err := newInstruments(points.Meter(scopeName, metric.WithSchemaURL(semconv.SchemaURL)))
	if err != nil {
		return nil, err
	}
	s := &sink{traces: traces, points: points, instruments: in, stop: make(chan struct{}),
		tracer: traces.Tracer(scopeName, trace.WithSchemaURL(semconv.SchemaURL))}
	go s.poll()
	return s, nil
}

// poll asks core for its gauges until the sink closes.
func (s *sink) poll() {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			telemetry.PollGauges()
		case <-s.stop:
			return
		}
	}
}

// Inject writes the span of a context into the headers of a request, which goes on with its trace.
func (s *sink) Inject(ctx context.Context, h http.Header) {
	headers.Inject(ctx, propagation.HeaderCarrier(h))
}

// Close sends what is left, for a few seconds at most.
func (s *sink) Close() {
	close(s.stop)
	ctx, cancel := context.WithTimeout(context.Background(), last)
	defer cancel()
	if err := errors.Join(s.traces.Shutdown(ctx), s.points.Shutdown(ctx)); err != nil {
		slog.Warn("the last telemetry was not sent", "err", err)
	}
}
