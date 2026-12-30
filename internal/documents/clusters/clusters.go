// Package clusters is the clusters domain: it groups the documents of a namespace on two levels. A pattern is documents
// with the same wording, a topic is documents that mean about the same. People change how the documents are grouped
// until the groups make sense, and pin the ones worth keeping to the graph.
//
// The groups are worked out from the documents when somebody looks, kept in memory while the documents stay as they
// are, and never stored (corpus.go). The algorithms are in grouping.go. For topics by meaning, a job has an
// embedding model read one document of each wording (corpus.go). When somebody turns it on, a language model gives the
// topics names (labels.go). A pinned cluster is an entity of the graph, and
// new documents that fit are added to it (corpus.go).
//
// The domain reaches the graph through the port Graph, which core fills.
package clusters

import (
	"cmp"
	"context"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1/clustersv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Node is a pinned cluster as the graph holds it.
type Node struct {
	Kind      pb.Kind
	Entity    string
	Name      string
	LinkClass string // the class whose entities are linked to it, empty for none
	Author    *commonv1.Author
}

// Place is a part of a document: where it is, in characters, and what it says.
type Place struct {
	DocID      string
	Start, End int
	Quote      string
}

// Graph is what the domain needs of the knowledge graph.
type Graph interface {
	// Classes lists the classes with entities in some documents, the one with the most documents first.
	Classes(ctx context.Context, docs []string) ([]*pb.LinkClass, error)
	// Add makes the entity of a cluster, with its class when the ontology has none yet, and returns its id.
	Add(ctx context.Context, n Node) (string, error)
	// Known returns the entity that stands for a cluster now, which is another one after a merge, and an empty id when
	// people rejected it.
	Known(ctx context.Context, entity string) (id, name string, err error)
	// Connect makes documents the evidence of a cluster and links the entities in them. It passes over what is there
	// already and what people rejected. places reads the parts of the documents to quote.
	Connect(ctx context.Context, n Node, docs []string, places func(docs []string) (map[string]Place, error)) error
	// Touched are the documents that name other entities than at a place in the history of the graph, and the place
	// now. An empty place is none. all tells that these cannot be told one by one, or are more than most.
	Touched(ctx context.Context, since string, most int) (docs []string, now string, all bool, err error)
	// Join says that a pattern is part of a topic.
	Join(ctx context.Context, pattern, topic Node, at Place) error
	// Part takes documents away from a cluster: they are no longer evidence of it, nor of what argus wrote about it.
	Part(ctx context.Context, entity string, docs []string, by *commonv1.Author) error
	// Withdraw takes a cluster out of the graph with what argus wrote about it. It tells whether the entity stays,
	// because people wrote or confirmed facts about it.
	Withdraw(ctx context.Context, entity string, by *commonv1.Author) (kept bool, err error)
}

// Reading is what a pattern was read as: the form that its documents follow, a name for one of them, and where its
// fields go when somebody said so.
type Reading struct {
	Name   string
	Form   textutil.Form
	Fields []Field
}

// Field says where a gap of a form goes.
type Field struct {
	Name   string // of the gap
	Thing  bool   // it names a thing, else it is a fact
	Called string // the class of the thing, or what the fact is called
	About  string // for a fact, the gap that names the thing it is about, empty for the document itself
}

// Fields takes the documents of patterns that were read as records with fields, from which facts are made.
type Fields interface {
	// Make starts a kind of records from some documents that follow the form, and returns its id. Nothing of it goes to
	// the graph until a person switches it on.
	Make(ctx context.Context, sc scope.Scope, r Reading, docs []string, by *commonv1.Author) (string, error)
	// Keep says which documents are of the kind now.
	Keep(ctx context.Context, sc scope.Scope, kind string, docs []string) error
	// Drop forgets the kind with what it has in the graph.
	Drop(ctx context.Context, sc scope.Scope, kind string) error
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home  *store.Store
	Jobs  jobs.Store
	Docs  docs.Reader
	Graph Graph
	// Embedder is the embedding model of the context's scope, nil when none is set up.
	Embedder func(ctx context.Context) (docs.Embedder, error)
	// Fields makes facts of patterns.
	Fields Fields
	// Labels are the groups that documents are in already: the values of fields, and the subjects of taxonomies.
	Labels []Labels
	// LLM is the language model of the steps that may ask one, nil without one.
	LLM llmgateway.Generator

	mu    sync.Mutex
	held  map[scope.Scope]*shelf
	filed map[scope.Scope]int64 // the last window that following was filed for
}

// file queues a job, unless the scope has one of its kind with the key.
func (s *Service) file(ctx context.Context, sc scope.Scope, kind, key string, at time.Time) error {
	return jobs.Once(ctx, s.Jobs, sc, jobs.Job{Kind: kind, DedupeKey: key, RunAfter: at})
}

// model is the embedding model of the scope and its name, empty when none is set up.
func (s *Service) model(ctx context.Context) (docs.Embedder, string, error) {
	if s.Embedder == nil {
		return nil, "", nil
	}
	e, err := s.Embedder(ctx)
	if err != nil || e == nil {
		return nil, "", err
	}
	return e, e.Name(), nil
}

// The access actions of ClustersService. Clusters show lines of the documents, so they take the right that reading the
// documents takes. A call that has a language model answer needs the right to ask as well. Pinning adds
// a class and an entity, which is an edit of the ontology.

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		clustersv1connect.ClustersServiceGetClustersProcedure:        access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterProcedure:         access.OntologyRead,
		clustersv1connect.ClustersServicePinClusterProcedure:         access.OntologyEdit,
		clustersv1connect.ClustersServiceUnpinClusterProcedure:       access.OntologyEdit,
		clustersv1connect.ClustersServiceChangePinProcedure:          access.OntologyEdit,
		clustersv1connect.ClustersServiceReadPatternProcedure:        access.OntologyEdit,
		clustersv1connect.ClustersServiceFindClustersProcedure:       access.OntologyRead,
		clustersv1connect.ClustersServiceExplainClusterProcedure:     access.OntologyRead,
		clustersv1connect.ClustersServiceCheckClustersProcedure:      access.OntologyRead,
		clustersv1connect.ClustersServiceRegroupClustersProcedure:    access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterNewsProcedure:     access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterMapProcedure:      access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterGrowthProcedure:   access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterLevelsProcedure:   access.OntologyRead,
		clustersv1connect.ClustersServiceListClusterSourcesProcedure: access.OntologyRead,
		clustersv1connect.ClustersServicePlanLabellingProcedure:      access.OntologyRead,
		clustersv1connect.ClustersServiceListLabellingsProcedure:     access.OntologyRead,
		clustersv1connect.ClustersServiceStartLabellingProcedure:     access.OntologyEdit,
		clustersv1connect.ClustersServiceChangeLabellingProcedure:    access.OntologyEdit,
		clustersv1connect.ClustersServiceDeleteLabellingProcedure:    access.OntologyEdit,
	})
}

// Reading clusters: all of them with their measures, or one with its documents and the places where they differ.

const (
	mostPatterns  = 50 // listed of one topic
	mostListed    = 500
	fewListed     = 50
	asked         = 2000 // the newest documents of a cluster that are asked for the entities in them
	setSide       = 60   // the documents that are set side by side to find what differs
	mostDiffering = 12
	mostValues    = 5
	mostTelling   = 12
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
	from    source
	whole   *corpus         // all documents, of which c may have some
	read    map[string]bool // the choices whose labels were brought up to date for this look
}

// see groups the documents of a scope the way a view asks for, and runs a piece of work on that.
func (s *Service) see(ctx context.Context, sc scope.Scope, m *pb.View,
	do func(ctx context.Context, x *sight) error) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	_, model, err := s.model(ctx)
	if err != nil {
		return err
	}
	if m, err = s.usual(ctx, m); err != nil {
		return err
	}
	v, err := s.viewOf(m, model != "")
	if err != nil {
		return err
	}
	x := &sight{s: s, st: st, model: model}
	if err := x.catchUp(ctx); err != nil {
		return err
	}
	return x.look(ctx, v, do)
}

