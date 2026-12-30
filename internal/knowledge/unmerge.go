// Taking an entity merge back. The source returns with its own mentions and facts, the facts the merge folded are
// taken apart again, and the target loses only the names and the lock this merge gave it. What others did to the
// target or its facts since then stays.

package knowledge

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// UndoMerge takes a merge back: the source returns with its mentions and facts, and the two are kept apart from
// then on. Of two people who take the same merge back at once, the second is told that it is undone already.
func (k *Knowledge) UndoMerge(ctx context.Context, mergeID, reviewer string) (string, string, error) {
	var src, dst string
	err := k.st.Exclusive(ctx, lockMerges, func(ctx context.Context) error {
		m, s, err := k.undoable(ctx, mergeID)
		if err != nil {
			return err
		}
		if store.Str(m, "author_kind") == "human" && access.ByAgent(ctx) {
			return fault.Invalid("%s", access.Yields)
		}
		src, dst = store.Str(m, "source_id"), store.Str(m, "target_id")
		ctx = k.acting(ctx, "human", reviewer, "undo the merge of "+src+" into "+dst, true)
		if err := k.restore(ctx, m, s); err != nil {
			return err
		}
		if _, err := k.update(ctx, EntityMerges, expr.Eq("id", mergeID), store.Row{"status": "undone",
			"undone_by": reviewer, "undone_at": store.Now()}); err != nil {
			return err
		}
		op := map[string]any{"op": "unmerge_entities", "source": src, "target": dst, "merge": mergeID}
		if err := k.logABox(ctx, op, "human", reviewer); err != nil {
			return err
		}
		return k.keepApart(ctx, s, dst, reviewer)
	})
	if err != nil {
		return "", "", err
	}
	return src, dst, nil
}

// undoable reads a merge that can be taken back, and its source as it is now.
func (k *Knowledge) undoable(ctx context.Context, mergeID string) (store.Row, store.Row, error) {
	m, err := k.get(ctx, EntityMerges, mergeID)
	if err != nil {
		return nil, nil, err
	}
	if m == nil {
		return nil, nil, fault.Missing(mergeID)
	}
	if st := store.Str(m, "status"); st != "applied" {
		return nil, nil, fault.Invalid("merge is already %s", st)
	}
	later, err := k.rows(ctx, EntityMerges, expr.And(expr.Eq("source_id", m["target_id"]),
		expr.Eq("status", "applied")))
	if err != nil {
		return nil, nil, err
	}
	if len(later) > 0 {
		return nil, nil, fault.Invalid("the entity this was merged into has itself been merged since: undo that " +
			"merge first")
	}
	s, err := k.get(ctx, Entities, store.Str(m, "source_id"))
	return m, s, err
}

