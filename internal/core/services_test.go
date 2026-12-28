// Tests of what the services take.

package core

import (
	"testing"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// TestMaxDocument compares the largest message with a small and a large limit for files.
func TestMaxDocument(t *testing.T) {
	prev := kset.Current()
	defer kset.Install(prev)
	for mb, want := range map[int32]int{1: rpc.MaxMessage, 100: 204 << 20} {
		kset.Install(&kset.Resolver{Deployment: &settingsv1.Settings{Uploads: &settingsv1.Uploads{MaxMb: &mb}}})
		if got := maxDocument(); got != want {
			t.Errorf("a limit of %d MB for files gives %d for a call, want %d", mb, got, want)
		}
	}
}
