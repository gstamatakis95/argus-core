// Themes: groups of entities that are closely linked by facts, in levels from a few broad ones to many fine ones. They
// follow the communities of GraphRAG (arXiv 2404.16130): the Leiden method finds groups with many links inside and few
// outside, and runs again inside each group until nothing splits. Themes follow from the facts. The first read after a
// change makes them again in memory, and what comes out is kept in the database, so there is no index to keep up.

package knowledge

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Themes are the groups of linked entities.
var Themes = &store.Table{Name: "themes", IDPrefix: "thm", Unversioned: true, Index: []string{"level", "parent_id"},
	Columns: store.Cols("id", store.Text, "parent_id", store.Text, "level", store.Integer, "finest", store.Boolean,
		"size", store.Integer, "links", store.Integer, "documents", store.Integer, "rating", store.Real,
		"hubs", store.JSON)}

// ThemeMembers say which theme each entity is in, by the id of the entity: the finest one, and so all those above it.
var ThemeMembers = &store.Table{Name: "theme_members", Unversioned: true, Index: []string{"theme_id"},
	Columns: store.Cols("id", store.Text, "theme_id", store.Text, "strength", store.Real)}

// themeRuns says when and from what the themes were made, in one row.
var themeRuns = &store.Table{Name: "theme_runs", Unversioned: true, Columns: store.Cols("id", store.Text,
	"mark", store.Text, "spec", store.Text, "took_ms", store.Integer, "entities", store.Integer,
	"made_at", store.Stamp)}

// themeReports are the reports that a model wrote, by the id of the theme.
var themeReports = &store.Table{Name: "theme_reports", Unversioned: true, Columns: store.Cols("id", store.Text,
	"title", store.Text, "summary", store.Text, "rating", store.Real, "why", store.Text, "findings", store.JSON,
	"read", store.JSON, "basis", store.Text, "model", store.Text, "made_at", store.Stamp)}

// Links are weighted links between things that are numbered from 0. A link stands once, in either direction.
type Links struct {
	Nodes  int
	A, B   []int32
	Weight []float64
}

// Communities finds groups in a graph.
type Communities interface {
	// Levels puts each node into groups, from the broadest level to the finest. was are the groups that it had before,
	// -1 for none, which the result stays close to. A group of one level lies inside one group of the level above. A
	// node whose group does not split has the number -1 in the finer levels.
	Levels(g Links, was [][]int32) [][]int32
}

// communities are the algorithms that find themes.
var communities = algo.NewStage[struct{}, Communities]("themes", "leiden")

// leiden is the Leiden method with its parameters: groups of more than Largest are split again, Resolution above 1
// makes smaller groups, and Depth is the most levels.
type leiden struct {
	Largest    int     `json:"largest"`
	Resolution float64 `json:"resolution"`
	Depth      int     `json:"depth"`
}

// Check refuses values it cannot work with.
func (l leiden) Check() error {
	if l.Largest < 2 || l.Resolution <= 0 || l.Depth < 1 || l.Depth > 12 {
		return fmt.Errorf("largest has to be 2 or more, resolution above 0, and depth from 1 to 12")
	}
	return nil
}

// init registers the algorithms that find themes.
func init() {
	algo.Register(communities, "leiden", "Finds groups of entities with many links inside and few outside, and splits "+
		"each again until nothing splits or it is small. Calls no model.",
		leiden{Largest: 10, Resolution: 1, Depth: 6},
		func(_ struct{}, p leiden) (Communities, error) { return p, nil })
}

// Levels splits the whole graph, and then each group that is too large.
func (l leiden) Levels(g Links, was [][]int32) [][]int32 {
	all := make([]int32, g.Nodes)
	for i := range all {
		all[i] = int32(i)
	}
	var out [][]int32
	parts := [][]int32{all}
	for depth := 0; depth < l.Depth && len(parts) > 0; depth++ {
		level := make([]int32, g.Nodes)
		for i := range level {
			level[i] = -1
		}
		var before []int32
		if depth < len(was) {
			before = was[depth]
		}
		next, number := [][]int32{}, int32(0)
		for _, part := range l.cut(g, parts, before, depth == 0) {
			for _, v := range part {
				level[v] = number
			}
			number++
			if len(part) > l.Largest {
				next = append(next, part)
			}
		}
		if number == 0 {
			break
		}
		out, parts = append(out, level), next
	}
	return out
}

// cut splits each part by the links inside it. A part that stays whole is left out, but for the whole graph.
func (l leiden) cut(g Links, parts [][]int32, was []int32, whole bool) [][]int32 {
	in, at := make([]int32, g.Nodes), make([]int32, g.Nodes)
	for i := range in {
		in[i] = -1
	}
	for p, part := range parts {
		for i, v := range part {
			in[v], at[v] = int32(p), int32(i)
		}
	}
	links := make([]Links, len(parts))
	for i := range g.A {
		p := in[g.A[i]]
		if p < 0 || p != in[g.B[i]] {
			continue
		}
		links[p].A = append(links[p].A, at[g.A[i]])
		links[p].B = append(links[p].B, at[g.B[i]])
		links[p].Weight = append(links[p].Weight, g.Weight[i])
	}
	var out [][]int32
	for p, part := range parts {
		links[p].Nodes = len(part)
		of := newNet(links[p]).regroup(l.Resolution, startOf(part, was), was != nil)
		groups := make([][]int32, tidy(of))
		if len(groups) == 1 && !whole {
			continue
		}
		for i, v := range part {
			groups[of[i]] = append(groups[of[i]], v)
		}
		out = append(out, groups...)
	}
	return out
}

// startOf numbers the earlier groups of the nodes of one part. A node without one starts alone.
func startOf(part, was []int32) []int32 {
	out := make([]int32, len(part))
	if was == nil {
		for i := range out {
			out[i] = int32(i)
		}
		return out
	}
	first := map[int32]int32{}
	for i, v := range part {
		out[i] = int32(i)
		if was[v] < 0 {
			continue
		}
		if f, ok := first[was[v]]; ok {
			out[i] = f
		} else {
			first[was[v]] = int32(i)
		}
	}
	return out
}

// net is a graph as the Leiden method walks it: the links of node v are to[off[v]:off[v+1]]. self is the weight inside
// a node that stands for several, deg the weight of all of its links, and total that of all nodes.
type net struct {
	off    []int32
	to     []int32
	weight []float64
	self   []float64
	deg    []float64
	total  float64
}

// size is how many nodes a net has.
func (n *net) size() int { return len(n.deg) }

// newNet lays out links both ways.
func newNet(g Links) *net {
	n := &net{off: make([]int32, g.Nodes+1), self: make([]float64, g.Nodes), deg: make([]float64, g.Nodes)}
	for i := range g.A {
		if g.A[i] != g.B[i] {
			n.off[g.A[i]+1]++
			n.off[g.B[i]+1]++
		}
	}
	for v := range g.Nodes {
		n.off[v+1] += n.off[v]
	}
	n.to, n.weight = make([]int32, n.off[g.Nodes]), make([]float64, n.off[g.Nodes])
	at := slices.Clone(n.off[:g.Nodes])
	for i := range g.A {
		a, b, w := g.A[i], g.B[i], g.Weight[i]
		n.total += 2 * w
		n.deg[a] += w
		n.deg[b] += w
		if a == b {
			n.self[a] += 2 * w
			continue
		}
		n.to[at[a]], n.weight[at[a]] = b, w
		n.to[at[b]], n.weight[at[b]] = a, w
		at[a]++
		at[b]++
	}
	return n
}

// split finds the groups of a net, beginning with the ones given: it moves nodes to where they have the most links,
// cuts each group into well linked parts, makes every part a node, and goes on with those until nothing changes.
func (n *net) split(resolution float64, of []int32) []int32 {
	out := make([]int32, n.size())
	for i := range out {
		out[i] = int32(i)
	}
	for cur := n; ; {
		m := newMover(cur, of, resolution)
		m.move()
		parts := m.refine()
		k := tidy(parts)
		groups := make([]int32, k)
		for v, p := range parts {
			groups[p] = of[v]
		}
		tidy(groups)
		if k == cur.size() {
			for i := range out {
				out[i] = groups[parts[out[i]]]
			}
			return out
		}
		for i := range out {
			out[i] = parts[out[i]]
		}
		cur, of = cur.shrink(parts, k), groups
	}
}

