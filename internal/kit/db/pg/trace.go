// Trace spans of the SQL a request runs. A span carries the statement as written, with its placeholders and never
// their values.

package pg

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// tracer opens a span per statement.
type tracer struct{ schema string }

// endKey carries the function that ends a statement's span.
type endKey struct{}

// TraceQueryStart opens the span, when telemetry is on.
func (t tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if !telemetry.Enabled() {
		return ctx
	}
	ctx, end := telemetry.Span(ctx, "postgres.query", d.SQL, map[string]string{"schema": t.schema})
	return context.WithValue(ctx, endKey{}, end)
}

// TraceQueryEnd ends it with the statement's outcome.
func (t tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if end, ok := ctx.Value(endKey{}).(func(error)); ok {
		end(d.Err)
	}
}
