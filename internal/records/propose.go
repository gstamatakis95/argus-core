// What argus proposes for a kind of record, from the names of its fields and from how their values come again. An
// object with a name or an id, such as host: {name, ip}, is a thing, and what stays the same for it is a fact about it.
// A field called severity or status, or one with a few values that come again and again, is a fact about the record.
// All else stays on the record. The rules are few on purpose: a graph with every field in it helps nobody, and every
// field can be filtered anyway.

package records

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	mostThings   = 6  // fields that name things
	mostFacts    = 8  // facts about the record
	mostAbout    = 3  // facts about each thing
	fewValues    = 12 // up to so many different values make a field one that sorts records
	longestName  = 80 // characters that the name of a thing has
	deepest      = 3  // objects that a field may lie in
	mostFactText = 60 // characters that the value of a fact has
)

// words is a set of lower-case words.
type words map[string]bool

// wordsOf makes a set of the words of a text.
func wordsOf(text string) words {
	out := words{}
	for w := range strings.FieldsSeq(text) {
		out[w] = true
	}
	return out
}

var (
	// naming are the names of the fields that say what an object is called, the best one first.
	naming = strings.Fields("name fullname displayname title hostname username login handle email label id key code " +
		"number uuid")
	// wrappers are objects that hold the fields of a record and are no things themselves.
	wrappers = wordsOf("data meta metadata attributes attrs details detail payload fields properties props source " +
		"body info labels context event record item result response request extra custom params")
	// things are the words for fields that name a thing with nothing but its name.
	things = wordsOf("host hostname machine server node instance device user username account login customer client " +
		"company organization organisation vendor supplier partner product application app service " +
		"component repository repo project team department owner assignee reporter author manager " +
		"employee contact rule policy cluster database city country office site location campaign " +
		"order contract invoice ticket")
	// persons are those of them that say which part a person plays.
	persons = wordsOf("owner assignee reporter author manager employee contact")
	// factual are the words for fields that people sort records by.
	factual = wordsOf("severity status state priority level type category class outcome result action environment " +
		"env region zone stage phase risk score verdict decision impact urgency reason tactic " +
		"technique plan tier amount total price currency version protocol method resolution")
	// setWords say nothing about what the records of a file are.
	setWords = wordsOf("export exports dump data all new records record list items item output out file files json " +
		"jsonl sample samples test latest full part batch upload db backup raw input final copy my the " +
		"of from")

	ending = regexp.MustCompile(`(?i)[ _-]?(name|id|key|code|number|uuid|login|email)$`)
	hash   = regexp.MustCompile(`^[0-9a-fA-F-]{16,}$`)
	link   = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://`)
	ip     = regexp.MustCompile(`^(\d{1,3}\.){3}\d{1,3}$|^[0-9a-fA-F:]+:[0-9a-fA-F:]+$`)
)

// split writes a name of the code kind as words: src_ip, srcIp and src-ip are all "src ip".
func split(name string) string {
	var b strings.Builder
	last := ' '
	for _, r := range name {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			r = ' '
		case unicode.IsUpper(r) && (unicode.IsLower(last) || unicode.IsDigit(last)):
			b.WriteRune(' ')
		}
		b.WriteRune(r)
		last = r
	}
	return strings.ToLower(strings.Join(strings.Fields(b.String()), " "))
}

// lastWord is the last word of a text.
func lastWord(s string) string { return s[strings.LastIndex(s, " ")+1:] }

// singular is a word for one of many.
func singular(w string) string {
	switch {
	case strings.HasSuffix(w, "ies") && len(w) > 4:
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "sses"), strings.HasSuffix(w, "xes"), strings.HasSuffix(w, "ches"),
		strings.HasSuffix(w, "shes"):
		return w[:len(w)-2]
	case strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") &&
		!strings.HasSuffix(w, "is") && len(w) > 3:
		return w[:len(w)-1]
	}
	return w
}

// className is words as the name of a class: the last one in the singular, the first letter large.
func className(s string) string {
	if s == "" {
		return ""
	}
	last := lastWord(s)
	s = s[:len(s)-len(last)] + singular(last)
	if last == "ip" {
		return "IP address"
	}
	r, n := utf8.DecodeRuneInString(s)
	return fitting(string(unicode.ToUpper(r)) + s[n:])
}

