// Tiers 2 and 4 (harness._pred_triples and instance_metrics): predicted facts per document mapped into gold ids,
// triple F1 per document with bootstrap intervals, attribute values, assertion status, grounding and
// hallucination, mentions and entity resolution, entity linking, conformance and confidence.

package pipeline

import (
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// PredFact is a predicted fact cited in one document, in gold ids where the alignment allows.
type PredFact struct {
	ID, S, P, O, Kind, Status, State, Label string
	Confidence                              float64
	Violations                              []any
	Start, End                              int
	Quote                                   string
}

// predTriples maps the live facts into gold ids, one record per evidence span, by stored document.
func predTriples(w *World, o *registry.Ontology, al *Alignment, link map[string]string) (map[string][]PredFact,
	error) {
	out, _, err := predTriplesOrdered(w, o, al, link)
	return out, err
}

// predTriplesOrdered is predTriples with the documents in the order they were first cited.
func predTriplesOrdered(w *World, o *registry.Ontology, al *Alignment, link map[string]string) (
	map[string][]PredFact, []string, error) {
	ev, err := w.K.Store().Rows(w.Ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_kind", "assertion")})
	if err != nil {
		return nil, nil, err
	}
	sort.SliceStable(ev, func(i, j int) bool { return store.Str(ev[i], "id") < store.Str(ev[j], "id") })
	evBy := map[string][]store.Row{}
	for _, e := range ev {
		evBy[store.Str(e, "target_id")] = append(evBy[store.Str(e, "target_id")], e)
	}
	live, err := w.liveAssertions()
	if err != nil {
		return nil, nil, err
	}
	out := map[string][]PredFact{}
	var order []string
	for _, a := range live {
		rec := predRecord(a, o, al, link)
		for _, e := range evBy[rec.ID] {
			r := rec
			r.Start, r.End, r.Quote = int(store.Int(e, "start")), int(store.Int(e, "end")), store.Str(e, "quote")
			d := store.Str(e, "doc_id")
			if _, ok := out[d]; !ok {
				order = append(order, d)
			}
			out[d] = append(out[d], r)
		}
	}
	return out, order, nil
}

// predRecord is one live fact in gold ids.
func predRecord(a store.Row, o *registry.Ontology, al *Alignment, link map[string]string) PredFact {
	pid := o.Resolve(store.Str(a, "property_id"))
	if pid == "" {
		pid = store.Str(a, "property_id")
	}
	prop := o.Properties[pid]
	kind, akind := "attr", "attribute"
	if store.Str(a, "object_id") != "" {
		kind, akind = "rel", "relation"
	}
	label := pid
	if prop != nil {
		label = prop.Label
	}
	gp, ok := al.GoldOf(akind, pid)
	if !ok {
		gp = "?" + label
	}
	s := orQ(link, store.Str(a, "subject_id"))
	ob := store.Str(a, "value_norm")
	if kind == "rel" {
		ob = orQ(link, store.Str(a, "object_id"))
		if al.Inverse(pid) {
			s, ob = ob, s
		}
	}
	return PredFact{ID: store.Str(a, "id"), S: s, P: gp, O: ob, Kind: kind, Status: store.Str(a, "assertion_status"),
		State: store.Str(a, "status"), Confidence: store.Float(a, "confidence"),
		Violations: store.List(store.Map(a, "features"), "violations"), Label: label}
}

// orQ is the gold entity linked to a predicted one, else "?" and its id.
func orQ(link map[string]string, id string) string {
	if g, ok := link[id]; ok {
		return g
	}
	return "?" + id
}

// t3 is a triple.
type t3 = [3]string

// t4 is a triple with its status.
type t4 = [4]string

// docRow is one evaluated document's triple counts.
type docRow struct {
	Doc, SourceType string
	Counts          map[string]metrics.Counts
}

// confRow is a fact's confidence, whether it is correct, and its state.
type confRow struct {
	c     float64
	ok    bool
	state string
}

// tier2 accumulates instance metrics over the evaluated documents.
type tier2 struct {
	g                         *Gold
	allGold                   map[t4]bool
	perDoc                    []docRow
	fp, fn                    []any
	statusHit, statusAll      int
	falseAssert, nonasserted  int
	attrExact, attrTol, attrN int
	provOK, provAll           int
	halluc                    map[string]int
	hallucOrder               []string
	unjudged                  map[string]bool
	conf                      []confRow
}

// instanceMetrics scores the predicted facts, mentions and entities of the evaluated documents.
func instanceMetrics(w *World, o *registry.Ontology, g *Gold, ls *linkState, loc *LocatedSet, evalDocs []string,
	cfg Config, knownBefore map[string]bool, linkBefore map[string]string) (M, error) {
	byDoc, err := predTriples(w, o, ls.al, ls.link)
	if err != nil {
		return nil, err
	}
	t := &tier2{g: g, allGold: map[t4]bool{}, halluc: map[string]int{}, unjudged: map[string]bool{},
		fp: []any{}, fn: []any{}}
	for _, v := range loc.all() {
		for _, f := range v.Facts {
			t.allGold[t4{f.S, f.P, f.O, f.Status}] = true
		}
	}
	for _, gid := range evalDocs {
		t.doc(loc.By[gid], byDoc[loc.By[gid].DocID])
	}
	out := t.summary(cfg)
	if err := mentionMetrics(w, o, g, ls, loc, evalDocs, out, knownBefore, linkBefore); err != nil {
		return nil, err
	}
	live, err := w.liveAssertions()
	if err != nil {
		return nil, err
	}
	conf := M{"relation_level": nil, "typed": nil}
	if len(live) > 0 {
		clean := 0
		for _, a := range live {
			if len(store.List(store.Map(a, "features"), "violations")) == 0 {
				clean++
			}
		}
		conf = M{"relation_level": 1.0, "typed": basic.Round(float64(clean)/float64(len(live)), 4)}
	}
	out["conformance"] = conf
	out["grounding"] = t.grounding()
	out["confidence"] = t.confidence(cfg.CommitThreshold)
	pd := make([]any, len(t.perDoc))
	for i, r := range t.perDoc {
		pd[i] = M{"doc": r.Doc, "source_type": r.SourceType, "rel": r.Counts["rel"], "attr": r.Counts["attr"],
			"all": r.Counts["all"]}
	}
	out["per_doc"] = pd
	out["errors"] = M{"false_positive": head(t.fp, 30), "false_negative": head(t.fn, 30)}
	return out, nil
}

// head is the first n items.
func head(xs []any, n int) []any {
	if len(xs) > n {
		return xs[:n]
	}
	return xs
}

// sortedTriples lists a set of triples in order.
func sortedTriples(s map[t3]bool) []t3 {
	out := make([]t3, 0, len(s))
	for k := range s {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		for k := range 3 {
			if out[i][k] != out[j][k] {
				return out[i][k] < out[j][k]
			}
		}
		return false
	})
	return out
}

// doc scores one document.
func (t *tier2) doc(v *Located, preds []PredFact) {
	gset, pset := map[t3]bool{}, map[t3]bool{}
	for _, f := range v.Facts {
		if f.Status == "asserted" {
			gset[t3{f.S, f.P, f.O}] = true
		}
	}
	for _, p := range preds {
		if p.Status == "asserted" {
			pset[t3{p.S, p.P, p.O}] = true
		}
	}
	counts := map[string]metrics.Counts{}
	for _, kind := range []string{"rel", "attr", "all"} {
		counts[kind] = t.countsOf(kind, gset, preds)
	}
	t.perDoc = append(t.perDoc, docRow{Doc: v.GoldID, SourceType: v.SourceType, Counts: counts})
	t.errorsOf(v, preds, gset, pset)
	t.attributes(v, preds)
	t.status(v, preds)
	t.grounded(v, preds)
}

// countsOf compares the asserted facts of one kind, rel or attr, or of all kinds.
func (t *tier2) countsOf(kind string, gset map[t3]bool, preds []PredFact) metrics.Counts {
	gk, pk := map[t3]bool{}, map[t3]bool{}
	for x := range gset {
		if _, isRel := t.g.Relations[x[1]]; kind == "all" || isRel == (kind == "rel") {
			gk[x] = true
		}
	}
	for _, p := range preds {
		if p.Status == "asserted" && (kind == "all" || p.Kind == kind) {
			pk[t3{p.S, p.P, p.O}] = true
		}
	}
	inter := 0
	for x := range gk {
		inter += basic.Bit(pk[x])
	}
	return metrics.Counts{float64(inter), float64(len(pk)), float64(len(gk))}
}

// errorsOf samples three false positives and negatives.
func (t *tier2) errorsOf(v *Located, preds []PredFact, gset, pset map[t3]bool) {
	onlyP, onlyG := map[t3]bool{}, map[t3]bool{}
	for x := range pset {
		if !gset[x] {
			onlyP[x] = true
		}
	}
	for x := range gset {
		if !pset[x] {
			onlyG[x] = true
		}
	}
	for i, x := range sortedTriples(onlyP) {
		if i == 3 {
			break
		}
		q := ""
		for _, p := range preds {
			if (t3{p.S, p.P, p.O}) == x {
				q = p.Quote
				break
			}
		}
		t.fp = append(t.fp, M{"doc": v.GoldID, "triple": []any{x[0], x[1], x[2]}, "quote": q})
	}
	for i, x := range sortedTriples(onlyG) {
		if i == 3 {
			break
		}
		t.fn = append(t.fn, M{"doc": v.GoldID, "triple": []any{x[0], x[1], x[2]}})
	}
}

// attributes counts exact and tolerant value matches.
func (t *tier2) attributes(v *Located, preds []PredFact) {
	for _, f := range v.Facts {
		if f.Status != "asserted" || f.Kind != "attr" {
			continue
		}
		t.attrN++
		exact, tol := false, false
		for _, p := range preds {
			if p.Kind == "attr" && p.Status == "asserted" && p.S == f.S && p.P == f.P {
				exact = exact || p.O == f.O
				tol = tol || knowledge.TolerantEqual(p.O, f.O, t.g.Attributes[f.P].Datatype)
			}
		}
		t.attrExact += basic.Bit(exact)
		t.attrTol += basic.Bit(tol)
	}
}

// status checks assertion statuses.
func (t *tier2) status(v *Located, preds []PredFact) {
	ps := map[t3]map[string]bool{}
	for _, p := range preds {
		k := t3{p.S, p.P, p.O}
		if ps[k] == nil {
			ps[k] = map[string]bool{}
		}
		ps[k][p.Status] = true
	}
	for _, f := range v.Facts {
		st := ps[t3{f.S, f.P, f.O}]
		if len(st) > 0 {
			t.statusAll++
			t.statusHit += basic.Bit(st[f.Status])
		}
		if f.Status != "asserted" {
			t.nonasserted++
			t.falseAssert += basic.Bit(len(st) > 0 && st["asserted"] && !st[f.Status])
		}
	}
}

// grounded checks whether each cited span entails its fact, and classifies wrong facts.
func (t *tier2) grounded(v *Located, preds []PredFact) {
	seen := map[string]bool{}
	for _, p := range preds {
		if strings.HasPrefix(p.P, "?") {
			t.unjudged[p.ID] = true
			continue
		}
		key := t4{p.S, p.P, p.O, p.Status}
		ent := false
		for _, f := range v.Facts {
			if (t4{f.S, f.P, f.O, f.Status}) == key && f.Start < p.End && p.Start < f.End {
				ent = true
				break
			}
		}
		t.provAll++
		t.provOK += basic.Bit(ent)
		if seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		correct := t.allGold[key]
		t.conf = append(t.conf, confRow{p.Confidence, correct, p.State})
		if !correct {
			t.hallucinated(key)
		}
		t.halluc["total"]++
	}
}

// sameBut tells whether two facts agree on every part but one.
func sameBut(a, b t4, skip int) bool {
	for i := range a {
		if i != skip && a[i] != b[i] {
			return false
		}
	}
	return true
}

// hallucinated classifies a wrong fact by the part that is wrong.
func (t *tier2) hallucinated(key t4) {
	var ok [4]bool
	for g := range t.allGold {
		for i := range ok {
			ok[i] = ok[i] || sameBut(g, key, i)
		}
	}
	k := "unsupported"
	for _, c := range []struct {
		part int
		name string
	}{{3, "status"}, {2, "object"}, {1, "relation"}, {0, "subject"}} {
		if ok[c.part] {
			k = c.name
			break
		}
	}
	if _, has := t.halluc[k]; !has {
		t.hallucOrder = append(t.hallucOrder, k)
	}
	t.halluc[k]++
}

// micro is micro and macro F1 with a bootstrap interval over some documents.
func micro(rows []docRow, kind string, cfg Config) M {
	c := make([]metrics.Counts, len(rows))
	var tp, np, ng float64
	var f1s []float64
	for i, r := range rows {
		c[i] = r.Counts[kind]
		tp, np, ng = tp+c[i][0], np+c[i][1], ng+c[i][2]
		if c[i][1] > 0 || c[i][2] > 0 {
			f1s = append(f1s, metrics.F1Of(metrics.PRF(c[i][0], c[i][1], c[i][2])))
		}
	}
	res := metrics.PRF(tp, np, ng)
	res["macro_f1"] = 0.0
	if len(f1s) > 0 {
		s := 0.0
		for _, f := range f1s {
			s += f
		}
		res["macro_f1"] = basic.Round(s/float64(len(f1s)), 4)
	}
	res["ci95"] = metrics.BootstrapCI(c, cfg.Bootstrap, uint64(cfg.Seed))
	return res
}

// ratio rounds a / b to four places, nil for b zero.
func ratio(a, b int) any {
	if b == 0 {
		return nil
	}
	return basic.Round(float64(a)/float64(b), 4)
}

// summary is the triple, slice, attribute and status metrics.
func (t *tier2) summary(cfg Config) M {
	tr := M{}
	for _, k := range []string{"all", "rel", "attr"} {
		tr[k] = micro(t.perDoc, k, cfg)
	}
	slices := M{}
	types := map[string]bool{}
	for _, r := range t.perDoc {
		types[r.SourceType] = true
	}
	for st := range types {
		var rows []docRow
		for _, r := range t.perDoc {
			if r.SourceType == st {
				rows = append(rows, r)
			}
		}
		slices[st] = M{"all": micro(rows, "all", cfg)}
	}
	return M{"triples": tr, "slices": slices,
		"attributes": M{"exact_recall": ratio(t.attrExact, t.attrN), "tolerant_recall": ratio(t.attrTol, t.attrN)},
		"assertion_status": M{"accuracy": ratio(t.statusHit, t.statusAll), "n": t.statusAll,
			"false_assert_rate": ratio(t.falseAssert, t.nonasserted)}}
}

// grounding is provenance precision and the hallucination rate.
func (t *tier2) grounding() M {
	n := t.halluc["total"]
	split, wrong := M{}, 0
	for _, k := range t.hallucOrder {
		split[k] = t.halluc[k]
		wrong += t.halluc[k]
	}
	return M{"provenance_precision": ratio(t.provOK, t.provAll), "n_cited_spans": t.provAll,
		"hallucination_rate": ratio(wrong, n), "n_facts": n, "hallucination_split": split,
		"unjudged_facts_unaligned_property": len(t.unjudged),
		"note": "exact on synthetic gold (span entailment is known) for facts whose property aligns to gold, " +
			"facts of " +
			"unaligned properties are counted in T1 and T2 precision, not here, production uses an NLI or LLM judge"}
}

// confidence is calibration and what is available at once, flagged or held.
func (t *tier2) confidence(thr float64) M {
	var avail, committed, flagged, held []confRow
	cs, oks := make([]float64, len(t.conf)), make([]bool, len(t.conf))
	for i, r := range t.conf {
		cs[i], oks[i] = r.c, r.ok
		switch r.state {
		case "committed", "superseded":
			avail = append(avail, r)
			if r.c >= thr {
				committed = append(committed, r)
			} else {
				flagged = append(flagged, r)
			}
		case "pending":
			held = append(held, r)
		}
	}
	good := func(xs []confRow) int {
		n := 0
		for _, x := range xs {
			n += basic.Bit(x.ok)
		}
		return n
	}
	queue := append(append([]confRow{}, flagged...), held...)
	return M{"calibration": metrics.ECE(cs, oks),
		"auto_commit": M{"n": len(committed), "precision": ratio(good(committed), len(committed)),
			"wilson_lower_95": metrics.Wilson(good(committed), len(committed))},
		"available": M{"n": len(avail), "share_of_all_facts": ratio(len(avail), len(t.conf)),
			"precision": ratio(good(avail), len(avail))},
		"review_queue": M{"n": len(queue), "flagged_but_available": len(flagged), "held": len(held),
			"share_needing_change": ratio(len(queue)-good(queue), len(queue))}}
}
