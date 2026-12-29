// Drafting a tree without a language model: groups of texts that are alike, and groups inside each group.

package shape

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Groups drafts a tree by grouping again and again.
type Groups struct {
	Widest int     `json:"widest"` // the most subjects under one
	Split  int     `json:"split"`  // a subject with fewer documents is not divided
	Least  int     `json:"least"`  // the documents a subject needs
	Kin    float64 `json:"kin"`    // how alike the words of groups are that go under a broader subject together
}

// standardGroups are the parameters when none are set.
var standardGroups = Groups{Widest: 12, Split: 60, Least: 8, Kin: 0.15}

// Check refuses values that cannot work.
func (g Groups) Check() error {
	return errors.Join(atLeast("widest", g.Widest, 2), atLeast("split", g.Split, 4), atLeast("least", g.Least, 2),
		share("kin", g.Kin))
}

// Build drafts the tree.
func (g Groups) Build(ctx context.Context, c *Corpus, p Plan) ([]*Node, error) {
	all := make([]int, len(c.Texts))
	for i := range all {
		all[i] = i
	}
	return g.divide(ctx, c, all, 1, p.Depth)
}

// Tidy brings a draft into shape, whoever made it: the texts of a subject are also those of the subjects above it, and
// what is deeper than the plan allows goes. A text that is not there is a mistake of the algorithm.
func Tidy(top []*Node, texts, depth int) ([]*Node, error) {
	top = slices.DeleteFunc(top, func(n *Node) bool { return n == nil })
	for _, n := range top {
		under, err := Tidy(n.Under, texts, depth-1)
		if err != nil {
			return nil, err
		}
		n.Under = under
		for _, u := range under {
			n.Texts = append(n.Texts, u.Texts...)
		}
		slices.Sort(n.Texts)
		n.Texts = slices.Compact(n.Texts)
		if len(n.Texts) > 0 && (n.Texts[0] < 0 || n.Texts[len(n.Texts)-1] >= texts) {
			return nil, fmt.Errorf("a draft names a text that is not one of the %d", texts)
		}
		if depth <= 1 {
			n.Under = nil
		}
	}
	return top, nil
}

// fewTops is how many broad subjects there are at least before groups go under them.
const fewTops = 3

// divide makes the subjects under one with some texts. The first level is made of as few texts as can be grouped.
func (g Groups) divide(ctx context.Context, c *Corpus, of []int, level, depth int) ([]*Node, error) {
	most := min(g.Widest, len(of)/max(g.Least, 1))
	if level > depth || most < 2 || level > 1 && len(of) < g.Split {
		return nil, nil
	}
	got, err := c.Groups(ctx, of, most)
	if err != nil || len(got) < 2 {
		return nil, err
	}
	if level == 1 && depth > 1 {
		if kin := c.families(got, g.Kin); len(kin) >= fewTops && len(kin) < len(got) {
			return g.nodes(kin, func(family [][]int) ([]*Node, error) {
				if len(family) == 1 {
					return g.divide(ctx, c, family[0], 2, depth)
				}
				return g.under(ctx, c, family, 2, depth)
			})
		}
	}
	return g.under(ctx, c, got, level, depth)
}

// under makes a subject of each group, with narrower ones under it.
func (g Groups) under(ctx context.Context, c *Corpus, got [][]int, level, depth int) ([]*Node, error) {
	each := make([][][]int, len(got))
	for i, texts := range got {
		each[i] = [][]int{texts}
	}
	return g.nodes(each, func(one [][]int) ([]*Node, error) { return g.divide(ctx, c, one[0], level+1, depth) })
}

// nodes makes a subject of each family of groups. below makes what is under it.
func (g Groups) nodes(families [][][]int, below func([][]int) ([]*Node, error)) ([]*Node, error) {
	var out []*Node
	for _, f := range families {
		texts := slices.Concat(f...)
		if len(texts) < g.Least {
			continue
		}
		slices.Sort(texts)
		under, err := below(f)
		if err != nil {
			return nil, err
		}
		out = append(out, &Node{Texts: texts, Under: under})
	}
	if len(out) < 2 {
		return nil, nil
	}
	slices.SortStableFunc(out, func(a, b *Node) int { return len(b.Texts) - len(a.Texts) })
	return out, nil
}
