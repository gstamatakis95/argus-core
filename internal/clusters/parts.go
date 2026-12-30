// A corpus in parts. When the groups are there already, or when somebody looks inside one of them, the documents are
// split into parts first, and the patterns and topics are found in those. The parts share the wordings and their
// distances with the whole corpus, so that nothing is compared again.

package clusters

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
)

// mostParts is how many ways to split a corpus are kept.
const mostParts = 8

// inside is one group that somebody looks into.
type inside struct {
	by    pb.By
	of    string
	label string
	on    bool
}

// piled is a group of documents that is there already.
type piled struct {
	Label
	rest pb.Rest
	n    int
}

// split is a corpus of the documents in some groups.
type split struct {
	whole *corpus
	was   []int // the leaf of the whole corpus that each leaf is a part of
	leaf  []int // of each document, -1 for one that is not in it
	part  []int // the group of each leaf
	piles []piled
}

// divided is the corpus of the documents that a view is about: all of them, or those inside a group, in parts when by
// names groups that are there already. level counts from the group that the view is inside of. The reading is not nil
// while labels are still being read.
func (x *sight) divided(ctx context.Context, v view, given bool) (*corpus, *pb.Reading, error) {
	var in, by *labelled
	var err error
	key := ""
	if v.inside.on {
		if in, err = x.labels(ctx, v.inside.by, v.inside.of); err != nil {
			return nil, nil, err
		}
		if v.inside.label != "" && len(in.path(v.inside.label)) == 0 {
			return nil, nil, fault.NotFound("there is no group %s any more", v.inside.label)
		}
		key = fmt.Sprintf("%v %s", v.inside, in.version())
	}
	if given {
		if by, err = x.labels(ctx, v.by, v.of); err != nil {
			return nil, nil, err
		}
		key += fmt.Sprintf(" by %v %d %s", v.by, v.level, by.version())
	}
	var reading *pb.Reading
	for _, l := range []*labelled{in, by} {
		if l != nil && !l.done && (reading == nil || basic.Int32(len(l.in)) < reading.Done) {
			reading = &pb.Reading{Done: basic.Int32(min(len(l.in), len(x.c.at))), Total: basic.Int32(len(x.c.at))}
		}
	}
	if c := x.c.parts[key]; c != nil {
		return c, reading, nil
	}
	of, piles := pilesBy(by, v)
	c := x.c.divide(sorter(in, v.inside), of, piles)
	if len(x.c.parts) >= mostParts {
		clear(x.c.parts)
	}
	x.c.parts[key] = c
	return c, reading, nil
}

// sorter tells which documents are inside a group. Without labels all are.
func sorter(l *labelled, v inside) func(doc string) bool {
	if l == nil {
		return func(string) bool { return true }
	}
	within := make([]bool, len(l.names))
	for i, name := range l.names {
		p := l.path(name)
		within[i] = v.label == "" && len(p) == 0 || v.label != "" && slices.Contains(p, v.label)
	}
	return func(doc string) bool {
		n, ok := l.labelOf(doc)
		if n < 0 {
			return ok && v.label == ""
		}
		return within[n]
	}
}

// piler tells which group a document is in, and all groups. ok is false for a document that is not known yet.
type piler func(doc string) (group int, ok bool)

// pilesBy makes the groups of labels at the level of a view. The first group is that of the documents without a label.
// Without labels there is one group.
func pilesBy(l *labelled, v view) (piler, []piled) {
	if l == nil {
		return func(string) (int, bool) { return 0, true }, []piled{{}}
	}
	level := max(1, v.level) + len(l.path(v.below()))
	out, at := []piled{{rest: pb.Rest_REST_NONE}}, map[string]int{}
	group := make([]int, len(l.names))
	for i, name := range l.names {
		p := l.path(name)
		if len(p) == 0 {
			continue
		}
		label := p[min(len(p), level)-1]
		if _, ok := at[label]; !ok {
			at[label] = len(out)
			out = append(out, piled{Label: l.group(label)})
		}
		group[i] = at[label]
	}
	return func(doc string) (int, bool) {
		n, ok := l.labelOf(doc)
		if n < 0 {
			return 0, ok
		}
		return group[n], true
	}, out
}

