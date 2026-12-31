// Tests of the log, the links between traces, and the metrics of the process.

package otlp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// opened starts a sink that sends to a collector and has core use it.
func opened(t *testing.T) *collector {
	t.Helper()
	c, url := newCollector(t)
	s, err := Open(t.Context(), Options{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	telemetry.Use(s)
	t.Cleanup(func() { telemetry.Use(telemetry.Null{}) })
	return c
}

// TestTheLogKnowsItsTrace writes a line inside a span and one outside.
func TestTheLogKnowsItsTrace(t *testing.T) {
	c := opened(t)
	log := slog.New(telemetry.Logs(slog.NewTextHandler(new(bytes.Buffer), nil))).With("app", "argus")
	ctx, end := telemetry.Span(t.Context(), "argus.ask", "", nil)
	log.WithGroup("job").ErrorContext(ctx, "it failed", "id", 7, slog.Group("by", "name", "me"))
	log.Info("outside")
	end(nil)
	telemetry.Current().Close()
	if len(c.lines) != 2 {
		t.Fatalf("%d lines arrived", len(c.lines))
	}
	in, out := c.lines[0], c.lines[1]
	if in.TraceID != c.spans["argus.ask"].TraceID || in.SpanID != c.spans["argus.ask"].SpanID || out.TraceID != "" {
		t.Errorf("the lines are of the traces %q and %q", in.TraceID, out.TraceID)
	}
	says := values(in.Attributes)
	if in.Severity != 17 || in.Level != "ERROR" || *in.Body.String != "it failed" || says["app"] != "argus" ||
		says["job.id"] != "7" || says["job.by.name"] != "me" {
		t.Errorf("the line is %+v with %v", in, says)
	}
}

// TestAJobPointsToItsRequest marks a span, goes on with its trace, and links another trace to it.
func TestAJobPointsToItsRequest(t *testing.T) {
	c := opened(t)
	ctx, asked := telemetry.Span(t.Context(), "argus.asked", "", nil)
	mark := telemetry.Mark(ctx)
	asked(nil)
	_, went := telemetry.Span(telemetry.Continue(t.Context(), mark), "argus.job", "store", nil)
	went(nil)
	ctx, ran := telemetry.Span(telemetry.Link(t.Context(), mark), "argus.job", "read", nil)
	_, inner := telemetry.Work(ctx, "ingest", "store")
	inner(nil)
	ran(nil)
	telemetry.Current().Close()
	from, job, in := c.spans["argus.asked"], c.spans["argus.job read"], c.spans["argus.ingest store"]
	if len(job.Links) != 1 || job.Links[0].TraceID != from.TraceID || job.Links[0].SpanID != from.SpanID ||
		job.TraceID == from.TraceID || job.Kind != kindConsumer {
		t.Errorf("the job points to %+v", job.Links)
	}
	if on := c.spans["argus.job store"]; on.TraceID != from.TraceID || on.Parent != from.SpanID || on.Links != nil {
		t.Errorf("the job that goes on is %+v", on)
	}
	if len(in.Links) != 0 || in.TraceID != job.TraceID {
		t.Errorf("the work in the job is %+v", in)
	}
	if telemetry.Mark(t.Context()) != "" || telemetry.Link(t.Context(), "nonsense") != t.Context() {
		t.Error("a context without a span has a mark, or a mark that is none makes a link")
	}
}

// TestTheProcess finds the metrics of the process among what is sent.
func TestTheProcess(t *testing.T) {
	c := opened(t)
	telemetry.Current().Close()
	for _, name := range []string{"go.goroutine.count", "go.memory.used"} {
		if m := c.metrics[name]; m.Gauge == nil || m.Gauge.Points[0].Value <= 0 {
			t.Errorf("%s is %+v", name, m)
		}
	}
	if m := c.metrics["process.cpu.time"]; m.Sum == nil || !m.Sum.Monotonic {
		t.Errorf("the CPU time is %+v", m)
	}
}

// TestCallsToOthers sends a request through a client that is reported.
func TestCallsToOthers(t *testing.T) {
	c := opened(t)
	req, _ := http.NewRequestWithContext(telemetry.Calling(t.Context(), "send"), http.MethodPost,
		"http://hook.example/secret", http.NoBody)
	res, err := telemetry.Client("webhook", &http.Client{Transport: refusing{}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	telemetry.Current().Close()
	if s := c.spans["argus.outbound webhook send"]; s.Kind != kindClient || len(s.Attributes) != 2 {
		t.Errorf("the span is %+v", s)
	}
	points := c.metrics["argus.outbound.requests"].Sum.Points
	if got := values(points[1].Attributes); got["peer"] != "webhook" || got["status_class"] != "5xx" {
		t.Errorf("the count is of %v", got)
	}
}

// refusing answers every request with 503.
type refusing struct{}

// RoundTrip refuses a request.
func (refusing) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
}

// Tests of the OTLP sink against a server that takes what a Collector would, and no JSON that breaks the rules of OTLP.

// collector keeps what it is sent, and what is wrong with it.
type collector struct {
	mu      sync.Mutex
	spans   map[string]spanJSON
	metrics map[string]metricJSON
	lines   []lineJSON
	keys    []string
	who     map[string]string
	wrong   []string
}

// newCollector starts a collector and returns its address.
func newCollector(t *testing.T) (*collector, string) {
	t.Helper()
	c := &collector{spans: map[string]spanJSON{}, metrics: map[string]metricJSON{}}
	srv := httptest.NewServer(c)
	t.Cleanup(func() {
		srv.Close()
		if len(c.wrong) > 0 {
			t.Errorf("not OTLP: %v", c.wrong)
		}
	})
	return c, srv.URL + "/in"
}

// ServeHTTP takes one request of the sink.
func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	c.keys = append(c.keys, r.Header.Get("X-Key"))
	var any map[string]any
	if json.Unmarshal(raw, &any) != nil || r.Header.Get("Content-Type") != "application/json" {
		c.wrong = append(c.wrong, "no JSON")
	}
	c.check("", any)
	switch r.URL.Path {
	case "/in/v1/traces":
		var body tracesJSON
		_ = json.Unmarshal(raw, &body)
		c.who = values(body.ResourceSpans[0].Resource.Attributes)
		for _, s := range body.ResourceSpans[0].ScopeSpans[0].Spans {
			c.spans[s.Name] = s
		}
	case "/in/v1/metrics":
		var body metricsJSON
		_ = json.Unmarshal(raw, &body)
		for _, m := range body.ResourceMetrics[0].ScopeMetrics[0].Metrics {
			c.metrics[m.Name] = m
		}
	case "/in/v1/logs":
		var body logsJSON
		_ = json.Unmarshal(raw, &body)
		c.lines = append(c.lines, body.ResourceLogs[0].ScopeLogs[0].Lines...)
	default:
		c.wrong = append(c.wrong, r.URL.Path)
	}
	_, _ = io.WriteString(w, `{"partialSuccess":{}}`)
}

// written is how the fields of OTLP whose JSON differs from what one would guess have to look.
var written = map[string]*regexp.Regexp{
	"traceId":                regexp.MustCompile(`^"[0-9a-f]{32}"$`),
	"spanId":                 regexp.MustCompile(`^"[0-9a-f]{16}"$`),
	"parentSpanId":           regexp.MustCompile(`^"[0-9a-f]{16}"$`),
	"startTimeUnixNano":      regexp.MustCompile(`^"[1-9][0-9]{18}"$`),
	"endTimeUnixNano":        regexp.MustCompile(`^"[1-9][0-9]{18}"$`),
	"timeUnixNano":           regexp.MustCompile(`^"[1-9][0-9]{18}"$`),
	"intValue":               regexp.MustCompile(`^"-?[0-9]+"$`),
	"count":                  regexp.MustCompile(`^"[0-9]+"$`),
	"bucketCounts":           regexp.MustCompile(`^\["[0-9]+"(,"[0-9]+")*\]$`),
	"kind":                   regexp.MustCompile(`^[1-5]$`),
	"code":                   regexp.MustCompile(`^[0-2]$`),
	"flags":                  regexp.MustCompile(`^[0-9]+$`),
	"aggregationTemporality": regexp.MustCompile(`^2$`),
}

// check looks at every field of a body.
func (c *collector) check(name string, v any) {
	if re := written[name]; re != nil {
		if b, _ := json.Marshal(v); !re.Match(b) {
			c.wrong = append(c.wrong, fmt.Sprintf("%s: %s", name, b))
		}
	}
	switch x := v.(type) {
	case map[string]any:
		for k, y := range x {
			c.check(k, y)
		}
	case []any:
		for _, y := range x {
			c.check("", y)
		}
	}
}

// values are attributes by name.
func values(list []attribute) map[string]string {
	out := map[string]string{}
	for _, a := range list {
		switch v := a.Value; {
		case v.String != nil:
			out[a.Key] = *v.String
		case v.Int != nil:
			out[a.Key] = fmt.Sprint(*v.Int)
		case v.Double != nil:
			out[a.Key] = fmt.Sprint(*v.Double)
		}
	}
	return out
}

// report does what core does while it answers a question, with telemetry going to url, and closes the sink.
func report(t *testing.T, url string) {
	t.Helper()
	Register(Options{Version: "1.2.3", URL: url, Headers: map[string]string{"X-Key": "k"}})
	if err := telemetry.Configure(Name); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Use(telemetry.Null{})
	r := httptest.NewRequest(http.MethodPost, "/ask/secret", nil)
	r.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	ctx, end := telemetry.Request(r)
	in, answered := telemetry.Span(ctx, "argus.ask", "model", map[string]string{"mode": "model"})
	_, queried := telemetry.Span(in, "postgres.query", "SELECT $1", map[string]string{"schema": "ask"})
	queried(nil)
	telemetry.Call(in, telemetry.LLMCall{Step: "answer", Model: "m", Provider: "bedrock", LatencyS: 1.5, Outcome: "ok",
		InputTokens: 10, CacheReadTokens: 5, OutputTokens: 7, CostUSD: 0.01})
	telemetry.Call(in, telemetry.LLMCall{Operation: telemetry.Embed, Model: "e", Provider: "openai", Outcome: "error"})
	telemetry.Gauge("argus.http.in_flight", 3, nil)
	answered(errors.New("no answer"))
	next := http.Header{}
	telemetry.Inject(in, next)
	if !strings.HasPrefix(next.Get("traceparent"), "00-0af7651916cd43dd8448eb211c80319c-") {
		t.Error("another request cannot go on with the trace")
	}
	end(http.MethodPost, "/ask/{id}", http.StatusInternalServerError)
	_, idle := telemetry.Span(context.Background(), "postgres.query", "SELECT 1", nil)
	idle(nil)
	telemetry.Current().Close()
}

// TestATrace sends a question to a collector and looks at the spans.
func TestATrace(t *testing.T) {
	c, url := newCollector(t)
	report(t, url+"/")
	names := []string{"POST /ask/{id}", "argus.ask model", "SELECT ask", "chat m", "embeddings e"}
	for _, n := range names {
		if c.spans[n].Name == "" {
			t.Fatalf("no span %q among %v", n, c.spans)
		}
	}
	if len(c.spans) != len(names) || c.who["service.name"] != "argus" || c.who["service.version"] != "1.2.3" ||
		slices.Contains(c.keys, "") {
		t.Errorf("%d spans of %v, with the keys %v", len(c.spans), c.who, c.keys)
	}
	tree(t, c)
	outcomes(t, c)
}

// TestProcessesAreToldApart reports from two sinks of the same name and version, as two replicas do.
func TestProcessesAreToldApart(t *testing.T) {
	var ids []string
	for range 2 {
		c, url := newCollector(t)
		report(t, url)
		ids = append(ids, c.who["service.instance.id"])
	}
	if ids[0] == "" || ids[0] == ids[1] {
		t.Errorf("the processes are called %q", ids)
	}
}

// tree checks how the spans of the question hang together.
func tree(t *testing.T, c *collector) {
	t.Helper()
	root, ask := c.spans["POST /ask/{id}"], c.spans["argus.ask model"]
	if root.TraceID != "0af7651916cd43dd8448eb211c80319c" || root.Parent != "b7ad6b7169203331" ||
		root.Flags != 0x301 || ask.Flags != 0x101 {
		t.Errorf("the request left the trace of its caller: %+v", root)
	}
	if root.Kind != kindServer || ask.Kind != kindInternal {
		t.Error("the spans are of the wrong kinds")
	}
	for _, n := range []string{"SELECT ask", "chat m", "embeddings e"} {
		if s := c.spans[n]; s.Parent != ask.SpanID || s.TraceID != root.TraceID || s.Kind != kindClient {
			t.Errorf("%s is not part of the answer: %+v", n, s)
		}
	}
}

// outcomes checks how the spans of the question ended, and what they say.
func outcomes(t *testing.T, c *collector) {
	t.Helper()
	for name, want := range map[string]statusJSON{"POST /ask/{id}": {2, "Internal Server Error"},
		"argus.ask model": {2, "no answer"}, "chat m": {}, "embeddings e": {2, "the model call failed"}} {
		if got := c.spans[name].Status; got != want {
			t.Errorf("%s ended with %v", name, got)
		}
	}
	for name, want := range map[string]string{
		"POST /ask/{id}": "map[http.request.method:POST http.response.status_code:500 http.route:/ask/{id}]",
		"SELECT ask":     "map[argus.schema:ask db.query.text:SELECT $1 db.system.name:postgresql]",
		"chat m": "map[argus.cost_usd:0.01 argus.step:answer gen_ai.operation.name:chat " +
			"gen_ai.provider.name:aws.bedrock gen_ai.request.model:m " +
			"gen_ai.usage.cache_creation.input_tokens:0 gen_ai.usage.cache_read.input_tokens:5 " +
			"gen_ai.usage.input_tokens:15 gen_ai.usage.output_tokens:7]"} {
		if got := fmt.Sprint(values(c.spans[name].Attributes)); got != want {
			t.Errorf("%s says %s", name, got)
		}
	}
	events := c.spans["argus.ask model"].Events
	if len(events) != 1 || values(events[0].Attributes)["exception.message"] != "no answer" {
		t.Errorf("the error is %v", events)
	}
	var from, to int64
	_, _ = fmt.Sscan(c.spans["chat m"].Start+" "+c.spans["chat m"].End, &from, &to)
	if to-from != 1.5e9 {
		t.Errorf("the model call took %d ns", to-from)
	}
}

// TestMetrics checks the metrics that the same question leaves, those of core and those of OpenTelemetry.
func TestMetrics(t *testing.T) {
	c, url := newCollector(t)
	report(t, url)
	calls := c.metrics["argus.llm.calls"]
	if len(calls.Sum.Points) != 4 || !calls.Sum.Monotonic || calls.Unit != "{call}" || calls.Description == "" {
		t.Errorf("the calls are %+v", calls)
	}
	if m := c.metrics["argus.llm.latency"]; m.Unit != "s" || len(m.Histogram.Points) != 4 {
		t.Errorf("the latency is %+v", m)
	}
	if g := c.metrics["argus.http.in_flight"].Gauge; len(g.Points) != 1 || g.Points[0].Value != 3 {
		t.Errorf("the gauge is %+v", g)
	}
	sum := map[string]float64{}
	for _, p := range c.metrics["gen_ai.client.token.usage"].Histogram.Points {
		sum[values(p.Attributes)["gen_ai.token.type"]] += p.Sum
	}
	if sum["input"] != 15 || sum["output"] != 7 || c.metrics["gen_ai.client.operation.duration"].Name == "" {
		t.Errorf("the tokens are %v", sum)
	}
	if _, silent := c.metrics["argus.alerts.raised"]; silent {
		t.Error("a metric that nobody reported was sent")
	}
}

// TestBadAddress leaves telemetry off instead of failing the start.
func TestBadAddress(t *testing.T) {
	for _, url := range []string{"localhost:4318", "ftp://x", "http://"} {
		if _, err := Open(context.Background(), Options{URL: url}); err == nil {
			t.Errorf("%s was accepted", url)
		}
	}
}

// TestNobodyListens checks that a missing collector stops nothing.
func TestNobodyListens(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	report(t, srv.URL)
}

// Tests of what the sink does with a receiver that is busy, slow or picky, and of the headers that carry a trace.

// answering is a receiver that gives one answer after the other, the last one again and again. It counts the requests.
func answering(t *testing.T, codes ...int) (*sender, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		at := int(n.Add(1)) - 1
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(codes[min(at, len(codes)-1)])
	}))
	t.Cleanup(srv.Close)
	s := newSender(srv.URL, nil)
	s.wait = time.Millisecond
	return s, &n
}

