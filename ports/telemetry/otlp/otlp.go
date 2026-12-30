// Package otlp is the sink of the telemetry port that speaks OTLP, the protocol of OpenTelemetry: whatever takes OTLP
// over HTTP can show what Argus does, which is a Collector or most monitoring services. It sends a trace of every
// request, job, answer, search and tool call with the SQL and the model calls in it, the argus.* metrics, and the log,
// all of it as JSON.
//
// It is one adapter among others. Nothing else in core knows OpenTelemetry, and a program that does not register this
// package does not link it.
package otlp

import (
	"bytes"
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Name is what telemetry in argus.yaml says to choose this sink.
const Name = "otlp"

// Local is where a Collector on the same machine listens.
const Local = "http://localhost:4318"

// scopeName says in the data that core reported it.
const scopeName = "github.com/gstamatakis95/argus-knowledge-base"

// schemaURL names the version of OpenTelemetry's names that the attributes follow.
const schemaURL = "https://opentelemetry.io/schemas/1.41.0"

const (
	// every is how often metrics are sent.
	every = 15 * time.Second
	// asks is how often core is asked for its gauges, which it has to count, and early is when for the first time.
	asks  = time.Minute
	early = 5 * time.Second
	// last is how long a program that stops waits for what is left to be sent.
	last = 5 * time.Second
)

// Options say who reports and where to.
type Options struct {
	Service string            // the name of the program (argus)
	Version string            // its version
	URL     string            // where OTLP over HTTP is taken, without /v1/traces (Local)
	Headers map[string]string // sent along, such as the key of a monitoring service
	SkipLog bool              // send traces and metrics only
}

// Register makes the sink available under Name.
func Register(o Options) {
	telemetry.Register(Name, func() (telemetry.Sink, error) { return Open(context.Background(), o) })
}

// Open starts a sink, which works until it is closed. Nobody has to listen yet: what cannot be sent is dropped, and the
// log says so. Each sink has an id of its own in what it sends: it counts from zero, so a receiver must not take its
// numbers for those of another process.
func Open(ctx context.Context, o Options) (telemetry.Sink, error) {
	base := strings.TrimRight(cmp.Or(o.URL, Local), "/")
	if u, err := url.Parse(base); err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("otlp: the url must start with http:// or https:// and name a host")
	}
	ctx, cut := context.WithCancel(context.WithoutCancel(ctx))
	s := &sink{instruments: newInstruments(), skipLog: o.SkipLog, out: newSender(base, o.Headers),
		cut: cut, grace: last, stop: make(chan struct{}), who: resource{Attributes: []attribute{
			text("service.name", cmp.Or(o.Service, "argus")), text("service.version", cmp.Or(o.Version, "dev")),
			text("service.instance.id", cryptorand.Text())}}}
	s.spans = newOutbox("spans", s.sendSpans, s.out.complain)
	s.lines = newOutbox("lines of the log", s.sendLines, s.out.complain)
	s.work.Go(func() { s.spans.ship(ctx, s.stop) })
	s.work.Go(func() { s.lines.ship(ctx, s.stop) })
	s.work.Go(func() { s.shipMetrics(ctx) })
	go s.poll()
	return s, nil
}

// sink sends to whoever takes OTLP. Whoever reports leaves a span or a line of the log in an outbox or adds to a
// number in memory, and three workers do the sending.
type sink struct {
	*instruments
	out     *sender
	who     resource
	skipLog bool
	spans   *outbox[spanJSON]
	lines   *outbox[lineJSON]
	work    sync.WaitGroup     // the workers
	cut     context.CancelFunc // ends whatever they still do
	grace   time.Duration      // how long Close waits for them
	stop    chan struct{}
	once    sync.Once
}

// poll asks core for its gauges until the sink closes.
func (s *sink) poll() {
	t := time.NewTimer(early)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			telemetry.PollGauges()
			t.Reset(asks)
		case <-s.stop:
			return
		}
	}
}

// shipMetrics sends the metrics from time to time, and once more when the sink closes.
func (s *sink) shipMetrics(ctx context.Context) {
	t := time.NewTicker(every)
	defer t.Stop()
	for open := true; open; {
		select {
		case <-t.C:
		case <-s.stop:
			open = false
		}
		s.process()
		if ms := s.collect(time.Now()); len(ms) > 0 {
			s.out.send(ctx, "/v1/metrics", metricsJSON{[]resourceMetrics{{Resource: s.who, SchemaURL: schemaURL,
				ScopeMetrics: []scopeMetrics{{Scope: scope{scopeName}, SchemaURL: schemaURL, Metrics: ms}}}}})
		}
	}
}

