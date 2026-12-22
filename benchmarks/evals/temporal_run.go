// The phases of the temporal evaluation: reading in date order (intervals, closure, as-of on both axes, the past
// reproducible, append-only, diffs), other arrival orders, and people in the loop (edits kept, an effective-dated
// change, a merge, a source deletion), then the gates.

package evals

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pyrand"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// temporal is one temporal evaluation in progress.
type temporal struct {
	pe      *pipeline.Env
	h       *pipeline.Harness
	g       *pipeline.Gold
	seed    int
	calls   []Call
	accs    []string
	gold    map[[2]string][]*Interval
	res     M
	log     func(string)
	a       *trun
	edited  *trun
	steps   []step
	final   []fact
	probes  [][3]string
	ids     map[string]string
	nm      map[string]string
	lastLog map[string]string
}

// RunTemporal runs every phase and the gates. The readings of the calls (in date order, in other orders, and with a
// person editing) run at the same time.
func RunTemporal(pe *pipeline.Env, h *pipeline.Harness, seed, orders int, log func(string)) (M, error) {
	h, unusable := h.Watched()
	calls, accs, err := BuildTemporalWorld(seed, 8)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(calls, func(i, j int) bool {
		if calls[i].Date != calls[j].Date {
			return calls[i].Date < calls[j].Date
		}
		return calls[i].Ref < calls[j].Ref
	})
	g, err := LoadGold("saas_support", "")
	if err != nil {
		return nil, err
	}
	t := &temporal{pe: pe, h: h, g: g, seed: seed, calls: calls, accs: accs, gold: Knowable(calls), log: log,
		res: M{"seed": seed, "documents": len(calls), "resolver": resolverAccuracy()}}
	other := &temporal{pe: pe, h: h, g: g, seed: seed, calls: calls, accs: accs, log: log, res: M{}}
	replays := make([][]fact, orders)
	runs := []func() error{t.dateOrder, other.people}
	for k := range replays {
		runs = append(runs, func() (err error) {
			replays[k], err = t.replay(k)
			return err
		})
	}
	if err := pipeline.Parallel(runs...); err != nil {
		return nil, err
	}
	for _, f := range []func() error{t.intervals, t.asOfValid, t.bothAxes, t.diffs} {
		if err := f(); err != nil {
			return nil, err
		}
	}
	t.compareOrders(replays)
	for k, v := range other.res {
		t.res[k] = v
	}
	if err := t.invariants(other.edited); err != nil {
		return nil, err
	}
	t.res["gates"] = temporalGates(t.res)
	t.res["summary"] = gateSummary(t.res["gates"].([]M))
	unusable.Into(t.res)
	return t.res, nil
}

// dateOrder reads the calls in date order, one at a time, remembering what was believed after each.
func (t *temporal) dateOrder() error {
	a, err := newRun(t.pe, t.h, t.g)
	if err != nil {
		return err
	}
	t.a = a
	bad, prev := 0, map[string]string{}
	for i, c := range t.calls {
		if err := a.read(c); err != nil {
			return err
		}
		now, last, err := a.logState()
		if err != nil {
			return err
		}
		bad += appendOnly(prev, now)
		prev = now
		fs, err := a.facts(nil)
		if err != nil {
			return err
		}
		t.steps = append(t.steps, step{tx: last, facts: fs, n: i + 1})
	}
	t.lastLog = prev
	t.res["append_only"] = M{"versions": len(prev), "violations": bad}
	t.log(fmt.Sprintf("temporal: read %d calls in date order", len(t.calls)))
	t.final = t.steps[len(t.steps)-1].facts
	return nil
}

// wantFacts is the gold timeline as facts.
func (t *temporal) wantFacts() []fact {
	var out []fact
	for k, xs := range t.gold {
		for _, x := range xs {
			out = append(out, fact{k[0], k[1], x.V, x.From, x.To})
		}
	}
	sortFacts(out)
	return out
}

