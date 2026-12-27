// A small HTTP helper for typed provider adapters: JSON in and out, auth headers, and transient errors for rate
// limits and overload, so an adapter for an HTTP-and-JSON upstream is mostly its request and response types.

package llmgateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync/atomic"
	"time"
)

// Timeout is how long one request to a provider may take, stream included.
const Timeout = 10 * time.Minute

// upstream is the client for providers.
var upstream = &http.Client{Timeout: Timeout}

// stay is the rule of a client that follows no redirect.
func stay(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// HTTP posts JSON to one upstream. It follows no redirect, whatever the client: the key and the prompt go to the
// address that the operator gave and to no other.
type HTTP struct {
	BaseURL string
	Client  *http.Client // one that waits up to Timeout when nil
	Headers func(ctx context.Context) (map[string]string, error)
}

// PostJSON sends in as JSON to path and decodes the answer into out. 429 and 5xx answers, and 402 with a time to try
// again, are Transient errors that carry the upstream's Retry-After. So are failed connections, and those that failed
// after the request was sent are Lost.
func (h HTTP) PostJSON(ctx context.Context, path string, in, out any) error {
	body, err := h.post(ctx, path, in)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, 64<<20))
	if err != nil {
		return &Transient{Err: err, Lost: true}
	}
	return json.Unmarshal(data, out)
}

// PostStream sends in as JSON to path and returns the answer's body for the caller to read as a stream (server-sent
// events, JSON lines). Errors are as for PostJSON, the caller closes the body.
func (h HTTP) PostStream(ctx context.Context, path string, in any) (io.ReadCloser, error) {
	return h.post(ctx, path, in)
}

// post sends one JSON request and returns the body of a successful answer.
func (h HTTP) post(ctx context.Context, path string, in any) (io.ReadCloser, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	var sent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(w httptrace.WroteRequestInfo) { sent.Store(w.Err == nil) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := h.setHeaders(ctx, req); err != nil {
		return nil, err
	}
	client := *cmp.Or(h.Client, upstream)
	client.CheckRedirect = stay
	resp, err := client.Do(req)
	if err != nil {
		return nil, &Transient{Err: err, Lost: sent.Load()}
	}
	if resp.StatusCode < 300 {
		return resp.Body, nil
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	limited := isLimit(resp)
	if limited || resp.StatusCode >= 500 {
		return nil, &Transient{Err: fmt.Errorf("upstream answered %d: %.300s", resp.StatusCode, data),
			RetryAfter: retryAfter(resp.Header, time.Now()), Limited: limited}
	}
	return nil, fmt.Errorf("upstream answered %d: %.300s", resp.StatusCode, data)
}

// isLimit tells whether an upstream refused a request only for now: with 429, or with 402 and a time to try again.
// OpenRouter sends the latter when the requests that are still open hold the rest of the credit.
func isLimit(resp *http.Response) bool {
	return resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusPaymentRequired && resp.Header.Get("Retry-After") != "")
}

// setHeaders adds the adapter's headers (auth, versions) to a request.
func (h HTTP) setHeaders(ctx context.Context, req *http.Request) error {
	if h.Headers == nil {
		return nil
	}
	hs, err := h.Headers(ctx)
	if err != nil {
		return err
	}
	for k, v := range hs {
		req.Header.Set(k, v)
	}
	return nil
}

// retryAfter is how long an upstream asks to wait: its Retry-After header, in seconds or as a date, else the
// X-RateLimit-Reset header as milliseconds since 1970, as OpenRouter sends it. It is 0 when neither can be read.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := h.Get("Retry-After")
	if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 && n < maxWait.Seconds() {
		return time.Duration(n * float64(time.Second))
	}
	if at, err := http.ParseTime(v); err == nil {
		return min(max(0, at.Sub(now)), maxWait)
	}
	if ms, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && ms > 1e12 {
		return min(max(0, time.UnixMilli(ms).Sub(now)), maxWait)
	}
	return 0
}

// maxWait is the longest wait that is read from an upstream.
const maxWait = 24 * time.Hour
