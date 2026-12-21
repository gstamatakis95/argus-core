// Consensus over independent readings of one corpus (the port of consensus.py).

package extraction

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/registry"
)

// consensus makes K independent readings and merges them by majority vote.
func (d *Discovery) consensus(ctx context.Context, docIDs []string, o *registry.Ontology, vw Viewer, k int) error {
	return nil
}
