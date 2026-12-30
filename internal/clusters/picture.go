// The map of the clusters. Topics are placed by what they mean, the patterns of a topic by what their usual documents
// mean, and the documents of a pattern by their wording. Only the largest are placed, so the picture is small however
// many documents there are.

package clusters

import (
	"context"
	"slices"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

const (
	insideTopic = 30  // patterns of each topic when all topics are placed
	mostSpots   = 120 // patterns of a topic that is looked at alone
	mostLoose   = 80  // its documents in no pattern
	mostDots    = 200 // wordings of a pattern
)

// Map places clusters on a plane.
func (s *Service) Map(ctx context.Context, sc scope.Scope, m *pb.GetClusterMapRequest) (*pb.ClusterMap, error) {
	out := &pb.ClusterMap{}
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		out.View = x.g.message()
		p, err := x.pictured(ctx)
		if err != nil {
			return err
		}
		if m.Id == "" {
			return p.topics(ctx, out)
		}
		kind, i, err := x.find(m.Id)
		if err != nil {
			return err
		}
		if kind == pb.Kind_KIND_TOPIC {
			return p.topic(ctx, i, out)
		}
		return p.pattern(ctx, i, out)
	})
	return out, err
}

// picture is a grouped corpus that is being drawn.
type picture struct {
	*sight
	placer grouping.Placer
	lately []int // of each pattern, the documents that came lately
}

// pictured starts a picture.
func (x *sight) pictured(ctx context.Context) (*picture, error) {
	how, err := grouping.Plane.Build(struct{}{}, kset.Algorithm(ctx, grouping.Plane.Name()), nil)
	if err != nil {
		return nil, err
	}
	p := &picture{x, how, make([]int, len(x.g.patterns))}
	since := time.Now().Add(-usually).UnixMicro()
	for i, d := range x.c.docs {
		if d.taken >= since && x.c.leaf(i) >= 0 {
			p.lately[x.holding(pb.Kind_KIND_PATTERN, i)]++
		}
	}
	return p, nil
}

// inTopics are the patterns that are large enough to be listed, by topic, the largest first, and the others.
func (p *picture) inTopics() (listed, loose [][]int) {
	listed, loose = make([][]int, len(p.g.topics)), make([][]int, len(p.g.topics))
	for i, x := range p.g.patterns {
		t := p.g.topicOf[i]
		if x.Texts >= p.g.minSize {
			listed[t] = append(listed[t], i)
		} else {
			loose[t] = append(loose[t], i)
		}
	}
	return listed, loose
}

// vectors are those of the usual documents of some patterns. One that the model has yet to read has that of the topic.
func (p *picture) vectors(patterns []int) []grouping.Vector {
	out := make([]grouping.Vector, len(patterns))
	for k, i := range patterns {
		if out[k] = p.g.points.Vectors[p.c.pointOf[p.g.patterns[i].Medoid]]; out[k].Empty() {
			out[k] = grouping.Dense(p.g.topics[p.g.topicOf[i]].Centre)
		}
	}
	return out
}

// place finds the places of patterns.
func (p *picture) place(patterns []int) []grouping.At {
	return p.placer.Place(grouping.Apart(p.vectors(patterns), p.g.points.Dims))
}

// spots writes patterns with their places.
func (p *picture) spots(patterns []int, at []grouping.At) []*pb.Spot {
	out := make([]*pb.Spot, len(patterns))
	for k, i := range patterns {
		x := p.g.patterns[i]
		out[k] = &pb.Spot{Id: p.patternID(i), Kind: pb.Kind_KIND_PATTERN, Name: p.g.lines[i].Name,
			Documents: basic.Int32(x.Texts), X: at[k].X, Y: at[k].Y, Measures: measures(x.Measures),
			PinId: p.pinOf(pb.Kind_KIND_PATTERN, i), Lately: basic.Int32(p.lately[i])}
	}
	return out
}

