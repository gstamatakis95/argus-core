// Tier 5 (reviewer_sim.review_batch and run_review_sim): human correction effort measured with an oracle reviewer
// that knows the gold answer and drives the real review API. Two arms see the same document batches: control
// (no human: the proposal is auto-accepted and nothing is corrected) and treated (the schema proposal is reviewed
// once, then every batch of facts is corrected).

package pipeline

import (
	"maps"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// stateFacts is reviewer_sim._state: each live fact once, in gold ids, in the order the documents cite them.
func stateFacts(w *World, g *Gold, loc *LocatedSet, cfg Config, emb *embedCache) ([]PredFact, error) {
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	ls, err := buildAlignment(w, o, g, loc, cfg, emb)
	if err != nil {
		return nil, err
	}
	byDoc, order, err := predTriplesOrdered(w, o, ls.al, ls.link)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []PredFact
	for _, d := range order {
		for _, p := range byDoc[d] {
			if !seen[p.ID] {
				seen[p.ID] = true
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// batchState is one oracle pass in progress.
type batchState struct {
	w       *World
	apply   bool
	allGold map[t3]map[string]bool
	items   map[string]store.Row
	cost    int
	kinds   map[string]int
	buckets map[string][]bool
	confs   []float64
	oks     []bool
}

// openItems are the open fact review items by target, the last one of each.
func openItems(w *World) (map[string]store.Row, error) {
	rows, err := w.Rv.Store().Rows(w.Ctx, review.Items, store.Query{Where: expr.Eq("status", "open"),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := map[string]store.Row{}
	for _, it := range rows {
		switch store.Str(it, "kind") {
		case "assertion", "audit", "conflict", "violation":
			out[store.Str(it, "target_id")] = it
		}
	}
	return out, nil
}

// reviewBatch is the oracle pass over the facts proposed for one batch of documents, apply=false only measures.
// It returns the batch report, the fact ids seen and the confidence and verdict of each new fact.
func reviewBatch(w *World, g *Gold, loc *LocatedSet, batch []string, seenBefore map[string]bool, cfg Config,
	emb *embedCache, apply bool) (M, map[string]bool, *batchState, error) {
	facts, err := stateFacts(w, g, loc, cfg, emb)
	if err != nil {
		return nil, nil, nil, err
	}
	b := &batchState{w: w, apply: apply, allGold: map[t3]map[string]bool{}, kinds: map[string]int{},
		buckets: map[string][]bool{}}
	for _, v := range loc.all() {
		for _, f := range v.Facts {
			k := t3{f.S, f.P, f.O}
			if b.allGold[k] == nil {
				b.allGold[k] = map[string]bool{}
			}
			b.allGold[k][f.Status] = true
		}
	}
	if b.items, err = openItems(w); err != nil {
		return nil, nil, nil, err
	}
	n := 0
	for _, p := range facts {
		if seenBefore[p.ID] {
			continue
		}
		n++
		if err := b.judge(p); err != nil {
			return nil, nil, nil, err
		}
	}
	seen := map[string]bool{}
	for _, p := range facts {
		seen[p.ID] = true
	}
	missing := missingFacts(facts, loc, batch)
	b.kinds["add"] += missing
	b.cost += weights["add"] * missing
	return b.report(n, missing), seen, b, nil
}

// missingFacts counts what the gold asserts for a batch of documents and nobody proposed.
func missingFacts(facts []PredFact, loc *LocatedSet, batch []string) int {
	have := map[t3]bool{}
	for _, p := range facts {
		if p.Status == "asserted" {
			have[t3{p.S, p.P, p.O}] = true
		}
	}
	missing := map[t3]bool{}
	for _, gid := range batch {
		for _, f := range loc.By[gid].Facts {
			if k := (t3{f.S, f.P, f.O}); f.Status == "asserted" && !have[k] {
				missing[k] = true
			}
		}
	}
	return len(missing)
}

// judge checks one new fact against the gold and, when applying, corrects it through the review API.
func (b *batchState) judge(p PredFact) error {
	key := t3{p.S, p.P, p.O}
	ok := b.allGold[key][p.Status]
	bk := bucket(p.Confidence)
	b.buckets[bk] = append(b.buckets[bk], ok)
	b.confs, b.oks = append(b.confs, p.Confidence), append(b.oks, ok)
	it, queued := b.items[p.ID]
	if ok {
		if b.apply && queued {
			_, _, err := b.w.Rv.DecideItem(b.w.Ctx, store.Str(it, "id"), "accept", reviewer, "", review.EditIn{})
			return err
		}
		return nil
	}
	_, fixable := b.allGold[key]
	if fixable {
		b.kinds["edit_status"]++
		b.cost += weights["rename"]
	} else {
		b.kinds["delete"]++
		b.cost += weights["delete"]
	}
	if !b.apply {
		return nil
	}
	return b.correct(p.ID, key, fixable, it, queued)
}

// correct edits a fact's assertion status or rejects it, through its review item when one is open.
func (b *batchState) correct(id string, key t3, fixable bool, it store.Row, queued bool) error {
	kg := review.KnowledgeGraph{K: b.w.K}
	if fixable {
		st := basic.SortedKeys(b.allGold[key])[0]
		edit := knowledge.FactEdit{AssertionStatus: st}
		if queued {
			_, _, err := b.w.Rv.DecideItem(b.w.Ctx, store.Str(it, "id"), "edit", reviewer, "other",
				review.EditIn{Fact: edit})
			return err
		}
		_, err := kg.EditFact(b.w.Ctx, id, edit, reviewer, "other")
		return err
	}
	if queued {
		_, _, err := b.w.Rv.DecideItem(b.w.Ctx, store.Str(it, "id"), "reject", reviewer, "hallucinated",
			review.EditIn{})
		return err
	}
	return kg.RejectFact(b.w.Ctx, id, reviewer, "hallucinated", "")
}

// report is the batch's figures.
func (b *batchState) report(n, missing int) M {
	edits := M{}
	for k, v := range b.kinds {
		edits[k] = v
	}
	out := M{"proposed": n, "cost": b.cost, "wec_at_100": nil, "wrong": b.kinds["delete"] + b.kinds["edit_status"],
		"missing": missing, "acceptance_rate": nil, "edits_by_type": edits}
	if n > 0 {
		acc := 0
		for _, ok := range b.oks {
			acc += metrics.Int(ok)
		}
		out["wec_at_100"] = metrics.Round(100*float64(b.cost)/float64(n), 2)
		out["acceptance_rate"] = metrics.Round(float64(acc)/float64(n), 4)
	}
	return out
}

// structuralFields are the fields whose change counts as churn.
var structuralFields = map[string]bool{"label": true, "parent": true, "domain": true, "range": true, "status": true,
	"merged_into": true, "kind": true}

// churn is how much of the schema before moved in the schema after.
func churn(before, after *registry.Ontology) M {
	d := registry.Diff(before, after)
	pre := map[string]bool{}
	for _, c := range before.ActiveClasses() {
		pre[c.ID] = true
	}
	for _, p := range before.ActiveProperties("") {
		pre[p.ID] = true
	}
	touched := map[string]bool{}
	for _, c := range d.Changed {
		for _, f := range c.Fields {
			if structuralFields[f.Field] && pre[c.ID] {
				touched[c.ID] = true
			}
		}
	}
	for _, c := range d.Removed {
		if pre[c.ID] {
			touched[c.ID] = true
		}
	}
	out := M{"elements_before": len(pre), "changed": len(touched), "added": len(d.Added), "churn": 0.0}
	if len(pre) > 0 {
		out["churn"] = metrics.Round(float64(len(touched))/float64(len(pre)), 4)
	}
	return out
}

// lockSnap is a human-touched element's label, parent, domain and range.
type lockSnap [4]string

// snapOf is an element's lock snapshot.
func snapOf(el registry.Element) lockSnap {
	switch e := el.(type) {
	case *registry.ClassDef:
		p := "\x00"
		if e.Parent != nil {
			p = *e.Parent
		}
		return lockSnap{e.Label, p, "\x00", "\x00"}
	case *registry.PropertyDef:
		return lockSnap{e.Label, "\x00", e.Domain, e.Range}
	}
	return lockSnap{}
}

// lockedSnapshot is every accepted, locked element of an ontology.
func lockedSnapshot(o *registry.Ontology) map[string]lockSnap {
	out := map[string]lockSnap{}
	for _, c := range o.Classes {
		if c.Locked && c.Status == "accepted" {
			out[c.ID] = snapOf(c)
		}
	}
	for _, p := range o.Properties {
		if p.Locked && p.Status == "accepted" {
			out[p.ID] = snapOf(p)
		}
	}
	return out
}

// arm is one arm of the simulation in progress.
type arm struct {
	h       *Harness
	name    string
	g       *Gold
	cfg     Config
	emb     *embedCache
	omap    map[omapKey]omapVal
	w       *World
	be      extraction.Backend
	loc     *LocatedSet
	schema  M
	locked  map[string]lockSnap
	curve   []any
	agg     map[string][2]int
	later   [2][]any
	blocked int
}

// treated tells whether a human reviews in this arm.
func (a *arm) treated() bool {
	return a.name == "treated"
}

// firstBatch is the review of the live schema after the first batch, and the locked snapshot.
func (a *arm) firstBatch(stats M, csID string, ids []string) error {
	a.schema["facts_available_before_any_review"] = intOf(stats["committed"])
	if a.treated() && csID != "" {
		sr, err := reviewSchema(a.w, a.g, csID, a.omap)
		if err != nil {
			return err
		}
		maps.Copy(a.schema, sr)
		again, err := a.w.Populate(a.be, popParams(a.cfg), ids)
		if err != nil {
			return err
		}
		a.schema["facts_added_by_reextraction"] = intOf(again["committed"])
	}
	o, err := a.w.Ontology()
	if err != nil {
		return err
	}
	a.locked = lockedSnapshot(o)
	return nil
}

// intOf reads a count from a stats map.
func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

// batches runs every batch of the arm.
func (a *arm) batches(parts [][]*gold.Document, csID string) error {
	done := &LocatedSet{By: map[string]*Located{}}
	seen := map[string]bool{}
	for i, part := range parts {
		ids := docIDs(a.loc, part)
		stats, err := a.w.Populate(a.be, popParams(a.cfg), ids)
		if err != nil {
			return err
		}
		if i == 0 {
			if err := a.firstBatch(stats, csID, ids); err != nil {
				return err
			}
		}
		for _, d := range part {
			done.Order = append(done.Order, d.ID)
			done.By[d.ID] = a.loc.By[d.ID]
		}
		rb, s, b, err := reviewBatch(a.w, a.g, done, goldIDs(part), seen, a.cfg, a.emb, a.treated())
		if err != nil {
			return err
		}
		for k := range s {
			seen[k] = true
		}
		if i > 0 {
			for j := range b.confs {
				a.later[0], a.later[1] = append(a.later[0], b.confs[j]), append(a.later[1], b.oks[j])
			}
		}
		a.addBuckets(b.buckets)
		a.blocked += intOf(stats["rule_blocked"])
		if a.treated() {
			if _, err := extraction.FitCalibratorFromReviews(a.w.Ctx, a.w.K); err != nil {
				return err
			}
		}
		rb["batch"], rb["documents"], rb["rule_blocked"] = i+1, len(part), intOf(stats["rule_blocked"])
		a.curve = append(a.curve, rb)
	}
	return nil
}

// addBuckets adds a batch's confidence buckets to the arm's.
func (a *arm) addBuckets(bs map[string][]bool) {
	for k, v := range bs {
		x := a.agg[k]
		x[0] += len(v)
		for _, ok := range v {
			x[1] += metrics.Int(ok)
		}
		a.agg[k] = x
	}
}

// summary is the arm's totals.
func (a *arm) summary() M {
	cost, n := 0, 0
	for _, c := range a.curve {
		cost += c.(M)["cost"].(int)
		n += c.(M)["proposed"].(int)
	}
	tn, tok := 0, 0
	byConf := M{}
	for _, k := range sortedKeysOf(a.agg) {
		v := a.agg[k]
		tn, tok = tn+v[0], tok+v[1]
		if v[0] > 0 {
			byConf[k] = M{"n": v[0], "accepted": metrics.Round(float64(v[1])/float64(v[0]), 4)}
		}
	}
	var confs []float64
	var oks []bool
	for i := range a.later[0] {
		confs, oks = append(confs, a.later[0][i].(float64)), append(oks, a.later[1][i].(bool))
	}
	out := M{"schema_review": a.schema, "curve": a.curve, "wec_at_100": nil,
		"instance_acceptance_rate": metrics.Round(float64(tok)/float64(max(1, tn)), 4),
		"acceptance_by_confidence": byConf, "repeat_errors_blocked_by_rules": a.blocked,
		"calibration_after_first_batch": metrics.ECE(confs, oks)}
	if n > 0 {
		out["wec_at_100"] = metrics.Round(100*float64(cost)/float64(n), 2)
	}
	return out
}

// sortedKeysOf lists a bucket map's keys in order.
func sortedKeysOf(m map[string][2]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// runArm runs one arm over the batches and measures its stability on a growing corpus.
func (h *Harness) runArm(name string, g *Gold, cfg Config, omap map[omapKey]omapVal, train, evald []*gold.Document,
	parts [][]*gold.Document) (M, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	loc, err := ingestGold(w, g, append(append([]*gold.Document{}, train...), evald...))
	if err != nil {
		return nil, err
	}
	a := &arm{h: h, name: name, g: g, cfg: cfg, emb: newEmbedCache(), omap: omap, w: w, be: h.Backend(), loc: loc,
		agg: map[string][2]int{}}
	r, err := w.Discover(a.be, extraction.DefaultParams(), docIDs(loc, train))
	if err != nil {
		return nil, err
	}
	a.schema = M{"proposed_ops": intOf(r.Stats["ops"])}
	if err := a.batches(parts, r.ChangesetID); err != nil {
		return nil, err
	}
	out := a.summary()
	st, err := a.stability()
	if err != nil {
		return nil, err
	}
	out["stability"] = st
	return out, nil
}

// factKey is a fact's subject, property, object and assertion status.
func factKey(a store.Row) [4]string {
	o := store.Str(a, "object_id")
	if o == "" {
		o = store.Str(a, "value_norm")
	}
	return [4]string{store.Str(a, "subject_id"), store.Str(a, "property_id"), o, store.Str(a, "assertion_status")}
}

// entityClasses maps active entities to their class.
func entityClasses(w *World) (map[string]string, error) {
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range ents {
		out[store.Str(e, "id")] = store.Str(e, "class_id")
	}
	return out, nil
}

// stability discovers again on everything without a human and measures what moved.
func (a *arm) stability() (M, error) {
	w := a.w
	before, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	r2, err := w.Discover(a.be, extraction.DefaultParams(), docIDs(a.loc, a.allDocs()))
	if err != nil {
		return nil, err
	}
	if err := accept(w, r2, "auto"); err != nil {
		return nil, err
	}
	after, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	entsBefore, err := entityClasses(w)
	if err != nil {
		return nil, err
	}
	rejected, err := w.rows(knowledge.Assertions, expr.Eq("status", "rejected"))
	if err != nil {
		return nil, err
	}
	if _, err := w.Populate(a.be, popParams(a.cfg), docIDs(a.loc, a.allDocs())); err != nil {
		return nil, err
	}
	out, err := a.moved(before, after, entsBefore, rejected)
	if err != nil {
		return nil, err
	}
	out["rediscovery_ops"] = intOf(r2.Stats["ops"])
	out["lock_override_proposals"] = intOf(r2.Stats["lock_conflicts"])
	return out, nil
}

// allDocs lists the arm's gold documents in ingest order.
func (a *arm) allDocs() []*gold.Document {
	out := make([]*gold.Document, len(a.loc.Order))
	byID := map[string]*gold.Document{}
	for _, d := range a.g.Data.Documents {
		byID[d.ID] = d
	}
	for i, id := range a.loc.Order {
		out[i] = byID[id]
	}
	return out
}

// moved measures retyping, reasserted rejections, edit durability, lock overrides and id compatibility.
func (a *arm) moved(before, after *registry.Ontology, entsBefore map[string]string, rejected []store.Row) (M,
	error) {
	w := a.w
	entsAfter, err := entityClasses(w)
	if err != nil {
		return nil, err
	}
	retyped := 0
	for k, c := range entsBefore {
		if ac, ok := entsAfter[k]; ok && ac != c {
			retyped++
		}
	}
	all, err := w.Assertions()
	if err != nil {
		return nil, err
	}
	live := map[[4]string]bool{}
	for _, x := range all {
		if s := store.Str(x, "status"); (s == "committed" || s == "pending") && store.Str(x, "origin") == "agent" {
			live[factKey(x)] = true
		}
	}
	reasserted := 0
	for _, x := range rejected {
		reasserted += metrics.Int(live[factKey(x)])
	}
	log, err := w.Reg.St.Rows(w.Ctx, registry.OpLog, store.Query{Where: expr.Eq("layer", "tbox"),
		Order: []expr.Order{expr.Asc("seq")}})
	if err != nil {
		return nil, err
	}
	out := M{"schema_churn": churn(before, after), "unrequested_lock_overrides": len(registry.CheckLocks(log)),
		"edit_durability": durability(a.locked, after), "human_touched_elements": len(a.locked),
		"rejected_facts": len(rejected), "rejected_facts_reasserted": reasserted, "instance_retyping_rate": 0.0,
		"backward_compatible_ids": compatibleIDs(before, after)}
	if len(entsBefore) > 0 {
		out["instance_retyping_rate"] = metrics.Round(float64(retyped)/float64(len(entsBefore)), 4)
	}
	return out, nil
}

// durability is the share of human-touched elements that kept their label, parent, domain and range.
func durability(locked map[string]lockSnap, after *registry.Ontology) any {
	if len(locked) == 0 {
		return nil
	}
	kept := 0
	for id, snap := range locked {
		if el := after.Get(id); el != nil && snapOf(el) == snap {
			kept++
		}
	}
	return metrics.Round(float64(kept)/float64(len(locked)), 4)
}

// compatibleIDs is the share of the elements before that still stand, not deprecated or merged.
func compatibleIDs(before, after *registry.Ontology) any {
	var ids []string
	for _, p := range before.ActiveProperties("") {
		ids = append(ids, p.ID)
	}
	for _, c := range before.ActiveClasses() {
		ids = append(ids, c.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	ok := 0
	for _, id := range ids {
		switch e := after.Get(id).(type) {
		case *registry.ClassDef:
			ok += metrics.Int(e.Status != "deprecated" && basic.Deref(e.MergedInto) == "")
		case *registry.PropertyDef:
			ok += metrics.Int(e.Status != "deprecated" && basic.Deref(e.MergedInto) == "")
		}
	}
	return metrics.Round(float64(ok)/float64(len(ids)), 4)
}

// growth is the churn of an unreviewed schema on a growing corpus: half of train by date, then all of it.
func (h *Harness) growth(g *Gold, train []*gold.Document) ([]M, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	ordered := byDate(train)
	loc, err := ingestGold(w, g, ordered)
	if err != nil {
		return nil, err
	}
	ids := docIDs(loc, ordered)
	be := h.Backend()
	var out []M
	for _, cut := range []int{len(ids) / 2, len(ids)} {
		before, err := w.Ontology()
		if err != nil {
			return nil, err
		}
		rr, err := w.Discover(be, extraction.DefaultParams(), ids[:cut])
		if err != nil {
			return nil, err
		}
		if err := accept(w, rr, "auto"); err != nil {
			return nil, err
		}
		after, err := w.Ontology()
		if err != nil {
			return nil, err
		}
		out = append(out, churn(before, after))
	}
	return out, nil
}

// byDate sorts documents by date then id.
func byDate(docs []*gold.Document) []*gold.Document {
	out := append([]*gold.Document{}, docs...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ReviewSim runs the tier 5 simulation over a number of batches.
func (h *Harness) ReviewSim(g *Gold, cfg Config, nBatches int) (M, error) {
	train, evald := g.Docs("train"), g.Docs(cfg.Split)
	stream := byDate(append(append([]*gold.Document{}, train...), evald...))
	size := max(1, (len(stream)+nBatches-1)/nBatches)
	var parts [][]*gold.Document
	for i := 0; i < len(stream); i += size {
		parts = append(parts, stream[i:min(i+size, len(stream))])
	}
	omap, err := h.oracleMap(g, cfg, train)
	if err != nil {
		return nil, err
	}
	var control, treated M
	var grow []M
	if err := Parallel(
		func() (err error) {
			control, err = h.runArm("control", g, cfg, omap, train, evald, parts)
			return err
		},
		func() (err error) {
			treated, err = h.runArm("treated", g, cfg, omap, train, evald, parts)
			return err
		},
		func() (err error) {
			grow, err = h.growth(g, train)
			return err
		}); err != nil {
		return nil, err
	}
	arms := M{"control": control, "treated": treated}
	w := M{}
	for k, v := range weights {
		w[k] = v
	}
	return M{"weights": w, "batches": len(parts), "arms": arms, "headline": headline(arms, grow),
			"method": "oracle reviewer simulation over the real review API, weights are the tier 5 starting guesses"},
		nil
}

// headline is the simulation's summary figures.
func headline(arms M, grow []M) M {
	c, t := arms["control"].(M), arms["treated"].(M)
	ts, tst, cst := t["schema_review"].(M), t["stability"].(M), c["stability"].(M)
	curve := t["curve"].([]any)
	var xs, ys []float64
	wrong := 0
	for i, b := range curve {
		xs = append(xs, float64(i+1))
		y, _ := b.(M)["wec_at_100"].(float64)
		ys = append(ys, y)
		wrong += b.(M)["wrong"].(int)
	}
	repeat := 0.0
	if wrong > 0 {
		repeat = metrics.Round(float64(tst["rejected_facts_reasserted"].(int))/float64(wrong), 4)
	}
	return M{"wec_at_100_no_human": c["wec_at_100"], "wec_at_100_with_review": t["wec_at_100"],
		"wec_per_10_schema_ops": ts["wec_per_10_schema_ops"], "schema_acceptance_rate": ts["acceptance_rate"],
		"instance_acceptance_rate":         t["instance_acceptance_rate"],
		"learning_curve_slope":             metrics.Round(slope(xs, ys), 3),
		"ece_no_human":                     c["calibration_after_first_batch"].(M)["ece"],
		"ece_with_review":                  t["calibration_after_first_batch"].(M)["ece"],
		"repeat_error_rate":                repeat,
		"schema_churn_unreviewed":          cst["schema_churn"].(M)["churn"],
		"schema_churn_half_to_full_corpus": grow[1]["churn"],
		"schema_churn_after_review":        tst["schema_churn"].(M)["churn"],
		"edit_durability":                  tst["edit_durability"],
		"unrequested_lock_overrides":       tst["unrequested_lock_overrides"],
		"lock_override_proposals":          tst["lock_override_proposals"]}
}

// slope is the least-squares slope of ys over xs.
func slope(xs, ys []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	mx, my := 0.0, 0.0
	for i := range xs {
		mx, my = mx+xs[i], my+ys[i]
	}
	mx, my = mx/float64(len(xs)), my/float64(len(ys))
	num, den := 0.0, 0.0
	for i := range xs {
		num += (xs[i] - mx) * (ys[i] - my)
		den += (xs[i] - mx) * (xs[i] - mx)
	}
	if den == 0 {
		den = 1
	}
	return num / den
}

// StateFacts is reviewer_sim._state: every live fact once, in gold ids, by id.
func StateFacts(w *World, g *Gold, loc *LocatedSet, cfg Config) (map[string]PredFact, error) {
	fs, err := stateFacts(w, g, loc, cfg, newEmbedCache())
	if err != nil {
		return nil, err
	}
	out := map[string]PredFact{}
	for _, f := range fs {
		out[f.ID] = f
	}
	return out, nil
}
