// Deciding review items (review.decide_item): accept, reject, edit or defer. A fact item commits, rejects or
// corrects the fact, a retype item moves the entity. A duplicate item merges or keeps apart. A contradiction item
// retires the older fact or keeps both. A lock-conflict item applies the agent's op as a person's or remembers
// that it was refused, and so does a planned-conflict item.

package review

import (
	"context"
	"errors"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// EditIn is what a reviewer changes with an edit verdict.
type EditIn struct {
	Fact         knowledge.FactEdit
	SubjectClass string
	ClassID      string
	ValidTo      string
}

// statusOf is the item status a decision leaves.
var statusOf = map[string]string{"accept": "accepted", "reject": "rejected", "edit": "edited", "defer": "deferred"}

// isUserError tells whether an error is the caller's (an unknown id, a refused op or a bad value).
func isUserError(err error) bool {
	var ke *registry.KeyError
	var oe *registry.OpError
	return errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalid) || errors.Is(err, knowledge.ErrNotFound) ||
		errors.Is(err, knowledge.ErrInvalid) || errors.As(err, &ke) || errors.As(err, &oe)
}

// Item reads one review item, nil when there is none.
func (r *Review) Item(ctx context.Context, id string) (store.Row, error) {
	return r.st.Get(ctx, Items, id)
}

// openItem reads an item that still waits for a decision.
func (r *Review) openItem(ctx context.Context, id string) (store.Row, error) {
	if err := r.reopen(ctx, Items); err != nil {
		return nil, err
	}
	it, err := r.st.Get(ctx, Items, id)
	if err != nil {
		return nil, err
	}
	if it == nil {
		return nil, notFound(id)
	}
	if s := store.Str(it, "status"); s != "open" {
		return nil, takenError("this item", s)
	}
	return it, nil
}

// DecideItem decides an open review item and returns its new status and what the decision did.
func (r *Review) DecideItem(ctx context.Context, id, action, reviewer, reason string, edit EditIn) (string,
	map[string]any, error) {
	it, err := r.openItem(ctx, id)
	if err != nil {
		return "", nil, err
	}
	status, ok := statusOf[action]
	if !ok {
		return "", nil, invalid("unknown action %s", action)
	}
	if action == "edit" && refusedKind(store.Str(it, "kind")) {
		return "", nil, invalid("this change can only be accepted or rejected")
	}
	if action != "defer" {
		if err := onlyPerson(ctx); err != nil {
			return "", nil, err
		}
	}
	ctx = r.acting(ctx, reviewer, "decide item")
	vals := store.Row{"status": status, "decided_by": reviewer, "decided_at": store.NowOf(ctx)}
	if action != "defer" {
		vals["status"], vals["reason"] = deciding, nullable(reason)
	}
	if won, err := r.claim(ctx, Items, it, vals); err != nil || !won {
		return "", nil, firstErr(err, r.decidedAlready(ctx, id))
	}
	telemetry.Count("argus.review.decisions", 1, map[string]string{"kind": store.Str(it, "kind"), "action": action})
	if action == "defer" {
		return status, map[string]any{}, nil
	}
	result, err := r.decideKind(ctx, itemOf(it), action, reviewer, reason, edit)
	if err != nil {
		return "", nil, r.release(ctx, Items, it, vals, err)
	}
	return status, result, r.finish(ctx, Items, it, vals, store.Row{"status": status})
}

// decidedAlready is the error for an item that someone else decided first.
func (r *Review) decidedAlready(ctx context.Context, id string) error {
	it, err := r.st.Get(ctx, Items, id)
	if err != nil {
		return err
	}
	return takenError("this item", store.Str(it, "status"))
}

// refusedKind tells whether items of a kind hold an agent's change that was refused.
func refusedKind(kind string) bool {
	return kind == "lock_conflict" || kind == "planned_conflict"
}

