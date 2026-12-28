// Grouping a corpus the way a view asks for: the patterns at a distance, the topics by meaning or by words, and which
// pattern is in which topic.

package clusters

import (
	"math"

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
func (c *corpus) group(v view, by pb.By) *grouped {
	key := v
	key.by = by
	if g, ok := c.views[key]; ok {
		return g
	}
	g := &grouped{view: v, points: c.points(by), lines: map[int]grouping.Line{}}
	g.patterns = c.forest.Cut(v.distance)
	g.patternOf = leavesOf(c.forest, g.patterns)
	if len(c.docs) > 0 {
		c.addTopics(g, by)
	}
	if len(c.views) >= mostViews {
		clear(c.views)
	}
	c.views[key] = g
	return g
}

// addTopics finds the topics of the points and gives every pattern the topic of most of its documents.
func (c *corpus) addTopics(g *grouped, by pb.By) {
	g.suggested = c.suggest(g.points, by)
	n := g.view.topics
	if n == 0 {
		n = g.suggested
	}
	centres := c.topicer.Centres(g.points, n)
	of := make([]int, len(g.points.Vectors))
	for i, v := range g.points.Vectors {
		of[i], _ = grouping.Closest(v, centres)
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
}

// majorities is the topic of most documents of each pattern.
func (c *corpus) majorities(g *grouped, of []int, topics int) []int {
	out := make([]int, len(g.patterns))
	for i, x := range g.patterns {
		n := make([]int, topics)
		for _, l := range x.Leaves {
			t := of[c.pointOf[l]]
			n[t] += len(c.forest.Leaves[l].Texts)
			if n[t] > n[out[i]] || out[i] != t && n[t] == n[out[i]] && t < out[i] {
				out[i] = t
			}
		}
	}
	return out
}

// suggest is the suggested number of topics.
func (c *corpus) suggest(p grouping.Points, by pb.By) int {
	key := by.String()
	if by == pb.By_BY_MEANING {
		key = c.model
	}
	n, ok := c.suggested[key]
	if !ok {
		n = grouping.Suggest(p, c.topicer)
		c.suggested[key] = n
	}
	return n
}

// points are the points as vectors of words or of meaning. By meaning, the model has read all of them.
func (c *corpus) points(by pb.By) grouping.Points {
	if by == pb.By_BY_MEANING {
		p := grouping.Points{Dims: c.dims}
		for _, b := range c.base {
			v, _ := c.meaning(b)
			p.Vectors, p.Texts = append(p.Vectors, v), append(p.Texts, b.Texts)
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

// meaning is the vector of a point: that of its central document, else of any other that the model has read.
func (c *corpus) meaning(b grouping.Group) (grouping.Vector, bool) {
	if v, ok := c.read[c.central(b)]; ok {
		return v, true
	}
	for _, l := range b.Leaves {
		for _, t := range c.forest.Leaves[l].Texts {
			if v, ok := c.read[c.docs[t].ID]; ok {
				return v, true
			}
		}
	}
	return grouping.Vector{}, false
}

// unread are the central documents of the points that the model has not read.
func (c *corpus) unread() []string {
	var out []string
	for _, b := range c.base {
		if _, ok := c.meaning(b); !ok {
			out = append(out, c.central(b))
		}
	}
	return out
}
