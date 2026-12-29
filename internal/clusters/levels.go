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
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// mostLevel is the largest number of topics that is compared besides that of the view.
const mostLevel = 40

// Levels compares numbers of topics.
func (s *Service) Levels(ctx context.Context, sc scope.Scope, m *pb.GetClusterLevelsRequest) (*pb.ClusterLevels,
	error) {
	out := &pb.ClusterLevels{}
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		if len(x.g.topics) == 0 {
			return nil
		}
		out.Suggested = count(x.g.suggested)
		for _, t := range x.trials() {
			out.Trials = append(out.Trials, &pb.Trial{Topics: count(t.Topics), Separation: t.Separation})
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
		o := &sight{s: x.s, st: x.st, c: x.c, g: g, model: x.model, reading: x.reading, pins: x.pins}
		l := &pb.Level{Topics: count(len(g.topics))}
		for t, d := range g.topics {
			name, _, err := o.called(ctx, t)
			if err != nil {
				return err
			}
			l.Groups = append(l.Groups, &pb.Part{Id: o.topicID(t), Name: name, Documents: count(d.Texts)})
		}
		if before != nil {
			out.Flows = append(out.Flows, flows(len(out.Levels)-1, before, g)...)
		}
		out.Levels, before = append(out.Levels, l), g
	}
	return nil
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
	out := make([]*pb.Flow, 0, len(n))
	for k, texts := range n {
		out = append(out, &pb.Flow{Level: count(level), From: count(k[0]), To: count(k[1]), Documents: count(texts)})
	}
	slices.SortFunc(out, func(x, y *pb.Flow) int {
		return cmp.Or(cmp.Compare(x.From, y.From), cmp.Compare(x.To, y.To))
	})
	return out
}
