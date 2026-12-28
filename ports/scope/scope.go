// Package scope names the tenant and namespace every row, document and message carries, for code outside core.
package scope

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Scope is a tenant and a namespace.
type Scope = scope.Scope

// Default is the scope of a single-user run.
var Default = scope.Default

// New checks and returns a scope. Empty parts take the defaults.
func New(tenant, namespace string) (Scope, error) {
	return scope.New(tenant, namespace)
}

// Of is the scope a request works in, once core has let it through, else the default one.
func Of(ctx context.Context) Scope {
	return scope.Of(ctx)
}
