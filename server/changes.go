// The changes of agents, as the operations need them.

package server

import (
	"context"
	"log/slog"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
)

// agentChanges lets the operations try and keep changes in the domains.
type agentChanges struct {
	*core.Domains
}

// TryChange runs a change, says what it would touch and takes it back.
func (a agentChanges) TryChange(ctx context.Context, sc scope.Scope, run func(ctx context.Context)) (any, error) {
	return a.Domains.TryChange(ctx, sc, run)
}

// unnamed tells the operations which id of a refused call is none. The refusal itself says enough when that fails.
func unnamed(d *core.Domains) operations.Names {
	return func(ctx context.Context, sc scope.Scope, args []byte) string {
		why, err := d.Unnamed(scope.With(ctx, sc), args)
		if err != nil {
			slog.WarnContext(ctx, "operations: no hint for a refused call", "err", err)
		}
		return why
	}
}