// intervals scores the final intervals and the closure of ended facts.
func (t *temporal) intervals() error {
	want := t.wantFacts()
	got, ws := factSet(t.final), factSet(want)
	exact := 0
	for f := range got {
		exact += b2i(ws[f])
	}
	t.res["intervals"] = M{"gold": len(ws), "predicted": len(got), "exact": exact,
		"precision": metrics.Round(float64(exact)/float64(max(1, len(got))), 4),
		"recall":    metrics.Round(float64(exact)/float64(max(1, len(ws))), 4),
		"missed":    factList(ws, got, 10), "spurious": factList(got, ws, 10)}
	closedGold, closedPred := map[[3]string]bool{}, map[[3]string]bool{}
	for _, f := range want {
		if f[4] != "" {
			closedGold[[3]string{f[0], f[1], f[2]}] = true
		}
	}
	for _, f := range t.final {
		if f[4] != "" {
			closedPred[[3]string{f[0], f[1], f[2]}] = true
		}
	}
	both := 0
	for k := range closedGold {
		both += b2i(closedPred[k])
	}
	t.res["closure"] = M{"precision": metrics.Round(float64(both)/float64(max(1, len(closedPred))), 4),
		"recall":      metrics.Round(float64(both)/float64(max(1, len(closedGold))), 4),
		"gold_closed": len(closedGold)}
	return nil
}

// goldKeys lists the gold timelines in a fixed order.
func (t *temporal) goldKeys() [][2]string {
	var ks [][2]string
	for k := range t.gold {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i][0]+"\x00"+ks[i][1] < ks[j][0]+"\x00"+ks[j][1] })
	return ks
}

// makeProbes picks days around every boundary of every timeline.
func (t *temporal) makeProbes() {
	for _, k := range t.goldKeys() {
		set := map[string]bool{}
		for _, x := range t.gold[k] {
			for _, b := range []string{x.From, x.To} {
				if b != "" {
					set[plus(b, -1)], set[b], set[plus(b, 1)] = true, true, true
				}
			}
		}
		var days []string
		for d := range set {
			days = append(days, d)
		}
		sort.Strings(days)
		stride := max(1, len(days)/6)
		for i := 0; i < len(days); i += stride {
			t.probes = append(t.probes, [3]string{k[0], k[1], days[i]})
		}
	}
}

// valuesOf is the set of values of a subject and property among fact data.
func valuesOf(rows []map[string]any, sid, pid string, nm map[string]string, live bool) map[string]bool {
	out := map[string]bool{}
	for _, a := range rows {
		if store.Str(a, "subject_id") != sid || store.Str(a, "property_id") != pid ||
			store.Str(a, "assertion_status") != "asserted" {
			continue
		}
		if live && !isLive(store.Str(a, "status")) || !live && store.Str(a, "status") != "committed" {
			continue
		}
		out[valueOf(a, nm)] = true
	}
	return out
}

// sameSet compares two sets of strings.
func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// asOfValid checks the as-of view along valid time, through the view every read route uses.
func (t *temporal) asOfValid() error {
	nm, err := t.a.names()
	if err != nil {
		return err
	}
	t.nm, t.ids = nm, map[string]string{}
	for id, n := range nm {
		t.ids[n] = id
	}
	t.makeProbes()
	ok, multi := 0, 0
	for _, p := range t.probes {
		ctx := store.WithView(t.a.w.Ctx, bitemporal.Point{ValidAt: p[2]})
		rows, err := t.a.w.K.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
			expr.Eq("subject_id", t.ids[p[0]]), expr.Eq("property_id", p[1]), expr.Eq("status", "committed"),
			expr.Eq("assertion_status", "asserted"))})
		if err != nil {
			return err
		}
		vals := valuesOf(datasOf(rows), t.ids[p[0]], p[1], nm, false)
		ok += b2i(sameSet(vals, valueAt(t.gold[[2]string{p[0], p[1]}], p[2])))
		multi += b2i(p[1] != "uses" && len(vals) > 1)
	}
	t.res["as_of_valid"] = M{"probes": len(t.probes), "accuracy": metrics.Round(float64(ok)/float64(max(1,
		len(t.probes))), 4)}
	t.res["one_value_at_a_time"] = M{"violations": multi}
	return nil
}

// datasOf turns rows into maps.
func datasOf(rows []store.Row) []map[string]any {
	out := make([]map[string]any, len(rows))
	copy(out, rows)
	return out
}

