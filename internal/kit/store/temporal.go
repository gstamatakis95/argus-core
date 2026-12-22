// The read side of the version log (the port of bitemporal.Temporal): snapshot at a point, one thing over time,
// range scans, what was learned in a window, diffs between two points, the extent of both axes and the
// structural invariants the evaluations check. Nothing here writes.

package store

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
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

// versions reads the version log.
func (s *Store) versions(ctx context.Context, where expr.Expr, order []expr.Order, limit int) ([]Row, error) {
	if len(order) == 0 {
		order = []expr.Order{expr.Asc("tx_from")}
	}
	return s.liveRows(ctx, Versions, Query{Where: where, Order: order, Limit: limit})
}

// Snapshot returns the versions of a kind believed at txAt and, when validFilter and validAt are set, true then.
func (s *Store) Snapshot(ctx context.Context, kind, validAt, txAt string, validFilter bool) ([]Row, error) {
	w := expr.And(expr.Eq("kind", kind), txClause(txAt))
	if validAt != "" && validFilter {
		w = expr.And(w, validClause(validAt))
	}
	return s.versions(ctx, w, []expr.Order{expr.Asc("id"), expr.Asc("tx_from")}, 0)
}

// SnapshotSQL is the statement behind Snapshot with its values written in, for people to read; it is never run.
func (s *Store) SnapshotSQL(kind, validAt, txAt string) string {
	var args []any
	q := Query{Where: expr.And(expr.Eq("kind", kind), txClause(txAt), validClause(validAt)),
		Order: []expr.Order{expr.Asc("id"), expr.Asc("tx_from")}}
	sql := s.selectSQL(Versions, q, &args)
	for i := len(args); i > 0; i-- {
		lit := "'" + strings.ReplaceAll(fmt.Sprint(args[i-1]), "'", "''") + "'"
		sql = strings.ReplaceAll(sql, fmt.Sprintf("$%d", i), lit)
	}
	return sql
}

// VersionAt returns the latest version of one thing believed at txAt, or nil.
func (s *Store) VersionAt(ctx context.Context, kind, id, txAt string) (Row, error) {
	rows, err := s.versions(ctx, expr.And(expr.Eq("kind", kind), expr.Eq("id", id), txClause(txAt)), nil, 0)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[len(rows)-1], nil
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
		ch := ChangedFields(before, Map(v, "data"))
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

// Window bounds a range scan; empty bounds do not restrict.
type Window struct {
	Kind      string
	ValidFrom string
	ValidTo   string
	TxFrom    string
	TxTo      string
	Limit     int
}

// Range returns versions whose valid interval overlaps [ValidFrom, ValidTo) and whose belief interval overlaps
// [TxFrom, TxTo).
func (s *Store) Range(ctx context.Context, w Window) ([]Row, error) {
	var parts []expr.Expr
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
	return s.versions(ctx, expr.And(parts...), order, limitOr(w.Limit, 5000))
}

// Learned returns the versions that began in a window of transaction time: what was discovered or corrected.
func (s *Store) Learned(ctx context.Context, kind, txFrom, txTo string, limit int) ([]Row, error) {
	var parts []expr.Expr
	if kind != "" {
		parts = append(parts, expr.Eq("kind", kind))
	}
	if txFrom != "" {
		parts = append(parts, expr.Ge("tx_from", txFrom))
	}
	if txTo != "" {
		parts = append(parts, expr.Lt("tx_from", txTo))
	}
	return s.versions(ctx, expr.And(parts...), []expr.Order{expr.Asc("tx_from"), expr.Asc("vid")}, limitOr(limit, 2000))
}

// limitOr returns n, or def when n is not positive.
func limitOr(n, def int) int {
	if n > 0 {
		return n
	}
	return def
}

// Diff is what differs between two points: things added, removed and changed (with the changed fields).
type Diff struct {
	Added   []Row `json:"added"`
	Removed []Row `json:"removed"`
	Changed []Row `json:"changed"`
}

// DiffPoints compares the snapshots of a kind at two points.
func (s *Store) DiffPoints(ctx context.Context, kind string, a, b bitemporal.Point, validFilter bool) (Diff, error) {
	sa, err := s.Snapshot(ctx, kind, a.ValidAt, a.TxAt, validFilter && a.ValidAt != "")
	if err != nil {
		return Diff{}, err
	}
	sb, err := s.Snapshot(ctx, kind, b.ValidAt, b.TxAt, validFilter && b.ValidAt != "")
	if err != nil {
		return Diff{}, err
	}
	ia, ib := byID(sa), byID(sb)
	out := Diff{Added: []Row{}, Removed: []Row{}, Changed: []Row{}}
	for _, v := range sb {
		old, ok := ia[Str(v, "id")]
		switch {
		case !ok:
			out.Added = append(out.Added, v)
		case Str(old, "vid") != Str(v, "vid"):
			if ch := changeOf(old, v); ch != nil {
				out.Changed = append(out.Changed, ch)
			}
		}
	}
	for _, v := range sa {
		if _, ok := ib[Str(v, "id")]; !ok {
			out.Removed = append(out.Removed, v)
		}
	}
	return out, nil
}

// byID indexes versions by thing id, later ones winning.
func byID(vs []Row) map[string]Row {
	out := map[string]Row{}
	for _, v := range vs {
		out[Str(v, "id")] = v
	}
	return out
}

// changeOf describes how a thing moved between two versions, or nil when nothing differs.
func changeOf(a, b Row) Row {
	ch := ChangedFields(Map(a, "data"), Map(b, "data"))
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

// ChangedFields lists the fields whose values differ between two states, in field order.
func ChangedFields(a, b map[string]any) map[string]any {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	out := map[string]any{}
	for _, k := range sortedKeys(keys) {
		if !reflect.DeepEqual(a[k], b[k]) {
			out[k] = bitemporal.Change{From: a[k], To: b[k]}
		}
	}
	return out
}

// Invariants are the structural rules of the model, each with the violations found (empty means it holds):
// well_formed (from before to on both axes), tx_chain (two versions of one thing believed at the same time
// never overlap in valid time) and projection (the live tables equal the open versions).
func (s *Store) Invariants(ctx context.Context, tables ...*Table) (map[string][]string, error) {
	bad := map[string][]string{"well_formed": {}, "tx_chain": {}, "projection": {}}
	rows, err := s.versions(ctx, nil, []expr.Order{expr.Asc("kind"), expr.Asc("id"), expr.Asc("tx_from")}, 0)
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
		base[toString(r[t.KeyCol()])] = Clean(t, r, nil)
	}
	ids := map[string]bool{}
	for k := range cur {
		ids[k] = true
	}
	for k := range base {
		ids[k] = true
	}
	for _, id := range sortedKeys(ids) {
		if !reflect.DeepEqual(cur[id], base[id]) {
			bad["projection"] = append(bad["projection"], t.Name+"/"+id)
		}
	}
	return nil
}
