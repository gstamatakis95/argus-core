// Package evals runs Argus's evaluations (evals/run.py and the eval commands): all five tiers of the gold-set
// evaluation with the release gates, ablations and the regression test against a previous results file, plus the
// knowledge, temporal, active-review and alignment evaluations. No model is called.
package evals

import (
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// M is a JSON object.
type M = map[string]any

// PipelineVersion is the pinned version of the pipeline under evaluation.
const PipelineVersion = "ccl-0.1.0"

// releaseGate is one release gate. docs/pages/quality.html lists them in plain words.
type releaseGate struct {
	Name, Tier, Kind, Key, Op string
	Threshold                 any
}

// releaseGates are the release gates. The thresholds are first guesses, set before the results were known.
var releaseGates = []releaseGate{
	{"T3 violations, end-to-end", "T3", "hard", "violations_e2e", "<=", 0},
	{"T3 violations, gold-schema", "T3", "hard", "violations_gold_schema", "<=", 0},
	{"Provenance precision", "T4", "hard", "provenance_precision", ">=", 0.95},
	{"Hallucination rate", "T4", "hard", "hallucination_rate", "<=", 0.02},
	{"Unrequested override of a human lock", "T3", "hard", "lock_overrides", "<=", 0},
	{"Fuzzy class F1 (end-to-end)", "T1", "floor", "class_f1_fuzzy", ">=", 0.70},
	{"Taxonomic F1", "T1", "floor", "taxonomic_f1", ">=", 0.60},
	{"Typed relation F1", "T1", "floor", "relation_f1_typed", ">=", 0.55},
	{"Competency-question coverage", "T1", "floor", "cq_coverage", ">=", 0.80},
	{"Seed stability, class Jaccard", "T5", "floor", "stability_class", ">=", 0.85},
	{"Seed stability, edge Jaccard", "T5", "floor", "stability_edge", ">=", 0.85},
	{"Strict triple F1, gold-schema", "T2", "floor", "triple_f1_gold_schema", ">=", 0.65},
	{"Entity linking NIL precision", "T2", "floor", "nil_precision", ">=", 0.90},
	{"B-cubed F1, entity resolution", "T2", "floor", "b_cubed_f1", ">=", 0.90},
	{"False-merge rate, high-stakes types", "T2", "floor", "false_merge_rate", "<", 0.01},
	{"Calibration error vs acceptance, after review (ECE, 10 bins)", "T5", "floor", "ece", "<=", 0.05},
	{"Precision of unflagged facts, Wilson 95% lower bound", "T5", "floor", "auto_commit_wilson", ">=", 0.95},
	{"Facts available without waiting for review", "T5", "floor", "available_share", ">=", 0.95},
	{"Precision of all available facts, before any review", "T5", "floor", "available_precision", ">=", 0.90},
	{"WEC@100 with review", "T5", "slo", "wec_at_100", "<=", 15},
	{"Schema churn per run", "T5", "slo", "schema_churn", "<=", 0.02},
}

// path reads a nested value by keys, nil when any step is missing.
func path(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(M)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// num reads a number as a float.
func num(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// GateInputs are the values the gates read from one run's results.
func GateInputs(res M) M {
	e, g, r, st := res["end_to_end"], res["gold_schema"], res["review_sim"], res["stability"].(M)
	stab := st
	if rs, ok := st["resampled"].(M); ok && len(rs) > 0 {
		stab = rs
	}
	t2 := func(k ...string) any { return path(e, append([]string{"t2_instances"}, k...)...) }
	churn := path(r, "headline", "schema_churn_half_to_full_corpus")
	if a, ok := num(churn); ok {
		if b, ok := num(path(r, "headline", "schema_churn_after_review")); ok && b > a {
			churn = path(r, "headline", "schema_churn_after_review")
		}
	}
	return M{
		"violations_e2e": path(e, "t3_validity", "total"), "violations_gold_schema": path(g, "t3_validity", "total"),
		"provenance_precision": t2("grounding", "provenance_precision"),
		"hallucination_rate":   t2("grounding", "hallucination_rate"),
		"lock_overrides":       path(r, "headline", "unrequested_lock_overrides"),
		"class_f1_fuzzy":       path(e, "t1_schema", "class", "fuzzy", "f1"),
		"taxonomic_f1":         path(e, "t1_schema", "taxonomy", "tf"),
		"relation_f1_typed":    path(e, "t1_schema", "relation", "typed", "f1"),
		"cq_coverage":          path(e, "competency", "coverage"),
		"stability_class":      stab["class_jaccard"], "stability_edge": stab["edge_jaccard"],
		"stability_class_3_runs": st["class_jaccard"], "stability_edge_3_runs": st["edge_jaccard"],
		"triple_f1_gold_schema": path(g, "t2_instances", "triples", "all", "f1"),
		"nil_precision":         t2("entity_linking", "nil", "p"),
		"b_cubed_f1":            t2("entity_resolution", "b_cubed", "f1"),
		"false_merge_rate":      t2("entity_resolution", "false_merge_rate_high_stakes"),
		"ece":                   path(r, "headline", "ece_with_review"),
		"ece_prior_no_review":   t2("confidence", "calibration", "ece"),
		"auto_commit_wilson":    t2("confidence", "auto_commit", "wilson_lower_95"),
		"available_share":       t2("confidence", "available", "share_of_all_facts"),
		"available_precision":   t2("confidence", "available", "precision"),
		"wec_at_100":            path(r, "headline", "wec_at_100_with_review"),
		"schema_churn":          churn,
	}
}

// passes applies a gate's operator.
func passes(op string, a, b float64) bool {
	switch op {
	case "<=":
		return a <= b
	case ">=":
		return a >= b
	}
	return a < b
}

// quickLeavesOut are the inputs a quick run does not measure: they come from the stability runs and the review
// simulation, which it skips.
var quickLeavesOut = map[string]bool{"lock_overrides": true, "stability_class": true, "stability_edge": true,
	"ece": true, "wec_at_100": true, "schema_churn": true}

// EvaluateGates checks every gate against the inputs. A gate without a value fails, unless the run is quick and leaves
// it out on purpose: that one is marked and neither passes nor fails.
func EvaluateGates(inputs M, quick bool) []M {
	out := []M{}
	for _, g := range releaseGates {
		v := inputs[g.Key]
		thr, _ := num(g.Threshold)
		a, isNum := num(v)
		row := M{"gate": g.Name, "tier": g.Tier, "kind": g.Kind, "metric": g.Key, "value": v, "op": g.Op,
			"threshold": g.Threshold, "passed": isNum && passes(g.Op, a, thr)}
		if !isNum && quick && quickLeavesOut[g.Key] {
			row["passed"], row["left_out"] = nil, true
		}
		out = append(out, row)
	}
	return out
}

// Options are the settings of one full evaluation.
type Options struct {
	Quick     bool
	Ablations bool
	Log       func(string)
}

// Pins are the versions and settings a results file was made with.
func Pins(g *pipeline.Gold, cfg pipeline.Config, backend string) M {
	return M{"gold_version": g.Data.GoldVersion, "pipeline_version": PipelineVersion, "backend": backend,
		"embedder": textutil.NewLabelEmbedder(1024).Version(), "theta": cfg.Theta, "alpha": cfg.Alpha,
		"split":     cfg.Split,
		"bootstrap": cfg.Bootstrap, "stability_runs": cfg.StabilityRuns, "commit_threshold": cfg.CommitThreshold,
		"seed": cfg.Seed, "use_rules": cfg.UseRules, "judge_n": cfg.JudgeN}
}

// StripPrivate drops every key that starts with an underscore, at any depth of nested objects.
func StripPrivate(res M) M {
	out := M{}
	for k, v := range res {
		if strings.HasPrefix(k, "_") {
			continue
		}
		if m, ok := v.(M); ok {
			v = StripPrivate(m)
		}
		out[k] = v
	}
	return out
}

// part is one independent piece of a full evaluation, and where its result goes.
type part struct {
	name string
	out  *M
	run  func() (M, error)
}

// runParts runs the parts at the same time and logs how long each took.
func runParts(where string, log func(string), parts []part) error {
	fns := make([]func() error, len(parts))
	for i, p := range parts {
		fns[i] = func() (err error) {
			t0 := time.Now()
			*p.out, err = p.run()
			log(fmt.Sprintf("%s: %s in %.1fs", where, p.name, time.Since(t0).Seconds()))
			return err
		}
	}
	return pipeline.Parallel(fns...)
}

// RunAll runs a full evaluation: the settings, the gates, the ablations and the summary. The parts run at the same
// time. A quick run has the end-to-end and gold-schema settings only, so the gates on stability and review are left
// out.
func RunAll(h *pipeline.Harness, g *pipeline.Gold, opt Options) (M, error) {
	t0 := time.Now()
	h, unusable := h.Watched()
	cfg := h.Cfg
	if opt.Log == nil {
		opt.Log = func(string) {}
	}
	var e, gs, st, r, ab M
	parts := []part{{"end-to-end", &e, func() (M, error) { return h.EndToEnd(g, nil, cfg) }},
		{"gold schema", &gs, func() (M, error) { return h.GoldSchema(g, cfg) }}}
	if !opt.Quick {
		parts = append(parts, part{"stability", &st, func() (M, error) { return h.Stability(g, cfg) }},
			part{"review simulation", &r, func() (M, error) { return h.ReviewSim(g, cfg, 5) }})
	}
	if opt.Ablations && !opt.Quick {
		parts = append(parts, part{"ablations", &ab, func() (M, error) { return ablations(h, g, cfg) }})
	}
	if err := runParts(g.Data.Domain+"/"+cfg.Split, opt.Log, parts); err != nil {
		return nil, err
	}
	out := M{"pins": Pins(g, cfg, h.Backend().Name()), "domain": g.Data.Domain, "split": cfg.Split,
		"end_to_end": StripPrivate(e), "gold_schema": StripPrivate(gs), "stability": st, "review_sim": r}
	in := GateInputs(out)
	out["gate_inputs"], out["gates"] = in, EvaluateGates(in, opt.Quick)
	unusable.Into(out)
	if ab != nil {
		ab["baseline"] = brief(e)
		out["ablations"] = ab
	}
	out["summary"] = summary(out["gates"].([]M), time.Since(t0).Seconds(), path(e, "usage"))
	return out, nil
}

// ablations reruns the end-to-end setting with one thing changed at a time.
func ablations(h *pipeline.Harness, g *pipeline.Gold, cfg pipeline.Config) (M, error) {
	single := extraction.DefaultParams()
	single.MaxPasses = 1
	low := extraction.DefaultParams()
	low.MinPairs, low.MinDocs = 2, 1
	specs := []struct {
		name string
		p    *extraction.Params
		thr  float64
	}{{"discovery_single_pass", &single, 0}, {"discovery_low_support", &low, 0}, {"commit_threshold_0.6", nil, 0.6},
		{"commit_threshold_0.9", nil, 0.9}}
	briefs := make([]M, len(specs))
	runs := make([]func() error, len(specs))
	for i, x := range specs {
		c := cfg
		if x.thr > 0 {
			c.CommitThreshold = x.thr
		}
		runs[i] = func() error {
			e, err := h.EndToEnd(g, x.p, c)
			if err == nil {
				briefs[i] = brief(e)
			}
			return err
		}
	}
	if err := pipeline.Parallel(runs...); err != nil {
		return nil, err
	}
	ab := M{}
	for i, x := range specs {
		ab[x.name] = briefs[i]
	}
	return ab, nil
}

// brief is the headline of one end-to-end run.
func brief(e M) M {
	t1 := func(k ...string) any { return path(e, append([]string{"t1_schema"}, k...)...) }
	t2 := func(k ...string) any { return path(e, append([]string{"t2_instances"}, k...)...) }
	return M{"class_f1": t1("class", "fuzzy", "f1"), "relation_f1_typed": t1("relation", "typed", "f1"),
		"attribute_f1": t1("attribute", "fuzzy", "f1"), "taxonomic_f1": t1("taxonomy", "tf"),
		"triple_f1": t2("triples", "all", "f1"), "triple_p": t2("triples", "all", "p"),
		"triple_r": t2("triples", "all", "r"), "auto_commit_n": t2("confidence", "auto_commit", "n"),
		"auto_commit_precision": t2("confidence", "auto_commit", "precision"),
		"review_queue_n":        t2("confidence", "review_queue", "n"),
		"cq_coverage":           path(e, "competency", "coverage")}
}

// summary counts the gates that pass.
func summary(gates []M, seconds float64, usage any) M {
	hard, passed := true, 0
	failed := []any{}
	for _, g := range gates {
		if g["kind"] == "hard" && g["passed"] != true && g["left_out"] != true {
			hard = false
		}
		if g["passed"] == true {
			passed++
		}
		if g["passed"] == false {
			failed = append(failed, g["gate"])
		}
	}
	return M{"hard_gates_passed": hard, "gates_passed": passed, "gates_total": len(gates), "failed": failed,
		"seconds": basic.Round(seconds, 1), "usage": usage}
}

// Load reads a results file.
func Load(file string) (M, error) {
	b, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return nil, err
	}
	var out M
	return out, json.Unmarshal(b, &out)
}

// LoadGold regenerates a synthetic gold set from its seed, or reads one from a file.
func LoadGold(domain, file string) (*pipeline.Gold, error) {
	var s *gold.Set
	var err error
	if file != "" {
		s, err = gold.Load(file)
	} else {
		s, err = gold.Generate(domain, gold.Seed)
	}
	if err != nil {
		return nil, err
	}
	return pipeline.NewGold(s), nil
}

// Does the active review order earn its keep? Synthetic corpora are read by
// the agents, a reviewer who knows the gold answers works through a queue a batch at a time, and each ordering is
// scored by how fast it finds the wrong facts and how well the confidence fits the facts nobody has looked at.
// Natural worlds use the rule-based extractor as it is, noisy worlds wrap it so that some facts are corrupted on
// purpose, more often for some wordings, while their stated confidence barely moves.

// The seeds, domains, batch size and review budgets of the experiment.
var (
	DevSeeds      = []int{7, 8, 9}
	TestSeeds     = []int{11, 12, 13, 14, 15}
	activeDomains = []string{"saas_support", "insurance_claims"}
	budgets       = []float64{0.1, 0.2, 0.3}
)

// batch is how many facts a reviewer takes at a time.
const batch = 10

// unitHash is a number in [0, 1) from a hash of the parts (active._u).
func unitHash(parts ...any) float64 {
	s := make([]string, len(parts))
	for i, p := range parts {
		s[i] = fmt.Sprint(p)
	}
	h := sha256.Sum256([]byte(strings.Join(s, "|")))
	n, _ := new(big.Int).SetString(hex.EncodeToString(h[:])[:12], 16)
	f, _ := new(big.Float).SetInt(n).Float64()
	return f / float64(int64(1)<<48)
}

// Noisy is the rule-based extractor made to be wrong in patches: a fact is corrupted with probability base, times
// hardMult when the first word of its predicate is one of the seed's hard words, times hedgedMult when it is not a
// plain assertion. A relation moves to another entity nearby, a value changes a digit, else the status flips. The
// stated confidence drops by 0.15 for a third of them.
type Noisy struct {
	*extraction.Heuristic
	Seed                       int
	Base, HardMult, HedgedMult float64
}

// NewNoisy is the noisy extractor of a seed with the default rates.
func NewNoisy(seed int) *Noisy {
	return &Noisy{Heuristic: extraction.NewHeuristic(), Seed: seed, Base: 0.04, HardMult: 9.0, HedgedMult: 3.0}
}

// Name names the backend.
func (n *Noisy) Name() string { return "heuristic+noise" }

// hard tells whether a predicate's first word is one the seed made hard.
func (n *Noisy) hard(pred string) bool {
	w := ""
	if f := strings.Fields(pred); len(f) > 0 {
		w = strings.ToLower(f[0])
		if r := []rune(w); len(r) > 5 {
			w = string(r[:5])
		}
	}
	return unitHash(n.Seed, "hard", w) < 0.2
}

// target is what a fact is about: its object, else its value.
func target(f *extraction.RawFact) string {
	if f.HasObject && f.Object != "" {
		return f.Object
	}
	if f.HasValue {
		return f.Value
	}
	return "None"
}

// Extract reads a chunk with the rules and corrupts some facts.
func (n *Noisy) Extract(ctx context.Context, ch extraction.Chunk, schema *extraction.SchemaView,
	docCtx map[string]any) (*extraction.Extraction, error) {
	out, err := n.Heuristic.Extract(ctx, ch, schema, docCtx)
	if err != nil || out == nil {
		return out, err
	}
	var names []string
	for _, m := range out.Mentions {
		if !m.Pronoun {
			names = append(names, m.Text)
		}
	}
	for _, f := range out.Facts {
		rate := n.Base
		if n.hard(f.Predicate) {
			rate *= n.HardMult
		}
		if f.Status != "asserted" {
			rate *= n.HedgedMult
		}
		if unitHash(n.Seed, "hit", f.Quote, f.Predicate, target(f)) >= rate {
			continue
		}
		corrupt(f, names, seeded.NewString(fmt.Sprintf("%d|%s|%s", n.Seed, f.Quote, f.Predicate)))
	}
	return out, nil
}

// corrupt makes one fact wrong.
func corrupt(f *extraction.RawFact, names []string, rng *seeded.Rand) {
	others, digits := otherNames(f, names), digitsOf(f.Value)
	how := rng.Random()
	switch {
	case f.HasObject && len(others) > 0 && how < 0.7:
		f.Object, f.ObjectType = seeded.Choice(rng, others), ""
	case f.HasValue && len(digits) > 0 && how < 0.7:
		v := []rune(f.Value)
		i := seeded.Choice(rng, digits)
		v[i] = rune('0' + (int(v[i]-'0')+rng.RandInt(1, 8))%10)
		f.Value = string(v)
	case f.Status == "asserted":
		f.Status = "negated"
	default:
		f.Status = "asserted"
	}
	if rng.Random() < 0.33 {
		f.Confidence = max(0.3, f.Confidence-0.15)
	}
}

// otherNames are the names a wrong object can be drawn from: every one but the fact's own arguments.
func otherNames(f *extraction.RawFact, names []string) []string {
	set := map[string]bool{}
	for _, nm := range names {
		if nm != f.Subject && (!f.HasObject || nm != f.Object) {
			set[nm] = true
		}
	}
	return basic.SortedKeys(set)
}

// digitsOf are the positions of the digits of a value.
func digitsOf(v string) []int {
	var out []int
	for i, r := range []rune(v) {
		if unicode.IsDigit(r) {
			out = append(out, i)
		}
	}
	return out
}

// ARow is one extracted fact of a world with what the learner reads and the gold verdict.
type ARow struct {
	review.FactRow
	V1    float64
	Conf0 float64
	OK    bool
}

// AWorld is one corpus read by the agents.
type AWorld struct {
	Domain string
	Seed   int
	Noisy  bool
	Rows   []*ARow
}

// oracleVerdicts is what a reviewer who knows the gold would say about every fact: keep it or not.
func oracleVerdicts(w *pipeline.World, g *pipeline.Gold, loc *pipeline.LocatedSet) (map[string]bool, error) {
	facts, err := pipeline.StateFacts(w, g, loc, pipeline.DefaultConfig())
	if err != nil {
		return nil, err
	}
	truth := map[[3]string]map[string]bool{}
	for _, v := range loc.All() {
		for _, f := range v.Facts {
			k := [3]string{f.S, f.P, f.O}
			if truth[k] == nil {
				truth[k] = map[string]bool{}
			}
			truth[k][f.Status] = true
		}
	}
	out := map[string]bool{}
	for id, p := range facts {
		out[id] = truth[[3]string{p.S, p.P, p.O}][p.Status]
	}
	return out, nil
}

// BuildActiveWorld reads one synthetic corpus with the agents and returns one row per extracted fact.
func BuildActiveWorld(ctx context.Context, pe *pipeline.Env, domain string, seed int, noisy bool) (*AWorld, error) {
	gs, err := goldSet(domain, seed)
	if err != nil {
		return nil, err
	}
	var be extraction.Backend = extraction.NewHeuristic()
	if noisy {
		be = NewNoisy(seed)
	}
	w, err := pe.NewServiceWorld(ctx)
	if err != nil {
		return nil, err
	}
	loc, err := pipeline.IngestGold(w, gs, gs.Docs())
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, v := range loc.All() {
		ids = append(ids, v.DocID)
	}
	if _, err := w.Discover(be, extraction.DefaultParams(), ids); err != nil {
		return nil, err
	}
	if _, err := w.Populate(be, extraction.DefaultPopParams(), ids); err != nil {
		return nil, err
	}
	if _, err := w.K.AfterPopulation(w.Ctx, nil); err != nil {
		return nil, err
	}
	verdict, err := oracleVerdicts(w, gs, loc)
	if err != nil {
		return nil, err
	}
	rows, err := worldRows(w, verdict)
	if err != nil {
		return nil, err
	}
	return &AWorld{Domain: domain, Seed: seed, Noisy: noisy, Rows: renameRows(rows, domain, seed)}, nil
}

// goldSet regenerates a gold set from a seed.
func goldSet(domain string, seed int) (*pipeline.Gold, error) {
	s, err := goldGenerate(domain, seed)
	if err != nil {
		return nil, err
	}
	return pipeline.NewGold(s), nil
}

// named is a fact row with the name it is renamed by.
type named struct {
	row  *ARow
	name string
}

// worldRows are the agent facts in the fixed queue, with their queue parts, conflicts and verdicts.
func worldRows(w *pipeline.World, verdict map[string]bool) ([]named, error) {
	q, err := w.Rv.WorkQueue(w.Ctx, review.QueueQuery{Actor: "eval", Scope: "all", Kind: "fact", Limit: 1_000_000,
		Order: "classic"})
	if err != nil {
		return nil, err
	}
	v1 := map[string]*review.QueueItem{}
	for _, it := range q.Items {
		v1[it.ID] = it
	}
	st := w.K.Store()
	entRows, err := st.Rows(w.Ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	ents := map[string]store.Row{}
	for _, e := range entRows {
		ents[store.Str(e, "id")] = e
	}
	live, err := st.Rows(w.Ctx, knowledge.Assertions, store.Query{Where: expr.In("status", "committed", "pending")})
	if err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	clash := review.Clashing(w.Ctx, live, o)
	all, err := w.Assertions()
	if err != nil {
		return nil, err
	}
	label := labels(o)
	var out []named
	for _, a := range all {
		id, s := store.Str(a, "id"), store.Str(a, "status")
		it, ok := v1[id]
		if store.Str(a, "origin") != "agent" || (s != "committed" && s != "pending") || !ok {
			continue
		}
		r := rowOf(a, it, ents, label)
		r.Clash, r.OK = clash[id], verdict[id]
		out = append(out, named{row: r, name: factName(a, ents, label)})
	}
	return out, nil
}

// rowOf is a fact with its place in the fixed queue.
func rowOf(a store.Row, it *review.QueueItem, ents map[string]store.Row, label func(string) string) *ARow {
	r := &ARow{FactRow: review.FactRow{ID: store.Str(a, "id"), Features: store.Map(a, "features"),
		PropertyID: label(store.Str(a, "property_id")), AssertionStatus: store.Str(a, "assertion_status"),
		Impact: it.Parts["impact"], Risk: it.Parts["risk"]}, V1: float64(it.Score),
		Conf0: store.Float(a, "confidence")}
	if e, ok := ents[store.Str(a, "subject_id")]; ok {
		r.ClassID = label(store.Str(e, "class_id"))
	}
	if r.Features == nil {
		r.Features = map[string]any{}
	}
	return r
}

// labels names classes and properties by what they are called, a property with the class it belongs to, since their ids
// are random.
func labels(o *registry.Ontology) func(string) string {
	return func(id string) string {
		if c, ok := o.Classes[id]; ok {
			return c.Label
		}
		if p, ok := o.Properties[id]; ok {
			if c, ok := o.Classes[p.Domain]; ok {
				return c.Label + "." + p.Label
			}
			return p.Label
		}
		return id
	}
}

// factName names a fact by what it says, so that a run is reproducible whatever ids the store drew.
func factName(a store.Row, ents map[string]store.Row, label func(string) string) string {
	name := func(id string) any {
		if e, ok := ents[id]; ok && id != "" {
			return store.Str(e, "name")
		}
		return nil
	}
	return strings.Join([]string{label(store.Str(a, "property_id")), basic.Show(name(store.Str(a, "subject_id"))),
		basic.Show(name(store.Str(a, "object_id"))), basic.Show(a["value_norm"]), basic.Show(a["confidence"])}, "|")
}

// renameRows gives every fact an id made from its name and sorts the rows by it.
func renameRows(rows []named, domain string, seed int) []*ARow {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].name != rows[j].name {
			return rows[i].name < rows[j].name
		}
		return !rows[i].row.OK && rows[j].row.OK
	})
	seen := map[string]int{}
	out := make([]*ARow, len(rows))
	for i, r := range rows {
		seen[r.name]++
		h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%s|%d", domain, seed, r.name, seen[r.name])))
		r.row.ID = hex.EncodeToString(h[:])[:16]
		out[i] = r.row
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// The review sessions of the active-review evaluation: each ordering reviews a budget of facts, the learner is
// fitted on the verdicts, and what is left is scored, then the worlds are pooled and the gates checked.

// goldGenerate regenerates a synthetic gold set.
func goldGenerate(domain string, seed int) (*gold.Set, error) {
	return gold.Generate(domain, seed)
}

// Strategies are the orderings compared.
var Strategies = []string{"random", "confidence", "queue_v1", "active", "active_fix", "learned_conf", "random+learner"}

// learns tells which orderings show the learned confidence on what is left.
var learns = map[string]bool{"active": true, "active_fix": true, "learned_conf": true, "random+learner": true}

// learnerPrecision is active.PRECISION, the prior precisions of the learner's weight groups.
var learnerPrecision = M{"bias": 8.0, "stated": 8.0, "dense": 4.0, "prop": 0.3, "pred": 0.3, "cls": 6.0,
	"picked": 0.5}

// sessionOut is one review session: the order reviewed and the confidence shown for what is left.
type sessionOut struct {
	order    []string
	left     []*ARow
	pStatic  []float64
	pLearned []float64
}

// labelledOf are the reviewed facts with their verdicts.
func labelledOf(order []string, byID map[string]*ARow) []review.Labelled {
	out := make([]review.Labelled, len(order))
	for i, id := range order {
		out[i] = review.Labelled{Row: byID[id].FactRow, Kept: byID[id].OK}
	}
	return out
}

// factRows are the learner's view of the rows.
func factRows(rows []*ARow) []review.FactRow {
	out := make([]review.FactRow, len(rows))
	for i, r := range rows {
		out[i] = r.FactRow
	}
	return out
}

// idsOf lists the ids of rows.
func idsOf(rows []*ARow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

// strategyOrder is the review order a strategy uses: the chosen one, or an ablation of its weights.
func strategyOrder(strategy string, o review.Orderer) review.Orderer {
	d := review.DefaultWeights()
	w, ok := o.(review.Weights)
	if !ok {
		w = d
	}
	switch strategy {
	case "active_fix":
		return review.Weights{Fix: w.Fix + w.Learn, Learn: 0, Risk: w.Risk, ImpactFloor: w.ImpactFloor,
			LearnScale: w.LearnScale, SpotEvery: d.SpotEvery}
	case "learned_conf":
		return review.Weights{Fix: 1, Learn: 0, Risk: 0, ImpactFloor: 1, LearnScale: d.LearnScale,
			SpotEvery: d.SpotEvery}
	}
	return o
}

// orderOf is the review order of a strategy over a budget.
func orderOf(rows []*ARow, strategy string, budget, seed int, o review.Orderer) []string {
	rng := seeded.NewString(fmt.Sprintf("%s|%d", strategy, seed))
	byID := map[string]*ARow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	switch strategy {
	case "random":
		ids := idsOf(rows)
		seeded.Shuffle(rng, ids)
		return ids[:min(budget, len(ids))]
	case "confidence", "queue_v1":
		tie := map[string]float64{}
		for _, r := range rows {
			tie[r.ID] = rng.Random()
		}
		key := func(r *ARow) float64 { return r.Conf0 }
		if strategy == "queue_v1" {
			key = func(r *ARow) float64 { return -r.V1 }
		}
		s := append([]*ARow{}, rows...)
		sort.SliceStable(s, func(i, j int) bool {
			if key(s[i]) != key(s[j]) {
				return key(s[i]) < key(s[j])
			}
			return tie[s[i].ID] < tie[s[j].ID]
		})
		return idsOf(s)[:min(budget, len(s))]
	}
	return activeOrder(rows, byID, budget, strategyOrder(strategy, o))
}

// activeOrder learns from each batch of verdicts, re-scores and takes the next batch.
func activeOrder(rows []*ARow, byID map[string]*ARow, budget int, o review.Orderer) []string {
	var order []string
	done := map[string]bool{}
	all := idsOf(rows)
	pool := factRows(rows)
	for len(order) < budget && len(done) < len(rows) {
		seen := map[string]bool{}
		for _, id := range order {
			seen[id] = true
		}
		model := review.Fit(labelledOf(order, byID), pool, review.SpotSample(all, seen))
		var left []review.FactRow
		for _, r := range rows {
			if !done[r.ID] {
				left = append(left, r.FactRow)
			}
		}
		sc := o.Order(model, left, batch)
		for _, s := range sc[:min(batch, budget-len(order), len(sc))] {
			order = append(order, s.ID)
			done[s.ID] = true
		}
	}
	return order
}

// session reviews a budget of facts in a strategy's order and scores what is left.
func session(rows []*ARow, strategy string, budget, seed int, o review.Orderer) sessionOut {
	order := orderOf(rows, strategy, budget, seed, o)
	byID := map[string]*ARow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	seen := map[string]bool{}
	for _, id := range order {
		seen[id] = true
	}
	out := sessionOut{order: order}
	for _, r := range rows {
		if !seen[r.ID] {
			out.left = append(out.left, r)
			out.pStatic = append(out.pStatic, r.Conf0)
		}
	}
	spot := seen
	if strategy != "random" {
		spot = review.SpotSample(idsOf(rows), seen)
	}
	learned := review.Fit(labelledOf(order, byID), factRows(rows), spot)
	if len(out.left) > 0 {
		out.pLearned, _, _ = learned.Predict(factRows(out.left))
	}
	return out
}

// fptr reads an optional score.
func fptr(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// measure scores one session.
func measure(rows []*ARow, s sessionOut, learned bool) M {
	byID := map[string]*ARow{}
	wrong := 0
	for _, r := range rows {
		byID[r.ID] = r
		wrong += basic.Bit(!r.OK)
	}
	found := 0
	for _, id := range s.order {
		found += basic.Bit(!byID[id].OK)
	}
	p := s.pStatic
	if learned {
		p = s.pLearned
	}
	y := make([]bool, len(s.left))
	est := 0.0
	for i, r := range s.left {
		y[i] = r.OK
	}
	for _, x := range p {
		est += 1 - x
	}
	return M{"reviewed": len(s.order), "wrong": wrong, "found": found, "left_wrong": wrong - found,
		"brier": fptr(review.Brier(p, y)), "ece": fptr(review.ECE(p, y, 10)), "auroc": fptr(review.AUROC(p, y)),
		"est_left_wrong": basic.Round(est, 2)}
}

// roundHalf rounds to an integer, half to even.
func roundHalf(x float64) int {
	return int(math.RoundToEven(x))
}

// runWorld runs every strategy over one world.
func runWorld(w *AWorld, strategies []string, wts review.Orderer, repeats int) M {
	rows, n := w.Rows, len(w.Rows)
	wrong := 0
	for _, r := range rows {
		wrong += basic.Bit(!r.OK)
	}
	out := M{"domain": w.Domain, "seed": w.Seed, "noisy": w.Noisy, "facts": n, "wrong": wrong}
	perStrategy := M{}
	top := budgets[len(budgets)-1]
	for _, st := range strategies {
		base := st
		if st == "random+learner" {
			base = "random"
		}
		reps := 1
		if base == "random" || base == "confidence" || base == "queue_v1" {
			reps = repeats
		}
		per := map[string][]M{}
		var curve []float64
		for rep := range reps {
			full := session(rows, base, max(1, roundHalf(top*float64(n))), rep, wts)
			curve = addCurve(curve, full.order, rows)
			for _, b := range budgets {
				k := max(1, roundHalf(b*float64(n)))
				part := full
				if b != top {
					part = session(rows, base, k, rep, wts)
				}
				per[decimal(b)] = append(per[decimal(b)], measure(rows, part, learns[st]))
			}
		}
		perStrategy[st] = M{"at": aggregate(per), "curve": scaleCurve(curve, reps)}
	}
	out["strategies"] = perStrategy
	return out
}

// decimal writes a budget or a threshold with at least one decimal.
func decimal(x float64) string {
	s := strconv.FormatFloat(x, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// addCurve adds a session's running count of wrong facts found.
func addCurve(acc []float64, order []string, rows []*ARow) []float64 {
	byID := map[string]*ARow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	c := 0.0
	hits := make([]float64, len(order))
	for i, id := range order {
		if !byID[id].OK {
			c++
		}
		hits[i] = c
	}
	if acc == nil {
		return hits
	}
	for i := range min(len(acc), len(hits)) {
		acc[i] += hits[i]
	}
	return acc[:min(len(acc), len(hits))]
}

// scaleCurve divides the summed curve by the repeats.
func scaleCurve(c []float64, reps int) []any {
	out := []any{}
	for _, x := range c {
		out = append(out, basic.Round(x/float64(reps), 2))
	}
	return out
}

// aggregate averages the measures of the repeats at each budget.
func aggregate(per map[string][]M) M {
	agg := M{}
	for b, ms := range per {
		a := M{}
		for k := range ms[0] {
			sum, ok := 0.0, true
			for _, m := range ms {
				v, isNum := num(m[k])
				if m[k] == nil || !isNum {
					ok = false
					break
				}
				sum += v
			}
			a[k] = nil
			if ok {
				a[k] = basic.Round(sum/float64(len(ms)), 4)
			}
		}
		agg[b] = a
	}
	return agg
}

// summarise pools the worlds: errors found over errors present, and the mean of the calibration numbers.
func summarise(worlds []M, strategies []string) M {
	out := M{}
	for _, st := range strategies {
		sb := M{}
		for _, b := range budgets {
			var ms []M
			for _, w := range worlds {
				if w["wrong"].(int) > 0 {
					ms = append(ms, path(w, "strategies", st, "at", decimal(b)).(M))
				}
			}
			sb[decimal(b)] = pooled(ms)
		}
		out[st] = sb
	}
	return out
}

// pooled pools the measures of several worlds at one budget.
func pooled(ms []M) M {
	sum := func(k string) float64 {
		s := 0.0
		for _, m := range ms {
			v, _ := num(m[k])
			s += v
		}
		return s
	}
	mean := func(k string) any {
		var vals []float64
		for _, m := range ms {
			if v, ok := num(m[k]); ok && m[k] != nil {
				vals = append(vals, v)
			}
		}
		if len(vals) == 0 {
			return nil
		}
		s := 0.0
		for _, v := range vals {
			s += v
		}
		return basic.Round(s/float64(len(vals)), 4)
	}
	cerr := 0.0
	for _, m := range ms {
		a, _ := num(m["est_left_wrong"])
		b, _ := num(m["left_wrong"])
		cerr += math.Abs(a - b)
	}
	var share any
	if w := sum("wrong"); w > 0 {
		share = basic.Round(sum("found")/w, 4)
	}
	return M{"found_share": share, "hit_rate": basic.Round(sum("found")/math.Max(1, sum("reviewed")), 4),
		"brier_left": mean("brier"), "ece_left": mean("ece"), "auroc_left": mean("auroc"),
		"count_error": basic.Round(cerr/math.Max(1, float64(len(ms))), 2)}
}

// agate is one gate of the active-review evaluation.
type agate struct {
	id, text, part string
	fn             func(s func(st, b, k string) float64) float64
	op             string
	thr            float64
}

// agates are the gates (active.GATES).
var agates = []agate{
	{"A1", "natural worlds: wrong facts found after reviewing 20%, active over queue_v1", "natural",
		func(s func(string, string, string) float64) float64 {
			return s("active", "0.2", "found_share") / math.Max(1e-9, s("queue_v1", "0.2", "found_share"))
		}, ">=", 1.5},
	{"A2", "noisy worlds: wrong facts found after reviewing 20%, active over queue_v1", "noisy",
		func(s func(string, string, string) float64) float64 {
			return s("active", "0.2", "found_share") / math.Max(1e-9, s("queue_v1", "0.2", "found_share"))
		}, ">=", 1.1},
	{"A3", "noisy worlds: active finds at least as many as least-confident-first after 20%", "noisy",
		func(s func(string, string, string) float64) float64 {
			return s("active", "0.2", "found_share") - s("confidence", "0.2", "found_share")
		}, ">=", 0.0},
	{"A4", "noisy worlds: calibration error (ECE) of the confidence on facts still unchecked after 20%, active",
		"noisy", func(s func(string, string, string) float64) float64 { return s("active", "0.2", "ece_left") },
		"<=", 0.05},
	{"A5", "noisy worlds: that ECE is no worse than out of the box on what queue_v1 leaves unchecked", "noisy",
		func(s func(string, string, string) float64) float64 {
			return s("queue_v1", "0.2", "ece_left") - s("active", "0.2", "ece_left")
		}, ">=", 0.0},
	{"A6", "noisy worlds: Brier score on facts still unchecked after 20% is lower with active than with queue_v1",
		"noisy", func(s func(string, string, string) float64) float64 {
			return s("queue_v1", "0.2", "brier_left") - s("active", "0.2", "brier_left")
		}, ">", 0.0},
	{"A7", "noisy worlds: on the same random 20%, learning lowers the Brier score of the other 80%", "noisy",
		func(s func(string, string, string) float64) float64 {
			return s("random", "0.2", "brier_left") - s("random+learner", "0.2", "brier_left")
		}, ">", 0.0},
	{"A8", "noisy worlds: the estimate of wrong facts still unchecked is off by no more than out of the box", "noisy",
		func(s func(string, string, string) float64) float64 {
			return s("queue_v1", "0.2", "count_error") - s("active", "0.2", "count_error")
		}, ">=", 0.0},
}

// activeGates checks the gates on the pooled summary.
func activeGates(summary M) []M {
	out := []M{}
	for _, g := range agates {
		part := summary[g.part].(M)
		get := func(st, b, k string) float64 {
			v, ok := num(path(part, st, b, k))
			if !ok {
				return math.NaN()
			}
			return v
		}
		v := g.fn(get)
		ok := false
		var val any
		if !math.IsNaN(v) {
			val = basic.Round(v, 4)
			ok = passes(g.op, v, g.thr) || (g.op == ">" && v > g.thr)
			if g.op == ">" {
				ok = v > g.thr
			}
		}
		out = append(out, M{"id": g.id, "gate": g.text, "value": val, "threshold": g.op + " " + decimal(g.thr),
			"passed": ok})
	}
	return out
}

// RunActive builds every world and runs the experiment, the worlds at the same time.
func RunActive(ctx context.Context, pe *pipeline.Env, seeds []int, log func(string)) (M, error) {
	ctx, err := pe.Choose(ctx)
	if err != nil {
		return nil, err
	}
	wts, err := review.ChosenOrder(ctx)
	if err != nil {
		return nil, err
	}
	worlds := make([]M, 2*len(activeDomains)*len(seeds))
	runs := make([]func() error, 0, len(worlds))
	for _, noisy := range []bool{false, true} {
		for _, d := range activeDomains {
			for _, s := range seeds {
				i := len(runs)
				runs = append(runs, func() error {
					w, err := BuildActiveWorld(ctx, pe, d, s, noisy)
					if err != nil {
						return err
					}
					log(fmt.Sprintf("active: %s seed %d noisy=%v: %d facts", d, s, noisy, len(w.Rows)))
					worlds[i] = runWorld(w, Strategies, wts, 5)
					return nil
				})
			}
		}
	}
	if err := pipeline.Parallel(runs...); err != nil {
		return nil, err
	}
	var nat, noi []M
	for _, w := range worlds {
		if w["noisy"] == true {
			noi = append(noi, w)
		} else {
			nat = append(nat, w)
		}
	}
	ws := []any{}
	for _, w := range worlds {
		ws = append(ws, w)
	}
	res := M{"seeds": seeds, "batch": batch, "budgets": budgets, "weights": wts, "precision": learnerPrecision,
		"worlds": ws, "summary": M{"natural": summarise(nat, Strategies), "noisy": summarise(noi, Strategies)}}
	res["gates"] = activeGates(res["summary"].(M))
	return res, nil
}

// The alignment matcher scored on the labelled set of the two demo
// domains, whose ontologies are what the heuristic agents learn from each synthetic corpus.

// alignDomains are the demo domains of the labelled set, in a fixed order.
var alignDomains = []string{"saas_support", "insurance_claims"}

// demoOntology is the ontology discovery learns from every document of a domain's synthetic corpus.
func demoOntology(ctx context.Context, pe *pipeline.Env, domain string) (*registry.Ontology, error) {
	g, err := LoadGold(domain, "")
	if err != nil {
		return nil, err
	}
	return pipeline.DemoOntology(ctx, pe, g, extraction.NewHeuristic())
}

// AlignResult is the labelled-set evaluation.
type AlignResult struct {
	Embedder     string                   `json:"embedder"`
	MissingTerms []string                 `json:"missing_terms"`
	Domains      map[string]align.Metrics `json:"domains"`
	All          align.Metrics            `json:"all"`
	Gates        []align.Gate             `json:"gates"`
	Rows         []align.EvalRow          `json:"-"`
}

// RunAlign scores the matcher on both demo domains.
func RunAlign(ctx context.Context, pe *pipeline.Env, embedder string) (*AlignResult, error) {
	ix, err := align.GetIndex(embedder)
	if err != nil {
		return nil, err
	}
	reg, err := align.Vocabularies()
	if err != nil {
		return nil, err
	}
	out := &AlignResult{Embedder: ix.Embedder.Name, MissingTerms: align.CheckGold(reg),
		Domains: map[string]align.Metrics{}}
	if out.MissingTerms == nil {
		out.MissingTerms = []string{}
	}
	for _, dom := range alignDomains {
		o, err := demoOntology(ctx, pe, dom)
		if err != nil {
			return nil, err
		}
		rows := align.EvalSlots(o, dom, ix)
		out.Rows = append(out.Rows, rows...)
		out.Domains[dom] = align.EvalMetrics(rows)
	}
	out.All = align.EvalMetrics(out.Rows)
	out.Gates = align.Gates(out.All)
	return out, nil
}

// What reads the documents of an evaluation: the rules, which cost nothing, or a model.

// ErrNoDatabase is returned when an evaluation needs Postgres and no URL was given.
var ErrNoDatabase = errors.New("this evaluation needs a database")

// ErrModelOff is returned when a model run was asked for and the settings turn model calls off.
var ErrModelOff = errors.New("the settings turn model calls for extraction off (llm.off)")

// Rules makes the rules backend.
func Rules() extraction.Backend { return extraction.NewHeuristic() }

// Model is the model backend with every sample it draws named in the context of the request, as replay wants it. The
// backend itself keeps fresh runs, readings and votes apart only in its own cache, and sends the same request for each.
type Model struct {
	*extraction.Model
	salt string
	view int
}

// Again is the backend with counters of its own, and with fresh answers for a new salt.
func (m *Model) Again(salt string) extraction.Backend {
	return m.over(m.Model.Again(salt), m.salt+salt, m.view)
}

// ForView is the backend for one reading of the corpus.
func (m *Model) ForView(i int) extraction.Backend {
	return m.over(m.Model.ForView(i), m.salt, i)
}

// over is a variant of the backend with its samples named.
func (m *Model) over(be extraction.Backend, salt string, view int) extraction.Backend {
	x, ok := be.(*extraction.Model)
	if !ok {
		return be
	}
	return &Model{Model: x, salt: salt, view: view}
}

// vote names the sample of one of several votes. The first is the run's own.
func (m *Model) vote(ctx context.Context, i int) context.Context {
	if i == 0 {
		return replay.WithSample(ctx, m.salt)
	}
	return replay.WithSample(ctx, fmt.Sprintf("%s#s%d", m.salt, i))
}

// Extract reads a chunk, for the reading this backend is for.
func (m *Model) Extract(ctx context.Context, ch extraction.Chunk, s *extraction.SchemaView, doc map[string]any) (
	*extraction.Extraction, error) {
	name := m.salt
	if m.view > 0 {
		name = fmt.Sprintf("%s#v%d", name, m.view)
	}
	return m.Model.Extract(replay.WithSample(ctx, name), ch, s, doc)
}

// Define writes a definition.
func (m *Model) Define(ctx context.Context, c extraction.ConceptCard, usages []string) (string, error) {
	return m.Model.Define(m.vote(ctx, 0), c, usages)
}

// SameConcept compares two concepts.
func (m *Model) SameConcept(ctx context.Context, a, b extraction.ConceptCard) (string, float64, error) {
	return m.Model.SameConcept(m.vote(ctx, 0), a, b)
}

// ChooseParent picks a parent class.
func (m *Model) ChooseParent(ctx context.Context, c extraction.ConceptCard, among []extraction.ConceptCard) (int,
	float64, error) {
	return m.Model.ChooseParent(m.vote(ctx, 0), c, among)
}

// Repair picks the property that says what a fact's sentence says.
func (m *Model) Repair(ctx context.Context, f *extraction.RawFact, options []string) (int, error) {
	return m.Model.Repair(m.vote(ctx, 0), f, options)
}

// Verify checks a fact against its span.
func (m *Model) Verify(ctx context.Context, f *extraction.RawFact, span string) (bool, float64, error) {
	return m.Model.Verify(m.vote(ctx, 0), f, span)
}

// ClusterEntities groups names of one entity.
func (m *Model) ClusterEntities(ctx context.Context, names []string) ([][]int, error) {
	return m.Model.ClusterEntities(m.vote(ctx, 0), names)
}

// JudgeEntailment grades a fact against its evidence.
func (m *Model) JudgeEntailment(ctx context.Context, f *extraction.RawFact, evidence string) (bool, string, error) {
	return m.Model.JudgeEntailment(m.vote(ctx, 0), f, evidence)
}

// CanonTypes consolidates the type words, one vote of several.
func (m *Model) CanonTypes(ctx context.Context, ws []extraction.TypeWord, sample int) (map[string]extraction.TypeCanon,
	error) {
	return m.Model.CanonTypes(m.vote(ctx, sample), ws, sample)
}

// CanonPredicates consolidates the predicate wordings, one vote of several.
func (m *Model) CanonPredicates(ctx context.Context, ps []extraction.PredWording, sample int) (
	map[string]extraction.PredCanon, error) {
	return m.Model.CanonPredicates(m.vote(ctx, sample), ps, sample)
}

// ProposeParents proposes a hierarchy, one vote of several.
func (m *Model) ProposeParents(ctx context.Context, types []string, sample int) (map[string][]string, error) {
	return m.Model.ProposeParents(m.vote(ctx, sample), types, sample)
}

// ModelBackend is the model backend as the service configures it, over a generator, with a spend cap.
func ModelBackend(ctx context.Context, gen port.Generator, budget float64) (*Model, error) {
	s := &extraction.Service{Gen: gen}
	be, err := s.Backend(ctx, &extraction.RunParams{Backend: "model", BudgetUSD: budget}, "evals")
	if err != nil {
		return nil, err
	}
	m, ok := be.(*extraction.Model)
	if !ok {
		return nil, ErrModelOff
	}
	return &Model{Model: m}, nil
}

// Plain re-reads a result through JSON, so that it has the shapes of a decoded file.
func Plain(res any) (M, error) {
	b, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	var out M
	return out, json.Unmarshal(b, &out)
}

// The clusters suite: do texts that belong together end up in one group? It makes two invented piles of texts whose
// right groups are known. The first are error reports of 24 kinds, where every second kind is the near twin of another
// one, and each report has its own times, ids, hosts and names. The second are notes on eight subjects that share no
// wording. A third pile has many kinds of error, and is taken in once in one go and once in parts, as documents come in
// over the days. No model is called, so the topics come from the words alone.

const (
	clusterReports = 1200
	clusterNotes   = 400
	clusterSeeds   = 3

	manyKinds    = 200
	manyReports  = 8000
	manyParts    = 20
	manyDistance = 0.4 // the standard of the Clusters screen
)

// clusterGates are what the groups must meet. The scores are B-cubed F1 against the right groups.
var clusterGates = []kgate{
	{"Reports of one error are together", "patterns_kinds", ">=", "0.95", true},
	{"Near twins are told apart", "patterns_twins", ">=", "0.80", false},
	{"Many kinds of error are told apart", "patterns_many", ">=", "0.95", true},
	{"Taken in part by part, the groups are the same", "patterns_parts", ">=", "0.98", true},
	{"Notes on one subject are together, from words alone", "topics", ">=", "0.80", true},
	{"The suggested number of topics is close", "topics_off", "<=", "2", false},
}

// RunClusters groups both piles, each made from several seeds, and scores the mean.
func RunClusters(_ context.Context, env *pipeline.Env) (M, error) {
	how, err := clusters.Patterns.Build(struct{}{}, env.Algorithms[clusters.Patterns.Name()], nil)
	if err != nil {
		return nil, err
	}
	by, err := clusters.Topics.Build(struct{}{}, env.Algorithms[clusters.Topics.Name()], nil)
	if err != nil {
		return nil, err
	}
	sums, m := map[string]float64{}, M{}
	add := func(key string, v float64) {
		sums[key] += v / clusterSeeds
		m[key] = sums[key]
	}
	for seed := range uint64(clusterSeeds) {
		g := &pile{r: rand.New(rand.NewPCG(seed, 7))} //nolint:gosec // it must repeat, not be secret
		g.reports()
		f := together(how, g.texts)
		twins, wordings := make([]int, len(g.of)), len(f.Leaves)
		for i, k := range g.of {
			twins[i] = k / 2
		}
		add("wordings", float64(wordings))
		add("patterns_kinds", agreement(cutTo(f, 12), twins))
		add("patterns_twins", agreement(cutTo(f, 24), g.of))
		add("patterns_standard", agreement(textsOf(f, f.Cut(0.5)), g.of))

		n := &pile{r: g.r}
		n.notes()
		f = together(how, n.texts)
		p := clusters.Points{}
		words := make([][]int32, len(f.Leaves))
		for i, l := range f.Leaves {
			words[i], p.Texts = l.Words, append(p.Texts, l.Texts)
		}
		p.Vectors, p.Dims = clusters.WordVectors(words, p.Texts, f.Words)
		centres := by.Centres(p, len(noteSubjects))
		of := make([]int, len(f.Of))
		for i, l := range f.Of {
			of[i], _ = clusters.Closest(p.Vectors[l], centres)
		}
		add("topics", agreement(of, n.of))
		add("topics_off", math.Abs(float64(clusters.Suggest(p, by)-len(noteSubjects))))
	}
	g := &pile{r: rand.New(rand.NewPCG(1, 7))} //nolint:gosec // it must repeat, not be secret
	g.many()
	f := together(how, g.texts)
	whole, parts := textsOf(f, f.Cut(manyDistance)), inParts(how, g.texts)
	m["patterns_many"], m["patterns_parts"] = agreement(whole, g.of), agreement(parts, whole)
	return gated(m, clusterGates), nil
}

// inParts takes in texts a part at a time and looks at the groups after each. It returns the last groups.
func inParts(how clusters.Patterner, texts []string) []int {
	c := how.Open()
	var f *clusters.Forest
	for part := range slices.Chunk(texts, len(texts)/manyParts) {
		for _, s := range part {
			c.Weigh(c.Add(how.Wording(s)), 1)
		}
		f = c.Forest()
	}
	return textsOf(f, f.Cut(manyDistance))
}

// together takes in texts one after the other, each with a wording of its own.
func together(how clusters.Patterner, texts []string) *clusters.Forest {
	c := how.Open()
	for _, s := range texts {
		c.Weigh(c.Add(how.Wording(s)), 1)
	}
	return c.Forest()
}

// cutTo cuts a forest at the distance that leaves a number of groups.
func cutTo(f *clusters.Forest, groups int) []int {
	d := 0.0
	for ; d < 1 && len(f.Cut(d)) > groups; d += 0.01 {
	}
	return textsOf(f, f.Cut(d))
}

// textsOf is the group of each text.
func textsOf(f *clusters.Forest, gs []clusters.Group) []int {
	in := make([]int, len(f.Leaves))
	for g := range gs {
		for _, l := range gs[g].Leaves {
			in[l] = g
		}
	}
	of := make([]int, len(f.Of))
	for t, l := range f.Of {
		of[t] = in[l]
	}
	return of
}

// agreement is the B-cubed F1 of groups against the right ones.
func agreement(got, want []int) float64 {
	p, g, order := map[string]string{}, map[string]string{}, make([]string, len(got))
	for i := range got {
		k := fmt.Sprint(i)
		order[i], p[k], g[k] = k, fmt.Sprint(got[i]), fmt.Sprint(want[i])
	}
	f1, _ := num(metrics.BCubed(p, g, order)["f1"])
	return f1
}

// pile is a pile of invented texts, each with the number of its right group.
type pile struct {
	r     *rand.Rand
	texts []string
	of    []int
}

// one picks one of some words.
func (p *pile) one(words ...string) string { return words[p.r.IntN(len(words))] }

// hex makes a code.
func (p *pile) hex(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = "0123456789abcdef"[p.r.IntN(16)]
	}
	return string(b)
}

// report is one kind of error report.
type report struct {
	kind, says string
	frames     []string
}

var (
	reportParts = strings.Fields("auth billing ledger search upload report session catalog export profile")
	reportRoles = strings.Fields("Controller Service Repository Client Handler Validator Mapper Cache")
	reportVerbs = strings.Fields("load save check parse send open resolve apply decode refresh")
	reportKinds = strings.Fields("NullPointerException AccessDeniedException SocketTimeoutException SQLException " +
		"IllegalStateException TokenExpiredException")
	reportSays = []string{"cannot read field for user %U", "request %H denied for user %U from %I",
		"no answer from host %S after %N ms", "deadlock on row %N of table %S", "token %H expired at %T",
		"object %H not found in bucket %S"}
	reportEnd = []string{"org.web.Filter.doFilter", "org.web.Chain.next", "org.web.Dispatcher.dispatch",
		"org.server.Http.process", "org.server.Pool.run", "java.lang.Thread.run"}
)

// reports fills the pile with error reports. A few kinds make up most of them, as in real life.
func (p *pile) reports() {
	var kinds []report
	for i := range 12 {
		a := report{kind: reportKinds[i%6], says: reportSays[p.r.IntN(6)]}
		a.frames = p.frames()
		b := a
		b.frames = slices.Clone(a.frames)
		if i%2 == 0 {
			b.kind = reportKinds[(i+3)%6]
		} else {
			b.frames[0] = "com.shop.pay." + p.one(reportRoles...) + "." + p.one(reportVerbs...)
			b.frames[1] = "com.shop.pay.Gate" + p.one(reportRoles...) + "." + p.one(reportVerbs...)
		}
		kinds = append(kinds, a, b)
	}
	for range clusterReports {
		k := int(float64(len(kinds)) * math.Pow(p.r.Float64(), 1.6))
		p.of, p.texts = append(p.of, k), append(p.texts, p.report(kinds[k]))
	}
}

// many fills the pile with reports of many kinds. The frames of a kind are drawn from the same few thousand.
func (p *pile) many() {
	kinds := make([]report, manyKinds)
	for i := range kinds {
		kinds[i] = report{kind: reportKinds[i%6], says: reportSays[p.r.IntN(6)], frames: p.frames()}
	}
	for range manyReports {
		k := int(float64(manyKinds) * math.Pow(p.r.Float64(), 1.6))
		p.of, p.texts = append(p.of, k), append(p.texts, p.report(kinds[k]))
	}
}

// frames are the lines of the program that failed.
func (p *pile) frames() []string {
	var out []string
	for range 8 {
		out = append(out, "com.shop."+p.one(reportParts...)+"."+p.one("Core", "Remote", "Local")+
			p.one(reportRoles...)+"."+p.one(reportVerbs...))
	}
	return out
}

// report writes one report of a kind.
func (p *pile) report(k report) string {
	says := strings.NewReplacer("%H", p.hex(12), "%N", fmt.Sprint(p.r.IntN(90000)),
		"%U", p.one("alice", "bob", "carol", "dimitra", "erik", "fatima", "hana", "ivan", "june", "kofi"),
		"%I", fmt.Sprintf("10.%d.%d.%d", p.r.IntN(255), p.r.IntN(255), p.r.IntN(255)),
		"%S", p.one("orders", "customers", "invoices", "archive", "media", "events"),
		"%T", p.time("T")+"Z").Replace(k.says)
	var b strings.Builder
	fmt.Fprintf(&b, "%s ERROR host=%s-%s trace=%s\n%s: %s\n", p.time(" "), p.one("web", "api", "worker"), p.hex(5),
		p.hex(32), k.kind, says)
	for i, f := range k.frames {
		if i == 4 && p.r.IntN(4) == 0 {
			b.WriteString("  at com.shop.util.Retry.again(Retry.java:12)\n")
		}
		fmt.Fprintf(&b, "  at %s(%s.java:%d)\n", f, strings.Split(f, ".")[3], 10+p.r.IntN(400))
	}
	for _, f := range reportEnd {
		fmt.Fprintf(&b, "  at %s(Web.java:%d)\n", f, 10+p.r.IntN(400))
	}
	return b.String()
}

// time is some time of a month.
func (p *pile) time(between string) string {
	return fmt.Sprintf("2026-12-%02d%s%02d:%02d:%02d", 1+p.r.IntN(28), between, p.r.IntN(24), p.r.IntN(60),
		p.r.IntN(60))
}

// noteSubjects are the words people use for each subject.
var noteSubjects = []string{
	"login password token session account locked denied sign credentials expired reset identity permission role",
	"backup restore snapshot storage bucket quota disk archive retention copy volume tape recovery replica",
	"invoice payment refund charge card currency billing discount receipt subscription tax overdue price credit",
	"latency timeout slow queue throughput cache load memory processor spike traffic saturation capacity thread",
	"certificate encryption key cipher handshake secret rotation vault signature trust chain revoked secure authority",
	"delivery parcel courier warehouse address shipment driver route package label customs return pickup stock",
	"hiring interview candidate offer contract onboarding salary vacation team manager training review holiday office",
	"phishing malware attachment suspicious link quarantine scanner infected ransomware sender spam alert victim macro",
}

// noteFiller are words that every subject uses.
const noteFiller = "the a on we it was after before customer team today again please check needs found which with " +
	"for because and still morning some they this ticket been could while first more other new problem said"

// notes fills the pile with short notes. Each takes its words at random, so no two are worded alike.
func (p *pile) notes() {
	filler := strings.Fields(noteFiller)
	for i := range clusterNotes {
		subject := i % len(noteSubjects)
		own := strings.Fields(noteSubjects[subject])
		var ws []string
		for range 24 + p.r.IntN(20) {
			switch p.r.IntN(10) {
			case 0, 1, 2:
				ws = append(ws, p.one(own...))
			case 3:
				ws = append(ws, p.one(strings.Fields(p.one(noteSubjects...))...))
			default:
				ws = append(ws, p.one(filler...))
			}
		}
		p.of, p.texts = append(p.of, subject), append(p.texts, strings.Join(ws, " ")+".")
	}
}

// The planted knowledge scenario as data, for the demo that serves it (argus demo --domain knowledge).

// KnowledgeFact is one planted fact: subject, property, object or value, assertion status, date, quote, the fate
// contradiction handling should give it, and whether a person locked it.
type KnowledgeFact = scenarioFact

// KnowledgeOntology is the scenario's ontology as registry ops (evals/knowledge.ONTOLOGY).
func KnowledgeOntology() []registry.Op {
	ops := []registry.Op{}
	for _, c := range [][3]string{{"c_org", "organization", ""}, {"c_acc", "account", "c_org"},
		{"c_person", "person", ""}, {"c_contact", "contact", "c_person"}, {"c_feature", "feature", ""},
		{"c_tool", "tool", ""}, {"c_plan", "plan", ""}, {"c_ticket", "ticket", ""}} {
		op := registry.Op{"op": "add_class", "id": c[0], "label": c[1]}
		if c[2] != "" {
			op["parent"] = c[2]
		}
		ops = append(ops, op)
	}
	for _, p := range [][6]string{{"p_uses", "object", "uses", "c_acc", "c_feature", "many"},
		{"p_int", "object", "integrates with", "c_acc", "c_tool", "many"},
		{"p_sub", "object", "subscribes to", "c_acc", "c_plan", "one"},
		{"p_works", "object", "works for", "c_contact", "c_acc", "one"},
		{"p_raised", "object", "raised by", "c_ticket", "c_acc", "one"},
		{"p_email", "data", "email", "c_person", "string", "one"}} {
		ops = append(ops, registry.Op{"op": "add_property", "id": p[0], "kind": p[1], "label": p[2], "domain": p[3],
			"range": p[4], "cardinality": p[5]})
	}
	return append(ops, registry.Op{"op": "set_key", "target": "c_person", "property": "p_email"})
}

// KnowledgeEntities are the scenario's entities: name, class and the real-world group.
func KnowledgeEntities() [][3]string {
	return scenarioEntities
}

// KnowledgeFacts are the scenario's planted facts.
func KnowledgeFacts() []KnowledgeFact {
	return scenarioFacts
}

// Reading the gates of a result. Each suite writes its gates in a shape of its own, and the runner compares them all
// in one.

// Gate is one gate of a suite's result. NoValue says that it could not be measured, and LeftOut that the run did not
// measure it on purpose.
type Gate struct {
	ID, Metric       string
	Value, Threshold float64
	Op               string
	Hard, Passed     bool
	NoValue, LeftOut bool
}

// Gates reads the gates of any suite's result, in plain JSON values, with those that have no value.
func Gates(raw M) []Gate {
	gates, _ := raw["gates"].([]any)
	var out []Gate
	for _, x := range gates {
		if g, ok := x.(M); ok {
			out = append(out, gateOf(g))
		}
	}
	return out
}

// gateOf reads one gate of any suite's result.
func gateOf(g M) Gate {
	value, measured := g["value"].(float64)
	out := Gate{ID: firstText(g, "id", "gate", "metric"), Metric: firstText(g, "metric", "key", "gate"), Value: value,
		Hard: g["kind"] == "hard" || g["hard"] == true, NoValue: !measured,
		Passed: measured && (g["passed"] == true || g["pass"] == true), LeftOut: !measured && g["left_out"] == true}
	out.Threshold, out.Op = threshold(g)
	return out
}

// threshold reads a threshold given as a number or as text such as ">= 1.5".
func threshold(g M) (float64, string) {
	op, _ := g["op"].(string)
	switch t := g["threshold"].(type) {
	case float64:
		return t, op
	case string:
		if op, bound, ok := strings.Cut(t, " "); ok {
			v, _ := strconv.ParseFloat(bound, 64)
			return v, op
		}
	}
	return 0, op
}

// firstText is the first of several keys that holds a text.
func firstText(g M, keys ...string) string {
	vals := make([]string, len(keys))
	for i, k := range keys {
		vals[i], _ = g[k].(string)
	}
	return cmp.Or(vals...)
}

// The three knowledge passes (entity resolution beyond the name,
// contradiction handling, entity summaries) scored on a small knowledge base with planted cases and known answers,
// written straight to the store so the score does not depend on extraction. No model is called.

// scenarioOntology is the scenario's ontology.
func scenarioOntology() *knowledge.MemOntology {
	o := knowledge.NewMemOntology()
	o.AddClass(knowledge.Class{ID: "c_org", Label: "organization"})
	o.AddClass(knowledge.Class{ID: "c_acc", Label: "account", Parent: "c_org"})
	o.AddClass(knowledge.Class{ID: "c_person", Label: "person"})
	o.AddClass(knowledge.Class{ID: "c_contact", Label: "contact", Parent: "c_person"})
	for _, c := range [][2]string{{"c_feature", "feature"}, {"c_tool", "tool"}, {"c_plan", "plan"},
		{"c_ticket", "ticket"}} {
		o.AddClass(knowledge.Class{ID: c[0], Label: c[1]})
	}
	for _, p := range []knowledge.Property{
		{ID: "p_uses", Kind: "object", Label: "uses", Domain: "c_acc", Range: "c_feature", Cardinality: "many"},
		{ID: "p_int", Kind: "object", Label: "integrates with", Domain: "c_acc", Range: "c_tool", Cardinality: "many"},
		{ID: "p_sub", Kind: "object", Label: "subscribes to", Domain: "c_acc", Range: "c_plan", Cardinality: "one"},
		{ID: "p_works", Kind: "object", Label: "works for", Domain: "c_contact", Range: "c_acc", Cardinality: "one"},
		{ID: "p_raised", Kind: "object", Label: "raised by", Domain: "c_ticket", Range: "c_acc", Cardinality: "one"},
		{ID: "p_email", Kind: "data", Label: "email", Domain: "c_person", Range: "string", Cardinality: "one"},
	} {
		o.AddProperty(p)
	}
	o.SetKey("c_person", "p_email")
	return o
}

// kworld is one scenario knowledge base in a namespace of its own.
type kworld struct {
	ctx    context.Context
	d      db.DB
	sp     scope.Scope
	k      *knowledge.Knowledge
	onto   *knowledge.MemOntology
	review *knowledge.MemReview
	docs   *knowledge.MemDocs
	ids    map[string]string
	docOf  map[string]string
	body   map[string]string
	facts  []string
}

// open opens the knowledge domain of the world, with a judge for model-mode summaries.
func (w *kworld) open(j knowledge.Judge) (*knowledge.Knowledge, error) {
	modes := knowledge.Modes{Resolution: "auto", Contradiction: "rules", Summaries: "template"}
	return knowledge.Open(w.ctx, w.d, w.sp, knowledge.Options{Registry: w.onto, Review: w.review, Docs: w.docs,
		Modes: &modes, Judge: j})
}

// buildScenario writes the scenario into a fresh namespace.
func buildScenario(ctx context.Context, d db.DB) (*kworld, error) {
	b := make([]byte, 8)
	_, _ = cryptorand.Read(b)
	sp, err := scope.New("eval", "k"+hex.EncodeToString(b))
	if err != nil {
		return nil, err
	}
	w := &kworld{ctx: scope.With(ctx, sp), d: d, sp: sp, onto: scenarioOntology(), review: knowledge.NewMemReview(),
		docs: knowledge.NewMemDocs(), ids: map[string]string{}, docOf: map[string]string{}, body: map[string]string{}}
	if w.k, err = w.open(nil); err != nil {
		return nil, err
	}
	for _, e := range scenarioEntities {
		id, err := w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: e[1], Name: e[0]})
		if err != nil {
			return nil, err
		}
		w.ids[e[0]] = id
	}
	for _, f := range scenarioFacts {
		id, err := w.fact(f)
		if err != nil {
			return nil, err
		}
		w.facts = append(w.facts, id)
	}
	return w, nil
}

// doc is the document of a date ("" is undated), made when it is new.
func (w *kworld) doc(date string) string {
	key := date
	if key == "" {
		key = "undated"
	}
	if id, ok := w.docOf[key]; ok {
		return id
	}
	id := "doc_" + strings.ReplaceAll(key, "-", "")
	w.docs.Put(knowledge.Document{ID: id, Title: "Call of " + key, SourceRef: "scenario-" + key, Date: date})
	w.docOf[key] = id
	return id
}

// fact writes a committed fact with its evidence and mentions.
func (w *kworld) fact(f scenarioFact) (string, error) {
	prop, _ := w.onto.Property(f.P)
	doc := w.doc(f.Date)
	start := len([]rune(w.body[doc]))
	w.body[doc] += f.Quote + "\n"
	var vf any
	if f.Date != "" {
		vf = f.Date
	}
	r := store.Row{"subject_id": w.ids[f.S], "property_id": f.P, "assertion_status": f.Status, "confidence": 0.9,
		"status": "committed", "valid_from": vf, "valid_to": nil, "ontology_version": w.onto.Version(),
		"origin": "agent", "locked": f.Locked, "features": map[string]any{"support": 1}}
	if prop.Kind == "object" {
		r["object_id"] = w.ids[f.O]
	} else {
		r["value"], r["value_norm"] = f.O, f.O
	}
	aid, err := w.k.Store().Insert(w.ctx, knowledge.Assertions, r)
	if err != nil {
		return "", err
	}
	if _, err := w.k.AddEvidence(w.ctx, "assertion", aid, knowledge.Span{DocID: doc, Start: start,
		End: start + len([]rune(f.Quote)), Quote: f.Quote}); err != nil {
		return "", err
	}
	return aid, w.mentions(f, doc, start)
}

// mentions writes the mentions of a fact's subject and object found in its quote.
func (w *kworld) mentions(f scenarioFact, doc string, start int) error {
	seen := map[string]bool{}
	for _, name := range []string{f.S, f.O} {
		if _, ok := w.ids[name]; !ok || seen[name] {
			continue
		}
		seen[name] = true
		n := strings.TrimRight(name, ".")
		at := strings.Index(f.Quote, n)
		if at < 0 {
			continue
		}
		at = len([]rune(f.Quote[:at]))
		e, err := w.k.Entity(w.ctx, w.ids[name])
		if err != nil {
			return err
		}
		if _, err := w.k.Store().Insert(w.ctx, knowledge.Mentions, store.Row{"doc_id": doc, "start": start + at,
			"end": start + at + len([]rune(n)), "text": n, "entity_id": w.ids[name],
			"class_id": e["class_id"]}); err != nil {
			return err
		}
	}
	return nil
}

// rows reads every row of a table.
func (w *kworld) rows(t *store.Table, where expr.Expr) ([]store.Row, error) {
	return w.k.Store().Rows(w.ctx, t, store.Query{Where: where})
}

// snapshot is a sorted dump of entities and facts, and with mentions what undoing must restore.
func (w *kworld) snapshot(withMentions bool) (string, error) {
	var parts []string
	ents, err := w.rows(knowledge.Entities, nil)
	if err != nil {
		return "", err
	}
	for _, r := range ents {
		parts = append(parts, fmt.Sprint("E", r["id"], r["status"], store.Str(r, "merged_into"),
			store.Strings(r, "aliases")))
	}
	facts, err := w.rows(knowledge.Assertions, nil)
	if err != nil {
		return "", err
	}
	for _, r := range facts {
		if withMentions {
			parts = append(parts, fmt.Sprint("A", r["id"], r["subject_id"], store.Str(r, "object_id")))
		} else {
			parts = append(parts, fmt.Sprint("A", r["id"], r["subject_id"], store.Str(r, "object_id"), r["status"],
				store.Str(r, "valid_to")))
		}
	}
	if withMentions {
		ms, err := w.rows(knowledge.Mentions, nil)
		if err != nil {
			return "", err
		}
		for _, r := range ms {
			parts = append(parts, fmt.Sprint("M", r["id"], r["entity_id"]))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n"), nil
}

// pairKey is an unordered pair of names.
func pairKey(a, b string) [2]string {
	if a > b {
		a, b = b, a
	}
	return [2]string{a, b}
}

// kgate is a gate: its name, the metric, the comparison with a threshold and whether it is hard.
type kgate struct {
	name, key, cmp, thr string
	hard                bool
}

// kgates are the gates of the knowledge passes.
var kgates = []kgate{
	{"Automatic merges that are correct", "merge_precision", ">=", "1.0", true},
	{"Pairs kept apart that should be", "apart_respected", ">=", "1.0", true},
	{"True duplicates found (merged or suggested)", "duplicate_recall", ">=", "0.8", false},
	{"Suggestions that are true duplicates", "suggestion_precision", ">=", "0.5", false},
	{"Retired facts that should have been retired", "retire_precision", ">=", "1.0", true},
	{"Facts that should be retired and were", "retire_recall", ">=", "0.8", false},
	{"Retired at the right date", "retire_date_accuracy", ">=", "1.0", false},
	{"Facts a person confirmed that the agent retired", "locked_retired", "<=", "0", true},
	{"Summary sentences backed by at least one quote", "summary_support", ">=", "1.0", true},
	{"Current facts covered by the summary of their subject", "summary_coverage", ">=", "0.95", false},
	{"Unsupported sentences from a backend that got in", "unsupported_admitted", "<=", "0", true},
	{"Undo restores the state exactly", "undo_exact", ">=", "1.0", true},
	{"A second run changes nothing", "idempotent", ">=", "1.0", true},
}

// RunKnowledge builds the scenario, runs the passes and checks every gate.
func RunKnowledge(ctx context.Context, pe *pipeline.Env) (M, error) {
	ctx, err := pe.Choose(ctx)
	if err != nil {
		return nil, err
	}
	d := pe.KnowledgeDB()
	w, err := buildScenario(ctx, d)
	if err != nil {
		return nil, err
	}
	m := M{}
	res, err := w.resolution(m)
	if err != nil {
		return nil, err
	}
	undone, err := undoMerges(ctx, d, m["merges"].(int) > 0)
	if err != nil {
		return nil, err
	}
	con, err := w.contradictions(m)
	if err != nil {
		return nil, err
	}
	linkOK, err := w.undoLink()
	if err != nil {
		return nil, err
	}
	m["undo_exact"] = undoExact(undone, linkOK)
	if err := w.summaries(m); err != nil {
		return nil, err
	}
	if m["idempotent"], err = w.idempotent(); err != nil {
		return nil, err
	}
	return knowledgeResult(m, res, con), nil
}

// check is something that was tried and whether it came out right. A check that had nothing to try is neither.
type check struct{ tried, ok bool }

// undoExact is 1 when undoing merges and undoing a retirement both restored the state, 0 when one did not, and nothing
// when there was none of either to undo.
func undoExact(checks ...check) any {
	all := true
	for _, c := range checks {
		if c.tried && !c.ok {
			return 0.0
		}
		all = all && c.tried
	}
	if !all {
		return nil
	}
	return 1.0
}

// knowledgeResult checks the gates and assembles the result.
func knowledgeResult(m M, res, con map[string]int) M {
	out := gated(m, kgates)
	out["passes"] = M{"resolution": res, "contradiction": con}
	out["scenario"] = M{"entities": len(scenarioEntities), "facts": len(scenarioFacts),
		"planted_pairs": len(scenarioPairs)}
	return out
}

// gated is a result: its metrics, what each gate makes of them, and how many passed. A gate without a value fails.
func gated(m M, checks []kgate) M {
	gates := []M{}
	passed, hard := 0, true
	for _, g := range checks {
		v, has := num(m[g.key])
		var thr float64
		_, _ = fmt.Sscan(g.thr, &thr)
		ok := v >= thr
		if g.cmp == "<=" {
			ok = v <= thr
		}
		ok = ok && has
		passed += basic.Bit(ok)
		hard = hard && (ok || !g.hard)
		gates = append(gates, M{"gate": g.name, "key": g.key, "value": m[g.key], "threshold": g.cmp + " " + g.thr,
			"hard": g.hard, "passed": ok})
	}
	return M{"metrics": m, "gates": gates,
		"summary": M{"passed": passed, "total": len(gates), "hard_gates_passed": hard}}
}

// precision is round(a / b, 4), or nothing when b is zero: a pass that did nothing was not right about anything.
func precision(a, b int) any {
	if b == 0 {
		return nil
	}
	return share(a, b)
}

// share is round(a / b, 4), or 0 when b is.
func share(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return basic.Round(float64(a)/float64(b), 4)
}

// sortedPairs lists pairs in order, as sorted lists.
func sortedPairs(ps map[[2]string]bool, keep func([2]string) bool) []any {
	var ks [][2]string
	for p := range ps {
		if keep(p) {
			ks = append(ks, p)
		}
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i][0] < ks[j][0] || ks[i][0] == ks[j][0] && ks[i][1] < ks[j][1] })
	out := []any{}
	for _, p := range ks {
		out = append(out, []any{p[0], p[1]})
	}
	return out
}

// resolution runs entity resolution and scores the merges and suggestions.
func (w *kworld) resolution(m M) (map[string]int, error) {
	group := map[string]string{}
	for _, e := range scenarioEntities {
		group[e[0]] = e[2]
	}
	nameOf := map[string]string{}
	for n, id := range w.ids {
		nameOf[id] = n
	}
	res, err := w.k.Resolve(w.ctx)
	if err != nil {
		return nil, err
	}
	merges, err := w.k.Merges(w.ctx, "applied")
	if err != nil {
		return nil, err
	}
	merged, suggested := map[[2]string]bool{}, map[[2]string]bool{}
	for _, x := range merges {
		merged[pairKey(nameOf[store.Str(x, "source_id")], nameOf[store.Str(x, "target_id")])] = true
	}
	items, err := w.review.Items(w.ctx, "duplicate")
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		if ns := store.Strings(it.Payload, "names"); len(ns) == 2 {
			suggested[pairKey(ns[0], ns[1])] = true
		}
	}
	same := func(p [2]string) bool { return group[p[0]] == group[p[1]] }
	scorePairs(m, merged, suggested, same)
	return res, nil
}

// scorePairs scores merged and suggested pairs against the planted ones.
func scorePairs(m M, merged, suggested map[[2]string]bool, same func([2]string) bool) {
	count := func(ps map[[2]string]bool, f func([2]string) bool) int {
		n := 0
		for p := range ps {
			n += basic.Bit(f(p))
		}
		return n
	}
	trueDup, apart, strong := map[[2]string]bool{}, map[[2]string]bool{}, 0
	strongHit := 0
	for _, p := range scenarioPairs {
		k := pairKey(p[0], p[1])
		switch p[2] {
		case "merge":
			trueDup[k] = true
			strong++
			strongHit += basic.Bit(merged[k])
		case "find":
			trueDup[k] = true
		default:
			apart[k] = true
		}
	}
	found := count(trueDup, func(p [2]string) bool { return merged[p] || suggested[p] })
	m["merges"], m["suggestions"] = len(merged), len(suggested)
	m["merge_precision"] = precision(count(merged, same), len(merged))
	m["merge_recall_strong"] = share(strongHit, strong)
	m["duplicate_recall"] = share(found, len(trueDup))
	m["suggestion_precision"] = precision(count(suggested, same), len(suggested))
	m["apart_respected"] = basic.Round(1-float64(count(apart, func(p [2]string) bool { return merged[p] }))/
		float64(len(apart)), 4)
	m["wrong_merges"] = sortedPairs(merged, func(p [2]string) bool { return !same(p) })
	m["wrong_suggestions"] = sortedPairs(suggested, func(p [2]string) bool { return !same(p) })
	m["missed_duplicates"] = sortedPairs(trueDup, func(p [2]string) bool { return !merged[p] && !suggested[p] })
}

// undoMerges builds the scenario again, merges, undoes every merge newest first and checks the state is the one
// before and that the pairs stay apart afterwards. Without merges there is nothing to check.
func undoMerges(ctx context.Context, d db.DB, any bool) (check, error) {
	var none check
	if !any {
		return none, nil
	}
	w, err := buildScenario(ctx, d)
	if err != nil {
		return none, err
	}
	base, err := w.snapshot(true)
	if err != nil {
		return none, err
	}
	if _, err := w.k.Resolve(w.ctx); err != nil {
		return none, err
	}
	ms, err := w.k.Merges(w.ctx, "applied")
	if err != nil {
		return none, err
	}
	sort.SliceStable(ms, func(i, j int) bool { return store.Str(ms[i], "created_at") > store.Str(ms[j], "created_at") })
	for _, x := range ms {
		if _, _, err := w.k.UndoMerge(w.ctx, store.Str(x, "id"), "eval"); err != nil {
			return none, err
		}
	}
	got, err := w.snapshot(true)
	if err != nil {
		return none, err
	}
	again, err := w.k.Resolve(w.ctx)
	if err != nil {
		return none, err
	}
	return check{tried: true, ok: got == base && again["merged"] == 0}, nil
}

// contradictions runs contradiction handling and scores what was retired and asked about.
func (w *kworld) contradictions(m M) (map[string]int, error) {
	con, err := w.k.Contradictions(w.ctx, nil)
	if err != nil {
		return nil, err
	}
	all, err := w.rows(knowledge.Assertions, nil)
	if err != nil {
		return nil, err
	}
	rows := map[string]store.Row{}
	for _, a := range all {
		rows[store.Str(a, "id")] = a
	}
	items, err := w.review.Items(w.ctx, "contradiction")
	if err != nil {
		return nil, err
	}
	asks := map[string]bool{}
	for _, it := range items {
		asks[it.TargetID] = true
	}
	scoreRetired(m, rows, asks, w.facts)
	return con, nil
}

// plantedFates are the facts that have to be retired, each with its day, and those that have to be asked about.
func plantedFates(ids []string) (map[string]string, map[string]bool) {
	should, wantAsk := map[string]string{}, map[string]bool{}
	for i, f := range scenarioFacts {
		switch f.Fate {
		case "":
		case "ask":
			wantAsk[ids[i]] = true
		default:
			should[ids[i]] = f.Fate
		}
	}
	return should, wantAsk
}

// scoreRetired compares the retired and asked-about facts with the planted fates.
func scoreRetired(m M, rows map[string]store.Row, asks map[string]bool, ids []string) {
	should, wantAsk := plantedFates(ids)
	retired, hit, dateOK, locked := 0, 0, 0, 0
	wrong, missed := []any{}, []any{}
	for i, f := range scenarioFacts {
		a := rows[ids[i]]
		isRet := store.Str(a, "status") == "superseded"
		want, sh := should[ids[i]]
		label := fmt.Sprintf("%s / %s (%s)", f.S, f.O, f.Status)
		retired += basic.Bit(isRet)
		hit += basic.Bit(isRet && sh)
		dateOK += basic.Bit(isRet && sh && store.Str(a, "valid_to") == want)
		locked += basic.Bit(isRet && store.Bool(a, "locked"))
		if isRet && !sh {
			wrong = append(wrong, label)
		}
		if !isRet && sh {
			missed = append(missed, label)
		}
	}
	askHit := 0
	for id := range asks {
		askHit += basic.Bit(wantAsk[id])
	}
	m["retired"], m["asked"] = retired, len(asks)
	m["retire_precision"] = precision(hit, retired)
	m["retire_recall"] = share(hit, len(should))
	m["retire_date_accuracy"] = share(dateOK, max(1, hit))
	m["ask_recall"] = share(askHit, len(wantAsk))
	m["unexpected_asks"] = len(asks) - askHit
	m["locked_retired"], m["wrongly_retired"], m["missed_retirements"] = locked, wrong, missed
}

// undoLink undoes the first retirement, checks the fact is current again and stays so on the next run, then
// retires it again so the summaries see the scenario as it was. Without retirements there is nothing to check.
func (w *kworld) undoLink() (check, error) {
	var none check
	links, err := w.k.Links(w.ctx, "", "applied")
	if err != nil || len(links) == 0 {
		return none, err
	}
	l := links[0]
	if _, err := w.k.UndoLink(w.ctx, store.Str(l, "id"), "eval"); err != nil {
		return none, err
	}
	b := store.Str(l, "b_id")
	a, err := w.k.Store().Get(w.ctx, knowledge.Assertions, b)
	if err != nil {
		return none, err
	}
	ok := store.Str(a, "status") == "committed" && store.Str(a, "valid_to") == ""
	if _, err := w.k.Contradictions(w.ctx, nil); err != nil {
		return none, err
	}
	if a, err = w.k.Store().Get(w.ctx, knowledge.Assertions, b); err != nil {
		return none, err
	}
	ok = ok && store.Str(a, "status") == "committed"
	hctx := w.k.Store().Acting(w.ctx, "human", "eval", store.Str(l, "reason"), false)
	_, err = w.k.CloseValid(hctx, b, store.Str(l, "ended_at"), store.Str(l, "reason"), store.Str(l, "a_id"))
	return check{tried: true, ok: ok}, err
}

// summaries writes the summaries and scores support, coverage and the dropping of invented sentences.
func (w *kworld) summaries(m M) error {
	if _, err := w.k.NewSummaries(w.ctx, nil).Refresh(w.ctx, nil, false); err != nil {
		return err
	}
	cur, err := w.rows(knowledge.EntitySummaries, expr.Eq("current", true))
	if err != nil {
		return err
	}
	cited, n, backed := map[string]map[string]bool{}, 0, 0
	for _, r := range cur {
		cited[store.Str(r, "entity_id")] = map[string]bool{}
		for _, s := range store.List(r, "sentences") {
			sm, _ := s.(map[string]any)
			n++
			backed += basic.Bit(len(store.List(sm, "quotes")) > 0 && len(store.List(sm, "fact_ids")) > 0)
			for _, id := range store.Strings(sm, "fact_ids") {
				cited[store.Str(r, "entity_id")][id] = true
			}
		}
	}
	covered, live, err := w.coverage(cited)
	if err != nil {
		return err
	}
	admitted, dropped, err := w.inventing(cur)
	if err != nil {
		return err
	}
	m["summaries"], m["summary_sentences"] = len(cur), n
	m["summary_support"] = share(backed, n)
	m["summary_coverage"] = share(covered, live)
	m["unsupported_admitted"], m["unsupported_dropped"] = admitted, dropped
	return nil
}

// coverage counts the current facts cited by the summary of their subject.
func (w *kworld) coverage(cited map[string]map[string]bool) (int, int, error) {
	facts, err := w.rows(knowledge.Assertions, expr.Eq("status", "committed"))
	if err != nil {
		return 0, 0, err
	}
	covered, live := 0, 0
	for _, a := range facts {
		if store.Str(a, "valid_to") != "" {
			continue
		}
		live++
		subj, err := w.k.Entity(w.ctx, store.Str(a, "subject_id"))
		if err != nil {
			return 0, 0, err
		}
		covered += basic.Bit(cited[store.Str(subj, "id")][store.Str(a, "id")])
	}
	return covered, live, nil
}

// inventing builds one summary with a backend that invents sentences: how many got in, how many were dropped. Without
// an entity that has two facts nothing is built, and the first is nothing.
func (w *kworld) inventing(cur []store.Row) (any, int, error) {
	var some string
	for _, r := range cur {
		if store.Int(r, "fact_count") >= 2 {
			some = store.Str(r, "entity_id")
			break
		}
	}
	if some == "" {
		return nil, 0, nil
	}
	k, err := w.open(inventing{})
	if err != nil {
		return 0, 0, err
	}
	inv := k.NewSummaries(w.ctx, nil).WithMode("model")
	ent, err := k.Entity(w.ctx, some)
	if err != nil {
		return 0, 0, err
	}
	facts, err := inv.Facts(w.ctx, some)
	if err != nil {
		return 0, 0, err
	}
	b, err := inv.Build(w.ctx, ent, facts)
	if err != nil {
		return 0, 0, err
	}
	admitted := 0
	for _, s := range b.Sentences {
		txt, _ := s["text"].(string)
		admitted += basic.Bit(strings.Contains(txt, "churn") || strings.Contains(txt, "1999"))
	}
	return admitted, b.Dropped, nil
}

// idempotent runs every pass again and tells whether anything changed.
func (w *kworld) idempotent() (float64, error) {
	snap, err := w.snapshot(false)
	if err != nil {
		return 0, err
	}
	r2, err := w.k.Resolve(w.ctx)
	if err != nil {
		return 0, err
	}
	c2, err := w.k.Contradictions(w.ctx, nil)
	if err != nil {
		return 0, err
	}
	s2, err := w.k.NewSummaries(w.ctx, nil).Refresh(w.ctx, nil, false)
	if err != nil {
		return 0, err
	}
	after, err := w.snapshot(false)
	if err != nil {
		return 0, err
	}
	if after != snap || r2["merged"]+r2["suggested"]+c2["retired"]+c2["asked"]+s2["written"] != 0 {
		return 0, nil
	}
	return 1, nil
}

// inventing is a backend whose summaries include sentences with nothing behind them. They must not get in.
type inventing struct{}

// Name names the backend.
func (inventing) Name() string { return "inventing" }

// Contradicts is never asked.
func (inventing) Contradicts(context.Context, *commonv1.Models, knowledge.FactCard, knowledge.FactCard) (string,
	float64, error) {
	return "compatible", 0, nil
}

// Summarize restates two facts and invents two sentences.
func (inventing) Summarize(_ context.Context, _ *commonv1.Models, entity map[string]any,
	facts []map[string]any) ([]knowledge.Drafted, error) {
	var out []knowledge.Drafted
	for _, f := range facts[:min(2, len(facts))] {
		id, _ := f["id"].(string)
		out = append(out, knowledge.Drafted{Text: fmt.Sprintf("%v %v %v.", entity["name"], f["property"], f["other"]),
			FactIDs: []string{id}})
	}
	return append(out, knowledge.Drafted{Text: fmt.Sprintf("%v is about to churn.", entity["name"]),
		FactIDs: []string{}}, knowledge.Drafted{Text: fmt.Sprintf("%v was founded in 1999.", entity["name"]),
		FactIDs: []string{"asr_does_not_exist"}}), nil
}

// The planted knowledge scenario of evals/knowledge.py: entities with true groups, the pairs resolution should
// merge, find or keep apart, and facts with the fate contradiction handling should give each.

// scenarioFact is one planted fact.
type scenarioFact struct {
	S, P, O, Status, Date, Quote, Fate string
	Locked                             bool
}

// scenarioEntities are name, class and the real-world group (same group, same thing).
var scenarioEntities = [][3]string{
	{"Acme Corp", "c_acc", "acme"},
	{"Acme Corporation", "c_acc", "acme"},
	{"International Business Machines", "c_acc", "ibm"},
	{"IBM", "c_acc", "ibm"},
	{"Juniper Labs", "c_acc", "jl"},
	{"Juniper Retail", "c_acc", "jr"},
	{"Northwind Ltd", "c_acc", "nw"},
	{"Northwind Limited", "c_acc", "nw"},
	{"Globex", "c_acc", "globex"},
	{"Initech", "c_acc", "initech"},
	{"John Smith", "c_contact", "jsmith"},
	{"J. Smith", "c_contact", "jsmith"},
	{"Dana Rahimi", "c_contact", "dana"},
	{"D. Rahimi", "c_contact", "dana"},
	{"Alex Kim", "c_contact", "alex1"},
	{"Alex Kim.", "c_contact", "alex2"},
	{"Maria Lopez", "c_contact", "maria"},
	{"Mario Lopez", "c_contact", "mario"},
	{"TCK-4666", "c_ticket", "t1"},
	{"TCK-4664", "c_ticket", "t2"},
	{"Summit", "c_plan", "summit"},
	{"Apex", "c_plan", "apex"},
	{"Audit Log", "c_feature", "audit"},
	{"SSO", "c_feature", "sso"},
	{"Bulk Export", "c_feature", "bulk"},
	{"Custom Roles", "c_feature", "roles"},
	{"Sandbox", "c_feature", "sandbox"},
	{"Slack", "c_tool", "slack"},
	{"Teams", "c_tool", "teams"},
	{"Jira", "c_tool", "jira"},
	{"Zendesk", "c_tool", "zendesk"},
	{"HipChat", "c_tool", "hipchat"},
	{"Salesforce", "c_tool", "sf"},
	{"HubSpot", "c_tool", "hubspot"},
}

// scenarioPairs are the planted pairs and what resolution should do: merge, find (merge or suggest) or apart.
var scenarioPairs = [][3]string{
	{"Acme Corp", "Acme Corporation", "merge"},
	{"International Business Machines", "IBM", "merge"},
	{"John Smith", "J. Smith", "merge"},
	{"Dana Rahimi", "D. Rahimi", "find"},
	{"Northwind Ltd", "Northwind Limited", "find"},
	{"Juniper Labs", "Juniper Retail", "apart"},
	{"Alex Kim", "Alex Kim.", "apart"},
	{"Maria Lopez", "Mario Lopez", "apart"},
	{"TCK-4666", "TCK-4664", "apart"},
}

// scenarioFacts are subject, property, object or value, status, date, quote and expected fate ("" stays
// current), and whether a person locked the fact.
var scenarioFacts = []scenarioFact{
	{"Acme Corp", "p_uses", "Audit Log", "asserted", "2026-02-01",
		"Acme Corp uses Audit Log.", "", false},
	{"Acme Corp", "p_uses", "Bulk Export", "asserted", "2026-02-01",
		"Acme Corp uses Bulk Export.", "", false},
	{"Acme Corporation", "p_uses", "Audit Log", "asserted", "2026-03-01",
		"Acme Corporation relies on Audit Log.", "", false},
	{"Acme Corporation", "p_uses", "Bulk Export", "asserted", "2026-03-01",
		"Acme Corporation relies on Bulk Export.", "", false},
	{"Acme Corporation", "p_sub", "Summit", "asserted", "2026-03-01",
		"Acme Corporation is on Summit.", "", false},
	{"International Business Machines", "p_uses", "Custom Roles", "asserted", "2026-02-03",
		"International Business Machines uses Custom Roles.", "", false},
	{"International Business Machines", "p_int", "Salesforce", "asserted", "2026-02-03",
		"International Business Machines integrates with Salesforce.", "", false},
	{"IBM", "p_uses", "Custom Roles", "asserted", "2026-04-03",
		"IBM uses Custom Roles.", "", false},
	{"IBM", "p_int", "Salesforce", "asserted", "2026-04-03",
		"IBM integrates with Salesforce.", "", false},
	{"John Smith", "p_email", "john.smith@acme.example", "asserted", "2026-02-01",
		"John Smith, john.smith@acme.example.", "", false},
	{"J. Smith", "p_email", "john.smith@acme.example", "asserted", "2026-03-01",
		"J. Smith (john.smith@acme.example).", "", false},
	{"John Smith", "p_works", "Acme Corp", "asserted", "2026-02-01",
		"John Smith works for Acme Corp.", "", false},
	{"Dana Rahimi", "p_works", "Globex", "asserted", "2026-02-05",
		"Dana Rahimi works at Globex.", "", false},
	{"D. Rahimi", "p_works", "Globex", "asserted", "2026-03-05",
		"D. Rahimi is with Globex.", "", false},
	{"Maria Lopez", "p_works", "Globex", "asserted", "2026-02-05",
		"Maria Lopez works at Globex.", "", false},
	{"Maria Lopez", "p_email", "maria@globex.example", "asserted", "2026-02-05",
		"Maria Lopez, maria@globex.example.", "", false},
	{"Mario Lopez", "p_works", "Initech", "asserted", "2026-02-06",
		"Mario Lopez works at Initech.", "", false},
	{"Mario Lopez", "p_email", "mario@initech.example", "asserted", "2026-02-06",
		"Mario Lopez, mario@initech.example.", "", false},
	{"Alex Kim", "p_email", "alex.kim@globex.example", "asserted", "2026-02-07",
		"Alex Kim, alex.kim@globex.example.", "", false},
	{"Alex Kim.", "p_email", "akim@initech.example", "asserted", "2026-02-08",
		"Alex Kim, akim@initech.example.", "", false},
	{"Northwind Ltd", "p_sub", "Summit", "asserted", "2026-02-09",
		"Northwind Ltd is on Summit.", "", false},
	{"Northwind Limited", "p_sub", "Apex", "asserted", "2026-02-09",
		"Northwind Limited is on Apex.", "", false},
	{"Northwind Ltd", "p_uses", "Sandbox", "asserted", "2026-02-09",
		"Northwind Ltd uses Sandbox.", "", false},
	{"Northwind Limited", "p_uses", "Sandbox", "asserted", "2026-02-09",
		"Northwind Limited uses Sandbox.", "", false},
	{"Northwind Ltd", "p_int", "HubSpot", "asserted", "2026-02-09",
		"Northwind Ltd integrates with HubSpot.", "", false},
	{"Northwind Limited", "p_int", "HubSpot", "asserted", "2026-02-09",
		"Northwind Limited integrates with HubSpot.", "", false},
	{"Juniper Labs", "p_uses", "Audit Log", "asserted", "2026-02-10",
		"Juniper Labs uses Audit Log.", "", false},
	{"Juniper Retail", "p_uses", "Audit Log", "asserted", "2026-02-10",
		"Juniper Retail uses Audit Log.", "", false},
	{"Juniper Labs", "p_uses", "SSO", "asserted", "2026-02-10",
		"Juniper Labs uses SSO.", "", false},
	{"Juniper Retail", "p_uses", "SSO", "asserted", "2026-02-10",
		"Juniper Retail uses SSO.", "", false},
	{"TCK-4666", "p_raised", "Globex", "asserted", "2026-02-11",
		"Globex opened TCK-4666.", "", false},
	{"TCK-4664", "p_raised", "Globex", "asserted", "2026-02-11",
		"Globex opened TCK-4664.", "", false},
	{"Globex", "p_uses", "SSO", "asserted", "2026-02-01",
		"Globex uses SSO.", "2026-05-01", false},
	{"Globex", "p_uses", "SSO", "negated", "2026-05-01",
		"Globex no longer uses SSO.", "", false},
	{"Globex", "p_uses", "Sandbox", "negated", "2026-01-10",
		"Globex does not use Sandbox.", "2026-03-10", false},
	{"Globex", "p_uses", "Sandbox", "asserted", "2026-03-10",
		"Globex now uses Sandbox.", "", false},
	{"Initech", "p_uses", "Bulk Export", "asserted", "",
		"Initech uses Bulk Export.", "ask", false},
	{"Initech", "p_uses", "Bulk Export", "negated", "",
		"Initech does not use Bulk Export.", "", false},
	{"Globex", "p_int", "Slack", "asserted", "2026-02-01",
		"Globex integrates with Slack.", "2026-06-01", false},
	{"Globex", "p_int", "Teams", "asserted", "2026-06-01",
		"We moved from Slack to Teams last month.", "", false},
	{"Initech", "p_int", "HipChat", "asserted", "2026-01-15",
		"Initech integrates with HipChat.", "2026-04-15", false},
	{"Initech", "p_int", "Slack", "asserted", "2026-04-15",
		"HipChat was replaced by Slack in April.", "", false},
	{"Juniper Labs", "p_int", "Jira", "asserted", "2026-02-20",
		"Juniper Labs integrates with Jira.", "2026-07-20", false},
	{"Juniper Labs", "p_int", "Zendesk", "asserted", "2026-07-20",
		"They are on Zendesk now instead of Jira.", "", false},
	{"Juniper Retail", "p_int", "Jira", "asserted", "2026-02-20",
		"Juniper Retail integrates with Jira.", "", false},
	{"Juniper Retail", "p_int", "Zendesk", "asserted", "2026-07-20",
		"Juniper Retail also added Zendesk alongside Jira.", "", false},
	{"Acme Corp", "p_int", "Jira", "asserted", "2026-02-01",
		"Acme Corp integrates with Jira.", "", false},
	{"Acme Corp", "p_int", "Slack", "asserted", "2026-06-01",
		"Acme Corp moved from Berlin to Paris and integrates with Slack.", "", false},
	{"IBM", "p_int", "Teams", "asserted", "2026-09-01",
		"IBM integrates with Teams.", "", false},
	{"IBM", "p_int", "Slack", "asserted", "2026-03-01",
		"IBM moved from Teams to Slack.", "", false},
	{"Northwind Ltd", "p_int", "Jira", "asserted", "2026-02-01",
		"Northwind Ltd integrates with Jira.", "ask", true},
	{"Northwind Ltd", "p_int", "Zendesk", "asserted", "2026-08-01",
		"Northwind Ltd switched from Jira to Zendesk.", "", false},
}

// Links between the kinds of the records suite: does argus find the fields that hold the id of a record of another
// kind? The records are a small company's exports. The names of some fields say where they lead, others do not, an
// export may lack a part of the records, and there are traps: numbers that are ids by chance, a field that every kind
// has, a code that is in two lists. No model is called.

// companyLinks are the links that a person would make, as kind.field and where it leads.
var companyLinks = map[string]string{
	"ticket.customer_id": "customer.id", "ticket.assignee": "employee.login", "ticket.parent": "ticket.ticket_no",
	"employee.manager_id": "employee.id", "employee.office": "site.code",
	"order.account": "customer.id", "order.lines[].sku": "product.sku", "order.soldBy.id": "employee.id",
	"product.supplier": "vendor.vendor_no", "shipment.order_no": "order.order_no", "shipment.from": "site.code",
}

// company makes the records of the exports with the kind of each. A share of the customers is missing.
func company(r *rand.Rand) (all []map[string]any, of []string) {
	add := func(kind string, n int, one func(i int) map[string]any) {
		for i := range n {
			all, of = append(all, one(i)), append(of, kind)
		}
	}
	customer := func() string { return fmt.Sprintf("C-%d", 100+r.IntN(40)) }
	site := func() string { return []string{"ATH-1", "BER-2", "PAR-1", "LIS-3"}[r.IntN(4)] }
	add("customer", 30, func(i int) map[string]any {
		return map[string]any{"id": fmt.Sprintf("C-%d", 100+i), "name": fmt.Sprintf("Company %d", i),
			"segment": oneOf(r, "retail bank public"), "vat_rate": r.IntN(25), "rank": i + 1}
	})
	add("employee", 25, func(i int) map[string]any {
		e := map[string]any{"id": i + 1, "login": fmt.Sprintf("person.%d", i), "office": site(), "grade": 1 + r.IntN(9),
			"hired": "2024-02-01"}
		if i > 0 {
			e["manager_id"] = 1 + r.IntN(i)
		}
		return e
	})
	add("site", 4, func(i int) map[string]any {
		return map[string]any{"code": []string{"ATH-1", "BER-2", "PAR-1", "LIS-3"}[i], "floors": i + 1,
			"address": fmt.Sprintf("Road %d", i), "opened_year": 2001 + i}
	})
	add("vendor", 8, func(i int) map[string]any {
		return map[string]any{"vendor_no": fmt.Sprintf("V%03d", i), "legal_name": fmt.Sprintf("Maker %d", i),
			"payment_days": 30, "iban": fmt.Sprintf("GR%020d", r.Uint64N(1e18))}
	})
	add("product", 40, func(i int) map[string]any {
		return map[string]any{"sku": fmt.Sprintf("SKU-%04d", i*7), "title": fmt.Sprintf("Part %d", i),
			"supplier": fmt.Sprintf("V%03d", r.IntN(8)), "stock": r.IntN(25), "weight_kg": r.IntN(40)}
	})
	add("order", 60, func(i int) map[string]any {
		lines := make([]any, 1+r.IntN(3))
		for j := range lines {
			lines[j] = map[string]any{"sku": fmt.Sprintf("SKU-%04d", r.IntN(40)*7), "quantity": 1 + r.IntN(20)}
		}
		return map[string]any{"order_no": 5000 + i, "account": fmt.Sprintf("C-%d", 100+r.IntN(30)), "lines": lines,
			"soldBy": map[string]any{"id": 1 + r.IntN(25), "channel": oneOf(r, "phone web")}, "priority": 1 + r.IntN(3)}
	})
	add("shipment", 50, func(i int) map[string]any {
		return map[string]any{"tracking": fmt.Sprintf("%012x", r.Uint64()>>16), "order_no": 5000 + r.IntN(60),
			"from": site(), "parcels": 1 + r.IntN(4), "zone": 1 + r.IntN(9)}
	})
	add("ticket", 60, func(i int) map[string]any {
		t := map[string]any{"ticket_no": fmt.Sprintf("T-%d", i), "summary": fmt.Sprintf("Problem number %d", i),
			"customer_id": customer(), "assignee": fmt.Sprintf("person.%d", r.IntN(25)),
			"status": oneOf(r, "open closed"), "reopened": r.IntN(4)}
		if i > 0 && r.IntN(3) == 0 {
			t["parent"] = fmt.Sprintf("T-%d", r.IntN(i))
		}
		return t
	})
	return all, of
}

// scoreLinks counts the proposed links of the exports against the right ones.
func scoreLinks(seed uint64, f *rated) error {
	raw, of := company(rand.New(rand.NewPCG(seed, 17))) //nolint:gosec // it must repeat, not be secret
	all, from := make([]map[string]any, len(raw)), make([]string, len(raw))
	for i, o := range raw {
		fields, err := fieldsOf(o)
		if err != nil {
			return err
		}
		all[i], from[i] = fields, fmt.Sprintf("upload:%ss.jsonl#%d", of[i], i)
	}
	learned := records.Learn(all, from)
	f.wanted += len(companyLinks)
	for _, l := range learned {
		for _, r := range l.Rules {
			if r.Of == "" {
				continue
			}
			f.proposed++
			var to int
			if _, err := fmt.Sscan(r.Of, &to); err != nil {
				return err
			}
			if companyLinks[of[l.Records[0]]+"."+r.Field] == of[learned[to].Records[0]]+"."+r.By {
				f.right++
			}
		}
	}
	return nil
}

// The records suite: does argus find the kinds of JSON records by their fields, and does it propose the right fields
// for the graph? The records are invented, seven kinds of different trades, with names in snake case, camel case and
// nested objects. Records of one kind differ in their fields: one that is optional is in about half of them, and some
// have a field that no other record has. The last kind has words for its things that argus does not know.
// No model is called.

const (
	recordsEach  = 40 // of each kind
	recordsSeeds = 5
)

// recordGates are what the kinds and the proposed rules must meet.
var recordGates = []kgate{
	{"Records are with those of their kind", "sorted", ">=", "0.95", true},
	{"Fields that name things are found", "things_recall", ">=", "0.80", true},
	{"Fields proposed as things name things", "things_precision", ">=", "0.80", false},
	{"Fields that are facts are found", "facts_recall", ">=", "0.80", true},
	{"Fields proposed as facts are worth it", "facts_precision", ">=", "0.80", false},
	{"Fields that hold the id of another record are found", "links_recall", ">=", "0.80", true},
	{"Fields proposed as links lead to the right kind", "links_precision", ">=", "0.95", true},
}

// recordKind is an invented kind: how a record of it is made, and the fields that a person would send to the graph.
type recordKind struct {
	make   func(r *rand.Rand, n int) map[string]any
	things string
	facts  string
}

// oneOf picks one of some words.
func oneOf(r *rand.Rand, words string) string {
	all := strings.Fields(words)
	return all[r.IntN(len(all))]
}

// some is an object that sometimes is there.
func some(r *rand.Rand, into map[string]any, key string, v any) {
	if r.IntN(2) == 0 {
		into[key] = v
	}
}

// recordKinds are the kinds of the suite.
var recordKinds = []recordKind{
	{things: "host.name user.name rule.name", facts: "severity status host.os",
		make: func(r *rand.Rand, n int) map[string]any {
			h := r.IntN(6)
			a := map[string]any{"id": fmt.Sprintf("AL-%d", n), "timestamp": "2026-12-01T10:00:00Z",
				"severity": oneOf(r, "low medium high critical"), "status": oneOf(r, "open closed triaged"),
				"host": map[string]any{"name": fmt.Sprintf("web-%d", h), "os": []string{"linux", "windows"}[h%2]},
				"user": map[string]any{"name": oneOf(r, "amara bruno chen dalia")},
				"rule": map[string]any{"name": oneOf(r, "port-scan brute-force beacon")}, "bytes": r.IntN(1e6)}
			some(r, a, "geo", map[string]any{"lat": r.Float64(), "lon": r.Float64()})
			some(r, a, "trace", fmt.Sprintf("%032x", r.Uint64()))
			return a
		}},
	{things: "customer_name", facts: "currency total_amount status",
		make: func(r *rand.Rand, n int) map[string]any {
			a := map[string]any{"invoice_no": fmt.Sprintf("INV-%d", n),
				"customer_name": oneOf(r, "Juniper Alder Globex Initech"),
				"currency":      oneOf(r, "EUR USD"), "total_amount": r.IntN(9000),
				"status":   oneOf(r, "paid open overdue"),
				"due_date": "2027-01-15", "iban": fmt.Sprintf("GR%020d", r.Uint64N(1e18))}
			some(r, a, "po_reference", fmt.Sprintf("PO%d", r.IntN(1e6)))
			some(r, a, "discount_note", fmt.Sprintf("agreed on call %d", r.IntN(1e6)))
			return a
		}},
	{things: "assignee reporter project.key", facts: "priority issueType resolution",
		make: func(r *rand.Rand, n int) map[string]any {
			a := map[string]any{"key": fmt.Sprintf("OPS-%d", n), "summary": fmt.Sprintf("Problem number %d", n),
				"assignee": oneOf(r, "ines jonas kavya"), "reporter": oneOf(r, "liam hugo greta"),
				"project": map[string]any{"key": oneOf(r, "OPS WEB PAY")}, "priority": oneOf(r, "P1 P2 P3"),
				"issueType": oneOf(r, "bug task story"), "resolution": oneOf(r, "fixed wontfix none"),
				"storyPoints": r.IntN(13), "createdAt": "2026-11-01"}
			some(r, a, "customfield_10021", fmt.Sprintf("%x", r.Uint64()))
			return a
		}},
	{things: "supplier.name", facts: "category supplier.country",
		make: func(r *rand.Rand, n int) map[string]any {
			s := r.IntN(4)
			a := map[string]any{"sku": fmt.Sprintf("SKU%05d", r.IntN(99999)), "name": fmt.Sprintf("Part %d", n),
				"category": oneOf(r, "tools paint wood"), "weightKg": r.Float64() * 20, "dimensions": map[string]any{
					"w": r.IntN(90), "h": r.IntN(90), "d": r.IntN(90)}, "supplier": map[string]any{
					"name":    []string{"Acme", "Umbra", "Vero", "Wolt"}[s],
					"country": []string{"GR", "DE", "GR", "FR"}[s]}}
			some(r, a, "ean", fmt.Sprintf("%013d", r.Uint64N(1e13)))
			return a
		}},
	{things: "device_id site", facts: "status firmware_version",
		make: func(r *rand.Rand, _ int) map[string]any {
			a := map[string]any{"device_id": fmt.Sprintf("dev-%d", r.IntN(9)), "site": oneOf(r, "athens berlin paris"),
				"status": oneOf(r, "ok degraded down"), "firmware_version": oneOf(r, "1.2 1.3"),
				"time":     "2026-12-01T00:00:00Z",
				"readings": []any{r.Float64(), r.Float64(), r.Float64()}, "battery_pct": r.IntN(100)}
			some(r, a, "calibration", map[string]any{"offset": r.Float64(), "gain": r.Float64()})
			return a
		}},
	{things: "employee.name employee.manager location", facts: "employee.department leave_type approval_status",
		make: func(r *rand.Rand, n int) map[string]any {
			e := r.IntN(8)
			a := map[string]any{"request": n, "employee": map[string]any{"name": fmt.Sprintf("person-%d", e),
				"department": []string{"sales", "legal"}[e%2], "manager": []string{"nina", "omar"}[r.IntN(2)]},
				"location": oneOf(r, "athens london"), "leave_type": oneOf(r, "sick holiday unpaid"),
				"approval_status": oneOf(r, "approved waiting refused"), "days": r.IntN(20)}
			some(r, a, "comment", fmt.Sprintf("see mail %d", r.IntN(1e6)))
			return a
		}},
	{things: "consignee vessel loading_port", facts: "incoterm hazardous",
		make: func(r *rand.Rand, n int) map[string]any {
			a := map[string]any{"bl": fmt.Sprintf("BL-%d", n), "consignee": oneOf(r, "Juniper Alder Globex"),
				"vessel": oneOf(r, "Aurora Meltemi Nordic"), "loading_port": oneOf(r, "Piraeus Hamburg Izmir"),
				"incoterm": oneOf(r, "FOB CIF EXW"), "hazardous": r.IntN(2) == 0,
				"gross_kg": r.IntN(30000), "teu": r.IntN(90)}
			some(r, a, "seal", fmt.Sprintf("%x", r.Uint32()))
			return a
		}},
}

// fieldsOf are the fields of a record as the service keeps them.
func fieldsOf(raw map[string]any) (map[string]any, error) {
	fs, err := record.FromMap(raw)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, f := range fs {
		texts, _ := out[record.Key(f.Path)].([]any)
		out[record.Key(f.Path)] = append(texts, f.Value)
	}
	return out, nil
}

// RunRecords sorts the records of all kinds together, from several seeds, and scores the mean.
func RunRecords() (M, error) {
	sorted := 0.0
	found := map[string]*rated{"things": {}, "facts": {}, "links": {}}
	for seed := range uint64(recordsSeeds) {
		r := rand.New(rand.NewPCG(seed, 11)) //nolint:gosec // it must repeat, not be secret
		all, of := make([]map[string]any, 0, recordsEach*len(recordKinds)), []int{}
		for n := range recordsEach * len(recordKinds) {
			k := n % len(recordKinds)
			raw := recordKinds[k].make(r, n)
			if r.IntN(10) == 0 {
				raw[fmt.Sprintf("extra_%d", n)] = r.IntN(100)
			}
			fields, err := fieldsOf(raw)
			if err != nil {
				return nil, err
			}
			all, of = append(all, fields), append(of, k)
		}
		groups := make([]int, len(all))
		for i := range groups {
			groups[i] = -1 - i
		}
		for g, l := range records.Learn(all, nil) {
			for _, i := range l.Records {
				groups[i] = g
			}
			found["things"].score(l.Rules, true, recordKinds[of[l.Records[0]]].things)
			found["facts"].score(l.Rules, false, recordKinds[of[l.Records[0]]].facts)
		}
		sorted += agreement(groups, of) / recordsSeeds
		if err := scoreLinks(seed, found["links"]); err != nil {
			return nil, err
		}
	}
	m := M{"sorted": sorted}
	for what, f := range found {
		m[what+"_precision"] = float64(f.right) / float64(max(1, f.proposed))
		m[what+"_recall"] = float64(f.right) / float64(max(1, f.wanted))
	}
	return gated(m, recordGates), nil
}

// rated counts proposed fields against the right ones.
type rated struct{ right, proposed, wanted int }

// score adds the rules of one kind.
func (f *rated) score(rules []records.Rule, things bool, want string) {
	right := map[string]bool{}
	for w := range strings.FieldsSeq(want) {
		right[w] = true
	}
	f.wanted += len(right)
	for _, r := range rules {
		if r.Thing() != things {
			continue
		}
		f.proposed++
		if right[r.Field] {
			f.right++
		}
	}
}

// The references suite: does a chat full of numbers and codes give a graph of things, or a pile of ids? It loads an
// invented chat the way the service does and checks that the kinds are found, that no id became a class, that every
// numbered thing is one entity however it is written, and that codes nobody talks about stay out. No model is called.

const (
	refIncidents = 60
	refSeed      = 11
)

// refGates are what the graph of the chat must meet.
var refGates = []kgate{
	{"Classes that are an id", "id_classes", "<=", "0", true},
	{"Kinds of things found", "kinds_found", ">=", "1.0", true},
	{"Entities that stand for one thing only", "not_mixed", ">=", "1.0", true},
	{"Things that are one entity", "not_split", ">=", "0.95", false},
	{"Entities of the right class", "typed_right", ">=", "0.95", false},
	{"Entities that are a code nobody talks about", "idle_entities", "<=", "0", false},
	{"Questions whether two numbered things are the same", "needless_questions", "<=", "0", false},
}

// RunReferences loads the chat and scores the graph.
func RunReferences(ctx context.Context, env *pipeline.Env) (M, error) {
	w, err := env.NewServiceWorld(ctx)
	if err != nil {
		return nil, err
	}
	chat := newRefChat(refIncidents, refSeed)
	be := slipping{Heuristic: extraction.NewHeuristic(), chat: chat}
	var ids []string
	for i, text := range chat.threads {
		id, err := w.Ing.Content(w.Ctx, "<p>"+strings.ReplaceAll(text, "\n", "</p><p>")+"</p>", "confluence_storage",
			fmt.Sprintf("thread-%d", i), "", nil)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	res, err := w.Discover(be, extraction.DefaultParams(), ids)
	if err != nil {
		return nil, err
	}
	if err := w.AcceptAll(res, "eval"); err != nil {
		return nil, err
	}
	if _, err := w.Populate(be, extraction.DefaultPopParams(), ids); err != nil {
		return nil, err
	}
	if _, err := w.K.AfterPopulation(w.Ctx, nil); err != nil {
		return nil, err
	}
	m, err := chat.score(w)
	if err != nil {
		return nil, err
	}
	return gated(m, refGates), nil
}

// score compares the graph with what the chat means.
func (c *refChat) score(w *pipeline.World) (M, error) {
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	labels, coded := map[string]string{}, 0
	found := map[string]bool{}
	for _, cl := range o.ActiveClasses() {
		labels[cl.ID] = cl.Label
		found[cl.Label] = true
		coded += basic.Bit(strings.ContainsAny(cl.Label, "0123456789"))
	}
	kinds := 0
	for _, k := range refKinds {
		kinds += basic.Bit(found[k])
	}
	m := M{"id_classes": float64(coded), "kinds_found": float64(kinds) / float64(len(refKinds)),
		"classes": len(labels)}
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	c.entities(ents, labels, m)
	items, err := w.Rv.Items(w.Ctx, "duplicate")
	m["needless_questions"] = float64(len(items))
	return m, err
}

// entities scores the entities by the things their names mean.
func (c *refChat) entities(ents []store.Row, labels map[string]string, m M) {
	homes := map[*refThing]int{}
	idle, single, right := 0, 0, 0
	for _, e := range ents {
		of := map[*refThing]bool{}
		for _, n := range append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...) {
			if t := c.means[n]; t != nil {
				of[t] = true
			}
		}
		idle += basic.Bit(c.idle[store.Str(e, "name")])
		single += basic.Bit(len(of) == 1)
		for t := range of {
			homes[t]++
			right += basic.Bit(len(of) == 1 && labels[store.Str(e, "class_id")] == t.kind)
		}
	}
	whole, things := 0, map[*refThing]bool{}
	for _, t := range c.means {
		if !things[t] {
			things[t] = true
			whole += basic.Bit(homes[t] == 1)
		}
	}
	n := float64(max(1, len(ents)-idle))
	m["entities"], m["things"], m["idle_entities"] = len(ents), len(things), float64(idle)
	m["not_mixed"], m["typed_right"] = float64(single)/n, float64(right)/n
	m["not_split"] = float64(whole) / float64(len(things))
}

// An invented chat full of numbers and codes, for the references suite. Threads name incidents, orders, tickets,
// devices and pods the way people do, each written in more than one way, between trace ids and commit hashes that
// name nothing anybody talks about. Every name is known to mean one thing, so the graph that comes out can be
// checked.

// refThing is something the chat talks about: its kind, and the ways its name is written.
type refThing struct {
	kind  string
	names []string
}

// refChat is the invented chat: its threads, which thing each name means, and the facts of each sentence.
type refChat struct {
	rng     *seeded.Rand
	threads []string
	means   map[string]*refThing
	idle    map[string]bool
	facts   map[string]extraction.RawFact
}

var (
	refServices = []string{"Checkout", "Billing", "Search", "Mailer", "Ledger", "Gateway"}
	refTeams    = []string{"Payments", "Platform", "Growth", "Support"}
)

// refKinds are the kinds of things the chat holds, in the words people use for them.
var refKinds = []string{"incident", "order", "ticket", "device", "pod", "service", "team"}

// hex is a random run of hexadecimal characters.
func (c *refChat) hex(n int) string {
	var b strings.Builder
	for range n {
		b.WriteByte("0123456789abcdef"[c.rng.Below(16)])
	}
	return b.String()
}

// thing adds something with the ways its name is written.
func (c *refChat) thing(kind string, names ...string) *refThing {
	t := &refThing{kind: kind, names: names}
	for _, n := range names {
		c.means[n] = t
	}
	return t
}

// line writes a sentence that says one fact, naming both sides in one of their ways.
func (c *refChat) line(s *refThing, verb string, o *refThing) string {
	a, b := seeded.Choice(c.rng, s.names), seeded.Choice(c.rng, o.names)
	quote := fmt.Sprintf("%s %s %s.", a, verb, b)
	c.facts[quote] = extraction.RawFact{Subject: a, SubjectType: s.kind, Predicate: verb, Object: b, HasObject: true,
		ObjectType: o.kind, Status: "asserted", Quote: quote, Confidence: 0.9}
	return quote
}

// code is a new code that nothing is said about.
func (c *refChat) code(kind string, n int) *refThing {
	t := &refThing{kind: kind, names: []string{c.hex(n)}}
	c.idle[t.names[0]] = true
	return t
}

// newRefChat invents a chat with n incidents. The numbers of each kind follow one another, as they do in real systems.
func newRefChat(n int, seed uint64) *refChat {
	c := &refChat{rng: seeded.New(seed), means: map[string]*refThing{}, idle: map[string]bool{},
		facts: map[string]extraction.RawFact{}}
	var services, teams []*refThing
	for _, s := range refServices {
		services = append(services, c.thing("service", s))
	}
	for _, s := range refTeams {
		teams = append(teams, c.thing("team", s))
	}
	for i := range n {
		service, team := seeded.Choice(c.rng, services), seeded.Choice(c.rng, teams)
		incident := c.thing("incident", fmt.Sprintf("#incident-%d", 1200+i), fmt.Sprintf("incident %d", 1200+i),
			fmt.Sprintf("INC-%d", 1200+i))
		order := c.thing("order", fmt.Sprintf("ORD-%d", 50300+i), fmt.Sprintf("order #%d", 50300+i))
		ticket := c.thing("ticket", fmt.Sprintf("TCK-%d", 8100+i), fmt.Sprintf("ticket %d", 8100+i))
		h := c.hex(32)
		device := c.thing("device", strings.Join([]string{h[:8], h[8:12], h[12:16], h[16:20], h[20:]}, "-"))
		pod := c.thing("pod", fmt.Sprintf("%s-%s-%s", strings.ToLower(service.names[0]), c.podHash(), "x"+c.podTail()))
		c.threads = append(c.threads, strings.Join([]string{c.line(incident, "affects", service),
			c.line(incident, "was handled by", team), c.line(incident, "has the trace", c.code("trace id", 32)),
			c.line(ticket, "reports", incident)}, "\n"), strings.Join([]string{
			c.line(order, "was delayed by", incident), c.line(pod, "runs", service),
			c.line(incident, "was fixed by", c.code("commit hash", 40)),
			c.line(device, "sent", ticket)}, "\n"), strings.Join([]string{c.line(device, "placed", order),
			c.line(incident, "restarted", pod)}, "\n"))
	}
	return c
}

// podHash is the first code in the name of a pod, which always mixes letters and digits.
func (c *refChat) podHash() string {
	return fmt.Sprintf("%d%s%d", c.rng.RandInt(1, 9), "f"+c.hex(3), c.rng.RandInt(1, 9))
}

// podTail is the end of the name of a pod.
func (c *refChat) podTail() string { return fmt.Sprintf("%d%s", c.rng.RandInt(1, 9), "k") }

// slipping reads the chat as a language model does, slips included: it leaves the type of a quarter of the numbered and
// coded names out, takes the name itself for the type of a tenth, and holds every two names it is asked about for one
// thing. It costs nothing and slips in the same places every time.
type slipping struct {
	*extraction.Heuristic
	chat *refChat
}

// Name names the reader.
func (slipping) Name() string { return "slipping" }

// NeedsLexiconPasses is false: it knows the kinds from the start.
func (slipping) NeedsLexiconPasses() bool { return false }

// ClusterEntities takes all names for one thing.
func (slipping) ClusterEntities(_ context.Context, names []string) ([][]int, error) {
	all := make([]int, len(names))
	for i := range all {
		all[i] = i
	}
	return [][]int{all}, nil
}

// slip is the type the reader gives a name in a sentence.
func slip(name, kind, quote string) string {
	if !strings.ContainsAny(name, "0123456789") {
		return kind
	}
	switch r := seeded.NewString(name + "|" + quote).Random(); {
	case r < 0.25:
		return ""
	case r < 0.35:
		return strings.ToLower(name)
	}
	return kind
}

// Extract hands out the facts of the sentences in a chunk.
func (s slipping) Extract(_ context.Context, ch extraction.Chunk, _ *extraction.SchemaView, _ map[string]any) (
	*extraction.Extraction, error) {
	out, at := &extraction.Extraction{}, 0
	for line := range strings.SplitSeq(ch.Text, "\n") {
		if f, ok := s.chat.facts[line]; ok {
			f.SubjectType, f.ObjectType = slip(f.Subject, f.SubjectType, line), slip(f.Object, f.ObjectType, line)
			f.Start, f.End = at, at+len(line)
			object := at + strings.LastIndex(line, f.Object)
			out.Facts = append(out.Facts, &f)
			out.Mentions = append(out.Mentions, extraction.Mention{Text: f.Subject, Start: at, End: at + len(f.Subject),
				TypeLabel: f.SubjectType}, extraction.Mention{Text: f.Object, Start: object,
				End: object + len(f.Object), TypeLabel: f.ObjectType})
		}
		at += len(line) + 1
	}
	return out, nil
}

// The taxonomies suite: does a tree that is drafted from texts have the right subjects, are new texts filed under them,
// and is a new subject found when texts about it arrive? The texts are invented notes on twelve narrow subjects under
// four broad ones, so the right tree is known. No model is called.

const (
	treeSeeds = 3
	treeNotes = 480 // that the tree is drafted from
	treeLater = 240 // that are filed under it afterwards
	treeNew   = 40  // on a subject that the tree does not have
)

// treeGates are what the tree must meet. The scores are B-cubed F1 against the right subjects.
var treeGates = []kgate{
	{"The broad subjects are right", "broad", ">=", "0.90", true},
	{"The narrow subjects are right", "narrow", ">=", "0.75", true},
	{"New notes are filed under the broad subject", "filed_broad", ">=", "0.90", true},
	{"New notes are filed under the narrow subject", "filed_narrow", ">=", "0.75", false},
	{"Nearly every new note is filed", "filed", ">=", "0.95", true},
	{"Notes on something else fit nowhere", "strangers", ">=", "0.90", true},
	{"They become a subject of their own", "found", ">=", "0.90", true},
	{"Names do not repeat the subject above", "repeats", "<=", "0.10", false},
}

// treeSubjects are the words of each broad subject, and of the three narrow ones under it.
var treeSubjects = [4][4]string{
	{"account user access administrator identity portal", "password reset expired forgotten login attempt lockout",
		"role permission group approval denied privilege owner",
		"token device authenticator phone code factor enrolment"},
	{"payment customer amount finance euro month", "invoice receipt vat number copy bookkeeping address",
		"refund return bank transfer waiting promised money", "subscription renewal cancel plan upgrade trial seat"},
	{"parcel order warehouse shipment sender recipient",
		"courier doorbell neighbour delivered missing signature street",
		"customs duty declaration border tariff broker clearance", "damaged broken box glass dented replacement photo"},
	{"server cluster operations monitoring region incident", "disk volume quota snapshot backup restore tape",
		"certificate handshake cipher expiry chain renewal authority",
		"latency queue timeout throughput spike saturation cache"},
}

// treeStranger are the words of a subject that comes later.
const treeStranger = "canteen lunch menu vegetarian soup allergy chef table salad dessert coffee tray"

// RunTaxonomies drafts a tree from each pile of notes and scores the mean.
func RunTaxonomies(ctx context.Context, env *pipeline.Env) (M, error) {
	m := M{}
	sums := map[string]float64{}
	for seed := range uint64(treeSeeds) {
		one, err := growTree(ctx, env, &pile{r: rand.New(rand.NewPCG(seed, 11))}) //nolint:gosec // it must repeat
		if err != nil {
			return nil, err
		}
		for k, v := range one {
			sums[k] += v / treeSeeds
			m[k] = sums[k]
		}
	}
	return gated(m, treeGates), nil
}

// growTree drafts one tree, files notes under it, and has it find a new subject.
func growTree(ctx context.Context, env *pipeline.Env, p *pile) (map[string]float64, error) {
	tools := taxonomies.Tools{Group: core.TextGroups(nil)}
	plan := taxonomies.Plan{Name: "Notes", Depth: 2}
	g, err := pipeline.GrowTree(ctx, env, tools, plan, p.leafNotes("n", treeNotes))
	if err != nil {
		return nil, err
	}
	out := map[string]float64{"subjects": float64(len(g.Tree.Subjects)), "broad": agreement(g.Broad, p.over()),
		"narrow": agreement(g.Narrow, p.of)}
	return out, fileNotes(ctx, env, tools, g, p.r, out)
}

// fileNotes files later notes, and looks for a subject for those that fit nowhere.
func fileNotes(ctx context.Context, env *pipeline.Env, tools taxonomies.Tools, g *pipeline.Grown, r *rand.Rand,
	out map[string]float64) error {
	filer, err := taxonomies.Filers.Build(tools, env.Algorithms[taxonomies.Filers.Name()], nil)
	if err != nil {
		return err
	}
	t, later := g.Tree, &pile{r: r}
	ts := later.leafNotes("l", treeLater)
	places, err := filer.File(ctx, t, ts)
	if err != nil {
		return err
	}
	docs, found := map[string][]string{}, 0
	broad, narrow := make([]int, len(ts)), make([]int, len(ts))
	for i, ps := range places {
		up, at, ok := g.Placed(ps)
		if !ok {
			broad[i], narrow[i] = -i-1, -i-1
			continue
		}
		found++
		broad[i], narrow[i] = up, at
		docs[ps[0].Subject] = append(docs[ps[0].Subject], ts[i].ID)
	}
	out["filed"] = float64(found) / float64(len(ts))
	out["filed_broad"], out["filed_narrow"] = agreement(broad, later.over()), agreement(narrow, later.of)
	out["repeats"] = taxonomies.Measure(t, docs, nil, len(ts)).Repeats

	strange, err := filer.File(ctx, t, later.strangers())
	if err != nil {
		return err
	}
	nowhere := 0
	for _, ps := range strange {
		if len(ps) == 0 {
			nowhere++
		}
	}
	out["strangers"] = float64(nowhere) / treeNew
	out["found"], err = newSubject(ctx, env, tools, t, docs, later)
	return err
}

// newSubject is the share of the strange notes that the subject suggested for them learns from.
func newSubject(ctx context.Context, env *pipeline.Env, tools taxonomies.Tools, t *taxonomies.Tree,
	docs map[string][]string,
	p *pile) (float64, error) {
	keeper, err := taxonomies.Keepers.Build(tools, env.Algorithms[taxonomies.Keepers.Name()], nil)
	if err != nil {
		return 0, err
	}
	name, err := taxonomies.Namers.Build(tools, env.Algorithms[taxonomies.Namers.Name()], nil)
	if err != nil {
		return 0, err
	}
	at, f := map[string]taxonomies.Text{}, &taxonomies.Findings{Tree: t, Docs: docs, All: treeLater + treeNew,
		Names: name,
		Seen:  map[string]int{}}
	for _, x := range p.strangers() {
		at[x.ID], f.Unfiled = x, append(f.Unfiled, x.ID)
	}
	f.Read = func(_ context.Context, ids []string) ([]taxonomies.Text, error) {
		var out []taxonomies.Text
		for _, id := range ids {
			if x, ok := at[id]; ok {
				out = append(out, x)
			}
		}
		return out, nil
	}
	ideas, err := keeper.Look(ctx, f)
	if err != nil {
		return 0, err
	}
	best := 0
	for _, x := range ideas {
		for _, n := range x.New {
			best = max(best, len(n.Docs))
		}
	}
	return float64(best) / treeNew, nil
}

// leafNotes fills the pile with notes, each on one narrow subject, with words of the broad one and of others.
func (p *pile) leafNotes(prefix string, n int) []taxonomies.Text {
	out := make([]taxonomies.Text, n)
	filler := strings.Fields(noteFiller)
	for i := range out {
		leaf := i % (len(treeSubjects) * 3)
		s := treeSubjects[leaf/3]
		var ws []string
		for range 24 + p.r.IntN(20) {
			switch p.r.IntN(10) {
			case 0, 1:
				ws = append(ws, p.one(strings.Fields(s[0])...))
			case 2, 3:
				ws = append(ws, p.one(strings.Fields(s[1+leaf%3])...))
			case 4:
				if p.r.IntN(3) == 0 {
					other := treeSubjects[p.r.IntN(len(treeSubjects))]
					ws = append(ws, p.one(strings.Fields(other[p.r.IntN(4)])...))
				}
			default:
				ws = append(ws, p.one(filler...))
			}
		}
		out[i] = taxonomies.Text{ID: prefix + strconv.Itoa(i), Body: strings.Join(ws, " ") + "."}
		p.of = append(p.of, leaf)
	}
	return out
}

// over is the broad subject of each note.
func (p *pile) over() []int {
	out := make([]int, len(p.of))
	for i, leaf := range p.of {
		out[i] = leaf / 3
	}
	return out
}

// strangers are notes on a subject that the tree does not have. They are the same every time.
func (*pile) strangers() []taxonomies.Text {
	p := &pile{r: rand.New(rand.NewPCG(5, 11))} //nolint:gosec // it must repeat
	filler := strings.Fields(noteFiller)
	out := make([]taxonomies.Text, treeNew)
	for i := range out {
		var ws []string
		for range 12 {
			ws = append(ws, p.one(strings.Fields(treeStranger)...), p.one(filler...), p.one(filler...))
		}
		out[i] = taxonomies.Text{ID: "s" + strconv.Itoa(i), Body: strings.Join(ws, " ") + "."}
	}
	return out
}

// Correctness gates for the two time axes. The calls of the
// temporal world are read one at a time, in several orders, with people's edits, an entity merge and a source
// deletion in between, and the store is checked against what could be known at each step. Hard gates are exact
// properties of the model (nothing lost, nothing ambiguous, the past reproducible). Soft gates are accuracies.

// expression is a sentence, the day of its source and the valid interval it should give.
type expression struct{ text, ref, from, to string }

// expressions are the time expressions the resolver is held to (temporal.EXPRESSIONS).
var expressions = []expression{
	{"Acme has been on Scale since March.", "2026-06-09", "2026-03-01", ""},
	{"Acme has been on Scale since 12 April 2026.", "2026-06-09", "2026-04-12", ""},
	{"Since 2026-04-12 Acme is on Scale.", "2026-06-09", "2026-04-12", ""},
	{"Acme moved to Scale two weeks ago.", "2026-06-09", "2026-05-26", ""},
	{"Acme upgraded three months ago.", "2026-06-09", "2026-03-09", ""},
	{"Last month Acme signed up for Scale.", "2026-06-09", "2026-05-01", ""},
	{"Acme signed up for Scale last quarter.", "2026-06-09", "2026-01-01", ""},
	{"Acme signed up yesterday.", "2026-06-09", "2026-06-08", ""},
	{"As of yesterday the owner is Dana.", "2026-06-09", "2026-06-08", ""},
	{"As of 1 May 2026 Acme is on Scale.", "2026-06-09", "2026-05-01", ""},
	{"Effective 2026-07-01 Acme is on Summit.", "2026-06-09", "2026-07-01", ""},
	{"Acme will be on Summit starting next month.", "2026-06-09", "2026-07-01", ""},
	{"Acme moves to Summit next quarter.", "2026-06-09", "2026-07-01", ""},
	{"Starting in 2 weeks Bob is the owner.", "2026-06-09", "2026-06-23", ""},
	{"Acme has been a customer since 2021.", "2026-06-09", "2021-01-01", ""},
	{"Acme joined in Q3 2025.", "2026-06-09", "2025-07-01", ""},
	{"Acme joined in March 2025.", "2026-06-09", "2025-03-01", ""},
	{"Acme joined on March 3, 2025.", "2026-06-09", "2025-03-03", ""},
	{"Acme joined on 3rd of March 2025.", "2026-06-09", "2025-03-03", ""},
	{"Since November Acme uses Audit Log.", "2026-01-20", "2025-11-01", ""},
	{"Acme is on Launch until 30 June 2026.", "2026-06-09", "", "2026-06-30"},
	{"The contract runs through 30 June 2026.", "2026-06-09", "", "2026-07-01"},
	{"Acme stays on Launch through the end of 2026.", "2026-06-09", "", "2027-01-01"},
	{"Acme was on Launch until March 2026.", "2026-06-09", "", "2026-03-01"},
	{"Acme was on Launch from January 2025 to March 2026.", "2026-06-09", "2025-01-01", "2026-03-01"},
	{"Acme was on Launch from 2025-01-15 until 2026-03-02.", "2026-06-09", "2025-01-15", "2026-03-02"},
	{"Between March 2025 and May 2025 Bob was the owner.", "2026-06-09", "2025-03-01", "2025-05-01"},
	{"Acme no longer uses Audit Log.", "2026-06-09", "", "2026-06-09"},
	{"Acme used to be on Launch.", "2026-06-09", "", "2026-06-09"},
	{"Acme stopped using Audit Log in May.", "2026-06-09", "", "2026-05-01"},
	{"Acme cancelled two weeks ago.", "2026-06-09", "", "2026-05-26"},
	{"Acme is on Scale.", "2026-06-09", "", ""},
	{"Acme has 2024 seats.", "2026-06-09", "", ""},
	{"The renewal date is 3 March 2027.", "2026-06-09", "", ""},
	{"Acme may move to Scale.", "2026-06-09", "", ""},
	{"Acme pays 1,200 per month.", "2026-06-09", "", ""},
	{"We met Acme and they are on Scale.", "2026-06-09", "", ""},
	{"Ticket TCK-2026 is assigned to Dana.", "2026-06-09", "", ""},
	{"Acme has been on Scale for three months.", "2026-06-09", "2026-03-09", ""},
	{"Acme switched to Scale at the beginning of the year.", "2026-06-09", "2026-01-01", ""},
	{"Acme renewed on the 3rd.", "2026-06-09", "2026-06-03", ""},
	{"Acme left us in early May.", "2026-06-09", "", "2026-05-01"},
	{"Acme moved to Scale the week before last.", "2026-06-09", "2026-05-25", ""},
	{"Acme joined a year and a half ago.", "2026-06-09", "2024-12-09", ""},
	{"Acme has been with us since the summer of 2024.", "2026-06-09", "2024-06-01", ""},
	{"Acme is on Scale until the end of June.", "2026-06-09", "", "2026-07-01"},
	{"Acme stays on Launch through the end of Q2.", "2026-06-09", "", "2026-07-01"},
	{"Acme has used Smart Routing for the last two months.", "2026-06-09", "2026-04-09", ""},
	{"Acme is on Launch until the start of July.", "2026-06-09", "", "2026-07-01"},
	{"Q2 was a good quarter for Acme.", "2026-06-09", "", ""},
	{"Acme will be on Summit by the end of June.", "2026-06-09", "2026-07-01", ""},
}

// resolverAccuracy checks every expression against the resolver.
func resolverAccuracy() M {
	bad := []any{}
	for _, e := range expressions {
		h := knowledge.Resolve(e.text, e.ref)
		if h.ValidFrom != e.from || h.ValidTo != e.to {
			bad = append(bad, M{"text": e.text, "expected": []any{basic.OrNil(e.from), basic.OrNil(e.to)},
				"got": []any{basic.OrNil(h.ValidFrom), basic.OrNil(h.ValidTo)}})
		}
	}
	return M{"n": len(expressions), "accuracy": basic.Round(1-float64(len(bad))/float64(len(expressions)), 4),
		"errors": bad}
}

// fact is a live asserted fact by names: subject, property, value, from and to.
type fact [5]string

// trun is one reading of the calls into a fresh world.
type trun struct {
	w      *pipeline.World
	be     extraction.Backend
	docIDs map[string]string
}

// newRun opens a service world with the gold ontology seeded.
func newRun(pe *pipeline.Env, h *pipeline.Harness, g *pipeline.Gold) (*trun, error) {
	w, err := pe.NewServiceWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	if err := w.SeedGold(g); err != nil {
		return nil, err
	}
	return &trun{w: w, be: h.Backend(), docIDs: map[string]string{}}, nil
}

// read reads one call.
func (r *trun) read(c Call) error {
	b, _ := json.Marshal(M{"id": c.Ref, "date": c.Date, "title": c.Ref,
		"turns": []any{M{"speaker": "Dana Agent", "role": "agent", "text": c.Text}}})
	id, err := r.w.Read(r.be, string(b), c.Ref)
	r.docIDs[c.Ref] = id
	return err
}

// names maps every entity, merged ones too, to its name.
func (r *trun) names() (map[string]string, error) {
	rows, err := r.w.K.Store().Rows(r.w.Ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range rows {
		out[store.Str(e, "id")] = store.Str(e, "name")
	}
	return out, nil
}

// valueOf is a fact's object name or normalised value.
func valueOf(a map[string]any, nm map[string]string) string {
	if o := store.Str(a, "object_id"); o != "" {
		if n, ok := nm[o]; ok {
			return n
		}
	}
	if v, ok := a["value_norm"]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return "None"
}

// isLive tells whether a fact state counts as believed (store.LIVE_STATES).
func isLive(status string) bool {
	return status == "committed" || status == "superseded"
}

// facts are the live asserted facts by names, sorted, rows nil means the current facts.
func (r *trun) facts(rows []map[string]any) ([]fact, error) {
	nm, err := r.names()
	if err != nil {
		return nil, err
	}
	if rows == nil {
		cur, err := r.w.K.Store().Rows(r.w.Ctx, knowledge.Assertions, store.Query{})
		if err != nil {
			return nil, err
		}
		rows = append(rows, datasOf(cur)...)
	}
	out := []fact{}
	for _, a := range rows {
		if !isLive(store.Str(a, "status")) || store.Str(a, "assertion_status") != "asserted" {
			continue
		}
		s, ok := nm[store.Str(a, "subject_id")]
		if !ok {
			s = "?"
		}
		out = append(out, fact{s, store.Str(a, "property_id"), valueOf(a, nm), store.Str(a, "valid_from"),
			store.Str(a, "valid_to")})
	}
	sortFacts(out)
	return out, nil
}

// sortFacts sorts facts by every part.
func sortFacts(fs []fact) {
	sort.Slice(fs, func(i, j int) bool {
		for k := range fs[i] {
			if fs[i][k] != fs[j][k] {
				return fs[i][k] < fs[j][k]
			}
		}
		return false
	})
}

// sameFacts compares two sorted fact lists.
func sameFacts(a, b []fact) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// datas reads the data of versions.
func datas(vs []store.Row) []map[string]any {
	out := make([]map[string]any, len(vs))
	for i, v := range vs {
		out[i] = store.Map(v, "data")
	}
	return out
}

// logState is a signature of every version of the knowledge store, and the last transaction time.
func (r *trun) logState() (map[string]string, string, error) {
	vs, err := r.w.K.Store().Range(r.w.Ctx, store.Window{Limit: 1 << 30})
	if err != nil {
		return nil, "", err
	}
	out, last := map[string]string{}, ""
	for _, v := range vs {
		b, _ := json.Marshal([]any{v["kind"], v["id"], v["valid_from"], v["valid_to"], v["tx_from"], v["data"]})
		h := sha256.Sum256(b)
		out[store.Str(v, "vid")] = hex.EncodeToString(h[:])[:16] + "|" + store.Str(v, "tx_to")
		if t := store.Str(v, "tx_from"); t > last {
			last = t
		}
	}
	return out, last, nil
}

// appendOnly counts versions that vanished, changed content, or had a closed tx_to moved.
func appendOnly(before, after map[string]string) int {
	bad := 0
	for vid, sig := range before {
		a, ok := after[vid]
		if !ok {
			bad++
			continue
		}
		h0, t0, _ := strings.Cut(sig, "|")
		h1, t1, _ := strings.Cut(a, "|")
		if h0 != h1 || (t0 != "" && t0 != t1) {
			bad++
		}
	}
	return bad
}

// step is what was believed after reading some calls.
type step struct {
	tx    string
	facts []fact
	n     int
}

// factSet is a set of facts.
func factSet(fs []fact) map[fact]bool {
	out := map[fact]bool{}
	for _, f := range fs {
		out[f] = true
	}
	return out
}

// factList lists the facts of a set that the other lacks, sorted, at most n, as JSON lists.
func factList(a, b map[fact]bool, n int) []any {
	var fs []fact
	for f := range a {
		if !b[f] {
			fs = append(fs, f)
		}
	}
	sortFacts(fs)
	out := []any{}
	for _, f := range fs[:min(n, len(fs))] {
		out = append(out, []any{f[0], f[1], f[2], f[3], f[4]})
	}
	return out
}

// count counts rows.
func (r *trun) count(t *store.Table, where expr.Expr) (int, error) {
	return r.w.K.Store().Count(r.w.Ctx, t, where)
}

// The phases of the temporal evaluation: reading in date order (intervals, closure, as-of on both axes, the past
// reproducible, append-only, diffs), other arrival orders, and people in the loop (edits kept, an effective-dated
// change, a merge, a source deletion), then the gates.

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
	maps.Copy(t.res, other.res)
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
		exact += basic.Bit(ws[f])
	}
	t.res["intervals"] = M{"gold": len(ws), "predicted": len(got), "exact": exact,
		"precision": basic.Round(float64(exact)/float64(max(1, len(got))), 4),
		"recall":    basic.Round(float64(exact)/float64(max(1, len(ws))), 4),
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
		both += basic.Bit(closedPred[k])
	}
	t.res["closure"] = M{"precision": basic.Round(float64(both)/float64(max(1, len(closedPred))), 4),
		"recall":      basic.Round(float64(both)/float64(max(1, len(closedGold))), 4),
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
		ok += basic.Bit(sameSet(vals, valueAt(t.gold[[2]string{p[0], p[1]}], p[2])))
		multi += basic.Bit(p[1] != "uses" && len(vals) > 1)
	}
	t.res["as_of_valid"] = M{"probes": len(t.probes), "accuracy": basic.Round(float64(ok)/float64(max(1,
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
		repro += basic.Bit(!sameFacts(fs, s.facts))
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
			ok += basic.Bit(sameSet(vals, valueAt(gk[[2]string{p[0], p[1]}], p[2])))
			n++
		}
	}
	t.res["as_of_both_axes"] = M{"probes": n, "accuracy": basic.Round(float64(ok)/float64(max(1, n)), 4)}
	t.res["past_reproducible"] = M{"steps": len(t.steps), "mismatches": repro}
	return nil
}

// diffs checks that the diff between two points turns one snapshot into the other.
func (t *temporal) diffs() error {
	rng := seeded.New(uint64(t.seed))
	pts := make([]string, len(t.steps))
	for i, s := range t.steps {
		pts[i] = s.tx
	}
	st, pairs, bad := t.a.w.K.Store(), 0, 0
	for range 25 {
		p1 := bitemporal.Point{ValidAt: seeded.Choice(rng, []string{"", "2026-04-01", "2026-07-15"})}
		p1.TxAt = seeded.Choice(rng, pts)
		p2 := bitemporal.Point{ValidAt: seeded.Choice(rng, []string{"", "2026-05-20"})}
		p2.TxAt = seeded.Choice(rng, pts)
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
		pairs += basic.Bit(len(s2) > 0)
		bad += basic.Bit(!sameMap(s1, s2))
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
		seeded.Shuffle(seeded.New(uint64(t.seed+k+1)), seq)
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
		if slices.Contains(t.accs, store.Str(e, "name")) && len(accs) < 2 {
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
		orphans += basic.Bit(len(ev) == 0)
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
	t.res["versions"] = M{"date_order": len(t.lastLog), "per_fact": basic.Round(float64(len(vs))/float64(max(1,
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
			measured(tried, float64(basic.Bit(!dated))), "<=", 0},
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

// gateValue is a gate's value: the counts of the hard gates as integers.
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

// The world of the temporal evaluation (evals/temporal.build_world and knowable): accounts whose plan, seat count
// and features change over 2026, written up as dated calls that state a change with its date, only show the new
// value, or look back, and the timeline the calls read so far justify.

// Statement is what one call says: subject, property, value and the days it names.
type Statement struct {
	S, P, V                 string
	Period                  int
	Many, Retro             bool
	Day, Start, End, Denied string
}

// Call is one dated call of the temporal world.
type Call struct {
	Ref, Date, Text string
	St              Statement
}

// plus adds days to an ISO day.
func plus(day string, n int) string {
	t, _ := time.Parse(time.DateOnly, day)
	return t.AddDate(0, 0, n).Format(time.DateOnly)
}

// daysBetween is b minus a in days.
func daysBetween(a, b string) int {
	ta, _ := time.Parse(time.DateOnly, a)
	tb, _ := time.Parse(time.DateOnly, b)
	return int(tb.Sub(ta).Hours() / 24)
}

// say writes a day the way a call does: ISO or "12 April 2026".
func say(day string, rng *seeded.Rand) string {
	t, _ := time.Parse(time.DateOnly, day)
	return seeded.Choice(rng, []string{day, fmt.Sprintf("%d %s", t.Day(), t.Format("January 2006"))})
}

// intRange is range(a, b).
func intRange(a, b int) []int {
	out := make([]int, 0, b-a)
	for i := a; i < b; i++ {
		out = append(out, i)
	}
	return out
}

// tworld builds the calls.
type tworld struct {
	rng   *seeded.Rand
	calls []Call
}

// call adds a call.
func (w *tworld) call(day, text string, st Statement) {
	st.Day = day
	w.calls = append(w.calls, Call{Ref: fmt.Sprintf("tcall-%03d", len(w.calls)+1), Date: day, Text: text, St: st})
}

// templates are the phrasings of a single-valued timeline: now, since, until, from-to.
type templates [4]string

// fill writes a template.
func fill(tpl, a, v, d, e string) string {
	return strings.NewReplacer("{a}", a, "{v}", v, "{d}", d, "{e}", e).Replace(tpl)
}

// hasPeriod tells whether a call already speaks of this period.
func (w *tworld) hasPeriod(acc, prop string, i int) bool {
	for _, c := range w.calls {
		if c.St.S == acc && c.St.P == prop && c.St.Period == i && !c.St.Many {
			return true
		}
	}
	return false
}

// timeline writes the calls of one single-valued timeline.
func (w *tworld) timeline(acc, prop string, pool []string, tpl templates) {
	rng := w.rng
	k := rng.RandInt(1, 3)
	starts := seeded.Sample(rng, intRange(20, 230), k)
	sort.Ints(starts)
	var values []string
	if pool != nil {
		values = seeded.Sample(rng, pool, k)
	} else {
		for _, x := range seeded.Sample(rng, intRange(20, 900), k) {
			values = append(values, fmt.Sprint(x))
		}
	}
	for i := range k {
		start := plus("2026-01-01", starts[i])
		end, span := "", 40
		if i+1 < k {
			end = plus("2026-01-01", starts[i+1])
			span = daysBetween(start, end)
		}
		base := Statement{S: acc, P: prop, V: values[i], Period: i}
		if rng.Random() < 0.55 {
			day := plus(start, rng.RandInt(1, max(1, span-1)))
			st := base
			st.Start = start
			w.call(day, fill(tpl[1], acc, values[i], say(start, rng), ""), st)
		}
		if rng.Random() < 0.8 || !w.hasPeriod(acc, prop, i) {
			day := plus(start, rng.RandInt(0, max(0, span-1)))
			w.call(day, fill(tpl[0], acc, values[i], "", ""), base)
		}
		if end != "" && tpl[2] != "" && rng.Random() < 0.4 {
			w.lookBack(base, tpl, start, end)
		}
	}
}

// lookBack writes a later call that says when a period ended, and maybe when it began.
func (w *tworld) lookBack(base Statement, tpl templates, start, end string) {
	rng := w.rng
	day := plus(end, rng.RandInt(5, 60))
	st := base
	st.End, st.Retro = end, true
	if rng.Random() < 0.5 {
		w.call(day, fill(tpl[2], base.S, base.V, say(end, rng), ""), st)
		return
	}
	st.Start = start
	d := say(start, rng)
	w.call(day, fill(tpl[3], base.S, base.V, d, say(end, rng)), st)
}

// features writes the many-valued feature calls of an account: switched on, some switched off again.
func (w *tworld) features(acc string, feats []string) {
	rng := w.rng
	for _, f := range seeded.Sample(rng, feats, 2) {
		start := plus("2026-01-01", rng.RandInt(10, 120))
		base := Statement{S: acc, P: "uses", V: f, Many: true}
		if rng.Random() < 0.5 {
			day := plus(start, rng.RandInt(1, 30))
			st := base
			st.Start = start
			w.call(day, fmt.Sprintf("%s uses %s since %s.", acc, f, say(start, rng)), st)
		} else {
			w.call(start, fmt.Sprintf("%s uses %s.", acc, f), base)
		}
		if rng.Random() < 0.5 {
			end := plus(start, rng.RandInt(45, 150))
			day := plus(end, rng.RandInt(0, 20))
			st := base
			st.Denied = end
			text := fmt.Sprintf("%s does not use %s.", acc, f)
			if day != end {
				text = fmt.Sprintf("%s does not use %s as of %s.", acc, f, say(end, rng))
			}
			w.call(day, text, st)
		}
	}
}

// BuildTemporalWorld makes the calls of the temporal world, and the accounts they are about.
func BuildTemporalWorld(seed, nAccounts int) ([]Call, []string, error) {
	g, err := LoadGold("saas_support", "")
	if err != nil {
		return nil, nil, err
	}
	names := map[string][]string{}
	for _, e := range g.Data.Entities {
		names[e.Cls] = append(names[e.Cls], e.Name)
	}
	if n := len(names["Feature"]); n < 2 {
		return nil, nil, fmt.Errorf("the temporal world needs two features for each account, the gold set has %d", n)
	}
	accounts := names["Account"][:min(nAccounts, len(names["Account"]))]
	w := &tworld{rng: seeded.New(uint64(seed))}
	for _, acc := range accounts {
		w.timeline(acc, "subscribesTo", names["Plan"], templates{"{a} is on {v}.", "{a} has been on {v} since {d}.",
			"{a} was on {v} until {d}.", "{a} was on {v} from {d} to {e}."})
		w.timeline(acc, "seatCount", nil, templates{"{a} has {v} seats.", "{a} has {v} seats as of {d}.", "", ""})
		w.features(acc, names["Feature"])
	}
	return w.calls, accounts, nil
}

// Interval is one value of a timeline and the days it held.
type Interval struct {
	S, P, V  string
	From, To string
	Many     bool
}

// Knowable is the timeline the given calls justify, per subject and property, sorted by start.
func Knowable(calls []Call) map[[2]string][]*Interval {
	per, order := knownIntervals(calls)
	for _, c := range calls {
		st := c.St
		if st.Denied == "" {
			continue
		}
		if x := per[st.S+"\x00"+st.P+"\x00"+st.V]; x != nil && x.From < st.Denied && (x.To == "" || st.Denied < x.To) {
			x.To = st.Denied
		}
	}
	out := map[[2]string][]*Interval{}
	for _, k := range order {
		x := per[k]
		out[[2]string{x.S, x.P}] = append(out[[2]string{x.S, x.P}], x)
	}
	for _, xs := range out {
		closeTimeline(xs)
	}
	return out
}

// knownIntervals are the values the calls show, each with the earliest start and end they state.
func knownIntervals(calls []Call) (map[string]*Interval, []string) {
	per := map[string]*Interval{}
	var order []string
	for _, c := range calls {
		st := c.St
		if st.Denied != "" {
			continue
		}
		k := st.S + "\x00" + st.P + "\x00" + st.V
		if !st.Many {
			k = fmt.Sprintf("%s#%d", k, st.Period)
		}
		x, ok := per[k]
		if !ok {
			x = &Interval{S: st.S, P: st.P, V: st.V, Many: st.Many}
			per[k] = x
			order = append(order, k)
		}
		start := st.Start
		if start == "" && !st.Retro {
			start = st.Day
		}
		if start != "" && (x.From == "" || start < x.From) {
			x.From = start
		}
		if st.End != "" && (x.To == "" || st.End < x.To) {
			x.To = st.End
		}
	}
	return per, order
}

// closeTimeline sorts a timeline by start and ends each single value where the next known one starts.
func closeTimeline(xs []*Interval) {
	sort.SliceStable(xs, func(i, j int) bool { return xs[i].From < xs[j].From })
	if xs[0].Many {
		return
	}
	for i, x := range xs {
		for _, y := range xs[i+1:] {
			if y.From != "" && y.From > x.From {
				if x.To == "" || y.From < x.To {
					x.To = y.From
				}
				break
			}
		}
	}
}

// valueAt is the set of values a timeline holds on a day.
func valueAt(tl []*Interval, day string) map[string]bool {
	out := map[string]bool{}
	for _, x := range tl {
		if (x.From != "" || x.To != "") && (x.From == "" || x.From <= day) && (x.To == "" || day < x.To) {
			out[x.V] = true
		}
	}
	return out
}

// Valid time read by the model, measured against valid time read by rules, on the same facts.
//
// Two sets of dated snippets, each with the facts it states and when each holds. "plain" is the sentences the rules
// are specified by, which asks whether the model keeps to the same conventions. "natural" is calls written the way
// people talk, where the time is in another sentence or said by the other speaker. It was written before the first
// model run and not tuned against it. Every snippet is read once under the gold schema, then each fact is timed by
// each reader. A fact the extractor missed counts against none of them, so the share of statements it did not miss is a
// score of its own.

//go:embed validtime_cases.json
var naturalCases []byte

// timeReaders are the readers compared: the rules, the backend, the backend with the rules wherever it gave no time,
// and what population does by default.
var timeReaders = []string{"rules", "model", "model_then_rules", "pipeline_default"}

// timeCase is one dated snippet.
type timeCase struct {
	ID    string `json:"id"`
	Date  string `json:"date"`
	Turns []struct {
		Speaker string `json:"speaker"`
		Text    string `json:"text"`
	} `json:"turns"`
	Expect []timeWant `json:"expect"`
}

// timeWant is a statement of a snippet, found by a term in its object or value, and its time: none, start and a day,
// end and a day, or span and two days.
type timeWant struct {
	Term string   `json:"term"`
	Want []string `json:"want"`
}

// timeCases are the snippets of a set.
func timeCases(set string) ([]timeCase, error) {
	switch set {
	case "natural":
		var out []timeCase
		return out, json.Unmarshal(naturalCases, &out)
	case "plain":
		out := make([]timeCase, len(expressions))
		for i, e := range expressions {
			c := timeCase{ID: fmt.Sprintf("p%02d", i+1), Date: e.ref,
				Expect: []timeWant{{Want: intervalReading(e.from, e.to)}}}
			c.Turns = append(c.Turns, struct {
				Speaker string `json:"speaker"`
				Text    string `json:"text"`
			}{"Dana Agent", e.text})
			out[i] = c
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown set %q: natural or plain", set)
}

// intervalReading is an interval in the terms of the expectations.
func intervalReading(from, to string) []string {
	switch {
	case from != "" && to != "":
		return []string{"span", from, to}
	case from != "":
		return []string{"start", from}
	case to != "":
		return []string{"end", to}
	}
	return []string{"none"}
}

// factReading is what an interval says about a fact: a denial with a day says that the fact ended that day.
func factReading(status, from, to string) []string {
	if status != "negated" {
		return intervalReading(from, to)
	}
	if from == "" {
		from = to
	}
	return intervalReading("", from)
}

// readTime times one fact with every reader.
func readTime(f *extraction.RawFact, day string) map[string][]string {
	h := knowledge.ResolveFact(f.Quote, day, f.Statement())
	byRules := factReading(f.Status, h.ValidFrom, h.ValidTo)
	model := factReading(f.Status, f.ValidFrom, f.ValidTo)
	out := map[string][]string{"rules": byRules, "model": model, "model_then_rules": model, "pipeline_default": model}
	if f.ValidFrom == "" && f.ValidTo == "" {
		out["model_then_rules"] = byRules
		if f.TimeRead == "" || f.TimeRead == "dropped" {
			out["pipeline_default"] = byRules
		}
	}
	return out
}

// timeTally counts one reader's statements, right and in all, those with a time and those without.
type timeTally struct{ right, timedRight, timed, untimedRight, untimed int }

// add counts one statement.
func (t *timeTally) add(ok, timed bool) {
	t.right += basic.Bit(ok)
	if timed {
		t.timed++
		t.timedRight += basic.Bit(ok)
		return
	}
	t.untimed++
	t.untimedRight += basic.Bit(ok)
}

// json is the tally with its shares.
func (t *timeTally) json(scored int) M {
	share := func(a, n int) float64 { return basic.Round(float64(a)/float64(max(1, n)), 4) }
	return M{"accuracy": share(t.right, scored), "right": t.right, "wrong": scored - t.right,
		"timed_accuracy": share(t.timedRight, t.timed), "timed": t.timed,
		"untimed_accuracy": share(t.untimedRight, t.untimed), "untimed": t.untimed}
}

// validTime is one set being scored.
type validTime struct {
	tally           map[string]*timeTally
	rows            []any
	missing, scored int
}

// score scores the statements of one snippet against the facts read from it.
func (v *validTime) score(c timeCase, facts []*extraction.RawFact) {
	texts := make([]string, len(c.Turns))
	for i, t := range c.Turns {
		texts[i] = t.Text
	}
	for _, w := range c.Expect {
		mine := factsAbout(facts, w)
		if len(mine) == 0 {
			v.missing++
			v.rows = append(v.rows, M{"id": c.ID, "term": w.Term, "want": w.Want, "missing": true})
			continue
		}
		v.scored++
		row := M{"id": c.ID, "text": strings.Join(texts, " / "), "term": w.Term, "want": w.Want}
		phrases := map[string]bool{}
		got := map[string]map[string]bool{}
		for _, f := range mine {
			if f.TimePhrase != "" {
				phrases[f.TimePhrase] = true
			}
			for n, r := range readTime(f, c.Date) {
				if got[n] == nil {
					got[n] = map[string]bool{}
				}
				got[n][strings.Join(r, "|")] = true
			}
		}
		for _, n := range timeReaders {
			ok := len(got[n]) == 1 && got[n][strings.Join(w.Want, "|")]
			v.tally[n].add(ok, w.Want[0] != "none")
			row[n] = M{"ok": ok, "got": basic.SortedKeys(got[n])}
		}
		row["phrases"] = basic.SortedKeys(phrases)
		v.rows = append(v.rows, row)
	}
}

// factsAbout are the facts of a statement. A date's own value is never the time it holds, so dates are not scored.
// for a fact that ended, "switched from Launch to Scale" must not score the plan before against the plan after.
func factsAbout(facts []*extraction.RawFact, w timeWant) []*extraction.RawFact {
	var out []*extraction.RawFact
	for _, f := range facts {
		said := f.Object
		if said == "" {
			said = f.Value
		}
		if !strings.Contains(textutil.NormText(said), w.Term) || f.Datatype == "date" {
			continue
		}
		if w.Term != "" && w.Want[0] == "end" && f.Status != "asserted" && f.Status != "negated" {
			continue
		}
		out = append(out, f)
	}
	return out
}

// RunValidTime reads one set with a backend and scores every reader.
func RunValidTime(ctx context.Context, pe *pipeline.Env, be extraction.Backend, set string, log func(string)) (
	M, error) {
	cases, err := timeCases(set)
	if err != nil {
		return nil, err
	}
	w, err := pe.NewWorld(ctx)
	if err != nil {
		return nil, err
	}
	g, err := LoadGold("saas_support", "")
	if err != nil {
		return nil, err
	}
	if err := w.SeedGold(g); err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	schema, err := extraction.SchemaViewOf(ctx, o, w.Rv, true, nil)
	if err != nil {
		return nil, err
	}
	v := &validTime{tally: map[string]*timeTally{}, rows: []any{}}
	for _, n := range timeReaders {
		v.tally[n] = &timeTally{}
	}
	unusable := &pipeline.Unusable{}
	unusable.Watch(be)
	read, err := readSnippets(ctx, w, be, schema, cases)
	if err != nil {
		return nil, err
	}
	for i, c := range cases {
		v.score(c, read[i])
		log(fmt.Sprintf("valid-time[%s] %s: %d facts", set, c.ID, len(read[i])))
	}
	readers := M{}
	for _, n := range timeReaders {
		readers[n] = v.tally[n].json(v.scored)
	}
	res := M{"set": set, "cases": len(cases), "statements": v.scored + v.missing, "scored": v.scored,
		"missing": v.missing, "readers": readers, "rows": v.rows, "usage": be.Usage()}
	unusable.Into(res)
	return res, nil
}

// snippetReaders is how many snippets are read at the same time.
const snippetReaders = 16

// readSnippets reads every snippet, several at the same time, since a model takes seconds for each.
func readSnippets(ctx context.Context, w *pipeline.World, be extraction.Backend, schema *extraction.SchemaView,
	cases []timeCase) ([][]*extraction.RawFact, error) {
	out := make([][]*extraction.RawFact, len(cases))
	reads := make([]func() error, len(cases))
	for i, c := range cases {
		reads[i] = func() (err error) {
			out[i], err = readSnippet(ctx, w, be, schema, c)
			return err
		}
	}
	return out, pipeline.ParallelUpTo(snippetReaders, reads...)
}

// readSnippet stores one snippet as a call and reads its facts.
func readSnippet(ctx context.Context, w *pipeline.World, be extraction.Backend, schema *extraction.SchemaView,
	c timeCase) ([]*extraction.RawFact, error) {
	turns := make([]any, len(c.Turns))
	for i, t := range c.Turns {
		turns[i] = M{"speaker": t.Speaker, "role": "agent", "text": t.Text}
	}
	b, err := json.Marshal(M{"id": c.ID, "date": c.Date, "title": c.ID, "turns": turns})
	if err != nil {
		return nil, err
	}
	id, err := w.Ing.Content(ctx, string(b), "transcript_json", c.ID, "", nil)
	if err != nil {
		return nil, err
	}
	dx, err := extraction.ExtractDocument(w.Ctx, w.Docs, be, id, schema)
	if err != nil {
		return nil, err
	}
	return dx.Facts, nil
}
