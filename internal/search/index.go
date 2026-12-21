// The index port and core's in-process index (the port of search.core.LocalIndex). An index stores projected
// documents per scope and kind and ranks them by BM25 over their text and by cosine over their vectors. The
// platform plugs OpenSearch in behind the same interface; core keeps everything in memory.

package search

import (
	"context"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Query is one ranking request against one kind.
type Query struct {
	Kind    string
	Text    string
	Vec     []float32
	Size    int
	Filters map[string]any
	When    When
	IDs     map[string]bool
	Near    map[string]bool
	Methods []string
}

// Ranked is what an index returns: the ids per method in rank order, their scores, and the documents named.
type Ranked struct {
	Lists  map[string][]string
	Scores map[string]map[string]float64
	Docs   map[string]Doc
	Order  []string
}

// Index stores and ranks documents.
type Index interface {
	Name() string
	Put(ctx context.Context, s scope.Scope, kind string, docs []Doc) error
	Remove(ctx context.Context, s scope.Scope, kind string, ids []string) error
	Drop(ctx context.Context, s scope.Scope, kind string) error
	Rank(ctx context.Context, s scope.Scope, q Query) (Ranked, error)
	Counts(ctx context.Context, s scope.Scope) (map[string]int, error)
}

// kindIndex is the documents of one kind with their tokens and document frequencies.
type kindIndex struct {
	docs map[string]Doc
	toks map[string][]string
	tf   map[string]map[string]int
	df   map[string]int
	sum  int
}

// newKindIndex makes an empty kind index.
func newKindIndex() *kindIndex {
	return &kindIndex{docs: map[string]Doc{}, toks: map[string][]string{}, tf: map[string]map[string]int{},
		df: map[string]int{}}
}

// put adds or replaces one document.
func (k *kindIndex) put(kind string, d Doc) {
	id := d.Str("id")
	k.remove(id)
	toks := wordRe.FindAllString(strings.ToLower(textOf(kind, d)), -1)
	tf := map[string]int{}
	for _, t := range toks {
		tf[t]++
	}
	for t := range tf {
		k.df[t]++
	}
	k.docs[id], k.toks[id], k.tf[id] = d, toks, tf
	k.sum += len(toks)
}

// remove drops one document.
func (k *kindIndex) remove(id string) {
	if _, ok := k.docs[id]; !ok {
		return
	}
	for t := range k.tf[id] {
		if k.df[t]--; k.df[t] == 0 {
			delete(k.df, t)
		}
	}
	k.sum -= len(k.toks[id])
	delete(k.docs, id)
	delete(k.toks, id)
	delete(k.tf, id)
}

// textOf is the text a document is matched on.
func textOf(kind string, d Doc) string {
	var parts []string
	switch kind {
	case "entities":
		parts = append(append([]string{d.Str("name")}, d.Strings("aliases")...), d.Str("summary"))
	case "facts":
		parts = append([]string{d.Str("text")}, d.Strings("quotes")...)
	case "chunks":
		parts = []string{d.Str("text"), d.Str("title")}
	case "schema":
		parts = append(append([]string{d.Str("label")}, d.Strings("aliases")...), d.Str("definition"))
	case "documents":
		parts = []string{d.Str("title"), d.Str("body")}
	}
	return joinNonEmpty(parts, " ")
}

// Local is the in-process index.
type Local struct {
	mu     sync.RWMutex
	scopes map[scope.Scope]map[string]*kindIndex
}

// NewLocal makes an empty in-process index.
func NewLocal() *Local {
	return &Local{scopes: map[scope.Scope]map[string]*kindIndex{}}
}

// Name is in-process.
func (l *Local) Name() string {
	return "in-process"
}

// kind returns the index of one kind in a scope, creating it.
func (l *Local) kind(s scope.Scope, kind string) *kindIndex {
	m := l.scopes[s]
	if m == nil {
		m = map[string]*kindIndex{}
		l.scopes[s] = m
	}
	if m[kind] == nil {
		m[kind] = newKindIndex()
	}
	return m[kind]
}

// Put writes documents.
func (l *Local) Put(_ context.Context, s scope.Scope, kind string, docs []Doc) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := l.kind(s, kind)
	for _, d := range docs {
		k.put(kind, d)
	}
	return nil
}

// Remove drops documents.
func (l *Local) Remove(_ context.Context, s scope.Scope, kind string, ids []string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := l.kind(s, kind)
	for _, id := range ids {
		k.remove(id)
	}
	return nil
}

// Drop removes every document of a kind.
func (l *Local) Drop(_ context.Context, s scope.Scope, kind string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kind(s, kind)
	l.scopes[s][kind] = newKindIndex()
	return nil
}

// Counts is the number of documents per kind.
func (l *Local) Counts(_ context.Context, s scope.Scope) (map[string]int, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := map[string]int{}
	for _, kind := range Kinds {
		out[kind] = 0
		if k := l.scopes[s][kind]; k != nil {
			out[kind] = len(k.docs)
		}
	}
	return out, nil
}

// passes tells whether a document may be a candidate: live, matching the filters, inside the time asked for and
// inside the subgraph when one is given.
func passes(kind string, d Doc, q Query) bool {
	switch {
	case kind == "entities" && d.Str("status") != "active",
		kind == "facts" && !d.Bool("live"),
		kind == "schema" && !d.Bool("active"),
		(kind == "chunks" || kind == "documents") && d.Str("status") == "superseded":
		return false
	}
	if q.IDs != nil && !q.IDs[d.Str("id")] {
		return false
	}
	if q.Near != nil && !near(kind, d, q.Near) {
		return false
	}
	for k, v := range q.Filters {
		if !matches(d[k], v) {
			return false
		}
	}
	return !q.When.Any() || q.When.Holds(d)
}

