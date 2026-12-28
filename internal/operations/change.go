// Running an operation that changes something: first as a preview when the agent asks for one, and with what it takes
// to undo it in the answer.

package operations

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/operations"
)

// undoOperation is the operation that takes a change back.
const undoOperation = "undo_change"

// Changes tries changes and keeps them. TryChange runs a change, says what it touched and takes it back. KeepChange
// runs one and returns the id to undo it with, empty when it touched nothing.
type Changes interface {
	TryChange(ctx context.Context, sc scope.Scope, run func(ctx context.Context)) (any, error)
	KeepChange(ctx context.Context, sc scope.Scope, operation, actor string, run func(ctx context.Context)) (string,
		error)
}

// change is one run of an operation that changes something.
type change struct {
	o       *operations.Operation
	scope   scope.Scope
	by      string
	preview bool
	do      func(ctx context.Context)
	w       *answer
}

// undoing says how an operation is undone.
func undoing(o *operations.Operation) string {
	switch {
	case o.Reads:
		return ""
	case o.Tries:
		return "Its answer has the call that undoes it."
	}
	return cmp.Or(o.Undo, "Nobody has said how to undo it.")
}

// instead is what an agent without the right to change something can do.
const instead = "This is not yours to do. Leave it to a person: suggest_fact or report_wrong_answer " +
	"for a fact, propose_change for the ontology. Or ask for a role that may."

// change runs or previews an operation, and says what to do instead when it is refused for the caller's role.
func (s *Set) change(ctx context.Context, c change) (map[string]any, error) {
	out, err := s.carry(ctx, c)
	if out["status"] == http.StatusForbidden {
		out["instead"] = instead
	}
	return out, err
}

// carry runs or previews an operation.
func (s *Set) carry(ctx context.Context, c change) (map[string]any, error) {
	tries := c.o.Tries && s.Changes != nil
	if c.preview {
		if !tries {
			return map[string]any{"preview": true, "changed": false, "does": c.o.Does, "undo": undoing(c.o),
				"note": "This operation cannot be tried first. Nothing was changed."}, nil
		}
		touched, err := s.Changes.TryChange(ctx, c.scope, c.do)
		if err != nil {
			return nil, err
		}
		out := c.w.shown(0)
		if out["error"] == nil {
			out["preview"], out["changed"], out["would_change"] = true, false, touched
		}
		return out, nil
	}
	if !tries {
		c.do(ctx)
		out := c.w.shown(0)
		if out["error"] == nil {
			out["undo"] = undoing(c.o)
		}
		return out, nil
	}
	id, err := s.Changes.KeepChange(ctx, c.scope, c.o.Name, c.by, c.do)
	out := c.w.shown(0)
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "operations: a change was made and not kept for undoing", "operation", c.o.Name,
			"err", err)
		out["undo"] = "The change was made, but argus could not note how to undo it. get_history shows what was before."
	case id != "":
		out["undo"] = map[string]any{"operation": undoOperation, "arguments": map[string]any{"change_id": id}}
	case c.w.code < http.StatusMultipleChoices:
		out["undo"] = "Nothing was changed, so there is nothing to undo."
	}
	return out, nil
}
