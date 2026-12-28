// Merging entities. A merge re-points the source's mentions and facts to the target, keeps the source as merged (so
// its id still resolves), folds the facts that became duplicates, and records exactly which rows it moved and which
// facts it folded, so that undoing it (unmerge.go) restores the state.

package knowledge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// ErrInvalid is returned for a request that cannot be carried out as asked.
var ErrInvalid = errors.New("invalid")

// lockMerges is the name merges and undos take turns under. Two of them at once would each go by what the entities
// were before the other: a pair merged both ways would be gone, and a merge taken back twice would come apart twice.
const lockMerges = "merges"

// invalid wraps ErrInvalid with a message.
func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// mergeable reads the two entities of a merge, following the target through earlier merges. It returns nil for both
// when there is nothing to merge: one does not exist, or the source is part of the target already. An entity that was
// merged into another one, rejected or set aside cannot be merged.
func (k *Knowledge) mergeable(ctx context.Context, src, dst string) (store.Row, store.Row, error) {
	s, err := k.get(ctx, Entities, src)
	if err != nil {
		return nil, nil, err
	}
	d, err := k.Entity(ctx, dst)
	if err != nil || s == nil || d == nil {
		return nil, nil, err
	}
	at, err := k.Entity(ctx, src)
	if err != nil || store.Str(at, "id") == store.Str(d, "id") {
		return nil, nil, err
	}
	if store.Str(s, "status") == "merged" {
		return nil, nil, invalid("%s was already merged into %s: merge that entity, or undo that merge first",
			store.Str(s, "name"), cmp.Or(store.Str(at, "name"), "another entity"))
	}
	for _, e := range []store.Row{s, d} {
		if st := store.Str(e, "status"); st == "rejected" || st == "orphaned" {
			return nil, nil, invalid("%s is %s and cannot be merged", store.Str(e, "name"), st)
		}
	}
	return s, d, nil
}

// MergeEntities merges src into dst in one transaction time: aliases, mentions and facts move to dst.
func (k *Knowledge) MergeEntities(ctx context.Context, src, dst, kind, author string) error {
	return k.st.Exclusive(ctx, lockMerges, func(ctx context.Context) error {
		s, d, err := k.mergeable(ctx, src, dst)
		if err != nil || s == nil {
			return err
		}
		_, err = k.repoint(ctx, s, d, kind, author)
		return err
	})
}

// repoint does the work of MergeEntities on the two rows and returns the facts it folded.
func (k *Knowledge) repoint(ctx context.Context, s, d store.Row, kind, author string) ([]FactMerge, error) {
	src, dst := store.Str(s, "id"), store.Str(d, "id")
	ctx = k.acting(ctx, kind, author, fmt.Sprintf("merge entity %s into %s", src, dst), true)
	var aliases []string
	for _, a := range append(aliasesOf(d), namesOf(s)...) {
		same := textutil.NormName(a) == store.Str(d, "norm") &&
			textutil.EntityKey(a) == textutil.EntityKey(store.Str(d, "name"))
		if !slices.Contains(aliases, a) && !same {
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
			return nil, err
		}
	}
	if err := k.logABox(ctx, map[string]any{"op": "merge_entities", "source": src, "target": dst}, kind,
		author); err != nil {
		return nil, err
	}
	_, folds, err := k.MergeDuplicates(ctx, []string{dst}, fmt.Sprintf("entity merge %s into %s", src, dst))
	return folds, err
}

// merge merges and records which rows were re-pointed and which facts were folded, so the merge can be taken back. It
// returns the merge id, empty when there was nothing to merge.
func (k *Knowledge) merge(ctx context.Context, src, dst, kind, author string, ev *Candidate) (string, error) {
	var id string
	err := k.st.Exclusive(ctx, lockMerges, func(ctx context.Context) error {
		s, d, err := k.mergeable(ctx, src, dst)
		if err != nil || s == nil {
			return err
		}
		id, err = k.recorded(ctx, s, d, kind, author, ev)
		return err
	})
	return id, err
}

// recorded merges two entities and writes the record of it.
func (k *Knowledge) recorded(ctx context.Context, s, d store.Row, kind, author string, ev *Candidate) (string, error) {
	src := store.Str(s, "id")
	moved := map[string]any{"target_aliases": anyList(aliasesOf(d)), "target_locked": store.Bool(d, "locked"),
		"source_status": s["status"]}
	for key, q := range map[string][2]any{"mentions": {Mentions, "entity_id"}, "subjects": {Assertions, "subject_id"},
		"objects": {Assertions, "object_id"}} {
		rows, err := k.rows(ctx, q[0].(*store.Table), expr.Eq(q[1].(string), src))
		if err != nil {
			return "", err
		}
		moved[key] = anyList(idsOf(rows))
	}
	done, err := k.repoint(ctx, s, d, kind, author)
	if err != nil {
		return "", err
	}
	folds := make([]any, len(done))
	for i, f := range done {
		folds[i] = f.fold
	}
	moved["folds"] = folds
	r := store.Row{"source_id": src, "target_id": d["id"], "evidence": map[string]any{}, "moved": moved,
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
// merged names are kept linked to it. An entity that is part of the survivor already is skipped, and one that was
// merged into another entity is refused before anything is merged.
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
	srcs := make([]store.Row, len(merged))
	for i, m := range merged {
		if srcs[i], err = k.get(ctx, Entities, m); err != nil {
			return nil, err
		}
		if srcs[i] == nil {
			return nil, notFound(m)
		}
		if _, _, err := k.mergeable(ctx, m, store.Str(dst, "id")); err != nil {
			return nil, err
		}
		if err := k.mayMerge(ctx, srcs[i], dst); err != nil {
			return nil, err
		}
	}
	for _, src := range srcs {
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
	id, err := k.merge(ctx, store.Str(src, "id"), dst, access.Hand(ctx), reviewer, nil)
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
