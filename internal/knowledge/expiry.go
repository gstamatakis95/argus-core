// The two writes the alerts domain makes on facts: closing a fact whose stated end has passed, and a person saying
// that a fact which ended, or is about to, still holds (alerts.py's expiry sweep and extend).

package knowledge

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Expire marks a committed fact whose end has passed as superseded, as an agent named author with the reason
// given, and logs it as a supersede.
func (k *Knowledge) Expire(ctx context.Context, id, validTo, author, reason string) error {
	wctx := k.acting(ctx, "agent", author, reason, false)
	if _, err := k.update(wctx, Assertions, expr.Eq("id", id), store.Row{"status": "superseded"}); err != nil {
		return err
	}
	op := map[string]any{"op": "supersede", "id": id, "valid_to": loose.NilIfBlank(validTo), "by": nil,
		"reason": "expired"}
	return k.logABox(ctx, op, "agent", author)
}

// KeepHolding is a person saying a fact still holds: it is committed again with a later end (validTo, empty for
// none) and locked, logged as a reopen (or an edit, when it was still committed) and tagged REVIEWED.
func (k *Knowledge) KeepHolding(ctx context.Context, id, validTo, reviewer, reason string) error {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	if a == nil {
		return fault.Missing(id)
	}
	if err := Yields(ctx, a); err != nil {
		return err
	}
	wctx := k.acting(ctx, "human", reviewer, reason, false)
	source := ""
	if validTo != "" {
		source = endPerson
	}
	vals := store.Row{"status": "committed", "valid_to": loose.NilIfBlank(validTo), "locked": !access.ByAgent(ctx),
		"features": stampEnd(store.Map(a, "features"), source, "")}
	if _, err := k.update(wctx, Assertions, expr.Eq("id", id), vals); err != nil {
		return err
	}
	kind := "edit"
	if store.Str(a, "status") == "superseded" {
		kind = "reopen"
	}
	op := map[string]any{"op": kind, "id": id, "valid_to": loose.NilIfBlank(validTo), "was": a["valid_to"]}
	if err := k.logABox(ctx, op, "human", reviewer); err != nil {
		return err
	}
	return k.review.SetTag(ctx, "assertion", id, "REVIEWED", reviewer)
}