// nullable is nil for an empty string.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// decideKind carries out a decision on an item of its kind.
func (r *Review) decideKind(ctx context.Context, it knowledge.Item, action, reviewer, reason string, edit EditIn) (
	map[string]any, error) {
	if refusedKind(it.Kind) {
		return r.decideRefused(ctx, it, action, reviewer, reason)
	}
	if err := r.needGraph(); err != nil {
		return nil, err
	}
	yes := action == "accept" || action == "edit"
	switch it.Kind {
	case "retype":
		if !yes {
			return map[string]any{}, nil
		}
		cls := edit.ClassID
		if cls == "" {
			cls = store.Str(it.Payload, "suggested")
		}
		if cls == "" {
			return nil, invalid("a class_id is required")
		}
		return map[string]any{}, r.graph.Retype(ctx, it.TargetID, cls, reviewer)
	case "duplicate":
		return r.decidePair(ctx, it, yes, reviewer)
	case "contradiction":
		return r.graph.DecideContradiction(ctx, it, yes, reviewer, edit.ValidTo)
	}
	return r.decideFact(ctx, it, action, reviewer, reason, edit)
}

// decidePair answers whether two entities are one. The answer to a merge counts the facts that fit differently now.
func (r *Review) decidePair(ctx context.Context, it knowledge.Item, yes bool, reviewer string) (map[string]any, error) {
	if !yes {
		return r.graph.DecideDuplicate(ctx, it, yes, reviewer)
	}
	var out map[string]any
	fit, err := r.Refit(ctx, knowledge.Part{Entities: store.Strings(it.Payload, "pair")},
		func(ctx context.Context) (err error) {
			out, err = r.graph.DecideDuplicate(ctx, it, yes, reviewer)
			return err
		})
	if err != nil {
		return nil, err
	}
	out["revalidation"] = fit
	return out, nil
}

// decideRefused answers an agent's change that was refused, because of a lock or of a planned change. Accepting it
// applies it as a person's edit, which fails while the planned change still stands in the way.
func (r *Review) decideRefused(ctx context.Context, it knowledge.Item, action, reviewer, reason string) (
	map[string]any, error) {
	op, _ := it.Payload["op"].(map[string]any)
	if action == "accept" {
		if err := r.fitsPlans(ctx, it.Kind, op); err != nil {
			return nil, err
		}
		res, err := r.HumanOps(ctx, []registry.Op{op}, reviewer, "accepted lock override proposal")
		if err != nil {
			return nil, err
		}
		return res.object(), nil
	}
	if err := r.needSchema(); err != nil {
		return nil, err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	if reason == "" {
		reason = "other"
	}
	_, err = r.AddRule(ctx, "rejected_op", map[string]any{"signature": OpSignature(op, o), "reason": reason},
		reviewer, "review")
	return map[string]any{}, err
}

// fitsPlans is the error an op of a planned_conflict item would still be refused with.
func (r *Review) fitsPlans(ctx context.Context, kind string, op registry.Op) error {
	if kind != "planned_conflict" {
		return nil
	}
	if err := r.needSchema(); err != nil {
		return err
	}
	_, failed, err := r.schema.DryRun(ctx, []registry.Op{op})
	if err != nil || len(failed) == 0 {
		return err
	}
	return invalid("%s", failed[0].Err)
}

// decideFact accepts, rejects or corrects the fact an item is about.
func (r *Review) decideFact(ctx context.Context, it knowledge.Item, action, reviewer, reason string, edit EditIn) (
	map[string]any, error) {
	a, err := r.graph.Fact(ctx, it.TargetID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, notFound(it.TargetID)
	}
	switch action {
	case "accept":
		return map[string]any{}, r.graph.AcceptFact(ctx, it.TargetID, reviewer, "decide item")
	case "reject":
		if reason == "" {
			reason = "other"
		}
		return map[string]any{}, r.graph.RejectFact(ctx, it.TargetID, reviewer, reason, "decide item")
	}
	if edit.SubjectClass != "" {
		if err := r.graph.Retype(ctx, store.Str(a, "subject_id"), edit.SubjectClass, reviewer); err != nil {
			return nil, err
		}
	}
	if reason == "" {
		reason = "wrong_value"
	}
	nid, err := r.graph.EditFact(ctx, it.TargetID, edit.Fact, reviewer, reason)
	if err != nil {
		return nil, err
	}
	return map[string]any{"assertion_id": nid}, nil
}