// TestOnlyABusyReceiverIsAskedAgain counts the requests for one batch.
func TestOnlyABusyReceiverIsAskedAgain(t *testing.T) {
	for _, c := range []struct {
		codes []int
		tries int64
		works bool
	}{{[]int{200}, 1, true}, {[]int{429, 502, 503, 504, 200}, 5, true}, {[]int{400}, 1, false},
		{[]int{401}, 1, false}, {[]int{500}, 1, false}, {[]int{503, 404}, 2, false}, {[]int{307}, 1, false}} {
		s, n := answering(t, c.codes...)
		if err := s.try(t.Context(), "/v1/traces", nil); (err == nil) != c.works || n.Load() != c.tries {
			t.Errorf("%v: %d tries, %v", c.codes, n.Load(), err)
		}
	}
}

// TestABrokenConnectionLosesNoBatch sends to a receiver that closes the connection of the first requests, and to one
// that listens only a moment later.
func TestABrokenConnectionLosesNoBatch(t *testing.T) {
	var n atomic.Int64
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) <= 2 {
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
		}
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	s := newSender(srv.URL, nil)
	s.wait = time.Millisecond
	if err := s.try(t.Context(), "/v1/traces", []byte("{}")); err != nil || n.Load() != 3 {
		t.Errorf("closed: %d requests, %v", n.Load(), err)
	}
	at := srv.Listener.Addr().String()
	srv.Close()
	s.wait = 200 * time.Millisecond
	again := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
	defer func() { _ = again.Close() }()
	time.AfterFunc(50*time.Millisecond, func() {
		if l, err := net.Listen("tcp", at); err == nil {
			_ = again.Serve(l)
		}
	})
	if err := s.try(t.Context(), "/v1/traces", []byte("{}")); err != nil {
		t.Errorf("refused: %v", err)
	}
}

