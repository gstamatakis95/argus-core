// Package scope names the tenant and namespace every row, document and message carries, for code outside core.
package scope

import (
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Scope is a tenant and a namespace.
type Scope = scope.Scope

// Default is the scope of a single-user run.
var Default = scope.Default

// New checks and returns a scope. Empty parts take the defaults.
func New(tenant, namespace string) (Scope, error) {
	return scope.New(tenant, namespace)
}
