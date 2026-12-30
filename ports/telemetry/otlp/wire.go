// What OTLP looks like as JSON: ids are hex, 64 bit numbers and times are strings, and enumerations are numbers. See
// https://opentelemetry.io/docs/specs/otlp/#json-protobuf-encoding.

package otlp

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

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
	Attributes []attribute `json:"attributes"`
	Start      string      `json:"startTimeUnixNano"`
	Time       string      `json:"timeUnixNano"`
	Count      uint64      `json:"count,string"`
	Sum        float64     `json:"sum"`
	Min        float64     `json:"min"`
	Max        float64     `json:"max"`
	Counts     []string    `json:"bucketCounts"`
	Bounds     []float64   `json:"explicitBounds"`
}
