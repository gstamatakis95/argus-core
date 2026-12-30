// The suite against a provider of both kinds that does everything right.

package porttest

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/url"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
)

// ann is the one person the provider knows.
var ann = identity.Login{Subject: "17", Email: "ann@example.org", EmailVerified: true, Name: "Ann",
	Groups: []string{"ops"}}

// doorman lets Ann in, by a header or by a code that is good for the visit it was made in.
type doorman struct{}

// Name names it.
func (doorman) Name() string { return "doorman" }

// Title is what its button says.
func (doorman) Title() string { return "The doorman" }

// Identify knows one word.
func (doorman) Identify(_ context.Context, h http.Header) (identity.Login, error) {
	switch h.Get("X-Word") {
	case "":
		return identity.Login{}, identity.ErrNotMine
	case "sesame":
		return ann, nil
	}
	return identity.Login{}, identity.ErrRefused
}

// Start makes a word for one visit.
func (doorman) Start(_ context.Context, callback string) (string, []byte, error) {
	word := rand.Text()
	return "https://door.example.org/?word=" + word + "&back=" + url.QueryEscape(callback), []byte(word), nil
}

// Finish takes the word of the same visit.
func (doorman) Finish(_ context.Context, _ string, answer url.Values, keep []byte) (identity.Login, error) {
	if w := answer.Get("code"); w == "" || w != string(keep) {
		return identity.Login{}, identity.ErrRefused
	}
	return ann, nil
}

// TestDoorman runs the suite.
func TestDoorman(t *testing.T) {
	Identity(t, IdentityCase{Provider: doorman{}, Want: ann, Known: http.Header{"X-Word": {"sesame"}},
		Wrong: map[string]http.Header{"a wrong word": {"X-Word": {"barley"}}},
		Visit: func(redirect string) url.Values {
			u, _ := url.Parse(redirect)
			return url.Values{"code": {u.Query().Get("word")}}
		}})
}
