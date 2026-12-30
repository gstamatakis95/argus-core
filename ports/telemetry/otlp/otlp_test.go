// Tests of the OTLP sink against a server that takes what a Collector would, and no JSON that breaks the rules of OTLP.

package otlp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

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
	telemetry.Configure(Name)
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
	names := []string{"POST /ask/{id}", "argus.ask model", "postgres.query", "chat m", "embeddings e"}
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
	for _, n := range []string{"postgres.query", "chat m", "embeddings e"} {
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
		"postgres.query": "map[argus.schema:ask db.query.text:SELECT $1 db.system.name:postgresql]",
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
