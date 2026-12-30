// Package textutil normalises labels and names, makes ids, and holds the pinned hashing embedder that canonicalisation
// and the evaluations use.
package textutil

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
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

// The hashing embedder: character 3- and 4-grams plus tokens hashed into a fixed number of dimensions. It needs no
// model, so scores are the same everywhere, it captures lexical similarity only.

// LabelEmbedder embeds the labels and names of an ontology. Its features are pinned, so scores that depend on them stay
// the same from one release to the next.
type LabelEmbedder struct {
	dims int
}

// NewLabelEmbedder makes an embedder of dims dimensions.
func NewLabelEmbedder(dims int) *LabelEmbedder {
	return &LabelEmbedder{dims: dims}
}

// Version names the embedder and its size.
func (h *LabelEmbedder) Version() string {
	return "hash-ngram-v1-" + strconv.Itoa(h.dims)
}

// Embed returns the unit vector of a text's normalised label.
func (h *LabelEmbedder) Embed(text string) []float32 {
	key := NormLabel(text)
	v := make([]float32, h.dims)
	toks := strings.Fields(key)
	for _, t := range toks {
		h.add(v, "w:"+t, 2)
	}
	joined := []rune(" " + strings.Join(toks, " ") + " ")
	for _, n := range []int{3, 4} {
		for i := 0; i+n <= len(joined); i++ {
			h.add(v, "c"+strconv.Itoa(n)+":"+string(joined[i:i+n]), 1)
		}
	}
	normalise(v)
	return v
}

// add hashes one feature into the vector with a sign taken from bit 16 of its hash.
func (h *LabelEmbedder) add(v []float32, feature string, w float32) {
	x := crc32.ChecksumIEEE([]byte(feature))
	if (x>>16)&1 == 1 {
		v[int(x)%h.dims] += w
	} else {
		v[int(x)%h.dims] -= w
	}
}

// normalise scales a vector to unit length in place.
func normalise(v []float32) {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if n := float32(math.Sqrt(s)); n > 0 {
		for i := range v {
			v[i] /= n
		}
	}
}

// Cosine is the dot product of two unit vectors, clipped to [-1, 1].
func Cosine(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return math.Max(-1, math.Min(1, s))
}

// MT19937, seeded and read as CPython's random module does it, so that a seed gives the ids and gold sets it always
// gave.

const (
	mtN       = 624
	mtM       = 397
	mtMatrix  = 0x9908b0df
	mtUpper   = 0x80000000
	mtLower   = 0x7fffffff
	initSeed  = 19650218
	initMult1 = 1664525
	initMult2 = 1566083941
)

// MT19937 is the Mersenne Twister generator.
type MT19937 struct {
	mt  [mtN]uint32
	idx int
}

// NewMT19937 seeds a generator as random.Random(seed) does for a non-negative integer seed.
func NewMT19937(seed uint64) *MT19937 {
	key := []uint32{uint32(seed)}
	if hi := uint32(seed >> 32); hi != 0 {
		key = append(key, hi)
	}
	g := &MT19937{}
	g.initGenrand(initSeed)
	g.initByArray(key)
	return g
}

// NewMT19937Key seeds a generator from an init_by_array key, the 32-bit words of the seed lowest first, as
// CPython does for a large integer or a string seed.
func NewMT19937Key(key []uint32) *MT19937 {
	if len(key) == 0 {
		key = []uint32{0}
	}
	g := &MT19937{}
	g.initGenrand(initSeed)
	g.initByArray(key)
	return g
}

// initGenrand fills the state from one 32-bit seed.
func (g *MT19937) initGenrand(s uint32) {
	g.mt[0] = s
	for i := 1; i < mtN; i++ {
		g.mt[i] = 1812433253*(g.mt[i-1]^(g.mt[i-1]>>30)) + uint32(i)
	}
	g.idx = mtN
}

