// The orchestration of harness.py: the end-to-end setting (discover on train, accept everything unreviewed,
// populate train then the evaluation split, score every tier), the gold-schema setting, and seed stability.

package pipeline

import (
	"context"
	"fmt"
	"maps"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// BackendFactory makes a fresh backend for each run.
type BackendFactory func() extraction.Backend

// Harness runs the settings in fresh worlds of one environment.
type Harness struct {
	Env     *Env
	Ctx     context.Context
	Backend BackendFactory
	Cfg     Config
	// unusable collects the answers that the backends of these settings could not use, nil when nobody asks for them.
	unusable *Unusable
}

// accept accepts a discovery change set unreviewed (the no-human setting).
func accept(w *World, res *extraction.Result, reviewer string) error {
	if res == nil || res.ChangesetID == "" {
		return nil
	}
	_, err := w.Rv.DecideChangeset(w.Ctx, w.Reg, res.ChangesetID, nil, reviewer, true)
	return err
}

// runJSON is a discovery result as the result file keeps it.
func runJSON(res *extraction.Result) M {
	out := M{"changeset_id": nil}
	if res.ChangesetID != "" {
		out["changeset_id"] = res.ChangesetID
	}
	maps.Copy(out, res.Stats)
	return out
}

// docIDs maps gold documents to their stored ids.
func docIDs(loc *LocatedSet, docs []*gold.Document) []string {
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = loc.By[d.ID].DocID
	}
	return out
}

// goldIDs lists the gold ids of documents.
func goldIDs(docs []*gold.Document) []string {
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = d.ID
	}
	return out
}

// entityIDs is the set of active entity ids.
func entityIDs(w *World) (map[string]bool, error) {
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range ents {
		out[store.Str(e, "id")] = true
	}
	return out, nil
}

// popParams are the population parameters of a config.
func popParams(cfg Config) extraction.PopParams {
	p := extraction.DefaultPopParams()
	p.CommitThreshold, p.UseRules = cfg.CommitThreshold, cfg.UseRules
	return p
}

// discovered discovers on documents, accepts the result unreviewed and returns the ontology that is there then.
func discovered(w *World, be extraction.Backend, p extraction.Params, ids []string) (*extraction.Result,
	*registry.Ontology, error) {
	res, err := w.Discover(be, p, ids)
	if err != nil {
		return nil, nil, err
	}
	if err := accept(w, res, "eval:auto-accept"); err != nil {
		return nil, nil, err
	}
	o, err := w.Ontology()
	return res, o, err
}

// EndToEnd runs the end-to-end setting with discovery parameters (nil for the defaults).
func (h *Harness) EndToEnd(g *Gold, dp *extraction.Params, cfg Config) (M, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	train, evald := g.Docs("train"), g.Docs(cfg.Split)
	loc, err := ingestGold(w, g, append(append([]*gold.Document{}, train...), evald...))
	if err != nil {
		return nil, err
	}
	be := h.Backend()
	p := extraction.DefaultParams()
	if dp != nil {
		p = *dp
	}
	disc, o, err := discovered(w, be, p, docIDs(loc, train))
	if err != nil {
		return nil, err
	}
	pp := popParams(cfg)
	popTrain, err := w.Populate(be, pp, docIDs(loc, train))
	if err != nil {
		return nil, err
	}
	emb := newEmbedCache()
	known, err := entityIDs(w)
	if err != nil {
		return nil, err
	}
	before, err := buildAlignment(w, o, g, loc.subset(goldIDs(train)), cfg, emb)
	if err != nil {
		return nil, err
	}
	popEval, err := w.Populate(be, pp, docIDs(loc, evald))
	if err != nil {
		return nil, err
	}
	res, err := h.score(w, o, g, loc, goldIDs(evald), cfg, emb, known, before.link)
	if err != nil {
		return nil, err
	}
	res["t1_schema"] = schemaMetrics(o, g, res["_ls"].(*linkState), emb)
	res["t1_schema"].(M)["competency_coverage"] = res["competency"].(M)["coverage"]
	res["runs"] = M{"discovery": runJSON(disc), "population_train": popTrain, "population_eval": popEval}
	if j, ok := be.(extraction.Judge); ok && cfg.JudgeN > 0 {
		if res["t4_judge"], err = h.judgeSample(w, o, j, cfg); err != nil {
			return nil, err
		}
	}
	res["usage"] = be.Usage()
	return res, h.counts(w, o, res, len(train), len(evald))
}

// score runs the alignment, tier 2, validity and competency over a populated world.
func (h *Harness) score(w *World, o *registry.Ontology, g *Gold, loc *LocatedSet, evalDocs []string, cfg Config,
	emb *embedCache, known map[string]bool, linkBefore map[string]string) (M, error) {
	ls, err := buildAlignment(w, o, g, loc, cfg, emb)
	if err != nil {
		return nil, err
	}
	return h.scoreWith(w, o, g, loc, evalDocs, cfg, ls, known, linkBefore)
}