// worthIt is how much better new groups have to be than the earlier ones with the new things added, on a scale where 0
// is no better than chance and 1 the most there is. Without it, every look would shuffle groups that are as good either
// way.
const worthIt = 0.01

// regroup finds the groups of a net, and stays with the earlier ones as long as they are about as good.
func (n *net) regroup(resolution float64, of []int32, earlier bool) []int32 {
	if !earlier {
		return n.split(resolution, of)
	}
	kept := n.settle(resolution, of)
	found := n.split(resolution, slices.Clone(kept))
	if n.quality(resolution, found)-n.quality(resolution, kept) > worthIt {
		return found
	}
	return kept
}

// settle takes earlier groups over: a group that fell apart becomes several, and what is alone goes where it has the
// most links.
func (n *net) settle(resolution float64, of []int32) []int32 {
	out, groups := slices.Repeat([]int32{-1}, n.size()), int32(0)
	for v := range int32(n.size()) {
		if out[v] >= 0 {
			continue
		}
		out[v] = groups
		for next := []int32{v}; len(next) > 0; {
			at := next[len(next)-1]
			next = next[:len(next)-1]
			for _, u := range n.to[n.off[at]:n.off[at+1]] {
				if out[u] < 0 && of[u] == of[v] {
					out[u], next = groups, append(next, u)
				}
			}
		}
		groups++
	}
	m := newMover(n, out, resolution)
	for v := range int32(n.size()) {
		if m.sizeOf[out[v]] == 1 {
			m.place(v)
		}
	}
	return out
}

// quality is the modularity of some groups: how much more of the links lie inside them than would by chance.
func (n *net) quality(resolution float64, of []int32) float64 {
	if n.total == 0 {
		return 0
	}
	inside, deg := make([]float64, n.size()), make([]float64, n.size())
	for v := range int32(n.size()) {
		deg[of[v]] += n.deg[v]
		inside[of[v]] += n.self[v]
		for e := n.off[v]; e < n.off[v+1]; e++ {
			if of[n.to[e]] == of[v] {
				inside[of[v]] += n.weight[e]
			}
		}
	}
	sum := 0.0
	for g := range deg {
		sum += inside[g]/n.total - resolution*(deg[g]/n.total)*(deg[g]/n.total)
	}
	return sum
}

// tidy numbers groups anew from 0 in the order they turn up, and returns how many there are.
func tidy(of []int32) int {
	now := map[int32]int32{}
	for i, x := range of {
		y, ok := now[x]
		if !ok {
			y = int32(len(now))
			now[x] = y
		}
		of[i] = y
	}
	return len(now)
}

// mover holds what moving nodes between groups needs: the group of each node, the weight and the size of each group,
// and for one node at a time its links to each group near it.
type mover struct {
	*net
	of         []int32
	weightOf   []float64
	sizeOf     []int32
	free       []int32
	resolution float64
	near       []float64
	seen       []int32
}

// newMover counts the groups as they stand.
func newMover(n *net, of []int32, resolution float64) *mover {
	m := &mover{net: n, of: of, weightOf: make([]float64, n.size()), sizeOf: make([]int32, n.size()),
		resolution: resolution, near: make([]float64, n.size())}
	for v, g := range of {
		m.weightOf[g] += n.deg[v]
		m.sizeOf[g]++
	}
	for g, k := range m.sizeOf {
		if k == 0 {
			m.free = append(m.free, int32(g))
		}
	}
	return m
}

// chance is the link weight that a node would have to a group of some weight if links fell by chance.
func (m *mover) chance(deg, group float64) float64 {
	if m.total == 0 {
		return 0
	}
	return m.resolution * deg * group / m.total
}

// look adds up the links of a node by the group at their other end.
func (m *mover) look(v int32, group []int32, inside bool) {
	for e := m.off[v]; e < m.off[v+1]; e++ {
		u := m.to[e]
		if inside && m.of[u] != m.of[v] {
			continue
		}
		if m.near[group[u]] == 0 {
			m.seen = append(m.seen, group[u])
		}
		m.near[group[u]] += m.weight[e]
	}
}

// forget clears what look found.
func (m *mover) forget() {
	for _, g := range m.seen {
		m.near[g] = 0
	}
	m.seen = m.seen[:0]
}

// enough is the smallest gain that counts, so that rounding moves nothing.
const enough = 1e-12

// move puts every node where it has the most links, and looks again at the neighbours of a node that moved.
func (m *mover) move() {
	queue, waits := make([]int32, m.size()), make([]bool, m.size())
	for i := range queue {
		queue[i], waits[i] = int32(i), true
	}
	for h := 0; h < len(queue); h++ {
		v := queue[h]
		waits[v] = false
		if m.place(v) {
			for e := m.off[v]; e < m.off[v+1]; e++ {
				if u := m.to[e]; m.of[u] != m.of[v] && !waits[u] {
					waits[u] = true
					queue = append(queue, u)
				}
			}
		}
	}
}

// place moves one node to its best group, which may be one of its own, and tells whether it moved.
func (m *mover) place(v int32) bool {
	was := m.of[v]
	m.look(v, m.of, false)
	m.weightOf[was] -= m.deg[v]
	m.sizeOf[was]--
	best, gain := was, m.near[was]-m.chance(m.deg[v], m.weightOf[was])
	for _, g := range m.seen {
		if d := m.near[g] - m.chance(m.deg[v], m.weightOf[g]); d > gain+enough {
			best, gain = g, d
		}
	}
	if gain < -enough && len(m.free) > 0 {
		best = m.free[len(m.free)-1]
		m.free = m.free[:len(m.free)-1]
	}
	m.forget()
	if m.sizeOf[was] == 0 && best != was {
		m.free = append(m.free, was)
	}
	m.of[v] = best
	m.weightOf[best] += m.deg[v]
	m.sizeOf[best]++
	return best != was
}

// refine cuts every group into parts that are well linked inside, by joining single nodes of a group to each other.
func (m *mover) refine() []int32 {
	n := m.size()
	part, alone := make([]int32, n), make([]bool, n)
	weight, outward := slices.Clone(m.deg), make([]float64, n)
	for v := range part {
		part[v], alone[v] = int32(v), true
		for e := m.off[v]; e < m.off[v+1]; e++ {
			if m.of[m.to[e]] == m.of[v] {
				outward[v] += m.weight[e]
			}
		}
	}
	for v := range int32(n) {
		rest := m.weightOf[m.of[v]]
		if !alone[v] || outward[v] < m.chance(m.deg[v], rest-m.deg[v]) {
			continue
		}
		m.look(v, part, true)
		best, gain := part[v], 0.0
		for _, p := range m.seen {
			if p == part[v] || outward[p] < m.chance(weight[p], rest-weight[p]) {
				continue
			}
			if d := m.near[p] - m.chance(m.deg[v], weight[p]); d > gain+enough {
				best, gain = p, d
			}
		}
		if best != part[v] {
			outward[best] += outward[v] - 2*m.near[best]
			weight[best] += m.deg[v]
			part[v], alone[best], alone[v] = best, false, false
		}
		m.forget()
	}
	return part
}

// shrink makes a net whose nodes are the parts of this one.
func (n *net) shrink(part []int32, parts int) *net {
	g := Links{Nodes: parts}
	add := func(a, b int32, w float64) {
		g.A, g.B, g.Weight = append(g.A, a), append(g.B, b), append(g.Weight, w)
	}
	type pair struct {
		key    uint64
		weight float64
	}
	pairs := make([]pair, 0, len(n.to)/2)
	for v := range int32(n.size()) {
		if n.self[v] > 0 {
			add(part[v], part[v], n.self[v]/2)
		}
		for e := n.off[v]; e < n.off[v+1]; e++ {
			if u := n.to[e]; u > v {
				a, b := min(part[v], part[u]), max(part[v], part[u])
				pairs = append(pairs, pair{uint64(a)<<32 | uint64(b), n.weight[e]})
			}
		}
	}
	slices.SortFunc(pairs, func(a, b pair) int { return cmp.Compare(a.key, b.key) })
	for i := 0; i < len(pairs); {
		j, w := i, 0.0
		for ; j < len(pairs) && pairs[j].key == pairs[i].key; j++ {
			w += pairs[j].weight
		}
		add(int32(pairs[i].key>>32), int32(pairs[i].key&math.MaxUint32), w)
		i = j
	}
	return newNet(g)
}

