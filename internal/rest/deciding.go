// What a person decides on has a state between open and decided: while a decision is carried out, a review item, a
// suggestion or a proposal is "deciding". That normally lasts milliseconds, and longer only when a process stopped in
// the middle, after which it is open again. Nothing is decided until then, so the REST API shows it as open.

package rest

import (
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/review"
)

const (
	stateOpen     = "open"
	stateDeciding = "deciding"
)

// inState selects the rows in a state. What is being decided counts as open.
func inState(state string) expr.Expr {
	if state == stateOpen {
		return expr.In("status", stateOpen, stateDeciding)
	}
	return expr.Eq("status", state)
}

// stateOf is the state of a row as the REST API shows it.
func stateOf(r store.Row) string {
	if s := store.Str(r, "status"); s != stateDeciding {
		return s
	}
	return stateOpen
}

// proposalRows are the proposals in a state (every state when empty), newest first, those being decided among the open.
func proposalRows(c *call, r *review.Review, state string) ([]store.Row, error) {
	rows, err := r.ProposalsList(c.ctx, state)
	if err != nil || state != stateOpen {
		return rows, err
	}
	more, err := r.ProposalsList(c.ctx, stateDeciding)
	if err != nil || len(more) == 0 {
		return rows, err
	}
	seen := map[string]bool{}
	rows = slices.DeleteFunc(append(rows, more...), func(p store.Row) bool {
		id := store.Str(p, "id")
		was := seen[id]
		seen[id] = true
		return was
	})
	slices.SortStableFunc(rows, func(a, b store.Row) int {
		return strings.Compare(store.Str(b, "created_at"), store.Str(a, "created_at"))
	})
	return rows, nil
}
