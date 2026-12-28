// What the clusters domain writes: an entity stands for a cluster of documents, every document of the cluster mentions
// it, and argus links the entities in those documents to it. All of it can be taken back.

package knowledge

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// ClusterFeature is the feature of a fact that was written because of a cluster. It holds the entity the cluster was
// given at first.
const ClusterFeature = "cluster"

// Mention records where documents mention an entity. A document that mentions it already is passed over.
func (k *Knowledge) Mention(ctx context.Context, entity, class, author string, at []Span) error {
	if len(at) == 0 {
		return nil
	}
	ctx = k.acting(ctx, access.Agent, author, "documents of a cluster", true)
	return k.st.InTx(ctx, func(ctx context.Context) error {
		docs := make([]string, len(at))
		for i, sp := range at {
			docs[i] = sp.DocID
		}
		have, err := k.st.Distinct(ctx, Mentions, expr.And(expr.Eq("entity_id", entity), expr.In("doc_id", docs...)),
			"doc_id")
		if err != nil {
			return err
		}
		var rows []store.Row
		for _, sp := range at {
			if !have[sp.DocID] {
				rows = append(rows, store.Row{"doc_id": sp.DocID, "start": sp.Start, "end": sp.End, "text": sp.Quote,
					"entity_id": entity, "class_id": class})
			}
		}
		if len(rows) == 0 {
			return nil
		}
		return k.st.InsertMany(k.ctx(ctx), Mentions, rows)
	})
}

// WithdrawCluster takes back the entity of a cluster: the facts that argus wrote because of it, its mentions, and the
// entity itself. What people wrote or confirmed stays, and then the entity stays too. An entity that was merged into
// another one is only parted from the facts.
func (k *Knowledge) WithdrawCluster(ctx context.Context, entity, kind, author string) (bool, error) {
	kept := false
	ctx = k.acting(ctx, kind, author, "cluster unpinned", true)
	return kept, k.st.InTx(ctx, func(ctx context.Context) error {
		e, err := k.Entity(ctx, entity)
		if err != nil || e == nil {
			return err
		}
		o, err := k.onto(ctx)
		if err != nil {
			return err
		}
		id := store.Str(e, "id")
		c := newCascade(k, o, "", kind, author, &Removal{})
		c.why = "cluster unpinned"
		if kept, err = c.unlink(ctx, entity, id); err != nil {
			return err
		}
		if err := c.finish(ctx); err != nil {
			return err
		}
		if id != entity || kept || store.Str(e, "status") != "active" {
			kept = true
			return nil
		}
		if _, err := k.st.Delete(k.ctx(ctx), Mentions, expr.Eq("entity_id", id)); err != nil {
			return err
		}
		if _, err := k.update(ctx, Entities, expr.Eq("id", id), store.Row{"status": "orphaned"}); err != nil {
			return err
		}
		return k.logABox(ctx, map[string]any{"op": "withdraw_entity", "id": id}, kind, author)
	})
}

// unlink retracts the facts that argus wrote because of a cluster. id is the entity that stands for the cluster now. It
// tells whether that has other facts.
func (c *cascade) unlink(ctx context.Context, entity, id string) (bool, error) {
	facts, err := c.k.rows(ctx, Assertions, expr.And(expr.Or(expr.Eq("subject_id", id), expr.Eq("object_id", id)),
		expr.In("status", "committed", "pending", "superseded")))
	if err != nil {
		return false, err
	}
	others := false
	for _, a := range facts {
		of := store.Str(store.Map(a, "features"), ClusterFeature)
		if of == "" || id != entity && of != entity || store.Bool(a, "locked") ||
			store.Str(a, "origin") != access.Agent {
			others = true
			continue
		}
		if err := c.retract(ctx, a); err != nil {
			return false, err
		}
	}
	return others, nil
}