// look groups the documents that were taken in, and runs a piece of work on that.
func (x *sight) look(ctx context.Context, v view, do func(ctx context.Context, x *sight) error) error {
	s, st := x.s, x.st
	var err error
	x.pins, err = st.Rows(ctx, pins, store.Query{Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")}})
	if err != nil {
		return err
	}
	return s.withCorpus(ctx, st, func(c *corpus) error {
		x.c, x.whole, x.from, x.read = c, c, s.sourceOf(v.by, x.model != ""), map[string]bool{}
		by, err := x.prepare(ctx, v)
		if err != nil {
			return err
		}
		if x.g, err = x.group(ctx, v, by); err != nil {
			return err
		}
		return do(ctx, x)
	})
}

// prepare reads what the source of a view needs, picks the documents that the view is about, and tells what they are
// compared by, which is words while the model is still reading.
func (x *sight) prepare(ctx context.Context, v view) (pb.By, error) {
	by := x.from.vectors()
	if by == pb.By_BY_MEANING {
		reading, err := x.s.ready(ctx, x.st, x.c, x.model)
		if err != nil {
			return by, err
		}
		if !enough(reading) {
			by = pb.By_BY_WORDS
		}
		if !x.from.given() {
			x.reading = reading
		}
	}
	if !x.from.given() && !v.inside.on {
		return by, nil
	}
	c, reading, err := x.divided(ctx, v, x.from.given())
	if err != nil {
		return by, err
	}
	x.c = c
	if reading != nil {
		x.reading = reading
	}
	return by, nil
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
	out := &pb.Clusters{Documents: basic.Int32(x.c.count()), LeftOut: basic.Int32(max(0, x.current-len(x.whole.at))),
		AllDocuments:    basic.Int32(x.whole.count()),
		SuggestedTopics: basic.Int32(g.suggested), CanReadMeaning: x.model != "", Reading: x.reading,
		View: g.message(), CanName: x.s.canName(ctx)}
	inTopic, lists := make([]*pb.Topic, len(g.topics)), []int{}
	var topics, patterns mean
	for t, d := range g.topics {
		inTopic[t] = &pb.Topic{Id: x.topicID(t), Words: g.words[t], Documents: basic.Int32(d.Texts),
			Measures: measures(d.Measures), PinId: x.pinOf(pb.Kind_KIND_TOPIC, t)}
		if d.Nearest >= 0 {
			inTopic[t].NearestId = x.topicID(d.Nearest)
		}
		topics.add(d.Measures, d.Texts)
	}
	x.label(out, inTopic)
	for i, p := range g.patterns {
		t := inTopic[g.topicOf[i]]
		switch {
		case p.Texts < g.minSize:
			t.Loose += basic.Int32(p.Texts)
			out.Loose += basic.Int32(p.Texts)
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

// label says what the groups are called that are there already.
func (x *sight) label(out *pb.Clusters, topics []*pb.Topic) {
	if v := x.g.view; x.from.given() {
		l := x.whole.labels[labelsKey(v.by, v.of)]
		out.OfName, out.Levels = l.tree.Name, basic.Int32(l.levels(v.below()))
	}
	if v := x.g.inside; v.on {
		l := x.whole.labels[labelsKey(v.by, v.of)]
		out.InsideName = piled{Label: l.group(v.label), rest: restOf(v.label)}.named(v.by)
	}
	for t, p := range x.g.piles {
		topics[t].Name, topics[t].Summary, topics[t].Label, topics[t].Rest = p.named(x.g.by), p.About, p.ID, p.rest
	}
}

// pattern fills in a pattern.
func (x *sight) pattern(to *pb.Pattern, i int, name string) {
	p := x.g.patterns[i]
	to.Id, to.Name, to.Documents, to.Measures = x.patternID(i), name, basic.Int32(p.Texts), measures(p.Measures)
	to.PinId = x.pinOf(pb.Kind_KIND_PATTERN, i)
	if p.Nearest >= 0 {
		to.NearestId = x.patternID(p.Nearest)
	}
}

// mean collects the measures of groups into those of all their documents.
type mean struct {
	Measures
	n float64
}

// add takes in a group.
func (m *mean) add(x Measures, texts int) {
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
func measures(m Measures) *pb.Measures {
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
	at, ok := x.c.doc(doc)
	if doc == id || !ok {
		return 0, 0, fault.NotFound("there is no cluster %s. Clusters change with the documents, so look again",
			id)
	}
	return kind, x.holding(kind, at), nil
}

// holding is the cluster of a kind that a document is in.
func (x *sight) holding(kind pb.Kind, doc int) int {
	return x.holdingLeaf(kind, x.c.leaf(doc))
}

// pinOf is the pin of a cluster: one of its kind whose central document it holds.
func (x *sight) pinOf(kind pb.Kind, i int) string {
	if kind == pb.Kind_KIND_TOPIC && x.c.split != nil {
		return ""
	}
	for _, r := range x.pins {
		if kindIn(r) != kind {
			continue
		}
		for _, d := range append(strings.Fields(store.Str(r, "also")), store.Str(r, "central")) {
			if at, ok := x.c.doc(d); ok && x.holding(kind, at) == i {
				return store.Str(r, "id")
			}
		}
	}
	return ""
}

// within are the documents of some clusters of a kind, the newest first.
func (x *sight) within(kind pb.Kind, all ...int) []int {
	return x.c.within(func(leaf int) bool { return slices.Contains(all, x.holdingLeaf(kind, leaf)) })
}

// holdingLeaf is the cluster of a kind that a leaf is in.
func (x *sight) holdingLeaf(kind pb.Kind, leaf int) int {
	p := x.g.patternOf[leaf]
	if kind == pb.Kind_KIND_TOPIC {
		return x.g.topicOf[p]
	}
	return p
}

// lines finds the names of some patterns in their central documents.
func (x *sight) lines(ctx context.Context, of []int) (map[int]Line, error) {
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
		if l.Name == Gap && d.Name() != "" {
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
	if x.g.piles != nil {
		return x.g.piles[t].named(x.g.by), x.g.piles[t].About, nil
	}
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
		return nil, fault.Invalid("limit must be from 1 to %d, and offset not negative", mostListed)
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
	out := &pb.Cluster{Kind: kind, Name: name, Documents: basic.Int32(len(in)), PinId: x.pinOf(kind, i),
		CanAsk: x.s.canAsk(ctx, ExplainStep) && mayAsk(ctx), OfAll: basic.Int32(x.c.count()), View: x.g.message()}
	var fixed map[int32]bool
	if kind == pb.Kind_KIND_TOPIC {
		out.Id, out.Words, out.Measures = x.topicID(i), x.g.words[i], measures(x.g.topics[i].Measures)
		if _, out.Summary, err = x.called(ctx, i); err != nil {
			return nil, err
		}
		if x.g.piles != nil {
			out.Label, out.Rest = x.g.piles[i].ID, x.g.piles[i].rest
		}
		for _, w := range x.c.forest.Telling(x.leavesOf(i), x.c.df, x.c.count(), mostTelling) {
			out.Telling = append(out.Telling, &pb.Word{Text: w.Text, Documents: basic.Int32(int(w.In)),
				Everywhere: basic.Int32(int(w.All))})
		}
	} else {
		out.Id, out.Measures = x.patternID(i), measures(x.g.patterns[i].Measures)
		fixed = x.c.forest.Fixed(x.g.patterns[i])
		if out.Differences, out.Example, err = x.differences(ctx, i, in); err != nil {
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
			Line: Short(places[id].Quote, lineLong)})
	}
	if out.Classes, err = x.s.classes(ctx, x.ids(in[:min(len(in), asked)])); err != nil {
		return nil, err
	}
	return out, x.pinned(ctx, out)
}

// pinned adds the pin of a cluster, and says which of the documents it lists are in it.
func (x *sight) pinned(ctx context.Context, out *pb.Cluster) error {
	i := slices.IndexFunc(x.pins, func(r store.Row) bool { return store.Str(r, "id") == out.PinId })
	if i < 0 {
		return nil
	}
	own, err := x.s.pinsOf(ctx, x.st, x.pins[i:i+1])
	if err != nil {
		return err
	}
	out.Pin = own[0]
	listed := make([]string, len(out.Listed))
	for k, d := range out.Listed {
		listed[k] = d.Id
	}
	rows, err := x.st.Rows(ctx, members, store.Query{Where: expr.And(expr.Eq("pin_id", out.PinId),
		expr.In("doc_id", listed...))})
	if err != nil {
		return err
	}
	in := map[string]store.Row{}
	for _, r := range rows {
		in[store.Str(r, "doc_id")] = r
	}
	for _, d := range out.Listed {
		if r := in[d.Id]; r != nil {
			d.LeftOut = store.Bool(r, "left_out")
			d.Pinned = !d.LeftOut
		}
	}
	return nil
}

// leavesOf are the leaves of a topic.
func (x *sight) leavesOf(t int) []int {
	var out []int
	for i, p := range x.g.patterns {
		if x.g.topicOf[i] == t {
			out = append(out, p.Leaves...)
		}
	}
	return out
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
func (x *sight) differences(ctx context.Context, i int, in []int) ([]*pb.Difference, []*pb.Piece,
	error) {
	ids := []string{x.c.central(x.g.patterns[i])}
	n := min(len(in), setSide)
	for k := range n {
		if id := x.c.docs[in[k*len(in)/n]].id; id != ids[0] {
			ids = append(ids, id)
		}
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	texts := make([]string, len(ids))
	for k, id := range ids {
		texts[k] = body[id].Body
	}
	how, found := textutil.LearnForm(texts)
	slices.SortStableFunc(found, func(a, b textutil.Difference) int { return cmp.Compare(b.Different, a.Different) })
	found = found[:min(len(found), mostDiffering)]
	how.Gaps = how.Gaps[:0]
	out := make([]*pb.Difference, 0, len(found))
	for k, f := range found {
		how.Gaps = append(how.Gaps, textutil.FormGap{Name: strconv.Itoa(k + 1), At: f.At})
		d := &pb.Difference{Before: f.Before, After: f.After, Different: basic.Int32(f.Different)}
		for _, v := range f.Values[:min(len(f.Values), mostValues)] {
			d.Values = append(d.Values, &pb.Value{Text: v.Text, Documents: basic.Int32(v.Texts)})
		}
		out = append(out, d)
	}
	return out, pieces(how, texts[0]), nil
}

// pieces cuts the beginning of a text where the documents differ. The gaps of the form have numbers as names.
func pieces(how textutil.Form, text string) []*pb.Piece {
	slices.SortFunc(how.Gaps, func(a, b textutil.FormGap) int { return cmp.Compare(a.At, b.At) })
	found, ok := how.Read(text)
	if !ok {
		return nil
	}
	runes := []rune(text)
	at, end := 0, min(len(runes), mostExample)
	var out []*pb.Piece
	for _, f := range found {
		if f.End > end {
			break
		}
		n, err := strconv.Atoi(f.Name)
		if err != nil {
			continue
		}
		out = append(out, &pb.Piece{Text: string(runes[at:f.Start])},
			&pb.Piece{Text: f.Text, Difference: basic.Int32(n)})
		at = f.End
	}
	out = append(out, &pb.Piece{Text: string(runes[at:end])})
	return slices.DeleteFunc(out, func(p *pb.Piece) bool { return p.Text == "" })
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

// Asking a language model. Every step of the domain that may ask one is a stage of internal/kit/algo with an
// algorithm that
// needs none, which is the standard, and one called model. A step asks a model when the settings name that algorithm,
// or when somebody asks for it in one call. The answer always has a fixed shape, and what it says about something that
// was not asked is passed over.

// byAModel is the name that the algorithms with a language model have in every stage.
const byAModel = "model"

// canAsk tells whether a language model may take a step here.
func (s *Service) canAsk(ctx context.Context, step string) bool {
	return s.LLM != nil && kset.LLMOn(ctx, step)
}

// mayAsk tells whether whoever calls has the right to spend calls of a language model. Jobs have every right.
func mayAsk(ctx context.Context) bool {
	sc := scope.Of(ctx)
	ok, _, err := access.May(ctx, access.AskQuery, access.Resource{Tenant: sc.Tenant, Namespace: sc.Namespace})
	return err == nil && ok
}

// choose builds the algorithm of a stage that the settings name, or the one with a language model when a call wants it.
// Without a language model, or without the right to ask one, the settings fall back to the standard, and a call that
// wants one is refused. The names of topics are the exception: what they show is there already, and only a job asks for
// more. The second result tells whether a model is asked.
func choose[A any](ctx context.Context, s *Service, st *algo.Stage[llmgateway.Generator, A], step string,
	wanted bool) (A, bool, error) {
	spec, can := kset.Algorithm(ctx, st.Name()), s.canAsk(ctx, step)
	may := step == NameStep || mayAsk(ctx)
	switch {
	case wanted && !may:
		var none A
		return none, false, fault.Forbidden("asking the language model takes the right to ask questions here")
	case wanted && !can:
		var none A
		return none, false, fault.Invalid("no language model is set up for this here. Ask without use_model, or " +
			"set one up in the settings")
	case wanted && spec.Name != byAModel:
		spec = algo.Spec{Name: byAModel}
	case (!can || !may) && spec.Name == byAModel:
		spec = algo.Spec{}
	}
	how, err := st.Build(s.LLM, spec, nil)
	return how, spec.Name == byAModel, err
}

// question is one call of a language model.
type question struct {
	step   string
	system string
	text   string
	answer map[string]any // the fields of the answer, each with its shape
}

// The shapes of simple fields.
var (
	aText   = map[string]any{"type": "string"}
	aNumber = map[string]any{"type": "integer"}
	aYesNo  = map[string]any{"type": "boolean"}
	texts   = map[string]any{"type": "array", "items": aText}
	numbers = map[string]any{"type": "array", "items": aNumber}
)

// objectOf is the shape of an object that has all of some fields and no others.
func objectOf(fields map[string]any) map[string]any {
	names := make([]any, 0, len(fields))
	for _, name := range sortedKeys(fields) {
		names = append(names, name)
	}
	return map[string]any{"type": "object", "additionalProperties": false, "required": names, "properties": fields}
}

// listOf is the shape of a list of such objects.
func listOf(fields map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": objectOf(fields)}
}

// oneOf is the shape of a text that is one of some words.
func oneOf(words ...any) map[string]any { return map[string]any{"type": "string", "enum": words} }

// errUnusable is an answer that nothing can be read from. The next one may well be good.
var errUnusable = errors.New("the model gave no answer that can be read")

// ask makes the call, with what people say about the namespace, and reads the answer into out.
func ask(ctx context.Context, gen llmgateway.Generator, q question, out any) error {
	schema, err := structpb.NewStruct(objectOf(q.answer))
	if err != nil {
		return err
	}
	call := &gatewayv1.CallContext{Step: q.step}
	if s, ok := scope.From(ctx); ok {
		call.Scope = &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}
	}
	spec := llmgateway.Resolve(ctx, q.step, nil)
	resp, err := gen.Generate(ctx, &gatewayv1.GenerateRequest{Context: call, Model: spec,
		System: guidance.Add(ctx, q.system), MaxTokens: spec.GetMaxTokens(), OutputSchema: schema,
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{{
			Part: &gatewayv1.ContentPart_Text{Text: q.text}}}}}})
	if err != nil {
		return fault.Unavailable("the language model did not answer: %s", Short(err.Error(), 200))
	}
	if resp.GetStructured() == nil {
		unusable(q.step)
		return errUnusable
	}
	raw, err := json.Marshal(resp.GetStructured().AsMap())
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		unusable(q.step)
		return fmt.Errorf("%w: %w", errUnusable, err)
	}
	return nil
}

// shortened cuts texts to what a model is shown.
func shortened(all []string, chars int) []string {
	out := make([]string, len(all))
	for i, t := range all {
		out[i] = Short(t, chars)
	}
	return out
}

// lines writes values as JSON, one to a line, which is how a message to a model lists things.
func lines[T any](all []T) (string, error) {
	out := ""
	for i, x := range all {
		raw, err := json.Marshal(x)
		if err != nil {
			return "", err
		}
		if i > 0 {
			out += "\n"
		}
		out += string(raw)
	}
	return out, nil
}

// sizes are the parameters that the algorithms with a model share: how many examples it is shown, and how many
// characters of each.
type sizes struct {
	Examples int `json:"examples"`
	Chars    int `json:"chars"`
}

// Check refuses calls that show nothing or too much to pay for.
func (z sizes) Check() error {
	if z.Examples < 1 || z.Examples > 20 {
		return errors.New("examples must be between 1 and 20")
	}
	if z.Chars < 50 || z.Chars > 8000 {
		return errors.New("chars must be between 50 and 8000")
	}
	return nil
}

// Checking the clusters. The distances find what may be wrong. A model can be asked to read examples of
// each case and to drop those that do not hold, with a reason that a person can follow. Nothing changes until somebody
// accepts a suggestion, by pinning two clusters as one or by taking documents out of a pin.

// CheckStep is the step of the LLM Gateway that checks clusters.
const CheckStep = "check_clusters"

// doubt is a suggestion as a checker is told about it.
type doubt struct {
	Number   int      `json:"number"`
	Advice   string   `json:"suggestion"` // misfit, split or join
	Cluster  string   `json:"cluster"`
	Other    string   `json:"other,omitempty"`
	Parts    string   `json:"parts,omitempty"`
	Examples []string `json:"examples"` // of the cluster, or of its first part
	Against  []string `json:"against"`  // the misfits, or documents of the other cluster or part
	ids      []string // of the documents in Examples
	others   []string // and in Against
}

// verdict is what a checker says about a suggestion.
type verdict struct {
	Holds bool   `json:"holds"`
	Why   string `json:"why"`
}

// checker looks into suggestions.
type checker interface {
	// Sizes are how many documents of each side it reads and how many characters of each, 0 for none.
	Sizes() (examples, chars int)
	// Check says of the suggestions, by number, which hold. One that it says nothing about holds.
	Check(ctx context.Context, all []doubt) (map[int]verdict, error)
}

// checkers are the algorithms that check the clusters.
var checkers = algo.NewStage[llmgateway.Generator, checker]("cluster_check", "distances")

// init registers the algorithms.
func init() {
	algo.Register(checkers, "distances", "Lists what the distances between documents speak against: misfits, clusters "+
		"to split and clusters to join. Needs no model.", struct{}{},
		func(llmgateway.Generator, struct{}) (checker, error) { return trusting{}, nil })
	algo.Register(checkers, byAModel, "A language model reads examples of each case that the distances find, drops "+
		"the ones that do not hold and gives a reason for the others.", sizes{Examples: 2, Chars: 400},
		func(g llmgateway.Generator, z sizes) (checker, error) { return modelChecker{z, g}, nil })
}

// Check suggests what to change about the clusters.
func (s *Service) Check(ctx context.Context, sc scope.Scope, m *pb.CheckClustersRequest) (*pb.CheckClustersResponse,
	error) {
	out := &pb.CheckClustersResponse{}
	var how checker
	var all []*suspect
	var told []doubt
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		var err error
		if how, out.ByModel, err = choose(ctx, s, checkers, CheckStep, m.UseModel); err != nil {
			return err
		}
		if all, err = x.suspects(ctx); err != nil {
			return err
		}
		told, err = x.doubts(ctx, how, all)
		return err
	})
	if err != nil {
		return nil, err
	}
	if ctx, _, err = s.Home.In(ctx, sc); err != nil {
		return nil, err
	}
	said, err := how.Check(ctx, told)
	if err != nil {
		return nil, err
	}
	for i, x := range all {
		v, known := said[i+1]
		if known && !v.Holds {
			out.Dropped++
			continue
		}
		x.Why = cmp.Or(Short(v.Why, mostSummary), x.Why)
		out.Suggestions = append(out.Suggestions, x.Suggestion)
	}
	return out, nil
}

// doubts are the suggestions with examples.
func (x *sight) doubts(ctx context.Context, how checker, all []*suspect) ([]doubt, error) {
	examples, chars := how.Sizes()
	if examples == 0 {
		return nil, nil
	}
	out := make([]doubt, len(all))
	var ids []string
	for i, s := range all {
		d := doubt{Number: i + 1, Advice: strings.ToLower(strings.TrimPrefix(s.Advice.String(), "ADVICE_")),
			Cluster: s.Name, Other: s.OtherName, Parts: s.words(), ids: x.some(s.kind, s.at, examples)}
		switch s.Advice {
		case pb.Advice_ADVICE_JOIN:
			d.others = x.some(s.kind, s.other, examples)
		case pb.Advice_ADVICE_SPLIT:
			d.ids, d.others = s.halves[0], slices.Concat(s.halves[1:]...)
		default:
			d.others = s.misfits[:min(len(s.misfits), examples)]
			d.ids = slices.DeleteFunc(d.ids, func(id string) bool { return slices.Contains(d.others, id) })
		}
		out[i], ids = d, slices.Concat(ids, d.ids, d.others)
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	read := func(ids []string) []string {
		texts := make([]string, len(ids))
		for i, id := range ids {
			texts[i] = body[id].Body
		}
		return shortened(texts, chars)
	}
	for i := range out {
		out[i].Examples, out[i].Against = read(out[i].ids), read(out[i].others)
	}
	return out, nil
}

// trusting believes the distances.
type trusting struct{}

// Sizes is nothing.
func (trusting) Sizes() (examples, chars int) { return 0, 0 }

// Check drops nothing.
func (trusting) Check(context.Context, []doubt) (map[int]verdict, error) { return nil, nil }

// modelChecker has a language model look into the suggestions.
type modelChecker struct {
	sizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelChecker) Sizes() (examples, chars int) { return m.Examples, m.Chars }

// Check makes one call, none without a suggestion.
func (m modelChecker) Check(ctx context.Context, all []doubt) (map[int]verdict, error) {
	if len(all) == 0 {
		return nil, nil
	}
	list, err := lines(all)
	if err != nil {
		return nil, err
	}
	var out struct {
		Suggestions []struct {
			Number int `json:"number"`
			verdict
		} `json:"suggestions"`
	}
	err = ask(ctx, m.gen, question{step: CheckStep, system: prompts.Text("clusters/check"),
		text: prompts.Fill("clusters/check_message", "suggestions", list),
		answer: map[string]any{"suggestions": listOf(map[string]any{"number": aNumber, "holds": aYesNo,
			"why": aText})}}, &out)
	if err != nil {
		return nil, err
	}
	said := map[int]verdict{}
	for _, v := range out.Suggestions {
		said[v.Number] = v.verdict
	}
	return said, nil
}

// What a cloned namespace must not take over from its source as it was: the work of a language model that was under
// way.

// CloseCloned stops the labellings that ran in the source, so that a clone spends nothing until somebody asks for it.
func CloseCloned(ctx context.Context, _, to *store.Store) error {
	_, err := to.Update(ctx, labellings, expr.Eq("state", running), "",
		store.Row{"state": stopped, "note": "It was running when the namespace was cloned"})
	return err
}

// Summing a cluster up. What can be counted is said without a model: how many documents there are and when they came,
// what stands most often in the places where they differ, which patterns a topic is made of. A model can be asked to
// read a few of the documents and say what they are about, what the cause may be and what to look at next.

const (
	// ExplainStep is the step of the LLM Gateway that explains a cluster.
	ExplainStep = "explain_cluster"

	mostNext    = 5
	mostPoints  = 8
	mostSaid    = 600
	usualValue  = 0.4 // the share that a value needs to be told as the usual one
	fewPatterns = 3
)

// about is a cluster as an explainer is told about it.
type about struct {
	Kind     string
	Name     string
	Points   []string
	Examples []string
}

// insight is what an explainer adds to the numbers.
type insight struct {
	About string   `json:"about"`
	Cause string   `json:"cause"`
	Next  []string `json:"next"`
}

// explainer says what a cluster is about.
type explainer interface {
	// Sizes are how many documents it reads and how many characters of each, 0 for none.
	Sizes() (examples, chars int)
	Explain(ctx context.Context, a about) (insight, error)
}

// explainers are the algorithms that explain a cluster.
var explainers = algo.NewStage[llmgateway.Generator, explainer]("cluster_explain", "numbers")

// init registers the algorithms.
func init() {
	algo.Register(explainers, "numbers", "Says what can be counted about a cluster and nothing else. Needs no model.",
		struct{}{}, func(llmgateway.Generator, struct{}) (explainer, error) { return onlyNumbers{}, nil })
	algo.Register(explainers, byAModel, "A language model reads a few documents of the cluster and says what they are "+
		"about, what the cause may be and what to look at next.", sizes{Examples: 6, Chars: 1500},
		func(g llmgateway.Generator, z sizes) (explainer, error) { return modelExplainer{z, g}, nil })
}

// Explain sums a cluster up.
func (s *Service) Explain(ctx context.Context, sc scope.Scope, m *pb.ExplainClusterRequest) (*pb.Explanation, error) {
	var out *pb.Explanation
	var how explainer
	var told about
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		kind, i, err := x.find(m.Id)
		if err != nil {
			return err
		}
		var model bool
		if how, model, err = choose(ctx, s, explainers, ExplainStep, m.UseModel); err != nil {
			return err
		}
		if out, err = x.explained(ctx, kind, i); err != nil {
			return err
		}
		out.ByModel = model
		told, err = x.told(ctx, how, kind, i, out)
		return err
	})
	if err != nil {
		return nil, err
	}
	if ctx, _, err = s.Home.In(ctx, sc); err != nil {
		return nil, err
	}
	got, err := how.Explain(ctx, told)
	if err != nil {
		return nil, err
	}
	out.About, out.Cause = clean(got.About, mostSaid), clean(got.Cause, mostSaid)
	for _, n := range got.Next[:min(len(got.Next), mostNext)] {
		if n = clean(n, mostSummary); n != "" {
			out.Next = append(out.Next, n)
		}
	}
	return out, nil
}

// explained is what can be counted.
func (x *sight) explained(ctx context.Context, kind pb.Kind, i int) (*pb.Explanation, error) {
	name, err := x.nameOf(ctx, kind, i)
	if err != nil {
		return nil, err
	}
	in := x.within(kind, i)
	out := &pb.Explanation{Id: x.idOf(kind, i), Name: name, Documents: basic.Int32(len(in)),
		Points: []string{x.whenCame(in)}}
	var more []string
	if kind == pb.Kind_KIND_PATTERN {
		more, err = x.usualValues(ctx, i, in)
	} else {
		more, err = x.madeOf(ctx, i, len(in))
	}
	out.Points = append(out.Points, more[:min(len(more), mostPoints-1)]...)
	return out, err
}

// whenCame says when the documents came.
func (x *sight) whenCame(in []int) string {
	now := time.Now()
	since := now.Add(-usually)
	var t tally
	for _, d := range in {
		t.add(x.c.docs[d].taken, since.UnixMicro(), since.Add(-usually).UnixMicro())
	}
	first, last := time.UnixMicro(x.c.docs[in[len(in)-1]].taken), time.UnixMicro(x.c.docs[in[0]].taken)
	span := "all on " + last.UTC().Format("2 January 2006")
	if f, l := first.UTC().Format("2 January 2006"), last.UTC().Format("2 January 2006"); f != l {
		span = "from " + f + " to " + l
	}
	return fmt.Sprintf("%s came in, %s. %d of them in the last 7 days, %d in the 7 days before.",
		many(len(in), "document"), span, t.came, t.before)
}

// usualValues says what stands most often in the places where the documents of a pattern differ.
func (x *sight) usualValues(ctx context.Context, i int, in []int) ([]string, error) {
	ds, _, err := x.differences(ctx, i, in)
	if err != nil {
		return nil, err
	}
	n := int32(min(len(in), setSide+1)) //nolint:gosec // about sixty
	var out []string
	for _, d := range ds {
		if len(d.Values) == 0 || d.Before == "" {
			continue
		}
		most := d.Values[0]
		if most.Text == "" || float64(most.Documents) < usualValue*float64(n) {
			continue
		}
		out = append(out, fmt.Sprintf("After “%s” there is mostly “%s”: in %d of %d documents that were compared.",
			d.Before, most.Text, most.Documents, n))
	}
	return out, nil
}

// madeOf says which patterns a topic is made of, and what is near it.
func (x *sight) madeOf(ctx context.Context, t, all int) ([]string, error) {
	var of []int
	loose := 0
	for i, p := range x.g.patterns {
		switch {
		case x.g.topicOf[i] != t:
		case p.Texts < x.g.minSize:
			loose += p.Texts
		default:
			of = append(of, i)
		}
	}
	names, err := x.lines(ctx, of[:min(len(of), fewPatterns)])
	if err != nil {
		return nil, err
	}
	var out []string
	for _, i := range of[:min(len(of), fewPatterns)] {
		n := x.g.patterns[i].Texts
		out = append(out, fmt.Sprintf("%s (%d%%) follow the pattern “%s”.", many(n, "document"), 100*n/all,
			names[i].Name))
	}
	if loose > 0 {
		out = append(out, fmt.Sprintf("%s in no pattern.", many(loose, "document")))
	}
	if near := x.g.topics[t].Nearest; near >= 0 {
		name, _, err := x.called(ctx, near)
		if err != nil {
			return nil, err
		}
		out = append(out, "The nearest other topic is “"+name+"”.")
	}
	return out, nil
}

// told gathers what an explainer is told, and notes the documents that it is shown.
func (x *sight) told(ctx context.Context, how explainer, kind pb.Kind, i int, out *pb.Explanation) (about, error) {
	a := about{Kind: kindWord(kind), Name: out.Name, Points: out.Points}
	examples, chars := how.Sizes()
	if examples == 0 {
		return a, nil
	}
	ids := x.some(kind, i, examples)
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return a, err
	}
	for _, id := range ids {
		d := body[id]
		a.Examples = append(a.Examples, Short(d.Body, chars))
		out.Read = append(out.Read, &pb.Document{Id: id, Title: d.Name(), Date: d.Date,
			Line: Short(opening(id, d.Body).Quote, lineLong)})
	}
	return a, nil
}

// some are documents that show what a cluster is like: for a topic those of its patterns, and else ones that are
// evenly taken, the central one first.
func (x *sight) some(kind pb.Kind, i, n int) []string {
	var out []string
	if kind == pb.Kind_KIND_TOPIC {
		out = x.examples(i, n)
	} else {
		out = []string{x.c.central(x.g.patterns[i])}
	}
	in := x.within(kind, i)
	few := min(n, len(in))
	for k := range few {
		if id := x.c.docs[in[k*len(in)/few]].id; len(out) < n && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// onlyNumbers adds nothing to the numbers.
type onlyNumbers struct{}

// Sizes is nothing.
func (onlyNumbers) Sizes() (examples, chars int) { return 0, 0 }

// Explain says nothing more.
func (onlyNumbers) Explain(context.Context, about) (insight, error) { return insight{}, nil }

// modelExplainer has a language model read documents of the cluster.
type modelExplainer struct {
	sizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelExplainer) Sizes() (examples, chars int) { return m.Examples, m.Chars }

// Explain makes one call.
func (m modelExplainer) Explain(ctx context.Context, a about) (out insight, err error) {
	list, err := lines(a.Examples)
	if err != nil {
		return out, err
	}
	err = ask(ctx, m.gen, question{step: ExplainStep, system: prompts.Text("clusters/explain"),
		text: prompts.Fill("clusters/explain_message", "kind", a.Kind, "name", a.Name, "points",
			strings.Join(a.Points, "\n"), "examples", list),
		answer: map[string]any{"about": aText, "cause": aText, "next": texts}}, &out)
	return out, err
}

// The centres of topics are kept from one look to the next, so that a topic stays the same topic while documents come
// and go. They move a little with the documents. A new search runs only when there are twice as many points as at the
// last one, or half as many, or when the centres do not fit any more.

const (
	// worn is the part of its first fit that is left of centres which are looked for again.
	worn = 0.9
	// better is how much better new centres must fit than the known ones to take their place.
	better = 1.02
)

// fit is the centres of topics, and how they were when they were found.
type fit struct {
	centres [][]float32
	points  int
	good    float64
	step    int64 // of the corpus they were moved for
}

// fitOf is the centres for a number of topics, 0 for the suggested one.
func (x *sight) fitOf(ctx context.Context, g *grouped, topics int) (*fit, error) {
	c := x.c
	key := fmt.Sprintf("%s %d %s", foundBy(g.from), topics, c.chosen)
	if g.inside.on {
		key += fmt.Sprintf(" in %d %s %s", g.inside.by, g.inside.of, g.inside.label)
	}
	if g.from == pb.By_BY_MEANING {
		key += " " + c.model
	}
	f, err := x.known(ctx, key, g.points.Dims)
	if err != nil {
		return nil, err
	}
	if f != nil && f.step == c.step {
		return f, nil
	}
	n := len(g.points.Vectors)
	if f != nil {
		good := 0.0
		f.centres, good = c.topicer.Move(g.points, f.centres)
		f.step = c.step
		if n < 2*f.points && 2*n > f.points && good >= worn*f.good {
			return f, nil
		}
		f.good = good
	}
	fresh := &fit{points: n, step: c.step}
	if topics == 0 {
		topics = Suggest(g.points, c.topicer)
	}
	fresh.centres, fresh.good = c.topicer.Move(g.points, c.topicer.Centres(g.points, topics))
	if f != nil && len(f.centres) == len(fresh.centres) && fresh.good < better*f.good {
		fresh.centres, fresh.good = f.centres, f.good
	}
	c.fits[key] = fresh
	return fresh, x.keepFit(ctx, key, fresh)
}

// known is a fit from memory or from the store, nil when there is none.
func (x *sight) known(ctx context.Context, key string, dims int) (*fit, error) {
	if f := x.c.fits[key]; f != nil {
		return f, nil
	}
	r, err := x.st.Get(ctx, fits, key)
	if err != nil || r == nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(store.Str(r, "centres"))
	if err != nil || dims == 0 || len(raw) == 0 || len(raw)%(4*dims) != 0 {
		return nil, nil
	}
	f := &fit{points: int(store.Int(r, "points")), good: store.Float(r, "fit"), step: -1}
	for at := 0; at < len(raw); at += 4 * dims {
		v := make([]float32, dims)
		for i := range v {
			v[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[at+4*i:]))
		}
		f.centres = append(f.centres, v)
	}
	x.c.fits[key] = f
	return f, nil
}

// keepFit writes new centres to the store. Two people may look at once, and then the last one counts.
func (x *sight) keepFit(ctx context.Context, key string, f *fit) error {
	var raw []byte
	for _, c := range f.centres {
		for _, v := range c {
			raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(v))
		}
	}
	row := store.Row{"id": key, "centres": base64.StdEncoding.EncodeToString(raw), "points": f.points, "fit": f.good}
	return x.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := x.st.Delete(ctx, fits, expr.Eq("id", key)); err != nil {
			return err
		}
		return x.st.InsertMany(ctx, fits, []store.Row{row})
	})
}

