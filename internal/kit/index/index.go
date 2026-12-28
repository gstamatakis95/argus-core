// Package index is core's in-process index behind the index port (ports/search), with what both layers need to fill
// one: an embedder that needs no model and the times of a projected document. It stores projected documents per scope
// and kind in memory and ranks them by BM25 over their text and by cosine over their vectors. The platform plugs
// OpenSearch in behind the same interface.
package index

import (
	"context"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// Doc is one projected document (ports/search).
type Doc = port.Doc

// kindIndex is the documents of one kind with their tokens and document frequencies.
type kindIndex struct {
	docs map[string]Doc
	toks map[string][]string
	tf   map[string]map[string]int
	df   map[string]int
	sum  int
}

// RRFK is the constant of reciprocal rank fusion.
const RRFK = 60

// newKindIndex makes an empty kind index.
func newKindIndex() *kindIndex {
	return &kindIndex{docs: map[string]Doc{}, toks: map[string][]string{}, tf: map[string]map[string]int{},
		df: map[string]int{}}
}

// put adds or replaces one document.
func (k *kindIndex) put(kind string, d Doc) {
	id := d.Str("id")
	k.remove(id)
	toks := textutil.Words(textOf(kind, d))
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
	return Join(parts, " ")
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

// Replace makes a kind hold exactly docs. Readers see the old documents or the new ones, never a mix.
func (l *Local) Replace(_ context.Context, s scope.Scope, kind string, docs []Doc) error {
	k := newKindIndex()
	for _, d := range docs {
		k.put(kind, d)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kind(s, kind)
	l.scopes[s][kind] = k
	return nil
}

// Counts is the number of documents per kind.
func (l *Local) Counts(_ context.Context, s scope.Scope) (map[string]int, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := map[string]int{}
	for _, kind := range port.Kinds {
		out[kind] = 0
		if k := l.scopes[s][kind]; k != nil {
			out[kind] = len(k.docs)
		}
	}
	return out, nil
}

// passes tells whether a document may be a candidate: live, matching the filters, inside the time asked for and
// inside the subgraph when one is given.
func passes(kind string, d Doc, q port.Query) bool {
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
			if slices.Contains(ws, h) {
				return true
			}
		}
		return false
	}
	h := Text(have)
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
			out[i] = Text(e)
		}
		return out
	}
	return []string{Text(v)}
}

// Rank ranks one kind's candidates by BM25 (lexical) and cosine (vector).
func (l *Local) Rank(_ context.Context, s scope.Scope, q port.Query) (port.Ranked, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	k := l.scopes[s][q.Kind]
	out := port.Ranked{Lists: map[string][]string{}, Scores: map[string]map[string]float64{}, Docs: map[string]Doc{}}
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
	if q.Wants("bm25") {
		ids, sc := k.bm25(cand, q.Text, q.Size)
		out.Lists["lexical"], out.Scores["lexical"] = ids, sc
		out.Order = append(out.Order, "lexical")
	}
	if q.Vec != nil && port.HasVector(q.Kind) && q.Wants("vector") {
		ids, sc := k.cosine(cand, q.Vec, q.Size)
		out.Lists["vector"], out.Scores["vector"] = ids, sc
		out.Order = append(out.Order, "vector")
	}
	return out, nil
}

// bm25 scores candidates by BM25 with a half-weight prefix match, and a boost for query words that start a word of the
// name.
func (k *kindIndex) bm25(cand []string, query string, size int) ([]string, map[string]float64) {
	qt := textutil.Words(query)
	n := max(1, len(k.docs))
	avg := float64(k.sum) / float64(n)
	if avg == 0 {
		avg = 1
	}
	scores, longer := map[string]float64{}, k.longer(qt)
	for _, id := range cand {
		s := k.bm25One(id, qt, longer, float64(n), avg)
		if s > 0 {
			d := k.docs[id]
			head := textutil.Words(Head(d))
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

// longer gives, for each term, the words of the index that start with it and are longer.
func (k *kindIndex) longer(qt []string) [][]string {
	out := make([][]string, len(qt))
	for w := range k.df {
		for i, t := range qt {
			if len(w) > len(t) && strings.HasPrefix(w, t) {
				out[i] = append(out[i], w)
			}
		}
	}
	return out
}

// bm25One is the BM25 sum of one document. A term that is only the start of a word counts half.
func (k *kindIndex) bm25One(id string, qt []string, longer [][]string, n, avg float64) float64 {
	tf, dl := k.tf[id], float64(len(k.toks[id]))
	s := 0.0
	for i, t := range qt {
		f := float64(tf[t])
		if f == 0 && hasAny(tf, longer[i], t) {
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

// Head is the name, label or title of a document.
func Head(d Doc) string {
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

// hasAny tells whether a frequency table has one of the words that start with p. It goes through the shorter of both.
func hasAny(tf map[string]int, words []string, p string) bool {
	if len(words) > len(tf) {
		for w := range tf {
			if strings.HasPrefix(w, p) {
				return true
			}
		}
		return false
	}
	for _, w := range words {
		if tf[w] > 0 {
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
			sims[id] = Dot(qv, v)
		}
	}
	return topN(sims, size, 0.15, true), sims
}

// topN is the ids with the highest scores, ties by id, with floor, only those above it (after the cut).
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

// Join joins the texts that are not empty.
func Join(xs []string, sep string) string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return strings.Join(out, sep)
}

// Dot is the dot product of two vectors (their cosine when both are unit vectors).
func Dot(a, b []float32) float64 {
	var s float64
	for i := 0; i < len(a) && i < len(b); i++ {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}
