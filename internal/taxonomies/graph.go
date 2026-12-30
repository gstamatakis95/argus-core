// A taxonomy in the graph, when people want that: every subject is an entity, with a link to the one above it, and the
// documents that say the most about it mention it.

package taxonomies

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

// quoted is how many documents of a subject mention its entity, those that fit it best.
const quoted = 200

// show brings the graph in line with the tree.
func (w *worker) show(ctx context.Context) error {
	if on, err := w.wanted(ctx); err != nil || !on {
		return err
	}
	rows, err := w.st.Rows(ctx, entities, store.Query{Where: of(w.id)})
	if err != nil {
		return err
	}
	have := map[string]store.Row{}
	for _, r := range rows {
		id := store.Str(r, "id")
		if _, ok := w.t.Get(id); ok {
			have[id] = r
			continue
		}
		if err := w.s.hide(ctx, w.st, r); err != nil {
			return err
		}
	}
	if err := w.showUnder(ctx, "", "", have); err != nil {
		return err
	}
	_, err = w.wanted(ctx)
	return err
}

// wanted tells whether people want the taxonomy in the graph. When they do not, nothing of it stays there, also what a
// job added while somebody switched it off.
func (w *worker) wanted(ctx context.Context) (bool, error) {
	now, err := w.st.Get(ctx, trees, w.id)
	if err != nil || store.Bool(now, "in_graph") {
		return true, err
	}
	return false, w.s.hideAll(ctx, w.st, w.id)
}

// showUnder brings the subjects under one in line. entity is that of the one above.
func (w *worker) showUnder(ctx context.Context, parent, entity string, have map[string]store.Row) error {
	for _, x := range w.t.Under(parent) {
		now, err := w.showOne(ctx, x, entity, have[x.ID])
		if err != nil {
			return err
		}
		if err := w.showUnder(ctx, x.ID, now, have); err != nil {
			return err
		}
	}
	return hold(ctx, w.st, w.id)
}

// showOne brings one subject in line.
func (w *worker) showOne(ctx context.Context, x shape.Subject, above string, had store.Row) (string, error) {
	at, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, expr.In("subject_id", w.t.Below(x.ID)...)),
		Order: []expr.Order{expr.Desc("score"), expr.Asc("doc_id")}, Limit: quoted})
	if err != nil {
		return "", err
	}
	n := Node{Entity: store.Str(had, "entity_id"), Label: x.Label, Others: x.Others, Taxonomy: w.t.Plan.Name,
		Broader: above}
	seen := map[string]bool{}
	for _, r := range at {
		id := store.Str(r, "doc_id")
		if q := store.Str(r, "quote"); q != "" && !seen[id] {
			seen[id] = true
			n.Quotes = append(n.Quotes, Quote{DocID: id, Start: int(store.Int(r, "from_at")),
				End: int(store.Int(r, "to_at")), Text: q})
		}
	}
	now, err := w.s.Graph.Show(ctx, n)
	if err != nil || now == n.Entity {
		return now, err
	}
	return now, w.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := w.st.Delete(ctx, entities, expr.Eq("id", x.ID)); err != nil {
			return err
		}
		_, err := w.st.Insert(ctx, entities, store.Row{"id": x.ID, "taxonomy_id": w.id, "entity_id": now,
			"label": x.Label, "parent_id": x.Parent})
		return err
	})
}

// hide takes one subject out of the graph.
func (s *Service) hide(ctx context.Context, st *store.Store, r store.Row) error {
	if err := s.Graph.Hide(ctx, store.Str(r, "entity_id")); err != nil {
		return err
	}
	_, err := st.Delete(ctx, entities, expr.Eq("id", store.Str(r, "id")))
	return err
}

// hideAll takes a taxonomy out of the graph.
func (s *Service) hideAll(ctx context.Context, st *store.Store, tax string) error {
	rows, err := st.Rows(ctx, entities, store.Query{Where: of(tax)})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := s.hide(ctx, st, r); err != nil {
			return err
		}
	}
	return nil
}
