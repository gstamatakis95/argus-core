// Package identity is the port for signing people in. A provider answers one question, who is this, from the headers of
// a request. Everything else is core's: people, teams, roles, tenants, namespaces, sessions and what anybody may do. A
// new provider is one Go type with two methods.
package identity

import (
	"context"
	"errors"
	"net/http"
)

var (
	// ErrNotMine says that a request carries nothing this provider knows, so the next one is asked.
	ErrNotMine = errors.New("this request is not for this identity provider")
	// ErrRefused says that a request is meant for this provider and is wrong, such as an expired token. Nobody else is
	// asked.
	ErrRefused = errors.New("the sign-in was refused")
)

// Provider says who makes a request.
type Provider interface {
	// Name names the provider in lower case, such as "cognito". Logins are kept under it, so it never changes.
	Name() string
	// Identify says who makes a request, or gives ErrNotMine or ErrRefused. Any other error means that the provider
	// could not tell, and the request fails.
	Identify(ctx context.Context, h http.Header) (Login, error)
}

// Login is a person as a provider knows them.
type Login struct {
	// Subject is the provider's own id of the person, which never changes and is never given to somebody else.
	Subject string
	Email   string
	// EmailVerified says that the provider checked that the address is theirs. Invites are only shown to such an
	// address.
	EmailVerified bool
	Name          string
	Picture       string
	// Groups are the provider's groups the person is in. A team can follow one. Nil means that the provider does not
	// say, and leaves the teams as they are.
	Groups []string
}
