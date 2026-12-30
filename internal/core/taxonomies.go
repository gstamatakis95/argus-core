// Taxonomies over the other domains: the documents come from the document store, texts are compared with the algorithms
// of the clusters, and a taxonomy that people want in the graph is written there as entities of the class Subject.

package core

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// openTaxonomies opens the taxonomies over the documents and the graph.
func (d *Domains) openTaxonomies(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, taxonomies.Schema, taxonomies.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, taxonomies.Tables...)
	if err != nil {
		return err
	}
	d.Taxonomies = &taxonomies.Service{Home: st, Jobs: d.Jobs, Docs: d.Docs, Group: TextGroups(d),
		Graph: subjectGraph{d}, Gen: d.Gen}
	d.Settings.Saved = func(ctx context.Context, sc scope.Scope) {
		if err := d.Taxonomies.Rethink(ctx, sc); err != nil {
			slog.WarnContext(ctx, "the taxonomies do not know of new settings yet", "error", err)
		}
	}
	return nil
}

// TextGroups compares texts for the taxonomies with the algorithms of the clusters. Without domains it goes by the
// words alone.
func TextGroups(d *Domains) shape.Grouper { return textGroups{d} }

// textGroups is what TextGroups returns.
type textGroups struct{ d *Domains }

const (
	embedAtOnce = 96   // texts in one call to the embedding model
	embedChars  = 4000 // of a text that it reads
	fewGroups   = 3    // the smallest number of groups that is tried
	groupedBy   = 800  // the texts that the number of groups is chosen with
)

// Meaning reads texts with the embedding model of the scope, nil when there is none or it does not answer. The words
// are compared then.
func (g textGroups) Meaning(ctx context.Context, texts []string) ([][]float32, error) {
	if g.d == nil {
		return nil, nil
	}
	e, err := g.d.meaning(ctx)
	if err != nil || e == nil {
		return nil, err
	}
	out := make([][]float32, 0, len(texts))
	for some := range slices.Chunk(texts, embedAtOnce) {
		short := make([]string, len(some))
		for i, t := range some {
			short[i] = strings.ToValidUTF8(t[:min(len(t), embedChars)], "")
		}
		vs, err := e.Embed(ctx, short)
		if err != nil {
			slog.WarnContext(ctx, "taxonomies compare texts by their words", "error", err)
			return nil, ctx.Err()
		}
		out = append(out, vs...)
	}
	return out, nil
}

// Groups puts vectors into the number of groups that stand apart the clearest.
func (textGroups) Groups(ctx context.Context, vs []shape.Vector, dims, most int) ([]int, error) {
	of := make([]int, len(vs))
	by, err := grouping.Topics.Build(struct{}{}, kset.Algorithm(ctx, grouping.Topics.Name()), nil)
	if err != nil {
		return nil, err
	}
	all := pointsOf(vs, dims, len(vs))
	few := pointsOf(vs, dims, groupedBy)
	best, groups := 0.0, 1
	for k := fewGroups; k <= min(most, len(few.Vectors)/2); k++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if apart := standApart(few, by.Centres(few, k)); apart > best {
			best, groups = apart, k
		}
	}
	if groups == 1 {
		return of, nil
	}
	centres := by.Centres(all, groups)
	for i, v := range all.Vectors {
		of[i], _ = grouping.Closest(v, centres)
	}
	return of, nil
}

// pointsOf are at most n of some vectors, evenly taken.
func pointsOf(vs []shape.Vector, dims, n int) grouping.Points {
	n = min(n, len(vs))
	p := grouping.Points{Dims: dims, Vectors: make([]grouping.Vector, n), Texts: make([]int, n)}
	for i := range n {
		v := vs[i*len(vs)/n]
		p.Vectors[i], p.Texts[i] = grouping.Vector{At: v.At, Val: v.Val}, 1
	}
	return p
}

// standApart is how clearly the groups around some centres stand apart, over all points.
func standApart(p grouping.Points, centres [][]float32) float64 {
	of := make([]int, len(p.Vectors))
	for i, v := range p.Vectors {
		of[i], _ = grouping.Closest(v, centres)
	}
	sum := 0.0
	for _, t := range grouping.Describe(p, of, len(centres)) {
		sum += t.Separation * float64(t.Texts)
	}
	return sum / float64(max(1, len(p.Vectors)))
}

// subjectGraph is the graph as the taxonomies write to it.
type subjectGraph struct{ d *Domains }

// The words of the ontology for taxonomies.
const (
	subjectClass  = "Subject"
	narrowerLabel = "narrower than"
	subjectAuthor = "argus"
)

