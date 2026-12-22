// Package metrics holds the metric definitions of evals/metrics.py (docs/evaluation.md has the formulas): precision
// and recall, the hierarchy metrics, the clustering metrics of entity resolution, calibration, Wilson bounds,
// bootstrap intervals, the paired bootstrap and Holm's step-down. Pure functions over plain values.
package metrics

import (
	"math"
	"sort"
	"strconv"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pyrand"
)

// M is a JSON object as the Python reference builds it.
type M = map[string]any

// Round rounds as Python's round(x, n) does: to the nearest decimal of the exact binary value, ties to even.
func Round(x float64, n int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', n, 64), 64)
	return v
}

// Div is a / b, or zero when b is zero.
func Div(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

// PRF is precision, recall and F1 from a true-positive count and the two totals.
func PRF(tp, nPred, nGold float64) M {
	p, r := Div(tp, nPred), Div(tp, nGold)
	f1 := 0.0
	if p+r > 0 {
		f1 = Round(2*p*r/(p+r), 4)
	}
	return M{"p": Round(p, 4), "r": Round(r, 4), "f1": f1, "tp": tp, "n_pred": nPred, "n_gold": nGold}
}

// F1Of is the f1 of a PRF result.
func F1Of(m M) float64 {
	f, _ := m["f1"].(float64)
	return f
}

// HMean is the harmonic mean of two numbers, zero when both are zero.
func HMean(a, b float64) float64 {
	if a+b == 0 {
		return 0
	}
	return 2 * a * b / (a + b)
}

// Mean is numpy's mean: pairwise summation over blocks, divided by the count.
func Mean(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	return pairwise(xs) / float64(len(xs))
}

// pairwise is numpy's pairwise sum.
func pairwise(a []float64) float64 {
	n := len(a)
	switch {
	case n < 8:
		s := 0.0
		for _, x := range a {
			s += x
		}
		return s
	case n <= 128:
		var r [8]float64
		copy(r[:], a[:8])
		i := 8
		for ; i < n-(n%8); i += 8 {
			for k := range 8 {
				r[k] += a[i+k]
			}
		}
		s := ((r[0] + r[1]) + (r[2] + r[3])) + ((r[4] + r[5]) + (r[6] + r[7]))
		for ; i < n; i++ {
			s += a[i]
		}
		return s
	}
	h := n / 2
	h -= h % 8
	return pairwise(a[:h]) + pairwise(a[h:])
}

// Parents maps each class to its parent ("" for none).
type Parents = map[string]string

// closure gives every class's ancestors and every class's descendants.
func closure(parent Parents) (map[string]map[string]bool, map[string]map[string]bool) {
	anc := map[string]map[string]bool{}
	desc := map[string]map[string]bool{}
	for c := range parent {
		s, seen := map[string]bool{}, map[string]bool{c: true}
		for cur := parent[c]; cur != "" && !seen[cur]; cur = parent[cur] {
			s[cur], seen[cur] = true, true
		}
		anc[c] = s
	}
	for c, s := range anc {
		for a := range s {
			if desc[a] == nil {
				desc[a] = map[string]bool{}
			}
			desc[a][c] = true
		}
	}
	return anc, desc
}

// TaxonomicF1 is the Dellschaft-Staab taxonomic precision and recall over the common semantic cotopy of the
// matched classes (m maps predicted to gold).
func TaxonomicF1(pred, gold Parents, m map[string]string) M {
	if len(m) == 0 {
		return M{"tp": 0.0, "tr": 0.0, "tf": 0.0}
	}
	pa, pd := closure(pred)
	ga, gd := closure(gold)
	inv := map[string]bool{}
	for _, g := range m {
		inv[g] = true
	}
	var tps, trs []float64
	for _, p := range sortedKeys(m) {
		g := m[p]
		cp, cg := map[string]bool{}, map[string]bool{}
		for _, set := range []map[string]bool{pa[p], pd[p]} {
			for x := range set {
				if gx, ok := m[x]; ok {
					cp[gx] = true
				}
			}
		}
		for _, set := range []map[string]bool{ga[g], gd[g]} {
			for x := range set {
				if inv[x] {
					cg[x] = true
				}
			}
		}
		common := 0
		for x := range cp {
			if cg[x] {
				common++
			}
		}
		tps = append(tps, ratioOr1(common, len(cp)))
		trs = append(trs, ratioOr1(common, len(cg)))
	}
	tp, tr := sum(tps)/float64(len(tps)), sum(trs)/float64(len(trs))
	return M{"tp": Round(tp, 4), "tr": Round(tr, 4), "tf": Round(HMean(tp, tr), 4)}
}

// ratioOr1 is a / b, one when b is zero.
func ratioOr1(a, b int) float64 {
	if b == 0 {
		return 1
	}
	return float64(a) / float64(b)
}

// sum adds in order.
func sum(xs []float64) float64 {
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s
}

// sortedKeys lists a map's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// EdgeF1 scores the parent edges, mapped through m.
func EdgeF1(pred, gold Parents, m map[string]string) M {
	ge := map[[2]string]bool{}
	ng := 0
	for c, p := range gold {
		if p != "" {
			ge[[2]string{c, p}] = true
			ng++
		}
	}
	tp, np := 0, 0
	for c, p := range pred {
		if p == "" {
			continue
		}
		np++
		mc, ok1 := m[c]
		mp, ok2 := m[p]
		if ok1 && ok2 && ge[[2]string{mc, mp}] {
			tp++
		}
	}
	return PRF(float64(tp), float64(np), float64(ng))
}

// motifs is the share of chains and in-stars among the connected 3-node subgraphs of a hierarchy.
func motifs(parent Parents) (float64, float64) {
	kids := map[string]int{}
	chain := 0
	for c, p := range parent {
		_ = c
		if p != "" {
			kids[p]++
			if parent[p] != "" {
				chain++
			}
		}
	}
	star := 0
	for _, n := range kids {
		star += n * (n - 1) / 2
	}
	total := chain + star
	if total == 0 {
		return 0, 0
	}
	return float64(chain) / float64(total), float64(star) / float64(total)
}

// MotifDistance is half the L1 distance between the motif distributions.
func MotifDistance(pred, gold Parents) float64 {
	a1, a2 := motifs(pred)
	b1, b2 := motifs(gold)
	return Round(0.5*(math.Abs(a1-b1)+math.Abs(a2-b2)), 4)
}

// Shape is the mean depth and mean branching of a hierarchy.
func Shape(parent Parents) M {
	anc, _ := closure(parent)
	var depths []float64
	for _, c := range sortedKeys(anc) {
		depths = append(depths, float64(len(anc[c])))
	}
	kids := map[string]int{}
	for _, p := range parent {
		if p != "" {
			kids[p]++
		}
	}
	var br []float64
	for _, k := range sortedKeys(kids) {
		br = append(br, float64(kids[k]))
	}
	md, mb := 0.0, 0.0
	if len(depths) > 0 {
		md = Round(Mean(depths), 3)
	}
	if len(br) > 0 {
		mb = Round(Mean(br), 3)
	}
	return M{"mean_depth": md, "mean_branching": mb}
}

// Wilson is the lower bound of the Wilson score interval, nil for no trials.
func Wilson(successes, n int) any {
	if n == 0 {
		return nil
	}
	z := 1.96
	p := float64(successes) / float64(n)
	nf := float64(n)
	return Round((p+z*z/(2*nf)-z*math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)))/(1+z*z/nf), 4)
}