// kindNames are what the records could be called, the best one first: what their file or source is called, then a type
// that they all have.
func (v *view) kindNames() []string {
	var out []string
	from := ""
	if len(v.some) > 0 {
		from = store.Str(v.some[0], "source_ref")
	}
	if name := setName(from); name != "" {
		out = append(out, name)
	}
	for _, path := range []string{"record_type", "event_type", "object_type", "doc_type", "type", "kind", "@type",
		"object", "event.type", "event.kind"} {
		f := v.fields[path]
		if f == nil || f.in < v.n || len(f.values) != 1 {
			continue
		}
		for value := range f.values {
			if s := split(value); s != "" && len(s) <= mostFactText && !hash.MatchString(value) {
				out = append(out, className(s))
			}
		}
	}
	return append(out, "Record")
}

// setName is what the reference of a source says its records are: alerts for upload:alerts-2026-12.json#12 and for
// alerts/12. It is empty when the reference says nothing.
func setName(ref string) string {
	ref = strings.TrimPrefix(ref, "upload:")
	ref, _, cut := strings.Cut(ref, "#")
	if !cut {
		at := strings.LastIndex(ref, "/")
		if at < 0 {
			return ""
		}
		ref = ref[:at]
	}
	ref = ref[strings.LastIndex(ref, "/")+1:]
	if at := strings.Index(ref, "."); at > 0 {
		ref = ref[:at]
	}
	var said []string
	for w := range strings.FieldsSeq(split(ref)) {
		if !setWords[w] && !strings.ContainsFunc(w, unicode.IsDigit) && utf8.RuneCountInString(w) > 1 {
			said = append(said, w)
		}
	}
	return className(strings.Join(said[:min(3, len(said))], " "))
}

// freeName is the first name that no kind has, else the first one with a number.
func freeName(names []string, ks []*kind) string {
	taken := func(name string) bool {
		return slices.ContainsFunc(ks, func(k *kind) bool { return strings.EqualFold(k.name, name) })
	}
	for _, n := range names {
		if !taken(n) {
			return n
		}
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s %d", names[0], i); !taken(n) {
			return n
		}
	}
}

// nameField is the field that says what a record is called, empty when its title does.
func (v *view) nameField() string {
	for _, path := range []string{"title", "name", "subject", "summary", "headline"} {
		if f := v.fields[path]; f != nil && 2*f.in >= v.n {
			return path
		}
	}
	return ""
}

// rules are the rules that argus proposes.
func (v *view) rules() []Rule {
	out := v.thingRules()
	for _, t := range slices.Clone(out) {
		out = append(out, v.aboutRules(t, out)...)
	}
	return append(out, v.factRules(out)...)
}

// taken tells whether a field has a rule.
func taken(rs []Rule, path string) bool {
	return slices.ContainsFunc(rs, func(r Rule) bool { return r.Field == path })
}

// candidate is a field that could name a thing, with the class it would have.
type candidate struct {
	f     *seen
	class string
	of    string // what is named: the object, or the field itself
	rank  int    // of the name among those of the same thing, the smallest one is best
}

// thingRules finds the fields that name things.
func (v *view) thingRules() []Rule {
	best := map[string]candidate{}
	var order []string
	for _, f := range v.sorted() {
		c, ok := v.names(f)
		if !ok {
			continue
		}
		was, there := best[c.of]
		if !there {
			order = append(order, c.of)
		}
		if !there || c.rank < was.rank && 2*f.in >= was.f.in {
			best[c.of] = c
		}
	}
	order = slices.DeleteFunc(order, func(of string) bool { return v.part(best, of) })
	slices.SortStableFunc(order, func(a, b string) int {
		x, y := best[a], best[b]
		return cmp.Or(cmp.Compare(y.f.in, x.f.in), cmp.Compare(y.f.repeats(), x.f.repeats()))
	})
	var out []Rule
	for _, of := range order[:min(len(order), mostThings)] {
		c := best[of]
		out = append(out, Rule{Field: c.f.path, Goes: thing, Name: c.class})
	}
	return out
}

