// Runs the suite on every adapter.

package storetest

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store/mem"
)

// TestMemory runs the suite on the store in memory.
func TestMemory(t *testing.T) {
	run(t, func(*testing.T) store.Store { return mem.New() })
}

// TestPostgres runs the suite on Postgres, each part in a schema of its own.
func TestPostgres(t *testing.T) {
	run(t, postgres)
}