// pack writes a vector as text, a byte for each value.
func pack(v []float32) string {
	small := Shrink(v).Small
	b := make([]byte, len(small))
	for i, x := range small {
		b[i] = byte(x)
	}
	return packed + base64.StdEncoding.EncodeToString(b)
}

// packed marks vectors with a byte for each value. Those without it have four.
const packed = "b:"

// unpack reads it back.
func unpack(s string) (Vector, error) {
	small := len(s) > len(packed) && s[:len(packed)] == packed
	if small {
		s = s[len(packed):]
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || !small && len(b)%4 != 0 {
		return Vector{}, errors.Join(errors.New("a vector of a document is not readable"), err)
	}
	if small {
		out := make([]float32, len(b))
		for i, x := range b {
			out[i] = float32(int8(x)) //nolint:gosec // it was one before
		}
		return Shrink(out), nil
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return Shrink(out), nil
}

// How clusters grow: their documents counted by the hour, day, week, month or year. A document counts on the day it is
// about, and one that names no day when it came.

const (
	mostGrowing = 100
	// Few documents with a day long before the others, such as an old report, would leave no room for the rest. The
	// time starts where all but this share of the documents are, when that makes it much shorter.
	longAgo     = 0.01
	muchShorter = 4
)

// Growth counts the documents of clusters over time.
func (s *Service) Growth(ctx context.Context, sc scope.Scope, m *pb.GetClusterGrowthRequest) (*pb.ClusterGrowth,
	error) {
	out := &pb.ClusterGrowth{}
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		rows, of, err := x.rows(ctx, m.Id)
		if err != nil {
			return err
		}
		var at []int64
		var in []int
		days := false
		for i, d := range x.c.docs {
			if x.c.leaf(i) < 0 {
				continue
			}
			row, ok := of(x.holding(pb.Kind_KIND_PATTERN, i))
			if !ok {
				continue
			}
			when := d.taken
			if d.about != 0 {
				when, days = d.about, true
			}
			at, in = append(at, when), append(in, row)
		}
		if len(at) == 0 {
			return nil
		}
		from, to := spanOf(at)
		if m.Since != nil {
			from = m.Since.AsTime().UTC()
			to = basic.Later(from, to)
		}
		out.Step = stepFor(from, to, days)
		starts := stepsOf(out.Step, from, to)
		for _, t := range starts {
			out.Starts = append(out.Starts, timestamppb.New(t))
		}
		tallied(at, in, starts, rows, out)
		return nil
	})
	return out, err
}

