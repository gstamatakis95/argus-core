// Package otlp is the sink of the telemetry port that speaks OTLP, the protocol of OpenTelemetry: whatever takes OTLP
// over HTTP can show what Argus does, which is a Collector or most monitoring services. It sends a trace of every
// request, job, answer, search and tool call with the SQL and the model calls in it, the argus.* metrics, and the log,
// all of it as JSON.
//
// It is one adapter among others. Nothing else in core knows OpenTelemetry, and a program that does not register this
// package does not link it.
package otlp

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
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
			text("service.instance.id", rand.Text())}}}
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