// bothAxes checks, at every step, what was believed then about each probe day against what the calls read by then
// justify, and that the past is reproducible.
func (t *temporal) bothAxes() error {
	st := t.a.w.K.Store()
	ok, n, repro := 0, 0, 0
	for _, s := range t.steps {
		snap, err := st.Snapshot(t.a.w.Ctx, "assertions", "", s.tx, false)
		if err != nil {
			return err
		}
		fs, err := t.a.facts(datas(snap))
		if err != nil {
			return err
		}
		repro += b2i(!sameFacts(fs, s.facts))
		if s.n%4 != 0 && s.n != len(t.calls) {
			continue
		}
		gk := Knowable(t.calls[:s.n])
		for i := 0; i < len(t.probes); i += 3 {
			p := t.probes[i]
			vs, err := st.Snapshot(t.a.w.Ctx, "assertions", p[2], s.tx, true)
			if err != nil {
				return err
			}
			vals := valuesOf(datas(vs), t.ids[p[0]], p[1], t.nm, true)
			ok += b2i(sameSet(vals, valueAt(gk[[2]string{p[0], p[1]}], p[2])))
			n++
		}
	}
	t.res["as_of_both_axes"] = M{"probes": n, "accuracy": metrics.Round(float64(ok)/float64(max(1, n)), 4)}
	t.res["past_reproducible"] = M{"steps": len(t.steps), "mismatches": repro}
	return nil
}

// diffs checks that the diff between two points turns one snapshot into the other.
func (t *temporal) diffs() error {
	rng := pyrand.New(uint64(t.seed))
	pts := make([]string, len(t.steps))
	for i, s := range t.steps {
		pts[i] = s.tx
	}
	st, pairs, bad := t.a.w.K.Store(), 0, 0
	for range 25 {
		p1 := bitemporal.Point{ValidAt: pyrand.Choice(rng, []string{"", "2026-04-01", "2026-07-15"})}
		p1.TxAt = pyrand.Choice(rng, pts)
		p2 := bitemporal.Point{ValidAt: pyrand.Choice(rng, []string{"", "2026-05-20"})}
		p2.TxAt = pyrand.Choice(rng, pts)
		d, err := st.DiffPoints(t.a.w.Ctx, "assertions", p1, p2, true)
		if err != nil {
			return err
		}
		s1, err := vidsAt(t.a, p1)
		if err != nil {
			return err
		}
		s2, err := vidsAt(t.a, p2)
		if err != nil {
			return err
		}
		for _, v := range d.Removed {
			delete(s1, store.Str(v, "id"))
		}
		for _, v := range d.Added {
			s1[store.Str(v, "id")] = store.Str(v, "vid")
		}
		for _, c := range d.Changed {
			s1[store.Str(c, "id")] = store.Str(c, "to_vid")
		}
		pairs += b2i(len(s2) > 0)
		bad += b2i(!sameMap(s1, s2))
	}
	t.res["diff_consistent"] = M{"pairs": pairs, "mismatches": bad}
	return nil
}

// vidsAt maps every fact believed at a point to its version.
func vidsAt(r *trun, p bitemporal.Point) (map[string]string, error) {
	vs, err := r.w.K.Store().Snapshot(r.w.Ctx, "assertions", p.ValidAt, p.TxAt, true)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, v := range vs {
		out[store.Str(v, "id")] = store.Str(v, "vid")
	}
	return out, nil
}

// sameMap compares two string maps.
func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// replay reads the calls in the k-th other order, the first being the reverse, and returns what is believed at the end.
func (t *temporal) replay(k int) ([]fact, error) {
	o, err := newRun(t.pe, t.h, t.g)
	if err != nil {
		return nil, err
	}
	seq := append([]Call{}, t.calls...)
	if k == 0 {
		slices.Reverse(seq)
	} else {
		pyrand.Shuffle(pyrand.New(uint64(t.seed+k+1)), seq)
	}
	for _, c := range seq {
		if err := o.read(c); err != nil {
			return nil, err
		}
	}
	return o.facts(nil)
}

