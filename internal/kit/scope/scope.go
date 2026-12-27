// Package scope is the tenant and namespace every row, version and message carries. A tenant owns data ("default"
// on a laptop). A namespace is one knowledge graph of a tenant. Stores are bound to one scope and every statement
// they send is confined to it. Postgres row-level security is a second wall underneath.
package scope

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

const (
	// DefaultTenant is the tenant of a single-user run.
	DefaultTenant = "default"
	// DefaultNamespace is the namespace used when none is named.
	DefaultNamespace = "default"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// Scope is a tenant and a namespace.
type Scope struct {
	Tenant    string `json:"tenant"`
	Namespace string `json:"namespace"`
}

// Default is the default scope.
var Default = Scope{Tenant: DefaultTenant, Namespace: DefaultNamespace}

// checkName validates a tenant or namespace name: 1 to 63 of a-z, 0-9, _ and -, starting with a letter or digit.
func checkName(kind, v string) error {
	if !nameRe.MatchString(v) {
		return fmt.Errorf("%s must be 1-63 characters of a-z, 0-9, '_' or '-', starting with a letter or digit "+
			"(got %q)", kind, v)
	}
	return nil
}

// New validates and returns a scope. Empty parts take the defaults.
func New(tenant, namespace string) (Scope, error) {
	if tenant == "" {
		tenant = DefaultTenant
	}
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if err := checkName("tenant", tenant); err != nil {
		return Scope{}, err
	}
	if err := checkName("namespace", namespace); err != nil {
		return Scope{}, err
	}
	return Scope{Tenant: tenant, Namespace: namespace}, nil
}

// parse reads "tenant/namespace", "tenant" (default namespace) or "" (the default scope).
func parse(key string) (Scope, error) {
	t, ns, _ := strings.Cut(key, "/")
	return New(t, ns)
}

// Key names the scope as tenant/namespace.
func (s Scope) Key() string {
	return s.Tenant + "/" + s.Namespace
}

// Slug names the scope as tenant--namespace, for index and file names.
func (s Scope) Slug() string {
	return s.Tenant + "--" + s.Namespace
}

type ctxKey struct{}

// With returns a context that carries the scope of the caller.
func With(ctx context.Context, s Scope) context.Context {
	return context.WithValue(ctx, ctxKey{}, s)
}

// From returns the caller's scope from a context, and whether one was set.
func From(ctx context.Context) (Scope, bool) {
	s, ok := ctx.Value(ctxKey{}).(Scope)
	return s, ok
}

type visitKey struct{}

// Visit returns the context of a request that only reads in its scope, which nobody has made or filled. Nothing is
// written there on the side, such as how far a search read: nobody would ever erase it.
func Visit(ctx context.Context) context.Context {
	return context.WithValue(ctx, visitKey{}, Of(ctx))
}

// Visiting tells whether a context is one of Visit, still in the same scope.
func Visiting(ctx context.Context) bool {
	s, ok := ctx.Value(visitKey{}).(Scope)
	return ok && s == Of(ctx)
}

// Of is the caller's scope, or the default one when the context carries none.
func Of(ctx context.Context) Scope {
	if s, ok := From(ctx); ok {
		return s
	}
	return Default
}
