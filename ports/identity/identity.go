// Package identity is the port for signing people in. A provider answers one question, who is this, from the headers of
// a request. Everything else is core's: people, teams, roles, tenants, namespaces, sessions and what anybody may do. A
// new provider is one Go type with two methods, or a server in any language (Dial). The suite identitytest checks it.
package identity

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
)

// NamePattern is what the name of a provider looks like. It is part of addresses.
var NamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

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

// Browser is a provider that people can sign in with from the workbench. Core sends them away and takes them back,
// makes sure that it is the same person, and remembers them in a session. What a provider of the OpenID Connect kind
// has to do is make the address of its sign-in page, and exchange the code it gets for who somebody is.
type Browser interface {
	Provider
	// Title is what the button to sign in says, such as "Google".
	Title() string
	// Start gives the address to send somebody to. Callback is the address of Argus that they come back to, always the
	// same one. Core sets the query parameter "state", and the provider has to send it back. Keep is handed to Finish
	// again, such as the verifier of PKCE. It lies in a cookie of the person's own browser until then, so it is no
	// place for a secret of the provider.
	Start(ctx context.Context, callback string) (redirect string, keep []byte, err error)
	// Finish reads the query parameters somebody came back with. ErrRefused says that they may not sign in.
	Finish(ctx context.Context, callback string, answer url.Values, keep []byte) (Login, error)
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
