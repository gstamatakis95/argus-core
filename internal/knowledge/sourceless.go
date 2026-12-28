// What a change that brings facts and entities back must leave out: those whose sources were deleted in the meantime.
// The deletion passed over them, because they were not live then.

package knowledge

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Sourceless are the facts among some that had sources, lost all of them, and that no person stands behind.
func (k *Knowledge) Sourceless(ctx context.Context, ids []string) (map[string]bool, error) {
	out, err := k.everNamed(ctx, Evidence, "target_id", ids)
	if err != nil || len(out) == 0 {
		return out, err
	}
	left, err := k.rows(ctx, Evidence, expr.In("target_id", ids...))
	if err != nil {
		return nil, err
	}
	for _, e := range left {
		delete(out, store.Str(e, "target_id"))
	}
	theirs, err := k.rows(ctx, Assertions, expr.And(expr.In("id", ids...),
		expr.Or(expr.Eq("locked", true), expr.Eq("origin", "human"))))
	for _, a := range theirs {
		delete(out, store.Str(a, "id"))
	}
	return out, err
}

// SetAside sets aside those of some entities that lost their mentions or facts with a deleted source and have none
// left, as the deletion does for the entities that are live then.
func (k *Knowledge) SetAside(ctx context.Context, ids []string) error {
	lost, err := k.everNamed(ctx, Mentions, "entity_id", ids)
	if err != nil {
		return err
	}
	facts, err := k.rows(ctx, Assertions, expr.And(expr.Eq("status", "retracted"),
		expr.Or(expr.In("subject_id", ids...), expr.In("object_id", ids...))))
	if err != nil {
		return err
	}
	of := make([]string, len(facts))
	for i, a := range facts {
		of[i] = store.Str(a, "id")
	}
	gone, err := k.Sourceless(ctx, of)
	if err != nil {
		return err
	}
	for _, a := range facts {
		if gone[store.Str(a, "id")] {
			lost[store.Str(a, "subject_id")], lost[store.Str(a, "object_id")] = true, true
		}
	}
	c := newCascade(k, nil, "", "", "", &Removal{})
	for _, id := range ids {
		if !lost[id] {
			continue
		}
		if err := c.orphan(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// everNamed are the ids among some that a row of a table ever had in a column.
func (k *Knowledge) everNamed(ctx context.Context, t *store.Table, col string, ids []string) (map[string]bool,
	error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	vs, err := k.st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Eq("kind", t.Name),
		expr.InField("data", col, ids...))})
	for _, v := range vs {
		out[store.Str(store.Map(v, "data"), col)] = true
	}
	return out, err
}