// rows are the clusters whose growth is asked for, and which of them the documents of a pattern belong to, -1 for none
// of them. ok is false for documents that are not asked about.
func (x *sight) rows(ctx context.Context, id string) ([]*pb.Growth, func(pattern int) (int, bool), error) {
	if id == "" {
		all := make([]int, len(x.g.topics))
		for t := range all {
			all[t] = t
		}
		rows, err := x.growing(ctx, pb.Kind_KIND_TOPIC, all)
		return rows, func(p int) (int, bool) { return x.g.topicOf[p], true }, err
	}
	kind, at, err := x.find(id)
	if err != nil {
		return nil, nil, err
	}
	if kind == pb.Kind_KIND_PATTERN {
		rows, err := x.growing(ctx, kind, []int{at})
		return rows, func(p int) (int, bool) { return 0, p == at }, err
	}
	var own []int
	for i, p := range x.g.patterns {
		if x.g.topicOf[i] == at && p.Texts >= x.g.minSize && len(own) < mostGrowing {
			own = append(own, i)
		}
	}
	row := map[int]int{}
	for k, i := range own {
		row[i] = k
	}
	rows, err := x.growing(ctx, pb.Kind_KIND_PATTERN, own)
	return rows, func(p int) (int, bool) {
		if k, ok := row[p]; ok {
			return k, true
		}
		return -1, x.g.topicOf[p] == at
	}, err
}

// growing are rows for some clusters of one kind, still without numbers.
func (x *sight) growing(ctx context.Context, kind pb.Kind, all []int) ([]*pb.Growth, error) {
	if kind == pb.Kind_KIND_PATTERN {
		if _, err := x.lines(ctx, all); err != nil {
			return nil, err
		}
	}
	out := []*pb.Growth{}
	for _, i := range all {
		name, err := x.nameOf(ctx, kind, i)
		if err != nil {
			return nil, err
		}
		var n int
		if kind == pb.Kind_KIND_PATTERN {
			n = x.g.patterns[i].Texts
		} else {
			n = x.g.topics[i].Texts
		}
		out = append(out, &pb.Growth{Id: x.idOf(kind, i), Kind: kind, Name: name, Documents: basic.Int32(n)})
	}
	return out, nil
}

// spanOf is the time that some moments cover, without a few that are long before the others.
func spanOf(at []int64) (from, to time.Time) {
	sorted := slices.Sorted(slices.Values(at))
	first, last := sorted[0], sorted[len(sorted)-1]
	if most := sorted[int(longAgo*float64(len(sorted)))]; (last - first) > muchShorter*(last-most) {
		first = most
	}
	return time.UnixMicro(first).UTC(), time.UnixMicro(last).UTC()
}

// stepFor is the step that shows a time in a few dozen parts. Documents that only name a day are not counted by hours.
func stepFor(from, to time.Time, days bool) pb.Step {
	switch long := to.Sub(from); {
	case long <= 3*day && !days:
		return pb.Step_STEP_HOUR
	case long <= 92*day:
		return pb.Step_STEP_DAY
	case long <= 2*366*day:
		return pb.Step_STEP_WEEK
	case long <= 10*366*day:
		return pb.Step_STEP_MONTH
	}
	return pb.Step_STEP_YEAR
}

// startOf is where the step starts that a moment is in, and next is the start of the one after it.
func startOf(step pb.Step, t time.Time) (start, next time.Time) {
	y, m, d := t.Date()
	switch step {
	case pb.Step_STEP_HOUR:
		start = t.Truncate(time.Hour)
		return start, start.Add(time.Hour)
	case pb.Step_STEP_WEEK:
		start = time.Date(y, m, d-(int(t.Weekday())+6)%7, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(0, 0, 7)
	case pb.Step_STEP_MONTH:
		start = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(0, 1, 0)
	case pb.Step_STEP_YEAR:
		start = time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(1, 0, 0)
	}
	start = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 0, 1)
}

// stepsOf are the starts of all steps from one moment to another.
func stepsOf(step pb.Step, from, to time.Time) []time.Time {
	var out []time.Time
	for start, next := startOf(step, from); !start.After(to); start, next = startOf(step, next) {
		out = append(out, start)
	}
	return out
}

// tallied counts documents by step, for all and for each row.
func tallied(at []int64, in []int, starts []time.Time, rows []*pb.Growth, out *pb.ClusterGrowth) {
	edges := make([]int64, len(starts))
	for i, t := range starts {
		edges[i] = t.UnixMicro()
	}
	out.Documents = make([]int32, len(starts))
	for _, r := range rows {
		r.Came = make([]int32, len(starts))
	}
	for i, t := range at {
		k, exact := slices.BinarySearch(edges, t)
		if !exact {
			k--
		}
		if k < 0 {
			out.Earlier++
			continue
		}
		out.Documents[k]++
		if in[i] >= 0 {
			rows[in[i]].Came[k]++
		}
	}
	out.Growth = rows
}

// ClustersService over the domain.

// Handler serves the domain.
type Handler struct {
	S *Service
}

var _ clustersv1connect.ClustersServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return clustersv1connect.NewClustersServiceHandler(h, opts...)
}

// GetClusters groups the documents.
func (h *Handler) GetClusters(ctx context.Context, r *connect.Request[pb.GetClustersRequest]) (
	*connect.Response[pb.Clusters], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClustersRequest) (*pb.Clusters, error) {
		return h.S.All(ctx, sc, m.View)
	})
}

// GetCluster reads one cluster.
func (h *Handler) GetCluster(ctx context.Context, r *connect.Request[pb.GetClusterRequest]) (
	*connect.Response[pb.Cluster], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterRequest) (*pb.Cluster, error) {
		return h.S.One(ctx, sc, m)
	})
}

