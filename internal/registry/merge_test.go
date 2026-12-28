// A merge keeps disjointness symmetric and free of contradictions, moves keys, and is undone completely.

package registry

import (
	"fmt"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// folded applies ops as the seed.
func folded(t *testing.T, ops ...Op) *Ontology {
	t.Helper()
	o := New()
	for _, op := range ops {
		if _, err := o.Apply(op, "seed"); err != nil {
			t.Fatal(op, err)
		}
	}
	return o
}

// class is an op that adds a class labelled like its id.
func class(id, parent string) Op {
	return Op{"op": "add_class", "id": id, "label": "label " + id, "parent": parent}
}

// disjoint is an op that makes two classes disjoint.
func disjoint(a, b string) Op { return Op{"op": "set_disjoint", "a": a, "b": b} }

// mergedAndBack merges a into b, checks the TBox, undoes the merge and checks that all is as before. It returns the
// merged ontology.
func mergedAndBack(t *testing.T, o *Ontology) *Ontology {
	t.Helper()
	before := o.Copy()
	inv, err := o.Apply(Op{"op": "merge", "source": "a", "target": "b"}, "seed")
	require(t, err == nil, "merge", err)
	check(t, len(checkTBox(o)) == 0, "violations", checkTBox(o))
	merged := o.Copy()
	_, err = o.Apply(inv, "seed")
	require(t, err == nil && sameOntology(before, o), "undone merge", o.ToDict())
	return merged
}

// TestMergeKeepsDisjointnessWhole merges a into b with other classes disjoint with a, b or both.
func TestMergeKeepsDisjointnessWhole(t *testing.T) {
	a, b, c := class("a", ""), class("b", ""), class("c", "")
	cases := map[string]struct {
		ops  []Op
		b, c string
	}{
		"both sides":      {[]Op{a, b, c, disjoint("a", "c")}, "[c]", "[b]"},
		"no duplicate":    {[]Op{a, b, c, disjoint("a", "c"), disjoint("b", "c")}, "[c]", "[b]"},
		"c below b":       {[]Op{a, b, class("c", "b"), disjoint("a", "c")}, "[]", "[]"},
		"c above b":       {[]Op{a, c, class("b", "c"), disjoint("a", "c")}, "[]", "[]"},
		"with each other": {[]Op{a, b, c, disjoint("a", "b")}, "[]", "[]"},
		"c far below a":   {[]Op{a, class("m", "a"), class("c", "m"), b, disjoint("b", "c")}, "[]", "[]"},
		"c and b's parent": {[]Op{a, class("c", "a"), class("p", ""), class("b", "p"), disjoint("p", "c")}, "[]",
			"[]"},
	}
	for name, x := range cases {
		o := mergedAndBack(t, folded(t, x.ops...))
		got := fmt.Sprint(o.Classes["b"].DisjointWith, o.Classes["c"].DisjointWith)
		check(t, got == x.b+" "+x.c, name, got)
	}
}

// TestMergeMovesTheKey merges the property that identifies a class into another one.
func TestMergeMovesTheKey(t *testing.T) {
	prop := func(id, kind, rng string) Op {
		return Op{"op": "add_property", "id": id, "label": "label " + id, "kind": kind, "domain": "k", "range": rng}
	}
	for want, target := range map[string]Op{"b": prop("b", "data", "string"), "": prop("b", "object", "k")} {
		o := mergedAndBack(t, folded(t, class("k", ""), prop("a", "data", "string"), target,
			Op{"op": "set_key", "target": "k", "property": "a"}))
		check(t, basic.Deref(o.Classes["k"].Key) == want, "key", basic.Deref(o.Classes["k"].Key))
	}
}
