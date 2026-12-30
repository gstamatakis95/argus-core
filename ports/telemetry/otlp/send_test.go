// Tests of what the sink does with a receiver that is busy, slow or picky, and of the headers that carry a trace.

package otlp

import (
	"context"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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
		s.Metric("argus.runs", "count", 1, nil)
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
		in.Metric("argus.search.queries", "", 2, tags)
		for _, v := range []float64{0, 1, 3, 5000, math.NaN(), math.Inf(1)} {
			in.Metric("argus.search.results", "", v, tags)
		}
		in.Metric("argus.search.queries", "", -1, tags)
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

// TestTagsAreBounded gives one metric far more tags than it keeps apart, and loses no count.
func TestTagsAreBounded(t *testing.T) {
	in := newInstruments()
	for i := range 3 * mostSeries {
		in.Metric("argus.search.queries", "", 1, map[string]string{"mode": fmt.Sprint(i)})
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
