// The review order of active.py (acquisition): each unchecked fact is scored by the chance it is wrong times what
// hangs on it, by how much one verdict on it would teach the model about the other unchecked facts (the expected
// reduction of their predictive variance) and by trouble already known. The first page is picked greedily, each
// pick treated as answered, so a page is not fifteen copies of one question. Every n-th place is a spot check
// drawn at random, so the queue also learns how right the rest is.

package review

import (
	"math"
	"sort"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
)

// Weights mix the three parts of the review score (they sum to one) and shape them.
type Weights struct {
	Fix         float64 `json:"fix"`
	Learn       float64 `json:"learn"`
	Risk        float64 `json:"risk"`
	ImpactFloor float64 `json:"impact_floor"`
	LearnScale  float64 `json:"learn_scale"`
	SpotEvery   int     `json:"spot_every"`
}

// DefaultWeights are active.Weights().
func DefaultWeights() Weights {
	return Weights{Fix: 0.70, Learn: 0.20, Risk: 0.10, ImpactFloor: 0.5, LearnScale: 3.0, SpotEvery: 5}
}

// Scored is one fact in the review order.
type Scored struct {
	ID      string             `json:"id"`
	Rank    int                `json:"rank"`
	Score   int                `json:"score"`
	P       float64            `json:"p"`
	SD      float64            `json:"sd"`
	Teaches int                `json:"teaches"`
	Spot    bool               `json:"spot"`
	Parts   map[string]float64 `json:"parts"`
}

// covariances is the matrix of logit covariances between every pair of facts under a weight covariance.
func covariances(x []sparse, cov [][]float64) [][]float64 {
	n := len(x)
	c := make([][]float64, n)
	for j := range c {
		c[j] = make([]float64, n)
	}
	for i, xi := range x {
		g := xi.times(cov)
		for j, xj := range x {
			c[j][i] = xj.dot(g)
		}
	}
	return c
}

// learnOf is what one verdict on each fact would teach: the logit variance it removes from the facts still
// unchecked, scaled to 0..1.
func learnOf(c [][]float64, alive []bool, noise []float64, scale float64) []float64 {
	out := make([]float64, len(c))
	for i := range c {
		s := 0.0
		for k := range c {
			if alive[k] {
				s += c[k][i] * c[k][i]
			}
		}
		v := c[i][i]
		gain := math.Max(0, s-v*v) / (v + noise[i])
		out[i] = 1 - math.Exp(-gain/scale)
	}
	return out
}

// Acquisition orders unchecked facts for review, best first. greedy is how many places are picked one by one.
func Acquisition(model *Learner, rows []FactRow, w Weights, greedy int) []Scored {
	n := len(rows)
	if n == 0 {
		return nil
	}
	x := model.design(rows)
	p, _, _ := model.predictX(x)
	noise, fix, risk := make([]float64, n), make([]float64, n), make([]float64, n)
	for i, r := range rows {
		noise[i] = 1 / math.Max(p[i]*(1-p[i]), 1e-4)
		fix[i] = (1 - p[i]) * (w.ImpactFloor + (1-w.ImpactFloor)*r.Impact)
		risk[i] = math.Max(0, math.Min(1, r.Risk))
	}
	c := covariances(x, model.Cov)
	v := make([]float64, n)
	for i := range v {
		v[i] = c[i][i]
	}
	alive := make([]bool, n)
	for i := range alive {
		alive[i] = true
	}
	learn := learnOf(c, alive, noise, w.LearnScale)
	teaches := teachCounts(c, v, noise)
	g := greedyPicks{w: w, fix: fix, risk: risk, noise: noise, alive: alive, c: c,
		cur: append([]float64(nil), learn...)}
	g.shown = make([]float64, n)
	for i := range g.shown {
		g.shown[i] = w.Fix*fix[i] + w.Learn*learn[i] + w.Risk*risk[i]
	}
	g.run(rows, greedy)
	out := make([]Scored, 0, n)
	for rank, i := range g.final() {
		out = append(out, Scored{ID: rows[i].ID, Rank: rank, Score: int(math.RoundToEven(100 * g.shown[i])), P: p[i],
			SD: math.Sqrt(math.Max(0, v[i])), Teaches: teaches[i], Spot: g.spots[i],
			Parts: map[string]float64{"fix": basic.Round(fix[i], 3), "learn": basic.Round(learn[i], 3),
				"risk": basic.Round(risk[i], 3), "wrong": basic.Round(1-p[i], 3),
				"impact": basic.Round(rows[i].Impact, 3)}})
	}
	return out
}

