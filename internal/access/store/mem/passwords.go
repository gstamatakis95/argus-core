// Usernames and passwords.

package mem

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
)

// PasswordOf finds a password by its username.
func (t *tx) PasswordOf(_ context.Context, username string) (store.Password, error) {
	for _, p := range t.passwords {
		if p.Username == username {
			return p, nil
		}
	}
	return store.Password{}, store.ErrNotFound
}

// Passwords are those of some people, by username.
func (t *tx) Passwords(_ context.Context, users []string) ([]store.Password, error) {
	var out []store.Password
	for _, id := range users {
		if p, ok := t.passwords[id]; ok {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b store.Password) int { return strings.Compare(a.Username, b.Username) })
	return out, nil
}

// PutPassword stores the username and password of a person, in place of those they had.
func (t *tx) PutPassword(ctx context.Context, p store.Password) error {
	if _, ok := t.users[p.User]; !ok || p.Username == "" || p.Username != strings.ToLower(p.Username) {
		return store.ErrNotAllowed
	}
	if had, err := t.PasswordOf(ctx, p.Username); err == nil && had.User != p.User {
		return store.ErrExists
	}
	p.ChangedAt = time.Now()
	t.passwords[p.User] = p
	return nil
}

// DeletePassword takes the username and password of a person away.
func (t *tx) DeletePassword(_ context.Context, user string) error {
	delete(t.passwords, user)
	return nil
}
