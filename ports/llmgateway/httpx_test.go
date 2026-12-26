// Which answers of an upstream are worth another try.

package llmgateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