// Inject writes the span of a context into the headers of a request, which goes on with its trace.
func (s *sink) Inject(ctx context.Context, h http.Header) {
	inject(ctx, h)
}

// Close sends what is left, for a few seconds at most.
func (s *sink) Close() {
	s.once.Do(func() {
		close(s.stop)
		late := time.AfterFunc(s.grace, s.cut)
		s.work.Wait()
		late.Stop()
		s.cut()
	})
}

// The log: every line with its level, its values and the span it was written in, so that a trace leads to its lines and
// a line to its trace.

// mostText is how many letters of a value of a line are sent.
const mostText = 4000

// Line keeps one line of the log to be sent.
func (s *sink) Line(ctx context.Context, l telemetry.Line) {
	if s.skipLog {
		return
	}
	at := placeOf(ctx)
	when := l.Time
	if when.IsZero() {
		when = time.Now()
	}
	out := lineJSON{Time: nanos(when), Severity: severity(l.Level), Level: l.Level.String(),
		Body: text("", short(l.Message)).Value, TraceID: at.trace, SpanID: at.span, Flags: at.flags}
	for _, a := range l.Attrs {
		if a.Key != "" {
			out.Attributes = append(out.Attributes, valued(a))
		}
	}
	s.lines.put(out)
}

// severity is the number OpenTelemetry has for a level: 5 for debug, 9 for info, 13 for a warning, 17 for an error.
func severity(l slog.Level) int { return min(max(int(l)+9, 1), 24) }

// valued is a value of a line as an attribute of its kind.
func valued(a slog.Attr) attribute {
	switch v := a.Value; v.Kind() {
	case slog.KindInt64:
		return number(a.Key, int(v.Int64()))
	case slog.KindFloat64:
		return decimal(a.Key, v.Float64())
	case slog.KindBool:
		return attribute{a.Key, value{Bool: new(v.Bool())}}
	default:
		return text(a.Key, short(v.String()))
	}
}

// short cuts a long text.
func short(s string) string {
	r := []rune(s)
	return string(r[:min(len(r), mostText)])
}

// sendLines sends one batch.
func (s *sink) sendLines(ctx context.Context, some []lineJSON) {
	s.out.send(ctx, "/v1/logs", logsJSON{[]resourceLogs{{Resource: s.who, SchemaURL: schemaURL,
		ScopeLogs: []scopeLogs{{Scope: scope{scopeName}, SchemaURL: schemaURL, Lines: some}}}}})
}

// Metrics: every one of the catalogue under its own name, and the two of OpenTelemetry for model calls, which
// dashboards made for generative AI look for. All of them are summed up here from the start of the program, so a
// receiver that was away for a while misses nothing but the steps in between.

// seconds are the steps in which durations are counted, from a quick query to a run of half an hour.
var seconds = []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120,
	300, 600, 1800}

// items are the steps in which anything else is counted.
var items = []float64{0, 1, 2, 5, 10, 20, 50, 100, 200, 500, 1000}

// tokens are the steps that OpenTelemetry advises for the tokens of a call.
var tokens = []float64{1, 4, 16, 64, 256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304, 16777216, 67108864}

// units are the units of the catalogue that UCUM, the standard for them, has a name for.
var units = map[string]string{"second": "s", "byte": "By"}

// mostSeries is how many combinations of tags one metric keeps apart. Everything after them is counted together, under
// the name that OpenTelemetry has for that.
const mostSeries = 2000

// series are the numbers of one metric for one combination of tags. A histogram has all of them, a count and a gauge
// only the sum.
type series struct {
	tags     []attribute
	since    time.Time
	sum      float64
	n        uint64
	min, max float64
	buckets  []uint64
	examples map[int]exampleJSON // by bucket, the last value of each that has a trace, until it is sent
	sent     bool                // a receiver saw it before
}

// metric is one metric with all its series.
type metric struct {
	about metricJSON // its name, unit and description
	kind  string     // count, total (a count that is known as a whole), gauge or histogram
	steps []float64  // the upper bounds of the buckets of a histogram

	mu     sync.Mutex
	series map[string]*series
}