// part tells whether a candidate lies in the object of another one and is always the same for it, such as the system of
// a host. It says something about that thing then and is none of its own.
func (v *view) part(best map[string]candidate, of string) bool {
	path := best[of].f.path
	for other, c := range best {
		if other != of && record.Parent(c.f.path) == other && strings.HasPrefix(path, other+".") &&
			v.settled(c.f.path, path) {
			return true
		}
	}
	return false
}

// names tells whether a field names a thing, and which.
func (v *view) names(f *seen) (candidate, bool) {
	s := f.shape()
	if f.in < 2 || depth(f.path) > deepest || f.words > 6 || s != pb.Shape_SHAPE_TEXT && s != pb.Shape_SHAPE_NUMBER {
		return candidate{}, false
	}
	last, object := split(record.Last(f.path)), split(record.Last(record.Parent(f.path)))
	if at := slices.Index(naming, strings.ReplaceAll(last, " ", "")); at >= 0 && object != "" && !wrappers[object] {
		return candidate{f: f, rank: at, of: record.Parent(f.path), class: className(object)}, f.fits() &&
			(s != pb.Shape_SHAPE_NUMBER || strings.HasSuffix(last, "id") || last == "number")
	}
	return f.named(last)
}

// named tells whether a field outside the object of a thing names one by its own name, such as hostname, src_ip or
// customer_id.
func (f *seen) named(last string) (candidate, bool) {
	c := candidate{f: f}
	word, stem := lastWord(last), strings.TrimSpace(ending.ReplaceAllString(last, ""))
	switch {
	case things[last] || things[word]:
		c.of, c.class = f.path, className(word)
	case word == "ip" && f.are(ip):
		c.of, c.class = f.path, "IP address"
	case stem != last && things[lastWord(stem)]:
		c.of, c.class = strings.TrimSuffix(f.path, record.Last(f.path))+stem, className(lastWord(stem))
		c.rank = slices.Index(naming, lastWord(last))
	default:
		return c, false
	}
	if persons[strings.ToLower(c.class)] {
		c.class = "Person"
	}
	return c, f.fits()
}

// fits tells whether the values could be names: short ones that are no addresses of pages and no hashes.
func (f *seen) fits() bool {
	for v := range f.values {
		if utf8.RuneCountInString(v) > longestName || link.MatchString(v) {
			return false
		}
	}
	return !f.are(hash) || f.repeats() >= 2
}

// are tells whether every value has a form.
func (f *seen) are(form *regexp.Regexp) bool {
	for v := range f.values {
		if !form.MatchString(v) {
			return false
		}
	}
	return len(f.values) > 0
}

// aboutRules finds what the object of a thing says about it: the fields in it that have the same value
// whenever the thing comes again.
func (v *view) aboutRules(t Rule, have []Rule) []Rule {
	object := record.Parent(t.Field)
	if object == "" || wrappers[split(record.Last(object))] || strings.Contains(t.Field, "[]") {
		return nil
	}
	var out []Rule
	for _, f := range v.sorted() {
		if len(out) == mostAbout {
			break
		}
		if !f.called() || !strings.HasPrefix(f.path, object+".") || taken(have, f.path) ||
			2*f.in < v.fields[t.Field].in || !f.short() ||
			f.listed || f.shape() == pb.Shape_SHAPE_DATE || !v.settled(t.Field, f.path) {
			continue
		}
		out = append(out, Rule{Field: f.path, Goes: fact, Name: aboutName(f.path[len(object)+1:]), About: t.Field,
			Range: f.datatype()})
	}
	return out
}

// aboutName is what a fact about a thing is called, by its path in the object of the thing: os for os.name.
func aboutName(path string) string {
	name := split(path)
	if short := strings.TrimSuffix(name, " name"); strings.Contains(path, ".") {
		return fitting(short)
	}
	return fitting(name)
}

// fitting is a name cut to the length that names may have.
func fitting(name string) string {
	if r := []rune(name); len(r) > mostLetters {
		return strings.TrimSpace(string(r[:mostLetters]))
	}
	return name
}

