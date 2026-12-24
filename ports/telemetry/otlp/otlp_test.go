// Tests of the OTLP sink against a server that takes what a Collector would.

package otlp

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"

	metricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	points "go.opentelemetry.io/proto/otlp/metrics/v1"
	spans "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// collector keeps what it is sent.
type collector struct {
	mu      sync.Mutex
	spans   map[string]*spans.Span
	metrics map[string]*points.Metric
	keys    []string
	service string
}

// ServeHTTP takes one request of an exporter.
func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	body := io.Reader(r.Body)
	if r.Header.Get("Content-Encoding") == "gzip" {
		body, _ = gzip.NewReader(r.Body)
	}
	b, _ := io.ReadAll(body)
	c.keys = append(c.keys, r.Header.Get("X-Key"))
	var ts tracepb.ExportTraceServiceRequest
	var ms metricspb.ExportMetricsServiceRequest
	var err error
	switch r.URL.Path {
	case "/in/v1/traces":
		err = proto.Unmarshal(b, &ts)
	case "/in/v1/metrics":
		err = proto.Unmarshal(b, &ms)
	default:
		err = errors.New("no such path")
	}
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	for _, rs := range ts.GetResourceSpans() {
		c.service = values(rs.GetResource().GetAttributes())["service.name"]
		for _, ss := range rs.GetScopeSpans() {
			for _, s := range ss.GetSpans() {
				c.spans[s.GetName()] = s
			}
		}
	}
	for _, rm := range ms.GetResourceMetrics() {
		for _, sm := range rm.GetScopeMetrics() {
			for _, m := range sm.GetMetrics() {
				c.metrics[m.GetName()] = m
			}
		}
	}
}

// values are attributes by name, numbers without the rest.
func values(list []*commonpb.KeyValue) map[string]string {
	out := map[string]string{}
	for _, a := range list {
		out[a.GetKey()] = a.GetValue().GetStringValue()
		if n := a.GetValue().GetIntValue(); n != 0 {
			out[a.GetKey()] = strconv.FormatInt(n, 10)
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
	answered(errors.New("no answer"))
	next := http.Header{}
	telemetry.Inject(in, next)
	if next.Get("traceparent") == "" {
		t.Error("another request cannot go on with the trace")
	}
	end(http.MethodPost, "/ask/{id}", http.StatusInternalServerError)
	_, idle := telemetry.Span(context.Background(), "postgres.query", "SELECT 1", nil)
	idle(nil)
	telemetry.Current().Close()
}

// TestATrace sends a question to a collector and looks at the spans.
func TestATrace(t *testing.T) {
	c := &collector{spans: map[string]*spans.Span{}, metrics: map[string]*points.Metric{}}
	srv := httptest.NewServer(c)
	defer srv.Close()
	report(t, srv.URL+"/in/")
	names := []string{"POST /ask/{id}", "argus.ask model", "postgres.query", "chat m", "embeddings e"}
	for _, n := range names {
		if c.spans[n] == nil {
			t.Fatalf("no span %q among %v", n, c.spans)
		}
	}
	root, ask, chat := c.spans[names[0]], c.spans[names[1]], c.spans[names[3]]
	if len(c.spans) != len(names) || c.service != "argus" || slices.Contains(c.keys, "") {
		t.Errorf("%d spans of %q, with the keys %v", len(c.spans), c.service, c.keys)
	}
	if root.GetTraceId()[0] != 0x0a || root.GetParentSpanId()[0] != 0xb7 {
		t.Error("the request left the trace of its caller")
	}
	for _, n := range names[2:] {
		if string(c.spans[n].GetParentSpanId()) != string(ask.GetSpanId()) {
			t.Errorf("%s is not part of the answer", n)
		}
	}
	if v := values(c.spans[names[2]].GetAttributes()); v["db.query.text"] != "SELECT $1" {
		t.Errorf("the statement says %v", v)
	}
	outcomes(t, c, chat)
}

// outcomes checks how the spans of the question ended, and what the one of the model call says.
func outcomes(t *testing.T, c *collector, chat *spans.Span) {
	t.Helper()
	for name, code := range map[string]spans.Status_StatusCode{
		"POST /ask/{id}": spans.Status_STATUS_CODE_ERROR, "argus.ask model": spans.Status_STATUS_CODE_ERROR,
		"chat m": spans.Status_STATUS_CODE_UNSET, "embeddings e": spans.Status_STATUS_CODE_ERROR} {
		if s := c.spans[name]; s.GetStatus().GetCode() != code {
			t.Errorf("%s ended with %v", s.GetName(), s.GetStatus())
		}
	}
	v := values(chat.GetAttributes())
	if v["gen_ai.usage.input_tokens"] != "15" || v["gen_ai.provider.name"] != "aws.bedrock" ||
		v["gen_ai.request.model"] != "m" || v["argus.step"] != "answer" {
		t.Errorf("the model call says %v", v)
	}
	if took := chat.GetEndTimeUnixNano() - chat.GetStartTimeUnixNano(); took != 1.5e9 {
		t.Errorf("the model call took %d ns", took)
	}
}

// TestMetrics checks the metrics that the same question leaves, those of core and those of OpenTelemetry.
func TestMetrics(t *testing.T) {
	c := &collector{spans: map[string]*spans.Span{}, metrics: map[string]*points.Metric{}}
	srv := httptest.NewServer(c)
	defer srv.Close()
	report(t, srv.URL+"/in")
	calls := c.metrics["argus.llm.calls"].GetSum()
	if len(calls.GetDataPoints()) != 2 || !calls.GetIsMonotonic() {
		t.Errorf("the calls are %v", calls)
	}
	if m := c.metrics["argus.llm.latency"]; m.GetUnit() != "s" || len(m.GetHistogram().GetDataPoints()) != 2 {
		t.Errorf("the latency is %v", m)
	}
	sum := map[string]float64{}
	for _, p := range c.metrics["gen_ai.client.token.usage"].GetHistogram().GetDataPoints() {
		sum[values(p.GetAttributes())["gen_ai.token.type"]] += p.GetSum()
	}
	if sum["input"] != 15 || sum["output"] != 7 || c.metrics["gen_ai.client.operation.duration"] == nil {
		t.Errorf("the tokens are %v", sum)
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
