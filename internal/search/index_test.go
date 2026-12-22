// The in-process index against the contract of the index port.

package search

import (
	"testing"

	"github.com/gstamatakis95/argus-core/ports/search/searchtest"
)

// TestLocalIndexKeepsTheContract runs the port's tests on core's index.
func TestLocalIndexKeepsTheContract(t *testing.T) {
	searchtest.Run(t, NewLocal())
}