// PinCluster keeps a cluster in the graph.
func (h *Handler) PinCluster(ctx context.Context, r *connect.Request[pb.PinClusterRequest]) (
	*connect.Response[pb.Pin], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PinClusterRequest) (*pb.Pin, error) {
		return h.S.Pin(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// UnpinCluster takes a cluster out of the graph.
func (h *Handler) UnpinCluster(ctx context.Context, r *connect.Request[pb.UnpinClusterRequest]) (
	*connect.Response[pb.UnpinClusterResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.UnpinClusterRequest) (
		*pb.UnpinClusterResponse, error) {
		kept, err := h.S.Unpin(ctx, sc, m.PinId, rpc.By(ctx, m.Author))
		return &pb.UnpinClusterResponse{EntityKept: kept}, err
	})
}

// ChangePin takes documents out of a pin or puts them back.
func (h *Handler) ChangePin(ctx context.Context, r *connect.Request[pb.ChangePinRequest]) (*connect.Response[pb.Pin],
	error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ChangePinRequest) (*pb.Pin, error) {
		return h.S.Change(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// ReadPattern makes records of the documents of a pattern.
func (h *Handler) ReadPattern(ctx context.Context, r *connect.Request[pb.ReadPatternRequest]) (
	*connect.Response[pb.Pin], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ReadPatternRequest) (*pb.Pin, error) {
		return h.S.ReadPattern(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// FindClusters says which patterns documents follow.
func (h *Handler) FindClusters(ctx context.Context, r *connect.Request[pb.FindClustersRequest]) (
	*connect.Response[pb.FindClustersResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.FindClustersRequest) (*pb.FindClustersResponse,
		error) {
		return h.S.Find(ctx, sc, m)
	})
}

// ExplainCluster sums a cluster up.
func (h *Handler) ExplainCluster(ctx context.Context, r *connect.Request[pb.ExplainClusterRequest]) (
	*connect.Response[pb.Explanation], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ExplainClusterRequest) (*pb.Explanation, error) {
		return h.S.Explain(ctx, sc, m)
	})
}

// CheckClusters suggests what to change.
func (h *Handler) CheckClusters(ctx context.Context, r *connect.Request[pb.CheckClustersRequest]) (
	*connect.Response[pb.CheckClustersResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CheckClustersRequest) (*pb.CheckClustersResponse,
		error) {
		return h.S.Check(ctx, sc, m)
	})
}

// RegroupClusters puts topics into groups.
func (h *Handler) RegroupClusters(ctx context.Context, r *connect.Request[pb.RegroupClustersRequest]) (
	*connect.Response[pb.RegroupClustersResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.RegroupClustersRequest) (
		*pb.RegroupClustersResponse, error) {
		return h.S.Regroup(ctx, sc, m)
	})
}

// GetClusterNews says what came.
func (h *Handler) GetClusterNews(ctx context.Context, r *connect.Request[pb.GetClusterNewsRequest]) (
	*connect.Response[pb.ClusterNews], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterNewsRequest) (*pb.ClusterNews, error) {
		return h.S.News(ctx, sc, m)
	})
}

// GetClusterMap places clusters on a plane.
func (h *Handler) GetClusterMap(ctx context.Context, r *connect.Request[pb.GetClusterMapRequest]) (
	*connect.Response[pb.ClusterMap], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterMapRequest) (*pb.ClusterMap, error) {
		return h.S.Map(ctx, sc, m)
	})
}

// GetClusterGrowth counts documents over time.
func (h *Handler) GetClusterGrowth(ctx context.Context, r *connect.Request[pb.GetClusterGrowthRequest]) (
	*connect.Response[pb.ClusterGrowth], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterGrowthRequest) (*pb.ClusterGrowth,
		error) {
		return h.S.Growth(ctx, sc, m)
	})
}

// ListClusterSources says what documents can be grouped by.
func (h *Handler) ListClusterSources(ctx context.Context, r *connect.Request[pb.ListClusterSourcesRequest]) (
	*connect.Response[pb.ListClusterSourcesResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListClusterSourcesRequest) (
		*pb.ListClusterSourcesResponse, error) {
		return h.S.Sources(ctx, sc)
	})
}

// GetClusterLevels compares numbers of topics.
func (h *Handler) GetClusterLevels(ctx context.Context, r *connect.Request[pb.GetClusterLevelsRequest]) (
	*connect.Response[pb.ClusterLevels], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterLevelsRequest) (*pb.ClusterLevels,
		error) {
		return h.S.Levels(ctx, sc, m)
	})
}

// PlanLabelling says how many calls labelling takes.
func (h *Handler) PlanLabelling(ctx context.Context, r *connect.Request[pb.PlanLabellingRequest]) (
	*connect.Response[pb.LabellingPlan], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PlanLabellingRequest) (*pb.LabellingPlan, error) {
		return h.S.PlanLabels(ctx, sc, m)
	})
}

// StartLabelling has a language model label the documents.
func (h *Handler) StartLabelling(ctx context.Context, r *connect.Request[pb.StartLabellingRequest]) (
	*connect.Response[pb.Labelling], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.StartLabellingRequest) (*pb.Labelling, error) {
		return h.S.StartLabels(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// ChangeLabelling stops a labelling or has it go on.
func (h *Handler) ChangeLabelling(ctx context.Context, r *connect.Request[pb.ChangeLabellingRequest]) (
	*connect.Response[pb.Labelling], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ChangeLabellingRequest) (*pb.Labelling, error) {
		return h.S.ChangeLabels(ctx, sc, m)
	})
}

// DeleteLabelling forgets a labelling.
func (h *Handler) DeleteLabelling(ctx context.Context, r *connect.Request[pb.DeleteLabellingRequest]) (
	*connect.Response[pb.DeleteLabellingResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.DeleteLabellingRequest) (
		*pb.DeleteLabellingResponse, error) {
		return &pb.DeleteLabellingResponse{}, h.S.DeleteLabels(ctx, sc, m.Id)
	})
}

// ListLabellings lists the labellings.
func (h *Handler) ListLabellings(ctx context.Context, r *connect.Request[pb.ListLabellingsRequest]) (
	*connect.Response[pb.ListLabellingsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListLabellingsRequest) (
		*pb.ListLabellingsResponse, error) {
		return h.S.ListLabels(ctx, sc)
	})
}

// What the domain reports about its work, besides the requests, jobs and model calls that are measured elsewhere.

// The steps of the work, as the metrics name them.
const (
	stepTake   = "take"   // the wordings of documents are kept
	stepRead   = "read"   // an embedding model read documents
	stepLabel  = "label"  // a language model labelled texts
	stepFollow = "follow" // documents joined a pinned cluster
)

// counted reports how many documents a step was done for.
func counted(step string, n int) {
	if n > 0 {
		telemetry.Count("argus.clusters.documents", float64(n), map[string]string{"step": step})
	}
}

// unusable reports an answer of a language model that cannot be used.
func unusable(step string) {
	telemetry.Count("argus.llm.unusable", 1, map[string]string{"step": step})
}

// What came since a moment: the time since then is compared with as much time before it. The numbers need no model.
// A model can be asked to word a report about them.

const (
	// NewsStep is the step of the LLM Gateway that writes a report.
	NewsStep = "report_clusters"

	day       = 24 * time.Hour
	usually   = 7 * day // how far back news go
	mostNews  = 50
	someCame  = 3  // the documents that make a change worth telling
	toldNews  = 15 // the changes that a model is told
	mostReply = 2000
)

// change is a piece of news as a reporter is told about it.
type change struct {
	Trend   string `json:"trend"`
	What    string `json:"what"` // pattern or topic
	Name    string `json:"name"`
	Came    int32  `json:"came"`
	Before  int32  `json:"came_before"`
	All     int32  `json:"documents"`
	Example string `json:"example,omitempty"`
}

// period is the time that news are about.
type period struct {
	Since, Until time.Time
	Came, Before int32
}

// reporter words what changed.
type reporter interface {
	// Sizes are how many examples it wants and how many characters of each, 0 for none.
	Sizes() (examples, chars int)
	Report(ctx context.Context, p period, all []change) (string, error)
}

// reporters are the algorithms that word a report.
var reporters = algo.NewStage[llmgateway.Generator, reporter]("cluster_news", "numbers")

// init registers the algorithms.
func init() {
	algo.Register(reporters, "numbers", "Says how many documents came and which patterns and topics are new, growing "+
		"or quiet, in a few sentences made from the numbers. Needs no model.", struct{}{},
		func(llmgateway.Generator, struct{}) (reporter, error) { return byNumbers{}, nil })
	algo.Register(reporters, byAModel, "A language model writes a short report from the same numbers and an example "+
		"of each change.", sizes{Examples: 10, Chars: 400}, func(g llmgateway.Generator, z sizes) (reporter, error) {
		return modelReporter{z, g}, nil
	})
}

// News says what came since a moment.
func (s *Service) News(ctx context.Context, sc scope.Scope, m *pb.GetClusterNewsRequest) (*pb.ClusterNews, error) {
	now := time.Now()
	since := now.Add(-usually)
	if m.Since != nil {
		since = m.Since.AsTime()
	}
	if !since.Before(now) || since.Unix() <= 0 {
		return nil, fault.Invalid("since must be a moment in the past")
	}
	out := &pb.ClusterNews{Since: timestamppb.New(since), Before: timestamppb.New(since.Add(since.Sub(now)))}
	var all []change
	var how reporter
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		var err error
		if how, out.ByModel, err = choose(ctx, s, reporters, NewsStep, m.UseModel); err != nil {
			return err
		}
		if err := x.news(ctx, since, now, out); err != nil {
			return err
		}
		all, err = x.changes(ctx, how, out.News)
		return err
	})
	if err != nil {
		return nil, err
	}
	ctx, _, err = s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	out.Report, err = how.Report(ctx, period{since, now, out.Came, out.CameBefore}, all)
	return out, err
}

// tally counts the documents of a cluster by when they came.
type tally struct{ all, came, before int }

// add counts a document that came at a moment.
func (t *tally) add(taken, since, start int64) {
	t.all++
	switch {
	case taken >= since:
		t.came++
	case taken >= start:
		t.before++
	}
}

// trend is what the numbers say, unspecified when nothing much happened.
func (t tally) trend() pb.Trend {
	switch {
	case t.came == t.all:
		return pb.Trend_TREND_NEW
	case t.came >= someCame && t.came >= 2*t.before:
		return pb.Trend_TREND_GROWING
	case t.came == 0 && t.before >= someCame:
		return pb.Trend_TREND_QUIET
	}
	return pb.Trend_TREND_UNSPECIFIED
}

// moved is a cluster with something to tell.
type moved struct {
	tally
	kind pb.Kind
	i    int
}

// news counts the documents of every pattern and topic since a moment and in as much time before it.
func (x *sight) news(ctx context.Context, since, now time.Time, out *pb.ClusterNews) error {
	from, start := since.UnixMicro(), since.Add(since.Sub(now)).UnixMicro()
	patterns, topics := make([]tally, len(x.g.patterns)), make([]tally, len(x.g.topics))
	var total tally
	for i, d := range x.c.docs {
		if x.c.leaf(i) < 0 {
			continue
		}
		p := x.holding(pb.Kind_KIND_PATTERN, i)
		for _, t := range []*tally{&total, &patterns[p], &topics[x.g.topicOf[p]]} {
			t.add(d.taken, from, start)
		}
	}
	out.Came, out.CameBefore = basic.Int32(total.came), basic.Int32(total.before)
	var found []moved
	whole := map[tally]bool{}
	for i, t := range patterns {
		if t.all >= x.g.minSize && t.trend() != 0 {
			found = append(found, moved{t, pb.Kind_KIND_PATTERN, i})
			whole[tally{x.g.topicOf[i], t.all, 0}] = true
		}
	}
	for i, t := range topics {
		if t.all >= x.g.minSize && t.trend() != 0 && !whole[tally{i, t.all, 0}] {
			found = append(found, moved{t, pb.Kind_KIND_TOPIC, i})
		}
	}
	slices.SortStableFunc(found, func(a, b moved) int { return cmp.Compare(b.size(), a.size()) })
	return x.tellNews(ctx, found[:min(len(found), mostNews)], out)
}

// size is how large a change is.
func (t tally) size() int { return max(t.came-t.before, t.before-t.came) }

// tellNews writes the changes with the names of their clusters.
func (x *sight) tellNews(ctx context.Context, found []moved, out *pb.ClusterNews) error {
	for _, m := range found {
		name, err := x.nameOf(ctx, m.kind, m.i)
		if err != nil {
			return err
		}
		n := &pb.News{Trend: m.trend(), Kind: m.kind, Name: name, Came: basic.Int32(m.came),
			CameBefore: basic.Int32(m.before),
			Documents:  basic.Int32(m.all), Id: x.idOf(m.kind, m.i)}
		out.News = append(out.News, n)
	}
	return nil
}

