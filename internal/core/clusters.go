// Clusters over the other domains: the documents come from the document store, and a pinned cluster is written to the
// graph as an entity of the class Pattern or Topic.

package core

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// openClusters opens the clusters over the documents and the graph.
func (d *Domains) openClusters(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, clusters.Schema, clusters.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, clusters.Tables...)
	if err != nil {
		return err
	}
	d.Clusters = &clusters.Service{Home: st, Jobs: d.Jobs, Docs: d.Docs, Graph: clusterGraph{d},
		Fields: patternFields{d}, Embedder: d.meaning, LLM: d.Gen,
		Labels: []clusters.Labels{subjectLabels{d}, clusters.ByField{Docs: d.Docs}}}
	d.Clusters.Labels = append(d.Clusters.Labels, clusters.ByLabel{Of: d.Clusters})
	return nil
}

// meaning is the embedding model of the context's scope, nil when the search works without one.
func (d *Domains) meaning(ctx context.Context) (index.Embedder, error) {
	if kset.Effective(ctx).GetSearch().GetEmbedder() != "llm" || !kset.LLMOn(ctx, "embed") {
		return nil, nil
	}
	return d.embedder(ctx)
}

// meaningFor is the same model for a run, whose budget pays for it.
func (d *Domains) meaningFor(ctx context.Context, runID string, budgetUSD float64) (index.Embedder, error) {
	e, err := d.meaning(ctx)
	if e == nil || err != nil {
		return nil, err
	}
	return search.ForRun(e, runID, budgetUSD), nil
}

// clusterGraph is the graph as the clusters write to it.
type clusterGraph struct{ d *Domains }

// The words of the ontology for clusters.
const (
	patternClass = "Pattern"
	topicClass   = "Topic"
	followsLabel = "follows pattern"
	aboutLabel   = "is about topic"
	partLabel    = "part of topic"

	clusterAuthor = "argus"
	fewQuotes     = 3   // the documents that a linking fact quotes
	docsAtOnce    = 200 // connected in one go
)

// clusterWords are the class of a kind and the property that links entities to it, with what they mean.
func clusterWords(k pb.Kind) (class, means, property, says string) {
	if k == pb.Kind_KIND_TOPIC {
		return topicClass, "Documents that mean about the same, kept from the Clusters screen", aboutLabel,
			"Is named in documents of the topic"
	}
	return patternClass, "Documents with the same wording that differ in a few places, kept from the Clusters screen",
		followsLabel, "Is named in documents that follow the pattern"
}

// ontology is the current ontology of the context's scope.
func (g clusterGraph) ontology(ctx context.Context) (*registry.Ontology, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	return reg.Ontology(ctx, "")
}

// classOf is the class of a kind, nil when the ontology has none.
func classOf(o *registry.Ontology, k pb.Kind) *registry.ClassDef {
	label, _, _, _ := clusterWords(k)
	for _, c := range o.ActiveClasses() {
		if strings.EqualFold(c.Label, label) {
			return c
		}
	}
	return nil
}

// linkOf is the property with a label from a class to another, nil when the ontology has none.
func linkOf(o *registry.Ontology, label, from, to string) *registry.PropertyDef {
	for _, p := range o.ActiveProperties("object") {
		if strings.EqualFold(p.Label, label) && o.IsA(from, p.Domain) && o.IsA(to, p.Range) {
			return p
		}
	}
	return nil
}

// Classes counts the documents that name entities of each class. The suggested class is the one that most documents
// name exactly one entity of.
func (g clusterGraph) Classes(ctx context.Context, docs []string) ([]*pb.LinkClass, error) {
	o, err := g.ontology(ctx)
	if err != nil {
		return nil, err
	}
	named, err := g.named(ctx, docs)
	if err != nil {
		return nil, err
	}
	in, one := perClass(named)
	var out []*pb.LinkClass
	for _, c := range o.ActiveClasses() {
		if in[c.ID] > 0 && c.Label != patternClass && c.Label != topicClass {
			out = append(out, &pb.LinkClass{Id: c.ID, Label: c.Label, Documents: int32(in[c.ID])}) //nolint:gosec // few
		}
	}
	slices.SortStableFunc(out, func(a, b *pb.LinkClass) int { return cmp.Compare(b.Documents, a.Documents) })
	var most *pb.LinkClass
	for _, c := range out {
		if most == nil || one[c.Id] > one[most.Id] {
			most = c
		}
	}
	if most != nil && 2*one[most.Id] > len(docs) {
		most.Suggested = true
	}
	return out, nil
}

