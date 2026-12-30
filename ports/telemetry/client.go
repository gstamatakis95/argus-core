// Calls to other services over HTTP: each gets a span, a count and a latency. tools/gostyle refuses an http.Client that
// is not wrapped here.

package telemetry

import (
	"net/http"
	"strconv"
	"time"
)

// Client has every request of a client reported. peer says what is on the other side in a fixed word, such as
// opensearch. Neither the address nor what is sent is reported, since a webhook has its secret in the path.
func Client(peer string, c *http.Client) *http.Client {
	next := c.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	out := *c
	out.Transport = reported{peer: peer, next: next}
	return &out
}

// reported reports what goes through a transport.
type reported struct {
	peer string
	next http.RoundTripper
}

// RoundTrip makes one request. Its span and its time end when the answer starts.
func (t reported) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	ctx, end := Span(r.Context(), "argus.outbound", t.peer, map[string]string{"peer": t.peer, "method": r.Method})
	res, err := t.next.RoundTrip(r.WithContext(ctx))
	end(err)
	class := "error"
	if err == nil {
		class = strconv.Itoa(res.StatusCode/100) + "xx"
	}
	tags := map[string]string{"peer": t.peer, "status_class": class}
	Count("argus.outbound.requests", 1, tags)
	Timed("argus.outbound.latency", start, tags)
	return res, err
}

// CloseIdleConnections closes the connections that wait, as http.Client asks its transport to.
func (t reported) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
