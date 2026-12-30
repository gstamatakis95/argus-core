// Package textutil normalises labels and names, makes ids, and holds the pinned hashing embedder that canonicalisation
// and the evaluations use.
package textutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

var (
	camelRe = regexp.MustCompile(`([\p{Ll}\p{Nd}])(\p{Lu})`)
	punctRe = regexp.MustCompile(`[^\p{L}\p{N}_\s]`)
	spaceRe = regexp.MustCompile(`\s+`)
)

var irregular = map[string]string{"people": "person", "children": "child", "men": "man", "women": "woman",
	"data": "data", "status": "status", "series": "series", "analysis": "analysis", "sms": "sms", "sla": "sla",
	"has": "has", "is": "is", "was": "was", "its": "its", "this": "this", "does": "does", "uses": "use", "use": "use"}

// NewID makes an id with a prefix: prefix_ and 16 hex digits.
func NewID(prefix string) string {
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

// Singular returns the singular of an English word, by a few rules.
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
	if strings.HasSuffix(w, "s") && !HasAnySuffix(w, "ss", "us", "is") {
		return w[:len(w)-1]
	}
	return w
}

// HasAnySuffix tells whether s ends with one of the suffixes.
func HasAnySuffix(s string, suffixes ...string) bool {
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

// EntityKey is what every spelling of an entity's name has in common: case, accents, spaces and punctuation do not
// count, so "Data Dog" and "DataDog" are one. The signs that tell names apart do: "C", "C++" and "C#" are three, and so
// are "1.5" and "15". Whatever asks whether two names are the same name asks here.
func EntityKey(name string) string {
	ws := NameWords(name)
	if len(ws) == 0 {
		ws = strings.Fields(name)
	}
	return strings.Join(ws, "")
}

// NameWords are the folded words of an entity's name, with the signs that tell names apart.
func NameWords(name string) []string {
	return split(Fold(name), nameSign)
}

// nameSign tells whether a sign inside or at the end of a word is part of a name: a point between digits, a plus that
// no letter follows, and a # at the end of a word.
func nameSign(s string, at int, r rune) bool {
	before, _ := utf8.DecodeLastRuneInString(s[:at])
	after, _ := utf8.DecodeRuneInString(s[at+utf8.RuneLen(r):])
	switch r {
	case '.':
		return unicode.IsDigit(before) && unicode.IsDigit(after)
	case '+':
		return !unicode.IsLetter(after)
	case '#':
		return !isWord(after)
	}
	return false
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

// AnyPrefix tells whether one of the words starts with p.
func AnyPrefix(words []string, p string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, p) })
}

// Digits tells whether a text is made of the digits 0 to 9 and nothing else.
func Digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
