// Splitting a forest: the texts are in parts already, such as those of one customer each, and the groups are to stay
// inside them. The wordings and their distances are those of all texts, so nothing is measured again.

package grouping

import (
	"cmp"
	"slices"
)

// Share is how many texts with the wording of a leaf are in a part.
type Share struct {
	Part, Leaf, Texts int
}

// Split makes a forest of the texts that are in parts, and leaves out the others. A wording that is in several parts
// is a leaf in each of them. The leaves are in the order that the shares are put in, those of one part together.
func (f *Forest) Split(shares []Share) *Forest {
	slices.SortFunc(shares, func(a, b Share) int {
		return cmp.Or(cmp.Compare(a.Part, b.Part), cmp.Compare(a.Leaf, b.Leaf))
	})
	out := &Forest{Words: f.Words, b: f.b, joints: f.joints, Leaves: make([]*Leaf, len(shares))}
	for i, s := range shares {
		l := *f.Leaves[s.Leaf]
		l.Texts = s.Texts
		out.Leaves[i], out.Texts = &l, out.Texts+s.Texts
		if n := len(out.blocks); n > 0 && out.blocks[n-1].part == s.Part && out.blocks[n-1].family == l.family {
			out.blocks[n-1].n++
			continue
		}
		out.blocks = append(out.blocks, block{s.Part, l.family, i, 1})
	}
	return out
}