// record takes one value, and for a histogram the span it was measured in. What is no number, and a count that would go
// down, is left out.
func (m *metric) record(v float64, tags []attribute, in place) {
	if math.IsNaN(v) || math.IsInf(v, 0) || m.kind == "count" && v < 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.seriesOf(tags)
	switch m.kind {
	case "count":
		s.sum += v
	case "gauge", "total":
		s.sum = v
	default:
		if s.n == 0 {
			s.min, s.max, s.buckets, s.examples = v, v, make([]uint64, len(m.steps)+1), map[int]exampleJSON{}
		}
		at, _ := slices.BinarySearch(m.steps, v)
		s.buckets[at]++
		if in.flags&flagSampled != 0 {
			s.examples[at] = exampleJSON{Time: nanos(time.Now()), Value: v, TraceID: in.trace, SpanID: in.span}
		}
		s.n++
		s.sum, s.min, s.max = s.sum+v, min(s.min, v), max(s.max, v)
	}
}

// seriesOf finds the series of some tags or starts it. The caller holds the lock.
func (m *metric) seriesOf(tags []attribute) *series {
	var key strings.Builder
	for _, t := range tags {
		key.WriteString(t.Key + "\x00" + *t.Value.String + "\x00")
	}
	if s := m.series[key.String()]; s != nil {
		return s
	}
	k := key.String()
	if len(m.series) >= mostSeries-1 {
		k, tags = "\x00", []attribute{{"otel.metric.overflow", value{Bool: new(true)}}}
		if s := m.series[k]; s != nil {
			return s
		}
	}
	s := &series{tags: tags, since: time.Now()}
	m.series[k] = s
	return s
}

// json is the metric as it stands now, and false when nobody reported it yet. A series that is new starts with a point
// that says zero: a receiver that works out how much a number grew would miss its first value without it.
func (m *metric) json(now time.Time) (metricJSON, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.about
	sent := len(m.series) > 0
	var points []pointJSON
	var hist []bucketsJSON
	for _, s := range m.series {
		start := nanos(s.since)
		news := !s.sent && m.kind != "gauge"
		s.sent = true
		if m.kind != "histogram" {
			if news {
				points = append(points, pointJSON{Attributes: s.tags, Start: start, Time: start})
			}
			points = append(points, pointJSON{Attributes: s.tags, Start: start, Time: nanos(now),
				Value: s.sum})
			continue
		}
		counts := make([]string, len(s.buckets))
		for i, n := range s.buckets {
			counts[i] = strconv.FormatUint(n, 10)
		}
		if news {
			hist = append(hist, bucketsJSON{Attributes: s.tags, Start: start, Time: start, Bounds: m.steps,
				Counts: slices.Repeat([]string{"0"}, len(s.buckets))})
		}
		hist = append(hist, bucketsJSON{Attributes: s.tags, Start: start, Time: nanos(now), Count: s.n,
			Sum: s.sum, Min: s.min, Max: s.max, Counts: counts, Bounds: m.steps,
			Examples: slices.Collect(maps.Values(s.examples))})
		clear(s.examples)
	}
	switch m.kind {
	case "count", "total":
		out.Sum = &sumJSON{Points: points, Temporality: cumulative, Monotonic: true}
	case "gauge":
		out.Gauge = &gaugeJSON{Points: points}
	default:
		out.Histogram = &histogramJSON{Points: hist, Temporality: cumulative}
	}
	return out, sent
}

// instruments are the metrics of the sink.
type instruments struct {
	byName           map[string]*metric
	usage, durations *metric
	own              []*metric // of the process itself
}

// newInstruments opens every metric of the catalogue, a host's own among them when it added those before.
func newInstruments() *instruments {
	in := &instruments{byName: map[string]*metric{},
		usage: newMetric("gen_ai.client.token.usage", "{token}", "Tokens of a model call", "histogram", tokens),
		durations: newMetric("gen_ai.client.operation.duration", "s", "Duration of a model call", "histogram",
			seconds)}
	for name, d := range telemetry.Metrics {
		unit, steps := cmp.Or(units[d.Unit], "{"+d.Unit+"}"), items
		if unit == "s" {
			steps = seconds
		}
		in.byName[name] = newMetric(name, unit, d.Description, d.Kind, steps)
	}
	for _, p := range processMetrics {
		in.own = append(in.own, newMetric(p.name, p.unit, p.about, p.kind, nil))
	}
	return in
}

