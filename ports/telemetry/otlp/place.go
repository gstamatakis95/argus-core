// Where a span stands: its trace and its own id, kept in the context and carried to other programs in the headers
// traceparent and tracestate of W3C Trace Context.

package otlp

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// place is a span in a trace. The ids are hex, as they are sent, and empty when there is no trace.
type place struct {
	trace, span string
	flags       int
	state       string // the tracestate of the caller, as it came
	remote      bool   // another program opened it
}

type placeKey struct{}

// placeOf is the span of a context.
func placeOf(ctx context.Context) place {
	p, _ := ctx.Value(placeKey{}).(place)
	return p
}

// child is the place of a new span below this one, or the first of a new trace.
func (p place) child() place {
	p.span, p.remote = fmt.Sprintf("%016x", cmp.Or(rand.Uint64(), 1)), false
	if p.trace == "" {
		p.trace, p.flags = fmt.Sprintf("%016x%016x", rand.Uint64(), cmp.Or(rand.Uint64(), 1)), flagSampled
	}
	return p
}

// parentRe is a traceparent: version, trace, span and flags. Later versions may say more after them.
var parentRe = regexp.MustCompile(`^([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})(-.*)?$`)

// stateRe is a tracestate as far as it matters here: what can stand in a header, and no more than one has to pass on.
var stateRe = regexp.MustCompile(`^[ -~]{1,512}$`)

// extract reads the span of the caller from the headers of a request. One that is not well formed is left out.
func extract(ctx context.Context, h http.Header) context.Context {
	m := parentRe.FindStringSubmatch(h.Get("traceparent"))
	if m == nil || m[1] == "ff" || m[1] == "00" && m[5] != "" || strings.Trim(m[2], "0") == "" ||
		strings.Trim(m[3], "0") == "" {
		return ctx
	}
	flags, _ := strconv.ParseUint(m[4], 16, 8)
	p := place{trace: m[2], span: m[3], flags: int(flags) & flagsPassed, remote: true}
	if state := strings.Join(h.Values("tracestate"), ","); stateRe.MatchString(state) {
		p.state = state
	}
	return context.WithValue(ctx, placeKey{}, p)
}

// inject writes the span of a context into headers.
func inject(ctx context.Context, h http.Header) {
	p := placeOf(ctx)
	if p.trace == "" {
		return
	}
	h.Set("traceparent", fmt.Sprintf("00-%s-%s-%02x", p.trace, p.span, p.flags))
	if p.state != "" {
		h.Set("tracestate", p.state)
	}
}
