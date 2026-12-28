// Test that every agent tool says which right it needs.

package rest

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// TestEveryToolNeedsARight fails when a tool is added and nobody says which right it needs.
func TestEveryToolNeedsARight(t *testing.T) {
	d, _ := serve(t)
	all := append(d.Tools(), operations.New().Tools()...)
	for _, x := range all {
		if _, ok := access.ActionByID(x.Action); !ok {
			t.Errorf("%s needs %q, which is no right", x.Name, x.Action)
		}
	}
	if len(all) != 29 {
		t.Errorf("%d tools were looked at", len(all))
	}
}