// perClass counts the documents that name entities of each class, and those that name exactly one.
func perClass(named map[string][]store.Row) (in, one map[string]int) {
	in, one = map[string]int{}, map[string]int{}
	for _, es := range named {
		n := map[string]int{}
		for _, e := range es {
			n[store.Str(e, "class_id")]++
		}
		for c, k := range n {
			in[c]++
			if k == 1 {
				one[c]++
			}
		}
	}
	return in, one
}

// named are the active entities that documents mention, each once per document.
func (g clusterGraph) named(ctx context.Context, docs []string) (map[string][]store.Row, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]store.Row{}
	for some := range slices.Chunk(docs, docsAtOnce) {
		ms, err := k.Store().Rows(ctx, knowledge.Mentions, store.Query{Where: expr.In("doc_id", some...),
			Order: []expr.Order{expr.Asc("doc_id"), expr.Asc("start"), expr.Asc("id")}})
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(ms))
		for _, m := range ms {
			ids = append(ids, store.Str(m, "entity_id"))
		}
		es, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.In("id", ids...),
			expr.Eq("status", "active"))})
		if err != nil {
			return nil, err
		}
		by := map[string]store.Row{}
		for _, e := range es {
			by[store.Str(e, "id")] = e
		}
		seen := map[[2]string]bool{}
		for _, m := range ms {
			doc, id := store.Str(m, "doc_id"), store.Str(m, "entity_id")
			if e := by[id]; e != nil && !seen[[2]string{doc, id}] {
				seen[[2]string{doc, id}] = true
				out[doc] = append(out[doc], e)
			}
		}
	}
	return out, nil
}

// Add makes the entity of a cluster. The first cluster of a kind adds its class to the ontology, and the first one that
// links a class adds the property. A name that another cluster has gets a number.
func (g clusterGraph) Add(ctx context.Context, n clusters.Node) (string, error) {
	class, err := g.prepare(ctx, n)
	if err != nil {
		return "", err
	}
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", err
	}
	name, err := freeName(ctx, k, class, n.Name)
	if err != nil {
		return "", err
	}
	origin := "human"
	if n.Author.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT || access.ByAgent(ctx) {
		origin = access.Agent
	}
	return k.AddEntity(ctx, knowledge.NewEntity{ClassID: class, Name: name, Origin: origin, Author: n.Author.GetId()})
}

// freeName is a name that no active entity of a class has.
func freeName(ctx context.Context, k *knowledge.Knowledge, class, name string) (string, error) {
	es, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", class),
		expr.Eq("status", "active"))})
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, e := range es {
		taken[strings.ToLower(store.Str(e, "name"))] = true
	}
	free := name
	for i := 2; taken[strings.ToLower(free)]; i++ {
		free = fmt.Sprintf("%s (%d)", name, i)
	}
	return free, nil
}

// prepare makes sure that the ontology has the words for a cluster, and returns its class.
func (g clusterGraph) prepare(ctx context.Context, n clusters.Node) (string, error) {
	o, err := g.ontology(ctx)
	if err != nil {
		return "", err
	}
	label, means, property, says := clusterWords(n.Kind)
	if c, ok := o.Get(n.LinkClass).(*registry.ClassDef); n.LinkClass != "" && (!ok || c.Status != "accepted") {
		return "", fault.Invalid("there is no class " + n.LinkClass + " to link")
	}
	class := classOf(o, n.Kind)
	if class == nil {
		if o, err = g.edit(ctx, n, registry.Op{"op": "add_class", "label": label, "definition": means}); err != nil {
			return "", err
		}
		if class = classOf(o, n.Kind); class == nil {
			return "", fault.Invalid("the class " + label + " could not be added")
		}
	}
	if n.LinkClass != "" && linkOf(o, property, n.LinkClass, class.ID) == nil {
		if _, err := g.edit(ctx, n, registry.Op{"op": "add_property", "kind": "object", "label": property,
			"definition": says, "domain": n.LinkClass, "range": class.ID}); err != nil {
			return "", err
		}
	}
	return class.ID, nil
}

