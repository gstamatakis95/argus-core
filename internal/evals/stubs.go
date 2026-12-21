// Placeholders for the eval commands still being ported.

package evals

import (
	"context"
	"errors"
)

// errNotPorted is returned by a command that is not ported yet.
var errNotPorted = errors.New("not ported yet")

// benchCmd is argus bench.
func benchCmd(context.Context, []string, Env) error { return errNotPorted }
