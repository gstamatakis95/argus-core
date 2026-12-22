// What a source document means to the facts read from it: how many it gave, and what becomes of its quotes when the
// source gets a new revision. What becomes of them when it is deleted is in cascade.go.

package knowledge

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/documents"
)

// Yield says how many facts and entities a document gave.
func (k *Knowledge) Yield(ctx context.Context, docID string) (facts, entities int, err error) {
	f, err := k.st.Distinct(ctx, Evidence, expr.And(expr.Eq("doc_id", docID), expr.Eq("target_kind", "assertion")),
		"target_id")
	if err != nil {
		return 0, 0, err
	}
	e, err := k.st.Distinct(ctx, Mentions, expr.Eq("doc_id", docID), "entity_id")
	return len(f), len(e), err
}

// SourceRevised moves the evidence of an older text to the new one where the quote survives. A fact that lost its
// quote goes to review and is never deleted.
func (k *Knowledge) SourceRevised(ctx context.Context, oldDoc string, d *Document) error {
	evs, err := k.rows(ctx, Evidence, expr.Eq("doc_id", oldDoc))
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if err := k.requote(ctx, ev, d); err != nil {
			return err
		}
	}
	return nil
}

// requote points one piece of evidence at the new text, or queues its fact for review.
func (k *Knowledge) requote(ctx context.Context, ev store.Row, d *Document) error {
	q := store.Str(ev, "quote")
	if start := documents.Find(d.Body, q); start >= 0 {
		_, err := k.update(ctx, Evidence, expr.Eq("id", store.Str(ev, "id")), store.Row{"doc_id": d.ID,
			"revision": d.Revision, "start": start, "end": start + len([]rune(q))})
		return err
	}
	if store.Str(ev, "target_kind") != "assertion" {
		return nil
	}
	items, err := k.review.Items(ctx, "")
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.TargetID == store.Str(ev, "target_id") && it.Status == "open" {
			return nil
		}
	}
	_, err = k.review.AddItem(ctx, Item{Kind: "revalidate", TargetID: store.Str(ev, "target_id"), Status: "open",
		Priority: 0.6, Payload: map[string]any{"reason": "source revision no longer contains the quote", "quote": q,
			"doc_id": d.ID}})
	return err
}
