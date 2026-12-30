// Package metrics holds the metric definitions of evals/metrics.py: precision
// and recall, the hierarchy metrics, the clustering metrics of entity resolution, calibration, Wilson bounds,
// bootstrap intervals, the paired bootstrap and Holm's step-down. Pure functions over plain values.
package metrics

import (
	"math"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// M is a JSON object.
type M = map[string]any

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
		f1 = basic.Round(2*p*r/(p+r), 4)
	}
	return M{"p": basic.Round(p, 4), "r": basic.Round(r, 4), "f1": f1, "tp": tp, "n_pred": nPred, "n_gold": nGold}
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

// Mean is the average, not a number when there is nothing to average.
func Mean(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	sum := 0.0
	for _, x := range xs {
		sum += x
	}
	return sum / float64(len(xs))
}

// Float is 1 for true.
func Float(b bool) float64 { return float64(basic.Bit(b)) }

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
	for _, p := range basic.SortedKeys(m) {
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
	return M{"tp": basic.Round(tp, 4), "tr": basic.Round(tr, 4), "tf": basic.Round(HMean(tp, tr), 4)}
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
	return basic.Round(0.5*(math.Abs(a1-b1)+math.Abs(a2-b2)), 4)
}

// Shape is the mean depth and mean branching of a hierarchy.
func Shape(parent Parents) M {
	anc, _ := closure(parent)
	var depths []float64
	for _, c := range basic.SortedKeys(anc) {
		depths = append(depths, float64(len(anc[c])))
	}
	kids := map[string]int{}
	for _, p := range parent {
		if p != "" {
			kids[p]++
		}
	}
	var br []float64
	for _, k := range basic.SortedKeys(kids) {
		br = append(br, float64(kids[k]))
	}
	md, mb := 0.0, 0.0
	if len(depths) > 0 {
		md = basic.Round(Mean(depths), 3)
	}
	if len(br) > 0 {
		mb = basic.Round(Mean(br), 3)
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
	return basic.Round((p+z*z/(2*nf)-z*math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)))/(1+z*z/nf), 4)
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
				ok = append(ok, Float(correct[i]))
			}
		}
		if len(cs) == 0 {
			continue
		}
		acc, avg := Mean(ok), Mean(cs)
		total += float64(len(cs)) / float64(len(conf)) * math.Abs(acc-avg)
		out = append(out, M{"lo": lo, "hi": hi, "n": len(cs), "confidence": basic.Round(avg, 4),
			"accuracy": basic.Round(acc, 4)})
	}
	return M{"ece": basic.Round(total, 4), "bins": out}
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
	rng := seeded.New(seed)
	vals := make([]float64, n)
	for k := range n {
		s := make([]Counts, len(perDoc))
		for i := range perDoc {
			s[i] = perDoc[rng.RandRange(0, len(perDoc))]
		}
		vals[k] = MicroF1(s)
	}
	sort.Float64s(vals)
	return []float64{basic.Round(vals[int(0.025*float64(n))], 4), basic.Round(vals[int(0.975*float64(n))-1], 4)}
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
	return basic.Round(Mean(js), 4)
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

// The clustering metrics of entity resolution: B-cubed, MUC, CEAF-e and their CoNLL mean. Mentions missing from
// the prediction count as singletons.

// single is the cluster of a mention the prediction does not place.
func single(m string) string {
	return "\x00single|" + m
}

// clusterOf is a mention's predicted cluster.
func clusterOf(pred map[string]string, m string) string {
	if c, ok := pred[m]; ok {
		return c
	}
	return single(m)
}

// clusters groups mentions by cluster, keeping the order clusters first appear in the mention order.
func clusters(mentions []string, of func(string) string) ([]string, map[string]map[string]bool) {
	var order []string
	out := map[string]map[string]bool{}
	for _, m := range mentions {
		c := of(m)
		if out[c] == nil {
			out[c] = map[string]bool{}
			order = append(order, c)
		}
		out[c][m] = true
	}
	return order, out
}