// edit changes the ontology on behalf of whoever pins a cluster, and returns it as it is then.
func (g clusterGraph) edit(ctx context.Context, n clusters.Node, op registry.Op) (*registry.Ontology, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	kind := "human"
	if n.Author.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT || access.ByAgent(ctx) {
		kind = access.Agent
	}
	got, err := r.Edit(ctx, []registry.Op{op}, kind, n.Author.GetId(), "a cluster was pinned")
	if err != nil {
		return nil, err
	}
	if len(got.Failed) > 0 {
		return nil, fault.Invalid("the ontology does not take the words for clusters: " + got.Failed[0].Error)
	}
	return g.ontology(ctx)
}

// Known finds the entity of a cluster, through merges.
func (g clusterGraph) Known(ctx context.Context, entity string) (string, string, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", "", err
	}
	e, err := k.Entity(ctx, entity)
	if err != nil || e == nil || store.Str(e, "status") != "active" {
		return "", "", err
	}
	return store.Str(e, "id"), store.Str(e, "name"), nil
}

// Connect brings the mentions of a cluster and the links to it in line with its documents.
func (g clusterGraph) Connect(ctx context.Context, n clusters.Node, docs []string,
	places func(docs []string) (map[string]clusters.Place, error)) error {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	e, err := k.Entity(ctx, n.Entity)
	if err != nil || len(docs) == 0 || store.Str(e, "status") != "active" {
		return err
	}
	missing, err := unnamedIn(ctx, k, n.Entity, docs)
	if err != nil {
		return err
	}
	for some := range slices.Chunk(missing, docsAtOnce) {
		at, err := places(some)
		if err != nil {
			return err
		}
		var spans []knowledge.Span
		for _, d := range some {
			if at[d].Quote != "" {
				spans = append(spans, spanOf(at[d]))
			}
		}
		if err := k.Mention(ctx, n.Entity, store.Str(e, "class_id"), clusterAuthor, spans); err != nil {
			return err
		}
	}
	return g.link(ctx, k, n, store.Str(e, "class_id"), docs, places)
}

// unnamedIn are the documents that are no evidence of a cluster yet.
func unnamedIn(ctx context.Context, k *knowledge.Knowledge, entity string, docs []string) ([]string, error) {
	where := expr.Eq("entity_id", entity)
	if len(docs) <= docsAtOnce {
		where = expr.And(where, expr.In("doc_id", docs...))
	}
	have, err := k.Store().Distinct(ctx, knowledge.Mentions, where, "doc_id")
	return slices.DeleteFunc(slices.Clone(docs), func(d string) bool { return have[d] }), err
}

// spanOf is a place as evidence.
func spanOf(p clusters.Place) knowledge.Span {
	return knowledge.Span{DocID: p.DocID, Start: p.Start, End: p.End, Quote: p.Quote}
}

// link writes a fact for every entity of the linked class that the documents name and that has none yet, not even one
// that somebody rejected.
func (g clusterGraph) link(ctx context.Context, k *knowledge.Knowledge, n clusters.Node, class string, docs []string,
	places func(docs []string) (map[string]clusters.Place, error)) error {
	if n.LinkClass == "" {
		return nil
	}
	o, err := g.ontology(ctx)
	if err != nil {
		return err
	}
	_, _, label, _ := clusterWords(n.Kind)
	p := linkOf(o, label, n.LinkClass, class)
	if p == nil {
		return nil
	}
	have := map[any]bool{}
	for some := range slices.Chunk(docs, docsAtOnce) {
		named, err := g.named(ctx, some)
		if err != nil {
			return err
		}
		if err := linked(ctx, k, p.ID, n.Entity, named, have); err != nil {
			return err
		}
		by, quoted := quotedIn(some, named, func(e store.Row) bool {
			id := store.Str(e, "id")
			return id != n.Entity && !have[id] && o.IsA(store.Str(e, "class_id"), n.LinkClass)
		})
		if len(by) == 0 {
			continue
		}
		at, err := places(quoted)
		if err != nil {
			return err
		}
		for _, id := range slices.Sorted(maps.Keys(by)) {
			have[id] = true
			if err := g.write(ctx, k, n.Entity, id, p.ID, by[id], at); err != nil {
				return err
			}
		}
	}
	return nil
}