// Show brings a subject in line with the graph.
func (g subjectGraph) Show(ctx context.Context, n taxonomies.Node) (string, error) {
	class, property, err := g.words(ctx)
	if err != nil {
		return "", err
	}
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", err
	}
	id, err := g.entity(ctx, k, class, n)
	if err != nil {
		return "", err
	}
	spans, docs := make([]knowledge.Span, len(n.Quotes)), make([]string, len(n.Quotes))
	for i, q := range n.Quotes {
		spans[i], docs[i] = knowledge.Span{DocID: q.DocID, Start: q.Start, End: q.End, Quote: q.Text}, q.DocID
	}
	if err := k.MentionOnly(ctx, id, docs, subjectAuthor); err != nil {
		return "", err
	}
	if err := k.Mention(ctx, id, class, subjectAuthor, spans); err != nil {
		return "", err
	}
	if err := k.LinkOnly(ctx, id, property, n.Broader, subjectAuthor); err != nil {
		return "", err
	}
	return id, g.link(ctx, k, id, property, n.Broader, spans)
}

// link says what a subject is narrower than, once, also when somebody rejected it. A fact needs a source, so a subject
// without a document has no link yet.
func (subjectGraph) link(ctx context.Context, k *knowledge.Knowledge, id, property, broader string,
	spans []knowledge.Span) error {
	if broader == "" || len(spans) == 0 {
		return nil
	}
	have, err := k.Store().Count(ctx, knowledge.Assertions, expr.And(expr.Eq("property_id", property),
		expr.Eq("subject_id", id), expr.Eq("object_id", broader), expr.Ne("status", "retracted")))
	if err != nil || have > 0 {
		return err
	}
	_, err = k.AddFound(ctx, knowledge.SuggestedFact{Fact: knowledge.FactIn{SubjectID: id, PropertyID: property,
		ObjectID: broader, Confidence: 1, Features: map[string]any{knowledge.ClusterFeature: id},
		Evidence: spans[:min(len(spans), fewQuotes)]}}, subjectAuthor)
	return err
}

// entity finds the entity of a subject and calls it by its name, or adds one.
func (subjectGraph) entity(ctx context.Context, k *knowledge.Knowledge, class string, n taxonomies.Node) (string,
	error) {
	var e store.Row
	var err error
	if n.Entity != "" {
		if e, err = k.Entity(ctx, n.Entity); err != nil {
			return "", err
		}
	}
	there := e != nil && store.Str(e, "status") == "active"
	name := store.Str(e, "name")
	if !there || name != n.Label && !strings.HasPrefix(name, n.Label+" (") {
		if name, err = freeName(ctx, k, class, n.Label); err != nil {
			return "", err
		}
	}
	if there {
		id := store.Str(e, "id")
		return id, k.Call(ctx, id, name, n.Others, subjectAuthor)
	}
	return k.AddEntity(ctx, knowledge.NewEntity{ClassID: class, Name: name, Aliases: n.Others, Origin: access.Agent,
		Author: subjectAuthor})
}

// words makes sure that the ontology has the class and the property for subjects.
func (g subjectGraph) words(ctx context.Context) (class, property string, err error) {
	o, err := clusterGraph(g).ontology(ctx)
	if err != nil {
		return "", "", err
	}
	named := func() string {
		for _, c := range o.ActiveClasses() {
			if strings.EqualFold(c.Label, subjectClass) {
				return c.ID
			}
		}
		return ""
	}
	if class = named(); class == "" {
		if o, err = g.edit(ctx, registry.Op{"op": "add_class", "label": subjectClass,
			"definition": "A subject of a taxonomy, which documents are filed under"}); err != nil {
			return "", "", err
		}
		class = named()
	}
	p := linkOf(o, narrowerLabel, class, class)
	if p == nil {
		if o, err = g.edit(ctx, registry.Op{"op": "add_property", "kind": "object", "label": narrowerLabel,
			"definition": "Is the subject right under another one in its taxonomy", "domain": class,
			"range": class}); err != nil {
			return "", "", err
		}
		p = linkOf(o, narrowerLabel, class, class)
	}
	if p == nil {
		return "", "", fault.Invalid("The ontology does not take the words for subjects")
	}
	return class, p.ID, nil
}

// edit changes the ontology and returns it as it is then.
func (g subjectGraph) edit(ctx context.Context, op registry.Op) (*registry.Ontology, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	got, err := r.Edit(ctx, []registry.Op{op}, access.Agent, subjectAuthor, "a taxonomy goes to the graph")
	if err != nil {
		return nil, err
	}
	if len(got.Failed) > 0 {
		return nil, fault.Invalid("The ontology does not take the words for subjects: %s", got.Failed[0].Error)
	}
	return clusterGraph(g).ontology(ctx)
}

// Hide takes the entity of a subject out of the graph.
func (g subjectGraph) Hide(ctx context.Context, entity string) error {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	_, err = k.WithdrawCluster(ctx, entity, access.Agent, subjectAuthor)
	return err
}
