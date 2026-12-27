// The errors the domain returns, and how a run learns that it was cancelled.

package extraction

import (
	"context"
	"errors"
)

// ErrNotFound is returned for a document or run that does not exist.
var ErrNotFound = errors.New("not found")

// ErrNoOntology is returned when population runs before any class was accepted.
var ErrNoOntology = errors.New("no accepted ontology version yet: accept a discovery change set first (cold start)")

// errCancelled ends the work of a run that somebody cancelled.
var errCancelled = errors.New("the run was cancelled")

type cancelKey struct{}

// withCancel returns a context whose work asks check, between documents, whether to go on.
func withCancel(ctx context.Context, check func(ctx context.Context) error) context.Context {
	return context.WithValue(ctx, cancelKey{}, check)
}

// cancelled returns why the work of a context must end, nil when it may go on.
func cancelled(ctx context.Context) error {
	check, ok := ctx.Value(cancelKey{}).(func(context.Context) error)
	if err := ctx.Err(); err != nil || !ok {
		return err
	}
	return check(ctx)
}
