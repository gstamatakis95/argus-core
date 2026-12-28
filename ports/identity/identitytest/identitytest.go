// Package identitytest is the contract of an identity provider (ports/identity) as tests. Every provider passes Run,
// core's example too, by itself and as a plug-in in another process.
package identitytest

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
)

// Callback is the address that Run has people come back to.
const Callback = "https://argus.example.org/sign-in/test/callback"

// Case is a provider under test, with what only its author knows. What stays empty is not tested.
type Case struct {
	Provider identity.Provider
	// Known are the headers of a request the provider knows somebody by, and Want is who that is.
	Known http.Header
	Want  identity.Login
	// Wrong are the headers of requests that are meant for the provider and have to be refused, such as one with an
	// expired token.
	Wrong map[string]http.Header
	// Visit does what a person and the sign-in page do, for a provider that is a Browser: from the address that Start
	// gave to the query parameters the person comes back with. Want is who signs in.
	Visit func(redirect string) url.Values
}

// Run runs the contract against a provider, and against the same one as a plug-in.
func Run(t *testing.T, c Case) {
	t.Run("in the binary", func(t *testing.T) { run(t, c) })
	t.Run("as a plug-in", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.Handle(identity.Handler(c.Provider))
		srv := httptest.NewServer(mux)
		defer srv.Close()
		p, err := identity.Dial(t.Context(), srv.Client(), srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		if _, was := c.Provider.(identity.Browser); was {
			if _, is := p.(identity.Browser); !is {
				t.Fatal("nobody can sign in with a browser any more")
			}
		}
		c.Provider = p
		run(t, c)
	})
}

// run runs every part of the contract.
func run(t *testing.T, c Case) {
	t.Run("name", func(t *testing.T) { name(t, c.Provider) })
	t.Run("strangers", func(t *testing.T) { strangers(t, c.Provider) })
	t.Run("known", func(t *testing.T) { known(t, c) })
	t.Run("wrong", func(t *testing.T) { wrong(t, c) })
	if b, ok := c.Provider.(identity.Browser); ok {
		t.Run("browser", func(t *testing.T) { browser(t, c, b) })
	}
}

// name checks that a provider has a name that logins can be kept under.
func name(t *testing.T, p identity.Provider) {
	if n := p.Name(); !identity.NamePattern.MatchString(n) || n != p.Name() {
		t.Errorf("%q is no name: use lower case, digits and dashes, and always the same", n)
	}
}

// strangers checks that a request the provider knows nothing about is left to the others.
func strangers(t *testing.T, p identity.Provider) {
	for what, h := range map[string]http.Header{
		"nothing":                     {},
		"an access token of Argus":    {"Authorization": {"Bearer argus_0123456789abcdef_00"}},
		"a scheme nobody knows":       {"Authorization": {"Something else"}},
		"a cookie of somebody else's": {"Cookie": {"theme=dark"}},
	} {
		if l, err := p.Identify(t.Context(), h); !errors.Is(err, identity.ErrNotMine) {
			t.Errorf("a request with %s: %+v, %v, not ErrNotMine", what, l, err)
		}
	}
}

// known checks that a provider says who somebody is, and the same each time.
func known(t *testing.T, c Case) {
	if c.Known == nil {
		t.Skip("no request that the provider knows somebody by")
	}
	for range 2 {
		l, err := c.Provider.Identify(t.Context(), c.Known.Clone())
		if err != nil {
			t.Fatal(err)
		}
		same(t, l, c.Want)
	}
}

// same checks a login against the one that is wanted.
func same(t *testing.T, got, want identity.Login) {
	t.Helper()
	switch {
	case !reflect.DeepEqual(got, want):
		t.Errorf("it is %+v, not %+v", got, want)
	case got.Subject == "":
		t.Error("somebody without an id of the provider's")
	case got.EmailVerified && got.Email == "":
		t.Error("an address that was checked, and is not there")
	}
}

// wrong checks that a bad sign-in is refused, and not left to the other providers.
func wrong(t *testing.T, c Case) {
	for what, h := range c.Wrong {
		if l, err := c.Provider.Identify(t.Context(), h.Clone()); !errors.Is(err, identity.ErrRefused) {
			t.Errorf("%s: %+v, %v, not ErrRefused", what, l, err)
		}
	}
}

// browser checks the way to the provider and back.
func browser(t *testing.T, c Case, b identity.Browser) {
	if b.Title() == "" {
		t.Error("the button to sign in says nothing")
	}
	to, keep, err := b.Start(t.Context(), Callback)
	if err != nil {
		t.Fatal(err)
	}
	if u, err := url.Parse(to); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		t.Fatalf("%q is no address to send somebody to", to)
	}
	for what, answer := range map[string]url.Values{"nothing": {}, "an error": {"error": {"access_denied"}}} {
		if l, err := b.Finish(t.Context(), Callback, answer, keep); !errors.Is(err, identity.ErrRefused) {
			t.Errorf("somebody who came back with %s: %+v, %v, not ErrRefused", what, l, err)
		}
	}
	if c.Visit == nil {
		return
	}
	l, err := b.Finish(t.Context(), Callback, c.Visit(to), keep)
	if err != nil {
		t.Fatal(err)
	}
	same(t, l, c.Want)
}