// compareOrders checks that the valid-time result does not depend on the order in which sources arrive.
func (t *temporal) compareOrders(replays [][]fact) {
	differ := 0
	got := factSet(t.final)
	for k, fs := range replays {
		if !sameFacts(fs, t.final) {
			differ++
			ex, _ := t.res["order_examples"].([]any)
			t.res["order_examples"] = append(ex, M{"order": k, "only_here": factList(factSet(fs), got, 5),
				"only_in_date_order": factList(got, factSet(fs), 5)})
		}
	}
	t.res["order_invariance"] = M{"orders": len(replays), "different": differ}
	t.log(fmt.Sprintf("temporal: %d other arrival orders, %d differ", len(replays), differ))
}

// people reads half the calls, lets a person edit, reads the rest, then renames, merges and deletes a source.
func (t *temporal) people() error {
	h, err := newRun(t.pe, t.h, t.g)
	if err != nil {
		return err
	}
	t.edited = h
	half := len(t.calls) / 2
	for _, c := range t.calls[:half] {
		if err := h.read(c); err != nil {
			return err
		}
	}
	touched, err := edits(h)
	if err != nil {
		return err
	}
	for _, c := range t.calls[half:] {
		if err := h.read(c); err != nil {
			return err
		}
	}
	bad, err := overwritten(h, touched)
	if err != nil {
		return err
	}
	t.res["human_edits_kept"] = M{"facts_edited": len(touched), "overwritten_by_agent": bad}
	for _, f := range []func(*trun) error{t.rename, t.merge, t.deletion} {
		if err := f(h); err != nil {
			return err
		}
	}
	return nil
}

// edits sets the validity of six facts, accepts four and rejects three, as a person.
func edits(h *trun) ([]string, error) {
	rows, err := h.w.K.Store().Rows(h.w.Ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("status", "committed"), expr.Eq("assertion_status", "asserted")),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	var touched []string
	for i, x := range rows[:min(13, len(rows))] {
		id := store.Str(x, "id")
		switch {
		case i < 6:
			_, err = h.w.K.SetValidity(h.w.Ctx, id, "2025-12-01", "", "dana", "eval")
		case i < 10:
			_, err = h.w.Rv.Tag(h.w.Ctx, "fact", id, "ACCEPTED", "dana")
		default:
			_, err = h.w.Rv.Tag(h.w.Ctx, "fact", id, "REJECTED", "dana")
		}
		if err != nil {
			return nil, err
		}
		touched = append(touched, id)
	}
	return touched, nil
}

// guarded are the fields an agent must not change on a fact a person locked.
var guarded = []string{"valid", "valid_from", "valid_to", "status", "object_id", "value", "value_norm",
	"property_id"}

// overwritten counts agent versions that changed a guarded field after a person locked the fact.
func overwritten(h *trun, ids []string) (int, error) {
	bad := 0
	for _, id := range ids {
		vs, err := h.w.K.Store().History(h.w.Ctx, "assertions", id)
		if err != nil {
			return 0, err
		}
		locked := false
		for _, v := range vs {
			ch := store.Map(v, "changed")
			if locked && store.Str(v, "author_kind") != "human" {
				for _, k := range guarded {
					if _, ok := ch[k]; ok {
						bad++
						break
					}
				}
			}
			if store.Bool(store.Map(v, "data"), "locked") && store.Str(v, "author_kind") == "human" {
				locked = true
			}
		}
	}
	return bad, nil
}

// rename renames the first entity from a day on: the old name holds before it, the new one after.
func (t *temporal) rename(h *trun) error {
	st := h.w.K.Store()
	ents, err := st.Rows(h.w.Ctx, knowledge.Entities, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}, Limit: 1})
	if err != nil || len(ents) == 0 {
		return err
	}
	e := ents[0]
	id, name := store.Str(e, "id"), store.Str(e, "name")
	ctx := st.Acting(h.w.Ctx, "human", "dana", "renamed in the world", false)
	if _, err := st.Update(ctx, knowledge.Entities, expr.Eq("id", id), "2026-05-01",
		store.Row{"name": name + " Group"}); err != nil {
		return err
	}
	before, err := st.Get(store.WithView(h.w.Ctx, bitemporal.Point{ValidAt: "2026-04-01"}), knowledge.Entities, id)
	if err != nil {
		return err
	}
	after, err := st.Get(store.WithView(h.w.Ctx, bitemporal.Point{ValidAt: "2026-06-01"}), knowledge.Entities, id)
	if err != nil {
		return err
	}
	t.res["effective_dated_change"] = M{"ok": before != nil && after != nil && store.Str(before, "name") == name &&
		store.Str(after, "name") == name+" Group"}
	return nil
}