// linked is the graph that themes are found in: the entities with a fact between them, those facts, and how strongly
// each pair is linked.
type linked struct {
	ids   []string
	facts []linkFact
	links Links
}

// linkFact is a fact between two entities and the documents it was read from, all by number.
type linkFact struct {
	a, b int32
	docs []int32
}

// linked reads what holds at the context's point. A link weighs as much as its facts have documents, so a thing that
// many documents say holds its entities closer together.
func (k *Knowledge) linked(ctx context.Context) (*linked, error) {
	rows, err := k.st.Rows(ctx, Assertions, store.Query{Where: expr.And(expr.In("status", LiveFactStates...),
		expr.Eq("assertion_status", "asserted"), expr.NotNull("object_id")), Order: []expr.Order{expr.Asc("id")},
		Cols: []string{"id", "subject_id", "object_id", "valid_from", "valid_to"}})
	if err != nil {
		return nil, err
	}
	aside, err := AsideIn(ctx, k.st)
	if err != nil {
		return nil, err
	}
	g, at, fact := &linked{}, map[string]int32{}, map[string]int{}
	number := func(id string) int32 {
		n, ok := at[id]
		if !ok {
			n = int32(len(g.ids))
			at[id], g.ids = n, append(g.ids, id)
		}
		return n
	}
	for _, r := range rows {
		s, o := store.Str(r, "subject_id"), store.Str(r, "object_id")
		if s == o || aside[s] || aside[o] || !store.Holds(ctx, r, "") {
			continue
		}
		fact[store.Str(r, "id")] = len(g.facts)
		g.facts = append(g.facts, linkFact{a: number(s), b: number(o)})
	}
	if err := k.linkDocs(ctx, g, fact); err != nil {
		return nil, err
	}
	g.weigh()
	return g, nil
}

// linkDocs notes the documents of each fact.
func (k *Knowledge) linkDocs(ctx context.Context, g *linked, fact map[string]int) error {
	if len(fact) == 0 {
		return nil
	}
	pairs, err := k.st.GroupBy(ctx, Evidence, expr.Eq("target_kind", "assertion"), "target_id", "doc_id")
	docs := map[string]int32{}
	for _, p := range pairs {
		i, ok := fact[basic.String(p.Keys[0])]
		if !ok {
			continue
		}
		doc := basic.String(p.Keys[1])
		if _, ok := docs[doc]; !ok {
			docs[doc] = int32(len(docs))
		}
		g.facts[i].docs = append(g.facts[i].docs, docs[doc])
	}
	return err
}

// weigh adds the facts of each pair up to one link.
func (g *linked) weigh() {
	g.links = Links{Nodes: len(g.ids)}
	at := map[[2]int32]int{}
	for _, f := range g.facts {
		pair := [2]int32{min(f.a, f.b), max(f.a, f.b)}
		i, ok := at[pair]
		if !ok {
			i = len(g.links.A)
			at[pair] = i
			g.links.A, g.links.B = append(g.links.A, pair[0]), append(g.links.B, pair[1])
			g.links.Weight = append(g.links.Weight, 0)
		}
		g.links.Weight[i] += f.weight()
	}
}

// weight is how many documents say a fact, 1 for one that a person or a program wrote.
func (f linkFact) weight() float64 { return float64(max(1, len(f.docs))) }

// grouping are themes and their members as rows, the same ones that are kept.
type grouping struct {
	themes  []store.Row
	members []store.Row
}

// before puts the earlier themes of the entities of a graph into numbers, a list per level.
func (w *grouping) before(g *linked) ([][]int32, []string) {
	at := make(map[string]int, len(g.ids))
	for i, id := range g.ids {
		at[id] = i
	}
	names, number, parent := make([]string, len(w.themes)), map[string]int32{}, map[string]string{}
	level, deepest := make([]int, len(w.themes)), -1
	for n, t := range w.themes {
		id := store.Str(t, "id")
		names[n], number[id], parent[id], level[n] = id, int32(n), store.Str(t, "parent_id"), int(store.Int(t, "level"))
		deepest = max(deepest, level[n])
	}
	levels := make([][]int32, deepest+1)
	for l := range levels {
		levels[l] = slices.Repeat([]int32{-1}, len(g.ids))
	}
	for _, m := range w.members {
		i, ok := at[store.Str(m, "id")]
		for id := store.Str(m, "theme_id"); ok && id != ""; id = parent[id] {
			n := number[id]
			levels[level[n]][i] = n
		}
	}
	return levels, names
}

// group finds the themes of a graph. It starts from the ones there were, and a theme that shares more than half of its
// entities with an earlier one of its level, and that one with it, keeps its id.
func (w *grouping) group(g *linked, how Communities) *grouping {
	was, names := w.before(g)
	sizes := map[string]int{}
	for _, t := range w.themes {
		sizes[store.Str(t, "id")] = int(store.Int(t, "size"))
	}
	out, leaf, strong := &grouping{}, make([]string, len(g.ids)), make([]float64, len(g.ids))
	var above []int32
	var parents []string
	for level, of := range how.Levels(g.links, was) {
		found := countGroups(g, of)
		if level < len(was) {
			keepNames(found, of, was[level], names, sizes)
		}
		taken := map[string]bool{}
		for n := range found {
			t := &found[n]
			if t.id == "" {
				t.id = nameTheme(level, t.members(g), sizes, taken)
			}
			taken[t.id] = true
			if above != nil {
				t.parent = parents[above[t.nodes[0]]]
			}
			out.themes = append(out.themes, t.row(g, level))
			for _, v := range t.nodes {
				leaf[v] = t.id
				if level == 0 {
					strong[v] = t.strength[v]
				}
			}
		}
		above, parents = of, themeIDs(found)
	}
	out.finish()
	for v, id := range leaf {
		if id != "" {
			out.members = append(out.members, store.Row{"id": g.ids[v], "theme_id": id, "strength": strong[v]})
		}
	}
	slices.SortFunc(out.members, func(a, b store.Row) int {
		return cmp.Or(cmp.Compare(store.Str(a, "theme_id"), store.Str(b, "theme_id")),
			cmp.Compare(store.Str(a, "id"), store.Str(b, "id")))
	})
	return out
}

// looseFact is what a fact counts for the rating of a theme when it is the only one of an entity there. So a hundred
// photos of one place do not outweigh twenty facts that link many things to each other.
const looseFact = 0.2

// foundTheme is a theme while it is counted.
type foundTheme struct {
	id, parent string
	nodes      []int32
	strength   map[int32]float64
	ends       map[int32]int // how many facts each entity has in it
	links      int
	weight     float64
	docs       map[int32]bool
}

// themeIDs lists the ids of themes.
func themeIDs(ts []foundTheme) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.id
	}
	return out
}

// countGroups counts the facts, the documents and the links of each group of one level.
func countGroups(g *linked, of []int32) []foundTheme {
	n := int32(0)
	for _, x := range of {
		n = max(n, x+1)
	}
	out := make([]foundTheme, n)
	for i := range out {
		out[i].strength, out[i].ends, out[i].docs = map[int32]float64{}, map[int32]int{}, map[int32]bool{}
	}
	for v, x := range of {
		if x >= 0 {
			out[x].nodes = append(out[x].nodes, int32(v))
		}
	}
	for _, f := range g.facts {
		if of[f.a] < 0 || of[f.a] != of[f.b] {
			continue
		}
		t := &out[of[f.a]]
		t.links++
		t.ends[f.a]++
		t.ends[f.b]++
		t.strength[f.a] += f.weight()
		t.strength[f.b] += f.weight()
		for _, d := range f.docs {
			t.docs[d] = true
		}
	}
	for _, f := range g.facts {
		if of[f.a] < 0 || of[f.a] != of[f.b] {
			continue
		}
		t := &out[of[f.a]]
		if t.ends[f.a] > 1 && t.ends[f.b] > 1 {
			t.weight++
		} else {
			t.weight += looseFact
		}
	}
	return out
}

// members lists the ids of the entities of a theme in order.
func (t *foundTheme) members(g *linked) []string {
	out := make([]string, len(t.nodes))
	for i, v := range t.nodes {
		out[i] = g.ids[v]
	}
	slices.Sort(out)
	return out
}

