// Merging entities and taking a merge back. A merge re-points the source's mentions and facts to the target, keeps
// the source as merged (so its id still resolves), folds the facts that became duplicates, and records exactly
// which rows it moved, so that undoing it restores the state.

package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// ErrInvalid is returned for a request that cannot be carried out as asked.
var ErrInvalid = errors.New("invalid")

// invalid wraps ErrInvalid with a message.
func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// MergeEntities merges src into dst in one transaction time: aliases, mentions and facts move to dst.
func (k *Knowledge) MergeEntities(ctx context.Context, src, dst, kind, author string) error {
	ctx = k.acting(ctx, kind, author, fmt.Sprintf("merge entity %s into %s", src, dst), true)
	s, err := k.get(ctx, Entities, src)
	if err != nil {
		return err
	}
	d, err := k.get(ctx, Entities, dst)
	if err != nil || s == nil || d == nil || src == dst {
		return err
	}
	var aliases []string
	for _, a := range append(append(aliasesOf(d), store.Str(s, "name")), aliasesOf(s)...) {
		if !slices.Contains(aliases, a) && textutil.NormName(a) != store.Str(d, "norm") {
			aliases = append(aliases, a)
		}
	}
	steps := []struct {
		t     *store.Table
		where expr.Expr
		vals  store.Row
	}{
		{Entities, expr.Eq("id", dst), store.Row{"aliases": anyList(aliases),
			"locked": store.Bool(d, "locked") || kind == "human"}},
		{Entities, expr.Eq("id", src), store.Row{"status": "merged", "merged_into": dst}},
		{Mentions, expr.Eq("entity_id", src), store.Row{"entity_id": dst}},
		{Assertions, expr.Eq("subject_id", src), store.Row{"subject_id": dst}},
		{Assertions, expr.Eq("object_id", src), store.Row{"object_id": dst}},
	}
	for _, st := range steps {
		if _, err := k.update(ctx, st.t, st.where, st.vals); err != nil {
			return err
		}
	}
	if err := k.logABox(ctx, map[string]any{"op": "merge_entities", "source": src, "target": dst}, kind,
		author); err != nil {
		return err
	}
	_, _, err = k.MergeDuplicates(ctx, []string{dst}, fmt.Sprintf("entity merge %s into %s", src, dst))
	return err
}

// merge merges and records which rows were re-pointed, so the merge can be taken back. It returns the merge id,
// empty when there was nothing to merge.
func (k *Knowledge) merge(ctx context.Context, src, dst, kind, author string, ev *Candidate) (string, error) {
	s, err := k.get(ctx, Entities, src)
	if err != nil {
		return "", err
	}
	d, err := k.get(ctx, Entities, dst)
	if err != nil || s == nil || d == nil || src == dst {
		return "", err
	}
	moved := map[string]any{"target_aliases": anyList(aliasesOf(d)), "target_locked": store.Bool(d, "locked")}
	for key, q := range map[string][2]any{"mentions": {Mentions, "entity_id"}, "subjects": {Assertions, "subject_id"},
		"objects": {Assertions, "object_id"}} {
		rows, err := k.rows(ctx, q[0].(*store.Table), expr.Eq(q[1].(string), src))
		if err != nil {
			return "", err
		}
		moved[key] = anyList(idsOf(rows))
	}
	if err := k.MergeEntities(ctx, src, dst, kind, author); err != nil {
		return "", err
	}
	r := store.Row{"source_id": src, "target_id": dst, "evidence": map[string]any{}, "moved": moved,
		"status": "applied", "author_kind": kind, "author": author}
	if ev != nil {
		r["score"], r["evidence"] = ev.Score, toJSONMap(ev)
	}
	return k.insert(ctx, EntityMerges, r)
}

// MergeResult is what a person's merge did.
type MergeResult struct {
	MergeIDs   []string
	Survivor   store.Row
	FactsMoved int
}

// MergeByPerson merges entities into a survivor on a person's word: the survivor is tagged REVIEWED and the
// merged names are kept linked to it.
func (k *Knowledge) MergeByPerson(ctx context.Context, survivor string, merged []string,
	reviewer string) (*MergeResult, error) {
	dst, err := k.Entity(ctx, survivor)
	if err != nil {
		return nil, err
	}
	if dst == nil {
		return nil, notFound(survivor)
	}
	out := &MergeResult{}
	for _, m := range merged {
		src, err := k.get(ctx, Entities, m)
		if err != nil {
			return nil, err
		}
		if src == nil {
			return nil, notFound(m)
		}
		if m == store.Str(dst, "id") {
			continue
		}
		n, err := k.mergeOne(ctx, src, store.Str(dst, "id"), reviewer, out)
		if err != nil {
			return nil, err
		}
		out.FactsMoved += n
	}
	out.Survivor, err = k.get(ctx, Entities, store.Str(dst, "id"))
	return out, err
}