// settled tells whether a field has one value for each value of another one, and some of those come again, so that it
// is not by chance.
func (v *view) settled(name, path string) bool {
	of, again := map[string]string{}, false
	for _, r := range v.some {
		fields := store.Map(r, "fields")
		names, values := loose.Strings(fields[name]), loose.Strings(fields[path])
		if len(names) != 1 || len(values) != 1 {
			continue
		}
		was, there := of[names[0]]
		if there && was != values[0] {
			return false
		}
		again = again || there
		of[names[0]] = values[0]
	}
	return again
}

// short tells whether the values are short enough for facts.
func (f *seen) short() bool {
	for v := range f.values {
		if utf8.RuneCountInString(v) > mostFactText || link.MatchString(v) {
			return false
		}
	}
	return f.shape() != pb.Shape_SHAPE_PROSE && !f.are(hash)
}

// datatype is the range of the property that the values are facts of.
func (f *seen) datatype() string {
	switch f.shape() {
	case pb.Shape_SHAPE_NUMBER:
		return "number"
	case pb.Shape_SHAPE_DATE:
		return "date"
	case pb.Shape_SHAPE_YES_NO:
		return "boolean"
	}
	return "string"
}

// factRules finds the facts about the record itself.
func (v *view) factRules(have []Rule) []Rule {
	var known, sorting []Rule
	for _, f := range v.sorted() {
		if !f.called() || taken(have, f.path) || 5*f.in < v.n || f.in < 2 || depth(f.path) > deepest || !f.short() ||
			f.shape() == pb.Shape_SHAPE_DATE || v.belongs(have, f.path) {
			continue
		}
		r := Rule{Field: f.path, Goes: fact, Name: factName(f.path), Range: f.datatype()}
		if slices.ContainsFunc(slices.Concat(known, sorting), func(o Rule) bool { return o.Name == r.Name }) {
			continue
		}
		switch {
		case factual[lastWord(split(record.Last(f.path)))]:
			known = append(known, r)
		case f.sorts(v.n):
			sorting = append(sorting, r)
		}
	}
	out := slices.Concat(known, sorting)
	return out[:min(len(out), mostFacts)]
}

// sorts tells whether people could sort records by the field: it has a few values that come again and again.
func (f *seen) sorts(n int) bool {
	s := f.shape()
	return n >= 10 && 2*f.in >= n && len(f.values) >= 2 && len(f.values) <= fewValues && f.repeats() >= 5 &&
		depth(f.path) <= 1 && (s == pb.Shape_SHAPE_TEXT || s == pb.Shape_SHAPE_YES_NO)
}

// belongs tells whether a field lies in the object of a thing, so that it is not about the record.
func (*view) belongs(have []Rule, path string) bool {
	return slices.ContainsFunc(have, func(r Rule) bool {
		object := record.Parent(r.Field)
		return r.Thing() && object != "" && !wrappers[split(record.Last(object))] && strings.HasPrefix(path, object+".")
	})
}

// called tells whether the name of a field has a letter or a digit, which what it says needs to be called something.
func (f *seen) called() bool { return split(record.Last(f.path)) != "" }

// factName is what a fact is called: the name of its field, with that of its object in front unless that only wraps
// the record.
func factName(path string) string {
	path = strings.TrimSuffix(path, "[]")
	name, object := split(record.Last(path)), split(record.Last(record.Parent(path)))
	if object != "" && !wrappers[object] {
		name = object + " " + name
	}
	return fitting(name)
}

// linkName is what the link from a record to a thing is called: the words of the field without the part that only says
// that it is a name.
func linkName(path string) string {
	path = strings.TrimSuffix(path, "[]")
	last := split(record.Last(path))
	stem := strings.TrimSpace(ending.ReplaceAllString(last, ""))
	parent := record.Parent(path)
	if parent != "" && (stem == "" || slices.Contains(naming, strings.ReplaceAll(last, " ", ""))) {
		return factName(parent)
	}
	return factName(strings.TrimSuffix(path, record.Last(path)) + cmp.Or(stem, last))
}