// keepNames gives a group the id of the earlier one that it is mostly the same as.
func keepNames(found []foundTheme, of, was []int32, names []string, sizes map[string]int) {
	type pair struct{ now, was int32 }
	shared := map[pair]int{}
	for v, x := range of {
		if x >= 0 && was[v] >= 0 {
			shared[pair{x, was[v]}]++
		}
	}
	for p, n := range shared {
		if id := names[p.was]; 2*n > len(found[p.now].nodes) && 2*n > sizes[id] {
			found[p.now].id = id
		}
	}
}

// nameTheme makes the id of a new theme from what is in it, so that the same groups get the same ids. One that an
// earlier theme has, which has changed since, is passed over.
func nameTheme(level int, members []string, earlier map[string]int, taken map[string]bool) string {
	for try := 0; ; try++ {
		sum := sha256.Sum256(fmt.Appendf(nil, "%d %d %s", level, try, strings.Join(members, " ")))
		id := "thm_" + hex.EncodeToString(sum[:10])
		if _, ok := earlier[id]; !ok && !taken[id] {
			return id
		}
	}
}

// row is the row of a theme, with its most linked entities and how strongly each is linked.
func (t *foundTheme) row(g *linked, level int) store.Row {
	row := store.Row{"id": t.id, "parent_id": nil, "level": int64(level), "finest": true, "size": int64(len(t.nodes)),
		"links": int64(t.links), "documents": int64(len(t.docs)), "rating": t.weight}
	if t.parent != "" {
		row["parent_id"] = t.parent
	}
	order := slices.SortedFunc(slices.Values(t.nodes), func(a, b int32) int {
		return cmp.Or(cmp.Compare(t.strength[b], t.strength[a]), cmp.Compare(g.ids[a], g.ids[b]))
	})
	hubs := []any{}
	for _, v := range order[:min(listHubs, len(order))] {
		hubs = append(hubs, map[string]any{"id": g.ids[v], "strength": t.strength[v]})
	}
	row["hubs"] = hubs
	return row
}

// finish tells which themes have no finer ones, and rates each from 0 to 10 by how much its facts weigh beside those of
// the heaviest, on a scale where twice as much is a step.
func (w *grouping) finish() {
	parents, most := map[string]bool{}, looseFact
	for _, t := range w.themes {
		parents[store.Str(t, "parent_id")] = true
		most = max(most, store.Float(t, "rating"))
	}
	for _, t := range w.themes {
		t["finest"] = !parents[store.Str(t, "id")]
		t["rating"] = math.Round(100*math.Log1p(store.Float(t, "rating"))/math.Log1p(most)) / 10
	}
}

// themeRun is the key of the one row of themeRuns.
const themeRun = "themes"

// upkeepShare is the share of the time that finding themes may take. While facts keep coming in, themes that took a
// second to find are read for 19 seconds before they are found again.
const upkeepShare = 0.05

// themed is where themes are read from: the kept rows, or the ones just found for a view of the past.
type themed struct {
	k    *Knowledge
	past *grouping
	run  store.Row
	// current tells whether the themes are of the facts as they are now.
	current bool
}

