// What a change of the ontology or a merge of entities does to the facts that were there before: which ones fit no
// longer and wait for a person, which ones fit again, and which ones do not go together any more.

package review

import (
	"context"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// movesFit tells whether an op can change which facts fit the ontology or go together.
func movesFit(op registry.Op) bool {
	return movesData(op) || slices.Contains([]string{"set_parent", "set_domain_range", "set_cardinality"},
		registry.Kind(op))
}

// partOfOps is the part of the facts that ops can touch: those of the properties, or all once a class changes.
func partOfOps(ops []registry.Op, o *registry.Ontology) knowledge.Part {
	var p knowledge.Part
	for _, op := range ops {
		if !movesFit(op) {
			continue
		}
		for _, key := range []string{"source", "target"} {
			id := store.Str(op, key)
			if kind, _, ok := elementOf(o, id); ok && kind == "property" {
				p.Properties = append(p.Properties, id)
			} else if id != "" {
				return knowledge.Part{}
			}
		}
	}
	return p
}

// standing counts what is wrong with the facts of a part and nobody holds back.
type standing struct {
	misfits, disagree int
}

// standing looks at a part of the facts as they are now.
func (r *Review) standing(ctx context.Context, p knowledge.Part) (standing, error) {
	misfits, err := r.graph.Misfits(ctx, p)
	if err != nil {
		return standing{}, err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return standing{}, err
	}
	rows, err := r.graph.PartOf(ctx, p)
	if err != nil {
		return standing{}, err
	}
	many, both := valueConflicts(ctx, rows, o)
	return standing{misfits: misfits, disagree: len(many) + len(both)}, nil
}

// Refit runs a change and brings the part of the facts it touches in line with it. The answer counts the facts that
// are held for a person now, those released and renormalised, those a person confirmed that no longer fit and stay
// (confirmed), and the groups of facts that cannot all be true any more (disagree).
func (r *Review) Refit(ctx context.Context, p knowledge.Part, change func(context.Context) error) (map[string]int,
	error) {
	if r.graph == nil || r.schema == nil {
		return map[string]int{}, change(ctx)
	}
	before, err := r.standing(ctx, p)
	if err != nil {
		return nil, err
	}
	if err := change(ctx); err != nil {
		return nil, err
	}
	out, err := r.graph.Revalidate(ctx, p)
	if err != nil {
		return nil, err
	}
	after, err := r.standing(ctx, p)
	if err != nil {
		return nil, err
	}
	out["confirmed"] = max(0, after.misfits-before.misfits)
	out["disagree"] = max(0, after.disagree-before.disagree)
	return out, nil
}
