// How the align domain changes the ontology when a person takes parts of a standard over.

package core

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// takenOver is align.Edits over the review domain.
type takenOver struct{ *Domains }

// Edit applies ops as a person's.
func (t takenOver) Edit(ctx context.Context, ops []registry.Op, by, why string) (string, []string, []align.Refused,
	error) {
	r, err := t.ReviewIn(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	res, err := r.HumanOps(ctx, ops, by, why)
	if err != nil {
		return "", nil, nil, err
	}
	var added []string
	for _, op := range res.Result.Applied {
		added = append(added, store.Str(op, "id"))
	}
	failed := make([]align.Refused, len(res.Failed))
	for i, f := range res.Failed {
		failed[i] = align.Refused(f)
	}
	return res.ChangesetID, added, failed, nil
}
