// Grouping a corpus the way a view asks for: the patterns at a distance, the topics by meaning or by words, and which
// pattern is in which topic.

package clusters

import (
	"context"
	"math"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	standardDistance = 0.4
	standardSize     = 2
	mostTopics       = 100
	mostViews        = 24 // kept of one corpus
	topicWords       = 4
)

// view is how documents are grouped, with the standards filled in. By is never unspecified.
type view struct {
	by       pb.By
	topics   int // 0 for the suggested number
	distance float64
	minSize  int
	of       string // the field or the taxonomy
	level    int
	inside   inside
}

// seenBy is a view with what the documents were compared by.
type seenBy struct {
	view
	from pb.By
}

// viewOf reads a view from a message. meaning tells whether a model is set up.
func (s *Service) viewOf(m *pb.View, meaning bool) (view, error) {
	v := view{by: m.GetBy(), topics: int(m.GetTopics()), distance: m.GetDistance(), minSize: int(m.GetMinSize()),
		of: m.GetOf(), level: int(m.GetLevel())}
	if v.topics < 0 || v.topics > mostTopics {
		return v, fault.Invalid("topics must be from 1 to %d, or 0 for the suggested number", mostTopics)
	}
	if math.IsNaN(v.distance) || v.distance < 0 || v.distance > 1 {
		return v, fault.Invalid("distance must be above 0 and at most 1, or 0 for the standard")
	}
	if v.minSize < 0 {
		return v, fault.Invalid("min_size cannot be negative")
	}
	if v.level < 0 || v.level > deepest {
		return v, fault.Invalid("level must be from 1 to %d, or 0 for the broadest", deepest)
	}
	if v.distance == 0 {
		v.distance = standardDistance
	}
	if v.minSize == 0 {
		v.minSize = standardSize
	}
	if err := v.settle(s, meaning); err != nil {
		return v, err
	}
	return v, v.enter(s, m.GetInside(), meaning)
}

// settle chooses what the topics come from.
func (v *view) settle(s *Service, meaning bool) error {
	if v.by == pb.By_BY_UNSPECIFIED {
		v.by = pb.By_BY_WORDS
		if meaning {
			v.by = pb.By_BY_MEANING
		}
	}
	from := s.sourceOf(v.by, meaning)
	switch {
	case v.by == pb.By_BY_MEANING && !meaning:
		return fault.Invalid("grouping by meaning needs an embedding model, and none is set up here. " +
			"Choose words, or set up a model in the settings")
	case from == nil:
		return fault.Invalid("documents cannot be grouped by that here. ListClusterSources says what there is")
	case !from.given():
		v.of, v.level = "", 0
	case v.of == "":
		return fault.Invalid("of must say which field or taxonomy to group by. ListClusterSources names them")
	default:
		v.topics, v.level = 0, max(1, v.level)
	}
	return nil
}

// enter reads the group that a view is inside of.
func (v *view) enter(s *Service, m *pb.Inside, meaning bool) error {
	if m == nil {
		return nil
	}
	v.inside = inside{by: m.By, of: m.Of, label: m.Label, on: true}
	if from := s.sourceOf(m.By, meaning); from == nil || !from.given() || m.Of == "" {
		return fault.Invalid("inside must name a value of a field, or a subject of a taxonomy")
	}
	return nil
}

// grouped is a corpus as a view groups it.
type grouped struct {
	view
	from      pb.By // what the documents are compared by. Words also while the model is still reading
	patterns  []grouping.Group
	patternOf []int // of each leaf
	topicOf   []int // of each pattern
	topics    []grouping.Topic
	points    grouping.Points
	words     [][]string // of each topic
	suggested int
	piles     []piled               // of each topic, when the groups were there already
	lines     map[int]grouping.Line // the names of the patterns that were asked for
}

// group groups the corpus. by says what the points are vectors of, which is words while the model is still reading.
func (x *sight) group(ctx context.Context, v view, by pb.By) (_ *grouped, err error) {
	c, key := x.c, seenBy{v, by}
	if g, ok := c.views[key]; ok {
		return g, nil
	}
	ctx, done := telemetry.Work(ctx, "clusters", "group")
	defer func() { done(err) }()
	g := &grouped{view: v, from: by, lines: map[int]grouping.Line{}}
	g.points = c.points(by)
	g.cut(c)
	if c.count() > 0 {
		if err := x.addTopics(ctx, g); err != nil {
			return nil, err
		}
	}
	if len(c.views) >= mostViews {
		clear(c.views)
	}
	c.views[key] = g
	return g, nil
}