// TestAnUntrustedCertificateIsFinal sends once to a receiver whose certificate nobody signed.
func TestAnUntrustedCertificateIsFinal(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	again, _, err := newSender(srv.URL, nil).post(t.Context(), "", nil)
	if err == nil || again {
		t.Errorf("tried again: %v, %v", again, err)
	}
}

// TestTriesEnd gives up on a receiver that stays busy, and at once when it asks for more time than there is.
func TestTriesEnd(t *testing.T) {
	s, n := answering(t, 503)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := s.try(ctx, "", nil); err == nil || n.Load() < 2 {
		t.Errorf("%d tries, %v", n.Load(), err)
	}
	if start := time.Now(); pause(ctx, time.Hour) || time.Since(start) > time.Second {
		t.Error("it waited longer than it may")
	}
	if retryAfter("7") != 7*time.Second || retryAfter("soon") != 0 ||
		retryAfter(time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)) < 50*time.Minute {
		t.Error("what the receiver asks for is not read")
	}
}

// TestWhatAReceiverLeavesOut reads the part of a batch that was refused.
func TestWhatAReceiverLeavesOut(t *testing.T) {
	for said, bad := range map[string]bool{``: false, `{}`: false, `{"partialSuccess":{}}`: false,
		`{"partialSuccess":{"rejectedSpans":"0"}}`: false, `{"partialSuccess":{"rejectedSpans":"2"}}`: true,
		`{"partialSuccess":{"rejectedDataPoints":3,"errorMessage":"too old"}}`: true} {
		if err := refused([]byte(said)); (err != nil) != bad {
			t.Errorf("%s: %v", said, err)
		}
	}
}

