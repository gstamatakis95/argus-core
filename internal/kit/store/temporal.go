// The read side of the version log: snapshot at a point, one thing over time, range scans, what was learned in a
// window, diffs between two points, the extent of both axes and the structural invariants the evaluations check.
// Nothing here writes.

package store

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
)

// txClause selects versions believed at txAt (the open ones when empty).
func txClause(txAt string) expr.Expr {
	if txAt == "" {
		return expr.IsNull("tx_to")
	}
	return expr.And(expr.Le("tx_from", txAt), expr.Or(expr.IsNull("tx_to"), expr.Gt("tx_to", txAt)))
}

// validClause selects versions true at validAt.
func validClause(validAt string) expr.Expr {
	return expr.And(expr.Or(expr.IsNull("valid_from"), expr.Le("valid_from", validAt)),
		expr.Or(expr.IsNull("valid_to"), expr.Gt("valid_to", validAt)))
}

// versions reads the version log, by default in the order it was written: a thing's slices written at one time go by
// their valid time.
func (s *Store) versions(ctx context.Context, where expr.Expr, order []expr.Order, limit int) ([]Row, error) {
	if len(order) == 0 {
		order = []expr.Order{expr.Asc("tx_from"), expr.Asc("valid_from"), expr.Asc("vid")}
	}
	return s.liveRows(ctx, Versions, Query{Where: where, Order: order, Limit: limit})
}

// Snapshot returns the versions of a kind believed at txAt and, when validFilter and validAt are set, true then.
func (s *Store) Snapshot(ctx context.Context, kind, validAt, txAt string, validFilter bool) ([]Row, error) {
	return s.snapshotOf(ctx, kind, bitemporal.Point{ValidAt: validAt, TxAt: txAt}, validFilter, nil)
}

// snapshotOf is Snapshot for the versions that a filter selects, nil for all.
func (s *Store) snapshotOf(ctx context.Context, kind string, p bitemporal.Point, validFilter bool,
	only expr.Expr) ([]Row, error) {
	w := expr.And(expr.Eq("kind", kind), txClause(p.TxAt), only)
	if p.ValidAt != "" && validFilter {
		w = expr.And(w, validClause(p.ValidAt))
	}
	return s.versions(ctx, w, []expr.Order{expr.Asc("id"), expr.Asc("tx_from"), expr.Asc("valid_from"),
		expr.Asc("vid")}, 0)
}

// ExplainSnapshot shows, for people to read, the statement behind Snapshot.
func (s *Store) ExplainSnapshot(kind, validAt, txAt string) string {
	return s.db.Explain(s.scope, Versions.Spec(), Query{Where: expr.And(expr.Eq("kind", kind), txClause(txAt),
		validClause(validAt)), Order: []expr.Order{expr.Asc("id"), expr.Asc("tx_from")}})
}

// VersionAt returns the version of one thing believed at txAt, or nil. Of several valid-time slices it is the one that
// holds now, else the latest.
func (s *Store) VersionAt(ctx context.Context, kind, id, txAt string) (Row, error) {
	rows, err := s.versions(ctx, expr.And(expr.Eq("kind", kind), expr.Eq("id", id), txClause(txAt)), nil, 0)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return currentSlices(rows)[0], nil
}

// VersionsOf returns every version of one thing, oldest belief first.
func (s *Store) VersionsOf(ctx context.Context, kind, id string) ([]Row, error) {
	return s.versions(ctx, expr.And(expr.Eq("kind", kind), expr.Eq("id", id)), nil, 0)
}