// BCubed is B-cubed precision, recall and F1 over the gold mentions, taken in the given order.
func BCubed(pred, gold map[string]string, order []string) M {
	_, gc := clusters(order, func(m string) string { return gold[m] })
	_, pc := clusters(order, func(m string) string { return clusterOf(pred, m) })
	var ps, rs []float64
	for _, m := range order {
		c := pc[clusterOf(pred, m)]
		g := gc[gold[m]]
		inter := 0
		for x := range c {
			if g[x] {
				inter++
			}
		}
		ps = append(ps, float64(inter)/float64(len(c)))
		rs = append(rs, float64(inter)/float64(len(g)))
	}
	p, r := 0.0, 0.0
	if len(ps) > 0 {
		p, r = Mean(ps), Mean(rs)
	}
	return M{"p": basic.Round(p, 4), "r": basic.Round(r, 4), "f1": basic.Round(HMean(p, r), 4)}
}

// mucSide is one direction of MUC.
func mucSide(order []string, key, resp func(string) string) float64 {
	names, cl := clusters(order, key)
	num, den := 0, 0
	for _, n := range names {
		ms := cl[n]
		parts := map[string]bool{}
		for m := range ms {
			parts[resp(m)] = true
		}
		num += len(ms) - len(parts)
		den += len(ms) - 1
	}
	if den == 0 {
		return 1
	}
	return float64(num) / float64(den)
}

// MUC is the link-based MUC score.
func MUC(pred, gold map[string]string, order []string) M {
	g := func(m string) string { return gold[m] }
	p := func(m string) string { return clusterOf(pred, m) }
	r, pr := mucSide(order, g, p), mucSide(order, p, g)
	return M{"p": basic.Round(pr, 4), "r": basic.Round(r, 4), "f1": basic.Round(HMean(pr, r), 4)}
}

// CEAFe is the entity-based CEAF with the Dice similarity, by an optimal assignment.
func CEAFe(pred, gold map[string]string, order []string) M {
	gn, gc := clusters(order, func(m string) string { return gold[m] })
	pn, pc := clusters(order, func(m string) string { return clusterOf(pred, m) })
	if len(pn) == 0 || len(gn) == 0 {
		return M{"p": 0.0, "r": 0.0, "f1": 0.0}
	}
	phi := make([][]float64, len(pn))
	neg := make([][]float64, len(pn))
	for i, a := range pn {
		phi[i], neg[i] = make([]float64, len(gn)), make([]float64, len(gn))
		for j, b := range gn {
			inter := 0
			for x := range pc[a] {
				if gc[b][x] {
					inter++
				}
			}
			phi[i][j] = 2 * float64(inter) / float64(len(pc[a])+len(gc[b]))
			neg[i][j] = -phi[i][j]
		}
	}
	score := 0.0
	for _, rc := range Assign(neg) {
		score += phi[rc[0]][rc[1]]
	}
	p, r := score/float64(len(pn)), score/float64(len(gn))
	return M{"p": basic.Round(p, 4), "r": basic.Round(r, 4), "f1": basic.Round(HMean(p, r), 4)}
}

// CoNLL is the three scores and their mean F1.
func CoNLL(pred, gold map[string]string, order []string) M {
	b, m, c := BCubed(pred, gold, order), MUC(pred, gold, order), CEAFe(pred, gold, order)
	return M{"b_cubed": b, "muc": m, "ceaf_e": c, "conll_f1": basic.Round((F1Of(b)+F1Of(m)+F1Of(c))/3, 4)}
}

// The linear sum assignment of scipy.optimize.linear_sum_assignment: the shortest augmenting path algorithm of scipy's
// rectangular_lsap.cpp, step for step, so that ties are always broken the same way.

