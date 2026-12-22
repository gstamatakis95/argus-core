// Everything a model says about named terms, as plain facts: for listing what follows about a term, and for what a
// change adds and takes away.

package engine

import (
	"cmp"
	"slices"
)

// The relations of facts that are not properties.
const (
	IsA        = "is_a"
	InstanceOf = "instance_of"
	SameAs     = "same_as"
)

// Fact is one relation between two named terms that follows. Every tells that it holds for every member of the
// subject with some member of the object, rather than between two individuals.
type Fact struct {
	Subject  string
	Relation string
	Object   string
	Every    bool
}

// Facts lists what follows between named terms, except that everything is itself and a thing.
func (m *Model) Facts() map[Fact]bool {
	out := map[Fact]bool{}
	for c := range m.el.subs {
		if name := m.k.concepts.name(int32(c)); !hidden(name) {
			m.classFacts(int32(c), name, out)
		}
	}
	for n := range m.rl.canon {
		if name := m.k.nodes.name(int32(n)); !hidden(name) && !m.k.literal[int32(n)] {
			m.nodeFacts(int32(n), name, out)
		}
	}
	return out
}

// classFacts adds the classes above c and what every c is linked to. A class that can have no member is below
// everything, so nothing is listed for it.
func (m *Model) classFacts(c int32, name string, out map[Fact]bool) {
	if m.el.has(c, bottomConcept) {
		return
	}
	for _, d := range m.el.subList[c] {
		if up := m.k.concepts.name(d); d != c && !hidden(up) {
			out[Fact{name, IsA, up, false}] = true
		}
	}
	for _, e := range m.el.succ[c] {
		r := m.k.roles.name(e.role)
		if hidden(r) {
			continue
		}
		for _, d := range m.el.subList[e.node] {
			if to := m.k.concepts.name(d); !hidden(to) {
				out[Fact{name, r, to, true}] = true
			}
		}
	}
}

// nodeFacts adds the classes, links and other names of an individual.
func (m *Model) nodeFacts(n int32, name string, out map[Fact]bool) {
	c := m.rl.canon[n]
	if c != n && !hidden(m.k.nodes.name(c)) {
		out[Fact{name, SameAs, m.k.nodes.name(c), false}] = true
	}
	for _, d := range m.rl.typeList[c] {
		if to := m.k.concepts.name(d); !hidden(to) {
			out[Fact{name, InstanceOf, to, false}] = true
		}
	}
	for _, e := range m.rl.out[c] {
		if r := m.k.roles.name(e.role); !hidden(r) && !hidden(m.k.nodes.name(e.node)) {
			out[Fact{name, r, m.k.nodes.name(e.node), false}] = true
		}
	}
}

// Missing lists the facts of a that b does not have, sorted.
func Missing(a, b map[Fact]bool) []Fact {
	var out []Fact
	for f := range a {
		if !b[f] {
			out = append(out, f)
		}
	}
	Sort(out)
	return out
}

// Sort orders facts by subject, relation and object.
func Sort(fs []Fact) {
	slices.SortFunc(fs, func(a, b Fact) int {
		return cmp.Or(cmp.Compare(a.Subject, b.Subject), cmp.Compare(a.Relation, b.Relation),
			cmp.Compare(a.Object, b.Object))
	})
}

// Conflict is a contradiction: the class that can have no member, or the individual at fault, and its proof.
type Conflict struct {
	Subject string
	Proof   *Proof
}

// Conflicts lists the contradictions of a base.
func (b *Base) Conflicts() []Conflict {
	p := &prover{m: b.Model, base: len(b.Statements), memo: map[atom]*Proof{}}
	var out []Conflict
	seen := map[string]bool{}
	add := func(subject string, proof *Proof) {
		if key := subject + "\x00" + sentence(proof.Conclusion); !seen[key] {
			seen[key] = true
			out = append(out, Conflict{Subject: subject, Proof: proof})
		}
	}
	for _, c := range b.Model.el.unsatisfiable() {
		if name := b.Model.k.concepts.name(c); !hidden(name) {
			add(name, p.prove(subAtom(c, bottomConcept)))
		}
	}
	for _, c := range b.Model.rl.clashes {
		add(b.Model.clashAt(c), p.contradiction(c))
	}
	return out
}

// clashAt names the individual a clash is about.
func (m *Model) clashAt(c clash) string {
	if len(c.premises) == 0 {
		return ""
	}
	switch a := c.premises[0]; a.kind {
	case atomSub:
		return m.k.concepts.name(a.a)
	case atomRel:
		return m.k.nodes.name(a.b)
	case atomType, atomSame:
		return m.k.nodes.name(a.a)
	}
	return ""
}
