// What the tests plug in: an identity provider whose tokens say who somebody is, and a list of namespaces in memory.

package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
)

// stub is an identity provider that believes whatever a token says.
type stub struct {
	Unverified bool
	Groups     map[string][]string
}

// Name names the provider.
func (s *stub) Name() string { return "stub" }

// Sign makes the token of somebody.
func (s *stub) Sign(email, name, _ string, _ time.Duration) (string, error) {
	b, err := json.Marshal(identity.Login{Subject: "sub-" + strings.ToLower(email), Email: email, Name: name,
		EmailVerified: !s.Unverified, Groups: s.Groups[email]})
	return "stub." + base64.RawURLEncoding.EncodeToString(b), err
}

// Identify reads a token.
func (s *stub) Identify(_ context.Context, h http.Header) (identity.Login, error) {
	raw, ok := strings.CutPrefix(bearer(h), "stub.")
	if !ok {
		return identity.Login{}, identity.ErrNotMine
	}
	var l identity.Login
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(b, &l) != nil {
		return l, identity.ErrRefused
	}
	return l, nil
}

// listed is a list of namespaces by tenant.
type listed map[string][]store.Namespace

// List lists a tenant's namespaces.
func (l listed) List(_ context.Context, tenant string) ([]store.Namespace, error) {
	return append([]store.Namespace{{Name: "default"}}, l[tenant]...), nil
}

// Create adds a namespace.
func (l listed) Create(_ context.Context, tenant, name, title, _ string) (store.Namespace, error) {
	n := store.Namespace{Name: name, Description: title}
	l[tenant] = append(l[tenant], n)
	return n, nil
}
