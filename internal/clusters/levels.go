// Numbers of topics compared. How clearly topics stand apart is measured for many numbers on a sample. For a few
// numbers around the one that somebody looks at, the topics are really made, and the documents that two topics of
// neighbouring numbers share say which topics split and which join.

package clusters

import (
	"cmp"
	"context"
	"math"
	"slices"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// mostLevel is the largest number of topics that is compared besides that of the view.
const mostLevel = 40

// mostLevels is how many levels of a tree are compared.
const mostLevels = 6

// Levels compares numbers of topics.
func (s *Service) Levels(ctx context.Context, sc scope.Scope, m *pb.GetClusterLevelsRequest) (*pb.ClusterLevels,
	error) {
	out := &pb.ClusterLevels{}
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		if len(x.g.topics) == 0 {
			return nil
		}
		if x.from.given() {
			return x.levelsOfTree(ctx, out)
		}
		out.Suggested = basic.Int32(x.g.suggested)
		for _, t := range x.trials() {
			out.Trials = append(out.Trials, &pb.Trial{Topics: basic.Int32(t.Topics), Separation: t.Separation})
		}
		return x.levels(ctx, out)
	})
	return out, err
}

// trials measures many numbers of topics, once for a corpus.
func (x *sight) trials() []grouping.Trial {
	if _, ok := x.c.trials[x.g.from]; !ok {
		x.c.trials[x.g.from] = grouping.Try(x.g.points, x.c.topicer)
	}
	return x.c.trials[x.g.from]
}

// levels makes the topics for the numbers around the one of the view, and says how they flow into each other.
func (x *sight) levels(ctx context.Context, out *pb.ClusterLevels) error {
	var before *grouped
	for _, n := range numbersAround(len(x.g.topics), len(x.g.points.Vectors)) {
		g := x.g
		if n != len(x.g.topics) {
			v := x.g.view
			v.topics = n
			var err error
			if g, err = x.group(ctx, v, x.g.from); err != nil {
				return err
			}
		}
		o := &sight{s: x.s, st: x.st, c: x.c, g: g, model: x.model, reading: x.reading, pins: x.pins, from: x.from,
			whole: x.whole}
		l := &pb.Level{Topics: basic.Int32(len(g.topics))}
		for t, d := range g.topics {
			name, _, err := o.called(ctx, t)
			if err != nil {
				return err
			}
			l.Groups = append(l.Groups, &pb.Part{Id: o.topicID(t), Name: name, Documents: basic.Int32(d.Texts)})
		}
		if before != nil {
			out.Flows = append(out.Flows, flows(len(out.Levels)-1, before, g)...)
		}
		out.Levels, before = append(out.Levels, l), g
	}
	return nil
}

// levelsOfTree says how the documents spread from one level of the tree to the next. A field has no levels.
func (x *sight) levelsOfTree(ctx context.Context, out *pb.ClusterLevels) error {
	deep := x.whole.labels[labelsKey(x.g.by, x.g.of)].levels(x.g.below())
	all := *x
	all.c = x.whole
	var before *split
	for level := 1; level <= min(deep, mostLevels); level++ {
		v := x.g.view
		v.level = level
		c, _, err := all.divided(ctx, v, true)
		if err != nil {
			return err
		}
		l := &pb.Level{Topics: basic.Int32(len(c.split.piles)), Level: basic.Int32(level)}
		for _, p := range c.split.piles {
			l.Groups = append(l.Groups, &pb.Part{Name: p.named(v.by), Documents: basic.Int32(p.n)})
		}
		if before != nil {
			out.Flows = append(out.Flows, before.flows(level-2, c.split)...)
		}
		out.Levels, before = append(out.Levels, l), c.split
	}
	return nil
}

// flows counts the documents that the groups of two levels share.
func (s *split) flows(level int, next *split) []*pb.Flow {
	n := map[[2]int]int{}
	for doc, a := range s.leaf {
		if b := next.leaf[doc]; a >= 0 && b >= 0 {
			n[[2]int{s.part[a], next.part[b]}]++
		}
	}
	return flowing(level, n)
}

// numbersAround are some numbers of topics below and above one, in order.
func numbersAround(n, points int) []int {
	out := []int{n}
	for _, by := range []float64{0.5, 0.75, 1.5, 2} {
		k := int(math.Round(float64(n) * by))
		if k >= 1 && k <= min(mostLevel, points) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// flows counts the documents that the topics of two groupings share. Both have the same patterns.
func flows(level int, a, b *grouped) []*pb.Flow {
	n := map[[2]int]int{}
	for i, p := range a.patterns {
		n[[2]int{a.topicOf[i], b.topicOf[i]}] += p.Texts
	}
	return flowing(level, n)
}

// flowing writes how many documents go from each group of a level to each of the next.
func flowing(level int, n map[[2]int]int) []*pb.Flow {
	out := make([]*pb.Flow, 0, len(n))
	for k, texts := range n {
		out = append(out, &pb.Flow{Level: basic.Int32(level), From: basic.Int32(k[0]), To: basic.Int32(k[1]),
			Documents: basic.Int32(texts)})
	}
	slices.SortFunc(out, func(x, y *pb.Flow) int {
		return cmp.Or(cmp.Compare(x.From, y.From), cmp.Compare(x.To, y.To))
	})
	return out
}