// restore gives the source back what a merge moved. s is the source as it is now.
func (k *Knowledge) restore(ctx context.Context, m, s store.Row) error {
	src, dst, mv := store.Str(m, "source_id"), store.Str(m, "target_id"), store.Map(m, "moved")
	merges, err := k.rows(ctx, EntityMerges, nil)
	if err != nil {
		return err
	}
	if err := k.unfold(ctx, m); err != nil {
		return err
	}
	if _, err := k.update(ctx, Entities, expr.Eq("id", src), store.Row{"merged_into": nil,
		"status": cmp.Or(store.Str(mv, "source_status"), "active")}); err != nil {
		return err
	}
	if err := k.restoreTarget(ctx, m, s, merges); err != nil {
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

// restoreTarget takes from the target the names and the lock that only this merge gave it.
func (k *Knowledge) restoreTarget(ctx context.Context, m, s store.Row, merges []store.Row) error {
	d, err := k.get(ctx, Entities, store.Str(m, "target_id"))
	if err != nil || d == nil {
		return err
	}
	kept, lockedByOther, err := k.keptBy(ctx, m, merges)
	if err != nil {
		return err
	}
	mine := namesOf(s)
	names := slices.DeleteFunc(aliasesOf(d), func(n string) bool { return slices.Contains(mine, n) && !kept[n] })
	vals := store.Row{"aliases": basic.Anys(names)}
	if store.Str(m, "author_kind") == "human" && !store.Bool(store.Map(m, "moved"), "target_locked") && !lockedByOther {
		keep, err := k.lockedSince(ctx, m)
		if err != nil {
			return err
		}
		vals["locked"] = keep
	}
	_, err = k.update(ctx, Entities, expr.Eq("id", d["id"]), vals)
	return err
}

// keptBy lists the names the target of a merge has without that merge: those it had before, and those that the other
// merges into it brought. It also tells whether a person made one of these.
func (k *Knowledge) keptBy(ctx context.Context, m store.Row, merges []store.Row) (map[string]bool, bool, error) {
	kept, byPerson := map[string]bool{}, false
	for _, n := range store.Strings(store.Map(m, "moved"), "target_aliases") {
		kept[n] = true
	}
	var brought []string
	for _, o := range merges {
		if o["id"] == m["id"] || o["target_id"] != m["target_id"] {
			continue
		}
		e, err := k.get(ctx, Entities, store.Str(o, "source_id"))
		if err != nil {
			return nil, false, err
		}
		if store.Str(o, "status") == "applied" {
			byPerson = byPerson || store.Str(o, "author_kind") == "human"
			brought = append(brought, namesOf(e)...)
			continue
		}
		before := store.Strings(store.Map(o, "moved"), "target_aliases")
		for _, n := range namesOf(e) {
			if !slices.Contains(before, n) {
				delete(kept, n)
			}
		}
	}
	for _, n := range brought {
		kept[n] = true
	}
	return kept, byPerson, nil
}

// lockedSince tells whether a person locked the target of a merge in another way than by merging: they accepted the
// entity, or gave it another class after the merge.
func (k *Knowledge) lockedSince(ctx context.Context, m store.Row) (bool, error) {
	dst := store.Str(m, "target_id")
	tags, err := k.review.Tags(ctx)
	if err != nil || tags[dst] == "ACCEPTED" {
		return err == nil, err
	}
	n, err := k.st.Count(ctx, Oplog, expr.And(expr.InField("op", "id", dst), expr.InField("op", "op", "retype_entity"),
		expr.Ge("created_at", m["created_at"])))
	return n > 0, err
}

// foldState is what a fold can change on the surviving fact, in parts that are restored on their own.
func foldState(a store.Row) map[string]any {
	f := store.Map(a, "features")
	return map[string]any{
		"period": map[string]any{"valid_from": a["valid_from"], "valid_to": a["valid_to"], "status": a["status"],
			"end_source": f["end_source"], "kept_end": f["kept_end"]},
		"confidence": map[string]any{"confidence": a["confidence"]},
		"support":    map[string]any{"support": f["support"]},
	}
}

// unfold takes apart the facts that this merge folded, and those that anything folded since across the line between
// the source's facts and the target's: a later merge, or the duplicate pass.
func (k *Knowledge) unfold(ctx context.Context, m store.Row) error {
	mv, dst := store.Map(m, "moved"), store.Str(m, "target_id")
	mine := map[string]bool{}
	for _, id := range append(store.Strings(mv, "subjects"), store.Strings(mv, "objects")...) {
		mine[id] = true
	}
	facts, err := k.rows(ctx, Assertions, expr.Or(expr.Eq("subject_id", dst), expr.Eq("object_id", dst)))
	if err != nil || len(facts) == 0 {
		return err
	}
	folds, err := k.st.Rows(ctx, factFolds, store.Query{Where: expr.In("survivor_id", idsOf(facts)...),
		Order: []expr.Order{expr.Desc("seq")}})
	if err != nil {
		return err
	}
	made := store.Strings(mv, "folds")
	for _, f := range folds {
		own, survivor := slices.Contains(made, fmt.Sprint(store.Int(f, "seq"))), store.Str(f, "survivor_id")
		if err := k.unfoldOne(ctx, store.Map(f, "undo"), func(loser string) bool {
			return own || mine[loser] != mine[survivor]
		}); err != nil {
			return err
		}
	}
	return nil
}

// unfoldOne takes the wanted losers out of a surviving fact again, each with its status and evidence. When none is
// left in it, the survivor gets back the period, confidence and support it had, unless they changed since.
func (k *Knowledge) unfoldOne(ctx context.Context, f map[string]any, wanted func(string) bool) error {
	all, out := true, map[string]bool{}
	for _, x := range store.List(f, "losers") {
		l, _ := x.(map[string]any)
		id := store.Str(l, "id")
		a, err := k.get(ctx, Assertions, id)
		if err != nil {
			return err
		}
		if a == nil || store.Str(a, "status") != "merged" || store.Str(a, "merged_into") != store.Str(f, "survivor") {
			continue
		}
		if !wanted(id) {
			all = false
			continue
		}
		if err := k.bringBack(ctx, l); err != nil {
			return err
		}
		out[id] = true
	}
	if len(out) == 0 {
		return nil
	}
	return k.restoreSurvivor(ctx, f, out, all)
}

// bringBack makes a folded fact its own again.
func (k *Knowledge) bringBack(ctx context.Context, l map[string]any) error {
	id, status := store.Str(l, "id"), store.Str(l, "status")
	holder, err := k.factNow(ctx, id)
	if err != nil {
		return err
	}
	for _, x := range store.List(l, "evidence") {
		e, _ := x.(map[string]any)
		if err := k.evidenceBack(ctx, id, store.Str(holder, "id"), e); err != nil {
			return err
		}
	}
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), store.Row{"status": status,
		"merged_into": nil}); err != nil {
		return err
	}
	gone, err := k.sourceGone(ctx, id, len(store.List(l, "evidence")))
	if err != nil || gone || status != "pending" {
		return err
	}
	return k.askAgain(ctx, id)
}

