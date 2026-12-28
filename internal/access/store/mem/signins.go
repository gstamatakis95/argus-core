// Logins and access tokens.

package mem

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
)

// LoginOf finds a login by the provider's own id of the person.
func (t *tx) LoginOf(_ context.Context, provider, subject string) (store.Login, error) {
	l, ok := t.logins[key{provider, subject}]
	if !ok {
		return l, store.ErrNotFound
	}
	return l, nil
}

// PutLogin stores a login as seen now.
func (t *tx) PutLogin(_ context.Context, l store.Login) error {
	if _, ok := t.users[l.User]; !ok {
		return store.ErrNotAllowed
	}
	l.LastSeen, l.Groups = time.Now(), slices.Clone(l.Groups)
	t.logins[key{l.Provider, l.Subject}] = l
	return nil
}

// Logins are those of some people, by provider.
func (t *tx) Logins(_ context.Context, users []string) ([]store.Login, error) {
	var out []store.Login
	for _, l := range t.logins {
		if slices.Contains(users, l.User) {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(a, b store.Login) int {
		return strings.Compare(a.Provider+"\x00"+a.Subject, b.Provider+"\x00"+b.Subject)
	})
	return out, nil
}

// reads tells whether the transaction may read and change a token.
func (t *tx) reads(k store.Token) bool {
	return t.mine(k.Tenant) || (k.User != "" && k.User == t.bind.User) || (k.ID != "" && k.ID == t.bind.Token)
}

// TokenByID reads one token.
func (t *tx) TokenByID(_ context.Context, id string) (store.Token, error) {
	k, ok := t.tokens[id]
	if !ok || !t.reads(k) {
		return store.Token{}, store.ErrNotFound
	}
	return k, nil
}

// Tokens are those of a person that work in one tenant, or everywhere when tenant is empty.
func (t *tx) Tokens(_ context.Context, tenant, user string) ([]store.Token, error) {
	return t.pick(func(k store.Token) bool { return k.Tenant == tenant && k.User == user }), nil
}

// TokensMadeFor are the tokens of one tenant that a person made for others.
func (t *tx) TokensMadeFor(_ context.Context, tenant, by string) ([]store.Token, error) {
	return t.pick(func(k store.Token) bool { return k.Tenant == tenant && k.CreatedBy == by && k.User != by }), nil
}

// pick returns the tokens which picks among those the transaction may read, the newest first.
func (t *tx) pick(which func(store.Token) bool) []store.Token {
	var out []store.Token
	for _, k := range t.tokens {
		if which(k) && t.reads(k) {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b store.Token) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out
}

// InsertToken stores a new token.
func (t *tx) InsertToken(_ context.Context, k store.Token) error {
	if _, ok := t.users[k.User]; !ok || !t.reads(k) {
		return store.ErrNotAllowed
	}
	if _, ok := t.tokens[k.ID]; ok {
		return store.ErrExists
	}
	k.CreatedAt = time.Now()
	t.tokens[k.ID] = k
	return nil
}

// UseToken notes that a token was used now.
func (t *tx) UseToken(ctx context.Context, id string) error {
	k, err := t.TokenByID(ctx, id)
	if err != nil {
		return err
	}
	now := time.Now()
	k.UsedAt = &now
	t.tokens[id] = k
	return nil
}

// DeleteToken deletes a token.
func (t *tx) DeleteToken(ctx context.Context, id string) error {
	if _, err := t.TokenByID(ctx, id); err != nil {
		return err
	}
	delete(t.tokens, id)
	return nil
}

// DeleteTokensOf deletes those of a person that work in one tenant.
func (t *tx) DeleteTokensOf(_ context.Context, tenant, user string) error {
	maps.DeleteFunc(t.tokens, func(_ string, k store.Token) bool {
		return k.Tenant == tenant && k.User == user && t.reads(k)
	})
	return nil
}