// newMetric opens one metric.
func newMetric(name, unit, description, kind string, steps []float64) *metric {
	return &metric{about: metricJSON{Name: name, Unit: unit, Description: description}, kind: kind, steps: steps,
		series: map[string]*series{}}
}

// Metric records one value. A metric that came into the catalogue after the start is left out.
func (in *instruments) Metric(ctx context.Context, name, _ string, v float64, tags map[string]string) {
	if m, ok := in.byName[name]; ok {
		m.record(v, attributes("", tags), placeOf(ctx))
	}
}

// called records the two metrics of a model call.
func (in *instruments) called(c telemetry.LLMCall, call []attribute, at place) {
	in.durations.record(c.LatencyS, call, at)
	for kind, n := range map[string]int{"input": allInput(c), "output": c.OutputTokens} {
		if n > 0 {
			in.usage.record(float64(n), append(slices.Clone(call), text("gen_ai.token.type", kind)), at)
		}
	}
}

// collect are the metrics that somebody reported, as they stand now.
func (in *instruments) collect(now time.Time) []metricJSON {
	var out []metricJSON
	for _, m := range in.byName {
		if j, ok := m.json(now); ok {
			out = append(out, j)
		}
	}
	for _, m := range append([]*metric{in.usage, in.durations}, in.own...) {
		if j, ok := m.json(now); ok {
			out = append(out, j)
		}
	}
	return out
}

// An outbox: what waits to be sent in batches. Whoever puts something in never waits.

const (
	waiting = 2048            // how many wait to be sent. While there is no room, those that come are dropped
	batch   = 512             // the most of a request
	soon    = 5 * time.Second // how long one waits for others
)

// outbox holds things of one sort until its worker sends them.
type outbox[T any] struct {
	what     string // for the log
	send     func(ctx context.Context, some []T)
	complain func(err error)
	ch       chan T
	lost     atomic.Int64 // how many found no room
}

// newOutbox makes an outbox that sends what it is given with send, and says with complain when something was dropped.
func newOutbox[T any](what string, send func(context.Context, []T), complain func(error)) *outbox[T] {
	return &outbox[T]{what: what, send: send, complain: complain, ch: make(chan T, waiting)}
}

// put leaves something to be sent, or drops it when too much waits already.
func (o *outbox[T]) put(v T) {
	select {
	case o.ch <- v:
	default:
		o.lost.Add(1)
	}
}

// ship sends in batches until stop closes, and then what is left.
func (o *outbox[T]) ship(ctx context.Context, stop <-chan struct{}) {
	t := time.NewTicker(soon)
	defer t.Stop()
	var ready []T
	for {
		select {
		case v := <-o.ch:
			if ready = append(ready, v); len(ready) < batch {
				continue
			}
		case <-t.C:
		case <-stop:
			o.rest(ctx, ready)
			return
		}
		o.batch(ctx, ready)
		ready = nil
	}
}

// rest sends what is ready and what still waits.
func (o *outbox[T]) rest(ctx context.Context, ready []T) {
	for n := len(o.ch); n > 0; n-- {
		ready = append(ready, <-o.ch)
	}
	for some := range slices.Chunk(ready, batch) {
		o.batch(ctx, some)
	}
}

// batch sends one batch, and says how many were dropped since the last one.
func (o *outbox[T]) batch(ctx context.Context, some []T) {
	if n := o.lost.Swap(0); n > 0 {
		o.complain(fmt.Errorf("%d %s were dropped, since too many waited", n, o.what))
	}
	if len(some) > 0 {
		o.send(ctx, some)
	}
}

// Where a span stands: its trace and its own id, kept in the context and carried to other programs in the headers
// traceparent and tracestate of W3C Trace Context.

// place is a span in a trace. The ids are hex, as they are sent, and empty when there is no trace.
type place struct {
	trace, span string
	flags       int
	state       string // the tracestate of the caller, as it came
	remote      bool   // another program opened it
}

type placeKey struct{}

// placeOf is the span of a context.
func placeOf(ctx context.Context) place {
	p, _ := ctx.Value(placeKey{}).(place)
	return p
}

// child is the place of a new span below this one, or the first of a new trace.
func (p place) child() place {
	p.span, p.remote = fmt.Sprintf("%016x", cmp.Or(rand.Uint64(), 1)), false
	if p.trace == "" {
		p.trace, p.flags = fmt.Sprintf("%016x%016x", rand.Uint64(), cmp.Or(rand.Uint64(), 1)), flagSampled
	}
	return p
}

