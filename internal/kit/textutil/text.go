// Package textutil normalises labels and names, makes ids, and holds the pinned hashing embedder that
// canonicalisation and the evaluations use. For English, every function gives the same output as the Python
// module it ports.
package textutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

var (
	camelRe = regexp.MustCompile(`([\p{Ll}\p{Nd}])(\p{Lu})`)
	punctRe = regexp.MustCompile(`[^\p{L}\p{N}_\s]`)
	spaceRe = regexp.MustCompile(`\s+`)
)

var irregular = map[string]string{"people": "person", "children": "child", "men": "man", "women": "woman",
	"data": "data", "status": "status", "series": "series", "analysis": "analysis", "sms": "sms", "sla": "sla",
	"has": "has", "is": "is", "was": "was", "its": "its", "this": "this", "does": "does", "uses": "use", "use": "use"}

var (
	idMu  sync.Mutex
	idRNG *MT19937
)

// SeedIDs draws ids from a generator seeded with seed, as Python's random.Random(seed) would, so evaluations that
// break ties by id give the same numbers in both ports. A negative seed goes back to random ids.
func SeedIDs(seed int64) {
	idMu.Lock()
	defer idMu.Unlock()
	if seed < 0 {
		idRNG = nil
		return
	}
	idRNG = NewMT19937(uint64(seed))
}

// NewID makes an id with a prefix: prefix_ and 16 hex digits.
func NewID(prefix string) string {
	idMu.Lock()
	defer idMu.Unlock()
	if idRNG != nil {
		return fmt.Sprintf("%s_%016x", prefix, idRNG.Bits64())
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

type idKey struct{}

// ids draws the ids of one context.
type ids struct {
	mu  sync.Mutex
	rng *MT19937
}

// WithIDs returns a context whose ids are drawn from a seed, so that work done in it, one step after the other, gives
// the same ids every time, whatever runs beside it.
func WithIDs(ctx context.Context, seed uint64) context.Context {
	return context.WithValue(ctx, idKey{}, &ids{rng: NewMT19937(seed)})
}

// NewIDIn makes an id like NewID, from the context's seed when it has one.
func NewIDIn(ctx context.Context, prefix string) string {
	d, ok := ctx.Value(idKey{}).(*ids)
	if !ok {
		return NewID(prefix)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf("%s_%016x", prefix, d.rng.Bits64())
}

// Singular returns the singular of an English word, by the same few rules as the Python port.
func Singular(w string) string {
	if v, ok := irregular[w]; ok {
		return v
	}
	if len(w) <= 3 {
		return w
	}
	if strings.HasSuffix(w, "ies") && len(w) > 4 {
		return w[:len(w)-3] + "y"
	}
	for _, suf := range []string{"sses", "shes", "ches", "xes", "zes"} {
		if strings.HasSuffix(w, suf) {
			return w[:len(w)-2]
		}
	}
	if strings.HasSuffix(w, "s") && !hasAnySuffix(w, "ss", "us", "is") {
		return w[:len(w)-1]
	}
	return w
}

// hasAnySuffix tells whether s ends with one of the suffixes.
func hasAnySuffix(s string, suffixes ...string) bool {
	for _, x := range suffixes {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

// Tokens splits camel case and gives the folded words of a text (Words).
func Tokens(s string) []string {
	return Words(camelRe.ReplaceAllString(s, "$1 $2"))
}

// NormLabel is the strict normalisation of a schema label: tokens, each singularised.
func NormLabel(s string) string {
	ts := Tokens(s)
	for i, t := range ts {
		ts[i] = Singular(t)
	}
	return strings.Join(ts, " ")
}

// NormName is the normalisation of an entity name: case, accents and punctuation only. A name with no letter or digit
// stays as it is, so two such names never look the same.
func NormName(s string) string {
	ts := Tokens(s)
	if len(ts) == 0 {
		return strings.TrimSpace(s)
	}
	return strings.Join(ts, " ")
}

// NormText lowercases, turns punctuation into spaces and collapses whitespace.
func NormText(s string) string {
	return strings.TrimSpace(spaceRe.ReplaceAllString(punctRe.ReplaceAllString(strings.ToLower(s), " "), " "))
}

// TokenF1 is the F1 of the token multisets of two strings.
func TokenF1(a, b string) float64 {
	ta, tb := Tokens(a), Tokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	ca, cb := counts(ta), counts(tb)
	common := 0
	for t, n := range ca {
		common += min(n, cb[t])
	}
	if common == 0 {
		return 0
	}
	p, r := float64(common)/float64(len(ta)), float64(common)/float64(len(tb))
	return 2 * p * r / (p + r)
}

// counts tallies tokens.
func counts(ts []string) map[string]int {
	out := map[string]int{}
	for _, t := range ts {
		out[t]++
	}
	return out
}

// Jaccard is |a ∩ b| / |a ∪ b|, zero for two empty sets.
func Jaccard[T comparable](a, b map[T]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}