// idOf names a cluster.
func (x *sight) idOf(kind pb.Kind, i int) string {
	if kind == pb.Kind_KIND_TOPIC {
		return x.topicID(i)
	}
	return x.patternID(i)
}

// changes are the largest changes as a reporter is told about them.
func (x *sight) changes(ctx context.Context, how reporter, all []*pb.News) ([]change, error) {
	examples, chars := how.Sizes()
	var ids []string
	for _, n := range all[:min(len(all), examples)] {
		ids = append(ids, centralOf(n.Id))
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []change
	for i, n := range all {
		c := change{Trend: strings.ToLower(strings.TrimPrefix(n.Trend.String(), "TREND_")), What: kindWord(n.Kind),
			Name: n.Name, Came: n.Came, Before: n.CameBefore, All: n.Documents}
		if i < len(ids) {
			c.Example = Short(body[ids[i]].Body, chars)
		}
		out = append(out, c)
	}
	return out, nil
}

// centralOf is the central document of a cluster, from its id.
func centralOf(id string) string { return id[strings.Index(id, ":")+1:] }

// byNumbers makes sentences of the numbers.
type byNumbers struct{}

// Sizes is nothing.
func (byNumbers) Sizes() (examples, chars int) { return 0, 0 }

// Report says how many documents came, how many clusters changed, and which changed the most.
func (byNumbers) Report(_ context.Context, p period, all []change) (string, error) {
	span := days(p.Until.Sub(p.Since))
	out := []string{fmt.Sprintf("%s came in the last %s, after %d in the %s before.", many(int(p.Came), "document"),
		span, p.Before, span)}
	n := map[string]int{}
	for _, c := range all {
		n[c.Trend]++
	}
	var parts []string
	for _, trend := range []string{"new", "growing", "quiet"} {
		if n[trend] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n[trend], trend))
		}
	}
	if len(parts) == 0 {
		return out[0] + " No cluster changed much.", nil
	}
	out = append(out, "Of the patterns and topics, "+strings.Join(parts, ", ")+".")
	for _, c := range all[:min(3, len(all))] {
		out = append(out, fmt.Sprintf("“%s”: %s, %d before.", c.Name, many(int(c.Came), "document"), c.Before))
	}
	return strings.Join(out, " "), nil
}

// many is a number with what it counts.
func many(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// days is a length of time in days, or in hours when it is short.
func days(d time.Duration) string {
	if d < 2*day {
		return many(max(1, int(d.Round(time.Hour)/time.Hour)), "hour")
	}
	return many(int(d.Round(day)/day), "day")
}

// modelReporter has a language model write the report.
type modelReporter struct {
	sizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelReporter) Sizes() (examples, chars int) { return m.Examples, m.Chars }

// Report makes one call, none when nothing changed.
func (m modelReporter) Report(ctx context.Context, p period, all []change) (string, error) {
	plain, err := byNumbers{}.Report(ctx, p, all)
	if err != nil || len(all) == 0 {
		return plain, err
	}
	list, err := lines(all[:min(len(all), toldNews)])
	if err != nil {
		return "", err
	}
	var out struct {
		Report string `json:"report"`
	}
	err = ask(ctx, m.gen, question{step: NewsStep, system: prompts.Text("clusters/report"),
		text:   prompts.Fill("clusters/report_message", "numbers", plain, "changes", list),
		answer: map[string]any{"report": aText}}, &out)
	if err != nil {
		return "", err
	}
	return clean(out.Report, mostReply), nil
}

// clean is a text of a model without spaces around it, cut when it is very long. Its line breaks stay.
func clean(s string, most int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "…"
	}
	return s
}

// The map of the clusters. Topics are placed by what they mean, the patterns of a topic by what their usual documents
// mean, and the documents of a pattern by their wording. Only the largest are placed, so the picture is small however
// many documents there are.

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
	placer Placer
	lately []int // of each pattern, the documents that came lately
}