// parentRe is a traceparent: version, trace, span and flags. Later versions may say more after them.
var parentRe = regexp.MustCompile(`^([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})(-.*)?$`)

// stateRe is a tracestate as far as it matters here: what can stand in a header, and no more than one has to pass on.
var stateRe = regexp.MustCompile(`^[ -~]{1,512}$`)

// extract reads the span of the caller from the headers of a request. One that is not well formed is left out.
func extract(ctx context.Context, h http.Header) context.Context {
	m := parentRe.FindStringSubmatch(h.Get("traceparent"))
	if m == nil || m[1] == "ff" || m[1] == "00" && m[5] != "" || strings.Trim(m[2], "0") == "" ||
		strings.Trim(m[3], "0") == "" {
		return ctx
	}
	flags, _ := strconv.ParseUint(m[4], 16, 8)
	p := place{trace: m[2], span: m[3], flags: int(flags) & flagsPassed, remote: true}
	if state := strings.Join(h.Values("tracestate"), ","); stateRe.MatchString(state) {
		p.state = state
	}
	return context.WithValue(ctx, placeKey{}, p)
}

// inject writes the span of a context into headers.
func inject(ctx context.Context, h http.Header) {
	p := placeOf(ctx)
	if p.trace == "" {
		return
	}
	h.Set("traceparent", fmt.Sprintf("00-%s-%s-%02x", p.trace, p.span, p.flags))
	if p.state != "" {
		h.Set("tracestate", p.state)
	}
}

// The process itself: its memory, goroutines and CPU time, under the names OpenTelemetry has for programs in Go.

// processMetrics are the metrics of the process, in the order that process fills them in.
var processMetrics = []struct{ name, unit, kind, about string }{
	{"go.goroutine.count", "{goroutine}", "gauge", "Goroutines that live"},
	{"go.memory.used", "By", "gauge", "Memory that the Go runtime uses"},
	{"go.memory.allocated", "By", "total", "Memory allocated on the heap since the start"},
	{"go.memory.gc.cycles", "{gc_cycle}", "total", "Garbage collections since the start"},
	{"process.cpu.time", "s", "total", "CPU time the process used since the start"},
}

// The names Go has for them.
const (
	goroutines = "/sched/goroutines:goroutines"
	allMemory  = "/memory/classes/total:bytes"
	freed      = "/memory/classes/heap/released:bytes"
	allocated  = "/gc/heap/allocs:bytes"
	cycles     = "/gc/cycles/total:gc-cycles"
)

// process reads the metrics of the process. Reading them costs microseconds and stops nothing.
func (in *instruments) process() {
	read := []metrics.Sample{{Name: goroutines}, {Name: allMemory}, {Name: freed}, {Name: allocated}, {Name: cycles}}
	metrics.Read(read)
	v := make([]float64, len(read))
	for i, s := range read {
		if s.Value.Kind() == metrics.KindUint64 {
			v[i] = float64(s.Value.Uint64())
		}
	}
	for i, now := range []float64{v[0], v[1] - v[2], v[3], v[4], cpuSeconds()} {
		in.own[i].record(now, nil, place{})
	}
}

// Sending: one request at a time for traces and one for metrics, again after a pause when the receiver is busy or the
// connection broke, and given up after half a minute.

const (
	oneTry    = 10 * time.Second // how long a request may take
	allTries  = 30 * time.Second // how long a batch is tried
	firstWait = 5 * time.Second  // the pause before the second try, which doubles after that
	mostRead  = 64 << 10         // how much of an answer is read
)

// busy are the answers after which the same request may work.
var busy = []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable,
	http.StatusGatewayTimeout}

// sender posts to one receiver.
type sender struct {
	client  *http.Client
	base    string
	headers map[string]string
	wait    time.Duration // the first pause
	quiet   atomic.Int64  // until when the log is told nothing
}