// lsap holds the state of one solve over an nr x nc cost matrix with nr <= nc.
type lsap struct {
	nr, nc    int
	cost      []float64
	u, v      []float64
	spc       []float64
	path      []int
	col4row   []int
	row4col   []int
	sr, sc    []bool
	remaining []int
}

// Assign returns the minimum cost assignment of a rectangular matrix as (row, column) pairs, rows ascending.
func Assign(cost [][]float64) [][2]int {
	nr := len(cost)
	if nr == 0 || len(cost[0]) == 0 {
		return nil
	}
	nc := len(cost[0])
	transpose := nc < nr
	flat := make([]float64, 0, nr*nc)
	if transpose {
		for j := range nc {
			for i := range nr {
				flat = append(flat, cost[i][j])
			}
		}
		nr, nc = nc, nr
	} else {
		for _, row := range cost {
			flat = append(flat, row...)
		}
	}
	s := newLsap(nr, nc, flat)
	for cur := range nr {
		s.row(cur)
	}
	out := make([][2]int, nr)
	for i := range nr {
		out[i] = [2]int{i, s.col4row[i]}
		if transpose {
			out[i] = [2]int{s.col4row[i], i}
		}
	}
	if transpose {
		sortPairs(out)
	}
	return out
}

// sortPairs sorts pairs by row.
func sortPairs(p [][2]int) {
	for i := 1; i < len(p); i++ {
		for j := i; j > 0 && p[j][0] < p[j-1][0]; j-- {
			p[j], p[j-1] = p[j-1], p[j]
		}
	}
}

// newLsap allocates the state.
func newLsap(nr, nc int, cost []float64) *lsap {
	s := &lsap{nr: nr, nc: nc, cost: cost, u: make([]float64, nr), v: make([]float64, nc),
		spc: make([]float64, nc), path: make([]int, nc), col4row: make([]int, nr), row4col: make([]int, nc),
		sr: make([]bool, nr), sc: make([]bool, nc), remaining: make([]int, nc)}
	for j := range nc {
		s.path[j], s.row4col[j] = -1, -1
	}
	for i := range nr {
		s.col4row[i] = -1
	}
	return s
}

// row assigns one more row and updates the duals.
func (s *lsap) row(cur int) {
	sink, minVal := s.augment(cur)
	if sink < 0 {
		return
	}
	s.u[cur] += minVal
	for i := range s.nr {
		if s.sr[i] && i != cur {
			s.u[i] += minVal - s.spc[s.col4row[i]]
		}
	}
	for j := range s.nc {
		if s.sc[j] {
			s.v[j] -= minVal - s.spc[j]
		}
	}
	j := sink
	for {
		i := s.path[j]
		s.row4col[j] = i
		s.col4row[i], j = j, s.col4row[i]
		if i == cur {
			break
		}
	}
}

// augment finds the shortest augmenting path from row i and returns its sink and length.
func (s *lsap) augment(i int) (int, float64) {
	minVal := 0.0
	left := s.nc
	for it := range s.nc {
		s.remaining[it] = s.nc - it - 1
		s.sc[it], s.spc[it] = false, math.Inf(1)
	}
	for k := range s.nr {
		s.sr[k] = false
	}
	sink := -1
	for sink == -1 {
		index, lowest := -1, math.Inf(1)
		s.sr[i] = true
		for it := range left {
			j := s.remaining[it]
			r := minVal + s.cost[i*s.nc+j] - s.u[i] - s.v[j]
			if r < s.spc[j] {
				s.path[j], s.spc[j] = i, r
			}
			if s.spc[j] < lowest || (s.spc[j] == lowest && s.row4col[j] == -1) {
				lowest, index = s.spc[j], it
			}
		}
		minVal = lowest
		if math.IsInf(minVal, 1) {
			return -1, 0
		}
		j := s.remaining[index]
		if s.row4col[j] == -1 {
			sink = j
		} else {
			i = s.row4col[j]
		}
		s.sc[j] = true
		left--
		s.remaining[index] = s.remaining[left]
	}
	return sink, minVal
}
