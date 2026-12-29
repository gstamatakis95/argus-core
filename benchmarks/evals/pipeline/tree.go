// A taxonomy grown as the service grows it, without a database: drafted from texts, named, and its subjects ready for
// filing.

package pipeline

import (
	"context"
	"slices"
	"strconv"

	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

// Grown is a drafted tree. Broad and Narrow are the subjects that each text of the draft is under at the top and at the
// lowest level, as places in Tree.Subjects counted from 1, and 0 for a text under none. Docs is how many texts each
// subject has.
type Grown struct {
	Tree          *shape.Tree
	Broad, Narrow []int
	Docs          []int
}

// GrowTree drafts a tree from texts with the algorithms of the environment.
func GrowTree(ctx context.Context, env *Env, tools shape.Tools, plan shape.Plan, ts []shape.Text) (*Grown, error) {
	c := shape.NewCorpus(ts, nil, tools.Group)
	build, err := shape.Builders.Build(tools, env.Algorithms[shape.Builders.Name()], nil)
	if err != nil {
		return nil, err
	}
	name, err := shape.Namers.Build(tools, env.Algorithms[shape.Namers.Name()], nil)
	if err != nil {
		return nil, err
	}
	top, err := build.Build(ctx, c, plan)
	if err != nil {
		return nil, err
	}
	if top, err = shape.Tidy(top, len(ts), plan.Depth); err != nil {
		return nil, err
	}
	if err := name.Name(ctx, c, plan, top); err != nil {
		return nil, err
	}
	g := &Grown{Broad: make([]int, len(ts)), Narrow: make([]int, len(ts))}
	subjects := g.plant(c, "", top, 0, nil)
	g.Tree = shape.NewTree(plan, subjects, c.Common, shape.FloorOf(c, top))
	return g, nil
}

// plant adds subjects under one to a list, each before those under it.
func (g *Grown) plant(c *shape.Corpus, parent string, ns []*shape.Node, level int, to []shape.Subject) []shape.Subject {
	for _, n := range ns {
		id := strconv.Itoa(len(to) + 1)
		x := shape.Subject{ID: id, Parent: parent, Label: n.Label, Definition: n.Definition, Others: n.Others}
		if len(n.Texts) > 0 {
			x.Words = shape.ProfileIn(c, n.Texts)
		}
		to = append(to, x)
		g.Docs = append(g.Docs, len(n.Texts))
		for _, t := range n.Texts {
			if level == 0 {
				g.Broad[t] = len(to)
			}
			g.Narrow[t] = len(to)
		}
		to = g.plant(c, id, n.Under, level+1, to)
	}
	return to
}

// learnFrom is how many texts a subject learns its words from at least.
const learnFrom = 5

// Learn files texts and has the subjects learn from what is under them now, as the service does: only those that have
// at least twice the texts they learned from.
func (g *Grown) Learn(ctx context.Context, filer shape.Filer, ts []shape.Text) error {
	places, err := filer.File(ctx, g.Tree, ts)
	if err != nil {
		return err
	}
	under := make([][]shape.Bag, len(g.Tree.Subjects))
	for i, ps := range places {
		in := map[int]bool{}
		for _, p := range ps {
			for at, ok := g.Tree.Get(p.Subject); ok; at, ok = g.Tree.Get(at.Parent) {
				n, _ := strconv.Atoi(at.ID)
				in[n-1] = true
			}
		}
		for n := range in {
			under[n] = append(under[n], shape.BagOf(ts[i]))
		}
	}
	subjects := slices.Clone(g.Tree.Subjects)
	for i, bs := range under {
		if len(bs) >= max(learnFrom, 2*g.Docs[i]) {
			subjects[i].Words, g.Docs[i] = shape.ProfileOf(bs, g.Tree.Common), len(bs)
		}
	}
	g.Tree = shape.NewTree(g.Tree.Plan, subjects, g.Tree.Common, g.Tree.Floor)
	return nil
}

// Placed are the subjects that places put a text under first, at the top and where it is filed, as in Grown. ok is
// false for a text that fits nowhere.
func (g *Grown) Placed(ps []shape.Place) (broad, narrow int, ok bool) {
	if len(ps) == 0 {
		return 0, 0, false
	}
	at, _ := g.Tree.Get(ps[0].Subject)
	narrow, _ = strconv.Atoi(at.ID)
	for at.Parent != "" {
		at, _ = g.Tree.Get(at.Parent)
	}
	broad, _ = strconv.Atoi(at.ID)
	return broad, narrow, true
}
