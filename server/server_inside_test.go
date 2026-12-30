// Tests of the request log.

package server

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestTheLogLeavesOutProbesThatPassed checks that a probe is logged only when it fails, and other requests always.
func TestTheLogLeavesOutProbesThatPassed(t *testing.T) {
	var out bytes.Buffer
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(was)
	for _, c := range []struct {
		route string
		code  int
		lines int
	}{
		{"/healthz", http.StatusOK, 0},
		{"/readyz", http.StatusOK, 0},
		{"/readyz", http.StatusServiceUnavailable, 1},
		{"/search", http.StatusOK, 1},
	} {
		out.Reset()
		finish(t.Context(), http.MethodGet, c.route, "id", c.code, time.Now(), true)
		if got := strings.Count(out.String(), "msg=request"); got != c.lines {
			t.Errorf("%s with %d wrote %d lines, want %d", c.route, c.code, got, c.lines)
		}
	}
}
