// Package public holds the public benchmarks (DialogRE, Re-DocRED, Text2KGBench, SGD and LLMs4OL), their loaders, the
// closed-schema runner that pushes benchmark documents through the real population loop, and each benchmark's scoring.
// Data is downloaded into a cache on first use and never committed.
package public

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
)

// M is a JSON object.
type M = map[string]any

// CacheDir is where downloaded benchmark files are kept.
var CacheDir = cacheDir()

// cacheDir is argus-bench in the user's cache folder.
func cacheDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "argus-bench")
}

// Download fetches a URL. A variable so that nothing in the tests can reach the network.
var Download = func(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "argus-bench")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// Fetch reads one benchmark file from the cache, downloading it there once.
func Fetch(ctx context.Context, name, url string, gunzip bool) ([]byte, error) {
	path := filepath.Join(CacheDir, filepath.FromSlash(name))
	if b, err := os.ReadFile(filepath.Clean(path)); err == nil {
		return b, nil
	}
	data, err := Download(ctx, url)
	if err != nil {
		return nil, err
	}
	if gunzip {
		if data, err = gunzipBytes(data); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	return data, os.WriteFile(path, data, 0o600)
}

// gunzipBytes decompresses gzip data.
func gunzipBytes(data []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()
	return io.ReadAll(zr)
}

// fetchJSON reads one cached benchmark file as JSON.
func fetchJSON(ctx context.Context, name, url string, v any) error {
	b, err := Fetch(ctx, name, url, false)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// StableSample is a reproducible subsample that does not depend on file order: items sorted by a salted hash of
// their key, the first n kept (all when n is negative).
func StableSample[T any](items []T, n, seed int, key func(T) string) []T {
	type ranked struct {
		h string
		x T
	}
	rs := make([]ranked, len(items))
	for i, x := range items {
		h := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", seed, key(x))))
		rs[i] = ranked{hex.EncodeToString(h[:]), x}
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].h < rs[j].h })
	if n >= 0 && n < len(rs) {
		rs = rs[:n]
	}
	out := make([]T, len(rs))
	for i, r := range rs {
		out[i] = r.x
	}
	return out
}

// Schema is a benchmark's relation inventory, expressed as an ontology the service can be seeded with. Solved are texts
// with their facts from the training data, which a reader may show to its model.
type Schema struct {
	Classes   []Class
	Relations []Relation
	Root      string
	Solved    []extraction.Solved
}

// Class is one class of a benchmark schema.
type Class struct {
	ID, Label, Definition, Parent string
	Aliases                       []string
}

// Relation is one relation of a benchmark schema.
type Relation struct {
	ID, Label, Definition, Domain, Range, InverseOf string
	Aliases                                         []string
	Literal, Symmetric                              bool
}

// Doc is one benchmark document: a transcript or a page.
type Doc struct {
	ID         string              `json:"id"`
	Kind       string              `json:"kind"`
	Turns      []map[string]string `json:"turns"`
	Text       string              `json:"text"`
	Title      string              `json:"title"`
	Focus      []string            `json:"focus"`
	FocusPairs [][2]string         `json:"focus_pairs"`
}

// Pred is one fact the pipeline read, in the benchmark's terms.
type Pred struct {
	S          []string `json:"s"`
	P          string   `json:"p"`
	O          []string `json:"o"`
	Status     string   `json:"status"`
	Confidence float64  `json:"confidence"`
	State      string   `json:"state"`
	Quote      string   `json:"quote"`
	Context    string   `json:"context"`
}

// Preds are the facts read from each document.
type Preds = map[string][]Pred

// orderedStrings reads a JSON object of strings in its file order.
func orderedStrings(b []byte) ([][2]string, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var out [][2]string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v string
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		ks, _ := k.(string)
		out = append(out, [2]string{ks, v})
	}
	return out, nil
}

// jsonText is a value as JSON text.
func jsonText(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}
