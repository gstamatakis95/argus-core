// References in what was read. A name such as #incident-123 is one instance of a kind of thing: the word before its
// number says which kind, and it never becomes a class itself. A code made by a machine that nothing is said about,
// such as a trace id, is a value and no thing. Both are told from the names themselves, whatever the source is.

package extraction

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

const (
	// refMembers and refDocs are how many references a series needs, and in how many documents, before the word they
	// share is taken for a kind of thing that no source names.
	refMembers, refDocs = 3, 2
	// refWord is how long that word must be at least. Shorter ones are mostly abbreviations.
	refWord = 4
	// refDigits is how long a number must be before it alone tells which thing of a class is meant.
	refDigits = 3
)

// refSeries is what was seen of the references that share a word.
type refSeries struct {
	members, docs strset
	labels        strset
	plain         bool
}

// refTidier gives references their kind and turns idle codes into values.
type refTidier struct {
	known  func(word string) bool
	words  strset
	series map[string]*refSeries
	idle   strset
}

// tidyRefs settles the references in what was read from some documents. known tells which words name a class already.
func tidyRefs(dxs []*DocExtraction, known func(word string) bool) {
	t := &refTidier{known: known, words: strset{}, series: map[string]*refSeries{}, idle: strset{}}
	for _, dx := range dxs {
		dx.eachName(func(name, label string) { t.see(dx.DocID, name, label) })
	}
	for _, dx := range dxs {
		dx.relabel(t.kind)
	}
	t.findIdle(dxs)
	if len(t.idle) == 0 {
		return
	}
	for _, dx := range dxs {
		dx.asValues(t.idle)
	}
}

// eachName calls fn with every name of a document and the type word it is given there, "" for none.
func (dx *DocExtraction) eachName(fn func(name, label string)) {
	for _, m := range dx.Mentions {
		if !m.Pronoun {
			fn(m.Text, m.TypeLabel)
		}
	}
	for _, f := range dx.Facts {
		fn(f.Subject, f.SubjectType)
		if f.HasObject {
			fn(f.Object, f.ObjectType)
		}
	}
}

// relabel gives every name of a document the type word that kind finds for it.
func (dx *DocExtraction) relabel(kind func(name, label string) string) {
	for i, m := range dx.Mentions {
		if !m.Pronoun {
			dx.Mentions[i].TypeLabel = kind(m.Text, m.TypeLabel)
		}
	}
	for i, f := range dx.Facts {
		s, o := kind(f.Subject, f.SubjectType), f.ObjectType
		if f.HasObject {
			o = kind(f.Object, o)
		}
		if s != f.SubjectType || o != f.ObjectType {
			c := *f
			c.SubjectType, c.ObjectType = s, o
			dx.Facts[i] = &c
		}
	}
}

// of is the series of a word, added when it is new.
func (t *refTidier) of(word string) *refSeries {
	s := t.series[word]
	if s == nil {
		s = &refSeries{members: strset{}, docs: strset{}, labels: strset{}}
		t.series[word] = s
	}
	return s
}

// see notes one name and its type word.
func (t *refTidier) see(doc, name, label string) {
	if r, ok := textutil.ParseRef(name); ok && !r.Random && r.Word != "" {
		s := t.of(r.Word)
		s.members[textutil.EntityKey(name)], s.docs[doc] = true, true
		s.plain = s.plain || !r.Capitals
	}
	if label == "" {
		return
	}
	r, ok := textutil.ParseRef(label)
	switch {
	case !ok:
		t.words[textutil.NormLabel(label)] = true
	case textutil.EntityKey(label) != textutil.EntityKey(name) && r.Word != "":
		t.of(r.Word).labels[textutil.EntityKey(label)] = true
	}
}

// kind is the type word of a name: the one it was given, unless that is a reference itself, else the word before its
// number when that names a kind of thing.
func (t *refTidier) kind(name, label string) string {
	if label != "" {
		r, ok := textutil.ParseRef(label)
		same := textutil.EntityKey(label) == textutil.EntityKey(name)
		if !ok || t.known(label) || !same && len(t.of(r.Word).labels) < refMembers {
			return label
		}
		if w := t.word(r); w != "" {
			return w
		}
	}
	if r, ok := textutil.ParseRef(name); ok {
		return t.word(r)
	}
	return ""
}

