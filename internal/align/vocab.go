// Package align aligns the learned ontology to standard vocabularies (the port of ontosvc/align): the shipped
// vocabularies, the offline matcher, the alignments table with people's decisions, the mapping exports the
// registry plugs in, and AlignService.
//
// A vocabulary is a flat list of terms (classes and properties) read from a compact gzip JSON file. schema.org
// and FIBO ship embedded in the binary (data/NOTICE.md gives their sources and licences); any other vocabulary
// in the same format can be put in <ARGUS_STATE_DIR>/vocab, so matching needs no network.
package align

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/gstamatakis95/argus-core/internal/kit/config"
)

//go:embed data/*.json.gz
var shipped embed.FS

// Term is one class or property of a standard vocabulary.
type Term struct {
	ID      string
	IRI     string
	Vocab   string
	Kind    string
	Label   string
	Comment string
	Parents []string
	Domains []string
	Ranges  []string
	Alt     []string
}

// TermBrief is the short form of a term the API returns.
type TermBrief struct {
	ID      string `json:"id"`
	IRI     string `json:"iri"`
	Vocab   string `json:"vocab"`
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	Comment string `json:"comment"`
}

// Brief returns the short form of a term.
func (t *Term) Brief() TermBrief {
	return TermBrief{ID: t.ID, IRI: t.IRI, Vocab: t.Vocab, Kind: t.Kind, Label: t.Label, Comment: t.Comment}
}

// Vocabulary is one standard vocabulary: its metadata and its terms in file order.
type Vocabulary struct {
	ID       string
	Name     string
	Version  string
	License  string
	Homepage string
	About    string
	Prefixes map[string]string
	Terms    map[string]*Term
	Order    []string
}

// VocabMeta is what the API says about a vocabulary.
type VocabMeta struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	License    string `json:"license"`
	Homepage   string `json:"homepage"`
	About      string `json:"about"`
	Classes    int    `json:"classes"`
	Properties int    `json:"properties"`
}

// NewVocabulary makes an empty vocabulary.
func NewVocabulary(id, name, version, license, homepage, about string, prefixes map[string]string) *Vocabulary {
	if prefixes == nil {
		prefixes = map[string]string{}
	}
	return &Vocabulary{ID: id, Name: name, Version: version, License: license, Homepage: homepage, About: about,
		Prefixes: prefixes, Terms: map[string]*Term{}}
}

// Add stores a term, keeping its position when the id is already there.
func (v *Vocabulary) Add(t *Term) {
	if _, ok := v.Terms[t.ID]; !ok {
		v.Order = append(v.Order, t.ID)
	}
	v.Terms[t.ID] = t
}

// List returns the terms in file order.
func (v *Vocabulary) List() []*Term {
	out := make([]*Term, len(v.Order))
	for i, id := range v.Order {
		out[i] = v.Terms[id]
	}
	return out
}

// Meta returns the metadata and the term counts.
func (v *Vocabulary) Meta() VocabMeta {
	n := 0
	for _, t := range v.Terms {
		if t.Kind == "class" {
			n++
		}
	}
	return VocabMeta{ID: v.ID, Name: v.Name, Version: v.Version, License: v.License, Homepage: v.Homepage,
		About: v.About, Classes: n, Properties: len(v.Terms) - n}
}

// Ancestors returns the ancestors of a term, nearest first, breadth first, following every parent.
func (v *Vocabulary) Ancestors(tid string, limit int) []string {
	out := []string{}
	queue := []string{tid}
	seen := map[string]bool{tid: true}
	for len(queue) > 0 && len(out) < limit {
		t := v.Terms[queue[0]]
		queue = queue[1:]
		if t == nil {
			continue
		}
		for _, p := range t.Parents {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
				queue = append(queue, p)
			}
		}
	}
	return out
}