// mergeOne merges one entity on a person's word and returns how many facts moved.
func (k *Knowledge) mergeOne(ctx context.Context, src store.Row, dst, reviewer string, out *MergeResult) (int, error) {
	id, err := k.merge(ctx, store.Str(src, "id"), dst, "human", reviewer, nil)
	if err != nil || id == "" {
		return 0, err
	}
	out.MergeIDs = append(out.MergeIDs, id)
	if err := k.review.SetTag(ctx, "entity", dst, "REVIEWED", reviewer); err != nil {
		return 0, err
	}
	for _, n := range namesOf(src) {
		if _, err := k.review.AddRule(ctx, "must_link", map[string]any{"name": n, "entity_id": dst}, reviewer,
			"review"); err != nil {
			return 0, err
		}
	}
	m, err := k.get(ctx, EntityMerges, id)
	if err != nil {
		return 0, err
	}
	mv := store.Map(m, "moved")
	return len(store.List(mv, "subjects")) + len(store.List(mv, "objects")), nil
}

// UndoMerge takes a merge back: the source returns with its mentions and facts, and the two are kept apart from
// then on.
func (k *Knowledge) UndoMerge(ctx context.Context, mergeID, reviewer string) (string, string, error) {
	m, err := k.get(ctx, EntityMerges, mergeID)
	if err != nil {
		return "", "", err
	}
	if m == nil {
		return "", "", notFound(mergeID)
	}
	if st := store.Str(m, "status"); st != "applied" {
		return "", "", invalid("merge is already %s", st)
	}
	src, dst, mv := store.Str(m, "source_id"), store.Str(m, "target_id"), store.Map(m, "moved")
	later, err := k.rows(ctx, EntityMerges, expr.And(expr.Eq("source_id", dst), expr.Eq("status", "applied")))
	if err != nil {
		return "", "", err
	}
	if len(later) > 0 {
		return "", "", invalid("the entity this was merged into has itself been merged since: undo that merge first")
	}
	s, err := k.get(ctx, Entities, src)
	if err != nil {
		return "", "", err
	}
	if err := k.restore(ctx, src, dst, mv); err != nil {
		return "", "", err
	}
	if _, err := k.update(ctx, EntityMerges, expr.Eq("id", mergeID), store.Row{"status": "undone",
		"undone_by": reviewer, "undone_at": store.Now()}); err != nil {
		return "", "", err
	}
	op := map[string]any{"op": "unmerge_entities", "source": src, "target": dst, "merge": mergeID}
	if err := k.logABox(ctx, op, "human", reviewer); err != nil {
		return "", "", err
	}
	return src, dst, k.keepApart(ctx, s, dst, reviewer)
}

// restore re-points what a merge moved back to the source.
func (k *Knowledge) restore(ctx context.Context, src, dst string, mv map[string]any) error {
	if _, err := k.update(ctx, Entities, expr.Eq("id", src), store.Row{"status": "active",
		"merged_into": nil}); err != nil {
		return err
	}
	if _, err := k.update(ctx, Entities, expr.Eq("id", dst), store.Row{"aliases": anyList(store.Strings(mv,
		"target_aliases")), "locked": store.Bool(mv, "target_locked")}); err != nil {
		return err
	}
	for _, step := range []struct {
		t        *store.Table
		col, key string
	}{{Mentions, "entity_id", "mentions"}, {Assertions, "subject_id", "subjects"},
		{Assertions, "object_id", "objects"}} {
		ids := store.Strings(mv, step.key)
		if len(ids) == 0 {
			continue
		}
		if _, err := k.update(ctx, step.t, expr.And(expr.In("id", ids...), expr.Eq(step.col, dst)),
			store.Row{step.col: src}); err != nil {
			return err
		}
	}
	return nil
}

// keepApart writes the cannot-link rules of an undone merge and turns off a must-link that would join them again.
func (k *Knowledge) keepApart(ctx context.Context, s store.Row, dst, reviewer string) error {
	d, err := k.get(ctx, Entities, dst)
	if err != nil || s == nil || d == nil {
		return err
	}
	src := store.Str(s, "id")
	for _, p := range [][2]string{{store.Str(s, "name"), dst}, {store.Str(d, "name"), src}} {
		if _, err := k.review.AddRule(ctx, "cannot_link", map[string]any{"a": nameKey(p[0]), "b": p[1]}, reviewer,
			"review"); err != nil {
			return err
		}
	}
	rules, err := k.review.ActiveRules(ctx, "must_link")
	if err != nil {
		return err
	}
	keys := map[string]bool{}
	for _, n := range namesOf(s) {
		keys[nameKey(n)] = true
	}
	for _, r := range rules {
		if store.Str(r.Payload, "entity_id") == dst && keys[nameKey(store.Str(r.Payload, "name"))] {
			if err := k.review.DeactivateRule(ctx, r.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Merges lists the merges, optionally of one status, oldest first.
func (k *Knowledge) Merges(ctx context.Context, status string) ([]store.Row, error) {
	var w expr.Expr
	if status != "" {
		w = expr.Eq("status", status)
	}
	return k.rows(ctx, EntityMerges, w)
}

// toJSONMap turns a value into a JSON object.
func toJSONMap(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	out := map[string]any{}
	_ = json.Unmarshal(b, &out)
	return out
}