// scoreWith scores with a given alignment.
func (h *Harness) scoreWith(w *World, o *registry.Ontology, g *Gold, loc *LocatedSet, evalDocs []string,
	cfg Config, ls *linkState, known map[string]bool, linkBefore map[string]string) (M, error) {
	t2, err := instanceMetrics(w, o, g, ls, loc, evalDocs, cfg, known, linkBefore)
	if err != nil {
		return nil, err
	}
	t3, err := validate(w)
	if err != nil {
		return nil, err
	}
	cq, err := competency(w, o, g, ls, loc, cfg)
	if err != nil {
		return nil, err
	}
	return M{"t2_instances": t2, "t3_validity": t3, "competency": cq, "alignment": ls.al.JSON(), "_ls": ls}, nil
}

// counts records the sizes of the run.
func (h *Harness) counts(w *World, o *registry.Ontology, res M, nTrain, nEval int) error {
	ents, err := w.ActiveEntities()
	if err != nil {
		return err
	}
	n, err := w.K.Store().Count(w.Ctx, knowledge.Assertions, nil)
	if err != nil {
		return err
	}
	res["counts"] = M{"train_docs": nTrain, "eval_docs": nEval, "classes": len(o.ActiveClasses()),
		"properties": len(o.ActiveProperties("")), "entities": len(ents), "assertions": n}
	return nil
}

// GoldSchema runs the gold-schema setting: the extractor is given O*, which isolates instance extraction.
func (h *Harness) GoldSchema(g *Gold, cfg Config) (M, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	train, evald := g.Docs("train"), g.Docs(cfg.Split)
	loc, err := ingestGold(w, g, append(append([]*gold.Document{}, train...), evald...))
	if err != nil {
		return nil, err
	}
	if err := seedGoldOntology(w, g); err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	be, pp, emb := h.Backend(), popParams(cfg), newEmbedCache()
	if _, err := w.Populate(be, pp, docIDs(loc, train)); err != nil {
		return nil, err
	}
	known, err := entityIDs(w)
	if err != nil {
		return nil, err
	}
	before, err := buildAlignment(w, o, g, loc.subset(goldIDs(train)), cfg, emb)
	if err != nil {
		return nil, err
	}
	if _, err := w.Populate(be, pp, docIDs(loc, evald)); err != nil {
		return nil, err
	}
	ls, err := buildAlignment(w, o, g, loc, cfg, emb)
	if err != nil {
		return nil, err
	}
	identity(ls.al, g)
	res, err := h.scoreWith(w, o, g, loc, goldIDs(evald), cfg, ls, known, before.link)
	if err != nil {
		return nil, err
	}
	delete(res, "alignment")
	res["usage"] = be.Usage()
	return res, nil
}

// identity aligns every gold element to itself (the schema is the gold schema).
func identity(al *Alignment, g *Gold) {
	for _, k := range []struct {
		kind string
		ids  []string
	}{{"class", classIDs(g)}, {"relation", relationIDs(g)}, {"attribute", attributeIDs(g)}} {
		m := map[string]Match{}
		for _, id := range k.ids {
			m[id] = Match{Gold: id, Sim: 1}
		}
		al.set(k.kind, m, k.ids)
	}
}

// classIDs lists the gold class ids in order.
func classIDs(g *Gold) []string {
	var out []string
	for _, c := range g.Data.Ontology.Classes {
		out = append(out, c.ID)
	}
	return out
}

// relationIDs lists the gold relation ids in order.
func relationIDs(g *Gold) []string {
	var out []string
	for _, r := range g.Data.Ontology.Relations {
		out = append(out, r.ID)
	}
	return out
}

// attributeIDs lists the gold attribute ids in order.
func attributeIDs(g *Gold) []string {
	var out []string
	for _, a := range g.Data.Ontology.Attributes {
		out = append(out, a.ID)
	}
	return out
}

// classKeys is the label-level class set and edge set of an ontology (a property counts by its predicate key).
func classKeys(o *registry.Ontology) (map[string]bool, map[string]bool) {
	cls, edges := map[string]bool{}, map[string]bool{}
	lab := map[string]string{}
	for _, c := range o.ClassList() {
		lab[c.ID] = textutil.NormLabel(c.Label)
	}
	for _, c := range o.ActiveClasses() {
		cls[textutil.NormLabel(c.Label)] = true
		if p := basic.Deref(c.Parent); p != "" {
			edges["isa|"+lab[c.ID]+"|"+lab[p]] = true
		}
	}
	for _, p := range o.ActiveProperties("") {
		r, ok := lab[p.Range]
		if !ok {
			r = p.Range
		}
		edges["prop|"+lab[p.Domain]+"|"+extraction.PredKey(p.Label)+"|"+r] = true
	}
	return cls, edges
}

