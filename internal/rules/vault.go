// The vault keeps the secrets of connections in the database, sealed with a key that is not there (AES-256-GCM). The
// scope and the name are sealed in, so a secret moved to another row does not open.

package rules

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
)

// errNoKey is returned when a secret is to be kept and there is no key to seal it with.
var errNoKey = errors.New("secrets cannot be kept here until ARGUS_SECRETS_KEY is set")

// Vault is a secrets.Store in the database of the rules service.
type Vault struct {
	st   *store.Store
	aead cipher.AEAD
}

var _ secrets.Store = (*Vault)(nil)

// NewVault makes a vault with a key of 32 bytes in base64. Without a key it holds nothing.
func NewVault(st *store.Store, key string) (*Vault, error) {
	if key == "" {
		return &Vault{st: st}, nil
	}
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("ARGUS_SECRETS_KEY must be 32 bytes in base64, make one with: openssl rand -base64 32")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	return &Vault{st: st, aead: aead}, err
}

// bound is what a secret is sealed together with.
func bound(s scope.Scope, name string) []byte {
	return []byte(strings.Join([]string{s.Tenant, s.Namespace, name}, "\x1f"))
}

// Put seals and keeps a secret.
func (v *Vault) Put(ctx context.Context, s scope.Scope, name, value string) error {
	if v.aead == nil {
		return fault.Invalid("%s", errNoKey.Error())
	}
	st, err := v.st.For(ctx, s)
	if err != nil {
		return err
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	sealed := base64.StdEncoding.EncodeToString(v.aead.Seal(nonce, nonce, []byte(value), bound(s, name)))
	return put(ctx, st, secretsTable, name, store.Row{"sealed": sealed})
}

// Get opens a secret.
func (v *Vault) Get(ctx context.Context, s scope.Scope, name string) (string, error) {
	st, err := v.st.For(ctx, s)
	if err != nil {
		return "", err
	}
	r, err := st.Get(ctx, secretsTable, name)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", secrets.ErrNone
	}
	if v.aead == nil {
		return "", errNoKey
	}
	raw, err := base64.StdEncoding.DecodeString(store.Str(r, "sealed"))
	if err != nil || len(raw) < v.aead.NonceSize() {
		return "", errors.New("the secret cannot be read")
	}
	n := v.aead.NonceSize()
	plain, err := v.aead.Open(nil, raw[:n], raw[n:], bound(s, name))
	if err != nil {
		return "", errors.New("the secret was sealed with another key, enter it again")
	}
	return string(plain), nil
}

// Delete forgets a secret.
func (v *Vault) Delete(ctx context.Context, s scope.Scope, name string) error {
	st, err := v.st.For(ctx, s)
	if err != nil {
		return err
	}
	_, err = st.Delete(ctx, secretsTable, expr.Eq("id", name))
	return err
}

// put writes a row over the one with the same id.
func put(ctx context.Context, st *store.Store, t *store.Table, id string, r store.Row) error {
	n, err := st.Update(ctx, t, expr.Eq("id", id), "", r)
	if err != nil || n > 0 {
		return err
	}
	r["id"] = id
	_, err = st.Insert(ctx, t, r)
	return err
}