// rows reads themes or their members.
func (t *themed) rows(ctx context.Context, tb *store.Table, q store.Query) ([]store.Row, error) {
	if t.past == nil {
		return t.k.st.RawRows(ctx, tb, q)
	}
	all := t.past.themes
	if tb == ThemeMembers {
		all = t.past.members
	}
	out := expr.Filter(all, q.Where)
	expr.Sort(out, q.Order)
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

// themed brings the themes up to date with the facts and tells where to read them.
func (k *Knowledge) themed(ctx context.Context) (*themed, error) {
	spec := kset.Algorithm(ctx, communities.Name())
	how, err := communities.Build(struct{}{}, spec, nil)
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%T%+v", how, how)
	if v := store.ViewOf(ctx); v != nil {
		return k.pastThemes(ctx, *v, how, name)
	}
	return k.refreshThemes(ctx, how, name)
}

// pastThemesKept is how many points of the past the themes are remembered of. They are ids and numbers only.
const pastThemesKept = 4

// pastPoint is a point of the past whose themes were found, with how far the log went then.
type pastPoint struct {
	at     bitemporal.Point
	spec   string
	newest string
}

// pastThemes finds the themes at a point of the past. An answer reads them several times, so the last ones stay in
// memory. They take the ids of the kept themes that they are mostly the same as.
func (k *Knowledge) pastThemes(ctx context.Context, at bitemporal.Point, how Communities, spec string) (*themed,
	error) {
	newest, err := k.st.Newest(ctx)
	if err != nil {
		return nil, err
	}
	memo := k.st.Shared("past themes "+fmt.Sprint(k.st.Scope()), func() any { return &pastMemo{} }).(*pastMemo)
	return memo.get(pastPoint{at: at, spec: spec, newest: newest}, func() (*themed, error) {
		was, err := k.keptThemes(ctx)
		if err != nil {
			return nil, err
		}
		g, err := k.linked(ctx)
		if err != nil {
			return nil, err
		}
		return &themed{k: k, past: was.group(g, how), run: store.Row{"entities": int64(len(g.ids))}, current: true}, nil
	})
}

// pastMemo remembers the themes of a few points, the latest last.
type pastMemo struct {
	mu   sync.Mutex
	at   []pastPoint
	what []*themed
}

// get returns what is remembered of a point, else finds it. Two that want one at once find it one after the other.
func (m *pastMemo) get(at pastPoint, find func() (*themed, error)) (*themed, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := slices.Index(m.at, at); i >= 0 {
		return m.what[i], nil
	}
	t, err := find()
	if err != nil {
		return nil, err
	}
	m.at, m.what = append(m.at, at), append(m.what, t)
	if len(m.at) > pastThemesKept {
		m.at, m.what = m.at[1:], m.what[1:]
	}
	return t, nil
}

// refreshThemes finds the themes again when the facts or the method have changed, unless that was done just now.
func (k *Knowledge) refreshThemes(ctx context.Context, how Communities, spec string) (*themed, error) {
	one := k.st.Shared("themes "+fmt.Sprint(k.st.Scope()), func() any { return make(chan struct{}, 1) }).(chan struct{})
	select {
	case one <- struct{}{}:
		defer func() { <-one }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	run, err := k.st.Get(ctx, themeRuns, themeRun)
	if err != nil {
		return nil, err
	}
	mark, err := k.st.Newest(ctx)
	if err != nil {
		return nil, err
	}
	mark = fmt.Sprint(k.st.Scope(), " ", bitemporal.Today()[:len(time.DateOnly)], " ", mark)
	if store.Str(run, "spec") == spec {
		if store.Str(run, "mark") == mark {
			return &themed{k: k, run: run, current: true}, nil
		}
		if rests(run) {
			return &themed{k: k, run: run}, nil
		}
	}
	if run, err = k.findThemes(ctx, run, how, spec, mark); err != nil {
		return nil, err
	}
	return &themed{k: k, run: run, current: true}, nil
}

// rests tells whether the themes were found so short ago that finding them again would take too much of the time.
func rests(run store.Row) bool {
	made, err := time.Parse(time.RFC3339Nano, store.Str(run, "made_at"))
	took := time.Duration(store.Int(run, "took_ms")) * time.Millisecond
	return err == nil && float64(took) > upkeepShare*float64(time.Since(made)+took)
}

// findThemes finds the themes of the facts as they are now and keeps them.
func (k *Knowledge) findThemes(ctx context.Context, run store.Row, how Communities, spec, mark string) (
	_ store.Row, err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "themes")
	defer func() { done(err) }()
	start := time.Now()
	g, err := k.linked(ctx)
	if err != nil {
		return nil, err
	}
	was, err := k.keptThemes(ctx)
	if err != nil {
		return nil, err
	}
	from := was
	if store.Str(run, "spec") != spec {
		from = &grouping{}
	}
	now := from.group(g, how)
	next := store.Row{"id": themeRun, "mark": mark, "spec": spec, "entities": int64(len(g.ids))}
	err = k.st.Exclusive(ctx, "themes", func(ctx context.Context) error {
		cur, err := k.st.Get(ctx, themeRuns, themeRun)
		if err != nil {
			return err
		}
		if store.Str(cur, "made_at") != store.Str(run, "made_at") {
			next = cur
			return nil
		}
		if err := k.keepThemes(ctx, was, now); err != nil {
			return err
		}
		if _, err := k.st.Delete(ctx, themeRuns, nil); err != nil {
			return err
		}
		next["took_ms"], next["made_at"] = time.Since(start).Milliseconds(), store.Now()
		_, err = k.st.Insert(ctx, themeRuns, next)
		return err
	})
	return next, err
}

// keptThemes reads the themes as they are kept.
func (k *Knowledge) keptThemes(ctx context.Context) (*grouping, error) {
	themes, err := k.st.RawRows(ctx, Themes, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	members, err := k.st.RawRows(ctx, ThemeMembers, store.Query{})
	return &grouping{themes: themes, members: members}, err
}

// keepThemes writes the rows that are new or differ and deletes those that are gone.
func (k *Knowledge) keepThemes(ctx context.Context, was, now *grouping) error {
	for _, x := range []struct {
		t        *store.Table
		was, now []store.Row
	}{{Themes, was.themes, now.themes}, {ThemeMembers, was.members, now.members}} {
		gone, fresh := changedRows(x.t, x.was, x.now)
		if x.t == Themes {
			if err := k.dropReports(ctx, gone, x.now); err != nil {
				return err
			}
		}
		for part := range slices.Chunk(gone, 1000) {
			if _, err := k.st.Delete(ctx, x.t, expr.In("id", part...)); err != nil {
				return err
			}
		}
		for part := range slices.Chunk(fresh, 1000) {
			if err := k.st.InsertMany(ctx, x.t, part); err != nil {
				return err
			}
		}
	}
	return nil
}

// changedRows tells which rows of a table have to go and which have to be written. One that differs is in both.
func changedRows(t *store.Table, was, now []store.Row) (gone []string, fresh []store.Row) {
	old := make(map[string]store.Row, len(was))
	for _, r := range was {
		old[store.Str(r, "id")] = r
	}
	for _, r := range now {
		id := store.Str(r, "id")
		o, ok := old[id]
		same := ok
		for _, c := range t.Columns {
			same = same && basic.Show(o[c.Name]) == basic.Show(r[c.Name])
		}
		if same {
			delete(old, id)
			continue
		}
		fresh = append(fresh, r)
	}
	return basic.SortedKeys(old), fresh
}

// Theme is a group of linked entities as it is listed. Its title are the names of its most linked entities.
type Theme struct {
	ID        string     `json:"id"`
	ParentID  string     `json:"parent_id,omitempty"`
	Level     int        `json:"level"`
	Finest    bool       `json:"finest"`
	Title     string     `json:"title"`
	Size      int        `json:"size"`
	Facts     int        `json:"facts"`
	Documents int        `json:"documents"`
	Rating    float64    `json:"rating"`
	Hubs      []ThemeHub `json:"hubs"`
}

// ThemeHub is an entity of a theme and how strongly it is linked there.
type ThemeHub struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Class    string  `json:"class,omitempty"`
	Strength float64 `json:"strength"`
}

// ThemeQuery says which themes to list: those of a level, where a theme that nothing finer is inside of counts for
// every level below it, or those inside another, or those of an entity on every level.
type ThemeQuery struct {
	Level         int
	ParentID      string
	EntityID      string
	Offset, Limit int
}

// ThemeList is a page of themes. Levels says how many themes each level has, Entities how many entities are in one.
type ThemeList struct {
	Items    []Theme `json:"items"`
	Total    int     `json:"total"`
	Levels   []int   `json:"levels"`
	Entities int     `json:"entities"`
	MadeAt   string  `json:"made_at,omitempty"`
	Current  bool    `json:"current"`
}

// ThemeReport is what a theme is about: a summary and its main findings, each with the facts it rests on. Above are the
// themes it lies in, the broadest first, and Inside the finer ones.
type ThemeReport struct {
	Theme
	Summary  string         `json:"summary"`
	Kinds    []ThemeKind    `json:"kinds"`
	Findings []ThemeFinding `json:"findings"`
	Above    []Theme        `json:"above"`
	Inside   []Theme        `json:"inside"`
	Members  []ThemeHub     `json:"members"`
	MadeAt   string         `json:"made_at,omitempty"`
	Current  bool           `json:"current"`
	Written  *WrittenReport `json:"written,omitempty"` // by a model, from the facts as they are
	Outdated bool           `json:"outdated"`          // a model wrote one from facts that have changed since
	CanWrite bool           `json:"can_write"`         // there is a model that may write one
	facts    []themeFact
}

// ThemeKind is how many entities of a theme are of a class.
type ThemeKind struct {
	Label string `json:"label"`
	N     int    `json:"n"`
}

// ThemeFinding is one thing that a theme tells, about one of its entities.
type ThemeFinding struct {
	Text      string       `json:"text"`
	EntityID  string       `json:"entity_id"`
	FactIDs   []string     `json:"fact_ids"`
	Documents int          `json:"documents"`
	Past      bool         `json:"past"` // it held once and holds no more
	Quotes    []ThemeQuote `json:"quotes"`
}

// ThemeQuote is a passage that a finding rests on.
type ThemeQuote struct {
	DocID string `json:"doc_id"`
	Title string `json:"doc_title"`
	Quote string `json:"quote"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`
}

const (
	// titleHubs is how many entities name a theme, and listHubs how many a list shows.
	titleHubs, listHubs = 3, 5
	// hubShare tells a hub from what merely hangs on one: a hub has at least a quarter of the strongest links.
	hubShare = 4
	// maxLeaves is how many findings are told of entities that are no hubs.
	maxLeaves = 3
	// maxThemeMembers is how many members a report lists, and counts the kinds of.
	maxThemeMembers = 200
	// maxFindings is how many findings a report has, as in GraphRAG.
	maxFindings = 10
	// maxHubFacts is how many facts of one entity are read for a report.
	maxHubFacts = 200
	// maxThings is how many things one finding names.
	maxThings = 6
)

// themeOrder puts the themes with the most behind them first.
var themeOrder = []expr.Order{expr.Desc("rating"), expr.Desc("size"), expr.Asc("id")}

// atLevel matches the themes that stand for a level.
func atLevel(level int) expr.Expr {
	return expr.Or(expr.Eq("level", level), expr.And(expr.Lt("level", level), expr.Eq("finest", true)))
}

// ListThemes lists themes, those with the most behind them first.
func (k *Knowledge) ListThemes(ctx context.Context, q ThemeQuery) (*ThemeList, error) {
	from, err := k.themed(ctx)
	if err != nil {
		return nil, err
	}
	out := &ThemeList{Items: []Theme{}, Entities: int(store.Int(from.run, "entities")),
		MadeAt: store.Str(from.run, "made_at"), Current: from.current}
	if out.Levels, err = from.levels(ctx); err != nil {
		return nil, err
	}
	where, order := atLevel(q.Level), themeOrder
	switch {
	case q.ParentID != "":
		where = expr.Eq("parent_id", q.ParentID)
	case q.EntityID != "":
		ids, err := from.of(ctx, q.EntityID)
		if err != nil {
			return nil, err
		}
		where, order = expr.In("id", ids...), []expr.Order{expr.Asc("level")}
	}
	offset, limit := max(0, q.Offset), min(basic.LimitOr(q.Limit, 50), 200)
	read := store.Query{Where: where, Order: order}
	if q.ParentID == "" && q.EntityID == "" {
		read.Limit = offset + limit
	}
	rows, err := from.rows(ctx, Themes, read)
	if err != nil {
		return nil, err
	}
	out.Total = len(rows)
	if read.Limit > 0 && q.Level < len(out.Levels) {
		out.Total = out.Levels[max(0, q.Level)]
	}
	rows = rows[min(offset, len(rows)):min(offset+limit, len(rows))]
	out.Items, err = from.shown(ctx, rows)
	return out, err
}

// levels counts the themes that stand for each level.
func (t *themed) levels(ctx context.Context) ([]int, error) {
	rows, err := t.rows(ctx, Themes, store.Query{Cols: []string{"level", "finest"}})
	out := []int{}
	for _, r := range rows {
		for len(out) <= int(store.Int(r, "level")) {
			out = append(out, 0)
		}
	}
	for _, r := range rows {
		level := int(store.Int(r, "level"))
		out[level]++
		if store.Bool(r, "finest") {
			for l := level + 1; l < len(out); l++ {
				out[l]++
			}
		}
	}
	return out, err
}

// of are the ids of the themes of an entity, or of the one it was merged into.
func (t *themed) of(ctx context.Context, entity string) ([]string, error) {
	e, err := t.k.Entity(ctx, entity)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(entity)
	}
	ms, err := t.rows(ctx, ThemeMembers, store.Query{Where: expr.Eq("id", store.Str(e, "id"))})
	if err != nil || len(ms) == 0 {
		return nil, err
	}
	around, err := t.above(ctx, store.Str(ms[0], "theme_id"))
	out := make([]string, len(around))
	for i, r := range around {
		out[i] = store.Str(r, "id")
	}
	return out, err
}

