// The review order of active.py (acquisition): each unchecked fact is scored by the chance it is wrong times what
// hangs on it, by how much one verdict on it would teach the model about the other unchecked facts (the expected
// reduction of their predictive variance) and by trouble already known. The first page is picked greedily, each
// pick treated as answered, so a page is not fifteen copies of one question. Every n-th place is a spot check
// drawn at random, so the queue also learns how right the rest is.

package review

import (
	"math"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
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

// mostTaught is how many places of the order say how many facts a verdict there would teach about.
const mostTaught = 500

// lessons are what verdicts would teach, kept over the weights of the model and not over pairs of facts, so that its
// cost grows with the number of facts and not with its square. cov is the covariance of the weights, open the sum of
// the outer products of the unchecked facts, and gain is cov times open times cov.
type lessons struct {
	x     []sparse
	noise []float64
	cov   [][]float64
	open  [][]float64
	gain  [][]float64
	scale float64
}

// newLessons starts with every fact unchecked. It fills in gain only for pairs of weights that some fact has both of,
// since nothing else is ever read.
func newLessons(x []sparse, cov [][]float64, noise []float64, scale float64) *lessons {
	d := len(cov)
	t := &lessons{x: x, noise: noise, cov: zeros(d), open: zeros(d), gain: zeros(d), scale: scale}
	paired := make([][]bool, d)
	for a := range cov {
		copy(t.cov[a], cov[a])
		paired[a] = make([]bool, d)
	}
	for _, row := range x {
		for i, a := range row.idx {
			for j, b := range row.idx {
				t.open[a][b] += row.val[i] * row.val[j]
				paired[a][b] = true
			}
		}
	}
	half := times(cov, t.open)
	for a := range d {
		for b := range d {
			if paired[a][b] {
				t.gain[a][b] = dotAll(cov[a], half[b])
			}
		}
	}
	return t
}

// learn is what one verdict on a fact would teach: the logit variance it removes from the other unchecked facts,
// scaled to 0..1.
func (t *lessons) learn(i int) float64 {
	x := t.x[i]
	v := x.quad(t.cov, x)
	gain := math.Max(0, x.quad(t.gain, x)-v*v) / (v + t.noise[i])
	return 1 - math.Exp(-gain/t.scale)
}

// learnAll is learn for every fact.
func (t *lessons) learnAll() []float64 {
	out := make([]float64, len(t.x))
	for i := range out {
		out[i] = t.learn(i)
	}
	return out
}

// answered changes the matrices as if a fact had been answered: it is no longer unchecked, and the covariance of the
// weights shrinks along it. gain follows by the same steps, without multiplying matrices again.
func (t *lessons) answered(i int) {
	x := t.x[i]
	along := x.times(t.cov)
	den := x.dot(along) + t.noise[i]
	for a, ja := range x.idx {
		for b, jb := range x.idx {
			t.open[ja][jb] -= x.val[a] * x.val[b]
		}
	}
	left := make([]float64, len(along))
	for a := range left {
		left[a] = dotAll(t.open[a], along)
	}
	back := make([]float64, len(along))
	for a := range back {
		back[a] = dotAll(t.cov[a], left)
	}
	both := dotAll(along, left)/(den*den) - 1
	for a := range along {
		for b := range along {
			t.gain[a][b] += both*along[a]*along[b] - (along[a]*back[b]+back[a]*along[b])/den
			t.cov[a][b] -= along[a] * along[b] / den
		}
	}
}

// teachCount is how many other unchecked facts one verdict on a fact is expected to move visibly (0.25 on the logit).
func teachCount(x []sparse, cov [][]float64, i int, noise float64) int {
	along := x[i].times(cov)
	least := 0.25 * math.Sqrt(math.Pi/2) * math.Sqrt(x[i].dot(along)+noise)
	n := 0
	for j := range x {
		if j != i && math.Abs(x[j].dot(along)) >= least {
			n++
		}
	}
	return n
}

// acquisition orders unchecked facts for review, best first. greedy is how many places are picked one by one.
func acquisition(model *Learner, rows []FactRow, w Weights, greedy int) []Scored {
	n := len(rows)
	if n == 0 {
		return nil
	}
	x := model.design(rows)
	p, _, v := model.predictX(x)
	noise, fix, risk := make([]float64, n), make([]float64, n), make([]float64, n)
	for i, r := range rows {
		noise[i] = 1 / math.Max(p[i]*(1-p[i]), 1e-4)
		fix[i] = (1 - p[i]) * (w.ImpactFloor + (1-w.ImpactFloor)*r.Impact)
		risk[i] = math.Max(0, math.Min(1, r.Risk))
	}
	alive := make([]bool, n)
	for i := range alive {
		alive[i] = true
	}
	teach := newLessons(x, model.Cov, noise, w.LearnScale)
	learn := teach.learnAll()
	g := greedyPicks{w: w, fix: fix, risk: risk, alive: alive, teach: teach, cur: learn}
	g.shown = make([]float64, n)
	for i := range g.shown {
		g.shown[i] = w.Fix*fix[i] + w.Learn*learn[i] + w.Risk*risk[i]
	}
	g.run(rows, greedy)
	out := make([]Scored, 0, n)
	for rank, i := range g.final() {
		teaches := 0
		if rank < mostTaught {
			teaches = teachCount(x, model.Cov, i, noise[i])
		}
		out = append(out, Scored{ID: rows[i].ID, Rank: rank, Score: int(math.RoundToEven(100 * g.shown[i])), P: p[i],
			SD: math.Sqrt(math.Max(0, v[i])), Teaches: teaches, Spot: g.spots[i],
			Parts: map[string]float64{"fix": basic.Round(fix[i], 3), "learn": basic.Round(learn[i], 3),
				"risk": basic.Round(risk[i], 3), "wrong": basic.Round(1-p[i], 3),
				"impact": basic.Round(rows[i].Impact, 3)}})
	}
	return out
}

// greedyPicks is the state of the greedy first page.
type greedyPicks struct {
	w          Weights
	fix, risk  []float64
	alive      []bool
	teach      *lessons
	cur, shown []float64
	order      []int
	spots      map[int]bool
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
	for _, id := range lottery(ids) {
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
		g.teach.answered(i)
		g.cur = g.teach.learnAll()
	}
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
