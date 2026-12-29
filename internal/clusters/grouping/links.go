// The tree above the families. Families that have something in common are related, and only relations are looked at, so
// the work grows with the number of families and not with the pairs of them. Two families without a relation count as
// having nothing in common.

package grouping

import "container/heap"

// relation is what a family has in common with an older one.
type relation struct {
	to int32
	at float32 // the distance of their most frequent wordings
}

// relatives are the relations to families that a wording is like.
func relatives(like []likeness) []relation {
	out := make([]relation, len(like))
	for i, l := range like {
		out[i] = relation{int32(l.family), 1} //nolint:gosec // few
	}
	return out
}

// pair is two groups of families that could become one.
type pair struct {
	a, b   int
	common float64
	ages   [2]int // of the groups when it was made. A pair of groups that changed since is out of date
}

// pairs is a heap with the most alike pair on top.
type pairs []pair

// Len is the number of pairs.
func (p pairs) Len() int { return len(p) }

// Less orders by likeness, and equal pairs by their number so that the result is always the same.
func (p pairs) Less(i, j int) bool {
	x, y := p[i], p[j]
	if x.common != y.common {
		return x.common > y.common
	}
	if x.a != y.a {
		return x.a < y.a
	}
	return x.b < y.b
}

// Swap changes the places of two pairs.
func (p pairs) Swap(i, j int) { p[i], p[j] = p[j], p[i] }

// Push adds a pair.
func (p *pairs) Push(x any) { *p = append(*p, x.(pair)) } //nolint:errcheck // only pairs are pushed

// Pop takes the last pair.
func (p *pairs) Pop() any {
	old := *p
	x := old[len(old)-1]
	*p = old[:len(old)-1]
	return x
}

// linking joins families by the mean of what they have in common.
type linking struct {
	common []map[int]float64 // the sum over the pairs of families of two groups
	size   []float64
	age    []int
	height []float32
	next   pairs
}

// linkFamilies builds the tree. A joint is never below the distance at which both families are whole.
func linkFamilies(fs []*family) []joint {
	l := &linking{common: make([]map[int]float64, len(fs)), size: make([]float64, len(fs)), age: make([]int, len(fs)),
		height: make([]float32, len(fs))}
	for i, f := range fs {
		l.size[i], l.height[i] = 1, f.height()
		for _, r := range f.by {
			if to := int(r.to); r.at < 1 && len(f.leaves) > 0 && len(fs[to].leaves) > 0 {
				l.relate(i, to, float64(1-r.at))
				l.relate(to, i, float64(1-r.at))
				l.next = append(l.next, l.pair(i, to))
			}
		}
	}
	heap.Init(&l.next)
	var out []joint
	for len(l.next) > 0 {
		p, _ := heap.Pop(&l.next).(pair)
		if p.ages != [2]int{l.age[p.a], l.age[p.b]} {
			continue
		}
		at := max(float32(1-p.common), l.height[p.a], l.height[p.b])
		out = append(out, joint{p.a, p.b, at})
		l.merge(p.a, p.b, at)
	}
	return out
}

// relate notes what a group has in common with another.
func (l *linking) relate(a, b int, common float64) {
	if l.common[a] == nil {
		l.common[a] = map[int]float64{}
	}
	l.common[a][b] = common
}

// pair is two groups as they are now.
func (l *linking) pair(a, b int) pair {
	a, b = min(a, b), max(a, b)
	return pair{a, b, l.common[a][b] / (l.size[a] * l.size[b]), [2]int{l.age[a], l.age[b]}}
}

// merge makes one group of two. The one with more relations takes in the other.
func (l *linking) merge(a, b int, at float32) {
	if len(l.common[a]) < len(l.common[b]) {
		a, b = b, a
	}
	delete(l.common[a], b)
	delete(l.common[b], a)
	for c, v := range l.common[b] {
		delete(l.common[c], b)
		l.common[a][c] += v
	}
	l.size[a] += l.size[b]
	l.height[a] = at
	l.age[a]++
	l.age[b] = -1
	l.common[b] = nil
	for c, v := range l.common[a] {
		l.common[c][a] = v
		heap.Push(&l.next, l.pair(a, c))
	}
}