// pictured starts a picture.
func (x *sight) pictured(ctx context.Context) (*picture, error) {
	how, err := Plane.Build(struct{}{}, kset.Algorithm(ctx, Plane.Name()), nil)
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
func (p *picture) vectors(patterns []int) []Vector {
	out := make([]Vector, len(patterns))
	for k, i := range patterns {
		if out[k] = p.g.points.Vectors[p.c.pointOf[p.g.patterns[i].Medoid]]; out[k].Empty() {
			out[k] = Dense(p.g.topics[p.g.topicOf[i]].Centre)
		}
	}
	return out
}

// place finds the places of patterns.
func (p *picture) place(patterns []int) []At {
	return p.placer.Place(Apart(p.vectors(patterns), p.g.points.Dims))
}

// spots writes patterns with their places.
func (p *picture) spots(patterns []int, at []At) []*pb.Spot {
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
	centres := make([]Vector, len(p.g.topics))
	lately := make([]int, len(p.g.topics))
	for t, x := range p.g.topics {
		centres[t] = Dense(x.Centre)
	}
	for i, n := range p.lately {
		lately[p.g.topicOf[i]] += n
	}
	apart := Apart(centres, p.g.points.Dims)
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
	apart := Apart(p.vectors(both), p.g.points.Dims)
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

// Pinning: a cluster that is worth keeping becomes an entity of the graph. The pin remembers which documents were in it
// and how far from its centre they were, which is what decides whether a new document belongs to it.

const (
	mostName = 200 // characters
	// usual is the share of a topic's documents that a new one must be as close as.
	usual = 0.9
)

// kindIn reads the kind of a pin.
func kindIn(r store.Row) pb.Kind {
	if store.Str(r, "kind") == "topic" {
		return pb.Kind_KIND_TOPIC
	}
	return pb.Kind_KIND_PATTERN
}

// kindWord is a kind as rows hold it.
func kindWord(k pb.Kind) string {
	if k == pb.Kind_KIND_TOPIC {
		return "topic"
	}
	return "pattern"
}

// Pin keeps a cluster in the graph. Its documents are linked by a job right after.
func (s *Service) Pin(ctx context.Context, sc scope.Scope, m *pb.PinClusterRequest, by *commonv1.Author) (*pb.Pin,
	error) {
	name := strings.Join(strings.Fields(m.Name), " ")
	if len([]rune(name)) > mostName {
		return nil, fault.Invalid("a name has at most %d characters", mostName)
	}
	v, err := pinnable(m)
	if err != nil {
		return nil, err
	}
	var row store.Row
	var docs []string
	err = s.see(ctx, sc, v, func(ctx context.Context, x *sight) error {
		kind, all, err := x.together(m.Id, m.WithIds)
		if err != nil {
			return err
		}
		i := all[0]
		if err := x.pinsAs(kind, all); err != nil {
			return err
		}
		if name, err = x.pinName(ctx, name, kind, i); err != nil {
			return err
		}
		centrals, reach := x.reach(kind, all)
		row = store.Row{"kind": kindWord(kind), "name": name, "central": centrals[0], "reach": reach,
			"also":     strings.Join(centrals[1:], " "),
			"found_by": foundBy(x.g.by), "link_class": m.LinkClassId, "author_kind": store.AuthorKind(by),
			"author": by.GetId(),
			"epoch":  x.c.epoch, "step": x.c.step}
		docs = x.ids(x.within(kind, all...))
		return nil
	})
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if err := allIn(m.WithoutIds, docs); err != nil {
		return nil, err
	}
	id, err := s.keep(ctx, st, row, docs, m.WithoutIds, by)
	if err != nil {
		return nil, err
	}
	if err := s.follow(ctx, st.Scope()); err != nil {
		return nil, err
	}
	made, err := st.Get(ctx, pins, id)
	if err != nil {
		return nil, err
	}
	out, err := s.pinsOf(ctx, st, []store.Row{made})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// pinsAs refuses clusters that cannot be pinned now: a topic that will still change, and one that is pinned already.
func (x *sight) pinsAs(kind pb.Kind, all []int) error {
	if !enough(x.reading) && kind == pb.Kind_KIND_TOPIC {
		return fault.Invalid("the documents are still being read for their meaning, so the topics will " +
			"change. Pin the topic when that is done, or group by words")
	}
	if slices.ContainsFunc(all, func(i int) bool { return x.pinOf(kind, i) != "" }) {
		return fault.Invalid("this cluster is pinned already")
	}
	return nil
}

// pinName is the name that somebody gives a cluster, or the one it has.
func (x *sight) pinName(ctx context.Context, name string, kind pb.Kind, i int) (string, error) {
	if name != "" {
		return name, nil
	}
	return x.nameOf(ctx, kind, i)
}

// pinnable is the view that a cluster is pinned with. A pattern is pinned with all documents of its wording, whichever
// groups they are in, because new ones are told by their wording alone. A topic made of a value or a subject has its
// own place already, and one inside a group could not tell which new documents are in the group.
func pinnable(m *pb.PinClusterRequest) (*pb.View, error) {
	given := m.View.GetBy() == pb.By_BY_FIELD || m.View.GetBy() == pb.By_BY_SUBJECT
	if !given && m.View.GetInside() == nil {
		return m.View, nil
	}
	if strings.HasPrefix(m.Id, topicID) {
		return nil, fault.Invalid("only topics that were found among all documents can be pinned. Pin a pattern " +
			"of it, or show the subjects of the taxonomy in the graph")
	}
	return &pb.View{Distance: m.View.Distance, MinSize: m.View.MinSize}, nil
}

// keep adds the entity of a pin, the pin and its documents, and returns the id. One pin is added at a time.
func (s *Service) keep(ctx context.Context, st *store.Store, row store.Row, docs, without []string,
	by *commonv1.Author) (id string, err error) {
	err = st.Exclusive(ctx, lock, func(ctx context.Context) error {
		id, err = s.added(ctx, st, row, docs, without, by)
		return err
	})
	return id, err
}

// added is keep for whoever has the lock. Somebody else may have pinned the same cluster since it was looked at.
func (s *Service) added(ctx context.Context, st *store.Store, row store.Row, docs, without []string,
	by *commonv1.Author) (string, error) {
	n, err := st.Count(ctx, pins, expr.And(expr.Eq("kind", row["kind"]), expr.Eq("central", row["central"]),
		expr.Eq("reach", row["reach"])))
	if err != nil {
		return "", err
	}
	if n > 0 {
		return "", fault.Invalid("this cluster is pinned already")
	}
	node := nodeOf(row)
	node.Author = by
	entity, err := s.Graph.Add(ctx, node)
	if err != nil {
		return "", err
	}
	row["entity_id"], row["seen"] = entity, ""
	id, err := st.Insert(ctx, pins, row)
	if err == nil {
		err = addMembers(ctx, st, id, docs, true)
	}
	if err == nil {
		err = leaveOut(ctx, st, id, without, true)
	}
	if err != nil {
		_, undone := s.Graph.Withdraw(context.WithoutCancel(ctx), entity, by)
		return "", errors.Join(err, undone)
	}
	return id, nil
}

// foundBy is what a cluster was found by, as rows hold it.
func foundBy(by pb.By) string {
	if by == pb.By_BY_MEANING {
		return "meaning"
	}
	return "words"
}

// nodeOf is a pin as the graph knows it.
func nodeOf(r store.Row) Node {
	return Node{Kind: kindIn(r), Entity: store.Str(r, "entity_id"), Name: store.Str(r, "name"),
		LinkClass: store.Str(r, "link_class"), Author: store.AuthorOf(r)}
}

// belong are the documents of a pin without those that somebody took out.
func belong(pin string) expr.Expr {
	return expr.And(expr.Eq("pin_id", pin), expr.Eq("left_out", false))
}

// addMembers adds documents to a pin.
func addMembers(ctx context.Context, st *store.Store, pin string, docs []string, first bool) error {
	rows := make([]store.Row, len(docs))
	for i, d := range docs {
		rows[i] = store.Row{"id": pin + "/" + d, "pin_id": pin, "doc_id": d, "first": first,
			"left_out": false}
	}
	for some := range slices.Chunk(rows, rowsAtOnce) {
		if err := st.InsertMany(ctx, members, some); err != nil {
			return err
		}
	}
	return nil
}

// reach is the central document of a cluster and how far from the centre a new document of it may be. A pattern takes
// what is as close as its own documents are, or closer than halfway to the next pattern. A topic takes what is as close
// as most of its documents.
func (x *sight) reach(kind pb.Kind, all []int) ([]string, float64) {
	var centrals []string
	if kind == pb.Kind_KIND_PATTERN {
		first := x.g.patterns[all[0]]
		far := min(x.g.distance, first.Gap/2)
		for _, i := range all {
			p := x.g.patterns[i]
			centrals = append(centrals, x.c.central(p))
			for _, l := range p.Leaves {
				far = max(far, x.c.forest.Between(first.Medoid, l))
			}
		}
		return centrals, far
	}
	own, centre := Points{Dims: x.g.points.Dims}, x.g.topics[all[0]].Centre
	for _, i := range all {
		t := x.g.topics[i]
		centrals = append(centrals, x.c.central(x.c.base[t.Central]))
		for _, p := range t.Points {
			own.Vectors, own.Texts = append(own.Vectors, x.g.points.Vectors[p]), append(own.Texts, x.g.points.Texts[p])
		}
	}
	if len(all) > 1 {
		centre = Middle(own)
	}
	far := make([]float64, 0, len(own.Vectors))
	for _, v := range own.Vectors {
		far = append(far, 1-v.Dot(centre))
	}
	slices.Sort(far)
	return centrals, far[int(usual*float64(len(far)-1))]
}

// together finds a cluster and others of its kind that are to be kept as one with it.
func (x *sight) together(id string, with []string) (pb.Kind, []int, error) {
	kind, i, err := x.find(id)
	if err != nil {
		return kind, nil, err
	}
	all := []int{i}
	for _, id := range with {
		k, j, err := x.find(id)
		if err != nil {
			return kind, nil, err
		}
		if k != kind {
			return kind, nil, fault.Invalid("a pattern and a topic cannot be kept as one")
		}
		if !slices.Contains(all, j) {
			all = append(all, j)
		}
	}
	return kind, all, nil
}

// allIn refuses documents that are not among some others.
func allIn(ids, docs []string) error {
	if len(ids) == 0 {
		return nil
	}
	in := make(map[string]bool, len(docs))
	for _, d := range docs {
		in[d] = true
	}
	for _, id := range ids {
		if !in[id] {
			return fault.Invalid("the document %s is not in this cluster", id)
		}
	}
	return nil
}

// leaveOut marks documents of a pin as taken out, or takes the mark away.
func leaveOut(ctx context.Context, st *store.Store, pin string, docs []string, out bool) error {
	for some := range slices.Chunk(docs, pageSize) {
		if _, err := st.Update(ctx, members, expr.And(expr.Eq("pin_id", pin), expr.In("doc_id", some...)), "",
			store.Row{"left_out": out}); err != nil {
			return err
		}
	}
	return nil
}

// Change takes documents out of a pin, or puts them back.
func (s *Service) Change(ctx context.Context, sc scope.Scope, m *pb.ChangePinRequest, by *commonv1.Author) (*pb.Pin,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := pinNamed(ctx, st, m.PinId)
	if err != nil {
		return nil, err
	}
	have, err := st.Distinct(ctx, members, expr.Eq("pin_id", m.PinId), "doc_id")
	if err != nil {
		return nil, err
	}
	for _, id := range slices.Concat(m.LeaveOutIds, m.PutBackIds) {
		if !have[id] {
			return nil, fault.Invalid("the document %s is not in this cluster", id)
		}
	}
	err = st.Exclusive(ctx, lock, func(ctx context.Context) error {
		if err := leaveOut(ctx, st, m.PinId, m.LeaveOutIds, true); err != nil {
			return err
		}
		if err := leaveOut(ctx, st, m.PinId, m.PutBackIds, false); err != nil {
			return err
		}
		if err := disturb(ctx, st, m.PinId, store.Row{}); err != nil {
			return err
		}
		return s.Graph.Part(ctx, store.Str(r, "entity_id"), m.LeaveOutIds, by)
	})
	if err != nil {
		return nil, err
	}
	out, err := s.pinsOf(ctx, st, []store.Row{r})
	if err != nil {
		return nil, err
	}
	return out[0], s.follow(ctx, sc)
}

// pinNamed is the row of a pin.
func pinNamed(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	r, err := st.Get(ctx, pins, id)
	if err == nil && r == nil {
		err = fault.NotFound("there is no pin %s", id)
	}
	return r, err
}

// Unpin takes a pinned cluster out of the graph. It tells whether its entity stays.
func (s *Service) Unpin(ctx context.Context, sc scope.Scope, id string, by *commonv1.Author) (bool, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return false, err
	}
	r, err := pinNamed(ctx, st, id)
	if err != nil {
		return false, err
	}
	kept := false
	err = st.Exclusive(ctx, lock, func(ctx context.Context) error {
		if err := s.drop(ctx, st, r); err != nil {
			return err
		}
		kept, err = s.Graph.Withdraw(ctx, store.Str(r, "entity_id"), by)
		return err
	})
	return kept, err
}

// drop deletes a pin with its members, and what was read from them as fields.
func (s *Service) drop(ctx context.Context, st *store.Store, r store.Row) error {
	id := store.Str(r, "id")
	if kind := store.Str(r, "record_kind"); kind != "" {
		if err := s.Fields.Drop(ctx, st.Scope(), kind); err != nil {
			return err
		}
	}
	if _, err := st.Delete(ctx, members, expr.Eq("pin_id", id)); err != nil {
		return err
	}
	_, err := st.Delete(ctx, pins, expr.Eq("id", id))
	return err
}

// pinsOf writes pins as messages, with the number of their documents and the name that their entity has now.
func (s *Service) pinsOf(ctx context.Context, st *store.Store, rows []store.Row) ([]*pb.Pin, error) {
	out := make([]*pb.Pin, 0, len(rows))
	for _, r := range rows {
		id := store.Str(r, "id")
		n, err := st.Count(ctx, members, belong(id))
		if err != nil {
			return nil, err
		}
		added, err := st.Count(ctx, members, expr.And(belong(id), expr.Eq("first", false)))
		if err != nil {
			return nil, err
		}
		away, err := st.Count(ctx, members, expr.And(expr.Eq("pin_id", id), expr.Eq("left_out", true)))
		if err != nil {
			return nil, err
		}
		entity, name, err := s.Graph.Known(ctx, store.Str(r, "entity_id"))
		if err != nil {
			return nil, err
		}
		if entity == "" {
			entity, name = store.Str(r, "entity_id"), store.Str(r, "name")
		}
		out = append(out, &pb.Pin{Id: id, Kind: kindIn(r), Name: name, EntityId: entity,
			LinkClassId: store.Str(r, "link_class"), Documents: basic.Int32(n), Added: basic.Int32(added),
			Author:   store.AuthorOf(r),
			PinnedAt: bitemporal.Stamp(store.Str(r, "created_at")), RecordKindId: store.Str(r, "record_kind"),
			LeftOut: basic.Int32(away)})
	}
	return out, nil
}

// centre is the middle of the documents that a topic was pinned with, nil when none of them is there any more.
func (c *corpus) centre(p Points, docs []int) []float32 {
	own := Points{Dims: p.Dims}
	n := map[int]int{}
	for _, d := range docs {
		n[c.pointOf[c.leaf(d)]]++
	}
	for i := range p.Vectors {
		if n[i] > 0 && !p.Vectors[i].Empty() {
			own.Vectors, own.Texts = append(own.Vectors, p.Vectors[i]), append(own.Texts, n[i])
		}
	}
	if len(own.Vectors) == 0 {
		return nil
	}
	return Middle(own)
}

// What the distances say against the groups. A document that is much farther from the centre than the others may not
// belong. A topic that falls into two clear halves may be two, and two clusters that are closer to each other than
// their own documents are may be one. These are hints for a person or a model to look at, and nothing is changed.

const (
	mostSuspects  = 30
	mostMisfits   = 5    // documents of one suggestion
	checkedSize   = 5    // documents that a cluster has at least to be checked
	farOff        = 2.5  // standard deviations
	farAnyway     = 0.5  // the least distance of a misfit from the centre
	rareMisfit    = 0.1  // the largest share of a cluster that can be misfits
	twoHalves     = 0.25 // the separation of the halves of a topic that is to be split
	smallestHalf  = 0.2  // the share of its documents in the smaller half
	mostSplits    = 20   // topics that are tried
	halfSample    = 1000 // points of a topic that are tried
	nearlyOne     = 0.5  // the gap of two topics to join, as a share of the smaller spread
	aLittleWider  = 0.1  // how much wider a pattern may get when two are joined
	closerSplit   = 0.6  // the share of the distance at which a pattern is tried to fall apart
	mostPatternly = 200  // patterns that are checked, the largest ones
)

// suspect is a suggestion with what it takes to look into it.
type suspect struct {
	*pb.Suggestion
	strength float64
	kind     pb.Kind
	at       int
	other    int
	misfits  []string   // document ids
	halves   [][]string // the central document of each part
}

// suspects finds what may be wrong with the groups, the clearest first.
func (x *sight) suspects(ctx context.Context) ([]*suspect, error) {
	all := slices.Concat(x.topicMisfits(), x.topicSplits(), x.topicJoins(), x.patternMisfits(), x.patternSplits(),
		x.patternJoins())
	slices.SortStableFunc(all, func(a, b *suspect) int { return cmp.Compare(b.strength, a.strength) })
	all = all[:min(len(all), mostSuspects)]
	for _, s := range all {
		var err error
		s.Id, s.Kind, s.PinId = x.idOf(s.kind, s.at), s.kind, x.pinOf(s.kind, s.at)
		if s.Name, err = x.nameOf(ctx, s.kind, s.at); err != nil {
			return nil, err
		}
		if s.Advice != pb.Advice_ADVICE_JOIN {
			continue
		}
		s.OtherId = x.idOf(s.kind, s.other)
		s.PinId = cmp.Or(s.PinId, x.pinOf(s.kind, s.other))
		if s.OtherName, err = x.nameOf(ctx, s.kind, s.other); err != nil {
			return nil, err
		}
	}
	return all, x.showSuspects(ctx, all)
}

// showSuspects reads the documents that the suggestions name.
func (x *sight) showSuspects(ctx context.Context, all []*suspect) error {
	var ids []string
	for _, s := range all {
		ids = append(ids, s.misfits...)
		if s.kind == pb.Kind_KIND_PATTERN {
			ids = append(ids, slices.Concat(s.halves...)...)
		}
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return err
	}
	for _, s := range all {
		for _, id := range s.misfits {
			d := body[id]
			s.Misfits = append(s.Misfits, &pb.Document{Id: id, Title: d.Name(), Date: d.Date,
				Line: Short(opening(id, d.Body).Quote, lineLong)})
		}
		if s.kind != pb.Kind_KIND_PATTERN {
			continue
		}
		for _, half := range s.halves {
			l := x.c.forest.Tell(body[half[0]].Body, x.c.wordingOf(x.c.present(half)), x.c.df)
			s.Parts = append(s.Parts, l.Name)
		}
	}
	return nil
}

// suspected starts a suggestion.
func suspected(a pb.Advice, kind pb.Kind, at int, strength float64, why string, args ...any) *suspect {
	return &suspect{Suggestion: &pb.Suggestion{Advice: a, Why: fmt.Sprintf(why, args...)}, strength: strength,
		kind: kind, at: at}
}

// outliers are the places of values that are much larger than the others, given how many documents each stands for.
func outliers(far []float64, texts []int) (at []int, strength float64) {
	n, sum, squares := 0.0, 0.0, 0.0
	for i, d := range far {
		w := float64(texts[i])
		n, sum, squares = n+w, sum+w*d, squares+w*d*d
	}
	mean := sum / max(1, n)
	sd := math.Sqrt(max(0, squares/max(1, n)-mean*mean))
	limit, held := max(farAnyway, mean+farOff*sd), 0
	for i, d := range far {
		if d > limit {
			at, held = append(at, i), held+texts[i]
			strength = max(strength, (d-mean)/max(sd, 0.05)/10)
		}
	}
	if float64(held) > rareMisfit*n {
		return nil, 0
	}
	slices.SortStableFunc(at, func(a, b int) int { return cmp.Compare(far[b], far[a]) })
	return at[:min(len(at), mostMisfits)], min(strength, 1)
}

// topicMisfits finds documents that are far from the centre of their topic.
func (x *sight) topicMisfits() []*suspect {
	var out []*suspect
	for t, d := range x.g.topics {
		if d.Texts < checkedSize {
			continue
		}
		far, texts := make([]float64, len(d.Points)), make([]int, len(d.Points))
		for i, p := range d.Points {
			far[i], texts[i] = d.Spread, x.g.points.Texts[p]
			if v := x.g.points.Vectors[p]; !v.Empty() {
				far[i] = 1 - v.Dot(d.Centre)
			}
		}
		at, strength := outliers(far, texts)
		if len(at) == 0 {
			continue
		}
		s := suspected(pb.Advice_ADVICE_MISFIT, pb.Kind_KIND_TOPIC, t, strength, "Much farther from the middle than "+
			"its other documents: %.2f, and those are at %.2f on average.", far[at[0]], d.Spread)
		for _, i := range at {
			s.misfits = append(s.misfits, x.c.central(x.c.base[d.Points[i]]))
		}
		out = append(out, s)
	}
	return out
}

// patternMisfits finds documents whose wording is far from that of their pattern.
func (x *sight) patternMisfits() []*suspect {
	var out []*suspect
	for i, p := range x.g.patterns[:min(len(x.g.patterns), mostPatternly)] {
		if p.Texts < checkedSize || len(p.Leaves) < 3 || len(p.Leaves) > halfSample {
			continue
		}
		far, texts := make([]float64, len(p.Leaves)), make([]int, len(p.Leaves))
		for k, l := range p.Leaves {
			far[k], texts[k] = x.c.forest.Between(p.Medoid, l), x.c.forest.Leaves[l].Texts
		}
		at, strength := outliers(far, texts)
		if len(at) == 0 {
			continue
		}
		s := suspected(pb.Advice_ADVICE_MISFIT, pb.Kind_KIND_PATTERN, i, strength, "%.0f%% of the wording is "+
			"different from the usual document of the pattern.", 100*far[at[0]])
		for _, k := range at {
			s.misfits = append(s.misfits, x.c.docs[x.c.newest[p.Leaves[k]]].id)
		}
		out = append(out, s)
	}
	return out
}

// topicSplits finds topics that fall into two clear halves.
func (x *sight) topicSplits() []*suspect {
	var out []*suspect
	for t, d := range x.g.topics[:min(len(x.g.topics), mostSplits)] {
		if d.Texts < 2*checkedSize || len(d.Points) < 2 {
			continue
		}
		own := Points{Dims: x.g.points.Dims}
		step := max(1, len(d.Points)/halfSample)
		var wordings [][]int32
		var at []int
		for i := 0; i < len(d.Points); i += step {
			p := d.Points[i]
			at = append(at, p)
			own.Vectors, own.Texts = append(own.Vectors, x.g.points.Vectors[p]), append(own.Texts, x.g.points.Texts[p])
			wordings = append(wordings, x.c.forest.Leaves[x.c.base[p].Medoid].Words)
		}
		centres := x.c.topicer.Centres(own, 2)
		if len(centres) < 2 {
			continue
		}
		of := own.Assign(centres)
		halves := Describe(own, of, 2)
		sep, ok := apartness(halves)
		if !ok {
			continue
		}
		s := suspected(pb.Advice_ADVICE_SPLIT, pb.Kind_KIND_TOPIC, t, sep, "Its documents fall into two groups that "+
			"are clearly apart (separation %.2f).", sep)
		words := TellingWords(wordings, own.Texts, of, 2, topicWords, x.c.forest.Words)
		for _, h := range halves {
			s.Parts = append(s.Parts, topicName(words[of[h.Points[0]]]))
			s.halves = append(s.halves, []string{x.c.central(x.c.base[at[h.Central]])})
		}
		out = append(out, s)
	}
	return out
}

// apartness is how clearly two halves are apart. ok is false when they are not, or when one is too small.
func apartness(halves []Topic) (float64, bool) {
	if len(halves) != 2 {
		return 0, false
	}
	a, b := halves[0], halves[1]
	n := float64(a.Texts + b.Texts)
	sep := (a.Separation*float64(a.Texts) + b.Separation*float64(b.Texts)) / n
	return sep, sep >= twoHalves && float64(b.Texts) >= smallestHalf*n
}

// patternSplits finds patterns that are several ones when wordings may differ less.
func (x *sight) patternSplits() []*suspect {
	parts := x.c.forest.Cut(x.g.distance * closerSplit)
	in := make([][]int, len(x.g.patterns))
	for i, p := range parts {
		of := x.g.patternOf[p.Medoid]
		in[of] = append(in[of], i)
	}
	var out []*suspect
	for i, own := range in[:min(len(in), mostPatternly)] {
		n := x.g.patterns[i].Texts
		own = slices.DeleteFunc(own, func(k int) bool {
			return parts[k].Texts < checkedSize || float64(parts[k].Texts) < smallestHalf*float64(n)
		})
		if len(own) < 2 {
			continue
		}
		gap := x.c.forest.Between(parts[own[0]].Medoid, parts[own[1]].Medoid)
		s := suspected(pb.Advice_ADVICE_SPLIT, pb.Kind_KIND_PATTERN, i, gap, "%d wordings that differ in %.0f%% of "+
			"their words are one pattern here.", len(own), 100*gap)
		for _, k := range own {
			s.halves = append(s.halves, []string{x.c.central(parts[k])})
		}
		out = append(out, s)
	}
	return out
}

// topicJoins finds topics whose centres are closer to each other than their documents are to them.
func (x *sight) topicJoins() []*suspect {
	var out []*suspect
	for t, d := range x.g.topics {
		if d.Nearest < 0 || d.Texts < checkedSize {
			continue
		}
		o := x.g.topics[d.Nearest]
		spread := min(d.Spread, o.Spread)
		if o.Texts < checkedSize || d.Gap >= nearlyOne*spread || o.Nearest == t && d.Nearest < t {
			continue
		}
		s := suspected(pb.Advice_ADVICE_JOIN, pb.Kind_KIND_TOPIC, t, 1-d.Gap/spread, "Their middles are only %.2f "+
			"apart, while their own documents are %.2f away from them on average.", d.Gap, spread)
		s.other = d.Nearest
		out = append(out, s)
	}
	return out
}

// patternJoins finds patterns that would be one if wordings could differ a little more.
func (x *sight) patternJoins() []*suspect {
	var out []*suspect
	for i, p := range x.g.patterns[:min(len(x.g.patterns), mostPatternly)] {
		if p.Nearest < 0 || p.Texts < checkedSize || p.Gap > x.g.distance+aLittleWider {
			continue
		}
		o := x.g.patterns[p.Nearest]
		if o.Texts < checkedSize || o.Nearest == i && p.Nearest < i {
			continue
		}
		s := suspected(pb.Advice_ADVICE_JOIN, pb.Kind_KIND_PATTERN, i, (1-p.Gap)/2, "They share %.0f%% of their "+
			"wording, just less than one pattern needs.", 100*(1-p.Gap))
		s.other = p.Nearest
		out = append(out, s)
	}
	return out
}

// words names the parts of a suggestion in one text.
func (s *suspect) words() string { return strings.Join(s.Parts, " | ") }

// The tables of the clusters schema, as the store reads them. None of them keeps versions: a pinned cluster is an
// entity of the graph, and the graph keeps its history.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "clusters"

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables...)
}

