// One look at the graph for a team call: the ontology, every entity by id and the review tags, and
// how a fact, an entity or any target reads in a list.

package review

import (
	"cmp"
	"context"
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/ontoview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// live tells whether a fact is in a live state.
func live(a store.Row) bool {
	s := store.Str(a, "status")
	return s == "committed" || s == "pending"
}

// view is what a team call reads once: what shows a fact, the whole ontology, and the entities in their order.
type view struct {
	factview.Graph
	o     *registry.Ontology
	order []string
}

// look reads the ontology, the entities and the tags. A missing port gives an empty part.
func (r *Review) look(ctx context.Context) (*view, error) {
	v := &view{o: registry.New()}
	v.Entities = map[string]store.Row{}
	var err error
	if r.schema != nil {
		if v.o, err = r.schema.Ontology(ctx); err != nil {
			return nil, err
		}
	}
	v.Words = ontoview.View{O: v.o}
	if r.graph != nil {
		ents, err := r.graph.Entities(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			id := store.Str(e, "id")
			v.Entities[id] = e
			v.order = append(v.order, id)
		}
	}
	if v.Tags, err = r.Tags(ctx); err != nil {
		return nil, err
	}
	return v, nil
}

// describe is the label and link of anything a comment, assignment or notification can point at.
func (r *Review) describe(ctx context.Context, v *view, kind, id string) (string, string, error) {
	switch kind {
	case "class", "property":
		if _, l, ok := elementOf(v.o, id); ok {
			return l, "#/ontology/" + id, nil
		}
		return id, "#/ontology/" + id, nil
	case "entity":
		if e := v.Resolve(id); e != nil {
			return store.Str(e, "name"), "#/entities/" + store.Str(e, "id"), nil
		}
		return id, "#/entities/" + id, nil
	case "fact":
		return r.describeFact(ctx, v, id)
	case "proposal":
		p, err := r.st.Get(ctx, Proposals, id)
		if err != nil || p == nil {
			return id, "#/proposals/" + id, err
		}
		return store.Str(p, "title"), "#/proposals/" + id, nil
	case "document":
		return id, "#/sources/" + id, nil
	}
	return id, "#/overview", nil
}

// describeFact reads a fact as "subject, property, object".
func (r *Review) describeFact(ctx context.Context, v *view, id string) (string, string, error) {
	link := "#/item/fact/" + id
	if r.graph == nil {
		return "a fact", link, nil
	}
	a, err := r.graph.Fact(ctx, id)
	if err != nil || a == nil {
		return "a fact", link, err
	}
	f := v.Fact(a)
	return fmt.Sprintf("%s, %s, %s", cmp.Or(f.SubjectName(), "?"), f.Property.Label, loose.Show(f.Says())), link, nil
}
