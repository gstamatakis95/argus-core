// A small HTTP helper for typed provider adapters: JSON in and out, auth headers, and transient errors for rate
// limits and overload, so an adapter for an HTTP-and-JSON upstream is mostly its request and response types.

package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// HTTP posts JSON to one upstream.
type HTTP struct {
	BaseURL string
	Client  *http.Client
	Headers func(ctx context.Context) (map[string]string, error)
}

// PostJSON sends in as JSON to path and decodes the answer into out. 429 and 5xx answers are Transient errors that
// carry the upstream's Retry-After.
func (h HTTP) PostJSON(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := h.setHeaders(ctx, req); err != nil {
		return err
	}
	c := h.Client
	if c == nil {
		c = &http.Client{Timeout: 120 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return &Transient{Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return &Transient{Err: err}
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return &Transient{Err: fmt.Errorf("upstream answered %d: %.300s", resp.StatusCode, data),
			RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("upstream answered %d: %.300s", resp.StatusCode, data)
	}
	return json.Unmarshal(data, out)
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

// retryAfter reads a Retry-After header given in seconds.
func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}