// TestASlowReceiverHoldsNobodyUp reports far more than is kept to a receiver that never answers, and closes the sink.
func TestASlowReceiverHoldsNobodyUp(t *testing.T) {
	gone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-gone }))
	defer srv.Close()
	defer close(gone)
	opened, err := Open(t.Context(), Options{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := opened.(*sink)
	s.grace = 100 * time.Millisecond
	start := time.Now()
	for range 3 * (waiting + batch) {
		_, end := s.Span(t.Context(), "argus.run", "", nil)
		end(nil)
		s.Metric(t.Context(), "argus.runs", "count", 1, nil)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("reporting took %s", took)
	}
	if len(s.spans.ch) > waiting || s.spans.lost.Load() == 0 {
		t.Errorf("%d spans wait, %d were dropped", len(s.spans.ch), s.spans.lost.Load())
	}
	start = time.Now()
	s.Close()
	s.Close()
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("closing took %s", took)
	}
	_, end := s.Span(t.Context(), "argus.run", "", nil)
	end(nil)
}

// TestCallers reads and writes the headers of W3C Trace Context.
func TestCallers(t *testing.T) {
	const trace, span = "0af7651916cd43dd8448eb211c80319c", "b7ad6b7169203331"
	for sent, taken := range map[string]bool{"00-" + trace + "-" + span + "-01": true,
		"cc-" + trace + "-" + span + "-01-more": true, "00-" + trace + "-" + span + "-01-more": false,
		"ff-" + trace + "-" + span + "-01": false, "00-" + strings.ToUpper(trace) + "-" + span + "-01": false,
		"00-" + strings.Repeat("0", 32) + "-" + span + "-01":  false,
		"00-" + trace + "-" + strings.Repeat("0", 16) + "-01": false, "": false, "nonsense": false} {
		in, out := http.Header{"Traceparent": {sent}, "Tracestate": {"a=1", "b=2"}}, http.Header{}
		inject(extract(t.Context(), in), out)
		want := ""
		if taken {
			want = "00-" + trace + "-" + span + "-01 a=1,b=2"
		}
		if got := strings.TrimSpace(out.Get("traceparent") + " " + out.Get("tracestate")); got != want {
			t.Errorf("%q goes on as %q", sent, got)
		}
	}
}

