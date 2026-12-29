// Grouping a corpus the way a view asks for: the patterns at a distance, the topics by meaning or by words, and which
// pattern is in which topic.

package clusters

import (
	"context"
	"math"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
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
}

// viewOf reads a view from a message. meaning tells whether a model is set up.
func viewOf(m *pb.View, meaning bool) (view, error) {
	v := view{by: m.GetBy(), topics: int(m.GetTopics()), distance: m.GetDistance(), minSize: int(m.GetMinSize())}
	if v.topics < 0 || v.topics > mostTopics {
		return v, refuse(ErrInvalid, "topics must be from 1 to %d, or 0 for the suggested number", mostTopics)
	}
	if math.IsNaN(v.distance) || v.distance < 0 || v.distance > 1 {
		return v, refuse(ErrInvalid, "distance must be above 0 and at most 1, or 0 for the standard")
	}
	if v.minSize < 0 {
		return v, refuse(ErrInvalid, "min_size cannot be negative")
	}
	if v.distance == 0 {
		v.distance = standardDistance
	}
	if v.minSize == 0 {
		v.minSize = standardSize
	}
	err := v.settle(meaning)
	return v, err
}

// settle chooses what topics are found by.
func (v *view) settle(meaning bool) error {
	switch v.by {
	case pb.By_BY_UNSPECIFIED:
		v.by = pb.By_BY_WORDS
		if meaning {
			v.by = pb.By_BY_MEANING
		}
	case pb.By_BY_MEANING:
		if !meaning {
			return refuse(ErrInvalid, "grouping by meaning needs an embedding model, and none is set up here. "+
				"Choose words, or set up a model in the settings")
		}
	case pb.By_BY_WORDS:
	default:
		return refuse(ErrInvalid, "by must be meaning or words")
	}
	return nil
}

// grouped is a corpus as a view groups it.
type grouped struct {
	view
	from      pb.By // what the topics come from. By words also while the model is still reading
	patterns  []grouping.Group
	patternOf []int // of each leaf
	topicOf   []int // of each pattern
	topics    []grouping.Topic
	points    grouping.Points
	words     [][]string // of each topic
	suggested int
	lines     map[int]grouping.Line // the names of the patterns that were asked for
}

// group groups the corpus. by says what the points are vectors of, which is words while the model is still reading.
func (x *sight) group(ctx context.Context, v view, by pb.By) (*grouped, error) {
	c, key := x.c, v
	key.by = by
	if g, ok := c.views[key]; ok {
		return g, nil
	}
	defer timed(stepGroup, time.Now())
	g := &grouped{view: v, from: by, lines: map[int]grouping.Line{}}
	g.points = c.points(by)
	g.cut(c)
	if len(c.at) > 0 {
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

// addTopics finds the topics of the points and gives every pattern the topic of most of its documents.
func (x *sight) addTopics(ctx context.Context, g *grouped) error {
	c := x.c
	suggested, err := x.fitOf(ctx, g, 0)
	if err != nil {
		return err
	}
	centres := suggested.centres
	g.suggested = len(centres)
	if n := g.view.topics; n > 0 && n != len(centres) {
		chosen, err := x.fitOf(ctx, g, n)
		if err != nil {
			return err
		}
		centres = chosen.centres
	}
	of := g.points.Assign(centres)
	if g.from == pb.By_BY_MEANING {
		g.points.Complete(c.points(pb.By_BY_WORDS), of, len(centres))
	}
	g.topicOf = c.majorities(g, of, len(centres))
	if g.distance >= near {
		for p := range of {
			of[p] = g.topicOf[g.patternOf[c.base[p].Leaves[0]]]
		}
	}
	g.topics = grouping.Describe(g.points, of, len(centres))
	place := make([]int, len(centres))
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
