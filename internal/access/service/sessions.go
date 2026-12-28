// Sessions of people who sign in with their browser. A session is an access token for everywhere, kept in a cookie that
// no script can read, and made by a provider or with a password.

package service

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
)

// SessionCookie is the cookie a session is kept in.
const SessionCookie = "argus_session"

// byProvider marks the tokens that are sessions, in front of the name of the provider that made them.
const byProvider = "provider:"

// sessionOf is the session of a request, or "".
func sessionOf(h http.Header) string {
	r := http.Request{Header: h}
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

// HasSession tells whether a request carries a session, whatever it is worth.
func HasSession(h http.Header) bool { return sessionOf(h) != "" }

// OpenSession signs somebody in whom a provider told us about, and returns their session.
func (s *Service) OpenSession(ctx context.Context, provider string, l identity.Login, lasts time.Duration) (string,
	error) {
	if l.Subject == "" {
		return "", unauthenticated("the identity provider did not say who you are")
	}
	c, err := s.signIn(ctx, provider, l)
	if err != nil {
		return "", s.internal(err)
	}
	if err := s.bootstrap(ctx, c); err != nil {
		return "", s.internal(err)
	}
	raw, err := s.openFor(ctx, c.ID, byProvider+provider, "Signed in with "+provider, lasts)
	return raw, s.internal(err)
}

// isSession tells whether a token is a session.
func isSession(k store.Token) bool {
	return k.CreatedBy == byPassword || strings.HasPrefix(k.CreatedBy, byProvider)
}

// openFor makes a session for somebody, and clears away those of theirs that have ended.
func (s *Service) openFor(ctx context.Context, user, by, name string, lasts time.Duration) (string, error) {
	var raw string
	err := s.DB.Tx(ctx, store.Bind{User: user}, func(tx store.Tx) error {
		ks, err := tx.Tokens(ctx, "", user)
		if err != nil {
			return err
		}
		for _, k := range ks {
			if isSession(k) && k.ExpiresAt != nil && now().After(*k.ExpiresAt) {
				if err := tx.DeleteToken(ctx, k.ID); err != nil {
					return err
				}
			}
		}
		until := now().Add(lasts)
		_, raw, err = newToken(ctx, tx, store.Token{User: user, Name: name, CreatedBy: by, ExpiresAt: &until})
		return err
	})
	return raw, err
}

// CloseSession ends the session of a request, if it has one.
func (s *Service) CloseSession(ctx context.Context, h http.Header) error {
	raw := sessionOf(h)
	if raw == "" {
		return nil
	}
	k, _, err := s.readToken(ctx, raw)
	if err != nil || !isSession(k) {
		return nil //nolint:nilerr // a session that does not work has ended already
	}
	return s.internal(s.DB.Tx(ctx, store.Bind{Token: k.ID}, func(tx store.Tx) error {
		return tx.DeleteToken(ctx, k.ID)
	}))
}

// moveSession gives the session of a request, if it has one, to another person: the one its login now belongs to.
func (s *Service) moveSession(ctx context.Context, h http.Header, to string) error {
	raw := sessionOf(h)
	if raw == "" {
		return nil
	}
	k, _, err := s.readToken(ctx, raw)
	if err != nil {
		return err
	}
	return s.DB.Tx(ctx, store.Bind{User: to, Token: k.ID}, func(tx store.Tx) error {
		if err := tx.DeleteToken(ctx, k.ID); err != nil {
			return err
		}
		k.User = to
		return tx.InsertToken(ctx, k)
	})
}

// bySession is whoever signed in with a session. What they make lasts longer than it does.
func (s *Service) bySession(ctx context.Context, raw string) (caller, error) {
	k, u, err := s.readToken(ctx, raw)
	if err != nil {
		return caller{}, err
	}
	if k.CreatedBy == byPassword && k.Tenant == "" && s.Passwords {
		return caller{User: u}, nil
	}
	provider, ok := strings.CutPrefix(k.CreatedBy, byProvider)
	if !ok || k.Tenant != "" {
		return caller{}, errToken
	}
	c := caller{User: u}
	return c, s.DB.Tx(ctx, store.Bind{User: u.ID}, func(tx store.Tx) error {
		ls, err := tx.Logins(ctx, []string{u.ID})
		if i := slices.IndexFunc(ls, func(l store.Login) bool { return l.Provider == provider }); i >= 0 {
			c.Login = &ls[i]
			c.Email, c.Verified = ls[i].Email, u.Verified && ls[i].Email == u.Email
		}
		return err
	})
}