// TestACallerThatKeepsNoTrace sends nothing of a request whose caller does not want its trace, and passes that on.
func TestACallerThatKeepsNoTrace(t *testing.T) {
	c, url := newCollector(t)
	s, err := Open(t.Context(), Options{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-00")
	ctx, end := s.(*sink).Request(r)
	in, done := s.Span(ctx, "argus.ask", "", nil)
	next := http.Header{}
	s.(*sink).Inject(in, next)
	done(nil)
	end("GET", "/", 200)
	s.Close()
	if got := next.Get("traceparent"); len(c.spans) != 0 || !strings.HasSuffix(got, "-00") {
		t.Errorf("%d spans, and the trace goes on as %s", len(c.spans), got)
	}
}

// TestMetricsCountFromTheStart collects a count and a histogram twice.
func TestMetricsCountFromTheStart(t *testing.T) {
	in := newInstruments()
	tags := map[string]string{"mode": "hybrid"}
	var starts [2]string
	for i := range starts {
		in.Metric(t.Context(), "argus.search.queries", "", 2, tags)
		for _, v := range []float64{0, 1, 3, 5000, math.NaN(), math.Inf(1)} {
			in.Metric(t.Context(), "argus.search.results", "", v, tags)
		}
		in.Metric(t.Context(), "argus.search.queries", "", -1, tags)
		n, _ := in.byName["argus.search.queries"].json(time.Now())
		h, _ := in.byName["argus.search.results"].json(time.Now())
		if zeros := []int{1, 0}[i]; len(n.Sum.Points) != 1+zeros || len(h.Histogram.Points) != 1+zeros ||
			zeros == 1 && (n.Sum.Points[0].Value != 0 || h.Histogram.Points[0].Count != 0) {
			t.Errorf("a new series starts with a zero, and only then: %+v", n.Sum.Points)
		}
		sum, all := n.Sum.Points[len(n.Sum.Points)-1], h.Histogram.Points[len(h.Histogram.Points)-1]
		starts[i] = sum.Start + all.Start
		got := fmt.Sprint(sum.Value, all.Counts, all.Count, all.Sum, all.Min, all.Max)
		if want := []string{"2 [1 1 0 1 0 0 0 0 0 0 0 1] 4 5004 0 5000",
			"4 [2 2 0 2 0 0 0 0 0 0 0 2] 8 10008 0 5000"}[i]; got != want {
			t.Errorf("collected %s, want %s", got, want)
		}
	}
	if starts[0] != starts[1] {
		t.Error("the numbers have another start each time")
	}
}

// TestAValueNamesItsTrace measures in a span and outside of one. A value is an example
// once, for the time it was sent in.
func TestAValueNamesItsTrace(t *testing.T) {
	in, ctx := newInstruments(), context.WithValue(t.Context(), placeKey{}, place{}.child())
	in.Metric(t.Context(), "argus.http.latency", "", 0.2, nil)
	in.Metric(ctx, "argus.http.latency", "", 3, nil)
	for i := range 2 {
		m, _ := in.byName["argus.http.latency"].json(time.Now())
		got := m.Histogram.Points[len(m.Histogram.Points)-1].Examples
		if len(got) != 1-i || i == 0 && (got[0].Value != 3 || got[0].TraceID != placeOf(ctx).trace) {
			t.Errorf("the examples are %+v", got)
		}
	}
}

// TestTagsAreBounded gives one metric far more tags than it keeps apart, and loses no count.
func TestTagsAreBounded(t *testing.T) {
	in := newInstruments()
	for i := range 3 * mostSeries {
		in.Metric(t.Context(), "argus.search.queries", "", 1, map[string]string{"mode": fmt.Sprint(i)})
	}
	m, _ := in.byName["argus.search.queries"].json(time.Now())
	total := 0.0
	for _, p := range m.Sum.Points {
		total += p.Value
	}
	if len(m.Sum.Points) != 2*mostSeries || total != 3*mostSeries {
		t.Errorf("%d series with %v in all", len(m.Sum.Points)/2, total)
	}
}

// TestTheNameOfARequest checks that a call has the name that Protobuf gives it, and other requests their method.
func TestTheNameOfARequest(t *testing.T) {
	for route, want := range map[string]string{
		"/argus.ask.v1.AskService/Ask": "argus.ask.v1.AskService/Ask",
		"/ui/uploads":                  "POST /ui/uploads",
		"unmatched":                    "POST unmatched",
	} {
		if got := requestName("POST", route); got != want {
			t.Errorf("%s is named %s, want %s", route, got, want)
		}
	}
}
