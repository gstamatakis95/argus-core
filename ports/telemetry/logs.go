// The log as a third signal: a sink that takes log lines gets what the program writes to its log, each with the trace
// it was written in.

package telemetry

import (
	"context"
	"log/slog"
	"slices"
)

// Line is one line of the log.
type Line struct {
	slog.Record
	Attrs []slog.Attr // everything the line says besides its message, groups as part of the names
}

// Logger is a sink that takes the log.
type Logger interface {
	// Line keeps one line. The context is the one the line was written with, and carries its span.
	Line(ctx context.Context, l Line)
}

// Logs is a log handler that writes to next, and gives every line to the sink as well when that takes the log.
func Logs(next slog.Handler) slog.Handler { return logs{next: next} }

// logs hands lines on. What a logger adds to all of its lines is kept, since the sink gets each line whole.
type logs struct {
	next  slog.Handler
	group string
	attrs []slog.Attr
}

// Enabled asks the handler that writes.
func (h logs) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

// Handle writes a line and gives it to the sink.
func (h logs) Handle(ctx context.Context, r slog.Record) error {
	if to, ok := Current().(Logger); ok {
		attrs := slices.Clone(h.attrs)
		r.Attrs(func(a slog.Attr) bool {
			attrs = append(attrs, flat(h.group, a)...)
			return true
		})
		func() {
			defer func() { _ = recover() }()
			to.Line(ctx, Line{Record: r, Attrs: attrs})
		}()
	}
	return h.next.Handle(ctx, r)
}

// WithAttrs is a handler whose lines say more.
func (h logs) WithAttrs(more []slog.Attr) slog.Handler {
	h.next, h.attrs = h.next.WithAttrs(more), slices.Clone(h.attrs)
	for _, a := range more {
		h.attrs = append(h.attrs, flat(h.group, a)...)
	}
	return h
}

// WithGroup is a handler that puts the names of what comes after in a group.
func (h logs) WithGroup(name string) slog.Handler {
	h.next = h.next.WithGroup(name)
	if name != "" {
		h.group += name + "."
	}
	return h
}

// flat is an attribute without groups: what is in one gets its name in front.
func flat(prefix string, a slog.Attr) []slog.Attr {
	v := a.Value.Resolve()
	if v.Kind() != slog.KindGroup {
		return []slog.Attr{{Key: prefix + a.Key, Value: v}}
	}
	if a.Key != "" {
		prefix += a.Key + "."
	}
	var out []slog.Attr
	for _, in := range v.Group() {
		out = append(out, flat(prefix, in)...)
	}
	return out
}
