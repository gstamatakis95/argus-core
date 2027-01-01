// Package telemetry is the telemetry port: metrics, spans and model call records, sent nowhere unless a sink is
// switched on. Core reports what it does here and never imports a vendor library. The sink is chosen by
// telemetry of argus.yaml and is off by default: none (every call is a no-op), log (one JSON line per metric), otlp
// (OpenTelemetry, in the package of that name) or any sink a binary registers, such as one for the monitoring service
// of a host. A sink that panics fails no metric and no model call.
package telemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sink receives what core reports.
type Sink interface {
	// Metric takes one value. The context of a histogram is the one it was measured in, so that a sink can name a trace
	// that shows such a value. A count and a gauge have none.
	Metric(ctx context.Context, name, kind string, value float64, tags map[string]string)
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

// Configure switches to the named sink, or to none when the name is empty. When there is no such sink, or it does not
// start, telemetry is off and the error says why. A sink that starts has reached nobody yet, so a receiver that is away
// is no error.
func Configure(name string) error {
	mu.RLock()
	f, ok := sinks[cmp.Or(name, "none")]
	names := slices.Sorted(maps.Keys(sinks))
	mu.RUnlock()
	if !ok {
		Use(Null{})
		return fmt.Errorf("telemetry: there is no %q, take one of %s", name, strings.Join(names, ", "))
	}
	s, err := f()
	if err != nil {
		Use(Null{})
		return fmt.Errorf("telemetry %s: %w", name, err)
	}
	Use(s)
	return nil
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
func emit(ctx context.Context, name string, value float64, tags map[string]string) {
	m, t := clean(name, tags)
	s := Current()
	if _, off := s.(Null); off {
		return
	}
	defer func() { _ = recover() }()
	s.Metric(ctx, name, m.Kind, value, t)
}

// Count adds to a count metric.
func Count(name string, value float64, tags map[string]string) {
	emit(context.Background(), name, value, tags)
}

// Gauge sets a gauge metric.
func Gauge(name string, value float64, tags map[string]string) {
	emit(context.Background(), name, value, tags)
}

// Histogram records one value of a histogram metric. The context says which trace it was measured in.
func Histogram(ctx context.Context, name string, value float64, tags map[string]string) {
	emit(ctx, name, value, tags)
}

// Timed records the seconds since start into a histogram.
func Timed(ctx context.Context, name string, start time.Time, tags map[string]string) {
	Histogram(ctx, name, time.Since(start).Seconds(), tags)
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
	Histogram(ctx, "argus.llm.latency", c.LatencyS, map[string]string{"step": c.Step, "model": c.Model,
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
func (Null) Metric(context.Context, string, string, float64, map[string]string) {}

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
func (Log) Metric(ctx context.Context, name, kind string, value float64, tags map[string]string) {
	b, _ := json.Marshal(map[string]any{"metric": name, "kind": kind, "value": value, "tags": tags})
	slog.InfoContext(ctx, string(b))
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
func (m *Memory) Metric(_ context.Context, name, kind string, value float64, tags map[string]string) {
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

// The closed catalogue of metrics. A new metric needs an entry here and a place on a dashboard (tools/dashboards), and
// tools/gostyle refuses one that nothing sends. Tags are a closed, low-cardinality set: no query text, title, user,
// e-mail or address ever becomes a tag.

// Metric describes one metric of the catalogue.
type Metric struct {
	Kind        string
	Unit        string
	Description string
	Tags        []string
}

// Metrics is the catalogue, by name.
var Metrics = map[string]Metric{
	"argus.http.requests": {Kind: "count", Unit: "request", Tags: []string{"route", "method", "status_class"},
		Description: "HTTP requests served"},
	"argus.http.latency": {Kind: "histogram", Unit: "second", Tags: []string{"route", "method", "status_class"},
		Description: "HTTP request latency"},
	"argus.http.in_flight": {Kind: "gauge", Unit: "request", Tags: []string{},
		Description: "HTTP requests being served"},
	"argus.work.runs": {Kind: "count", Unit: "run", Tags: []string{"feature", "step", "outcome"},
		Description: "Steps that features did, such as storing a document or drafting a taxonomy"},
	"argus.work.duration": {Kind: "histogram", Unit: "second", Tags: []string{"feature", "step", "outcome"},
		Description: "How long the steps of features took"},
	"argus.jobs.finished": {Kind: "count", Unit: "job", Tags: []string{"kind", "outcome"},
		Description: "Runs of jobs by how they ended: done, retry, dead, or lost to another worker"},
	"argus.jobs.duration": {Kind: "histogram", Unit: "second", Tags: []string{"kind"},
		Description: "How long a run of a job took"},
	"argus.jobs.wait": {Kind: "histogram", Unit: "second", Tags: []string{"kind"},
		Description: "How long a job waited for a worker after it could run"},
	"argus.jobs.depth": {Kind: "gauge", Unit: "job", Tags: []string{"state"},
		Description: "Jobs in the queue by state"},
	"argus.jobs.oldest_age_seconds": {Kind: "gauge", Unit: "second", Tags: []string{"state"},
		Description: "Age of the oldest job in each state, of a ready one since it could run"},
	"argus.db.latency": {Kind: "histogram", Unit: "second", Tags: []string{"schema", "operation", "outcome"},
		Description: "How long statements took in Postgres, by the schema they work in"},
	"argus.db.connections": {Kind: "gauge", Unit: "connection", Tags: []string{"schema", "state"},
		Description: "Connections to Postgres that are open, by whether they are used or idle"},
	"argus.outbound.requests": {Kind: "count", Unit: "request", Tags: []string{"peer", "status_class"},
		Description: "HTTP requests to other services, such as the search engine or a webhook"},
	"argus.outbound.latency": {Kind: "histogram", Unit: "second", Tags: []string{"peer", "status_class"},
		Description: "How long other services took to answer"},
	"argus.llm.calls": {Kind: "count", Unit: "call", Tags: []string{"step", "model", "provider", "outcome"},
		Description: "Model calls made"},
	"argus.llm.latency": {Kind: "histogram", Unit: "second", Tags: []string{"step", "model", "provider"},
		Description: "Model call latency"},
	"argus.llm.tokens.input": {Kind: "count", Unit: "token", Tags: []string{"step", "model"},
		Description: "Input tokens, uncached"},
	"argus.llm.tokens.cache_read": {Kind: "count", Unit: "token", Tags: []string{"step", "model"},
		Description: "Input tokens read from the prompt cache"},
	"argus.llm.tokens.cache_write": {Kind: "count", Unit: "token", Tags: []string{"step", "model"},
		Description: "Input tokens written to the prompt cache"},
	"argus.llm.tokens.output": {Kind: "count", Unit: "token", Tags: []string{"step", "model"},
		Description: "Output tokens"},
	"argus.llm.cost_usd": {Kind: "count", Unit: "dollar", Tags: []string{"step", "model"},
		Description: "Model spend"},
	"argus.llm.cache_hits": {Kind: "count", Unit: "call", Tags: []string{"step"},
		Description: "Model calls answered from the local response cache"},
	"argus.llm.budget_exceeded": {Kind: "count", Unit: "call", Tags: []string{"step"},
		Description: "Model calls refused by the budget cap"},
	"argus.llm.unusable": {Kind: "count", Unit: "call", Tags: []string{"step"},
		Description: "Answers of a model that could not be read, so that the step went on without them or failed"},
	"argus.llm.rate_limited": {Kind: "count", Unit: "call", Tags: []string{"provider", "model", "outcome"},
		Description: "Model calls that a rate limit held up: waited, refused after waiting, or paused by the provider"},
	"argus.llm.rate_limit_wait_s": {Kind: "count", Unit: "second", Tags: []string{"provider", "model"},
		Description: "Time model calls waited for their turn"},
	"argus.llm.ledger_errors": {Kind: "count", Unit: "error", Tags: []string{"op"},
		Description: "Writes to the spend ledger that failed, the cost of a call that is lost among them"},
	"argus.runs": {Kind: "count", Unit: "run", Tags: []string{"kind", "algorithm", "outcome"},
		Description: "Agent runs finished"},
	"argus.run.duration": {Kind: "histogram", Unit: "second", Tags: []string{"kind", "algorithm", "outcome"},
		Description: "Agent run duration"},
	"argus.run.documents": {Kind: "count", Unit: "document", Tags: []string{"kind"},
		Description: "Documents processed by runs"},
	"argus.extraction.facts": {Kind: "count", Unit: "fact", Tags: []string{"outcome"},
		Description: "Facts proposed by population runs"},
	"argus.discovery.ops": {Kind: "count", Unit: "operation", Tags: []string{},
		Description: "Schema change operations proposed by discovery"},
	"argus.ingest.documents": {Kind: "count", Unit: "document", Tags: []string{"format"},
		Description: "Documents ingested"},
	"argus.records.written": {Kind: "count", Unit: "record", Tags: []string{"outcome"},
		Description: "Records whose facts were written to the graph or taken out of it"},
	"argus.records.items": {Kind: "count", Unit: "item",
		Description: "Objects in lists of records that were written to the graph as things of their own."},
	"argus.records.links": {Kind: "count", Unit: "link", Tags: []string{"outcome"},
		Description: "Fields that name another record, by whether that record was there"},
	"argus.stream.entries": {Kind: "count", Unit: "entry", Tags: []string{"stream", "outcome"},
		Description: "Entries that came through a stream: stored, refused, or an empty message"},
	"argus.stream.delay": {Kind: "histogram", Unit: "second", Tags: []string{"stream"},
		Description: "How old a message was when it was stored"},
	"argus.stream.interruptions": {Kind: "count", Unit: "error", Tags: []string{"stream"},
		Description: "Times a stream failed, of the queue or of the store, and was opened again"},
	"argus.stream.paused": {Kind: "gauge", Unit: "stream", Tags: []string{"stream"},
		Description: "1 while a stream waits until more documents are read, else 0"},
	"argus.clusters.documents": {Kind: "count", Unit: "document", Tags: []string{"step"},
		Description: "Documents taken in for clusters, read by an embedding model, or added to a pinned cluster"},
	"argus.clusters.held": {Kind: "gauge", Unit: "document", Tags: []string{},
		Description: "Documents that a process keeps in memory for clusters"},
	"argus.taxonomies.documents": {Kind: "count", Unit: "document", Tags: []string{"found_by"},
		Description: "Documents filed under a subject, by who found the place, or under none"},
	"argus.taxonomies.changes": {Kind: "count", Unit: "change", Tags: []string{"outcome"},
		Description: "Changes of a tree that argus made by itself or suggested, and what people decided"},
	"argus.uploads.files": {Kind: "count", Unit: "file", Tags: []string{"format", "outcome"},
		Description: "Files dropped in the workbench"},
	"argus.uploads.bytes": {Kind: "count", Unit: "byte", Tags: []string{"format"},
		Description: "Bytes of dropped files"},
	"argus.search.queries": {Kind: "count", Unit: "query", Tags: []string{"mode"},
		Description: "Search queries"},
	"argus.search.latency": {Kind: "histogram", Unit: "second", Tags: []string{"mode"},
		Description: "Search latency"},
	"argus.search.results": {Kind: "histogram", Unit: "item", Tags: []string{"mode"},
		Description: "Results returned per search"},
	"argus.search.reranks": {Kind: "count", Unit: "query", Tags: []string{"reranker", "outcome"},
		Description: "Searches whose results a reranker ordered, or failed to"},
	"argus.search.rerank.latency": {Kind: "histogram", Unit: "second", Tags: []string{"reranker", "outcome"},
		Description: "Time the reranker took"},
	"argus.ask.questions": {Kind: "count", Unit: "question", Tags: []string{"outcome"},
		Description: "Questions answered by Ask"},
	"argus.ask.latency": {Kind: "histogram", Unit: "second", Tags: []string{"outcome"},
		Description: "Ask latency"},
	"argus.agent.rounds": {Kind: "histogram", Unit: "request", Tags: []string{"step", "outcome"},
		Description: "How often a model that works with tools was asked before it finished"},
	"argus.agent.calls": {Kind: "count", Unit: "call", Tags: []string{"step", "tool", "outcome"},
		Description: "Calls of tools by a model that works with them"},
	"argus.review.decisions": {Kind: "count", Unit: "decision", Tags: []string{"kind", "action"},
		Description: "Review decisions"},
	"argus.rules.runs": {Kind: "count", Unit: "run", Tags: []string{"outcome"},
		Description: "Runs of automations that ended or stopped to wait for a person"},
	"argus.rules.actions": {Kind: "count", Unit: "call", Tags: []string{"action", "outcome"},
		Description: "Calls automations made, by built-in action or a connected tool"},
	"argus.rules.action.latency": {Kind: "histogram", Unit: "second", Tags: []string{"action", "outcome"},
		Description: "How long the calls of automations took"},
	"argus.answertests.questions": {Kind: "count", Unit: "question", Tags: []string{"verdict"},
		Description: "Answer test questions done, by verdict"},
	"argus.livedocs.sections": {Kind: "count", Unit: "section", Tags: []string{"writer", "outcome"},
		Description: "Sections of live documents written, or kept because the model gave no new text"},
	"argus.alerts.raised": {Kind: "count", Unit: "alert", Tags: []string{"kind"},
		Description: "Change alerts raised for people"},
	"argus.relay.batches": {Kind: "count", Unit: "batch", Tags: []string{},
		Description: "Follower refreshes that wrote something"},
	"argus.relay.versions": {Kind: "count", Unit: "version", Tags: []string{},
		Description: "Version-log rows applied to the read side"},
	"argus.relay.ops": {Kind: "count", Unit: "operation", Tags: []string{},
		Description: "Search documents the relay wrote or deleted"},
	"argus.relay.batch.duration": {Kind: "histogram", Unit: "second", Tags: []string{},
		Description: "Follower refresh duration"},
	"argus.relay.lag_seconds": {Kind: "gauge", Unit: "second", Tags: []string{},
		Description: "How long the oldest change the read side has not applied has waited"},
	"argus.relay.errors": {Kind: "count", Unit: "error", Tags: []string{},
		Description: "Follower refreshes that failed"},
	"argus.worker.batch_size": {Kind: "gauge", Unit: "message", Tags: []string{},
		Description: "Jobs in the last batch a worker claimed"},
	"argus.mcp.calls": {Kind: "count", Unit: "call", Tags: []string{"tool", "operation", "outcome", "agent"},
		Description: "Tools and operations that agents called over MCP"},
	"argus.mcp.latency": {Kind: "histogram", Unit: "second", Tags: []string{"tool", "operation", "outcome", "agent"},
		Description: "How long a call of an agent took"},
	"argus.tenant.llm_cost_usd": {Kind: "count", Unit: "dollar", Tags: []string{"tenant", "payer"},
		Description: "Model spend by tenant and who pays (BYOK or platform)"},
	"argus.kb.documents": {Kind: "gauge", Unit: "document", Tags: []string{},
		Description: "Documents in the store"},
	"argus.kb.entities": {Kind: "gauge", Unit: "entity", Tags: []string{},
		Description: "Active entities"},
	"argus.kb.assertions": {Kind: "gauge", Unit: "fact", Tags: []string{"status"},
		Description: "Facts by status"},
	"argus.kb.review_open": {Kind: "gauge", Unit: "item", Tags: []string{},
		Description: "Open review items"},
	"argus.kb.changesets_proposed": {Kind: "gauge", Unit: "changeset", Tags: []string{},
		Description: "Schema change sets waiting for review"},
	"argus.kb.changesets_unreviewed": {Kind: "gauge", Unit: "changeset", Tags: []string{},
		Description: "Applied schema change sets nobody reviewed yet"},
	"argus.kb.rules": {Kind: "gauge", Unit: "rule", Tags: []string{},
		Description: "Active reviewer rules"},
	"argus.access.requests": {Kind: "count", Unit: "request", Tags: []string{"method", "code"},
		Description: "Calls about people, teams, roles and invites"},
	"argus.access.latency": {Kind: "histogram", Unit: "second", Tags: []string{"method"},
		Description: "Latency of calls about people, teams, roles and invites"},
	"argus.access.decisions": {Kind: "count", Unit: "decision", Tags: []string{"engine", "outcome"},
		Description: "Decisions about a right"},
	"argus.access.decision.latency": {Kind: "histogram", Unit: "second", Tags: []string{"engine"},
		Description: "How long a decision about a right takes"},
	"argus.access.policy_changes": {Kind: "count", Unit: "change", Tags: []string{"op", "outcome"},
		Description: "Changes of grants sent to the copy that a host keeps of them"},
	"argus.access.outbox.pending": {Kind: "gauge", Unit: "change", Tags: []string{},
		Description: "Changes of grants that wait for the copy"},
	"argus.access.outbox.oldest_age_seconds": {Kind: "gauge", Unit: "second", Tags: []string{},
		Description: "Age of the oldest change of a grant that waits for the copy"},
	"argus.rpc.requests": {Kind: "count", Unit: "request", Tags: []string{"rpc_service", "method", "code"},
		Description: "gRPC calls served by a domain"},
	"argus.rpc.latency": {Kind: "histogram", Unit: "second", Tags: []string{"rpc_service", "method", "code"},
		Description: "gRPC call latency"},
}

// Calls to other services over HTTP: each gets a span, a count and a latency. tools/gostyle refuses an http.Client that
// is not wrapped here.

// Client has every request of a client reported. peer says what is on the other side in a fixed word, such as
// model-provider. Neither the address nor what is sent is reported, since a webhook has its secret in the path.
func Client(peer string, c *http.Client) *http.Client {
	next := c.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	out := *c
	out.Transport = reported{peer: peer, next: next}
	return &out
}

// reported reports what goes through a transport.
type reported struct {
	peer string
	next http.RoundTripper
}

// callKey is the context key of what Calling names.
type callKey struct{}

// Calling names what the next request of a client asks for, in a fixed word such as _search. Its span says so.
func Calling(ctx context.Context, what string) context.Context {
	return context.WithValue(ctx, callKey{}, what)
}

// RoundTrip makes one request. Its span and its time end when the answer starts.
func (t reported) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	what, _ := r.Context().Value(callKey{}).(string)
	ctx, end := Span(r.Context(), "argus.outbound", strings.TrimSpace(t.peer+" "+what),
		map[string]string{"peer": t.peer, "method": r.Method})
	res, err := t.next.RoundTrip(r.WithContext(ctx))
	end(err)
	class := "error"
	if err == nil {
		class = strconv.Itoa(res.StatusCode/100) + "xx"
	}
	tags := map[string]string{"peer": t.peer, "status_class": class}
	Count("argus.outbound.requests", 1, tags)
	Timed(ctx, "argus.outbound.latency", start, tags)
	return res, err
}

// CloseIdleConnections closes the connections that wait, as http.Client asks its transport to.
func (t reported) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// The log as a third signal: a sink that takes log lines gets what the program writes to its log, each with the trace
// it was written in.

// Line is one line of the log.
type Line struct {
	slog.Record
	Attrs []slog.Attr // everything the line says besides its message, groups as part of the names
}

// Logger is a sink that takes the log.
type Logger interface {
	// Line keeps one line. The context is the one the line was written with, and carries its span.
	Line(ctx context.Context, l Line)
}

// Logs is a log handler that writes to next, and gives every line to the sink as well when that takes the log.
func Logs(next slog.Handler) slog.Handler { return logs{next: next} }

// logs hands lines on. What a logger adds to all of its lines is kept, since the sink gets each line whole.
type logs struct {
	next  slog.Handler
	group string
	attrs []slog.Attr
}

// Enabled asks the handler that writes.
func (h logs) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

// Handle writes a line and gives it to the sink.
func (h logs) Handle(ctx context.Context, r slog.Record) error {
	if to, ok := Current().(Logger); ok {
		attrs := slices.Clone(h.attrs)
		r.Attrs(func(a slog.Attr) bool {
			attrs = append(attrs, flat(h.group, a)...)
			return true
		})
		func() {
			defer func() { _ = recover() }()
			to.Line(ctx, Line{Record: r, Attrs: attrs})
		}()
	}
	return h.next.Handle(ctx, r)
}

// WithAttrs is a handler whose lines say more.
func (h logs) WithAttrs(more []slog.Attr) slog.Handler {
	h.next, h.attrs = h.next.WithAttrs(more), slices.Clone(h.attrs)
	for _, a := range more {
		h.attrs = append(h.attrs, flat(h.group, a)...)
	}
	return h
}

// WithGroup is a handler that puts the names of what comes after in a group.
func (h logs) WithGroup(name string) slog.Handler {
	h.next = h.next.WithGroup(name)
	if name != "" {
		h.group += name + "."
	}
	return h
}

// flat is an attribute without groups: what is in one gets its name in front.
func flat(prefix string, a slog.Attr) []slog.Attr {
	v := a.Value.Resolve()
	if v.Kind() != slog.KindGroup {
		return []slog.Attr{{Key: prefix + a.Key, Value: v}}
	}
	if a.Key != "" {
		prefix += a.Key + "."
	}
	var out []slog.Attr
	for _, in := range v.Group() {
		out = append(out, flat(prefix, in)...)
	}
	return out
}

// The work of a feature: one call gives a step its span, its count and its duration, so that a new feature is on the
// dashboards from its first day. tools/gostyle refuses a domain that reports no work.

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
		Timed(ctx, "argus.work.duration", start, tags)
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

// Linker is a sink that knows spans of before: a job belongs to the trace of the request that asked for it.
type Linker interface {
	// Continue has what comes next in the context belong to the trace of the span whose headers these are.
	Continue(ctx context.Context, h http.Header) context.Context
	// Link has the next span of the context point to that span, and stay in a trace of its own.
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

// Continue has what comes next in a context belong to the trace of a span that Mark named. It is for work that somebody
// asked for and that starts when there is room.
func Continue(ctx context.Context, mark string) context.Context {
	return marked(ctx, mark, Linker.Continue)
}

// Link has the next span of the context point to a span that Mark named. It is for work of a later time, which may
// stand for many that asked. In one trace, work that plans itself again would never end.
func Link(ctx context.Context, mark string) context.Context {
	return marked(ctx, mark, Linker.Link)
}

// marked hands a mark to the sink, when the sink knows what to do with it.
func marked(ctx context.Context, mark string,
	how func(Linker, context.Context, http.Header) context.Context) context.Context {
	l, ok := Current().(Linker)
	if !ok || mark == "" {
		return ctx
	}
	return how(l, ctx, http.Header{http.CanonicalHeaderKey(parentHeader): {mark}})
}