// newSender sends to a base URL. It follows no redirect, which could take the headers with their key to another host.
func newSender(base string, headers map[string]string) *sender {
	return &sender{base: base, headers: headers, wait: firstWait, client: &http.Client{Timeout: oneTry,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// send posts a body as JSON, and says in the log when that did not work.
func (s *sender) send(ctx context.Context, path string, body any) {
	raw, err := json.Marshal(body)
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, allTries)
		defer cancel()
		err = s.try(ctx, path, raw)
	}
	if err != nil {
		s.complain(err)
	}
}

// try posts until the receiver takes it, refuses it, or the time is up.
func (s *sender) try(ctx context.Context, path string, raw []byte) error {
	for wait := s.wait; ; wait *= 2 {
		again, asked, err := s.post(ctx, path, raw)
		if err == nil || !again || !pause(ctx, max(asked, wait/2+rand.N(wait))) {
			return err
		}
	}
}

// pause waits, and tells whether there is time for another try after it.
func pause(ctx context.Context, d time.Duration) bool {
	if until, ok := ctx.Deadline(); ok && time.Until(until) < d {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// post makes one request. When it fails, again tells whether another one may work, and asked how long the receiver
// wants to be left alone.
func (s *sender) post(ctx context.Context, path string, raw []byte) (again bool, asked time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+path, bytes.NewReader(raw))
	if err != nil {
		return false, 0, err
	}
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return broken(err), 0, err
	}
	defer func() { _ = res.Body.Close() }()
	said, _ := io.ReadAll(io.LimitReader(res.Body, mostRead))
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return false, 0, refused(said)
	}
	return slices.Contains(busy, res.StatusCode), retryAfter(res.Header.Get("Retry-After")),
		fmt.Errorf("%s answered %s: %s", path, res.Status, said[:min(len(said), 300)])
}

// broken tells whether a request failed for want of a connection, as it does while a receiver starts again. A
// certificate that is not trusted stays so, and is no such error.
func broken(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if late, ok := errors.AsType[net.Error](err); ok && late.Timeout() {
		return true
	}
	op, ok := errors.AsType[*net.OpError](err)
	return ok && slices.Contains([]string{"dial", "read", "write"}, op.Op)
}

// retryAfter reads how long a receiver asks to wait, in seconds or until a moment.
func retryAfter(v string) time.Duration {
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(min(n, 3600)) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}

// refused is what a receiver says of the part of a batch that it did not take, nil when it took all of it.
func refused(said []byte) error {
	var answer struct {
		PartialSuccess struct {
			Spans   json.RawMessage `json:"rejectedSpans"`
			Points  json.RawMessage `json:"rejectedDataPoints"`
			Message string          `json:"errorMessage"`
		} `json:"partialSuccess"`
	}
	if json.Unmarshal(said, &answer) != nil {
		return nil
	}
	p := answer.PartialSuccess
	n := strings.Trim(cmp.Or(string(p.Spans), string(p.Points), "0"), `"`)
	if n == "0" && p.Message == "" {
		return nil
	}
	return fmt.Errorf("the receiver left out %s: %s", n, p.Message)
}

// complain logs an error, at most once a minute: while nobody listens, every batch fails.
func (s *sender) complain(err error) {
	now, next := time.Now(), s.quiet.Load()
	if now.UnixNano() < next || !s.quiet.CompareAndSwap(next, now.Add(time.Minute).UnixNano()) {
		return
	}
	slog.Warn("telemetry was not sent", "err", err)
}

// Traces: requests, the work core reports, SQL, and model calls under the names OpenTelemetry has for generative AI.
// Those names are still marked as in development there, so they are used in this file and in otlp.go only.

// sqlSpan is what core calls the span of a statement.
const sqlSpan = "postgres.query"

