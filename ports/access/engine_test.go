// Core's own engine against the questions every engine answers alike.

package access_test

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access/accesstest"
)

// TestGrants runs the shared questions.
func TestGrants(t *testing.T) {
	accesstest.Run(t, access.Grants{})
}
