// Tests of what the services take.

package core

import (
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
)

// TestMaxDocument compares the largest message with a small and a large limit for files.
func TestMaxDocument(t *testing.T) {
	for mb, want := range map[string]int{"1": rpc.MaxMessage, "100": 204 << 20} {
		t.Setenv("ARGUS_UPLOAD_MAX_MB", mb)
		if got := maxDocument(); got != want {
			t.Errorf("a limit of %s MB for files gives %d for a call, want %d", mb, got, want)
		}
	}
}