// topics places all topics, each with its largest patterns.
func (p *picture) topics(ctx context.Context, out *pb.ClusterMap) error {
	centres := make([]grouping.Vector, len(p.g.topics))
	lately := make([]int, len(p.g.topics))
	for t, x := range p.g.topics {
		centres[t] = grouping.Dense(x.Centre)
	}
	for i, n := range p.lately {
		lately[p.g.topicOf[i]] += n
	}
	apart := grouping.Apart(centres, p.g.points.Dims)
	at := p.placer.Place(apart)
	out.Apart = halfOf(apart)
	listed, _ := p.inTopics()
	var named []int
	for t := range listed {
		listed[t] = listed[t][:min(len(listed[t]), insideTopic)]
		named = append(named, listed[t]...)
	}
	if _, err := p.lines(ctx, named); err != nil {
		return err
	}
	for t, x := range p.g.topics {
		name, _, err := p.called(ctx, t)
		if err != nil {
			return err
		}
		out.Spots = append(out.Spots, &pb.Spot{Id: p.topicID(t), Kind: pb.Kind_KIND_TOPIC, Name: name,
			Documents: basic.Int32(x.Texts), X: at[t].X, Y: at[t].Y, Measures: measures(x.Measures),
			PinId: p.pinOf(pb.Kind_KIND_TOPIC, t), Lately: basic.Int32(lately[t]), Patterns: p.spots(listed[t],
				p.place(listed[t]))})
	}
	return nil
}

// halfOf are the distances above the diagonal, row by row.
func halfOf(apart [][]float64) []float64 {
	var out []float64
	for i := range apart {
		out = append(out, apart[i][i+1:]...)
	}
	return out
}

// topic places the patterns of a topic, and some of its documents that are in none.
func (p *picture) topic(ctx context.Context, t int, out *pb.ClusterMap) error {
	all, others := p.inTopics()
	listed, loose := all[t], evenly(others[t], mostLoose)
	out.MoreSpots = basic.Int32(max(0, len(listed)-mostSpots))
	listed = listed[:min(len(listed), mostSpots)]
	if _, err := p.lines(ctx, listed); err != nil {
		return err
	}
	both := slices.Concat(listed, loose)
	apart := grouping.Apart(p.vectors(both), p.g.points.Dims)
	at := p.placer.Place(apart)
	out.Spots = p.spots(listed, at)
	inner := make([][]float64, len(listed))
	for i := range inner {
		inner[i] = apart[i][:len(listed)]
	}
	out.Apart = halfOf(inner)
	vectors := p.vectors(loose)
	for k, i := range loose {
		a := at[len(listed)+k]
		out.Dots = append(out.Dots, &pb.Dot{Id: p.c.central(p.g.patterns[i]), X: a.X, Y: a.Y,
			Far: max(0, 1-vectors[k].Dot(p.g.topics[t].Centre)), Documents: basic.Int32(p.g.patterns[i].Texts)})
	}
	return p.titled(ctx, out.Dots)
}

// pattern places the wordings of a pattern.
func (p *picture) pattern(ctx context.Context, i int, out *pb.ClusterMap) error {
	x := p.g.patterns[i]
	leaves := evenly(x.Leaves, mostDots)
	apart := make([][]float64, len(leaves))
	for a := range leaves {
		apart[a] = make([]float64, len(leaves))
		for b := range a {
			apart[a][b] = p.c.forest.Between(leaves[a], leaves[b])
			apart[b][a] = apart[a][b]
		}
	}
	at := p.placer.Place(apart)
	for k, l := range leaves {
		out.Dots = append(out.Dots, &pb.Dot{Id: p.c.docs[p.c.newest[l]].id, X: at[k].X, Y: at[k].Y,
			Far: p.c.forest.Between(x.Medoid, l), Documents: basic.Int32(p.c.forest.Leaves[l].Texts)})
	}
	return p.titled(ctx, out.Dots)
}

// titled gives dots the names of their documents.
func (p *picture) titled(ctx context.Context, dots []*pb.Dot) error {
	ids := make([]string, len(dots))
	for i, d := range dots {
		ids[i] = d.Id
	}
	about, err := p.s.Docs.Documents(ctx, ids)
	if err != nil {
		return err
	}
	for _, d := range dots {
		doc := about[d.Id]
		d.Title = doc.Name()
	}
	return nil
}

// evenly takes at most n of some values, from all over them.
func evenly(in []int, n int) []int {
	if len(in) <= n {
		return in
	}
	out := make([]int, n)
	for i := range out {
		out[i] = in[i*len(in)/n]
	}
	return out
}
