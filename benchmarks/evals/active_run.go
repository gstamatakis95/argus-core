// The review sessions of the active-review evaluation: each ordering reviews a budget of facts, the learner is
// fitted on the verdicts, and what is left is scored; then the worlds are pooled and the gates checked.

package evals

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pyrand"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/review"
)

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

// strategyWeights are the weights an active ordering uses.
func strategyWeights(strategy string, w review.Weights) review.Weights {
	switch strategy {
	case "active_fix":
		d := review.DefaultWeights()
		return review.Weights{Fix: w.Fix + w.Learn, Learn: 0, Risk: w.Risk, ImpactFloor: w.ImpactFloor,
			LearnScale: w.LearnScale, SpotEvery: d.SpotEvery}
	case "learned_conf":
		d := review.DefaultWeights()
		return review.Weights{Fix: 1, Learn: 0, Risk: 0, ImpactFloor: 1, LearnScale: d.LearnScale,
			SpotEvery: d.SpotEvery}
	}
	return w
}

// orderOf is the review order of a strategy over a budget.
func orderOf(rows []*ARow, strategy string, budget, seed int, w review.Weights) []string {
	rng := pyrand.NewString(fmt.Sprintf("%s|%d", strategy, seed))
	byID := map[string]*ARow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	switch strategy {
	case "random":
		ids := idsOf(rows)
		pyrand.Shuffle(rng, ids)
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
	return activeOrder(rows, byID, budget, strategyWeights(strategy, w))
}

// activeOrder learns from each batch of verdicts, re-scores and takes the next batch.
func activeOrder(rows []*ARow, byID map[string]*ARow, budget int, w review.Weights) []string {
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
		sc := review.Acquisition(model, left, w, batch)
		for _, s := range sc[:min(batch, budget-len(order), len(sc))] {
			order = append(order, s.ID)
			done[s.ID] = true
		}
	}
	return order
}

// session reviews a budget of facts in a strategy's order and scores what is left.
func session(rows []*ARow, strategy string, budget, seed int, w review.Weights) sessionOut {
	order := orderOf(rows, strategy, budget, seed, w)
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
		wrong += b2i(!r.OK)
	}
	found := 0
	for _, id := range s.order {
		found += b2i(!byID[id].OK)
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
		"est_left_wrong": metrics.Round(est, 2)}
}

// pyRoundHalf is Python's round(x) to an integer, half to even.
func pyRoundHalf(x float64) int {
	return int(math.RoundToEven(x))
}

// runWorld runs every strategy over one world.
func runWorld(w *AWorld, strategies []string, wts review.Weights, repeats int) M {
	rows, n := w.Rows, len(w.Rows)
	wrong := 0
	for _, r := range rows {
		wrong += b2i(!r.OK)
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
			full := session(rows, base, max(1, pyRoundHalf(top*float64(n))), rep, wts)
			curve = addCurve(curve, full.order, rows)
			for _, b := range budgets {
				k := max(1, pyRoundHalf(b*float64(n)))
				part := full
				if b != top {
					part = session(rows, base, k, rep, wts)
				}
				per[budgetKey(b)] = append(per[budgetKey(b)], measure(rows, part, learns[st]))
			}
		}
		perStrategy[st] = M{"at": aggregate(per), "curve": scaleCurve(curve, reps)}
	}
	out["strategies"] = perStrategy
	return out
}

// budgetKey is a budget as Python's str of it.
func budgetKey(b float64) string {
	return pyStr(b)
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
		out = append(out, metrics.Round(x/float64(reps), 2))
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
				a[k] = metrics.Round(sum/float64(len(ms)), 4)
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
					ms = append(ms, path(w, "strategies", st, "at", budgetKey(b)).(M))
				}
			}
			sb[budgetKey(b)] = pooled(ms)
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
		return metrics.Round(s/float64(len(vals)), 4)
	}
	cerr := 0.0
	for _, m := range ms {
		a, _ := num(m["est_left_wrong"])
		b, _ := num(m["left_wrong"])
		cerr += math.Abs(a - b)
	}
	var share any
	if w := sum("wrong"); w > 0 {
		share = metrics.Round(sum("found")/w, 4)
	}
	return M{"found_share": share, "hit_rate": metrics.Round(sum("found")/math.Max(1, sum("reviewed")), 4),
		"brier_left": mean("brier"), "ece_left": mean("ece"), "auroc_left": mean("auroc"),
		"count_error": metrics.Round(cerr/math.Max(1, float64(len(ms))), 2)}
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
			val = metrics.Round(v, 4)
			ok = passes(g.op, v, g.thr) || (g.op == ">" && v > g.thr)
			if g.op == ">" {
				ok = v > g.thr
			}
		}
		out = append(out, M{"id": g.id, "gate": g.text, "value": val, "threshold": g.op + " " + pyStr(g.thr),
			"passed": ok})
	}
	return out
}

