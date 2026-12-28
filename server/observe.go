// The outermost layer: a request id, the argus.http.* metrics and, when asked for, one log line per request. The
// line holds the matched route, never the path, a header, a body or an address.

package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// RequestID is the header that carries a request's id, taken from the caller when it is well formed.
const RequestID = "X-Request-Id"

// idRe is a request id worth repeating.
var idRe = regexp.MustCompile(`^[A-Za-z0-9._-]{8,128}$`)

// recorder remembers the status of an answer and lets streams through.
type recorder struct {
	http.ResponseWriter
	code int
}

// WriteHeader records the status.
func (r *recorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

// Flush sends what is buffered.
func (r *recorder) Flush() {
	_ = http.NewResponseController(r.ResponseWriter).Flush()
}

// Unwrap gives http.ResponseController the writer underneath.
func (r *recorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// newID makes a request id.
func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// observe measures and logs every request of next.
func observe(next http.Handler, accessLog bool) http.Handler {
	var inFlight atomic.Int64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(RequestID)
		if !idRe.MatchString(id) {
			id = newID()
		}
		w.Header().Set(RequestID, id)
		ctx, route := rpc.WithRoute(r.Context())
		rec := &recorder{ResponseWriter: w, code: http.StatusOK}
		start := time.Now()
		telemetry.Gauge("argus.http.in_flight", float64(inFlight.Add(1)), nil)
		defer func() {
			telemetry.Gauge("argus.http.in_flight", float64(inFlight.Add(-1)), nil)
			finish(r.Method, routeName(*route), id, outcome(r.Context(), rec.code), start, accessLog)
		}()
		next.ServeHTTP(rec, r.WithContext(ctx))
	})
}

// hardened tells browsers what no page of Argus needs: to guess the type of an answer, to be shown inside a page of
// another site, to load a plug-in, or to have its links start elsewhere. A handler that is stricter says so itself.
func hardened(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", rest.PagePolicy)
		next.ServeHTTP(w, r)
	})
}

// traced hands every request but the probes to a sink that traces requests. An operation of an agent is a request too.
func traced(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if probes[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		ctx, end := telemetry.Request(r)
		ctx, route := rpc.WithRoute(ctx)
		rec := &recorder{ResponseWriter: w, code: http.StatusOK}
		defer func() { end(methodName(r.Method), routeName(*route), outcome(r.Context(), rec.code)) }()
		next.ServeHTTP(rec, r.WithContext(ctx))
	})
}

// routeName is the pattern without its method, or unmatched.
func routeName(pattern string) string {
	if _, path, ok := strings.Cut(pattern, " "); ok {
		pattern = path
	}
	if pattern == "" {
		return "unmatched"
	}
	return pattern
}

// clientClosed is the status of a request whose caller left before the answer, the number nginx and Connect use for it.
const clientClosed = 499

// outcome is the status to report: a caller who hangs up makes the work under way fail, which is no fault of the
// server and must not count as one.
func outcome(ctx context.Context, code int) int {
	if code >= http.StatusInternalServerError && errors.Is(ctx.Err(), context.Canceled) {
		return clientClosed
	}
	return code
}

// SetRoute names the route a handler of Options.Wrap answers itself, for the request log and the metrics.
func SetRoute(ctx context.Context, route string) {
	rpc.SetRoute(ctx, route)
}

// Route is the route that answered the request of a context Options.Wrap saw, once it was answered.
func Route(ctx context.Context) string {
	return routeName(rpc.RouteOf(ctx))
}

// methodName is a request's method for a metric: a caller may send any word, so one HTTP does not define is "other".
func methodName(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
		http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	}
	return "other"
}

// probes are the routes that machines ask every few seconds. In the log only one that failed is news.
var probes = map[string]bool{"/healthz": true, "/readyz": true, "/health": true}

// finish reports one answered request.
func finish(method, route, id string, code int, start time.Time, accessLog bool) {
	method = methodName(method)
	tags := map[string]string{"route": route, "method": method, "status_class": strconv.Itoa(code/100) + "xx"}
	telemetry.Count("argus.http.requests", 1, tags)
	telemetry.Timed("argus.http.latency", start, tags)
	if accessLog && (!probes[route] || code >= http.StatusBadRequest) {
		slog.Info("request", "request_id", id, "method", method, "route", route, "status", code,
			"duration_ms", float64(time.Since(start).Microseconds())/1000)
	}
}