// What core calls the span of a call to another service, and the one of a job.
const (
	outSpan = "argus.outbound"
	jobSpan = "argus.job"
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
	if to, ok := ctx.Value(linkKey{}).(place); ok {
		sp.json.Links = []linkJSON{{TraceID: to.trace, SpanID: to.span, Flags: to.flags | flagKnowsRemote |
			flagRemoteParent}}
		ctx = context.WithValue(ctx, linkKey{}, nil)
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

// end hands a span over to be sent.
func (sp *span) end(at time.Time) {
	sp.once.Do(func() {
		if sp.at.flags&flagSampled == 0 {
			return
		}
		sp.json.End = nanos(at)
		sp.s.spans.put(sp.json)
	})
}

// sendSpans sends one batch.
func (s *sink) sendSpans(ctx context.Context, some []spanJSON) {
	s.out.send(ctx, "/v1/traces", tracesJSON{[]resourceSpans{{Resource: s.who, SchemaURL: schemaURL,
		ScopeSpans: []scopeSpans{{Scope: scope{scopeName}, SchemaURL: schemaURL, Spans: some}}}}})
}

// linkKey is the context key of the span that the next one points to.
type linkKey struct{}

// Link has the next span of the context point to another one, which is over by then.
func (s *sink) Link(ctx context.Context, h http.Header) context.Context {
	to := placeOf(extract(context.Background(), h))
	if to.trace == "" {
		return ctx
	}
	return context.WithValue(ctx, linkKey{}, to)
}

// Continue has what comes next in the context belong to the trace of another span.
func (s *sink) Continue(ctx context.Context, h http.Header) context.Context { return extract(ctx, h) }

// requestName names the span of a request: a call as Protobuf names it, such as argus.ask.v1.AskService/Ask, and any
// other with its method, such as GET /healthz.
func requestName(method, route string) string {
	call := strings.TrimPrefix(route, "/")
	if service, _, ok := strings.Cut(call, "/"); ok && strings.Contains(service, ".") {
		return call
	}
	return method + " " + route
}

// Request opens the span of a request, in the trace that the caller sent along. It is named by the route that
// answered, never by the path.
func (s *sink) Request(r *http.Request) (context.Context, func(method, route string, code int)) {
	ctx, sp := s.begin(extract(r.Context(), r.Header), "HTTP", kindServer)
	return ctx, func(method, route string, code int) {
		sp.json.Name = requestName(method, route)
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
		name = statement(res, tags["schema"])
	} else if res != "" {
		name += " " + res
	}
	switch {
	case strings.HasPrefix(name, outSpan):
		kind = kindClient
	case strings.HasPrefix(name, jobSpan):
		kind = kindConsumer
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

// statement names the span of SQL by what it does and in which schema, such as SELECT knowledge.
func statement(sql, schema string) string {
	words := append(strings.Fields(sql), "SQL")
	return strings.TrimSpace(strings.ToUpper(words[0]) + " " + schema)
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
	s.called(c, call, sp.at)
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

// What OTLP looks like as JSON: ids are hex, 64 bit numbers and times are strings, and enumerations are numbers. See
// https://opentelemetry.io/docs/specs/otlp/#json-protobuf-encoding.

// The numbers that OTLP has for kinds of spans, for a span that failed, and for sums that count from the start.
const (
	kindInternal = 1
	kindServer   = 2
	kindClient   = 3
	kindConsumer = 5
	statusError  = 2
	cumulative   = 2
)

// The bits of the flags of a span.
const (
	flagSampled      = 1
	flagsPassed      = 3      // sampled, and that the id of the trace is random: what a caller says of its trace
	flagKnowsRemote  = 1 << 8 // the next bit says something
	flagRemoteParent = 1 << 9
)

// attribute is a name with a value.
type attribute struct {
	Key   string `json:"key"`
	Value value  `json:"value"`
}

// value has one of its fields.
type value struct {
	String *string  `json:"stringValue,omitempty"`
	Int    *int64   `json:"intValue,omitempty,string"`
	Double *float64 `json:"doubleValue,omitempty"`
	Bool   *bool    `json:"boolValue,omitempty"`
}

// text is an attribute that holds words.
func text(key, v string) attribute { return attribute{key, value{String: &v}} }

// number is an attribute that holds a whole number.
func number(key string, v int) attribute { return attribute{key, value{Int: new(int64(v))}} }

// decimal is an attribute that holds a number.
func decimal(key string, v float64) attribute { return attribute{key, value{Double: &v}} }

// attributes turns tags into attributes whose names start with prefix, in the order of their names.
func attributes(prefix string, tags map[string]string) []attribute {
	out := make([]attribute, 0, len(tags))
	for k, v := range tags {
		out = append(out, text(prefix+k, v))
	}
	slices.SortFunc(out, func(a, b attribute) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// nanos is a moment in nanoseconds since 1970.
func nanos(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }

// resource is who reports.
type resource struct {
	Attributes []attribute `json:"attributes"`
}

// scope is the library that reports.
type scope struct {
	Name string `json:"name"`
}

// tracesJSON is the body of a request to /v1/traces.
type tracesJSON struct {
	ResourceSpans []resourceSpans `json:"resourceSpans"`
}

type resourceSpans struct {
	Resource   resource     `json:"resource"`
	ScopeSpans []scopeSpans `json:"scopeSpans"`
	SchemaURL  string       `json:"schemaUrl"`
}

type scopeSpans struct {
	Scope     scope      `json:"scope"`
	Spans     []spanJSON `json:"spans"`
	SchemaURL string     `json:"schemaUrl"`
}

type spanJSON struct {
	TraceID    string      `json:"traceId"`
	SpanID     string      `json:"spanId"`
	TraceState string      `json:"traceState,omitempty"`
	Parent     string      `json:"parentSpanId,omitempty"`
	Flags      int         `json:"flags"`
	Name       string      `json:"name"`
	Kind       int         `json:"kind"`
	Start      string      `json:"startTimeUnixNano"`
	End        string      `json:"endTimeUnixNano"`
	Attributes []attribute `json:"attributes,omitempty"`
	Events     []eventJSON `json:"events,omitempty"`
	Links      []linkJSON  `json:"links,omitempty"`
	Status     statusJSON  `json:"status"`
}

type linkJSON struct {
	TraceID string `json:"traceId"`
	SpanID  string `json:"spanId"`
	Flags   int    `json:"flags"`
}

type eventJSON struct {
	Time       string      `json:"timeUnixNano"`
	Name       string      `json:"name"`
	Attributes []attribute `json:"attributes"`
}

type statusJSON struct {
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// logsJSON is the body of a request to /v1/logs.
type logsJSON struct {
	ResourceLogs []resourceLogs `json:"resourceLogs"`
}

type resourceLogs struct {
	Resource  resource    `json:"resource"`
	ScopeLogs []scopeLogs `json:"scopeLogs"`
	SchemaURL string      `json:"schemaUrl"`
}

type scopeLogs struct {
	Scope     scope      `json:"scope"`
	Lines     []lineJSON `json:"logRecords"`
	SchemaURL string     `json:"schemaUrl"`
}

type lineJSON struct {
	Time       string      `json:"timeUnixNano"`
	Severity   int         `json:"severityNumber"`
	Level      string      `json:"severityText"`
	Body       value       `json:"body"`
	Attributes []attribute `json:"attributes,omitempty"`
	TraceID    string      `json:"traceId,omitempty"`
	SpanID     string      `json:"spanId,omitempty"`
	Flags      int         `json:"flags,omitempty"`
}

// metricsJSON is the body of a request to /v1/metrics.
type metricsJSON struct {
	ResourceMetrics []resourceMetrics `json:"resourceMetrics"`
}

type resourceMetrics struct {
	Resource     resource       `json:"resource"`
	ScopeMetrics []scopeMetrics `json:"scopeMetrics"`
	SchemaURL    string         `json:"schemaUrl"`
}

type scopeMetrics struct {
	Scope     scope        `json:"scope"`
	Metrics   []metricJSON `json:"metrics"`
	SchemaURL string       `json:"schemaUrl"`
}

// metricJSON is a metric with one of the three kinds of points.
type metricJSON struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Unit        string         `json:"unit"`
	Sum         *sumJSON       `json:"sum,omitempty"`
	Gauge       *gaugeJSON     `json:"gauge,omitempty"`
	Histogram   *histogramJSON `json:"histogram,omitempty"`
}

type sumJSON struct {
	Points      []pointJSON `json:"dataPoints"`
	Temporality int         `json:"aggregationTemporality"`
	Monotonic   bool        `json:"isMonotonic"`
}

type gaugeJSON struct {
	Points []pointJSON `json:"dataPoints"`
}

type pointJSON struct {
	Attributes []attribute `json:"attributes"`
	Start      string      `json:"startTimeUnixNano"`
	Time       string      `json:"timeUnixNano"`
	Value      float64     `json:"asDouble"`
}

type histogramJSON struct {
	Points      []bucketsJSON `json:"dataPoints"`
	Temporality int           `json:"aggregationTemporality"`
}

type bucketsJSON struct {
	Attributes []attribute   `json:"attributes"`
	Start      string        `json:"startTimeUnixNano"`
	Time       string        `json:"timeUnixNano"`
	Count      uint64        `json:"count,string"`
	Sum        float64       `json:"sum"`
	Min        float64       `json:"min"`
	Max        float64       `json:"max"`
	Counts     []string      `json:"bucketCounts"`
	Bounds     []float64     `json:"explicitBounds"`
	Examples   []exampleJSON `json:"exemplars,omitempty"`
}

// exampleJSON is a value with the span it was measured in, which OpenTelemetry calls an exemplar.
type exampleJSON struct {
	Time    string  `json:"timeUnixNano"`
	Value   float64 `json:"asDouble"`
	TraceID string  `json:"traceId"`
	SpanID  string  `json:"spanId"`
}
