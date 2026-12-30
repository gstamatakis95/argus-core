// Stream is the port through which the messages of a queue come in, such as those of a topic in Kafka. Whoever
// writes to the queue does not know of Argus and waits for nothing. Argus takes the messages when it can, stores each
// as an entry (ports/documents) and reads the facts later.
//
// A Source hands out messages and keeps the place. It moves on only once Argus says that the last ones are stored, so a
// message can come twice and none is left out. Argus stores the same entry only once.

package stream_test

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
)

// The queue in memory against the contract.

// TestMemory runs the contract.
func TestMemory(t *testing.T) {
	m := stream.NewMemory("m")
	porttest.Stream(t, m, m.Send)
}
