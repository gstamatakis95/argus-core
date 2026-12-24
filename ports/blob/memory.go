// The blob store in memory, for a process without a disk (argus in a browser) and for tests.

package blob

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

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
