// The queue in memory against the contract.

package stream_test

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream/streamtest"
)

// TestMemory runs the contract.
func TestMemory(t *testing.T) {
	m := stream.NewMemory("m")
	streamtest.Run(t, m, m.Send)
}
