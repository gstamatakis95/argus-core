// What the database reports: a span for the statements of something that is traced, how long each statement took, and
// the open connections. A span carries the statement as written, with its placeholders and never their values.

package pg

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// tracer reports every statement.
type tracer struct{ schema string }

// endKey carries the function that ends the report of a statement.
type endKey struct{}

// TraceQueryStart begins the report, when telemetry is on.
func (t tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if !telemetry.Enabled() {
		return ctx
	}
	start := time.Now()
	ctx, end := telemetry.Span(ctx, "postgres.query", d.SQL, map[string]string{"schema": t.schema})
	return context.WithValue(ctx, endKey{}, func(err error) {
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		end(err)
		telemetry.Timed("argus.db.latency", start, map[string]string{"schema": t.schema,
			"operation": operation(d.SQL), "outcome": telemetry.OutcomeOf(err)})
	})
}

// TraceQueryEnd ends it with the statement's outcome.
func (t tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if end, ok := ctx.Value(endKey{}).(func(error)); ok {
		end(d.Err)
	}
}

// operations are the statements a metric tells apart.
var operations = []string{"select", "with", "insert", "update", "delete", "copy", "begin", "commit", "rollback"}

// operation is the first word of a statement for a metric, or other.
func operation(sql string) string {
	word, _, _ := strings.Cut(strings.TrimSpace(sql), " ")
	if word = strings.ToLower(word); slices.Contains(operations, word) {
		return word
	}
	return "other"
}

// connections reports the open connections of the pool.
func (d *DB) connections() {
	s := d.Pool.Stat()
	for state, n := range map[string]int32{"used": s.AcquiredConns(), "idle": s.IdleConns()} {
		telemetry.Gauge("argus.db.connections", float64(n), map[string]string{"schema": d.schema, "state": state})
	}
}
