// The wire: JSON over HTTP to one OpenSearch endpoint, with basic auth from the URL or whatever the host adds to a
// request, and a few retries when the cluster is busy.

package opensearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// attempts is how often a request is tried when the cluster answers that it is busy or does not answer.
const attempts = 4

// client speaks to one endpoint.
type client struct {
	base string
	user *url.Userinfo
	http *http.Client
	sign Signer
}

// statusError is an answer other than success.
type statusError struct {
	code int
	body string
}

// Error describes the answer.
func (e *statusError) Error() string {
	return fmt.Sprintf("opensearch answered %d: %s", e.code, e.body)
}

// is tells whether err is an answer with a status code whose body holds a text.
func is(err error, code int, text string) bool {
	var e *statusError
	return errors.As(err, &e) && e.code == code && strings.Contains(e.body, text)
}

// parseURL splits opensearch+https://user:password@host?prefix= into a client and the index prefix, empty without one.
func parseURL(raw string) (*client, string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "", errors.New("the search URL does not parse")
	}
	engine, scheme, ok := strings.Cut(u.Scheme, "+")
	if !ok {
		scheme = "http"
	}
	if engine != "opensearch" || (scheme != "http" && scheme != "https") || u.Host == "" {
		return nil, "", fmt.Errorf("the search URL must look like opensearch+https://host, not %s://%s", u.Scheme,
			u.Host)
	}
	q := u.Query()
	for name := range q {
		if name != "prefix" {
			return nil, "", fmt.Errorf("the search URL takes ?prefix= and not ?%s=", name)
		}
	}
	return &client{base: scheme + "://" + u.Host + strings.TrimRight(u.Path, "/"), user: u.User,
		http: telemetry.Client("opensearch", &http.Client{Timeout: 60 * time.Second})}, q.Get("prefix"), nil
}

// call sends a JSON body and reads a JSON answer into out (both may be nil).
func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = b
	}
	return c.send(ctx, method, path, "application/json", body, out)
}

// send sends raw bytes, trying again while the cluster is busy or away.
func (c *client) send(ctx context.Context, method, path, kind string, body []byte, out any) error {
	var err error
	for i := range attempts {
		var again bool
		if again, err = c.once(ctx, method, path, kind, body, out); !again || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond << i):
		}
	}
	return err
}

// once sends a request and tells whether another try may help.
func (c *client) once(ctx context.Context, method, path, kind string, body []byte, out any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", kind)
	if err := c.authorize(ctx, req, body); err != nil {
		return false, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return true, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		text, _ := io.ReadAll(io.LimitReader(res.Body, 2000))
		busy := res.StatusCode == 429 || (res.StatusCode >= 502 && res.StatusCode <= 504)
		return busy, &statusError{code: res.StatusCode, body: string(text)}
	}
	if out == nil {
		_, err = io.Copy(io.Discard, res.Body)
		return false, err
	}
	return false, json.NewDecoder(res.Body).Decode(out)
}

// authorize adds basic auth, and what the host adds.
func (c *client) authorize(ctx context.Context, req *http.Request, body []byte) error {
	if c.user != nil {
		pw, _ := c.user.Password()
		req.SetBasicAuth(c.user.Username(), pw)
	}
	if c.sign == nil {
		return nil
	}
	return c.sign(ctx, req, body)
}
