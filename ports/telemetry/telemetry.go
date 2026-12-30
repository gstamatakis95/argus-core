// Package telemetry is the telemetry port: metrics, spans and model call records, sent nowhere unless a sink is
// switched on. Core reports what it does here and never imports a vendor library. The sink is chosen by
// telemetry of argus.yaml and is off by default: none (every call is a no-op), log (one JSON line per metric), otlp
// (OpenTelemetry, in the package of that name) or any sink a binary registers, such as one for the monitoring service
// of a host. A sink that panics fails no metric and no model call.
package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Sink receives what core reports.
type Sink interface {
	Metric(name, kind string, value float64, tags map[string]string)
	Span(ctx context.Context, name, resource string, tags map[string]string) (context.Context, func(err error))
	LLM(ctx context.Context, rec LLMCall)
	Close()
}

// LLMCall is one model call, for metrics and LLM observability.
type LLMCall struct {
	Step             string  `json:"step"`
	Operation        string  `json:"operation,omitempty"`
	Model            string  `json:"model"`
	Provider         string  `json:"provider"`
	LatencyS         float64 `json:"latency_s"`
	Outcome          string  `json:"outcome"`
	InputTokens      int     `json:"input_tokens"`
	CacheReadTokens  int     `json:"cache_read_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	OutputTokens     int     `json:"output_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	Tenant           string  `json:"tenant,omitempty"`
}

// Embed is the Operation of a call that turns texts into vectors.
const Embed = "embed"

var (
	mu      sync.RWMutex
	current Sink = Null{}
	sinks        = map[string]func() (Sink, error){
		"none": func() (Sink, error) { return Null{}, nil },
		"log":  func() (Sink, error) { return Log{}, nil },
	}
	gaugeSources = map[int]func(){}
	nextSource   int
)

// Register makes a sink available under a name for Configure.
func Register(name string, factory func() (Sink, error)) {
	mu.Lock()
	defer mu.Unlock()
	sinks[name] = factory
}

// Configure switches to the named sink. An unknown or failing sink falls back to none with a warning.
func Configure(name string) {
	mu.Lock()
	defer mu.Unlock()
	if name == "" {
		name = "none"
	}
	f, ok := sinks[name]
	if !ok {
		slog.Warn("unknown telemetry sink, telemetry is off", "sink", name)
		current = Null{}
		return
	}
	s, err := f()
	if err != nil {
		slog.Warn("telemetry sink failed to start, telemetry is off", "sink", name, "err", err)
		s = Null{}
	}
	current = s
}

// Use installs a sink directly (tests and binaries that build their own).
func Use(s Sink) {
	mu.Lock()
	defer mu.Unlock()
	current = s
}

// Current returns the sink in use.
func Current() Sink {
	mu.RLock()
	defer mu.RUnlock()
	return current
}

// Enabled tells whether a sink other than none is in use.
func Enabled() bool {
	_, off := Current().(Null)
	return !off
}

// marks separate tags and fields in what sinks write, so a tag's value never holds one.
var marks = strings.NewReplacer(",", "_", "|", "_", "#", "_", "\n", "_", "\r", "_")

// clean keeps the tags a metric declares, each cut to 64 characters and without separators. An unknown metric panics,
// since it is a bug.
func clean(name string, tags map[string]string) (Metric, map[string]string) {
	m, ok := Metrics[name]
	if !ok {
		panic(fmt.Sprintf("metric %q is not in the telemetry catalogue", name))
	}
	out := map[string]string{}
	for _, t := range m.Tags {
		if v, ok := tags[t]; ok && v != "" {
			out[t] = marks.Replace(v[:min(64, len(v))])
		}
	}
	return m, out
}

// emit sends one metric value to the sink, never letting a sink failure reach the caller.
func emit(name string, value float64, tags map[string]string) {
	m, t := clean(name, tags)
	s := Current()
	if _, off := s.(Null); off {
		return
	}
	defer func() { _ = recover() }()
	s.Metric(name, m.Kind, value, t)
}

// Count adds to a count metric.
func Count(name string, value float64, tags map[string]string) { emit(name, value, tags) }

// Gauge sets a gauge metric.
func Gauge(name string, value float64, tags map[string]string) { emit(name, value, tags) }

// Histogram records one value of a histogram metric.
func Histogram(name string, value float64, tags map[string]string) { emit(name, value, tags) }

// Timed records the seconds since start into a histogram.
func Timed(name string, start time.Time, tags map[string]string) {
	Histogram(name, time.Since(start).Seconds(), tags)
}

// Span starts a trace span. Call the returned function with the outcome when it ends.
func Span(ctx context.Context, name, resource string, tags map[string]string) (context.Context, func(err error)) {
	cut := map[string]string{}
	for k, v := range tags {
		cut[k] = v[:min(200, len(v))]
	}
	return Current().Span(ctx, name, resource, cut)
}

// Tracer is a sink that can hand a trace on to another request.
type Tracer interface {
	// Inject writes the span of a context into the headers of a request, which goes on with its trace.
	Inject(ctx context.Context, h http.Header)
}