// Path is one chain from the root down to the term, following first parents (what a breadcrumb shows).
func (v *Vocabulary) Path(tid string) []string {
	var out []string
	seen := map[string]bool{}
	for cur := tid; cur != "" && !seen[cur]; {
		seen[cur] = true
		out = append(out, cur)
		t := v.Terms[cur]
		cur = ""
		if t != nil && len(t.Parents) > 0 {
			cur = t.Parents[0]
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Registry is every vocabulary known: the general one (schema) first, then by id.
type Registry struct {
	Order []string
	ByID  map[string]*Vocabulary
}

// NewRegistry orders vocabularies as the Python registry does: schema first, then by id; a later one with the
// same id replaces an earlier one.
func NewRegistry(vs ...*Vocabulary) *Registry {
	sorted := append([]*Vocabulary(nil), vs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i].ID != "schema", sorted[j].ID != "schema"
		if a != b {
			return !a
		}
		return sorted[i].ID < sorted[j].ID
	})
	r := &Registry{ByID: map[string]*Vocabulary{}}
	for _, v := range sorted {
		if _, ok := r.ByID[v.ID]; !ok {
			r.Order = append(r.Order, v.ID)
		}
		r.ByID[v.ID] = v
	}
	return r
}

// List returns the vocabularies in order.
func (r *Registry) List() []*Vocabulary {
	out := make([]*Vocabulary, len(r.Order))
	for i, id := range r.Order {
		out[i] = r.ByID[id]
	}
	return out
}

// Find returns a term of any vocabulary by id, nil when none has it.
func (r *Registry) Find(id string) *Term {
	for _, vid := range r.Order {
		if t, ok := r.ByID[vid].Terms[id]; ok {
			return t
		}
	}
	return nil
}

// fileTerm is one term as the gzip JSON format writes it.
type fileTerm struct {
	ID  string   `json:"id"`
	IRI string   `json:"iri"`
	K   string   `json:"k"`
	L   string   `json:"l"`
	D   string   `json:"d,omitempty"`
	Sup []string `json:"sup,omitempty"`
	Dom []string `json:"dom,omitempty"`
	Rng []string `json:"rng,omitempty"`
	Alt []string `json:"alt,omitempty"`
}

// fileVocab is a vocabulary as the gzip JSON format writes it.
type fileVocab struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Version  string            `json:"version"`
	License  string            `json:"license"`
	Homepage string            `json:"homepage"`
	About    string            `json:"about"`
	Prefixes map[string]string `json:"prefixes"`
	Terms    []fileTerm        `json:"terms"`
}

// Read reads a vocabulary from gzip JSON.
func Read(r io.Reader) (*Vocabulary, error) {
	z, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer func() { _ = z.Close() }()
	var d fileVocab
	if err := json.NewDecoder(z).Decode(&d); err != nil {
		return nil, err
	}
	v := NewVocabulary(d.ID, d.Name, d.Version, d.License, d.Homepage, d.About, d.Prefixes)
	for _, r := range d.Terms {
		kind := "property"
		if r.K == "c" {
			kind = "class"
		}
		v.Add(&Term{ID: r.ID, IRI: r.IRI, Vocab: v.ID, Kind: kind, Label: r.L, Comment: r.D, Parents: r.Sup,
			Domains: r.Dom, Ranges: r.Rng, Alt: r.Alt})
	}
	return v, nil
}

// LoadFile reads a vocabulary file.
func LoadFile(path string) (*Vocabulary, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return Read(f)
}

// Dump writes a vocabulary in the gzip JSON format, terms sorted by id.
func Dump(v *Vocabulary, path string) error {
	d := fileVocab{ID: v.ID, Name: v.Name, Version: v.Version, License: v.License, Homepage: v.Homepage,
		About: v.About, Prefixes: v.Prefixes, Terms: []fileTerm{}}
	ids := append([]string(nil), v.Order...)
	sort.Strings(ids)
	for _, id := range ids {
		t := v.Terms[id]
		d.Terms = append(d.Terms, fileTerm{ID: t.ID, IRI: t.IRI, K: t.Kind[:1], L: t.Label, D: t.Comment,
			Sup: t.Parents, Dom: t.Domains, Rng: t.Ranges, Alt: t.Alt})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	if _, err := z.Write(bytes.TrimRight(buf.Bytes(), "\n")); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, out.Bytes(), 0o600)
}