// RunActive builds every world and runs the experiment.
func RunActive(ctx context.Context, pe *pipeline.Env, seeds []int, cache string, log func(string)) (M, error) {
	textutil.SeedIDs(20261221)
	wts := review.DefaultWeights()
	var worlds []M
	for _, noisy := range []bool{false, true} {
		for _, d := range activeDomains {
			for _, s := range seeds {
				w, err := cachedWorld(ctx, pe, d, s, noisy, cache)
				if err != nil {
					return nil, err
				}
				log(fmt.Sprintf("active: %s seed %d noisy=%v: %d facts", d, s, noisy, len(w.Rows)))
				worlds = append(worlds, runWorld(w, Strategies, wts, 5))
			}
		}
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

// cachedWorld reads a world from the cache directory, or builds and keeps it there.
func cachedWorld(ctx context.Context, pe *pipeline.Env, d string, s int, noisy bool, cache string) (*AWorld,
	error) {
	kind := "natural"
	if noisy {
		kind = "noisy"
	}
	file := ""
	if cache != "" {
		file = filepath.Join(cache, fmt.Sprintf("%s-%d-%s.json", d, s, kind))
		if b, err := os.ReadFile(filepath.Clean(file)); err == nil {
			var w AWorld
			if json.Unmarshal(b, &w) == nil {
				return &w, nil
			}
		}
	}
	w, err := BuildActiveWorld(ctx, pe, d, s, noisy)
	if err != nil || file == "" {
		return w, err
	}
	return w, writeJSON(file, w)
}

// activeNames are the strategies as the report names them.
var activeNames = map[string]string{"random": "Random", "confidence": "Least confident first",
	"queue_v1": "Fixed queue (before)", "active": "Active (this change)", "active_fix": "Active without the learn part",
	"learned_conf": "Learned confidence only", "random+learner": "Random order, learned confidence"}

// ActiveMarkdown is the report of an active-review result.
func ActiveMarkdown(res M) string {
	lines := []string{fmt.Sprintf("Active review order, seeds %v, batches of %v", res["seeds"], res["batch"]), ""}
	for _, part := range []string{"natural", "noisy"} {
		facts, wrong, n := 0, 0, 0
		for _, w := range res["worlds"].([]any) {
			if wm := w.(M); (wm["noisy"] == true) == (part == "noisy") {
				n, facts, wrong = n+1, facts+wm["facts"].(int), wrong+wm["wrong"].(int)
			}
		}
		lines = append(lines, fmt.Sprintf("%s worlds: %d corpora, %d facts, %d wrong", part, n, facts, wrong), "",
			"| Order | Found at 10% | Found at 20% | Found at 30% | ECE of the rest at 20% "+
				"| Brier of the rest at 20% | Count error at 20% |", "|---|---|---|---|---|---|---|")
		for _, st := range Strategies {
			v := path(res, "summary", part, st).(M)
			var cells []string
			for _, b := range []string{"0.1", "0.2", "0.3"} {
				f, _ := num(path(v, b, "found_share"))
				cells = append(cells, fmt.Sprintf("%.0f%%", 100*f))
			}
			e, _ := num(path(v, "0.2", "ece_left"))
			br, _ := num(path(v, "0.2", "brier_left"))
			ce, _ := num(path(v, "0.2", "count_error"))
			lines = append(lines, fmt.Sprintf("| %s | %s | %.3f | %.3f | %.1f |", activeNames[st],
				strings.Join(cells, " | "), e, br, ce))
		}
		lines = append(lines, "")
	}
	lines = append(lines, "| Gate | Value | Threshold | |", "|---|---|---|---|")
	for _, g := range res["gates"].([]M) {
		ok := "FAIL"
		if g["passed"] == true {
			ok = "pass"
		}
		lines = append(lines, fmt.Sprintf("| %v %v | %v | %v | %s |", g["id"], g["gate"], pyNum(g["value"]),
			g["threshold"], ok))
	}
	return strings.Join(lines, "\n")
}

// activeCmd is argus eval-active.
func activeCmd(ctx context.Context, args []string, env Env) error {
	fs := flag.NewFlagSet("eval-active", flag.ContinueOnError)
	fs.SetOutput(env.Err)
	out := fs.String("out", "benchmarks/results", "directory for the results file")
	split := fs.String("split", "test", "test (seeds 11 to 15) or dev (seeds 7 to 9, used for tuning)")
	cache := fs.String("cache", "", "keep the extracted worlds here between runs")
	strict := fs.Bool("strict", false, "fail unless every gate passes")
	known := fs.String("known-fail", "", "comma-separated gate ids known to fail, not counted by --strict")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if env.DatabaseURL == "" {
		return ErrNoDatabase
	}
	pe, err := pipeline.OpenEnv(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pe.Close()
	seeds := TestSeeds
	if *split != "test" {
		seeds = DevSeeds
	}
	res, err := RunActive(ctx, pe, seeds, *cache, func(s string) { _, _ = fmt.Fprintln(env.Err, s) })
	if err != nil {
		return err
	}
	res["split"] = *split
	file := filepath.Join(*out, "active-"+*split+".json")
	if err := writeJSON(file, res); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Out, "%s\nresults: %s\n", ActiveMarkdown(res), file)
	allowed := knownFails(*known)
	var knownFailing []string
	bad := false
	for _, g := range res["gates"].([]M) {
		if g["passed"] == true {
			continue
		}
		if id := g["id"].(string); allowed[id] {
			knownFailing = append(knownFailing, id)
		} else {
			bad = true
		}
	}
	if len(allowed) > 0 {
		_, _ = fmt.Fprintf(env.Out, "known failures (not counted): %v\n", knownFailing)
	}
	if *strict && bad {
		return ErrGates
	}
	return nil
}