// linked adds those of some entities that have a fact about a cluster.
func linked(ctx context.Context, k *knowledge.Knowledge, property, cluster string, named map[string][]store.Row,
	have map[any]bool) error {
	about := map[string]bool{}
	for _, es := range named {
		for _, e := range es {
			about[store.Str(e, "id")] = true
		}
	}
	got, err := k.Store().Distinct(ctx, knowledge.Assertions, expr.And(expr.Eq("property_id", property),
		expr.Eq("object_id", cluster), expr.Ne("status", "retracted"),
		expr.In("subject_id", slices.Sorted(maps.Keys(about))...)), "subject_id")
	maps.Copy(have, got)
	return err
}

// quotedIn are the first documents that name each entity to link, and all of them together.
func quotedIn(docs []string, named map[string][]store.Row, links func(e store.Row) bool) (map[string][]string,
	[]string) {
	by, all := map[string][]string{}, []string{}
	for _, doc := range docs {
		for _, e := range named[doc] {
			if id := store.Str(e, "id"); links(e) && len(by[id]) < fewQuotes {
				by[id], all = append(by[id], doc), append(all, doc)
			}
		}
	}
	return by, all
}

// write writes a fact about a cluster, with the documents it comes from.
func (g clusterGraph) write(ctx context.Context, k *knowledge.Knowledge, cluster, subject, property string,
	docs []string, at map[string]clusters.Place) error {
	f := knowledge.FactIn{SubjectID: subject, PropertyID: property, ObjectID: cluster, Confidence: 1,
		Features: map[string]any{knowledge.ClusterFeature: cluster}}
	for _, d := range docs {
		if at[d].Quote != "" {
			f.Evidence = append(f.Evidence, spanOf(at[d]))
		}
	}
	if len(f.Evidence) == 0 {
		return nil
	}
	_, err := k.AddFound(ctx, knowledge.SuggestedFact{Fact: f}, clusterAuthor)
	return err
}

// Join says that a pattern is part of a topic, once.
func (g clusterGraph) Join(ctx context.Context, pattern, topic clusters.Node, at clusters.Place) error {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	o, err := g.ontology(ctx)
	if err != nil {
		return err
	}
	from, to := classOf(o, pb.Kind_KIND_PATTERN), classOf(o, pb.Kind_KIND_TOPIC)
	if from == nil || to == nil {
		return nil
	}
	p := linkOf(o, partLabel, from.ID, to.ID)
	if p == nil {
		if o, err = g.edit(ctx, topic, registry.Op{"op": "add_property", "kind": "object", "label": partLabel,
			"definition": "Most documents of the pattern are in the topic", "domain": from.ID,
			"range": to.ID}); err != nil {
			return err
		}
		if p = linkOf(o, partLabel, from.ID, to.ID); p == nil {
			return nil
		}
	}
	n, err := k.Store().Count(ctx, knowledge.Assertions, expr.And(expr.Eq("property_id", p.ID),
		expr.Eq("subject_id", pattern.Entity), expr.Eq("object_id", topic.Entity), expr.Ne("status", "retracted")))
	if err != nil || n > 0 {
		return err
	}
	return g.write(ctx, k, topic.Entity, pattern.Entity, p.ID, []string{at.DocID},
		map[string]clusters.Place{at.DocID: at})
}

// Withdraw takes a cluster out of the graph.
func (g clusterGraph) Withdraw(ctx context.Context, entity string, by *commonv1.Author) (bool, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return false, err
	}
	kind := "human"
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		kind = access.Agent
	}
	return k.WithdrawCluster(ctx, entity, kind, by.GetId())
}

