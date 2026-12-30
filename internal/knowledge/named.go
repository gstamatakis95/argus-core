// Whether a document names a thing. A quote often says "they" or "the company", which is fine as long as the document
// says somewhere who that is. The answer is generous: only a name of which nothing at all is in the document counts as
// not named, since a wrong no would hold back a fact that is right.

package knowledge

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Naming is a document as far as the names in it matter.
type Naming struct {
	words    map[string]bool
	starts   map[string]bool // what the words start with, up to longStart letters
	proper   map[string]bool // starts of the words that are written like names, all of them in a text without capitals
	key      string          // the whole text without spaces
	initials string          // the first letters of its words
	latin    int             // how many more of its letters are Latin than are not
}

// How many letters a word needs to tell a name apart, and up to how many the starts of words are kept.
const wordLetters, longStart = 3, 12

// NamingOf reads what a document names, from its text and from everything else that is known about it.
func NamingOf(texts ...string) *Naming {
	all := strings.Join(texts, "\n")
	n := &Naming{words: map[string]bool{}, starts: map[string]bool{}, proper: map[string]bool{},
		key: textutil.EntityKey(all)}
	plain := strings.ToLower(all) == all
	apart := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }
	for w := range strings.FieldsFuncSeq(all, apart) {
		if r, _ := utf8.DecodeRuneInString(w); plain || !unicode.IsLower(r) || strings.ToLower(w) != w {
			for _, part := range textutil.Words(w) {
				beginnings(part, n.proper)
			}
		}
	}
	var first strings.Builder
	for _, w := range textutil.Words(all) {
		r, _ := utf8.DecodeRuneInString(w)
		first.WriteRune(r)
		if n.words[w] {
			continue
		}
		n.words[w] = true
		beginnings(w, n.starts)
	}
	n.initials, n.latin = first.String(), latinOf(all)
	return n
}

// beginnings notes what a word starts with.
func beginnings(w string, in map[string]bool) {
	rs := []rune(w)
	for i := wordLetters; i <= min(len(rs), longStart); i++ {
		in[string(rs[:i])] = true
	}
}

// AboutDocument is what is known about a document besides its text: its title, where it came from, who speaks in it and
// what its source says about it.
func AboutDocument(d *documents.Document) string {
	out := []string{d.Title, d.SourceRef}
	for _, s := range d.Segments {
		out = append(out, s.Speaker)
	}
	for _, v := range d.Meta {
		out = append(out, loose.String(v))
		if xs, ok := v.([]any); ok {
			for _, x := range xs {
				out = append(out, loose.String(x))
			}
		}
	}
	return strings.Join(out, "\n")
}

// latinOf counts the Latin letters of a text and takes off the others.
func latinOf(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Latin, r):
			n++
		case unicode.IsLetter(r):
			n--
		}
	}
	return n
}

// Has tells whether the document may name a thing by one of its names. A name in another script than the document is
// written in cannot be told, and counts as named.
func (n *Naming) Has(names ...string) bool {
	asked := false
	for _, name := range names {
		if strings.TrimSpace(name) == "" {
			continue
		}
		asked = true
		if n.has(name) || latinOf(name) > 0 && n.latin < 0 || latinOf(name) < 0 && n.latin > 0 {
			return true
		}
	}
	return !asked
}

// has tells whether the document holds a name: all of it, a word that tells it apart, or its initials. The first word
// of a name tells it apart, and another one only when the document writes it like a name. So "the prices for next year"
// does not name Zorblax for Health.
func (n *Naming) has(name string) bool {
	words := textutil.Words(name)
	if n.whole(name) || n.told(words) {
		return true
	}
	all := len(words) > 0
	var first strings.Builder
	for _, w := range words {
		all = all && n.words[w]
		r, _ := utf8.DecodeRuneInString(w)
		first.WriteRune(r)
	}
	if all || len(words) > 1 && n.words[first.String()] {
		return true
	}
	return len(words) == 1 && utf8.RuneCountInString(words[0]) >= wordLetters && isShort(name) &&
		strings.Contains(n.initials, words[0])
}

// whole tells whether the document has all of a name that is long enough to stand for itself.
func (n *Naming) whole(name string) bool {
	key := textutil.EntityKey(name)
	return utf8.RuneCountInString(key) > wordLetters && strings.Contains(n.key, key)
}

// told tells whether the document has a word that tells a name apart from others.
func (n *Naming) told(words []string) bool {
	leads := true
	for _, w := range words {
		if !suffixes[w] && (n.proper[trunk(w)] || leads && n.starts[trunk(w)]) {
			return true
		}
		leads = leads && suffixes[w]
	}
	return false
}

// isShort tells whether a name is written as initials are, all capitals.
func isShort(name string) bool {
	return strings.ToUpper(name) == name
}

// trunk is a word without the ending that many languages change, up to the length that is kept. A word that is too
// short to tell anything apart has none.
func trunk(w string) string {
	rs := []rune(w)
	if len(rs) < wordLetters {
		return "-"
	}
	if len(rs) > 5 {
		rs = rs[:len(rs)-2]
	}
	return string(rs[:min(len(rs), longStart)])
}

// NeverNamed is the doubt that a document never names the subject of a fact read in it.
func NeverNamed(name string) string {
	return doubtPrefix + "the document never names " + name
}
