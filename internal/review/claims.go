// How a decision takes a row before it changes anything else, so that of two decisions at once only one has an effect.
// The row says "deciding" from then on, with who and since when, and gets its final status once the effect is there. A
// process that dies in between leaves the row in that status, and the next read of a queue opens it again. People and
// callers see such a row as open.

package review

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	// deciding is the status of a row whose decision is being carried out.
	deciding = "deciding"
	// staleClaim is how long a decision may take before its row is taken for left behind.
	staleClaim = 10 * time.Minute
)

// claimFields are what a decision sets on its row, whichever of them the table has.
var claimFields = []string{"decided_by", "decided_at", "reason", "note", "decision_note"}

// claim moves a row from the status it was read in to its new one, unless someone else moved it first, and tells
// whether it did.
func (r *Review) claim(ctx context.Context, t *store.Table, row, vals store.Row) (bool, error) {
	n, err := r.update(ctx, t, expr.And(expr.Eq("id", store.Str(row, "id")),
		expr.Eq("status", store.Str(row, "status"))), vals)
	return n > 0, err
}

// held selects the row of a claim as long as nobody else has claimed it since.
func held(row, claimed store.Row) expr.Expr {
	return expr.And(expr.Eq("id", store.Str(row, "id")), expr.Eq("status", store.Str(claimed, "status")),
		expr.Eq("decided_at", store.Str(claimed, "decided_at")))
}

// release puts a claimed row back as it was read, for a decision that could not be carried out, and returns why it
// could not. It also runs when the request was cancelled meanwhile.
func (r *Review) release(ctx context.Context, t *store.Table, row, claimed store.Row, why error) error {
	was := store.Row{}
	for k := range claimed {
		was[k] = row[k]
	}
	_, err := r.update(context.WithoutCancel(ctx), t, held(row, claimed), was)
	return errors.Join(why, err)
}

// finish gives a claimed row its final status and whatever else the decision left, once its effect is there. A row that
// was opened again because the effect took so long gets it as well. A row that someone else closed meanwhile, as an
// edit of its fact does, keeps what they wrote, and that is no error.
func (r *Review) finish(ctx context.Context, t *store.Table, row, claimed, left store.Row) error {
	vals := store.Copy(claimed)
	maps.Copy(vals, left)
	_, err := r.update(context.WithoutCancel(ctx), t, expr.Or(held(row, claimed),
		expr.And(expr.Eq("id", store.Str(row, "id")), expr.Eq("status", "open"))), vals)
	return err
}

// Reopen opens the items, suggestions and proposals again whose decision was never finished. It is called when a queue
// is read, and writes nothing when there are none.
func (r *Review) Reopen(ctx context.Context) error {
	for _, t := range []*store.Table{Items, Suggestions, Proposals} {
		if err := r.reopen(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

// reopen opens the rows of one table again that were left behind. A look at the past changes nothing.
func (r *Review) reopen(ctx context.Context, t *store.Table) error {
	if store.ViewOf(ctx) != nil {
		return nil
	}
	left := expr.And(expr.Eq("status", deciding),
		expr.Lt("decided_at", bitemporal.Micros(time.Now().Add(-staleClaim))))
	n, err := r.st.Count(ctx, t, left)
	if err != nil || n == 0 {
		return err
	}
	vals := store.Row{"status": "open"}
	for _, c := range claimFields {
		if t.Has(c) {
			vals[c] = nil
		}
	}
	ctx = r.st.Acting(r.bound(ctx), "system", "argus", "open an unfinished decision again", false)
	_, err = r.update(ctx, t, left, vals)
	return err
}

// StateOpen is the state of an item, a suggestion or a proposal that waits for a person.
const StateOpen = "open"

// InState selects the rows in a state. What is being decided counts as open.
func InState(state string) expr.Expr {
	if state == StateOpen {
		return expr.In("status", StateOpen, deciding)
	}
	return expr.Eq("status", state)
}

// Shown is a row as people and callers see it: one that is being decided is still open.
func Shown(row store.Row) store.Row {
	if store.Str(row, "status") != deciding {
		return row
	}
	out := store.Copy(row)
	out["status"] = "open"
	for _, c := range claimFields {
		if _, ok := out[c]; ok {
			out[c] = nil
		}
	}
	return out
}

// shownAll is Shown for every row.
func shownAll(rows []store.Row) []store.Row {
	out := make([]store.Row, len(rows))
	for i, row := range rows {
		out[i] = Shown(row)
	}
	return out
}

// takenError is the error for a decision about something that is decided already, or is being decided.
func takenError(what, status string) error {
	if status == deciding {
		return fault.Invalid("someone else is deciding %s right now", what)
	}
	return fault.Invalid("%s is already %s", what, status)
}