// initByArray mixes a key into the state (init_by_array of the reference implementation).
func (g *MT19937) initByArray(key []uint32) {
	i, j := 1, 0
	for k := max(mtN, len(key)); k > 0; k-- {
		g.mt[i] = (g.mt[i] ^ ((g.mt[i-1] ^ (g.mt[i-1] >> 30)) * initMult1)) + key[j] + uint32(j)
		i, j = i+1, j+1
		if i >= mtN {
			g.mt[0], i = g.mt[mtN-1], 1
		}
		if j >= len(key) {
			j = 0
		}
	}
	for k := mtN - 1; k > 0; k-- {
		g.mt[i] = (g.mt[i] ^ ((g.mt[i-1] ^ (g.mt[i-1] >> 30)) * initMult2)) - uint32(i)
		i++
		if i >= mtN {
			g.mt[0], i = g.mt[mtN-1], 1
		}
	}
	g.mt[0] = 0x80000000
}

// twist regenerates the state once all 624 words were used.
func (g *MT19937) twist() {
	for k := range mtN {
		y := (g.mt[k] & mtUpper) | (g.mt[(k+1)%mtN] & mtLower)
		v := g.mt[(k+mtM)%mtN] ^ (y >> 1)
		if y&1 != 0 {
			v ^= mtMatrix
		}
		g.mt[k] = v
	}
	g.idx = 0
}

// Uint32 is the next tempered 32-bit output.
func (g *MT19937) Uint32() uint32 {
	if g.idx >= mtN {
		g.twist()
	}
	y := g.mt[g.idx]
	g.idx++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	y ^= y >> 18
	return y
}

// Bits64 is getrandbits(64): two outputs, the first one the low word.
func (g *MT19937) Bits64() uint64 {
	lo := uint64(g.Uint32())
	return uint64(g.Uint32())<<32 | lo
}

// When two spellings name the same person. Every check that a name is free and every lookup by name goes through here,
// so that nobody can be found under a name that was free for somebody else.

// NameKey is what every spelling of a person's name has in common: case and surrounding space do not count. Two names
// have one key exactly when strings.EqualFold holds for them, so "İ" is not "I".
func NameKey(name string) string {
	return strings.Map(foldRune, strings.TrimSpace(name))
}

// SameName tells whether two spellings name one person.
func SameName(a, b string) bool {
	return NameKey(a) == NameKey(b)
}

// foldRune is the smallest of the characters that differ from r by case only.
func foldRune(r rune) rune {
	least := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		least = min(least, next)
	}
	return least
}

// What to offer somebody who named a thing that does not exist.

// Option is something that exists: its name, its id when that is something else, and other names it goes by.
type Option struct {
	Name    string
	ID      string
	Aliases []string
}

// String is the option as it is offered.
func (o Option) String() string {
	if o.ID == "" || o.ID == o.Name {
		return o.Name
	}
	return o.Name + " (" + o.ID + ")"
}

const (
	// alike is how alike two names must be spelled for one to be meant by the other.
	alike = 0.6
	// alikeID is the same for ids, which all begin alike.
	alikeID = 0.85
	// maxOffered is the most options that are offered, and maxListed the most that are listed when none is alike.
	maxOffered, maxListed = 3, 12
)

// Offer is a sentence that helps somebody who named what is not there: the options that are alike, else all of them
// when they are few, else empty.
func Offer(word string, options []Option) string {
	if s := Meant(word, options); s != "" || len(options) == 0 || len(options) > maxListed {
		return s
	}
	names := make([]string, len(options))
	for i, o := range options {
		names[i] = o.String()
	}
	return "There is " + strings.Join(names, ", ") + "."
}

// Meant asks whether one of the options that are alike was meant, empty when none is.
func Meant(word string, options []Option) string {
	type hit struct {
		o     Option
		score float64
	}
	var hits []hit
	for _, o := range options {
		if s := o.alike(NormLabel(word)); s >= alike {
			hits = append(hits, hit{o, s})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Compare(b.score, a.score) })
	if len(hits) == 0 {
		return ""
	}
	names := make([]string, 0, maxOffered)
	for _, h := range hits[:min(len(hits), maxOffered)] {
		names = append(names, h.o.String())
	}
	return "Did you mean " + strings.Join(names, " or ") + "?"
}

// alike is how much a word looks like the option, by any of its names. A name that holds the word, or is held by it,
// counts as alike.
func (o Option) alike(word string) float64 {
	best := 0.0
	if s := Similarity(NormLabel(o.ID), word); s >= alikeID {
		best = s
	}
	for _, n := range append([]string{o.Name}, o.Aliases...) {
		n = NormLabel(n)
		if n == "" || word == "" {
			continue
		}
		s := Similarity(n, word)
		if min(len(n), len(word)) > 3 && (strings.Contains(n, word) || strings.Contains(word, n)) {
			s = max(s, 0.9)
		}
		best = max(best, s)
	}
	return best
}