// divide makes the corpus of the documents that are wanted, a part for each of their groups.
func (c *corpus) divide(wanted func(doc string) bool, of piler, piles []piled) *corpus {
	in := make([]int, len(c.docs))
	for i, d := range c.docs {
		in[i] = -1
		if d.id == "" || !wanted(d.id) {
			continue
		}
		if g, ok := of(d.id); ok {
			in[i] = g
			piles[g].n++
		}
	}
	to, piles := ordered(piles)
	shares := map[[2]int]int{}
	for i, g := range in {
		if g >= 0 {
			in[i] = to[g]
			shares[[2]int{to[g], c.forest.Of[c.docs[i].wording]}]++
		}
	}
	all := make([]grouping.Share, 0, len(shares))
	for k, n := range shares {
		all = append(all, grouping.Share{Part: k[0], Leaf: k[1], Texts: n})
	}
	out := *c
	f := c.forest.Split(all)
	s := &split{whole: c, was: make([]int, len(all)), leaf: in, part: make([]int, len(all)), piles: piles}
	for i, x := range all {
		s.was[i], s.part[i] = x.Leaf, x.Part
		shares[[2]int{x.Part, x.Leaf}] = i
	}
	for i, g := range in {
		if g >= 0 {
			in[i] = shares[[2]int{g, c.forest.Of[c.docs[i].wording]}]
		}
	}
	out.split = s
	out.plant(f)
	return &out
}

// ordered puts the largest group first and what is left over last. Groups beyond the most that there may be are put
// together as others. to is the new place of each group, and empty groups have none.
func ordered(all []piled) (to []int, out []piled) {
	order := make([]int, 0, len(all))
	for i, p := range all {
		if p.n > 0 {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(all[a].rest, all[b].rest), cmp.Compare(all[b].n, all[a].n),
			cmp.Compare(all[a].Name, all[b].Name), cmp.Compare(all[a].ID, all[b].ID))
	})
	to = make([]int, len(all))
	for _, i := range order {
		if len(order) > mostTopics && all[i].rest == 0 && len(out) >= mostTopics-2 {
			if len(out) == mostTopics-2 {
				out = append(out, piled{rest: pb.Rest_REST_OTHERS})
			}
			to[i] = len(out) - 1
			out[to[i]].n += all[i].n
			continue
		}
		to[i] = len(out)
		out = append(out, all[i])
	}
	return to, out
}

// count is how many documents are grouped.
func (c *corpus) count() int {
	if c.split != nil {
		return c.forest.Texts
	}
	return len(c.at)
}

// doc is the place of a document that is grouped.
func (c *corpus) doc(id string) (int, bool) {
	i, ok := c.at[id]
	return i, ok && c.leaf(i) >= 0
}

// restOf is what a label is when it is empty: that of the documents that have none.
func restOf(label string) pb.Rest {
	if label == "" {
		return pb.Rest_REST_NONE
	}
	return pb.Rest_REST_UNSPECIFIED
}

// below is the subject that a view by subjects is inside of, when both are of one tree.
func (v view) below() string {
	if v.inside.on && v.inside.by == v.by && v.inside.of == v.of {
		return v.inside.label
	}
	return ""
}

// named is what a group is called.
func (p piled) named(by pb.By) string {
	switch {
	case p.rest == pb.Rest_REST_OTHERS:
		return "All others"
	case p.rest == pb.Rest_REST_NONE && by == pb.By_BY_SUBJECT:
		return "In no subject"
	case p.rest == pb.Rest_REST_NONE && by == pb.By_BY_LABEL:
		return "No label fits"
	case p.rest == pb.Rest_REST_NONE:
		return "No value"
	}
	return p.Name
}