var (
	shippedOnce sync.Once
	shippedVs   []*Vocabulary
	errShipped  error
	regMu       sync.Mutex
	regStamp    string
	regCache    *Registry
)

// Shipped returns the vocabularies embedded in the binary (schema.org and FIBO).
func Shipped() ([]*Vocabulary, error) {
	shippedOnce.Do(func() {
		names, err := shipped.ReadDir("data")
		if err != nil {
			errShipped = err
			return
		}
		for _, n := range names {
			f, err := shipped.Open("data/" + n.Name())
			if err != nil {
				errShipped = err
				return
			}
			v, err := Read(f)
			_ = f.Close()
			if err != nil {
				errShipped = fmt.Errorf("%s: %w", n.Name(), err)
				return
			}
			shippedVs = append(shippedVs, v)
		}
	})
	return shippedVs, errShipped
}

// UserDir is where an operator puts more vocabularies: <ARGUS_STATE_DIR>/vocab.
func UserDir() string {
	return filepath.Join(config.Get("STATE_DIR", ".ontosvc"), "vocab")
}

// Vocabularies returns every vocabulary: the shipped ones and the operator's, reloaded when a file changes.
func Vocabularies() (*Registry, error) {
	vs, err := Shipped()
	if err != nil {
		return nil, err
	}
	files, _ := filepath.Glob(filepath.Join(UserDir(), "*.json.gz"))
	sort.Strings(files)
	var stamp strings.Builder
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			fmt.Fprintf(&stamp, "%s@%d;", f, st.ModTime().UnixNano())
		}
	}
	regMu.Lock()
	defer regMu.Unlock()
	if regCache != nil && regStamp == stamp.String() {
		return regCache, nil
	}
	all := append([]*Vocabulary(nil), vs...)
	for _, f := range files {
		v, err := LoadFile(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		all = append(all, v)
	}
	regCache, regStamp = NewRegistry(all...), stamp.String()
	return regCache, nil
}

var (
	tagRe    = regexp.MustCompile(`<[^>]+>`)
	mdLinkRe = regexp.MustCompile(`\[\[([^\]]+)\]\]|\[([^\]]+)\]\([^)]+\)`)
)

// Clean turns a definition into plain text: no tags or markdown links, one space between words, cut at about
// limit characters at a sentence end.
func Clean(text string, limit int) string {
	text = tagRe.ReplaceAllString(text, " ")
	text = mdLinkRe.ReplaceAllStringFunc(text, func(m string) string {
		g := mdLinkRe.FindStringSubmatch(m)
		if g[1] != "" {
			return g[1]
		}
		return g[2]
	})
	text = strings.ReplaceAll(text, `\n`, " ")
	text = strings.Join(strings.FieldsFunc(text, pySpace), " ")
	r := []rune(text)
	if len(r) <= limit {
		return text
	}
	cut := string(r[:limit])
	cr := []rune(cut)
	if i := runeLastIndex(cr, ". "); float64(i) > float64(limit)*0.5 {
		return string(cr[:i+1])
	}
	if i := strings.LastIndex(cut, " "); i >= 0 {
		cut = cut[:i]
	}
	return cut + "…"
}

// pySpace is Python's notion of whitespace for str.split and \s.
func pySpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// runeLastIndex is str.rfind counted in runes, -1 when absent.
func runeLastIndex(rs []rune, sub string) int {
	i := strings.LastIndex(string(rs), sub)
	if i < 0 {
		return -1
	}
	return len([]rune(string(rs)[:i]))
}
