// Bringing instances in line with corrected schema (review.migrate): a merge re-points entities or facts at the
// surviving element, a deprecated class hands its entities to its parent or sets them aside for a person to type,
// and a deprecated property retracts its live facts.

package review

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

var _ SchemaMigrator = KnowledgeGraph{}

// MigrateSchema applies the instance side of schema ops, retype calls back for each entity a person must type.
func (g KnowledgeGraph) MigrateSchema(ctx context.Context, ops []registry.Op, o *registry.Ontology,
	retype func(context.Context, string, map[string]any) error) (map[string]any, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]int{"retyped": 0, "repointed": 0, "queued": 0, "retracted": 0}
	for _, op := range ops {
		if err := migrateOne(ctx, k.Store(), op, o, out, retype); err != nil {
			return nil, err
		}
	}
	res := map[string]any{}
	for key, v := range out {
		res[key] = v
	}
	return res, nil
}

// migrateOne applies one op.
func migrateOne(ctx context.Context, st *store.Store, op registry.Op, o *registry.Ontology, out map[string]int,
	retype func(context.Context, string, map[string]any) error) error {
	switch registry.Kind(op) {
	case "merge":
		src, dst := strOf(op, "source"), strOf(op, "target")
		if _, ok := o.Classes[src]; ok {
			n, err := st.Update(ctx, knowledge.Entities, expr.Eq("class_id", src), "", store.Row{"class_id": dst})
			out["retyped"] += n
			return err
		}
		n, err := st.Update(ctx, knowledge.Assertions, expr.Eq("property_id", src), "", store.Row{"property_id": dst})
		out["repointed"] += n
		return err
	case "split", "deprecate":
		src := strOf(op, "source")
		if src == "" {
			src = strOf(op, "target")
		}
		if c, ok := o.Classes[src]; ok && c.Status != "accepted" {
			return retypeEntities(ctx, st, op, c, out, retype)
		}
		if p, ok := o.Properties[src]; ok && p.Status != "accepted" {
			n, err := st.Update(ctx, knowledge.Assertions, expr.And(expr.Eq("property_id", src),
				expr.In("status", "committed", "pending")), "", store.Row{"status": "retracted"})
			out["retracted"] += n
			return err
		}
	}
	return nil
}

// retypeEntities moves the entities of a retired class to its parent, or queues them for a person.
func retypeEntities(ctx context.Context, st *store.Store, op registry.Op, c *registry.ClassDef, out map[string]int,
	retype func(context.Context, string, map[string]any) error) error {
	var parts []any
	for _, p := range anyList(op["into"]) {
		if m, ok := p.(map[string]any); ok {
			parts = append(parts, m["id"])
		}
	}
	ents, err := st.Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", c.ID),
		expr.Eq("status", "active"))})
	if err != nil {
		return err
	}
	guess := ""
	if len(parts) == 0 && c.Parent != nil {
		guess = *c.Parent
	}
	for _, e := range ents {
		id := store.Str(e, "id")
		if guess != "" {
			row := store.Row{"class_id": guess}
			if _, err := st.Update(ctx, knowledge.Entities, expr.Eq("id", id), "", row); err != nil {
				return err
			}
			out["retyped"]++
			continue
		}
		if len(parts) == 0 {
			row := store.Row{"status": "untyped"}
			if _, err := st.Update(ctx, knowledge.Entities, expr.Eq("id", id), "", row); err != nil {
				return err
			}
		}
		if err := retype(ctx, id, map[string]any{"candidates": append([]any{}, parts...), "suggested": nullStr(guess),
			"from": c.ID}); err != nil {
			return err
		}
		out["queued"]++
	}
	return nil
}
