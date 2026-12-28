// Usernames and passwords.

package pg

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
)

// passwordFields are a password's fields in the order of the columns read below.
func passwordFields(p *store.Password) []any {
	return []any{&p.User, &p.Username, &p.Hash, &p.Standard, &p.ChangedAt}
}

// PasswordOf finds a password by its username.
func (t *tx) PasswordOf(ctx context.Context, username string) (store.Password, error) {
	var p store.Password
	err := t.tx.QueryRow(ctx, `SELECT user_id, username, hash, standard, changed_at FROM passwords
		WHERE username = $1`, username).Scan(passwordFields(&p)...)
	return p, one(err)
}

// Passwords are those of some people, by username.
func (t *tx) Passwords(ctx context.Context, users []string) ([]store.Password, error) {
	return list(ctx, t.tx, passwordFields, `SELECT user_id, username, hash, standard, changed_at FROM passwords
		WHERE user_id = ANY($1) ORDER BY username`, users)
}

// PutPassword stores the username and password of a person, in place of those they had.
func (t *tx) PutPassword(ctx context.Context, p store.Password) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO passwords (user_id, username, hash, standard) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id) DO UPDATE SET username = EXCLUDED.username, hash = EXCLUDED.hash,
		standard = EXCLUDED.standard, changed_at = now()`, p.User, p.Username, p.Hash, p.Standard)
	return err
}

// DeletePassword takes the username and password of a person away.
func (t *tx) DeletePassword(ctx context.Context, user string) error {
	_, err := t.tx.Exec(ctx, `DELETE FROM passwords WHERE user_id = $1`, user)
	return err
}