// word is the kind of thing a reference names, "" when its words do not tell. A word that the sources use for a kind,
// or that a class has, is enough. Any other must be a plain word shared by several references.
func (t *refTidier) word(r textutil.Ref) string {
	if r.Random || r.Word == "" {
		return ""
	}
	last := r.Word[strings.LastIndex(r.Word, " ")+1:]
	for _, w := range []string{r.Word, last} {
		if t.words[textutil.NormLabel(w)] || t.known(w) {
			return w
		}
	}
	s := t.of(r.Word)
	if s.plain && utf8.RuneCountInString(r.Word) >= refWord && last == r.Word && len(s.members) >= refMembers &&
		len(s.docs) >= refDocs {
		return r.Word
	}
	return ""
}

// findIdle finds the type words that no class has, whose every name is a code made by a machine and about which no
// source says anything.
func (t *refTidier) findIdle(dxs []*DocExtraction) {
	speaks := strset{}
	for _, dx := range dxs {
		dx.eachName(func(name, label string) {
			if label == "" {
				return
			}
			if r, _ := textutil.ParseRef(name); r.Random {
				t.idle[label] = true
			} else {
				speaks[label] = true
			}
		})
		for _, f := range dx.Facts {
			speaks[f.SubjectType] = true
		}
	}
	for label := range t.idle {
		if speaks[label] || t.known(label) {
			delete(t.idle, label)
		}
	}
}

// asValues turns the names with some type words into values: their mentions lose the type, and a relation to one says
// it as text.
func (dx *DocExtraction) asValues(types strset) {
	for i, m := range dx.Mentions {
		if types[m.TypeLabel] {
			dx.Mentions[i].TypeLabel = ""
		}
	}
	for i, f := range dx.Facts {
		if f.HasObject && types[f.ObjectType] {
			c := *f
			c.Object, c.HasObject, c.ObjectType, c.Value, c.HasValue = "", false, "", f.Object, true
			c.Datatype = "string"
			dx.Facts[i] = &c
		}
	}
}

// refKey is what the references to one thing share however they are written: their numbers and codes. It is empty for a
// name that holds none.
func refKey(name string) string {
	r, _ := textutil.ParseRef(name)
	return strings.Join(r.Codes, "-")
}

// sameRef finds the one entity of a class that a reference means when it is written with another word: "INC-48213" and
// "#48213" are the incident known as "incident 48213". Two that would fit mean neither.
func (pp *population) sameRef(name, cls string) *pent {
	r, ok := textutil.ParseRef(name)
	if !ok || cls == "" || utf8.RuneCountInString(strings.Join(r.Codes, "")) < refDigits {
		return nil
	}
	var found *pent
	for _, e := range pp.refIx[refKey(name)] {
		if e.status != "active" || !pp.o.IsA(cls, e.class) && !pp.o.IsA(e.class, cls) {
			continue
		}
		w, _ := textutil.ParseRef(e.name)
		if !shortFor(w.Word, r.Word) && !shortFor(r.Word, w.Word) {
			continue
		}
		if found != nil {
			return nil
		}
		found = e
	}
	return found
}

// shortFor tells whether a word can be a short form of another: it starts with the same letter and leaves letters out,
// as "inc" does for "incident" and "tck" for "ticket". No word at all is short for any.
func shortFor(short, long string) bool {
	if short == "" {
		return true
	}
	s, l := []rune(short), []rune(long)
	if len(l) < len(s) || s[0] != l[0] {
		return false
	}
	at := 0
	for _, r := range l {
		if at < len(s) && r == s[at] {
			at++
		}
	}
	return at == len(s)
}

// nearKeys are the known names one edit away from a name. Numbers and codes are never an edit: a name with one is only
// compared with those that hold the same, which also spares a look at every other name.
func (pp *population) nearKeys(name, k string) []*pent {
	var near []*pent
	add := func(kk string, es []*pent) {
		if edit1(kk, k) {
			near = append(near, es...)
		}
	}
	if ref := refKey(name); ref != "" {
		for _, e := range pp.refIx[ref] {
			add(textutil.EntityKey(e.name), []*pent{e})
		}
		return near
	}
	for _, kk := range pp.entKeys {
		add(kk, pp.entIx[kk])
	}
	return slices.DeleteFunc(near, func(e *pent) bool { return !textutil.SameCodes(name, e.name) })
}