// Names are options that have only a name.
func Names(names []string) []Option {
	out := make([]Option, len(names))
	for i, n := range names {
		out[i] = Option{Name: n}
	}
	return out
}

// References: names that number or code a thing instead of describing it, such as #incident-123, INC-48213, 7f9c4-x2k
// or a UUID. They are told by their shape alone, so no list of patterns has to be kept for each source.

// Ref is a name that holds a number or a code.
type Ref struct {
	// Word is what stands before the number, in small letters: "incident" for #incident-123. It is empty when the name
	// starts with the number.
	Word string
	// Codes are the numbers and codes in the name, in small letters.
	Codes []string
	// Random is set when a code was made by a machine and does not count up, as the end of checkout-7f9c4-x2k.
	Random bool
	// Capitals is set when Word is written in capitals, as in PAY-12. It is more often a short name than a kind.
	Capitals bool
}

// Series is what the references of one series share. Codes made by a machine are all of one series.
func (r Ref) Series() string {
	if r.Random {
		return ""
	}
	return r.Word
}

// ParseRef reads a name as a reference, false when it holds neither a number nor a code. A single digit that is part
// of a word, as in S3 or log4j, is no number.
func ParseRef(name string) (Ref, bool) {
	var r Ref
	var before []string
	for _, t := range pieces(name) {
		letters, digits, turns := shapeOf(t)
		switch {
		case letters == 0:
			r.Codes = append(r.Codes, strings.ToLower(t))
		case isRandom(t, letters, digits, turns):
			r.Codes, r.Random = append(r.Codes, strings.ToLower(t)), true
		case digits >= 2 && turns == 1 && unicode.IsLetter(firstRune(t)):
			at := strings.IndexFunc(t, unicode.IsDigit)
			if len(r.Codes) == 0 {
				before = append(before, t[:at])
			}
			r.Codes = append(r.Codes, t[at:])
		case r.Random && utf8.RuneCountInString(t) <= 5:
			r.Codes = append(r.Codes, strings.ToLower(t))
		case len(r.Codes) == 0:
			before = append(before, t)
		}
	}
	if len(r.Codes) == 0 {
		return Ref{}, false
	}
	word := strings.Join(before, " ")
	r.Word = strings.Join(Words(word), " ")
	r.Capitals = word != "" && strings.ToUpper(word) == word && strings.ToLower(word) != word
	return r, true
}

// SameCodes tells whether two names hold the same numbers and codes. Names that do not are never two spellings of one
// thing, however alike they look: #incident-123 and #incident-124 are one letter apart.
func SameCodes(a, b string) bool {
	ra, _ := ParseRef(a)
	rb, _ := ParseRef(b)
	return slices.Equal(ra.Codes, rb.Codes)
}

// pieces are the runs of letters and digits of a name, as written.
func pieces(name string) []string {
	return strings.FieldsFunc(name, func(r rune) bool { return !isWord(r) && !unicode.IsMark(r) })
}

// firstRune is the first character of a text.
func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}

// shapeOf counts the letters and the digits of a piece, and how often one follows the other.
func shapeOf(t string) (letters, digits, turns int) {
	var last, seen bool
	for _, r := range t {
		d := unicode.IsDigit(r)
		if d {
			digits++
		} else {
			letters++
		}
		if seen && d != last {
			turns++
		}
		last, seen = d, true
	}
	return letters, digits, turns
}

// isRandom tells whether a piece looks made by a machine: letters and digits that keep changing places, or a long run
// of hexadecimal characters.
func isRandom(t string, letters, digits, turns int) bool {
	if turns >= 2 && digits >= 2 && letters+digits >= 5 {
		return true
	}
	hex := strings.IndexFunc(t, func(r rune) bool { return !unicode.Is(unicode.ASCII_Hex_Digit, r) }) < 0
	return hex && digits >= 2 && letters >= 1 && letters+digits >= 7
}

// How alike two texts are spelled, over runes: twice the runes of the blocks they share, by the runes of both.