// stabilityRun discovers on documents, with fresh model answers for a new salt, accepts the result and returns its
// class and edge sets with the readings behind them.
func (h *Harness) stabilityRun(g *Gold, docs []*gold.Document, salt string) (*labelSets, []*extraction.Discovery,
	error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, nil, err
	}
	loc, err := ingestGold(w, g, docs)
	if err != nil {
		return nil, nil, err
	}
	d, err := w.Discovery(h.fresh(salt), extraction.DefaultParams())
	if err != nil {
		return nil, nil, err
	}
	res, err := d.Run(w.Ctx, docIDs(loc, docs), "", "")
	if err != nil {
		return nil, nil, err
	}
	if err := accept(w, res, "eval"); err != nil {
		return nil, nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, nil, err
	}
	c, e := classKeys(o)
	if x, ok := d.(*extraction.Discovery); ok {
		return &labelSets{classes: c, edges: e}, x.Readings(), nil
	}
	return &labelSets{classes: c, edges: e}, nil, nil
}

// stabilityOut is one shuffled run and its 85% subsample.
type stabilityOut struct {
	same, sub *labelSets
	views     []*extraction.Discovery
}

// stabilityPair runs the i-th shuffle of the train corpus and, when asked, a subsample of it, at the same time.
func (h *Harness) stabilityPair(g *Gold, train []*gold.Document, cfg Config, i int, out *stabilityOut) error {
	rng := seeded.New(uint64(cfg.Seed + i))
	docs := append([]*gold.Document{}, train...)
	seeded.Shuffle(rng, docs)
	salt := ""
	if i > 0 {
		salt = fmt.Sprintf("seed%d", i)
	}
	runs := []func() error{func() (err error) {
		out.same, out.views, err = h.stabilityRun(g, docs, salt)
		return err
	}}
	if cfg.Subsample {
		some := subsample(rng, docs)
		runs = append(runs, func() (err error) {
			out.sub, _, err = h.stabilityRun(g, some, "")
			return err
		})
	}
	return Parallel(runs...)
}

// Stability is seed stability: the same train corpus in a different order (with fresh model answers after the first
// run, when a model reads), and 85% subsamples. When every run merges several readings, the gate reads the mean over
// resampled pairs of them instead.
func (h *Harness) Stability(g *Gold, cfg Config) (M, error) {
	train := g.Docs("train")
	outs := make([]stabilityOut, cfg.StabilityRuns)
	runs := make([]func() error, cfg.StabilityRuns)
	for i := range runs {
		runs[i] = func() error { return h.stabilityPair(g, train, cfg, i, &outs[i]) }
	}
	if err := Parallel(runs...); err != nil {
		return nil, err
	}
	var same, sub setList
	var readings []*extraction.Discovery
	k := 0
	for _, o := range outs {
		same, readings, k = append(same, o.same), append(readings, o.views...), len(o.views)
		if o.sub != nil {
			sub = append(sub, o.sub)
		}
	}
	out := M{"runs": cfg.StabilityRuns, "class_jaccard": same.classes(), "run_sets": same.lists(),
		"edge_jaccard": same.edges(), "subsample_class_jaccard": nil, "subsample_edge_jaccard": nil}
	method := "gate: same train corpus, shuffled order, fresh model samples for runs after the first, " +
		"label-level class and edge sets, subsample: 85% samples"
	if cfg.Subsample {
		out["subsample_class_jaccard"], out["subsample_edge_jaccard"] = sub.classes(), sub.edges()
	}
	if k > 1 && len(readings) == k*len(same) && len(same) > 1 {
		out["resampled"] = ResampleStability(readings, k, cfg.StabilityResamples, cfg.Seed)
		method += fmt.Sprintf(", resampled: mean over pairs of disjoint %d-subsets of the %d readings (the gate value)",
			k, len(readings))
	}
	out["method"] = method
	return out, nil
}

// subsample keeps the glossaries and 85% of the other documents.
func subsample(rng *seeded.Rand, docs []*gold.Document) []*gold.Document {
	var out []*gold.Document
	for _, d := range docs {
		if containsStr(d.ID, "glossary") || rng.Random() < 0.85 {
			out = append(out, d)
		}
	}
	return out
}

// setList is the sets of several runs.
type setList []*labelSets

// classes is the class Jaccard over the runs.
func (l setList) classes() float64 {
	xs := make([]map[string]bool, len(l))
	for i, s := range l {
		xs[i] = s.classes
	}
	return metrics.JaccardSets(xs)
}

// edges is the edge Jaccard over the runs.
func (l setList) edges() float64 {
	xs := make([]map[string]bool, len(l))
	for i, s := range l {
		xs[i] = s.edges
	}
	return metrics.JaccardSets(xs)
}

// lists are the runs' sets as JSON.
func (l setList) lists() []any {
	var out []any
	for _, s := range l {
		out = append(out, M{"classes": basic.SortedKeys(s.classes), "edges": edgeLists(s.edges)})
	}
	return out
}

// DemoOntology is the ontology discovery learns from every document of a gold set (what the demo shows).
func DemoOntology(ctx context.Context, e *Env, g *Gold, be extraction.Backend) (*registry.Ontology, error) {
	w, err := e.NewWorld(ctx)
	if err != nil {
		return nil, err
	}
	docs := g.Docs()
	loc, err := ingestGold(w, g, docs)
	if err != nil {
		return nil, err
	}
	if _, err := w.Discover(be, extraction.DefaultParams(), docIDs(loc, docs)); err != nil {
		return nil, err
	}
	return w.Ontology()
}
