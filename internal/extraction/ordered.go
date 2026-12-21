// Python's collections as the reference uses them: a Counter that remembers insertion order (most_common breaks ties
// by it), sets with sorted views, and the union-find with an orientation bit per member that discovery and
// consensus merge with. Results depend on these orders, so they are kept exactly.

package extraction

import (
	"cmp"
	"slices"
)

// counter is an insertion-ordered Counter.
type counter[K comparable] struct {
	keys []K
	n    map[K]float64
}

// newCounter makes an empty counter.
func newCounter[K comparable]() *counter[K] {
	return &counter[K]{n: map[K]float64{}}
}

// add adds to a key's count, inserting it when new (also with zero, as c[k] += 0 does).
func (c *counter[K]) add(k K, v float64) {
	if _, ok := c.n[k]; !ok {
		c.keys = append(c.keys, k)
	}
	c.n[k] += v
}

// setDefault inserts a key with zero when it is not there.
func (c *counter[K]) setDefault(k K) {
	c.add(k, 0)
}

// get is a key's count, zero when absent.
func (c *counter[K]) get(k K) float64 {
	if c == nil {
		return 0
	}
	return c.n[k]
}

// has tells whether a key is present.
func (c *counter[K]) has(k K) bool {
	if c == nil {
		return false
	}
	_, ok := c.n[k]
	return ok
}

// size is the number of keys.
func (c *counter[K]) size() int {
	if c == nil {
		return 0
	}
	return len(c.keys)
}

// total is the sum of the counts.
func (c *counter[K]) total() float64 {
	t := 0.0
	if c == nil {
		return t
	}
	for _, k := range c.keys {
		t += c.n[k]
	}
	return t
}

// top is most_common(1): the first key with the highest count; false when empty.
func (c *counter[K]) top() (K, float64, bool) {
	var best K
	if c.size() == 0 {
		return best, 0, false
	}
	bv := 0.0
	for i, k := range c.keys {
		if i == 0 || c.n[k] > bv {
			best, bv = k, c.n[k]
		}
	}
	return best, bv, true
}

// plus is Counter addition into c: positive results only, as Python's + keeps.
func (c *counter[K]) plus(o *counter[K]) {
	if o == nil {
		return
	}
	for _, k := range o.keys {
		c.add(k, o.n[k])
	}
	var keep []K
	for _, k := range c.keys {
		if c.n[k] > 0 {
			keep = append(keep, k)
		} else {
			delete(c.n, k)
		}
	}
	c.keys = keep
}

// update adds every count of o, keeping zeros (Counter.update).
func (c *counter[K]) update(o *counter[K]) {
	if o == nil {
		return
	}
	for _, k := range o.keys {
		c.add(k, o.n[k])
	}
}

// asMap is the counts as whole numbers, for a report.
func (c *counter[K]) asMap() map[K]int {
	out := map[K]int{}
	for _, k := range c.keys {
		out[k] = int(c.n[k])
	}
	return out
}

// clone copies a counter.
func (c *counter[K]) clone() *counter[K] {
	out := newCounter[K]()
	if c != nil {
		out.update(c)
	}
	return out
}

// sortedKeys returns the keys of a string-keyed map in order.
func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	out := make([]K, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// strset is a set of strings.
type strset map[string]bool

// sorted lists the set in order.
func (s strset) sorted() []string {
	return sortedKeys(s)
}

// union adds every member of o.
func (s strset) union(o strset) {
	for k := range o {
		s[k] = true
	}
}

// inter counts the members both sets have.
func (s strset) inter(o strset) int {
	n := 0
	for k := range s {
		if o[k] {
			n++
		}
	}
	return n
}

// and is the intersection of two sets.
func (s strset) and(o strset) strset {
	out := strset{}
	for k := range s {
		if o[k] {
			out[k] = true
		}
	}
	return out
}

// subset tells whether every member of s is in o.
func (s strset) subset(o strset) bool {
	for k := range s {
		if !o[k] {
			return false
		}
	}
	return true
}

// clone copies a set.
func (s strset) clone() strset {
	out := strset{}
	out.union(s)
	return out
}

// members is one group of a union-find: members in insertion order, each with its orientation.
type members[K comparable] struct {
	keys []K
	flip map[K]bool
}

// groups is a union-find with an orientation bit per member, so inverse predicates can be merged. With perView
// set, a group never holds two members of one reading.
type groups[K comparable] struct {
	root    map[K]K
	order   []K
	mem     map[K]*members[K]
	viewOf  func(K) int
	perView bool
}

// newGroups makes an empty union-find.
func newGroups[K comparable]() *groups[K] {
	return &groups[K]{root: map[K]K{}, mem: map[K]*members[K]{}}
}

// add adds a key as its own group, unless it is there.
func (g *groups[K]) add(k K) {
	if _, ok := g.root[k]; ok {
		return
	}
	g.root[k] = k
	g.order = append(g.order, k)
	g.mem[k] = &members[K]{keys: []K{k}, flip: map[K]bool{k: false}}
}

// same tells whether two keys are in one group.
func (g *groups[K]) same(a, b K) bool {
	return g.root[a] == g.root[b]
}

// union joins the groups of a and b; flip says b reads in the other direction. False when nothing changed.
func (g *groups[K]) union(a, b K, flip bool) bool {
	ra, rb := g.root[a], g.root[b]
	if ra == rb {
		return false
	}
	ma, mb := g.mem[ra], g.mem[rb]
	if g.perView && g.sharesView(ma, mb) {
		return false
	}
	rel := ma.flip[a] != mb.flip[b] != flip
	for _, m := range mb.keys {
		ma.keys = append(ma.keys, m)
		ma.flip[m] = mb.flip[m] != rel
		g.root[m] = ra
	}
	delete(g.mem, rb)
	g.order = slices.DeleteFunc(g.order, func(k K) bool { return k == rb })
	return true
}

// sharesView tells whether two groups hold members of one reading.
func (g *groups[K]) sharesView(a, b *members[K]) bool {
	seen := map[int]bool{}
	for _, k := range a.keys {
		seen[g.viewOf(k)] = true
	}
	for _, k := range b.keys {
		if seen[g.viewOf(k)] {
			return true
		}
	}
	return false
}

// each lists the groups in insertion order of their roots.
func (g *groups[K]) each() []*members[K] {
	out := make([]*members[K], len(g.order))
	for i, r := range g.order {
		out[i] = g.mem[r]
	}
	return out
}

// roots lists the roots in order.
func (g *groups[K]) roots() []K {
	return slices.Clone(g.order)
}