// merge merges two accounts: the duplicate facts it leaves must fold into one with all evidence kept.
func (t *temporal) merge(h *trun) error {
	evBefore, err := h.count(knowledge.Evidence, nil)
	if err != nil {
		return err
	}
	ents, err := h.w.ActiveEntities()
	if err != nil {
		return err
	}
	var accs []string
	for _, e := range ents {
		if containsName(t.accs, store.Str(e, "name")) && len(accs) < 2 {
			accs = append(accs, store.Str(e, "id"))
		}
	}
	if len(accs) == 2 {
		if _, err := h.w.K.MergeByPerson(h.w.Ctx, accs[1], []string{accs[0]}, "dana"); err != nil {
			return err
		}
	}
	dup, err := h.w.K.FindDuplicates(h.w.Ctx, nil)
	if err != nil {
		return err
	}
	evAfter, err := h.count(knowledge.Evidence, nil)
	if err != nil {
		return err
	}
	merged, err := h.count(knowledge.Assertions, expr.Eq("status", "merged"))
	if err != nil {
		return err
	}
	t.res["duplicates"] = M{"accounts": len(accs), "left_after_merge": len(dup), "evidence_before": evBefore,
		"evidence_after": evAfter, "merged_facts": merged}
	return nil
}

// containsName tells whether a name is listed.
func containsName(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// deletion deletes the first call's source: nothing derived only from it stays believed, and the belief before
// the deletion is intact.
func (t *temporal) deletion(h *trun) error {
	before, last, err := h.logState()
	if err != nil {
		return err
	}
	factsBefore, err := h.facts(nil)
	if err != nil {
		return err
	}
	did := h.docIDs[t.calls[0].Ref]
	out, err := h.w.Remove(did, "dana")
	if err != nil {
		return err
	}
	orphans, left, err := afterDeletion(h, did)
	if err != nil {
		return err
	}
	view := &trun{w: viewWorld(h.w, last), be: h.be}
	still, err := view.facts(nil)
	if err != nil {
		return err
	}
	docs, err := h.w.Library.Documents(view.w.Ctx, []string{did})
	if err != nil {
		return err
	}
	after, _, err := h.logState()
	if err != nil {
		return err
	}
	t.res["source_deletion"] = M{"cascade": M{"evidence": out.Evidence, "mentions": out.Mentions,
		"facts_retracted": out.FactsRetracted, "facts_kept": out.FactsKept, "facts_flagged": out.FactsFlagged,
		"entities_orphaned": out.EntitiesOrphaned, "timelines_rejoined": out.TimelinesRejoined},
		"derived_rows_left": left, "facts_without_source": orphans,
		"belief_before_deletion_intact": sameFacts(still, factsBefore) && len(docs) == 1,
		"append_only_violations":        appendOnly(before, after)}
	return nil
}

// viewWorld is a world whose reads see the store as believed at a transaction time.
func viewWorld(w *pipeline.World, tx string) *pipeline.World {
	v := *w
	v.Ctx = store.WithView(w.Ctx, bitemporal.Point{TxAt: tx})
	return &v
}

// afterDeletion counts facts left without a source and rows still pointing at the deleted document.
func afterDeletion(h *trun, did string) (int, int, error) {
	st := h.w.K.Store()
	rows, err := st.Rows(h.w.Ctx, knowledge.Assertions, store.Query{Where: expr.In("status", "committed", "pending",
		"superseded")})
	if err != nil {
		return 0, 0, err
	}
	orphans := 0
	for _, x := range rows {
		if store.Str(x, "origin") != "agent" || store.Bool(x, "locked") {
			continue
		}
		ev, err := h.w.K.EvidenceFor(h.w.Ctx, store.Str(x, "id"))
		if err != nil {
			return 0, 0, err
		}
		orphans += b2i(len(ev) == 0)
	}
	docs, err := h.w.Library.Documents(h.w.Ctx, []string{did})
	if err != nil {
		return 0, 0, err
	}
	left := len(docs)
	for _, t := range []*store.Table{knowledge.Evidence, knowledge.Mentions} {
		n, err := st.Count(h.w.Ctx, t, expr.Eq("doc_id", did))
		if err != nil {
			return 0, 0, err
		}
		left += n
	}
	return orphans, left, nil
}

// versionedTables are the knowledge tables whose current rows must equal their open versions.
var versionedTables = []*store.Table{knowledge.Entities, knowledge.Mentions, knowledge.Assertions,
	knowledge.Evidence, knowledge.EntityMerges, knowledge.FactLinks, knowledge.EntitySummaries}

// invariants checks the structural invariants of both stores, and counts versions.
func (t *temporal) invariants(h *trun) error {
	inv := M{}
	for _, x := range []struct {
		name string
		r    *trun
	}{{"date_order", t.a}, {"with_people", h}} {
		bad, err := x.r.w.K.Store().Invariants(x.r.w.Ctx, versionedTables...)
		if err != nil {
			return err
		}
		counts := M{}
		ex := M{}
		for k, v := range bad {
			counts[k] = len(v)
			if len(v) > 0 {
				ex[k] = v[:min(5, len(v))]
			}
		}
		inv[x.name] = counts
		if len(ex) > 0 {
			all, _ := t.res["invariant_examples"].(M)
			if all == nil {
				all = M{}
			}
			all[x.name] = ex
			t.res["invariant_examples"] = all
		}
	}
	t.res["invariants"] = inv
	vs, err := t.a.w.K.Store().Range(t.a.w.Ctx, store.Window{Kind: "assertions", Limit: 1 << 30})
	if err != nil {
		return err
	}
	n, err := t.a.count(knowledge.Assertions, nil)
	if err != nil {
		return err
	}
	t.res["versions"] = M{"date_order": len(t.lastLog), "per_fact": metrics.Round(float64(len(vs))/float64(max(1,
		n)), 2)}
	return nil
}

// tgate is one temporal gate.
type tgate struct {
	name, kind string
	value      any
	op         string
	thr        any
}

// measured is the value of a gate that counts mistakes, or nothing when nothing was tried that could go wrong.
func measured(tried bool, mistakes float64) any {
	if !tried {
		return nil
	}
	return mistakes
}

// brokenInvariants counts what breaks an invariant in either store, or gives nothing when one was not checked.
func brokenInvariants(r M) any {
	broken, tried := 0.0, true
	for _, store := range []string{"date_order", "with_people"} {
		counts, _ := path(r, "invariants", store).(M)
		tried = tried && len(counts) > 0
		for _, v := range counts {
			x, _ := num(v)
			broken += x
		}
	}
	return measured(tried, broken)
}

// temporalGates checks the gates of a temporal result. One without a value fails.
func temporalGates(r M) []M {
	n := func(keys ...string) float64 {
		v, _ := num(path(r, keys...))
		return v
	}
	intact := 1.0
	if path(r, "source_deletion", "belief_before_deletion_intact") == true {
		intact = 0
	}
	dated, tried := path(r, "effective_dated_change", "ok").(bool)
	lost := max(0, n("duplicates", "evidence_before")-n("duplicates", "evidence_after")-n("duplicates", "merged_facts"))
	spec := []tgate{
		{"B1 Nothing is lost: versions are only ever appended or closed", "hard",
			measured(n("append_only", "versions") > 0 && n("source_deletion", "cascade", "evidence") > 0,
				n("append_only", "violations")+n("source_deletion", "append_only_violations")), "<=", 0},
		{"B2 No point of the plane has two states (and tables equal open versions)", "hard",
			brokenInvariants(r), "<=", 0},
		{"B3 The past is reproducible: as-of at each step equals what was recorded then", "hard",
			measured(n("past_reproducible", "steps") > 0, n("past_reproducible", "mismatches")), "<=", 0},
		{"B4 Arrival order does not change the valid-time result", "hard",
			measured(n("order_invariance", "orders") > 0, n("order_invariance", "different")), "<=", 0},
		{"B5 A person's edit is never overwritten by an agent", "hard",
			measured(n("human_edits_kept", "facts_edited") > 0, n("human_edits_kept", "overwritten_by_agent")),
			"<=", 0},
		{"B6 One value at a time for single-valued properties", "hard",
			measured(n("as_of_valid", "probes") > 0, n("one_value_at_a_time", "violations")), "<=", 0},
		{"B7 Diff between two points turns one snapshot into the other", "hard",
			measured(n("diff_consistent", "pairs") > 0, n("diff_consistent", "mismatches")), "<=", 0},
		{"B8 Source deletion cascades and keeps the earlier belief", "hard",
			measured(n("source_deletion", "cascade", "evidence") > 0, n("source_deletion", "derived_rows_left")+
				n("source_deletion", "facts_without_source")+intact), "<=", 0},
		{"B9 Duplicate facts are merged with all evidence kept", "hard",
			measured(n("duplicates", "accounts") == 2, n("duplicates", "left_after_merge")+lost), "<=", 0},
		{"B10 An effective-dated change shows the old state before its day", "hard",
			measured(tried, float64(b2i(!dated))), "<=", 0},
		{"B11 Valid intervals exactly right, precision", "soft", path(r, "intervals", "precision"), ">=", 0.95},
		{"B12 Valid intervals exactly right, recall", "soft", path(r, "intervals", "recall"), ">=", 0.95},
		{"B13 As-of accuracy along valid time", "soft", path(r, "as_of_valid", "accuracy"), ">=", 0.97},
		{"B14 As-of accuracy on both axes", "soft", path(r, "as_of_both_axes", "accuracy"), ">=", 0.97},
		{"B15 Ended facts are closed, precision", "soft", path(r, "closure", "precision"), ">=", 0.95},
		{"B16 Ended facts are closed, recall", "soft", path(r, "closure", "recall"), ">=", 0.95},
		{"B17 Time expressions resolved", "soft", path(r, "resolver", "accuracy"), ">=", 0.9},
	}
	out := make([]M, len(spec))
	for i, g := range spec {
		v, has := num(g.value)
		th, _ := num(g.thr)
		out[i] = M{"gate": g.name, "kind": g.kind, "value": gateValue(g), "op": g.op, "threshold": g.thr,
			"passed": has && passes(g.op, v, th)}
	}
	return out
}

// gateValue is a gate's value: the counts of the hard gates as integers, as Python's sums are.
func gateValue(g tgate) any {
	if f, ok := g.value.(float64); ok && g.kind == "hard" {
		return int(f)
	}
	return g.value
}

// gateSummary counts passing gates, hard gates are those of kind hard.
func gateSummary(gates []M) M {
	passed, hard := 0, true
	failed := []any{}
	for _, g := range gates {
		if g["passed"] == true {
			passed++
		} else {
			failed = append(failed, g["gate"])
			if g["kind"] == "hard" {
				hard = false
			}
		}
	}
	return M{"passed": passed, "total": len(gates), "hard_gates_passed": hard, "failed": failed}
}

// TemporalMarkdown is the gate table of a temporal result.
func TemporalMarkdown(r M) string {
	var rows []string
	for _, g := range r["gates"].([]M) {
		res := "**FAIL**"
		if g["passed"] == true {
			res = "pass"
		}
		rows = append(rows, fmt.Sprintf("| %v | %v | %v | %v %v | %s |", g["gate"], g["kind"], pyNum(g["value"]),
			g["op"], g["threshold"], res))
	}
	s := r["summary"].(M)
	return fmt.Sprintf("Temporal gates: %v of %v pass (%v dated calls, seed %v, %v extra arrival orders).\n\n"+
		"| Gate | Kind | Value | Threshold | Result |\n| --- | --- | --- | --- | --- |\n%s\n", s["passed"], s["total"],
		r["documents"], r["seed"], path(r, "order_invariance", "orders"), strings.Join(rows, "\n"))
}
