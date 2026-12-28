// Logins and access tokens.

package pg

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
)

// loginFields are a login's fields in the order of the columns read below.
func loginFields(l *store.Login) []any {
	return []any{&l.Provider, &l.Subject, &l.User, &l.Email, &l.Groups, &l.LastSeen}
}

// LoginOf finds a login by the provider's own id of the person.
func (t *tx) LoginOf(ctx context.Context, provider, subject string) (store.Login, error) {
	var l store.Login
	err := t.tx.QueryRow(ctx, `SELECT provider, subject, user_id, email, groups, last_seen_at FROM logins
		WHERE provider = $1 AND subject = $2`, provider, subject).Scan(loginFields(&l)...)
	return l, one(err)
}

// PutLogin stores a login as seen now.
func (t *tx) PutLogin(ctx context.Context, l store.Login) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO logins (provider, subject, user_id, email, groups) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (provider, subject) DO UPDATE SET user_id = EXCLUDED.user_id, email = EXCLUDED.email,
		groups = EXCLUDED.groups, last_seen_at = now()`, l.Provider, l.Subject, l.User, l.Email, l.Groups)
	return err
}

// Logins are those of some people, by provider.
func (t *tx) Logins(ctx context.Context, users []string) ([]store.Login, error) {
	return list(ctx, t.tx, loginFields, `SELECT provider, subject, user_id, email, groups, last_seen_at FROM logins
		WHERE user_id = ANY($1) ORDER BY provider, subject`, users)
}

// tokenCols are the columns tokenFields reads.
const tokenCols = `id, tenant, user_id, name, hash, created_by, created_at, expires_at, used_at` //nolint:gosec

// tokenFields are a token's fields in the order of tokenCols.
func tokenFields(k *store.Token) []any {
	return []any{&k.ID, &k.Tenant, &k.User, &k.Name, &k.Hash, &k.CreatedBy, &k.CreatedAt, &k.ExpiresAt, &k.UsedAt}
}

// TokenByID reads one token.
func (t *tx) TokenByID(ctx context.Context, id string) (store.Token, error) {
	var k store.Token
	err := t.tx.QueryRow(ctx, `SELECT `+tokenCols+` FROM tokens WHERE id = $1`, id).Scan(tokenFields(&k)...)
	return k, one(err)
}

// Tokens are those of a person that work in one tenant, or everywhere when tenant is empty.
func (t *tx) Tokens(ctx context.Context, tenant, user string) ([]store.Token, error) {
	return list(ctx, t.tx, tokenFields, `SELECT `+tokenCols+` FROM tokens WHERE tenant = $1 AND user_id = $2
		ORDER BY created_at DESC, id`, tenant, user)
}

// TokensMadeFor are the tokens of one tenant that a person made for others.
func (t *tx) TokensMadeFor(ctx context.Context, tenant, by string) ([]store.Token, error) {
	return list(ctx, t.tx, tokenFields, `SELECT `+tokenCols+` FROM tokens WHERE tenant = $1 AND created_by = $2
		AND user_id <> $2 ORDER BY created_at DESC, id`, tenant, by)
}

// InsertToken stores a new token.
func (t *tx) InsertToken(ctx context.Context, k store.Token) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO tokens (id, tenant, user_id, name, hash, created_by, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, k.ID, k.Tenant, k.User, k.Name, k.Hash, k.CreatedBy, k.ExpiresAt)
	return err
}

// UseToken notes that a token was used now.
func (t *tx) UseToken(ctx context.Context, id string) error {
	return t.changed(ctx, `UPDATE tokens SET used_at = now() WHERE id = $1`, id)
}

// DeleteToken deletes a token.
func (t *tx) DeleteToken(ctx context.Context, id string) error {
	return t.changed(ctx, `DELETE FROM tokens WHERE id = $1`, id)
}

// DeleteTokensOf deletes those of a person that work in one tenant.
func (t *tx) DeleteTokensOf(ctx context.Context, tenant, user string) error {
	_, err := t.tx.Exec(ctx, `DELETE FROM tokens WHERE tenant = $1 AND user_id = $2`, tenant, user)
	return err
}