// evidenceBack gives a fact back a piece of its evidence from the fact that holds it now. Evidence that was dropped,
// because the survivor had the same passage, is made again with the words of that passage. When its source was deleted
// since, nothing comes back, and what went back to another fact already stays there.
func (k *Knowledge) evidenceBack(ctx context.Context, id, holder string, x map[string]any) error {
	now, err := k.get(ctx, Evidence, store.Str(x, "id"))
	if err != nil {
		return err
	}
	if now != nil {
		_, err := k.update(ctx, Evidence, expr.And(expr.Eq("id", x["id"]), expr.Eq("target_id", holder)),
			store.Row{"target_id": id})
		return err
	}
	same, err := k.rows(ctx, Evidence, expr.And(expr.Eq("doc_id", x["doc_id"]), expr.Eq("start", x["start"]),
		expr.Eq("end", x["end"])))
	if err != nil || len(same) == 0 {
		return err
	}
	e := store.Row{"id": x["id"], "target_id": id}
	for _, c := range []string{"target_kind", "doc_id", "revision", "start", "end", "quote", "speaker", "context"} {
		e[c] = same[0][c]
	}
	_, err = k.insert(ctx, Evidence, e)
	return err
}

// sourceGone retracts a fact taken out of a fold that had evidence and has none now, because its source was deleted
// in the meantime. It tells whether it did.
func (k *Knowledge) sourceGone(ctx context.Context, id string, had int) (bool, error) {
	if had == 0 {
		return false, nil
	}
	left, err := k.st.Count(ctx, Evidence, expr.Eq("target_id", id))
	if err != nil || left > 0 {
		return false, err
	}
	n, err := k.update(ctx, Assertions, expr.And(expr.Eq("id", id), expr.Eq("locked", false),
		expr.In("status", dedupeLive...)), store.Row{"status": "retracted"})
	return n > 0, err
}

// askAgain opens the last review item of a fact that waits again, which the fold had closed.
func (k *Knowledge) askAgain(ctx context.Context, id string) error {
	items, err := k.review.Items(ctx, "")
	if err != nil {
		return err
	}
	var last *Item
	for i, it := range items {
		if it.TargetID != id || it.Kind == "contradiction" {
			continue
		}
		if it.Status == "open" {
			return nil
		}
		last = &items[i]
	}
	if last == nil || last.Status != "superseded" {
		return nil
	}
	_, err = k.review.AddItem(ctx, Item{Kind: last.Kind, TargetID: id, Payload: last.Payload, Status: "open",
		Priority: last.Priority, Confidence: last.Confidence})
	return err
}

// restoreSurvivor updates a surviving fact after facts left it. all says that none is left in it.
func (k *Knowledge) restoreSurvivor(ctx context.Context, f map[string]any, out map[string]bool, all bool) error {
	id := store.Str(f, "survivor")
	a, err := k.get(ctx, Assertions, id)
	if err != nil || a == nil {
		return err
	}
	feats := store.MapCopy(a, "features")
	from := slices.DeleteFunc(store.Strings(feats, "merged_from"), func(x string) bool { return out[x] })
	feats["merged_from"] = basic.Anys(from)
	if len(from) == 0 {
		delete(feats, "merged_from")
	}
	evs, err := k.EvidenceFor(ctx, id)
	if err != nil {
		return err
	}
	vals := store.Row{"features": feats}
	putBack(foldState(a), f, all, vals)
	if all && vals["support"] != nil {
		feats["support"] = vals["support"]
	} else if len(evs) > 0 {
		feats["support"] = len(evs)
	}
	delete(vals, "support")
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), vals); err != nil {
		return err
	}
	_, err = k.sourceGone(ctx, id, int(store.Int(f, "own_evidence")))
	return err
}

// keepApart writes the cannot-link rules of an undone merge and turns off a must-link that would join them again.
func (k *Knowledge) keepApart(ctx context.Context, s store.Row, dst, reviewer string) error {
	d, err := k.get(ctx, Entities, dst)
	if err != nil || s == nil || d == nil {
		return err
	}
	src := store.Str(s, "id")
	for _, p := range [][2]string{{store.Str(s, "name"), dst}, {store.Str(d, "name"), src}} {
		if _, err := k.review.AddRule(ctx, "cannot_link", map[string]any{"a": textutil.EntityKey(p[0]), "b": p[1]},
			reviewer, "review"); err != nil {
			return err
		}
	}
	rules, err := k.review.ActiveRules(ctx, "must_link")
	if err != nil {
		return err
	}
	keys := map[string]bool{}
	for _, n := range namesOf(s) {
		keys[textutil.EntityKey(n)] = true
	}
	for _, r := range rules {
		if store.Str(r.Payload, "entity_id") == dst && keys[textutil.EntityKey(store.Str(r.Payload, "name"))] {
			if err := k.review.DeactivateRule(ctx, r.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// putBack sets in vals the parts of a survivor that are still as the fold left them to what they were before it.
func putBack(now store.Row, f map[string]any, all bool, vals store.Row) {
	before, after := store.Map(f, "before"), store.Map(f, "after")
	feats := store.Map(vals, "features")
	for _, part := range []string{"period", "confidence", "support"} {
		if !all || !reflect.DeepEqual(store.Normalize(now[part]), store.Normalize(after[part])) {
			continue
		}
		for c, v := range store.Map(before, part) {
			switch {
			case c != "end_source" && c != "kept_end":
				vals[c] = v
			case v == nil:
				delete(feats, c)
			default:
				feats[c] = v
			}
		}
	}
}
