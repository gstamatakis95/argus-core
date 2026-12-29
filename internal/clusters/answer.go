// Reading clusters: all of them with their measures, or one with its documents and the places where they differ.

package clusters

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	mostPatterns  = 50 // listed of one topic
	mostListed    = 500
	fewListed     = 50
	asked         = 2000 // the newest documents of a cluster that are asked for the entities in them
	setSide       = 60   // the documents that are set side by side to find what differs
	mostDiffering = 12
	mostValues    = 5
	lineLong      = 160

	patternID = "pattern:"
	topicID   = "topic:"
)

// sight is a corpus grouped the way somebody looks at it, with the pins.
type sight struct {
	s       *Service
	st      *store.Store
	c       *corpus
	g       *grouped
	model   string
	reading *pb.Reading
	current int // all documents, when some are not taken in yet
	pins    []store.Row
}

// see groups the documents of a scope the way a view asks for, and runs a piece of work on that.
func (s *Service) see(ctx context.Context, sc scope.Scope, m *pb.View,
	do func(ctx context.Context, x *sight) error) error {
	ctx, st, err := s.in(ctx, sc)
	if err != nil {
		return err
	}
	_, model, err := s.model(ctx)
	if err != nil {
		return err
	}
	v, err := viewOf(m, model != "")
	if err != nil {
		return err
	}
	x := &sight{s: s, st: st, model: model}
	if err := x.catchUp(ctx); err != nil {
		return err
	}
	x.pins, err = st.Rows(ctx, pins, store.Query{Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")}})
	if err != nil {
		return err
	}
	return s.withCorpus(ctx, st, func(c *corpus) error {
		x.c = c
		if x.reading, err = s.ready(ctx, st, c, v, model); err != nil {
			return err
		}
		by := v.by
		if !enough(x.reading) {
			by = pb.By_BY_WORDS
		}
		if x.g, err = x.group(ctx, v, by); err != nil {
			return err
		}
		return do(ctx, x)
	})
}

// catchUp takes in new documents for a moment. When that is not enough, a job goes on, and the answer is about the
// documents that are there. A visit to a namespace that nobody made leaves nothing behind.
func (x *sight) catchUp(ctx context.Context) error {
	if scope.Visiting(ctx) {
		return nil
	}
	left, err := x.s.take(ctx, x.st, time.Now().Add(glance))
	if err != nil || !left {
		return err
	}
	x.current, err = x.s.Docs.Count(ctx, documents.Query{Current: true})
	return errors.Join(err, x.s.goOn(ctx, x.st.Scope()))
}

// All groups the current documents of a scope.
func (s *Service) All(ctx context.Context, sc scope.Scope, v *pb.View) (*pb.Clusters, error) {
	var out *pb.Clusters
	err := s.see(ctx, sc, v, func(ctx context.Context, x *sight) error {
		var err error
		out, err = x.all(ctx)
		return err
	})
	return out, err
}

// all writes every topic with its patterns.
func (x *sight) all(ctx context.Context) (*pb.Clusters, error) {
	g := x.g
	out := &pb.Clusters{Documents: count(len(x.c.at)), LeftOut: count(max(0, x.current-len(x.c.at))),
		SuggestedTopics: count(g.suggested), CanReadMeaning: x.model != "", Reading: x.reading,
		View: g.message(), CanName: x.s.canName(ctx)}
	inTopic, lists := make([]*pb.Topic, len(g.topics)), []int{}
	var topics, patterns mean
	for t, d := range g.topics {
		inTopic[t] = &pb.Topic{Id: x.topicID(t), Words: g.words[t], Documents: count(d.Texts),
			Measures: measures(d.Measures), PinId: x.pinOf(pb.Kind_KIND_TOPIC, t)}
		if d.Nearest >= 0 {
			inTopic[t].NearestId = x.topicID(d.Nearest)
		}
		topics.add(d.Measures, d.Texts)
	}
	for i, p := range g.patterns {
		t := inTopic[g.topicOf[i]]
		switch {
		case p.Texts < g.minSize:
			t.Loose += count(p.Texts)
			out.Loose += count(p.Texts)
			continue
		case len(t.Patterns) == mostPatterns:
			t.MorePatterns++
		default:
			t.Patterns = append(t.Patterns, &pb.Pattern{})
			lists = append(lists, i)
		}
		out.Patterns++
		patterns.add(p.Measures, p.Texts)
	}
	lines, err := x.lines(ctx, lists)
	if err != nil {
		return nil, err
	}
	next := make([]int, len(g.topics))
	for _, i := range lists {
		t := g.topicOf[i]
		x.pattern(inTopic[t].Patterns[next[t]], i, lines[i].Name)
		next[t]++
	}
	told, naming, err := x.names(ctx)
	if err != nil {
		return nil, err
	}
	if out.Naming = naming; told != nil {
		out.NamesOn = true
		told.give(inTopic)
	}
	out.Topics, out.TopicMeasures, out.PatternMeasures = inTopic, topics.measures(), patterns.measures()
	out.Pins, err = x.s.pinsOf(ctx, x.st, x.pins)
	return out, err
}

// pattern fills in a pattern.
func (x *sight) pattern(to *pb.Pattern, i int, name string) {
	p := x.g.patterns[i]
	to.Id, to.Name, to.Documents, to.Measures = x.patternID(i), name, count(p.Texts), measures(p.Measures)
	to.PinId = x.pinOf(pb.Kind_KIND_PATTERN, i)
	if p.Nearest >= 0 {
		to.NearestId = x.patternID(p.Nearest)
	}
}

// mean collects the measures of groups into those of all their documents.
type mean struct {
	grouping.Measures
	n float64
}

// add takes in a group.
func (m *mean) add(x grouping.Measures, texts int) {
	w := float64(texts)
	m.Spread += w * x.Spread
	m.Gap += w * x.Gap
	m.Separation += w * x.Separation
	m.n += w
}

// measures are the means, nil without a group.
func (m *mean) measures() *pb.Measures {
	if m.n == 0 {
		return nil
	}
	return &pb.Measures{Spread: m.Spread / m.n, Gap: m.Gap / m.n, Separation: m.Separation / m.n}
}

// measures are the measures of a group as a message.
func measures(m grouping.Measures) *pb.Measures {
	return &pb.Measures{Spread: m.Spread, Gap: m.Gap, Separation: m.Separation}
}

// patternID names a pattern after its central document.
func (x *sight) patternID(i int) string { return patternID + x.c.central(x.g.patterns[i]) }

// topicID names a topic after its central document.
func (x *sight) topicID(t int) string {
	return topicID + x.c.central(x.c.base[x.g.topics[t].Central])
}

// find reads the id of a cluster. When the documents changed since the id was given, it is the cluster that the
// document is in now.
func (x *sight) find(id string) (pb.Kind, int, error) {
	kind, doc := pb.Kind_KIND_PATTERN, strings.TrimPrefix(id, patternID)
	if doc == id {
		kind, doc = pb.Kind_KIND_TOPIC, strings.TrimPrefix(id, topicID)
	}
	at, ok := x.c.at[doc]
	if doc == id || !ok {
		return 0, 0, refuse(errNotFound, "there is no cluster %s. Clusters change with the documents, so look again",
			id)
	}
	return kind, x.holding(kind, at), nil
}

// holding is the cluster of a kind that a document is in.
func (x *sight) holding(kind pb.Kind, doc int) int {
	p := x.g.patternOf[x.c.leaf(doc)]
	if kind == pb.Kind_KIND_TOPIC {
		return x.g.topicOf[p]
	}
	return p
}

// pinOf is the pin of a cluster: one of its kind whose central document it holds.
func (x *sight) pinOf(kind pb.Kind, i int) string {
	for _, r := range x.pins {
		if at, ok := x.c.at[store.Str(r, "central")]; ok && kindIn(r) == kind && x.holding(kind, at) == i {
			return store.Str(r, "id")
		}
	}
	return ""
}

// within are the documents of a cluster, the newest first.
func (x *sight) within(kind pb.Kind, i int) []int {
	return x.c.within(func(leaf int) bool {
		p := x.g.patternOf[leaf]
		return kind == pb.Kind_KIND_PATTERN && p == i || kind == pb.Kind_KIND_TOPIC && x.g.topicOf[p] == i
	})
}

// lines finds the names of some patterns in their central documents.
func (x *sight) lines(ctx context.Context, of []int) (map[int]grouping.Line, error) {
	var ids []string
	for _, i := range of {
		if _, ok := x.g.lines[i]; !ok {
			ids = append(ids, x.c.central(x.g.patterns[i]))
		}
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, i := range of {
		if _, ok := x.g.lines[i]; ok {
			continue
		}
		d := body[x.c.central(x.g.patterns[i])]
		l := x.c.forest.Tell(d.Body, x.c.forest.Fixed(x.g.patterns[i]), x.c.df)
		if l.Name == grouping.Gap && d.Name() != "" {
			l.Name = d.Name()
		}
		x.g.lines[i] = l
	}
	return x.g.lines, nil
}

// nameOf is what a cluster is called.
func (x *sight) nameOf(ctx context.Context, kind pb.Kind, i int) (string, error) {
	if kind == pb.Kind_KIND_TOPIC {
		name, _, err := x.called(ctx, i)
		return name, err
	}
	lines, err := x.lines(ctx, []int{i})
	return lines[i].Name, err
}

// called is what a topic is called, and the sentence a model wrote about it.
func (x *sight) called(ctx context.Context, t int) (name, summary string, err error) {
	name = topicName(x.g.words[t])
	k, _, err := x.names(ctx)
	if err != nil || k == nil {
		return name, "", err
	}
	return cmp.Or(store.Str(k.rows[t], "name"), name), store.Str(k.rows[t], "summary"), nil
}

// topicName makes a name of the words of a topic.
func topicName(words []string) string {
	if len(words) == 0 {
		return "No shared words"
	}
	return strings.Join(words, ", ")
}

// One reads one cluster.
func (s *Service) One(ctx context.Context, sc scope.Scope, m *pb.GetClusterRequest) (*pb.Cluster, error) {
	limit := int(m.Limit)
	if limit == 0 {
		limit = fewListed
	}
	if limit < 0 || limit > mostListed || m.Offset < 0 {
		return nil, refuse(ErrInvalid, "limit must be from 1 to %d, and offset not negative", mostListed)
	}
	var out *pb.Cluster
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		kind, i, err := x.find(m.Id)
		if err != nil {
			return err
		}
		out, err = x.one(ctx, kind, i, int(m.Offset), limit)
		return err
	})
	return out, err
}

// one writes a cluster with a page of its documents.
func (x *sight) one(ctx context.Context, kind pb.Kind, i, offset, limit int) (*pb.Cluster, error) {
	name, err := x.nameOf(ctx, kind, i)
	if err != nil {
		return nil, err
	}
	in := x.within(kind, i)
	out := &pb.Cluster{Kind: kind, Name: name, Documents: count(len(in)), PinId: x.pinOf(kind, i)}
	var fixed map[int32]bool
	if kind == pb.Kind_KIND_TOPIC {
		out.Id, out.Words, out.Measures = x.topicID(i), x.g.words[i], measures(x.g.topics[i].Measures)
		if _, out.Summary, err = x.called(ctx, i); err != nil {
			return nil, err
		}
	} else {
		out.Id, out.Measures = x.patternID(i), measures(x.g.patterns[i].Measures)
		fixed = x.c.forest.Fixed(x.g.patterns[i])
		if out.Differences, err = x.differences(ctx, i, in); err != nil {
			return nil, err
		}
	}
	page := x.ids(in[min(offset, len(in)):min(offset+limit, len(in))])
	places, err := x.c.places(ctx, x.s, page, fixed)
	if err != nil {
		return nil, err
	}
	about, err := x.s.Docs.Documents(ctx, page)
	if err != nil {
		return nil, err
	}
	for _, id := range page {
		d := about[id]
		out.Listed = append(out.Listed, &pb.Document{Id: id, Title: d.Name(), Date: d.Date,
			Line: grouping.Short(places[id].Quote, lineLong)})
	}
	out.Classes, err = x.s.classes(ctx, x.ids(in[:min(len(in), asked)]))
	return out, err
}

// ids are the ids of documents.
func (x *sight) ids(in []int) []string {
	out := make([]string, len(in))
	for i, d := range in {
		out[i] = x.c.docs[d].id
	}
	return out
}

// differences sets documents of a pattern side by side, the central one first and the others evenly taken.
func (x *sight) differences(ctx context.Context, i int, in []int) ([]*pb.Difference, error) {
	ids := []string{x.c.central(x.g.patterns[i])}
	n := min(len(in), setSide)
	for k := range n {
		if id := x.c.docs[in[k*len(in)/n]].id; id != ids[0] {
			ids = append(ids, id)
		}
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	texts := make([]string, len(ids))
	for k, id := range ids {
		texts[k] = body[id].Body
	}
	found := grouping.Differences(texts, mostDiffering)
	out := make([]*pb.Difference, 0, len(found))
	for _, f := range found {
		d := &pb.Difference{Before: f.Before, After: f.After, Different: count(f.Different)}
		for _, v := range f.Values[:min(len(f.Values), mostValues)] {
			d.Values = append(d.Values, &pb.Value{Text: v.Text, Documents: count(v.Texts)})
		}
		out = append(out, d)
	}
	return out, nil
}

// classes are the classes whose entities could be linked to a cluster. The suggested one is the class that has exactly
// one entity in most documents.
func (s *Service) classes(ctx context.Context, docs []string) ([]*pb.LinkClass, error) {
	if s.Graph == nil {
		return nil, nil
	}
	cs, err := s.Graph.Classes(ctx, docs)
	return slices.DeleteFunc(cs, func(c *pb.LinkClass) bool { return c.Documents == 0 }), err
}