// common is the longest text two texts may count before a rune is too usual to match by.
const common = 200

// matcher compares a text with one whose runes are indexed.
type matcher struct {
	a, b []rune
	at   map[rune][]int
}

// newMatcher indexes the places of every rune of b. In a long text the runes that make up more than one in a hundred
// are left out: they match everywhere and say nothing.
func newMatcher(a, b string) *matcher {
	m := &matcher{a: []rune(a), b: []rune(b), at: map[rune][]int{}}
	for i, r := range m.b {
		m.at[r] = append(m.at[r], i)
	}
	if n := len(m.b); n >= common {
		maps.DeleteFunc(m.at, func(_ rune, places []int) bool { return len(places) > n/100+1 })
	}
	return m
}

// longest finds the longest matching block in a[alo:ahi] and b[blo:bhi].
func (m *matcher) longest(alo, ahi, blo, bhi int) (int, int, int) {
	besti, bestj, bestsize := alo, blo, 0
	j2len := map[int]int{}
	for i := alo; i < ahi; i++ {
		next := map[int]int{}
		for _, j := range m.at[m.a[i]] {
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := j2len[j-1] + 1
			next[j] = k
			if k > bestsize {
				besti, bestj, bestsize = i-k+1, j-k+1, k
			}
		}
		j2len = next
	}
	for besti > alo && bestj > blo && m.a[besti-1] == m.b[bestj-1] {
		besti, bestj, bestsize = besti-1, bestj-1, bestsize+1
	}
	for besti+bestsize < ahi && bestj+bestsize < bhi && m.a[besti+bestsize] == m.b[bestj+bestsize] {
		bestsize++
	}
	return besti, bestj, bestsize
}

// matches is the total size of the matching blocks.
func (m *matcher) matches() int {
	type span struct{ alo, ahi, blo, bhi int }
	queue := []span{{0, len(m.a), 0, len(m.b)}}
	n := 0
	for len(queue) > 0 {
		s := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		i, j, k := m.longest(s.alo, s.ahi, s.blo, s.bhi)
		if k == 0 {
			continue
		}
		n += k
		if s.alo < i && s.blo < j {
			queue = append(queue, span{s.alo, i, s.blo, j})
		}
		if i+k < s.ahi && j+k < s.bhi {
			queue = append(queue, span{i + k, s.ahi, j + k, s.bhi})
		}
	}
	return n
}

// Similarity is how alike two texts are spelled, from 0 to 1.
func Similarity(a, b string) float64 {
	m := newMatcher(a, b)
	total := len(m.a) + len(m.b)
	if total == 0 {
		return 1
	}
	return 2 * float64(m.matches()) / float64(total)
}

// Closest is the option spelled most like a word, at least as alike as the cutoff says, and false when none is. Of two
// that are equally alike it is the greater one.
func Closest(word string, options []string, cutoff float64) (string, bool) {
	best, top, found := "", cutoff, false
	for _, x := range options {
		if r := Similarity(x, word); r > top || r == top && (!found || x > best) {
			best, top, found = x, r, true
		}
	}
	return best, found
}

// When two spellings are one value, such as an amount, a grade or a version. Whatever asks that of the values of facts
// asks here.

var (
	// thousandsRx is a comma that groups the digits of a number.
	thousandsRx = regexp.MustCompile(`(\d),(\d{3})\b`)
	// pointsRx is a number whose digits are grouped by points.
	pointsRx = regexp.MustCompile(`\b\d{1,3}(\.\d{3})+\b`)
	// numberedRx is a hyphen between a word and its number, as in ISO-27001.
	numberedRx = regexp.MustCompile(`(^|[^\pL\pN])(\pL+)-(\d)`)
	// dashes writes every dash and the minus sign as a hyphen.
	dashes = strings.NewReplacer("‐", "-", "‑", "-", "‒", "-", "–", "-", "—", "-", "―", "-", "−", "-")
)

