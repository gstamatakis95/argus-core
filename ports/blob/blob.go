// Package blob is the port for document bytes. Jobs and rows name a key; the bytes live in a Store: a folder on a
// laptop, S3 on the platform (registered by the platform module). Keys are always "<tenant>/<namespace>/<name>",
// so a tenant's prefix can carry its own limits and lifecycle rules.
package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// ErrNotFound is returned for a key that holds nothing.
var ErrNotFound = errors.New("blob not found")

// Info describes a stored blob.
type Info struct {
	Key         string
	Size        int64
	ContentType string
	Modified    time.Time
}

// Store keeps bytes by key.
type Store interface {
	Put(ctx context.Context, key string, r io.Reader, contentType string) (Info, error)
	Get(ctx context.Context, key string) (io.ReadCloser, Info, error)
	Stat(ctx context.Context, key string) (Info, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]Info, error)
}

// Presigner is offered by stores that let a client upload or download directly, such as S3.
type Presigner interface {
	PresignPut(ctx context.Context, key, contentType string, maxBytes int64, ttl time.Duration) (string, error)
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
}

// Opener builds a store from a URL whose scheme it was registered under.
type Opener func(ctx context.Context, u *url.URL) (Store, error)

var (
	mu      sync.RWMutex
	openers = map[string]Opener{}
)

// Register adds an opener for a URL scheme; the platform registers "s3".
func Register(scheme string, o Opener) {
	mu.Lock()
	defer mu.Unlock()
	openers[scheme] = o
}

// Open builds the store a URL names: file:///path (or a bare path) locally, s3://bucket/prefix on the platform.
func Open(ctx context.Context, raw string) (Store, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "" {
		u = &url.URL{Scheme: "file", Path: raw}
	}
	mu.RLock()
	o, ok := openers[u.Scheme]
	mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("no blob store for scheme %q", u.Scheme)
	}
	return o(ctx, u)
}

// Key builds the key of a named blob in a scope, refusing names that would leave the scope's prefix.
func Key(s scope.Scope, name string) (string, error) {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
		return "", fmt.Errorf("bad blob name %q", name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("bad blob name %q", name)
		}
	}
	return s.Tenant + "/" + s.Namespace + "/" + name, nil
}

// InScope reports whether a key belongs to the scope.
func InScope(s scope.Scope, key string) bool {
	return strings.HasPrefix(key, s.Tenant+"/"+s.Namespace+"/")
}
