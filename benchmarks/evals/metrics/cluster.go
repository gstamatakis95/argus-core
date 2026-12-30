// The clustering metrics of entity resolution: B-cubed, MUC, CEAF-e and their CoNLL mean. Mentions missing from
// the prediction count as singletons.

package metrics

import "github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"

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
