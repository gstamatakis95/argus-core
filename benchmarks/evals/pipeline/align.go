// The explicit alignment of evals/align.py between a predicted and a gold artefact. Schema elements are matched
// one to one by a maximum-weight assignment over alpha x lexical + (1 - alpha) x Jaccard of their gold-linked
// extensions (the lexical term alone when both are empty). Relations may match backwards. Predicted entities
// are linked to gold ones by mention-span overlap, whatever their types.

package pipeline

import (
	"math"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Pair is an extension member: a gold entity (second empty) or a subject and an object or value.
type Pair = [2]string

// Element is a schema element with its extension.
type Element struct {
	ID, Label  string
	Aliases    []string
	Ext        map[Pair]bool
	Domain     string
	Range      string
	Parent     string
	Definition string
}

// Match is one aligned pair: the gold id, the similarity and whether the relation matched backwards.
type Match struct {
	Gold    string
	Sim     float64
	Inverse bool
}

// Alignment is the logged alignment.
type Alignment struct {
	Theta, Alpha float64
	Embedder     string
	Pairs        map[string]map[string]Match
	order        map[string][]string
}

// newAlignment makes an empty alignment.
func newAlignment(theta, alpha float64, embedder string) *Alignment {
	return &Alignment{Theta: theta, Alpha: alpha, Embedder: embedder, Pairs: map[string]map[string]Match{},
		order: map[string][]string{}}
}

// set records the matches of a kind in the order the matching produced them.
func (a *Alignment) set(kind string, m map[string]Match, order []string) {
	a.Pairs[kind], a.order[kind] = m, order
}

// GoldOf is the gold element a predicted one aligns to.
func (a *Alignment) GoldOf(kind, pred string) (string, bool) {
	m, ok := a.Pairs[kind][pred]
	return m.Gold, ok
}

// PredOf is the first predicted element aligned to a gold one.
func (a *Alignment) PredOf(kind, gold string) (string, bool) {
	for _, p := range a.order[kind] {
		if a.Pairs[kind][p].Gold == gold {
			return p, true
		}
	}
	return "", false
}

// Inverse tells whether a predicted relation matched backwards.
func (a *Alignment) Inverse(pred string) bool {
	return a.Pairs["relation"][pred].Inverse
}

// JSON is the alignment as the results file holds it.
func (a *Alignment) JSON() map[string]any {
	pairs := map[string]any{}
	for k, v := range a.Pairs {
		m := map[string]any{}
		for p, x := range v {
			m[p] = map[string]any{"gold": x.Gold, "sim": basic.Round(x.Sim, 4), "inverse": x.Inverse}
		}
		pairs[k] = m
	}
	return map[string]any{"theta": a.Theta, "alpha": a.Alpha, "embedder": a.Embedder, "pairs": pairs}
}

// embedCache embeds each label once.
type embedCache struct {
	e *textutil.LabelEmbedder
	m map[string][]float32
}

// newEmbedCache wraps the hashing embedder.
func newEmbedCache() *embedCache {
	return &embedCache{e: textutil.NewLabelEmbedder(1024), m: map[string][]float32{}}
}

// embed is the cached embedding.
func (c *embedCache) embed(s string) []float32 {
	if v, ok := c.m[s]; ok {
		return v
	}
	v := c.e.Embed(s)
	c.m[s] = v
	return v
}

// lexical is the best cosine between any label or alias of the two.
func lexical(a, b *Element, emb *embedCache) float64 {
	best := math.Inf(-1)
	for _, x := range append([]string{a.Label}, a.Aliases...) {
		for _, y := range append([]string{b.Label}, b.Aliases...) {
			s := math.Max(0, textutil.Cosine(emb.embed(strings.TrimLeft(x, "~")), emb.embed(strings.TrimLeft(y, "~"))))
			best = math.Max(best, s)
		}
	}
	return best
}

// similarity scores a pair, trying the inverse orientation when allowed.
func similarity(a, b *Element, emb *embedCache, alpha float64, allowInverse bool) (float64, bool) {
	lex := lexical(a, b, emb)
	if len(a.Ext) == 0 && len(b.Ext) == 0 {
		return lex, false
	}
	best := alpha*lex + (1-alpha)*textutil.Jaccard(a.Ext, b.Ext)
	if allowInverse {
		rev := map[Pair]bool{}
		for p := range a.Ext {
			rev[Pair{p[1], p[0]}] = true
		}
		if r := alpha*lex + (1-alpha)*textutil.Jaccard(rev, b.Ext); r > best {
			return r, true
		}
	}
	return best, false
}

// match aligns predicted to gold elements one to one, keeping pairs at or above theta.
func match(pred, gold []*Element, emb *embedCache, theta, alpha float64, allowInverse bool) (map[string]Match,
	[]string) {
	out := map[string]Match{}
	if len(pred) == 0 || len(gold) == 0 {
		return out, nil
	}
	sims := make([][]float64, len(pred))
	inv := make([][]bool, len(pred))
	cost := make([][]float64, len(pred))
	for i, a := range pred {
		sims[i], inv[i], cost[i] = make([]float64, len(gold)), make([]bool, len(gold)), make([]float64, len(gold))
		for j, b := range gold {
			sims[i][j], inv[i][j] = similarity(a, b, emb, alpha, allowInverse)
			if sims[i][j] >= theta {
				cost[i][j] = -sims[i][j]
			}
		}
	}
	var order []string
	for _, rc := range metrics.Assign(cost) {
		i, j := rc[0], rc[1]
		if sims[i][j] >= theta {
			out[pred[i].ID] = Match{Gold: gold[j].ID, Sim: sims[i][j], Inverse: inv[i][j]}
			order = append(order, pred[i].ID)
		}
	}
	return out, order
}

// strictMatch matches by equal normalised preferred labels.
func strictMatch(pred, gold []*Element) map[string]string {
	by := map[string]string{}
	for _, g := range gold {
		by[textutil.NormLabel(g.Label)] = g.ID
	}
	out := map[string]string{}
	used := map[string]bool{}
	for _, p := range pred {
		if g, ok := by[textutil.NormLabel(p.Label)]; ok && !used[g] {
			out[p.ID], used[g] = g, true
		}
	}
	return out
}

// Mention is a predicted or gold mention.
type Mention struct {
	Doc        string
	Start, End int
	Entity     string
	Class      string
	Kind       string
}

// MentionPair is a predicted mention matched to a gold one.
type MentionPair struct {
	P, G    *Mention
	Overlap float64
}

// linkEntities links predicted to gold entities by mention-span overlap (at least half), type-blind, by
// majority vote. Entities never seen as a stored mention fall back to exact name equality.
func linkEntities(pred, gold []*Mention, predNames map[string]string, goldNames []Pair, predOrder []string) (
	map[string]string, []MentionPair) {
	byDoc := map[string][]*Mention{}
	for _, g := range gold {
		byDoc[g.Doc] = append(byDoc[g.Doc], g)
	}
	votes := map[string]*counter{}
	var vorder []string
	var pairs []MentionPair
	for _, p := range pred {
		var best *Mention
		bestOv := 0.0
		for _, g := range byDoc[p.Doc] {
			inter := min(p.End, g.End) - max(p.Start, g.Start)
			if inter <= 0 {
				continue
			}
			if ov := float64(inter) / float64(max(p.End-p.Start, g.End-g.Start)); ov > bestOv {
				best, bestOv = g, ov
			}
		}
		if best != nil && bestOv >= 0.5 {
			if votes[p.Entity] == nil {
				votes[p.Entity] = &counter{n: map[string]int{}}
				vorder = append(vorder, p.Entity)
			}
			votes[p.Entity].add(best.Entity)
			pairs = append(pairs, MentionPair{p, best, bestOv})
		}
	}
	link := map[string]string{}
	for _, pe := range vorder {
		link[pe] = votes[pe].top()
	}
	byName := map[string]string{}
	for _, g := range goldNames {
		byName[textutil.EntityKey(g[1])] = g[0]
	}
	for _, pe := range predOrder {
		if _, ok := link[pe]; !ok {
			if g, ok := byName[textutil.EntityKey(predNames[pe])]; ok {
				link[pe] = g
			}
		}
	}
	return link, pairs
}

// counter is a Counter that keeps first-seen order for ties (most_common).
type counter struct {
	n     map[string]int
	order []string
}

// add counts one.
func (c *counter) add(k string) {
	if _, ok := c.n[k]; !ok {
		c.order = append(c.order, k)
	}
	c.n[k]++
}

// top is the most common key, the first seen among ties.
func (c *counter) top() string {
	best, bn := "", -1
	for _, k := range c.order {
		if c.n[k] > bn {
			best, bn = k, c.n[k]
		}
	}
	return best
}