// above reads a theme after those that it lies in, the broadest first.
func (t *themed) above(ctx context.Context, id string) ([]store.Row, error) {
	var out []store.Row
	for at := id; at != ""; at = store.Str(out[0], "parent_id") {
		rows, err := t.rows(ctx, Themes, store.Query{Where: expr.Eq("id", at), Limit: 1})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, fault.Missing(id)
		}
		out = slices.Insert(out, 0, rows[0])
	}
	return out, nil
}

// ThemesAt gives the theme that each entity is in at a level, without those that are in none.
func (k *Knowledge) ThemesAt(ctx context.Context, level int, entities []string) (map[string]string, error) {
	from, err := k.themed(ctx)
	if err != nil {
		return nil, err
	}
	return from.at(ctx, level, entities)
}

// at gives the theme that each entity is in at a level: its finest one, or the one above that stands at the level.
func (t *themed) at(ctx context.Context, level int, entities []string) (map[string]string, error) {
	out := map[string]string{}
	for part := range slices.Chunk(entities, 500) {
		ms, err := t.rows(ctx, ThemeMembers, store.Query{Where: expr.In("id", part...)})
		if err != nil {
			return nil, err
		}
		for _, m := range ms {
			out[store.Str(m, "id")] = store.Str(m, "theme_id")
		}
	}
	up, next := map[string]string{}, slices.Collect(maps.Values(out))
	for len(next) > 0 {
		var above []string
		for part := range slices.Chunk(basic.SortedKeys(basic.SetOf(next)), 500) {
			rows, err := t.rows(ctx, Themes, store.Query{Where: expr.And(expr.In("id", part...),
				expr.Gt("level", level)), Cols: []string{"id", "parent_id"}})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				up[store.Str(r, "id")] = store.Str(r, "parent_id")
				above = append(above, store.Str(r, "parent_id"))
			}
		}
		next = above
	}
	for e, id := range out {
		for up[id] != "" {
			id = up[id]
		}
		out[e] = id
	}
	return out, nil
}

// shown turns rows into themes with their names.
func (t *themed) shown(ctx context.Context, rows []store.Row) ([]Theme, error) {
	out, all := make([]Theme, len(rows)), []*ThemeHub{}
	for i, r := range rows {
		out[i] = Theme{ID: store.Str(r, "id"), ParentID: store.Str(r, "parent_id"), Level: int(store.Int(r, "level")),
			Finest: store.Bool(r, "finest"), Size: int(store.Int(r, "size")), Facts: int(store.Int(r, "links")),
			Documents: int(store.Int(r, "documents")), Rating: store.Float(r, "rating")}
		for _, x := range store.List(r, "hubs") {
			h, _ := x.(map[string]any)
			out[i].Hubs = append(out[i].Hubs, ThemeHub{ID: store.Str(h, "id"), Strength: store.Float(h, "strength")})
		}
		for j := range out[i].Hubs {
			all = append(all, &out[i].Hubs[j])
		}
	}
	if err := t.k.nameHubs(ctx, all); err != nil {
		return nil, err
	}
	for i := range out {
		var names []string
		for _, h := range out[i].Hubs[:min(titleHubs, len(out[i].Hubs))] {
			if h.Strength*hubShare >= out[i].Hubs[0].Strength {
				names = append(names, h.Name)
			}
		}
		if len(names) > 0 {
			out[i].Title = joinNames(names)
		}
	}
	return out, nil
}

// members are the most linked entities of a theme, without their names: those of the finest themes inside it.
func (t *themed) members(ctx context.Context, theme store.Row, n int) ([]ThemeHub, error) {
	finest, next := []string{}, []store.Row{theme}
	for len(next) > 0 {
		var ids []string
		for _, r := range next {
			if store.Bool(r, "finest") {
				finest = append(finest, store.Str(r, "id"))
			} else {
				ids = append(ids, store.Str(r, "id"))
			}
		}
		next = nil
		for part := range slices.Chunk(ids, 1000) {
			rows, err := t.rows(ctx, Themes, store.Query{Where: expr.In("parent_id", part...),
				Cols: []string{"id", "finest"}})
			if err != nil {
				return nil, err
			}
			next = append(next, rows...)
		}
	}
	ms, err := t.rows(ctx, ThemeMembers, store.Query{Where: expr.In("theme_id", finest...), Limit: n,
		Order: []expr.Order{expr.Desc("strength"), expr.Asc("id")}})
	out := make([]ThemeHub, len(ms))
	for i, m := range ms {
		out[i] = ThemeHub{ID: store.Str(m, "id"), Strength: store.Float(m, "strength")}
	}
	return out, err
}

// nameHubs fills in the names and the classes. An entity that is gone since keeps its id as its name.
func (k *Knowledge) nameHubs(ctx context.Context, hubs []*ThemeHub) error {
	if len(hubs) == 0 {
		return nil
	}
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	for _, h := range hubs {
		ids[h.ID] = true
	}
	ents := map[string]store.Row{}
	for part := range slices.Chunk(basic.SortedKeys(ids), 500) {
		rows, err := k.rows(ctx, Entities, expr.In("id", part...))
		if err != nil {
			return err
		}
		for _, e := range rows {
			ents[store.Str(e, "id")] = e
		}
	}
	for _, h := range hubs {
		e := ents[h.ID]
		h.Name = cmp.Or(store.Str(e, "name"), h.ID)
		if c, ok := o.Class(store.Str(e, "class_id")); ok {
			h.Class = c.Label
		}
	}
	return nil
}

