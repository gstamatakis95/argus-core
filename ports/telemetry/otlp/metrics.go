// Metrics: every one of the catalogue under its own name, and the two of OpenTelemetry for model calls, which
// dashboards made for generative AI look for. All of them are summed up here from the start of the program, so a
// receiver that was away for a while misses nothing but the steps in between.

package otlp

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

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
	sent     bool // a receiver saw it before
}

// metric is one metric with all its series.
type metric struct {
	about metricJSON // its name, unit and description
	kind  string     // count, total (a count that is known as a whole), gauge or histogram
	steps []float64  // the upper bounds of the buckets of a histogram

	mu     sync.Mutex
	series map[string]*series
}

// record takes one value. What is no number, and a count that would go down, is left out.
func (m *metric) record(v float64, tags []attribute) {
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
			s.min, s.max, s.buckets = v, v, make([]uint64, len(m.steps)+1)
		}
		at, _ := slices.BinarySearch(m.steps, v)
		s.buckets[at]++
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
			Sum: s.sum, Min: s.min, Max: s.max, Counts: counts, Bounds: m.steps})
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
func (in *instruments) Metric(name, _ string, v float64, tags map[string]string) {
	if m, ok := in.byName[name]; ok {
		m.record(v, attributes("", tags))
	}
}

// called records the two metrics of a model call.
func (in *instruments) called(c telemetry.LLMCall, call []attribute) {
	in.durations.record(c.LatencyS, call)
	for kind, n := range map[string]int{"input": allInput(c), "output": c.OutputTokens} {
		if n > 0 {
			in.usage.record(float64(n), append(slices.Clone(call), text("gen_ai.token.type", kind)))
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