// ValueKey is what the spellings of one value have in common. Case, accents, spaces and punctuation do not count in
// words, apart from the sign that ends a grade such as A- or a name such as C++. In a value with digits every sign
// counts, so 1.5% is not 15%, $5M is not €5M and 1.11.2 is not 11.1.2. Only the commas of thousands, a comma before a
// space and the hyphen between a word and its number do not. Every dash is a hyphen.
func ValueKey(v string) string {
	v = strings.Trim(dashes.Replace(v), " \t\r\n\"'")
	if !strings.ContainsFunc(v, unicode.IsDigit) {
		if strings.HasSuffix(v, "-") {
			return EntityKey(v) + "-"
		}
		return EntityKey(v)
	}
	v = strings.TrimRight(Fold(v), ".,;:!?")
	for thousandsRx.MatchString(v) {
		v = thousandsRx.ReplaceAllString(v, "$1$2")
	}
	words := strings.Fields(numberedRx.ReplaceAllString(v, "$1$2 $3"))
	for i, w := range words {
		words[i] = strings.TrimRight(w, ",")
	}
	return joinWords(words)
}

// Ungrouped writes the numbers of a text without the points between their thousands. It also takes the point out of
// 1.500, which may be one and a half, so it is for finding a number in a text and not for telling two apart.
func Ungrouped(s string) string {
	return pointsRx.ReplaceAllStringFunc(s, func(n string) string { return strings.ReplaceAll(n, ".", "") })
}

// joinWords writes words without the spaces between them, except where two numbers would become one.
func joinWords(ws []string) string {
	var b strings.Builder
	last := rune(0)
	for _, w := range ws {
		if first, _ := utf8.DecodeRuneInString(w); unicode.IsDigit(last) && unicode.IsDigit(first) {
			b.WriteByte(' ')
		}
		b.WriteString(w)
		last, _ = utf8.DecodeLastRuneInString(w)
	}
	return b.String()
}

// Words in any language: how search, Ask, name matching and the embedders split a text, so they all agree on what a
// word is and that "Αθήνα", "ΑΘΗΝΑ" and "αθηνα" are the same one.

// letters are the Latin letters that carry no separate accent to take off, and the sigma that ends a Greek word.
var letters = strings.NewReplacer("ς", "σ", "ß", "ss", "æ", "ae", "œ", "oe", "ø", "o", "ł", "l", "đ", "d", "ð", "d",
	"þ", "th", "ı", "i")

// Fold lowercases a text and takes the accents off its letters. Marks that are part of how a script is written, as in
// Hindi or Japanese, stay.
func Fold(s string) string {
	low := strings.ToLower(s)
	if isASCII(low) {
		return low
	}
	var b strings.Builder
	for _, r := range norm.NFD.String(low) {
		if r < 0x300 || r > 0x36f {
			b.WriteRune(r)
		}
	}
	return letters.Replace(norm.NFC.String(b.String()))
}

// Words are the folded words of a text: runs of letters and digits of any script. Chinese characters and Japanese
// hiragana are a word each, since those languages put no spaces between words.
func Words(s string) []string {
	return split(Fold(s), func(string, int, rune) bool { return false })
}

