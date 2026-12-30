// What the groups of documents come from. Each source is behind one interface: meaning and words find topics that
// nobody named, a field and a taxonomy have groups already. Another source is one more entry in sourcesOf, or one more
// of the Labels that a host gives the service.

package clusters

import (
	"context"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// source is something that documents are grouped by.
type source interface {
	// by names it.
	by() pb.By
	// about says what can be chosen of it in the scope of the context, and what is missing when nothing can.
	about(ctx context.Context) (*pb.Source, error)
	// given tells whether the groups are there already, so that the corpus is split into them.
	given() bool
	// vectors is what the documents are compared by: meaning or words.
	vectors() pb.By
	// topics gives every point its topic, and says how many there are.
	topics(ctx context.Context, x *sight, g *grouped) (of []int, n int, err error)
}

// sourcesOf are the sources there are, the ones that fit best first. meaning tells whether a model is set up.
func (s *Service) sourcesOf(meaning bool) []source {
	measured := pb.By_BY_WORDS
	if meaning {
		measured = pb.By_BY_MEANING
	}
	var out []source
	for _, l := range s.Labels {
		if l.By() == pb.By_BY_SUBJECT {
			out = append(out, labelsSource{l, measured})
		}
	}
	out = append(out, vectorSource{pb.By_BY_MEANING, meaning}, vectorSource{pb.By_BY_WORDS, true})
	for _, l := range s.Labels {
		if l.By() != pb.By_BY_SUBJECT {
			out = append(out, labelsSource{l, measured})
		}
	}
	return out
}

// sourceOf finds the source that a view names, nil when there is none.
func (s *Service) sourceOf(by pb.By, meaning bool) source {
	for _, x := range s.sourcesOf(meaning) {
		if x.by() == by {
			return x
		}
	}
	return nil
}

// mostly is the part of the documents that a taxonomy has to have filed to be what the topics come from by itself.
const mostly = 0.5

// usual fills in the subjects of a taxonomy where a view leaves open what the topics come from. It stays as it is when
// it names a number of topics or a group to look inside, and when no taxonomy has most of the documents.
func (s *Service) usual(ctx context.Context, m *pb.View) (*pb.View, error) {
	if m.GetBy() != pb.By_BY_UNSPECIFIED || m.GetTopics() != 0 || m.GetInside() != nil {
		return m, nil
	}
	for _, l := range s.Labels {
		if l.By() != pb.By_BY_SUBJECT {
			continue
		}
		all, err := l.Choices(ctx)
		if err != nil || len(all) == 0 || all[0].Share < mostly {
			return m, err
		}
		return &pb.View{By: pb.By_BY_SUBJECT, Of: all[0].Of, Level: m.GetLevel(), Distance: m.GetDistance(),
			MinSize: m.GetMinSize()}, nil
	}
	return m, nil
}

// Sources says what the documents of a scope can be grouped by.
func (s *Service) Sources(ctx context.Context, sc scope.Scope) (*pb.ListClusterSourcesResponse, error) {
	ctx, _, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	_, model, err := s.model(ctx)
	if err != nil {
		return nil, err
	}
	out := &pb.ListClusterSourcesResponse{}
	for _, x := range s.sourcesOf(model != "") {
		one, err := x.about(ctx)
		if err != nil {
			return nil, err
		}
		out.Sources = append(out.Sources, one)
	}
	return out, nil
}

// vectorSource finds topics among vectors of the documents.
type vectorSource struct {
	from  pb.By
	ready bool
}

// by is meaning or words.
func (f vectorSource) by() pb.By { return f.from }

// vectors is the same.
func (f vectorSource) vectors() pb.By { return f.from }

// given is false: the topics have to be found.
func (vectorSource) given() bool { return false }

// about says that meaning needs a model.
func (f vectorSource) about(context.Context) (*pb.Source, error) {
	out := &pb.Source{By: f.from}
	if !f.ready {
		out.Missing = "Set up an embedding model"
	}
	return out, nil
}

// topics finds the centres and gives every point the nearest one. What the model has yet to read goes by its words.
// Documents of which no two share a word have nothing to compare, and are one topic.
func (vectorSource) topics(ctx context.Context, x *sight, g *grouped) ([]int, int, error) {
	suggested, err := x.fitOf(ctx, g, 0)
	if err != nil {
		return nil, 0, err
	}
	centres := suggested.centres
	g.suggested = len(centres)
	if n := g.view.topics; n > 0 && n != len(centres) {
		chosen, err := x.fitOf(ctx, g, n)
		if err != nil {
			return nil, 0, err
		}
		centres = chosen.centres
	}
	if len(centres) == 0 {
		centres, g.suggested = [][]float32{make([]float32, g.points.Dims)}, 1
	}
	of := g.points.Assign(centres)
	if g.from == pb.By_BY_MEANING {
		g.points.Complete(x.c.points(pb.By_BY_WORDS), of, len(centres))
	}
	return of, len(centres), nil
}

// labelsSource has groups already. They are compared by meaning where a model is set up.
type labelsSource struct {
	Labels
	measured pb.By
}

// by is that of the labels.
func (f labelsSource) by() pb.By { return f.By() }

// vectors is what the groups are measured by.
func (f labelsSource) vectors() pb.By { return f.measured }

// given is true.
func (labelsSource) given() bool { return true }

// about lists the fields or the taxonomies.
func (f labelsSource) about(ctx context.Context) (*pb.Source, error) {
	out := &pb.Source{By: f.By()}
	var err error
	if out.Choices, err = f.Choices(ctx); err != nil {
		return nil, err
	}
	switch {
	case len(out.Choices) > 0:
	case f.By() == pb.By_BY_SUBJECT:
		out.Missing = "Make a taxonomy first"
	case f.By() == pb.By_BY_LABEL:
		out.Missing = "Have a language model label the documents first"
	default:
		out.Missing = "No field has a few values that many documents share"
	}
	return out, nil
}

// topics are the parts that the corpus was split into.
func (labelsSource) topics(_ context.Context, x *sight, g *grouped) ([]int, int, error) {
	of := make([]int, len(x.c.base))
	for p, b := range x.c.base {
		of[p] = x.c.split.part[b.Medoid]
	}
	g.piles = x.c.split.piles
	return of, len(g.piles), nil
}
