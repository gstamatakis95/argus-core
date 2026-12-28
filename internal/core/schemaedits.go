// Changes to the ontology with what hangs on it. A merge, a split or a deprecation moves entities and facts, and taking
// one back moves them again. All of it is kept, or nothing.

package core

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// schemaEdits is how the registry's service changes the ontology.
type schemaEdits struct {
	d *Domains
}

var _ registry.Edits = schemaEdits{}

// Change applies ops as one change set, through the review domain.
func (s schemaEdits) Change(ctx context.Context, ops []registry.Op, authorKind, author, rationale string) (
	*registry.Result, error) {
	r, err := s.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	out, err := r.Edit(ctx, ops, authorKind, author, rationale)
	if err != nil {
		return nil, err
	}
	return out.Result, nil
}

// Revert undoes a change set.
func (s schemaEdits) Revert(ctx context.Context, csID, reviewer string, force bool) (*registry.Result, error) {
	res, _, err := s.d.RevertChangeSet(ctx, csID, reviewer, force)
	return res, err
}

// RevertChangeSet undoes a change set, and what it had moved goes back with it. All of it is refused with a
// store.MovedOn when a fact or an entity still needs a class or property that would go, unless force is set. The result
// has no change set when later changes stand in the way, which it lists.
func (d *Domains) RevertChangeSet(ctx context.Context, id, by string, force bool) (*registry.Result, review.Migration,
	error) {
	var res *registry.Result
	var back review.Migration
	err := d.Together(ctx, func(ctx context.Context) error {
		reg, err := d.RegistryIn(ctx)
		if err != nil {
			return err
		}
		was, err := reg.Ontology(ctx, "")
		if err != nil {
			return err
		}
		if res, err = reg.Revert(ctx, id, by, force); err != nil || res.ChangesetID == "" {
			return err
		}
		r, err := d.ReviewIn(ctx)
		if err != nil {
			return err
		}
		if back, err = r.FollowUndo(ctx, was, id, by); err != nil {
			return err
		}
		return d.Unused(ctx, res.Removed(), force)
	})
	if err != nil {
		return nil, back, err
	}
	return res, back, nil
}
