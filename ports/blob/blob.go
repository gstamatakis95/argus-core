// Package blob is the port for document bytes. Jobs and rows name a key. The bytes live in a Store: a folder on a
// laptop, memory in a browser, S3 on the platform (registered by the platform module). Keys are always
// "<tenant>/<namespace>/<name>", so a tenant's prefix can carry its own limits and lifecycle rules.
package blob

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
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

// Register adds an opener for a URL scheme, the platform registers "s3".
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
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("bad blob name %q", name)
		}
	}
	return s.Tenant + "/" + s.Namespace + "/" + name, nil
}

// The local blob store: one file per key under a root folder, written through a temporary file and renamed, so a
// reader never sees half a blob. Content types sit in a sidecar file next to the bytes.

// typeSuffix marks the sidecar file that holds a blob's content type.
const typeSuffix = ".content-type"

// init registers the file store under the "file" scheme.
func init() {
	Register("file", func(_ context.Context, u *url.URL) (Store, error) {
		return NewFile(u.Path)
	})
}

// File is a Store on the local file system.
type File struct {
	root string
}

// NewFile opens a file store rooted at dir, creating it when missing.
func NewFile(dir string) (*File, error) {
	if dir == "" {
		return nil, errors.New("blob folder is empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, err
	}
	return &File{root: abs}, nil
}

// path maps a key to a file, refusing keys that escape the root.
func (f *File) path(key string) (string, error) {
	if key == "" || strings.HasSuffix(key, typeSuffix) {
		return "", fmt.Errorf("bad blob key %q", key)
	}
	p := filepath.Join(f.root, filepath.FromSlash(key))
	if !strings.HasPrefix(p, f.root+string(filepath.Separator)) {
		return "", fmt.Errorf("bad blob key %q", key)
	}
	return p, nil
}

// Put writes a blob atomically.
func (f *File) Put(_ context.Context, key string, r io.Reader, contentType string) (Info, error) {
	p, err := f.path(key)
	if err != nil {
		return Info{}, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return Info{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".put-*")
	if err != nil {
		return Info{}, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := io.Copy(tmp, r); err != nil {
		_ = tmp.Close()
		return Info{}, err
	}
	if err := tmp.Close(); err != nil {
		return Info{}, err
	}
	if err := os.WriteFile(p+typeSuffix, []byte(contentType), 0o600); err != nil {
		return Info{}, err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return Info{}, err
	}
	return f.stat(key, p)
}

// Get opens a blob for reading.
func (f *File) Get(_ context.Context, key string) (io.ReadCloser, Info, error) {
	p, err := f.path(key)
	if err != nil {
		return nil, Info{}, err
	}
	info, err := f.stat(key, p)
	if err != nil {
		return nil, Info{}, err
	}
	r, err := os.Open(p)
	if err != nil {
		return nil, Info{}, notFound(err)
	}
	return r, info, nil
}

// Stat describes a blob.
func (f *File) Stat(_ context.Context, key string) (Info, error) {
	p, err := f.path(key)
	if err != nil {
		return Info{}, err
	}
	return f.stat(key, p)
}

// stat reads a blob's size, time and content type.
func (f *File) stat(key, p string) (Info, error) {
	st, err := os.Stat(p)
	if err != nil {
		return Info{}, notFound(err)
	}
	ct, _ := os.ReadFile(p + typeSuffix)
	return Info{Key: key, Size: st.Size(), ContentType: string(ct), Modified: st.ModTime().UTC()}, nil
}

// Delete removes a blob, deleting a missing blob is not an error.
func (f *File) Delete(_ context.Context, key string) error {
	p, err := f.path(key)
	if err != nil {
		return err
	}
	_ = os.Remove(p + typeSuffix)
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// List returns the blobs whose keys start with prefix, sorted by key.
func (f *File) List(_ context.Context, prefix string) ([]Info, error) {
	var out []Info
	err := filepath.WalkDir(f.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, typeSuffix) || strings.HasPrefix(d.Name(), ".put-") {
			return err
		}
		key := filepath.ToSlash(strings.TrimPrefix(p, f.root+string(filepath.Separator)))
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := f.stat(key, p)
		if err == nil {
			out = append(out, info)
		}
		return err
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, err
}

// notFound turns a missing file into ErrNotFound.
func notFound(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// The blob store in memory, for a process without a disk (argus in a browser) and for tests.

// init registers the memory store under the "memory" scheme.
func init() {
	Register("memory", func(context.Context, *url.URL) (Store, error) {
		return NewMemory(), nil
	})
}

// Memory is a Store that lives as long as the process.
type Memory struct {
	mu    sync.RWMutex
	blobs map[string]held
}

// held is one blob with its description.
type held struct {
	info Info
	data []byte
}

// NewMemory makes an empty store.
func NewMemory() *Memory {
	return &Memory{blobs: map[string]held{}}
}

// Put keeps a copy of a blob.
func (m *Memory) Put(_ context.Context, key string, r io.Reader, contentType string) (Info, error) {
	if key == "" || strings.HasPrefix(key, "../") || strings.Contains(key, "/../") {
		return Info{}, fmt.Errorf("bad blob key %q", key)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return Info{}, err
	}
	info := Info{Key: key, Size: int64(len(data)), ContentType: contentType, Modified: time.Now().UTC()}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blobs[key] = held{info: info, data: data}
	return info, nil
}

// Get opens a blob for reading.
func (m *Memory) Get(_ context.Context, key string) (io.ReadCloser, Info, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.blobs[key]
	if !ok {
		return nil, Info{}, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b.data)), b.info, nil
}

// Stat describes a blob.
func (m *Memory) Stat(_ context.Context, key string) (Info, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.blobs[key]
	if !ok {
		return Info{}, ErrNotFound
	}
	return b.info, nil
}

// Delete removes a blob, deleting a missing blob is not an error.
func (m *Memory) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.blobs, key)
	return nil
}

// List returns the blobs whose keys start with prefix, sorted by key.
func (m *Memory) List(_ context.Context, prefix string) ([]Info, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Info
	for k, b := range m.blobs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, b.info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