// split cuts a folded text into words. sign tells which other characters belong to the word they stand right behind,
// from the text, their place in it and themselves.
func split(s string, sign func(s string, at int, r rune) bool) []string {
	var out []string
	start := -1
	for i, r := range s {
		alone := r >= utf8.RuneSelf && unicode.In(r, unicode.Han, unicode.Hiragana)
		inside := !alone && (isWord(r) || (start >= 0 && (r >= utf8.RuneSelf && unicode.IsMark(r) || sign(s, i, r))))
		if start >= 0 && !inside {
			out = append(out, s[start:i])
			start = -1
		}
		if alone {
			out = append(out, string(r))
		} else if inside && start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

// isWord tells whether a character is a letter or a digit.
func isWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// isASCII tells whether a text has only ASCII characters.
func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// Form reads texts of the same wording like a form that was filled in. The words that all of them have are the
// form, and the places where they differ are its gaps. Learn finds the form of some texts that are set side by side.
// Read finds what another text has in the gaps, with the place of each value, and tells whether it follows the form.
//
// The package knows nothing of clusters or records. The clusters learn a form from the documents of a pattern, and the
// records read every document of it.

const (
	comparedWords = 600  // the words of a text that are set side by side
	nearby        = 3    // the shared words shown on each side of a gap
	nearlyAll     = 0.9  // the share of the texts that must have a word in its place for it to be part of the form
	follows       = 0.8  // the share of the words of a form that a text must have to follow it
	shownLong     = 80   // characters of a value or of shared words that are shown
	quoteLong     = 300  // characters of a quote around a value
	valueLong     = 2000 // characters of a value
)

// Form is what texts of the same wording share.
type Form struct {
	Words []string  `json:"words"` // as they are compared, in their order
	Gaps  []FormGap `json:"gaps"`  // in the order of the text
}

// FormGap is a place where the texts differ. It stands before the word with the number At, or behind the last one.
type FormGap struct {
	Name string `json:"name"`
	At   int    `json:"at"`
}

// Difference is what some texts have in a gap.
type Difference struct {
	At            int
	Before, After string // the words around it that they share
	Values        []FormValue
	Different     int // how many different values there are
}

// FormValue is what stands in a place, and in how many texts.
type FormValue struct {
	Text  string
	Texts int
}

// FormFound is what a text has in a gap, with its place in characters. The quote is the line around it.
type FormFound struct {
	Name                 string
	Text                 string
	Start, End           int
	Quote                string
	QuoteStart, QuoteEnd int // where the quote starts and ends in the text
}

// LearnForm sets texts side by side with the first one. It returns their form with gaps that have no names yet, and
// what
// the texts have in each gap. Two texts are the least.
func LearnForm(texts []string) (Form, []Difference) {
	if len(texts) < 2 {
		return Form{}, nil
	}
	s := side(texts)
	var out Form
	for _, w := range s.anchors {
		out.Words = append(out.Words, s.all[0][w].Key)
	}
	var ds []Difference
	for i := 0; i <= len(s.anchors); i++ {
		d := s.values(i)
		if d.Different < 2 {
			continue
		}
		d.Before, d.After = s.around(i)
		out.Gaps, ds = append(out.Gaps, FormGap{At: i}), append(ds, d)
	}
	return out, ds
}

// Differences lists the places where texts differ, the ones with the most different values first, at most `most` places
// and values.
func Differences(texts []string, most int) []Difference {
	_, out := LearnForm(texts)
	slices.SortStableFunc(out, func(a, b Difference) int { return cmp.Compare(b.Different, a.Different) })
	out = out[:min(len(out), most)]
	for i := range out {
		out[i].Values = out[i].Values[:min(len(out[i].Values), most)]
	}
	return out
}

// sides are texts set side by side with the first one.
type sides struct {
	texts   []string
	all     [][]Token
	match   [][]int // for each text, where it has the words of the first one, -1 for none
	anchors []int   // the words of the first text that are part of the form
}

// side sets texts side by side.
func side(texts []string) sides {
	s := sides{texts: texts, all: make([][]Token, len(texts)), match: make([][]int, len(texts))}
	for i, t := range texts {
		s.all[i] = FormTokens(t, comparedWords)
		s.match[i] = aligned(s.all[0], s.all[i])
	}
	fixed := make([]bool, len(s.all[0]))
	for w := range fixed {
		n := 0
		for _, m := range s.match {
			if m[w] >= 0 {
				n++
			}
		}
		fixed[w] = !s.all[0][w].Varies && float64(n) >= nearlyAll*float64(len(texts))
	}
	s.loosen(fixed)
	for w, ok := range fixed {
		if ok {
			s.anchors = append(s.anchors, w)
		}
	}
	return s
}

// loosen takes words out of the form that are written together with something that varies, so that a gap holds web-12
// and not only 12, and a whole address or path.
func (s sides) loosen(fixed []bool) {
	text, ts := s.texts[0], s.all[0]
	joined := func(i int) bool { return joins(text[ts[i].End:ts[i+1].Start]) }
	for i := 1; i < len(ts); i++ {
		if !fixed[i-1] && joined(i-1) {
			fixed[i] = false
		}
	}
	for i := len(ts) - 2; i >= 0; i-- {
		if !fixed[i+1] && joined(i) {
			fixed[i] = false
		}
	}
}

// joins tells whether what stands between two words makes one of them.
func joins(between string) bool {
	if between == "" || between == "://" {
		return true
	}
	return !strings.ContainsFunc(between, func(r rune) bool { return !strings.ContainsRune(`@./\-_+~&#%`, r) })
}

// aligned finds for each word of a text its place in another one, -1 for none, so that as many words as possible stand
// side by side (longest common subsequence).
func aligned(a, b []Token) []int {
	n, m := len(a), len(b)
	out := make([]int, n)
	from := 0
	for from < min(n, m) && a[from].Key == b[from].Key {
		out[from] = from
		from++
	}
	n, m = n-from, m-from
	long := make([]int16, (n+1)*(m+1))
	at := func(i, j int) *int16 { return &long[i*(m+1)+j] }
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[from+i].Key == b[from+j].Key {
				*at(i, j) = *at(i+1, j+1) + 1
			} else {
				*at(i, j) = max(*at(i+1, j), *at(i, j+1))
			}
		}
	}
	for i, j := 0, 0; i < n; i++ {
		out[from+i] = -1
		for j < m && a[from+i].Key != b[from+j].Key && *at(i, j+1) >= *at(i+1, j) {
			j++
		}
		if j < m && a[from+i].Key == b[from+j].Key {
			out[from+i] = from + j
			j++
		}
	}
	return out
}

