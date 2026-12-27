// How the graph takes an agent's changes. They count at once, and they are an agent's: unreviewed, open to later
// corrections, without a rule for extraction, and never against what a person made or confirmed.

package knowledge

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// AgentConfidence is how sure the graph is of a fact an agent states by hand. A person's fact has 1.
const AgentConfidence = 0.9

// handOf is the kind of author to write down for a change that says it is of a kind. A change by hand is an agent's
// when an agent makes the call.
func handOf(ctx context.Context, kind string) string {
	if kind == "human" {
		return access.Hand(ctx)
	}
	return kind
}

// SureOf is the confidence of a fact that the caller states by hand.
func SureOf(ctx context.Context) float64 {
	if access.ByAgent(ctx) {
		return AgentConfidence
	}
	return 1
}

// Yields refuses an agent's change of rows that a person made or confirmed. Everybody else may change them.
func Yields(ctx context.Context, rows ...store.Row) error {
	if !access.ByAgent(ctx) {
		return nil
	}
	for _, r := range rows {
		if store.Bool(r, "locked") {
			return invalid("%s", access.Yields)
		}
	}
	return nil
}

// onlyPerson refuses a confirmation by an agent.
func onlyPerson(ctx context.Context) error {
	if access.ByAgent(ctx) {
		return invalid("%s", access.OnlyPerson)
	}
	return nil
}

// mayMerge refuses an agent's merge of an entity that a person made or confirmed into another, and of two that somebody
// said are not the same.
func (k *Knowledge) mayMerge(ctx context.Context, s, d store.Row) error {
	if !access.ByAgent(ctx) {
		return nil
	}
	if err := Yields(ctx, s); err != nil {
		return err
	}
	rules, err := k.review.ActiveRules(ctx, "cannot_link")
	if err != nil {
		return err
	}
	for _, r := range rules {
		for _, p := range [][2]store.Row{{s, d}, {d, s}} {
			if store.Str(r.Payload, "b") != store.Str(p[1], "id") {
				continue
			}
			for _, n := range namesOf(p[0]) {
				if textutil.EntityKey(n) == store.Str(r.Payload, "a") {
					return invalid("%s and %s were kept apart before. %s", store.Str(s, "name"), store.Str(d, "name"),
						access.Yields)
				}
			}
		}
	}
	return nil
}