// cut finds the patterns. Views with the same distance share them.
func (g *grouped) cut(c *corpus) {
	for _, o := range c.views {
		if o.distance == g.distance {
			g.patterns, g.patternOf, g.lines = o.patterns, o.patternOf, o.lines
			return
		}
	}
	g.patterns = c.forest.Cut(g.distance)
	g.patternOf = leavesOf(c.forest, g.patterns)
}

// addTopics has the source say the topics of the points, and gives every pattern the topic of most of its documents.
func (x *sight) addTopics(ctx context.Context, g *grouped) error {
	c := x.c
	of, n, err := x.from.topics(ctx, x, g)
	if err != nil {
		return err
	}
	g.topicOf = c.majorities(g, of, n)
	if g.distance >= near {
		for p := range of {
			of[p] = g.topicOf[g.patternOf[c.base[p].Leaves[0]]]
		}
	}
	g.topics = grouping.Describe(g.points, of, n)
	if g.piles != nil {
		g.topics = grouping.Ordered(g.topics, func(t grouping.Topic) int { return of[t.Points[0]] })
	}
	place := make([]int, n)
	wordings := make([][]int32, len(of))
	for t, x := range g.topics {
		place[of[x.Points[0]]] = t
	}
	for p := range of {
		of[p] = place[of[p]]
		wordings[p] = c.forest.Leaves[c.base[p].Medoid].Words
	}
	for i := range g.topicOf {
		g.topicOf[i] = place[g.topicOf[i]]
	}
	g.words = grouping.TellingWords(wordings, g.points.Texts, of, len(g.topics), topicWords, c.forest.Words)
	return nil
}

// majorities is the topic of most documents of each pattern.
func (c *corpus) majorities(g *grouped, of []int, topics int) []int {
	out := make([]int, len(g.patterns))
	for i, x := range g.patterns {
		if len(x.Leaves) == 1 {
			out[i] = of[c.pointOf[x.Leaves[0]]]
			continue
		}
		n := make([]int, topics)
		for _, l := range x.Leaves {
			t := of[c.pointOf[l]]
			n[t] += c.forest.Leaves[l].Texts
			if n[t] > n[out[i]] || out[i] != t && n[t] == n[out[i]] && t < out[i] {
				out[i] = t
			}
		}
	}
	return out
}

// points are the points as vectors of words or of meaning. A point that the model has yet to read has an empty vector.
func (c *corpus) points(by pb.By) grouping.Points {
	if by == pb.By_BY_MEANING {
		p := grouping.Points{Dims: c.dims, Vectors: c.meanings()}
		for _, b := range c.base {
			p.Texts = append(p.Texts, b.Texts)
		}
		return p
	}
	if c.words == nil {
		p := &grouping.Points{}
		wordings := make([][]int32, len(c.base))
		for i, b := range c.base {
			wordings[i], p.Texts = c.forest.Leaves[b.Medoid].Words, append(p.Texts, b.Texts)
		}
		p.Vectors, p.Dims = grouping.WordVectors(wordings, p.Texts, c.forest.Words)
		c.words = p
	}
	return *c.words
}

// meanings are the vectors of the points: for each, that of the oldest of its documents that the model has read.
func (c *corpus) meanings() []grouping.Vector {
	if c.split != nil {
		return c.split.meanings(c.base)
	}
	doc := make([]int, len(c.base))
	for i := range doc {
		doc[i] = -1
	}
	for id := range c.read {
		if i, ok := c.at[id]; ok {
			if p := c.pointOf[c.leaf(i)]; doc[p] < 0 || c.newer(i, doc[p]) > 0 {
				doc[p] = i
			}
		}
	}
	out := make([]grouping.Vector, len(doc))
	for p, i := range doc {
		if i >= 0 {
			out[p] = c.read[c.docs[i].id]
		}
	}
	return out
}

// meanings are the vectors of points made of parts of leaves: those that the leaves have in the whole corpus.
func (s *split) meanings(base []grouping.Group) []grouping.Vector {
	all, out := s.whole.meanings(), make([]grouping.Vector, len(base))
	for p, b := range base {
		out[p] = all[s.whole.pointOf[s.was[b.Medoid]]]
	}
	return out
}

// unread are the central documents of the points that the model has not read.
func (c *corpus) unread() []string {
	var out []string
	for p, v := range c.meanings() {
		if v.Empty() {
			out = append(out, c.central(c.base[p]))
		}
	}
	return out
}