// teachCounts is how many other unchecked facts one verdict on each is expected to move visibly (0.25 on the
// logit).
func teachCounts(c [][]float64, v, noise []float64) []int {
	out := make([]int, len(c))
	k := math.Sqrt(2 / math.Pi)
	for i := range c {
		d := math.Sqrt(v[i] + noise[i])
		for j := range c {
			if j != i && math.Abs(c[j][i])/d*k >= 0.25 {
				out[i]++
			}
		}
	}
	return out
}

// greedyPicks is the state of the greedy first page.
type greedyPicks struct {
	w                Weights
	fix, risk, noise []float64
	alive            []bool
	c                [][]float64
	cur, shown       []float64
	order            []int
	spots            map[int]bool
}

// scores is the current score of every fact, -1 for those already picked.
func (g *greedyPicks) scores() []float64 {
	s := make([]float64, len(g.fix))
	for i := range s {
		s[i] = g.w.Fix*g.fix[i] + g.w.Learn*g.cur[i] + g.w.Risk*g.risk[i]
		if !g.alive[i] {
			s[i] = -1
		}
	}
	return s
}

// run picks the first places one by one, each treated as answered before the next.
func (g *greedyPicks) run(rows []FactRow, greedy int) {
	n := len(rows)
	pos := make(map[string]int, n)
	ids := make([]string, n)
	for i, r := range rows {
		pos[r.ID], ids[i] = i, r.ID
	}
	var draw []int
	for _, id := range Lottery(ids) {
		draw = append(draw, pos[id])
	}
	g.spots = map[int]bool{}
	for step := range min(greedy, n) {
		s := g.scores()
		i := argmax(s)
		if g.w.SpotEvery > 0 && step%g.w.SpotEvery == g.w.SpotEvery-1 {
			for _, j := range draw {
				if g.alive[j] {
					i = j
					break
				}
			}
			g.spots[i] = true
			if len(g.order) > 0 {
				s[i] = g.shown[g.order[len(g.order)-1]]
			}
		}
		g.order = append(g.order, i)
		g.shown[i] = s[i]
		g.alive[i] = false
		if !anyTrue(g.alive) {
			break
		}
		g.answered(i)
	}
}

// answered updates the logit covariances as if fact i had been answered, and what each verdict would teach.
func (g *greedyPicks) answered(i int) {
	col := make([]float64, len(g.c))
	for j := range g.c {
		col[j] = g.c[j][i]
	}
	den := col[i] + g.noise[i]
	for a := range g.c {
		for b := range g.c {
			g.c[a][b] -= col[a] * col[b] / den
		}
	}
	g.cur = learnOf(g.c, g.alive, g.noise, g.w.LearnScale)
}

// final is the whole order: the greedy picks, then the rest by their score once those were answered.
func (g *greedyPicks) final() []int {
	s := g.scores()
	var rest []int
	for i := range g.shown {
		if g.alive[i] {
			g.shown[i] = s[i]
			rest = append(rest, i)
		}
	}
	sort.SliceStable(rest, func(a, b int) bool { return g.shown[rest[a]] > g.shown[rest[b]] })
	return append(append([]int(nil), g.order...), rest...)
}

// argmax is the index of the first largest value.
func argmax(s []float64) int {
	best := 0
	for i, v := range s {
		if v > s[best] {
			best = i
		}
	}
	return best
}

// anyTrue tells whether any value is true.
func anyTrue(xs []bool) bool {
	for _, x := range xs {
		if x {
			return true
		}
	}
	return false
}
