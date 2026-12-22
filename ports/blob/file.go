// The local blob store: one file per key under a root folder, written through a temporary file and renamed, so a
// reader never sees half a blob. Content types sit in a sidecar file next to the bytes.

package blob

import (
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
)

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