// History returns every version of one thing with the fields that changed at each step under "changed".
func (s *Store) History(ctx context.Context, kind, id string) ([]Row, error) {
	out, err := s.VersionsOf(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	var prev Row
	for _, v := range out {
		var before map[string]any
		if prev != nil {
			before = Map(prev, "data")
		}
		ch := changedFields(before, Map(v, "data"))
		moved := prev != nil && (Str(prev, "valid_from") != Str(v, "valid_from") ||
			Str(prev, "valid_to") != Str(v, "valid_to"))
		if moved {
			ch["valid"] = bitemporal.Change{From: []any{prev["valid_from"], prev["valid_to"]},
				To: []any{v["valid_from"], v["valid_to"]}}
		}
		v["changed"] = ch
		prev = v
	}
	return out, nil
}

// Window bounds a range scan, empty bounds do not restrict. Where is a further filter on the versions.
type Window struct {
	Kind      string
	ValidFrom string
	ValidTo   string
	TxFrom    string
	TxTo      string
	Where     expr.Expr
	After     Mark
	Limit     int
}

// Mark is a place in the version log in the order of (tx_from, vid), the order Range and Learned return. An atomic
// action gives many versions one tx_from, so a transaction time alone is no place to go on from: a reader that pages by
// it skips the rest of the action or reads it twice. Page with the mark of the last row of a page. The empty mark is
// the start.
type Mark struct {
	TxFrom string
	VID    string
}

// MarkOf is the place of a version.
func MarkOf(v Row) Mark {
	return Mark{TxFrom: Str(v, "tx_from"), VID: Str(v, "vid")}
}

// clause selects the versions after the mark, nil for the empty one.
func (m Mark) clause() expr.Expr {
	if m.TxFrom == "" {
		return nil
	}
	return expr.And(expr.Ge("tx_from", m.TxFrom), expr.Or(expr.Gt("tx_from", m.TxFrom), expr.Gt("vid", m.VID)))
}

// Range returns versions whose valid interval overlaps [ValidFrom, ValidTo) and whose belief interval overlaps
// [TxFrom, TxTo), in the order of their Mark. A caller that wants more than Limit asks again with After set to the
// mark of the last row.
func (s *Store) Range(ctx context.Context, w Window) ([]Row, error) {
	parts := []expr.Expr{w.After.clause(), w.Where}
	if w.Kind != "" {
		parts = append(parts, expr.Eq("kind", w.Kind))
	}
	if w.ValidTo != "" {
		parts = append(parts, expr.Or(expr.IsNull("valid_from"), expr.Lt("valid_from", w.ValidTo)))
	}
	if w.ValidFrom != "" {
		parts = append(parts, expr.Or(expr.IsNull("valid_to"), expr.Gt("valid_to", w.ValidFrom)))
	}
	if w.TxTo != "" {
		parts = append(parts, expr.Lt("tx_from", w.TxTo))
	}
	if w.TxFrom != "" {
		parts = append(parts, expr.Or(expr.IsNull("tx_to"), expr.Gt("tx_to", w.TxFrom)))
	}
	order := []expr.Order{expr.Asc("tx_from"), expr.Asc("vid")}
	return s.versions(ctx, expr.And(parts...), order, basic.LimitOr(w.Limit, 5000))
}

// Learned returns the versions that began in a window of transaction time: what was discovered or corrected. It returns
// at most limit of them (2000 when not positive), in the order of their Mark. LearnedAfter reads the next page.
func (s *Store) Learned(ctx context.Context, kind, txFrom, txTo string, limit int) ([]Row, error) {
	return s.LearnedAfter(ctx, Mark{}, kind, txFrom, txTo, limit)
}

// LearnedAfter is Learned for the versions after a mark.
func (s *Store) LearnedAfter(ctx context.Context, after Mark, kind, txFrom, txTo string, limit int) ([]Row, error) {
	parts := []expr.Expr{after.clause()}
	if kind != "" {
		parts = append(parts, expr.Eq("kind", kind))
	}
	if txFrom != "" {
		parts = append(parts, expr.Ge("tx_from", txFrom))
	}
	if txTo != "" {
		parts = append(parts, expr.Lt("tx_from", txTo))
	}
	return s.versions(ctx, expr.And(parts...), []expr.Order{expr.Asc("tx_from"), expr.Asc("vid")},
		basic.LimitOr(limit, 2000))
}

// Diff is what differs between two points: things added, removed and changed (with the changed fields).
type Diff struct {
	Added   []Row `json:"added"`
	Removed []Row `json:"removed"`
	Changed []Row `json:"changed"`
}

// DiffPoints compares the snapshots of a kind at two points, thing by thing: a thing appears at most once, whatever its
// number of valid-time slices, and not at all when both points hold the same versions of it.
func (s *Store) DiffPoints(ctx context.Context, kind string, a, b bitemporal.Point, validFilter bool) (Diff, error) {
	sa, err := s.Snapshot(ctx, kind, a.ValidAt, a.TxAt, validFilter && a.ValidAt != "")
	if err != nil {
		return Diff{}, err
	}
	sb, err := s.Snapshot(ctx, kind, b.ValidAt, b.TxAt, validFilter && b.ValidAt != "")
	if err != nil {
		return Diff{}, err
	}
	ida, was := byID(sa)
	idb, is := byID(sb)
	out := Diff{Added: []Row{}, Removed: []Row{}, Changed: []Row{}}
	for _, id := range idb {
		if was[id] == nil {
			out.Added = append(out.Added, currentSlices(is[id])[0])
		} else if ch := changeOfThing(was[id], is[id]); ch != nil {
			out.Changed = append(out.Changed, ch)
		}
	}
	for _, id := range ida {
		if is[id] == nil {
			out.Removed = append(out.Removed, currentSlices(was[id])[0])
		}
	}
	return out, nil
}

// byID groups versions by thing, and lists the things in the order they come.
func byID(vs []Row) ([]string, map[string][]Row) {
	var ids []string
	out := map[string][]Row{}
	for _, v := range vs {
		id := Str(v, "id")
		if out[id] == nil {
			ids = append(ids, id)
		}
		out[id] = append(out[id], v)
	}
	return ids, out
}

// changeOfThing describes how a thing moved between two sets of slices, or nil when it did not. It compares the slices
// that hold now, or when those are the same version, the latest ones that only one side has.
func changeOfThing(was, is []Row) Row {
	a, b := currentSlices(was)[0], currentSlices(is)[0]
	if Str(a, "vid") == Str(b, "vid") {
		gone, came := without(was, is), without(is, was)
		if len(gone) == 0 && len(came) == 0 {
			return nil
		}
		if len(gone) > 0 {
			a = gone[len(gone)-1]
		}
		if len(came) > 0 {
			b = came[len(came)-1]
		}
	}
	return changeOf(a, b)
}

// without lists the versions of vs that are not among others.
func without(vs, others []Row) []Row {
	have := map[string]bool{}
	for _, o := range others {
		have[Str(o, "vid")] = true
	}
	var out []Row
	for _, v := range vs {
		if !have[Str(v, "vid")] {
			out = append(out, v)
		}
	}
	return out
}

// changeOf describes how a thing moved between two versions, or nil when nothing differs.
func changeOf(a, b Row) Row {
	ch := changedFields(Map(a, "data"), Map(b, "data"))
	if Str(a, "valid_from") != Str(b, "valid_from") || Str(a, "valid_to") != Str(b, "valid_to") {
		ch["valid"] = bitemporal.Change{From: []any{a["valid_from"], a["valid_to"]},
			To: []any{b["valid_from"], b["valid_to"]}}
	}
	if len(ch) == 0 {
		return nil
	}
	return Row{"id": b["id"], "from_vid": a["vid"], "to_vid": b["vid"], "fields": ch, "data": b["data"],
		"author_kind": b["author_kind"], "author": b["author"], "reason": b["reason"]}
}

// changedFields lists the fields whose values differ between two states, in field order.
func changedFields(a, b map[string]any) map[string]any {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	out := map[string]any{}
	for _, k := range basic.SortedKeys(keys) {
		if !reflect.DeepEqual(a[k], b[k]) {
			out[k] = bitemporal.Change{From: a[k], To: b[k]}
		}
	}
	return out
}

// Invariants are the structural rules of the model, each with the violations found (empty means it holds):
// well_formed (from before to on both axes), tx_chain (two versions of one thing believed at the same time
// never overlap in valid time) and projection (the live tables equal the open versions). The first two need the times
// of the versions only, so the states of the closed ones, most of the log, are not read.
func (s *Store) Invariants(ctx context.Context, tables ...*Table) (map[string][]string, error) {
	bad := map[string][]string{"well_formed": {}, "tx_chain": {}, "projection": {}}
	rows, err := s.liveRows(ctx, Versions, Query{Cols: []string{"vid", "kind", "id", "tx_from", "tx_to", "valid_from",
		"valid_to"}, Order: []expr.Order{expr.Asc("kind"), expr.Asc("id"), expr.Asc("tx_from")}})
	if err != nil {
		return nil, err
	}
	checkChains(rows, bad)
	for _, t := range tables {
		if err := s.checkProjection(ctx, t, bad); err != nil {
			return nil, err
		}
	}
	return bad, nil
}

// checkChains finds malformed intervals and overlapping beliefs.
func checkChains(rows []Row, bad map[string][]string) {
	live := map[[2]string][]Row{}
	for _, r := range rows {
		vid := Str(r, "vid")
		if to := Str(r, "tx_to"); to != "" && Str(r, "tx_from") > to {
			bad["well_formed"] = append(bad["well_formed"], fmt.Sprintf("%s: tx %s > %s", vid, Str(r, "tx_from"), to))
		}
		if f, t := Str(r, "valid_from"), Str(r, "valid_to"); f != "" && t != "" && f > t {
			bad["well_formed"] = append(bad["well_formed"], fmt.Sprintf("%s: valid %s > %s", vid, f, t))
		}
		k := [2]string{Str(r, "kind"), Str(r, "id")}
		var mine []Row
		for _, x := range live[k] {
			if Str(x, "tx_to") == "" || Str(x, "tx_to") > Str(r, "tx_from") {
				mine = append(mine, x)
			}
		}
		for _, x := range mine {
			if bitemporal.Overlaps(Str(x, "valid_from"), Str(x, "valid_to"), Str(r, "valid_from"), Str(r, "valid_to")) {
				bad["tx_chain"] = append(bad["tx_chain"], fmt.Sprintf("%v: %s and %s are both believed at %s for "+
					"overlapping valid time", k, Str(x, "vid"), vid, Str(r, "tx_from")))
			}
		}
		live[k] = append(mine, r)
	}
}

// checkProjection compares a live table with the open versions of its kind.
func (s *Store) checkProjection(ctx context.Context, t *Table, bad map[string][]string) error {
	vs, err := s.Snapshot(ctx, t.Name, "", "", false)
	if err != nil {
		return err
	}
	sort.SliceStable(vs, func(i, j int) bool {
		return bitemporal.Lo(Str(vs[i], "valid_from")) < bitemporal.Lo(Str(vs[j], "valid_from"))
	})
	cur := map[string]map[string]any{}
	for _, v := range vs {
		cur[Str(v, "id")] = Map(v, "data")
	}
	live, err := s.liveRows(ctx, t, Query{})
	if err != nil {
		return err
	}
	base := map[string]map[string]any{}
	for _, r := range live {
		base[toString(r[t.KeyCol()])] = clean(t, r, nil)
	}
	ids := map[string]bool{}
	for k := range cur {
		ids[k] = true
	}
	for k := range base {
		ids[k] = true
	}
	for _, id := range basic.SortedKeys(ids) {
		if !agree(cur[id], base[id]) {
			bad["projection"] = append(bad["projection"], t.Name+"/"+id)
		}
	}
	return nil
}

// agree tells whether a version says what the live row says. A version from before a column was added has no value for
// it, which counts as null, and one from before a column was dropped may still have it.
func agree(version, live map[string]any) bool {
	if version == nil || live == nil {
		return false
	}
	for col, v := range live {
		if !reflect.DeepEqual(version[col], v) {
			return false
		}
	}
	return true
}

// WhileRun makes a run valid for as long as it ran, by its columns started_at and finished_at.
func WhileRun(_ context.Context, _ *Store, r Row, tx string) (from, to string) {
	return cmp.Or(Str(r, "started_at"), tx), Str(r, "finished_at")
}
