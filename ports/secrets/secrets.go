// Package secrets is the port for credentials that people give to a namespace, such as the token of a chat workspace.
// They are written once and read only right before they are used, never shown again and never part of a log or a run.
package secrets

import (
	"context"
	"errors"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/ports/scope"
)

// ErrNone is returned for a secret that does not exist.
var ErrNone = errors.New("no such secret")

// Store keeps secrets by scope and name. Every method is safe for concurrent use.
type Store interface {
	Put(ctx context.Context, s scope.Scope, name, value string) error
	Get(ctx context.Context, s scope.Scope, name string) (string, error)
	// Delete forgets a secret. One that does not exist is no error.
	Delete(ctx context.Context, s scope.Scope, name string) error
}

// Usable says why nothing can be kept in a store, and nil when something can. A store that may be there without being
// ready, such as one that waits for its key, says so in a method Usable.
func Usable(s Store) error {
	if s == nil {
		return errors.New("there is no place for secrets here")
	}
	if u, ok := s.(interface{ Usable() error }); ok {
		return u.Usable()
	}
	return nil
}

// key names one secret.
type key struct {
	scope scope.Scope
	name  string
}

// Memory keeps secrets in the process. The zero value is ready to use.
type Memory struct {
	mu   sync.Mutex
	held map[key]string
}

var _ Store = (*Memory)(nil)

// Put keeps a secret.
func (m *Memory) Put(_ context.Context, s scope.Scope, name, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held == nil {
		m.held = map[key]string{}
	}
	m.held[key{s, name}] = value
	return nil
}

// Get reads a secret.
func (m *Memory) Get(_ context.Context, s scope.Scope, name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.held[key{s, name}]
	if !ok {
		return "", ErrNone
	}
	return v, nil
}

// Delete forgets a secret.
func (m *Memory) Delete(_ context.Context, s scope.Scope, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.held, key{s, name})
	return nil
}