// Theme reports on one theme.
func (k *Knowledge) Theme(ctx context.Context, id string) (*ThemeReport, error) {
	from, err := k.themed(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := from.around(ctx, id)
	if err != nil {
		return nil, err
	}
	shown, err := from.shown(ctx, slices.Concat(rows[0], rows[1], rows[2]))
	if err != nil {
		return nil, err
	}
	above := len(rows[0])
	out := &ThemeReport{Theme: shown[above], Above: shown[:above:above], Inside: shown[above+1:],
		MadeAt: store.Str(from.run, "made_at"), Current: from.current}
	if out.Members, err = from.members(ctx, rows[1][0], maxThemeMembers); err != nil {
		return nil, err
	}
	named := make([]*ThemeHub, len(out.Members))
	for i := range out.Members {
		named[i] = &out.Members[i]
	}
	if err := k.nameHubs(ctx, named); err != nil {
		return nil, err
	}
	out.Kinds = kindsOf(out.Members)
	out.Summary = out.sum()
	about := subjectsOf(out)
	c, sm, err := from.factsOf(ctx, &out.Theme, about)
	if err != nil {
		return nil, err
	}
	out.Findings = findingsFrom(about, c, sm)
	out.CanWrite = k.writesReports(ctx)
	out.facts = themeFacts(about, c, sm)
	return out, k.addReport(ctx, out)
}

// around reads the themes that a theme lies in, the theme itself and those inside it.
func (t *themed) around(ctx context.Context, id string) ([3][]store.Row, error) {
	var out [3][]store.Row
	line, err := t.above(ctx, id)
	if err != nil {
		return out, err
	}
	out[0], out[1] = line[:len(line)-1], line[len(line)-1:]
	out[2], err = t.rows(ctx, Themes, store.Query{Where: expr.Eq("parent_id", id), Order: themeOrder, Limit: 100})
	return out, err
}

// kindsOf counts the classes, the most frequent first.
func kindsOf(members []ThemeHub) []ThemeKind {
	n := map[string]int{}
	for _, m := range members {
		n[m.Class]++
	}
	out := make([]ThemeKind, 0, len(n))
	for _, label := range basic.SortedKeys(n) {
		if label != "" {
			out = append(out, ThemeKind{Label: label, N: n[label]})
		}
	}
	slices.SortStableFunc(out, func(a, b ThemeKind) int { return b.N - a.N })
	return out
}

// sum says in a sentence or two what a theme is made of.
func (r *ThemeReport) sum() string {
	var kinds []string
	for _, x := range r.Kinds[:min(4, len(r.Kinds))] {
		kinds = append(kinds, x.Label)
	}
	of := ""
	if len(kinds) > 0 {
		of = " (" + joinNames(kinds) + ")"
	}
	return fmt.Sprintf("%d linked entities%s around %s. %s from %s hold them together.", r.Size, of, r.Title,
		counted(r.Facts, "fact"), counted(r.Documents, "document"))
}

// counted is a number and its noun.
func counted(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprint(n, " ", noun, "s")
}

// findingsFrom are the best supported things that the facts inside a theme say. Each of its most linked entities
// gets one before any gets a second. A broad theme takes them from the finer ones inside it in turns, so that each
// has its say.
func findingsFrom(about []ThemeHub, c *sumContext, sm *Summaries) []ThemeFinding {
	var turns [][]ThemeFinding
	for _, h := range about {
		facts := sm.facts(h.ID, c)
		turns = append(turns, findingsOf(h, facts, composeMost(h.Name, facts, maxThings), c.titles))
	}
	out, told := []ThemeFinding{}, map[string]bool{}
	for turn := 0; len(out) < maxFindings; turn++ {
		more := false
		for _, fs := range turns {
			if turn >= len(fs) || len(out) == maxFindings {
				continue
			}
			more = true
			if f := fs[turn]; tellsMore(f, told) {
				out = append(out, f)
			}
		}
		if !more {
			break
		}
	}
	slices.SortStableFunc(out, bestFinding)
	return out
}

// bestFinding orders findings: what holds before what held once, and then what more documents say.
func bestFinding(a, b ThemeFinding) int {
	if a.Past != b.Past {
		return map[bool]int{true: 1, false: -1}[a.Past]
	}
	return b.Documents - a.Documents
}

// tellsMore tells whether a finding has a fact that none before had, and notes its facts.
func tellsMore(f ThemeFinding, told map[string]bool) bool {
	more := false
	for _, id := range f.FactIDs {
		more = more || !told[id]
		told[id] = true
	}
	return more
}

// subjectsOf are the entities that findings are told of.
func subjectsOf(r *ThemeReport) []ThemeHub {
	out, seen := []ThemeHub{}, map[string]bool{}
	add := func(h ThemeHub) {
		if !seen[h.ID] && len(out) < maxFindings {
			seen[h.ID] = true
			out = append(out, h)
		}
	}
	for i := range listHubs {
		for _, in := range r.Inside {
			if i < len(in.Hubs) {
				add(in.Hubs[i])
			}
		}
	}
	leaves := 0
	for _, h := range r.Members {
		if h.Strength*hubShare < r.Members[0].Strength {
			leaves++
		}
		if leaves <= maxLeaves {
			add(h)
		}
	}
	return out
}

// findingsOf puts the sentences about an entity in the order of how many documents say them.
func findingsOf(h ThemeHub, facts []*SumFact, said []Drafted, titles map[string]string) []ThemeFinding {
	docs, past := map[string][]store.Row{}, map[string]bool{}
	for _, f := range facts {
		docs[f.ID], past[f.ID] = f.Evidence, f.Ended
	}
	out := make([]ThemeFinding, 0, len(said))
	for _, d := range said {
		in, quotes := map[string]bool{}, []ThemeQuote{}
		for _, id := range d.FactIDs {
			for _, e := range docs[id] {
				doc := store.Str(e, "doc_id")
				if !in[doc] && len(quotes) < quotesPerSentence {
					quotes = append(quotes, ThemeQuote{DocID: doc, Title: titles[doc], Quote: store.Str(e, "quote"),
						Start: store.Int(e, "start"), End: store.Int(e, "end")})
				}
				in[doc] = true
			}
		}
		out = append(out, ThemeFinding{Text: d.Text, EntityID: h.ID, FactIDs: d.FactIDs, Documents: len(in),
			Past: past[d.FactIDs[0]], Quotes: quotes})
	}
	slices.SortStableFunc(out, bestFinding)
	return out
}

// factsOf reads what the facts inside a theme say of some of its entities: their values, and their links to others in
// the theme.
func (t *themed) factsOf(ctx context.Context, theme *Theme, about []ThemeHub) (*sumContext, *Summaries, error) {
	k := t.k
	sm := k.NewSummaries(ctx, nil)
	c, err := sm.empty(ctx)
	if err != nil {
		return nil, nil, err
	}
	others := map[string]bool{}
	for _, h := range about {
		rows, err := k.st.Rows(ctx, Assertions, store.Query{Where: expr.And(
			expr.In("status", "committed", "superseded"),
			expr.Or(expr.Eq("subject_id", h.ID), expr.Eq("object_id", h.ID))), Limit: maxHubFacts,
			Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
		if err != nil {
			return nil, nil, err
		}
		for _, a := range rows {
			if _, ok := c.o.Property(store.Str(a, "property_id")); !ok || ReviewTag(a, c.tags) == "REJECTED" {
				continue
			}
			c.byEnt[h.ID] = append(c.byEnt[h.ID], a)
			others[store.Str(a, "subject_id")] = true
			if id := store.Str(a, "object_id"); id != "" {
				others[id] = true
			}
		}
	}
	if err := t.within(ctx, theme, c, others); err != nil {
		return nil, nil, err
	}
	var ids []string
	for _, h := range about {
		for _, a := range c.byEnt[h.ID] {
			ids = append(ids, store.Str(a, "id"))
		}
	}
	slices.Sort(ids)
	return c, sm, sm.loadEvidence(ctx, c, slices.Compact(ids))
}

// within drops the facts that lead out of a theme and reads the entities of the others.
func (t *themed) within(ctx context.Context, theme *Theme, c *sumContext, others map[string]bool) error {
	in := map[string]bool{"": true}
	for part := range slices.Chunk(basic.SortedKeys(others), 500) {
		at, err := t.at(ctx, theme.Level, part)
		if err != nil {
			return err
		}
		ents, err := t.k.rows(ctx, Entities, expr.In("id", part...))
		if err != nil {
			return err
		}
		for id, its := range at {
			in[id] = its == theme.ID
		}
		for _, e := range ents {
			c.ents[store.Str(e, "id")] = e
		}
	}
	for id, facts := range c.byEnt {
		c.byEnt[id] = slices.DeleteFunc(facts, func(a store.Row) bool {
			return !in[store.Str(a, "subject_id")] || !in[store.Str(a, "object_id")]
		})
	}
	return nil
}

// The report of a theme by a model, as in GraphRAG: a title, a summary, a rating and findings, each resting on
// facts. A person asks for it. It is kept with a mark of the facts it was written from, is shown only while these
// are the same, and goes when one of them is purged or the theme is gone.

const (
	reportStep = "theme_report"
	// reportFacts is how many facts the model reads, and entityFacts how many of one entity.
	reportFacts, entityFacts = 150, 25
)

// reporter is a judge that can write reports. Report writes about a theme from numbered facts, and says which model
// did.
type reporter interface {
	Report(ctx context.Context, models *commonv1.Models, t *ThemeReport) (themeDraft, string, error)
}

// WrittenReport is what a model wrote about a theme. Why says what the rating rests on.
type WrittenReport struct {
	Title    string         `json:"title"`
	Summary  string         `json:"summary"`
	Rating   float64        `json:"rating"`
	Why      string         `json:"why"`
	Findings []ThemeFinding `json:"findings"`
	Model    string         `json:"model"`
	MadeAt   string         `json:"made_at"`
}

// themeFact is a fact as the model reads it.
type themeFact struct {
	*SumFact
	about  ThemeHub
	titles map[string]string
}

// themeDraft is the answer of the model. Facts are numbers from 1.
type themeDraft struct {
	Title    string  `json:"title"`
	Summary  string  `json:"summary"`
	Rating   float64 `json:"rating"`
	Why      string  `json:"why"`
	Findings []struct {
		Text  string `json:"text"`
		Facts []int  `json:"facts"`
	} `json:"findings"`
}

// themeFacts are the facts inside a theme that a report is written from, each once, those with the most documents
// first for each entity.
func themeFacts(about []ThemeHub, c *sumContext, sm *Summaries) []themeFact {
	var out []themeFact
	seen := map[string]bool{}
	for _, h := range about {
		n := 0
		facts := sm.facts(h.ID, c)
		slices.SortStableFunc(facts, func(a, b *SumFact) int { return len(b.Evidence) - len(a.Evidence) })
		for _, f := range facts {
			if n < entityFacts && len(out) < reportFacts && !seen[f.ID] {
				n, seen[f.ID] = n+1, true
				out = append(out, themeFact{SumFact: f, about: h, titles: c.titles})
			}
		}
	}
	return out
}

// row is the fact as text. The entity it is told of stands first, whichever end of the fact it is.
func (f themeFact) row(n int) string {
	quote := ""
	if len(f.Evidence) > 0 {
		quote = textutil.Short(store.Str(f.Evidence[0], "quote"), 200)
	}
	from, to := f.about.Name, f.Other
	if f.Direction == "in" {
		from, to = to, from
	}
	return promptObject([]kv{{"n", n}, {"subject", from}, {"property", f.Property}, {"value", to},
		{"assertion_status", f.AssertionStatus}, {"ended", f.Ended}, {"valid_from", basic.OrNil(f.ValidFrom)},
		{"valid_to", basic.OrNil(f.ValidTo)}, {"quote", quote}})
}

// basisOf marks the facts that a report rests on, by all that the model reads of them.
func basisOf(facts []themeFact) string {
	h := sha256.New()
	for _, f := range facts {
		h.Write([]byte(f.ID + f.row(0) + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// writesReports tells whether a model may write reports.
func (k *Knowledge) writesReports(ctx context.Context) bool {
	_, can := k.judge.(reporter)
	return can && kset.LLMOn(ctx, reportStep) && store.ViewOf(ctx) == nil
}

// addReport puts the report that a model wrote into that of a theme, while its facts are the same. A look at the past
// has none.
func (k *Knowledge) addReport(ctx context.Context, r *ThemeReport) error {
	if store.ViewOf(ctx) != nil {
		return nil
	}
	row, err := k.st.Get(ctx, themeReports, r.ID)
	if err != nil || row == nil {
		return err
	}
	if r.Outdated = store.Str(row, "basis") != basisOf(r.facts); r.Outdated {
		return nil
	}
	by := map[string]themeFact{}
	for _, f := range r.facts {
		by[f.ID] = f
	}
	w := &WrittenReport{Title: store.Str(row, "title"), Summary: store.Str(row, "summary"), Why: store.Str(row, "why"),
		Rating: store.Float(row, "rating"), Model: store.Str(row, "model"), MadeAt: store.Str(row, "made_at")}
	for _, x := range store.List(row, "findings") {
		d, _ := x.(map[string]any)
		said := Drafted{Text: store.Str(d, "text"), FactIDs: store.Strings(d, "fact_ids")}
		var of []*SumFact
		for _, id := range said.FactIDs {
			of = append(of, by[id].SumFact)
		}
		first := by[said.FactIDs[0]]
		f := findingsOf(first.about, of, []Drafted{said}, first.titles)[0]
		f.Past = !slices.ContainsFunc(of, func(x *SumFact) bool { return !x.Ended })
		w.Findings = append(w.Findings, f)
	}
	r.Written = w
	return nil
}

// WriteTheme has a model write the report of a theme, and returns the theme with it.
func (k *Knowledge) WriteTheme(ctx context.Context, id string, models *commonv1.Models) (_ *ThemeReport, err error) {
	if !k.writesReports(ctx) {
		return nil, fault.Invalid("%s", cmp.Or(kset.WhyOff(ctx, reportStep), "No model is configured."))
	}
	ctx, done := telemetry.Work(ctx, "knowledge", reportStep)
	defer func() { done(err) }()
	r, err := k.Theme(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(r.facts) == 0 {
		return nil, fault.Invalid("no fact inside this theme can be told")
	}
	d, model, err := k.judge.(reporter).Report(ctx, models, r)
	if err != nil {
		return nil, fault.Unavailable("the model wrote no report (%s)", llmgateway.Why(err))
	}
	row := d.row(r.facts)
	if row == nil {
		return nil, fault.Unavailable("the report of the model did not keep to the facts, so it was not kept")
	}
	row["id"], row["model"], row["basis"], row["made_at"] = r.ID, model, basisOf(r.facts), store.Now()
	err = k.st.Exclusive(ctx, "theme_reports", func(ctx context.Context) error {
		if _, err := k.st.Delete(ctx, themeReports, expr.Eq("id", r.ID)); err != nil {
			return err
		}
		_, err := k.st.Insert(ctx, themeReports, row)
		return err
	})
	if err != nil {
		return nil, err
	}
	return k.Theme(ctx, id)
}

// row is a draft as it is kept. A finding that names no fact, or one that was not given, is left out, and a report
// without a finding is none.
func (d themeDraft) row(facts []themeFact) store.Row {
	var findings, read []any
	for _, f := range d.Findings {
		ids := []any{}
		for _, n := range f.Facts {
			if n < 1 || n > len(facts) {
				ids = nil
				break
			}
			ids = append(ids, facts[n-1].ID)
		}
		if text := strings.TrimSpace(f.Text); text != "" && len(ids) > 0 && len(findings) < maxFindings {
			findings = append(findings, map[string]any{"text": text, "fact_ids": ids})
		}
	}
	if len(findings) == 0 || strings.TrimSpace(d.Title) == "" || strings.TrimSpace(d.Summary) == "" {
		return nil
	}
	for _, f := range facts {
		read = append(read, basic.Anys(f.IDs)...)
	}
	return store.Row{"title": textutil.Short(strings.TrimSpace(d.Title), 120), "summary": strings.TrimSpace(d.Summary),
		"rating": min(10, max(0, d.Rating)), "why": strings.TrimSpace(d.Why), "findings": findings, "read": read}
}

// Report asks a model for the report of a theme.
func (j llmJudge) Report(ctx context.Context, models *commonv1.Models, t *ThemeReport) (out themeDraft,
	model string, err error) {
	rows := make([]string, len(t.facts))
	for i, f := range t.facts {
		rows[i] = f.row(i + 1)
	}
	var kinds []string
	for _, x := range t.Kinds {
		kinds = append(kinds, fmt.Sprintf("%d %s", x.N, x.Label))
	}
	text, number := map[string]any{"type": "string"}, map[string]any{"type": "number"}
	finding := objSchema(map[string]any{"text": text, "facts": map[string]any{"type": "array",
		"items": map[string]any{"type": "integer"}}}, "text", "facts")
	got, model, err := j.ask(ctx, models, reportStep, StepPrompt(ctx, reportStep).System,
		prompts.Fill("knowledge/theme_report_message", "size", fmt.Sprint(t.Size), "name", t.Title, "kinds",
			strings.Join(kinds, ", "), "facts", strings.Join(rows, "\n")),
		objSchema(map[string]any{"title": text, "summary": text, "rating": number, "why": text,
			"findings": map[string]any{"type": "array", "items": finding}},
			"title", "summary", "rating", "why", "findings"))
	if err != nil || got == nil {
		return out, model, err
	}
	b, err := json.Marshal(got)
	if err != nil {
		return out, model, err
	}
	return out, model, json.Unmarshal(b, &out)
}

// dropReports deletes the reports of themes that are gone. A theme that only changed is in gone too, and keeps its
// own.
func (k *Knowledge) dropReports(ctx context.Context, gone []string, now []store.Row) error {
	left := basic.SetOf(gone)
	for _, r := range now {
		delete(left, store.Str(r, "id"))
	}
	for part := range slices.Chunk(basic.SortedKeys(left), 1000) {
		if _, err := k.st.Delete(ctx, themeReports, expr.In("id", part...)); err != nil {
			return err
		}
	}
	return nil
}

// purgeReports deletes the reports that were written from facts of purged documents.
func (k *Knowledge) purgeReports(ctx context.Context, facts map[string]bool) error {
	rows, err := k.st.RawRows(ctx, themeReports, store.Query{})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if slices.ContainsFunc(store.Strings(r, "read"), func(id string) bool { return facts[id] }) {
			if _, err := k.st.Delete(ctx, themeReports, expr.Eq("id", store.Str(r, "id"))); err != nil {
				return err
			}
		}
	}
	return nil
}