// between are the words of a text that lie before a word of the form and behind the one before it. ok is false for a
// text without one of the two.
func between(match []int, at, words int) (from, to int, ok bool) {
	to = words
	if at > 0 {
		if match[at-1] < 0 {
			return 0, 0, false
		}
		from = match[at-1] + 1
	}
	if at < len(match) {
		if match[at] < 0 {
			return 0, 0, false
		}
		to = match[at]
	}
	return from, to, to >= from
}

// values lists what the texts have before the anchor i, the most frequent first.
func (s sides) values(i int) Difference {
	n := map[string]int{}
	for t, ts := range s.all {
		match := make([]int, len(s.anchors))
		for k, w := range s.anchors {
			match[k] = s.match[t][w]
		}
		from, to, ok := between(match, i, len(ts))
		if !ok {
			continue
		}
		v := ""
		if to > from {
			start, end := whole(s.texts[t], ts, from, to)
			v = Short(s.texts[t][start:end], shownLong)
		}
		n[v]++
	}
	d := Difference{At: i, Different: len(n)}
	for v, k := range n {
		d.Values = append(d.Values, FormValue{v, k})
	}
	slices.SortFunc(d.Values, func(a, b FormValue) int {
		return cmp.Or(cmp.Compare(b.Texts, a.Texts), cmp.Compare(a.Text, b.Text))
	})
	return d
}

// around are the shared words on both sides of the gap before the anchor i.
func (s sides) around(i int) (string, string) {
	first, ts, anchors := s.texts[0], s.all[0], s.anchors
	before, after := "", ""
	if j := i - 1; j >= 0 {
		k := j
		for k > 0 && j-k < nearby-1 && anchors[k-1] == anchors[k]-1 {
			k--
		}
		before = first[ts[anchors[k]].Start:ts[anchors[j]].End]
	}
	if i < len(anchors) {
		k := i
		for k+1 < len(anchors) && k-i < nearby-1 && anchors[k+1] == anchors[k]+1 {
			k++
		}
		after = first[ts[anchors[i]].Start:ts[anchors[k]].End]
	}
	return Short(before, shownLong), Short(after, shownLong)
}

// whole is the part of a text from one word up to another, in bytes, with the marks that belong to it: the slash that a
// path starts with, a sign, a percent sign behind.
func whole(text string, ts []Token, from, to int) (int, int) {
	start, end := ts[from].Start, ts[to-1].End
	lead := strings.TrimRight(text[:start], `/\~+-.#$@`)
	r, _ := utf8.DecodeLastRuneInString(lead)
	if lead == "" || unicode.IsSpace(r) || strings.ContainsRune(`=:("'[<{`, r) {
		start = len(lead)
	}
	if end < len(text) && strings.IndexByte("%/", text[end]) >= 0 {
		r, _ := utf8.DecodeRuneInString(text[end+1:])
		if end+1 == len(text) || !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			end++
		}
	}
	return start, end
}