// Inject makes a request part of the trace of a context, when the sink traces.
func Inject(ctx context.Context, h http.Header) {
	if t, ok := Current().(Tracer); ok {
		defer func() { _ = recover() }()
		t.Inject(ctx, h)
	}
}

// Requests is a sink that traces the requests core serves. Without it a host can do so in server.Options.Wrap.
type Requests interface {
	// Request opens the span of a request, which goes on with the caller's trace. The function it returns ends the span
	// with the method, the route that answered and the status.
	Request(r *http.Request) (context.Context, func(method, route string, code int))
}

// Request starts the trace of a request, when the sink traces requests.
func Request(r *http.Request) (context.Context, func(method, route string, code int)) {
	if t, ok := Current().(Requests); ok {
		return t.Request(r)
	}
	return r.Context(), func(string, string, int) {}
}

// Call records one model call that just ended: the metrics and, for sinks that keep them, the call record. The
// context carries the span the call was made in.
func Call(ctx context.Context, c LLMCall) {
	Count("argus.llm.calls", 1, map[string]string{"step": c.Step, "model": c.Model, "provider": c.Provider,
		"outcome": c.Outcome})
	Histogram("argus.llm.latency", c.LatencyS, map[string]string{"step": c.Step, "model": c.Model,
		"provider": c.Provider})
	tags := map[string]string{"step": c.Step, "model": c.Model}
	for metric, v := range map[string]float64{"argus.llm.tokens.input": float64(c.InputTokens),
		"argus.llm.tokens.cache_read": float64(c.CacheReadTokens), "argus.llm.tokens.cache_write": float64(
			c.CacheWriteTokens), "argus.llm.tokens.output": float64(c.OutputTokens), "argus.llm.cost_usd": c.CostUSD} {
		if v != 0 {
			Count(metric, v, tags)
		}
	}
	if !Enabled() {
		return
	}
	defer func() { _ = recover() }()
	Current().LLM(ctx, c)
}

// AddGaugeSource registers a function that reports gauges, sinks that poll call every source once a minute. What has an
// end, such as a database that is closed, calls the function it returns and is asked no more.
func AddGaugeSource(fn func()) (remove func()) {
	mu.Lock()
	defer mu.Unlock()
	nextSource++
	id := nextSource
	gaugeSources[id] = fn
	return func() {
		mu.Lock()
		defer mu.Unlock()
		delete(gaugeSources, id)
	}
}

// PollGauges calls every gauge source, ignoring their failures.
func PollGauges() {
	mu.RLock()
	fns := slices.Collect(maps.Values(gaugeSources))
	mu.RUnlock()
	for _, fn := range fns {
		func() {
			defer func() { _ = recover() }()
			fn()
		}()
	}
}

// Null is the sink that drops everything.
type Null struct{}

// Metric drops a metric.
func (Null) Metric(string, string, float64, map[string]string) {}

// Span starts nothing.
func (Null) Span(ctx context.Context, _, _ string, _ map[string]string) (context.Context, func(error)) {
	return ctx, func(error) {}
}

// LLM drops a call record.
func (Null) LLM(context.Context, LLMCall) {}

// Close does nothing.
func (Null) Close() {}

// Log writes one JSON line per metric and call to the default logger.
type Log struct{ Null }

// Metric logs a metric.
func (Log) Metric(name, kind string, value float64, tags map[string]string) {
	b, _ := json.Marshal(map[string]any{"metric": name, "kind": kind, "value": value, "tags": tags})
	slog.Info(string(b))
}

// LLM logs a model call.
func (Log) LLM(ctx context.Context, c LLMCall) {
	b, _ := json.Marshal(c)
	slog.InfoContext(ctx, "llm "+string(b))
}

// Memory keeps everything in memory, for tests.
type Memory struct {
	Null
	mu      sync.Mutex
	Points  []Point
	Calls   []LLMCall
	Spans   []string
	Stopped int
}

// Point is one recorded metric value.
type Point struct {
	Name  string
	Kind  string
	Value float64
	Tags  map[string]string
}

// Metric records a metric.
func (m *Memory) Metric(name, kind string, value float64, tags map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Points = append(m.Points, Point{Name: name, Kind: kind, Value: value, Tags: tags})
}

// Span records a span name.
func (m *Memory) Span(ctx context.Context, name, _ string, _ map[string]string) (context.Context, func(error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Spans = append(m.Spans, name)
	return ctx, func(error) {}
}

// LLM records a model call.
func (m *Memory) LLM(_ context.Context, c LLMCall) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, c)
}

// Total sums a metric over the points whose tags include the given ones.
func (m *Memory) Total(name string, tags map[string]string) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var s float64
	for _, p := range m.Points {
		if p.Name == name && subset(tags, p.Tags) {
			s += p.Value
		}
	}
	return s
}

// subset tells whether every tag of a is in b.
func subset(a, b map[string]string) bool {
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
