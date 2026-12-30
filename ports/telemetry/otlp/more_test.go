// Tests of the log, the links between traces, and the metrics of the process.

package otlp

import (
	"bytes"
	"log/slog"
	"net/http"
	"testing"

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

// TestAJobPointsToItsRequest marks a span and links another trace to it.
func TestAJobPointsToItsRequest(t *testing.T) {
	c := opened(t)
	ctx, asked := telemetry.Span(t.Context(), "argus.asked", "", nil)
	mark := telemetry.Mark(ctx)
	asked(nil)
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
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://hook.example/secret", http.NoBody)
	res, err := telemetry.Client("webhook", &http.Client{Transport: refusing{}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	telemetry.Current().Close()
	if s := c.spans["argus.outbound webhook"]; s.Kind != kindClient || len(s.Attributes) != 2 {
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
