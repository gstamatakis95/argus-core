// Atoms and derivations: every fact the reasoner holds is an atom, and the first way it was derived is kept so
// that proofs can be rebuilt. First derivations only use atoms derived before them, so proofs never loop.

package engine

type atomKind uint8

const (
	atomSub atomKind = iota + 1
	atomLink
	atomType
	atomRel
	atomSame
)

type atom struct {
	kind atomKind
	a    int32
	b    int32
	c    int32
}

type derivation struct {
	rule     string
	premises []atom
	src      []int32
}

// subAtom is c ⊑ d.
func subAtom(c, d int32) atom {
	return atom{kind: atomSub, a: c, b: d}
}

// linkAtom is c ⊑ ∃r.d.
func linkAtom(r, c, d int32) atom {
	return atom{kind: atomLink, a: r, b: c, c: d}
}

// typeAtom is n : c.
func typeAtom(n, c int32) atom {
	return atom{kind: atomType, a: n, b: c}
}

// relAtom is r(s, o).
func relAtom(r, s, o int32) atom {
	return atom{kind: atomRel, a: r, b: s, c: o}
}

// sameAtom is a = b, with the smaller number first.
func sameAtom(a, b int32) atom {
	if b < a {
		a, b = b, a
	}
	return atom{kind: atomSame, a: a, b: b}
}

// by builds a derivation from a rule, its premises and the statements it used directly.
func by(rule string, src int32, premises ...atom) derivation {
	d := derivation{rule: rule, premises: premises}
	if src >= 0 {
		d.src = []int32{src}
	}
	return d
}