// Part takes documents away from a cluster in the graph.
func (g clusterGraph) Part(ctx context.Context, entity string, docs []string, by *commonv1.Author) error {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	kind := "human"
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		kind = access.Agent
	}
	return k.PartCluster(ctx, entity, kind, by.GetId(), docs)
}

// patternFields has the records domain take the documents of patterns that were read.
type patternFields struct{ d *Domains }

// Make starts a kind of records.
func (p patternFields) Make(ctx context.Context, sc scope.Scope, r clusters.Reading, docs []string,
	by *commonv1.Author) (string, error) {
	m := records.FormKind{Name: r.Name, Form: r.Form}
	for _, f := range r.Fields {
		m.Rules = append(m.Rules, records.RuleFor(f.Name, f.Thing, f.Called, f.About))
	}
	return p.d.Records.Make(ctx, sc, m, docs, by)
}

// Keep says which documents are of the kind.
func (p patternFields) Keep(ctx context.Context, sc scope.Scope, kind string, docs []string) error {
	return p.d.Records.Keep(ctx, sc, kind, docs)
}

// Drop forgets the kind.
func (p patternFields) Drop(ctx context.Context, sc scope.Scope, kind string) error {
	return p.d.Records.Drop(ctx, sc, kind)
}

// subjectLabels are the subjects of the taxonomies as groups for the clusters.
type subjectLabels struct{ d *Domains }

// By is the subject.
func (subjectLabels) By() pb.By { return pb.By_BY_SUBJECT }

// Choices are the taxonomies that have subjects, the one with the most filed documents first.
func (l subjectLabels) Choices(ctx context.Context) ([]*pb.Choice, error) {
	all, err := l.d.Taxonomies.All(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	var out []*pb.Choice
	for _, t := range all.Taxonomies {
		if t.SubjectCount == 0 {
			continue
		}
		c := &pb.Choice{Of: t.Id, Name: t.Name, About: t.Purpose, Groups: t.SubjectCount,
			Levels: max(1, t.Measures.GetLevels())}
		if t.Documents > 0 {
			c.Share = float64(t.Filed) / float64(t.Documents)
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b *pb.Choice) int { return cmp.Compare(b.Share, a.Share) })
	return out, nil
}

// Tree reads the subjects of a taxonomy.
func (l subjectLabels) Tree(ctx context.Context, of string) (*clusters.Tree, error) {
	all, err := l.d.Taxonomies.All(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	for _, t := range all.Taxonomies {
		if t.Id != of {
			continue
		}
		tree, version, err := l.d.Taxonomies.Tree(ctx, scope.Of(ctx), of)
		if err != nil {
			return nil, err
		}
		out := &clusters.Tree{Name: t.Name, Version: version}
		for _, s := range tree.Subjects {
			out.Groups = append(out.Groups, clusters.Label{ID: s.ID, Parent: s.Parent, Name: s.Label,
				About: s.Definition})
		}
		return out, nil
	}
	return nil, fault.Invalid("there is no taxonomy " + of + " any more")
}

// Changed reads the documents that were filed. A document counts under one subject: where a person put it, else where
// it fits best.
func (l subjectLabels) Changed(ctx context.Context, of, after string, limit int) ([]clusters.Labelled, string, bool,
	error) {
	filed, next, err := l.d.Taxonomies.FiledAfter(ctx, scope.Of(ctx), of, after, limit)
	if err != nil {
		return nil, "", false, err
	}
	out := make([]clusters.Labelled, len(filed))
	for i, f := range filed {
		out[i].Doc = f.DocID
		if len(f.Places) > 0 {
			out[i].Label = slices.MaxFunc(f.Places, func(a, b taxonomies.FiledPlace) int {
				if a.ByPerson != b.ByPerson {
					if a.ByPerson {
						return 1
					}
					return -1
				}
				return cmp.Compare(a.Score, b.Score)
			}).Subject
		}
	}
	return out, next, len(filed) > 0, nil
}