// vectors are what an embedding model made of documents, under the document ids. The vector is text, base64 of its
// 32-bit values.
var vectors = &store.Table{Name: "vectors", Unversioned: true, Columns: store.Cols("id", store.Text,
	"model", store.Text, "stamp", store.Text, "vector", store.Text, "created_at", store.Stamp)}

// pins are the clusters that people keep.
var pins = &store.Table{Name: "pins", IDPrefix: "clu", Unversioned: true, Columns: store.Cols("id", store.Text,
	"kind", store.Text, "name", store.Text, "entity_id", store.Text, "link_class", store.Text, "central", store.Text,
	"reach", store.Real, "found_by", store.Text, "author_kind", store.Text, "author", store.Text,
	"created_at", store.Stamp, "record_kind", store.Text, "also", store.Text, "epoch", store.Text,
	"step", store.Integer, "seen", store.Text)}

// members are the documents of the pins.
var members = &store.Table{Name: "members", Unversioned: true, Index: []string{"pin_id", "doc_id"},
	Columns: store.Cols("id", store.Text, "pin_id", store.Text, "doc_id", store.Text, "first", store.Boolean,
		"left_out", store.Boolean, "created_at", store.Stamp)}

// places are the wordings of the documents, under the document ids. An empty one is that of a document that is gone.
var places = &store.Table{Name: "places", Unversioned: true, Index: []string{"step", "wording"},
	Columns: store.Cols("id", store.Text, "stamp", store.Text, "wording", store.Text, "taken", store.Stamp,
		"dated", store.Text, "step", store.Integer)}

// wordings are the words of texts, under the hash of them.
var wordings = &store.Table{Name: "wordings", Unversioned: true, Columns: store.Cols("id", store.Text,
	"words", store.Text)}

// fits are the centres of topics, under what they were found by and how many were asked for.
var fits = &store.Table{Name: "fits", Unversioned: true, Columns: store.Cols("id", store.Text, "centres", store.Text,
	"points", store.Integer, "fit", store.Real, "created_at", store.Stamp)}

// names are what a language model says about topics, under the centre of each. docs are the documents it was shown.
var names = &store.Table{Name: "names", IDPrefix: "nam", Index: []string{"view"}, Unversioned: true,
	Columns: store.Cols("id", store.Text, "view", store.Text, "centre", store.Text, "name", store.Text,
		"summary", store.Text, "same_as", store.Text, "docs", store.Text, "created_at", store.Stamp)}

// labellings are the runs of a language model that labels the documents.
var labellings = &store.Table{Name: "labellings", IDPrefix: "lab", Unversioned: true, Columns: store.Cols(
	"id", store.Text, "criterion", store.Text, "many", store.Integer, "each", store.Boolean, "max_calls", store.Integer,
	"calls", store.Integer, "texts", store.Integer, "left_over", store.Integer, "step", store.Integer,
	"state", store.Text, "note", store.Text, "drafted", store.Boolean, "grown", store.Boolean, "seq", store.Integer,
	"author_kind", store.Text, "author", store.Text, "created_at", store.Stamp, "at", store.Stamp)}

// tags are the labels of a labelling.
var tags = &store.Table{Name: "labels", IDPrefix: "tag", Index: []string{"labelling"}, Unversioned: true,
	Columns: store.Cols("id", store.Text, "labelling", store.Text, "name", store.Text, "about", store.Text,
		"parent", store.Text, "made", store.Boolean, "created_at", store.Stamp)}

// tagged is the label of each text.
var tagged = &store.Table{Name: "labelled", Index: []string{"labelling", "seq"}, Unversioned: true,
	Columns: store.Cols("id", store.Text, "labelling", store.Text, "text", store.Text, "label", store.Text,
		"seq", store.Integer)}

// ClonedTables tells whether the rows of a table go into a copy of a namespace. What can be made again from the
// documents does not, because the copy has another change feed, and neither does what was under way.
func ClonedTables(name string) bool {
	return !slices.Contains([]string{store.KV.Name, places.Name, wordings.Name, fits.Name, names.Name}, name)
}

// Tables lists every table of the schema.
var Tables = []*store.Table{vectors, pins, members, places, wordings, fits, names, labellings, tags, tagged}

// Grouping a corpus the way a view asks for: the patterns at a distance, the topics by meaning or by words, and which
// pattern is in which topic.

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
	patterns  []Group
	patternOf []int // of each leaf
	topicOf   []int // of each pattern
	topics    []Topic
	points    Points
	words     [][]string // of each topic
	suggested int
	piles     []piled      // of each topic, when the groups were there already
	lines     map[int]Line // the names of the patterns that were asked for
}

// group groups the corpus. by says what the points are vectors of, which is words while the model is still reading.
func (x *sight) group(ctx context.Context, v view, by pb.By) (_ *grouped, err error) {
	c, key := x.c, seenBy{v, by}
	if g, ok := c.views[key]; ok {
		return g, nil
	}
	ctx, done := telemetry.Work(ctx, "clusters", "group")
	defer func() { done(err) }()
	g := &grouped{view: v, from: by, lines: map[int]Line{}}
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
	g.topics = Describe(g.points, of, n)
	if g.piles != nil {
		g.topics = Ordered(g.topics, func(t Topic) int { return of[t.Points[0]] })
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
	g.words = TellingWords(wordings, g.points.Texts, of, len(g.topics), topicWords, c.forest.Words)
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
func (c *corpus) points(by pb.By) Points {
	if by == pb.By_BY_MEANING {
		p := Points{Dims: c.dims, Vectors: c.meanings()}
		for _, b := range c.base {
			p.Texts = append(p.Texts, b.Texts)
		}
		return p
	}
	if c.words == nil {
		p := &Points{}
		wordings := make([][]int32, len(c.base))
		for i, b := range c.base {
			wordings[i], p.Texts = c.forest.Leaves[b.Medoid].Words, append(p.Texts, b.Texts)
		}
		p.Vectors, p.Dims = WordVectors(wordings, p.Texts, c.forest.Words)
		c.words = p
	}
	return *c.words
}

// meanings are the vectors of the points: for each, that of the oldest of its documents that the model has read.
func (c *corpus) meanings() []Vector {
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
	out := make([]Vector, len(doc))
	for p, i := range doc {
		if i >= 0 {
			out[p] = c.read[c.docs[i].id]
		}
	}
	return out
}

// meanings are the vectors of points made of parts of leaves: those that the leaves have in the whole corpus.
func (s *split) meanings(base []Group) []Vector {
	all, out := s.whole.meanings(), make([]Vector, len(base))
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
