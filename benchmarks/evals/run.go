// Package evals runs Argus's evaluations (evals/run.py and the eval commands): all five tiers of the gold-set
// evaluation with the release gates, ablations and the regression test against a previous results file, plus the
// knowledge, temporal, active-review and alignment evaluations. No model is called.
package evals

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// M is a JSON object.
type M = map[string]any

// PipelineVersion is the pinned version of the pipeline under evaluation.
const PipelineVersion = "ccl-0.1.0"

// Gate is one release gate of docs/archive/02-evaluation-criteria.md.
type Gate struct {
	Name, Tier, Kind, Key, Op string
	Threshold                 any
}

// Gates are the release gates. Thresholds are that document's starting guesses.
var Gates = []Gate{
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

// HeadlineRegression are the headline metrics whose drop of more than 0.01 is a regression.
var HeadlineRegression = []string{"class_f1_fuzzy", "taxonomic_f1", "relation_f1_typed", "cq_coverage",
	"triple_f1_gold_schema", "b_cubed_f1", "nil_precision"}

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
	for _, g := range Gates {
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
		"embedder": textutil.NewHashEmbedder(1024).Version(), "theta": cfg.Theta, "alpha": cfg.Alpha,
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
		"seconds": metrics.Round(seconds, 1), "usage": usage}
}

// perDoc maps documents to their triple counts in one setting of a results file.
func perDoc(res M, setting string) map[string]M {
	out := map[string]M{}
	rows, _ := path(res, setting, "t2_instances", "per_doc").([]any)
	for _, r := range rows {
		if m, ok := r.(M); ok {
			out[fmt.Sprint(m["doc"])] = m
		}
	}
	return out
}

// counts reads a [tp, n_pred, n_gold] triple.
func counts(v any) metrics.Counts {
	var c metrics.Counts
	xs, _ := v.([]any)
	for i := 0; i < len(xs) && i < 3; i++ {
		c[i], _ = num(xs[i])
	}
	return c
}

// Regression compares a candidate with a baseline: a paired bootstrap over documents on the triple metrics,
// Holm-corrected, and a drop of more than 0.01 on any headline metric.
func Regression(cand, base M, n int) M {
	pvals := map[string]float64{}
	for _, setting := range []string{"end_to_end", "gold_schema"} {
		ca, ba := perDoc(cand, setting), perDoc(base, setting)
		var docs []string
		for d := range ca {
			if _, ok := ba[d]; ok {
				docs = append(docs, d)
			}
		}
		sort.Strings(docs)
		if len(docs) == 0 {
			continue
		}
		for _, kind := range []string{"all", "rel", "attr"} {
			var a, b []metrics.Counts
			for _, d := range docs {
				a, b = append(a, counts(ca[d][kind])), append(b, counts(ba[d][kind]))
			}
			pvals[setting+".triple_f1."+kind] = metrics.PairedBootstrap(a, b, n, 13)
		}
	}
	sig := metrics.Holm(pvals)
	drops := M{}
	regressed := false
	for _, s := range sig {
		regressed = regressed || s
	}
	for _, k := range HeadlineRegression {
		a, okA := num(path(cand, "gate_inputs", k))
		b, okB := num(path(base, "gate_inputs", k))
		if okA && okB {
			r := a < b-0.01
			regressed = regressed || r
			drops[k] = M{"candidate": a, "baseline": b, "delta": metrics.Round(a-b, 4), "regressed": r}
		}
	}
	pv := M{}
	for k, v := range pvals {
		pv[k] = v
	}
	sg := M{}
	for k, v := range sig {
		sg[k] = v
	}
	return M{"paired_bootstrap_p": pv, "significant_regression": sg, "headline": drops, "regressed": regressed,
		"same_gold": path(cand, "pins", "gold_version") == path(base, "pins", "gold_version")}
}

// Save writes a results file, making its directory.
func Save(res M, file string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return err
	}
	b, err := json.MarshalIndent(res, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o600)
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

// Fmt renders a value as the reports do: three decimals without trailing zeros below 10, one above.
func Fmt(v any) string {
	switch x := v.(type) {
	case nil:
		return "n/a"
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case float64:
		if math.Abs(x) < 10 {
			return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", x), "0"), ".")
		}
		return fmt.Sprintf("%.1f", x)
	}
	return fmt.Sprint(v)
}

// mark is a gate's result cell.
func mark(p any) string {
	switch p {
	case true:
		return "pass"
	case false:
		return "**FAIL**"
	}
	return "n/a"
}

// SummaryMarkdown is the gate table of a results file (report.summary_markdown).
func SummaryMarkdown(res M) string {
	s := res["summary"].(M)
	hard := "all pass"
	if s["hard_gates_passed"] != true {
		hard = "FAIL"
	}
	head := fmt.Sprintf("### %v / %v / %v\n\n%v of %v gates pass, hard gates %s.", res["domain"], res["split"],
		path(res, "pins", "backend"), s["gates_passed"], s["gates_total"], hard)
	if f, _ := s["failed"].([]any); len(f) > 0 {
		names := make([]string, len(f))
		for i, x := range f {
			names[i] = fmt.Sprint(x)
		}
		head += " Failing: " + strings.Join(names, ", ") + "."
	}
	rows := []string{"| Gate | Tier | Type | Value | Threshold | Result |", "| --- | --- | --- | --- | --- | --- |"}
	for _, g := range gateList(res["gates"]) {
		rows = append(rows, fmt.Sprintf("| %v | %v | %v | %s | %v %s | %s |", g["gate"], g["tier"], g["kind"],
			Fmt(g["value"]), g["op"], Fmt(g["threshold"]), mark(g["passed"])))
	}
	return head + "\n\n" + strings.Join(rows, "\n")
}

// gateList reads the gates of a fresh or a decoded results file.
func gateList(v any) []M {
	switch x := v.(type) {
	case []M:
		return x
	case []any:
		out := make([]M, 0, len(x))
		for _, g := range x {
			if m, ok := g.(M); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// LoadGold regenerates a synthetic gold set from its seed, or reads one from a file.
func LoadGold(domain, file string) (*pipeline.Gold, error) {
	var s *gold.Set
	var err error
	if file != "" {
		s, err = gold.Load(file)
	} else {
		s, err = gold.Generate(domain, 7)
	}
	if err != nil {
		return nil, err
	}
	return pipeline.NewGold(s), nil
}
