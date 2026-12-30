// The log: every line with its level, its values and the span it was written in, so that a trace leads to its lines and
// a line to its trace.

package otlp

import (
	"context"
	"log/slog"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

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