// Read finds what a text has in the gaps of the form, in the order of the text. A gap that the text leaves empty is not
// among them. ok is false when the text does not follow the form.
func (f Form) Read(text string) (out []FormFound, ok bool) {
	ts := FormTokens(text, comparedWords)
	words := make([]Token, len(f.Words))
	for i, w := range f.Words {
		words[i].Key = w
	}
	match := aligned(words, ts)
	n := 0
	for _, m := range match {
		if m >= 0 {
			n++
		}
	}
	if len(ts) == 0 || float64(n) < follows*float64(len(match)) {
		return nil, false
	}
	p := places{text: text}
	for _, g := range f.Gaps {
		from, to, ok := between(match, min(g.At, len(match)), len(ts))
		if !ok || from == to {
			continue
		}
		start, end := whole(text, ts, from, to)
		out = append(out, p.found(g.Name, start, end))
	}
	return out, true
}

// places counts characters up to places in a text that come one after the other.
type places struct {
	text        string
	bytes, runs int
}

// at is a place in characters.
func (p *places) at(to int) int {
	if to < p.bytes {
		p.bytes, p.runs = 0, 0
	}
	p.runs += utf8.RuneCountInString(p.text[p.bytes:to])
	p.bytes = to
	return p.runs
}

// found is a value with the line around it, or a part of that when it is long.
func (p *places) found(name string, start, end int) FormFound {
	end = start + cut(p.text[start:end], valueLong)
	from, to := strings.LastIndexAny(p.text[:start], "\r\n")+1, len(p.text)
	if i := strings.IndexAny(p.text[end:], "\r\n"); i >= 0 {
		to = end + i
	}
	if room := (quoteLong - utf8.RuneCountInString(p.text[start:end])) / 2; utf8.RuneCountInString(
		p.text[from:to]) > quoteLong {
		room = max(room, 0)
		to = end + cut(p.text[end:to], room)
		before := []rune(p.text[from:start])
		from = start - len(string(before[max(0, len(before)-room):]))
	}
	f := FormFound{Name: name, Text: p.text[start:end], Quote: p.text[from:to]}
	f.QuoteStart, f.Start, f.End, f.QuoteEnd = p.at(from), p.at(start), p.at(end), p.at(to)
	return f
}

// cut is how many bytes the first characters of a text have.
func cut(s string, most int) int {
	n := 0
	for i := range s {
		if n == most {
			return i
		}
		n++
	}
	return len(s)
}

// Texts cut to a length that people and models are shown.

// Short puts a text on one line and cuts it after a word when it is longer than most characters.
func Short(s string, most int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= most {
		return s
	}
	cut := string([]rune(s)[:most-1])
	if i := strings.LastIndexFunc(cut, unicode.IsSpace); i > len(cut)/2 {
		cut = cut[:i]
	}
	return cut + "…"
}

// The words of a text, the way texts of the same wording are compared.

// Token is a word of a text: where it stands, in bytes, and how it is compared.
type Token struct {
	Start, End int
	Key        string
	Varies     bool // a number, an id or a code, which says nothing about the kind of text
}

// FormTokens splits a text into at most limit words, runs of letters and digits of any script. Chinese characters and
// Japanese hiragana are a word each.
func FormTokens(s string, limit int) []Token {
	var out []Token
	start := -1
	end := func(at int) {
		if start >= 0 {
			out = append(out, tokenOf(s, start, at))
			start = -1
		}
	}
	for i, r := range s {
		if len(out) >= limit {
			return out[:limit]
		}
		switch {
		case r >= utf8.RuneSelf && unicode.In(r, unicode.Han, unicode.Hiragana):
			end(i)
			out = append(out, tokenOf(s, i, i+utf8.RuneLen(r)))
		case unicode.IsLetter(r) || unicode.IsDigit(r) || start >= 0 && unicode.IsMark(r):
			if start < 0 {
				start = i
			}
		default:
			end(i)
		}
	}
	end(len(s))
	return out[:min(len(out), limit)]
}

// tokenOf is one word of a text.
func tokenOf(s string, start, end int) Token {
	w := s[start:end]
	return Token{Start: start, End: end, Key: Fold(w), Varies: varies(w)}
}

// varies tells by its shape whether a word is a number, an id or a code.
func varies(w string) bool {
	first, digits := true, 0
	for _, r := range w {
		if unicode.IsDigit(r) {
			if first {
				return true
			}
			digits++
		}
		first = false
	}
	if digits == 0 {
		return false
	}
	if utf8.RuneCountInString(w) >= 5 {
		return true
	}
	_, ref := ParseRef(w)
	return ref
}