// near tells whether a document is inside the subgraph: an entity reached, or a fact with an end reached.
func near(kind string, d Doc, nodes map[string]bool) bool {
	if kind == "entities" {
		return nodes[d.Str("id")]
	}
	for _, e := range d.Strings("ends") {
		if nodes[e] {
			return true
		}
	}
	return false
}

// matches is an exact-match filter: a list field matches when it shares a value with the wanted ones.
func matches(have, want any) bool {
	ws := asStrings(want)
	if hs, ok := have.([]string); ok {
		for _, h := range hs {
			for _, w := range ws {
				if h == w {
					return true
				}
			}
		}
		return false
	}
	h := PyStr(have)
	for _, w := range ws {
		if have != nil && h == w {
			return true
		}
	}
	return false
}

// asStrings reads a filter value as a list of strings.
func asStrings(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case string:
		return []string{x}
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = PyStr(e)
		}
		return out
	}
	return []string{PyStr(v)}
}

// Rank ranks one kind's candidates by BM25 (lexical) and cosine (vector).
func (l *Local) Rank(_ context.Context, s scope.Scope, q Query) (Ranked, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	k := l.scopes[s][q.Kind]
	out := Ranked{Lists: map[string][]string{}, Scores: map[string]map[string]float64{}, Docs: map[string]Doc{}}
	if k == nil {
		k = newKindIndex()
	}
	var cand []string
	for id, d := range k.docs {
		if passes(q.Kind, d, q) {
			cand = append(cand, id)
			out.Docs[id] = d
		}
	}
	sort.Strings(cand)
	if wants(q.Methods, "bm25") {
		ids, sc := k.bm25(cand, q.Text, q.Size)
		out.Lists["lexical"], out.Scores["lexical"] = ids, sc
		out.Order = append(out.Order, "lexical")
	}
	if q.Vec != nil && hasVector(q.Kind) && wants(q.Methods, "vector") {
		ids, sc := k.cosine(cand, q.Vec, q.Size)
		out.Lists["vector"], out.Scores["vector"] = ids, sc
		out.Order = append(out.Order, "vector")
	}
	return out, nil
}

// wants tells whether a method is asked for (every method when none is named).
func wants(methods []string, m string) bool {
	if len(methods) == 0 {
		return true
	}
	for _, x := range methods {
		if x == m {
			return true
		}
	}
	return false
}

// bm25 scores candidates as the Python index does: BM25 with a half-weight prefix match, and a boost for query
// words that start a word of the name.
func (k *kindIndex) bm25(cand []string, text string, size int) ([]string, map[string]float64) {
	qt := wordRe.FindAllString(strings.ToLower(text), -1)
	n := max(1, len(k.docs))
	avg := float64(k.sum) / float64(n)
	if avg == 0 {
		avg = 1
	}
	scores := map[string]float64{}
	for _, id := range cand {
		s := k.bm25One(id, qt, float64(n), avg)
		if s > 0 {
			d := k.docs[id]
			head := wordRe.FindAllString(strings.ToLower(headOf(d)), -1)
			hits := 0
			for _, t := range qt {
				if anyPrefix(head, t) {
					hits++
				}
			}
			scores[id] = s * (1 + 2*float64(hits)/float64(len(qt)))
		}
	}
	return topN(scores, size, 0, false), scores
}

// bm25One is the BM25 sum of one document.
func (k *kindIndex) bm25One(id string, qt []string, n, avg float64) float64 {
	tf, dl := k.tf[id], float64(len(k.toks[id]))
	s := 0.0
	for _, t := range qt {
		f := float64(tf[t])
		if f == 0 && anyPrefixKey(tf, t) {
			f = 0.5
		}
		if f > 0 {
			df := float64(k.df[t])
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			s += idf * f * 2.2 / (f + 1.2*(0.25+0.75*dl/avg))
		}
	}
	return s
}

// headOf is the name, label or title of a document.
func headOf(d Doc) string {
	for _, k := range []string{"name", "label", "title"} {
		if s := d.Str(k); s != "" {
			return s
		}
	}
	return ""
}

// anyPrefix tells whether any word starts with p.
func anyPrefix(words []string, p string) bool {
	for _, w := range words {
		if strings.HasPrefix(w, p) {
			return true
		}
	}
	return false
}

// anyPrefixKey tells whether any term of a frequency table starts with p.
func anyPrefixKey(tf map[string]int, p string) bool {
	for w := range tf {
		if strings.HasPrefix(w, p) {
			return true
		}
	}
	return false
}

// cosine ranks candidates with vectors by similarity, keeping those above 0.15.
func (k *kindIndex) cosine(cand []string, qv []float32, size int) ([]string, map[string]float64) {
	sims := map[string]float64{}
	for _, id := range cand {
		if v := k.docs[id].Vector(); len(v) > 0 {
			sims[id] = dot(qv, v)
		}
	}
	return topN(sims, size, 0.15, true), sims
}

// topN is the ids with the highest scores, ties by id; with floor, only those above it (after the cut).
func topN(scores map[string]float64, size int, floor float64, useFloor bool) []string {
	ids := make([]string, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if scores[ids[i]] != scores[ids[j]] {
			return scores[ids[i]] > scores[ids[j]]
		}
		return ids[i] < ids[j]
	})
	if size > 0 && len(ids) > size {
		ids = ids[:size]
	}
	if !useFloor {
		return ids
	}
	out := ids[:0]
	for _, id := range ids {
		if scores[id] > floor {
			out = append(out, id)
		}
	}
	return out
}
