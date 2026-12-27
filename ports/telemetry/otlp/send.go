// Sending: one request at a time for traces and one for metrics, again after a pause when the receiver is busy or the
// connection broke, and given up after half a minute.

package otlp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	oneTry    = 10 * time.Second // how long a request may take
	allTries  = 30 * time.Second // how long a batch is tried
	firstWait = 5 * time.Second  // the pause before the second try, which doubles after that
	mostRead  = 64 << 10         // how much of an answer is read
)

// busy are the answers after which the same request may work.
var busy = []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable,
	http.StatusGatewayTimeout}

// sender posts to one receiver.
type sender struct {
	client  *http.Client
	base    string
	headers map[string]string
	wait    time.Duration // the first pause
	quiet   atomic.Int64  // until when the log is told nothing
}

// newSender sends to a base URL. It follows no redirect, which could take the headers with their key to another host.
func newSender(base string, headers map[string]string) *sender {
	return &sender{base: base, headers: headers, wait: firstWait, client: &http.Client{Timeout: oneTry,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// send posts a body as JSON, and says in the log when that did not work.
func (s *sender) send(ctx context.Context, path string, body any) {
	raw, err := json.Marshal(body)
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, allTries)
		defer cancel()
		err = s.try(ctx, path, raw)
	}
	if err != nil {
		s.complain(err)
	}
}

// try posts until the receiver takes it, refuses it, or the time is up.
func (s *sender) try(ctx context.Context, path string, raw []byte) error {
	for wait := s.wait; ; wait *= 2 {
		again, asked, err := s.post(ctx, path, raw)
		if err == nil || !again || !pause(ctx, max(asked, wait/2+rand.N(wait))) {
			return err
		}
	}
}

// pause waits, and tells whether there is time for another try after it.
func pause(ctx context.Context, d time.Duration) bool {
	if until, ok := ctx.Deadline(); ok && time.Until(until) < d {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// post makes one request. When it fails, again tells whether another one may work, and asked how long the receiver
// wants to be left alone.
func (s *sender) post(ctx context.Context, path string, raw []byte) (again bool, asked time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+path, bytes.NewReader(raw))
	if err != nil {
		return false, 0, err
	}
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return broken(err), 0, err
	}
	defer func() { _ = res.Body.Close() }()
	said, _ := io.ReadAll(io.LimitReader(res.Body, mostRead))
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return false, 0, refused(said)
	}
	return slices.Contains(busy, res.StatusCode), retryAfter(res.Header.Get("Retry-After")),
		fmt.Errorf("%s answered %s: %s", path, res.Status, said[:min(len(said), 300)])
}

// broken tells whether a request failed for want of a connection, as it does while a receiver starts again. A
// certificate that is not trusted stays so, and is no such error.
func broken(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if late, ok := errors.AsType[net.Error](err); ok && late.Timeout() {
		return true
	}
	op, ok := errors.AsType[*net.OpError](err)
	return ok && slices.Contains([]string{"dial", "read", "write"}, op.Op)
}

// retryAfter reads how long a receiver asks to wait, in seconds or until a moment.
func retryAfter(v string) time.Duration {
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(min(n, 3600)) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}

// refused is what a receiver says of the part of a batch that it did not take, nil when it took all of it.
func refused(said []byte) error {
	var answer struct {
		PartialSuccess struct {
			Spans   json.RawMessage `json:"rejectedSpans"`
			Points  json.RawMessage `json:"rejectedDataPoints"`
			Message string          `json:"errorMessage"`
		} `json:"partialSuccess"`
	}
	if json.Unmarshal(said, &answer) != nil {
		return nil
	}
	p := answer.PartialSuccess
	n := strings.Trim(cmp.Or(string(p.Spans), string(p.Points), "0"), `"`)
	if n == "0" && p.Message == "" {
		return nil
	}
	return fmt.Errorf("the receiver left out %s: %s", n, p.Message)
}

// complain logs an error, at most once a minute: while nobody listens, every batch fails.
func (s *sender) complain(err error) {
	now, next := time.Now(), s.quiet.Load()
	if now.UnixNano() < next || !s.quiet.CompareAndSwap(next, now.Add(time.Minute).UnixNano()) {
		return
	}
	slog.Warn("telemetry was not sent", "err", err)
}
