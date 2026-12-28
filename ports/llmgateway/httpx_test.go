// Tests of the HTTP helper: which answers are worth another try, what a lost one costs, and that no redirect is
// followed.

package llmgateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// TestRefusedForNow waits after 429, and after 402 only when the upstream says when to try again.
func TestRefusedForNow(t *testing.T) {
	for _, c := range []struct {
		status  int
		after   string
		again   bool
		limited bool
	}{{429, "", true, true}, {402, "20", true, true}, {402, "", false, false}, {503, "", true, false},
		{400, "20", false, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if c.after != "" {
				w.Header().Set("Retry-After", c.after)
			}
			w.WriteHeader(c.status)
		}))
		err := HTTP{BaseURL: srv.URL}.PostJSON(context.Background(), "/", map[string]any{}, nil)
		srv.Close()
		var again *Transient
		if errors.As(err, &again) != c.again || (c.again && again.Limited != c.limited) {
			t.Errorf("%d with %q: %v", c.status, c.after, err)
		}
		if c.after != "" && c.again && again.RetryAfter != 20*time.Second {
			t.Errorf("%d waits %s", c.status, again.RetryAfter)
		}
	}
}

// TestNoRedirectIsFollowed answers with a redirect to another host, which gets neither the key nor the prompt.
func TestNoRedirectIsFollowed(t *testing.T) {
	called := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer other.Close()
	up := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer up.Close()
	h := HTTP{BaseURL: up.URL, Headers: func(context.Context) (map[string]string, error) {
		return map[string]string{"X-Api-Key": "sk-secret"}, nil
	}}
	var busy *Transient
	err := h.PostJSON(t.Context(), "/x", map[string]any{"q": "words"}, &struct{}{})
	if err == nil || errors.As(err, &busy) || called {
		t.Errorf("error %v, the other host was called: %v", err, called)
	}
}

// lossy asks an upstream over HTTP, as the real adapters do. A thousand tokens of a prompt cost a dollar.
type lossy struct{ http HTTP }

// Info describes the provider.
func (*lossy) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "lossy"} }

// Price counts the prompt only.
func (*lossy) Price(_ gatewayv1.Capability, _ string, u *gatewayv1.Usage) {
	u.CostUsd = float64(u.GetInputTokens()) / 1000
}

// Generate asks the upstream.
func (l *lossy) Generate(ctx context.Context, _ *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	out := &gatewayv1.GenerateResponse{}
	return out, l.http.PostJSON(ctx, "/x", map[string]any{"q": "words"}, &struct{}{})
}

// TestALostAnswerCosts asks an upstream that gets the request and answers too late, one that breaks off its answer, and
// one that nobody reaches. The first two are asked twice and recorded each time, the last costs nothing.
func TestALostAnswerCosts(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		calls  int64
		spent  float64
	}{
		"too late": {func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}, 2, 0.2},
		"broken off": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("{"))
		}, 2, 0.2},
		"not reached": {nil, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				c.answer(w, r)
			}))
			defer up.Close()
			to := up.URL
			if c.answer == nil {
				to = gone.URL
			}
			s, ledger := capped(&lossy{HTTP{BaseURL: to, Client: &http.Client{Timeout: 100 * time.Millisecond}}}, 0)
			req := ofRun(1)
			req.System = strings.Repeat("word", 100)
			if _, err := s.Generate(t.Context(), req); err == nil {
				t.Fatal("no error")
			}
			if calls.Load() != c.calls {
				t.Errorf("asked %d times, want %d", calls.Load(), c.calls)
			}
			settled(t, ledger, c.spent)
		})
	}
}