// ECE is the expected calibration error over ten bins, with the bins.
func ECE(conf []float64, correct []bool) M {
	if len(conf) == 0 {
		return M{"ece": nil, "bins": []any{}}
	}
	bins := 10
	out := []any{}
	total := 0.0
	for b := range bins {
		lo, hi := float64(b)/float64(bins), float64(b+1)/float64(bins)
		var cs, ok []float64
		for i, c := range conf {
			in := c >= lo && c < hi
			if b == bins-1 {
				in = c >= lo && c <= hi
			}
			if in {
				cs = append(cs, c)
				ok = append(ok, b2f(correct[i]))
			}
		}
		if len(cs) == 0 {
			continue
		}
		acc, avg := Mean(ok), Mean(cs)
		total += float64(len(cs)) / float64(len(conf)) * math.Abs(acc-avg)
		out = append(out, M{"lo": lo, "hi": hi, "n": len(cs), "confidence": Round(avg, 4), "accuracy": Round(acc, 4)})
	}
	return M{"ece": Round(total, 4), "bins": out}
}

// b2f is 1 for true.
func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Counts are one document's true positives, predictions and gold items.
type Counts = [3]float64

// MicroF1 is the micro F1 over documents.
func MicroF1(c []Counts) float64 {
	var tp, np, ng float64
	for _, x := range c {
		tp += x[0]
		np += x[1]
		ng += x[2]
	}
	return F1Of(PRF(tp, np, ng))
}

// BootstrapCI is the 95% interval of micro F1 by resampling documents, nil for fewer than two.
func BootstrapCI(perDoc []Counts, n int, seed uint64) any {
	if len(perDoc) < 2 {
		return nil
	}
	rng := pyrand.New(seed)
	vals := make([]float64, n)
	for k := range n {
		s := make([]Counts, len(perDoc))
		for i := range perDoc {
			s[i] = perDoc[rng.RandRange(0, len(perDoc))]
		}
		vals[k] = MicroF1(s)
	}
	sort.Float64s(vals)
	return []float64{Round(vals[int(0.025*float64(n))], 4), Round(vals[int(0.975*float64(n))-1], 4)}
}

// PairedBootstrap is the one-sided p-value that candidate a is worse than baseline b on micro F1.
func PairedBootstrap(a, b []Counts, n int, seed uint64) float64 {
	rng := pyrand.New(seed)
	notWorse := 0
	for range n {
		sa, sb := make([]Counts, len(a)), make([]Counts, len(a))
		for i := range a {
			j := rng.RandRange(0, len(a))
			sa[i], sb[i] = a[j], b[j]
		}
		if MicroF1(sa) >= MicroF1(sb) {
			notWorse++
		}
	}
	return float64(notWorse) / float64(n)
}

// Holm is Holm's step-down at alpha 0.05: which hypotheses are rejected.
func Holm(p map[string]float64) map[string]bool {
	keys := sortedKeys(p)
	sort.SliceStable(keys, func(i, j int) bool { return p[keys[i]] < p[keys[j]] })
	out := map[string]bool{}
	stop := false
	for i, k := range keys {
		stop = stop || p[k] > 0.05/float64(len(keys)-i)
		out[k] = !stop
	}
	return out
}

// JaccardSets is the mean Jaccard over every pair of sets.
func JaccardSets(sets []map[string]bool) float64 {
	var js []float64
	for i := range sets {
		for j := i + 1; j < len(sets); j++ {
			js = append(js, Jaccard(sets[i], sets[j]))
		}
	}
	if len(js) == 0 {
		return 1
	}
	return Round(Mean(js), 4)
}

// Jaccard is |a & b| / |a | b|, one for two empty sets.
func Jaccard[K comparable](a, b map[K]bool) float64 {
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 1
	}
	return float64(inter) / float64(union)
}
