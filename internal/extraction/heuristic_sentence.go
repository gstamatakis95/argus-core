// One sentence, read by the rules: type hints, entity mentions with their typing evidence, a subject pronoun,
// the assertion status, attributes (possessive, prepositional, verb + literal) and relations between consecutive
// entities.

package extraction

import (
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// ent is an entity span in a sentence: [start, end) is the name, [bs, ae) the name with its type words.
type ent struct {
	text               string
	start, end, bs, ae int
	typ                string
	pron, poss         bool
}

// lit is a value read from the sentence: its text, datatype and end.
type lit struct {
	text, dtype string
	end         int
}

// sent is the state of one sentence's reading: s is what the patterns read, with plain apostrophes, and raw is the
// sentence as written.
type sent struct {
	r        *reader
	s, raw   string
	off      int
	speaker  string
	values   []knowledge.Literal
	ents     []*ent
	status   string
	facts    []*RawFact
	usedVals map[int]bool
	dead     map[int]bool
}

// sentence reads one sentence.
func (r *reader) sentence(s string, off int, speaker, role string) {
	if r.hint(s, off) {
		return
	}
	raw := s
	s = knowledge.Straight(s)
	st := &sent{r: r, s: s, raw: raw, off: off, speaker: speaker, values: findValues(s), usedVals: map[int]bool{},
		dead: map[int]bool{}}
	st.names()
	st.pronoun(role)
	sort.SliceStable(st.ents, func(i, j int) bool { return st.ents[i].start < st.ents[j].start })
	cue := hedgeRx.blank(s)
	switch {
	case reqRx.search(cue) != nil:
		st.status = "requested"
	case hypRx.search(cue) != nil, negRx.search(cue) != nil && asks(s):
		st.status = "hypothetical"
	case negRx.search(cue) != nil:
		st.status = "negated"
	default:
		st.status = "asserted"
	}
	st.attributes()
	live := st.live()
	st.verbAttributes(live)
	st.relations(live)
	st.remember(live)
	r.out.Facts = append(r.out.Facts, st.facts...)
	for i, x := range st.ents {
		if st.dead[i] {
			continue
		}
		m := Mention{Text: x.text, Start: off + x.start, End: off + x.end, TypeLabel: x.typ, Pronoun: x.pron}
		if x.pron {
			m.RefersTo = x.text
		}
		r.out.Mentions = append(r.out.Mentions, m)
	}
}

// asks tells whether a sentence is a question. One with a denial in it denies nothing.
func asks(s string) bool {
	return strings.HasSuffix(strings.TrimRight(s, " \"')"), "?")
}

// hint records a subclass or synonym statement, true when the sentence is one.
func (r *reader) hint(s string, off int) bool {
	for _, h := range []struct {
		re   *rx
		kind string
	}{{isaRx, "subclass"}, {isaPlRx, "subclass"}, {synRx, "synonym"}, {syn2Rx, "synonym"}} {
		m := h.re.search(s)
		if alsoSub := h.kind == "subclass" && m != nil && strings.Contains(m.text(), "also"); m != nil && !alsoSub {
			r.out.Hints = append(r.out.Hints, TypeHint{Kind: h.kind, A: strings.ToLower(m.group(1)),
				B: strings.ToLower(m.group(2)), Quote: s, Start: off, End: off + utf8.RuneCountInString(s)})
			return true
		}
	}
	return false
}

// references finds the names that start with a small letter and hold a number, such as #incident-123, and those made of
// a known type word and a number, such as "order 1002". Their digits are no values.
func (st *sent) references() {
	for _, m := range refRx.finditer(st.s) {
		if m.has(1) && m.group(1) != "" && !st.r.lex[textutil.NormLabel(m.group(1))] {
			continue
		}
		x := &ent{text: m.text(), start: m.start(), end: m.end(), bs: m.start(), ae: m.end()}
		st.values = slices.DeleteFunc(st.values, func(v knowledge.Literal) bool {
			return x.start < v.End && v.Start < x.end
		})
		st.typeOf(x)
		st.ents = append(st.ents, x)
	}
}

// overlapsName tells whether a span overlaps a name found before.
func (st *sent) overlapsName(a, e int) bool {
	return slices.ContainsFunc(st.ents, func(x *ent) bool { return a < x.end && x.start < e })
}

// names finds the capitalised names that are not literals, with the type words around them.
func (st *sent) names() {
	s := st.s
	st.references()
	for _, m := range nameRx.finditer(s) {
		words, a := strings.Split(m.text(), " "), m.start()
		for len(words) > 0 && (common[words[0]] || (a == 0 && st.r.low[strings.ToLower(words[0])] && len(words) == 1)) {
			a += utf8.RuneCountInString(words[0]) + 1
			words = words[1:]
		}
		for len(words) > 0 && (words[len(words)-1] == "of" || words[len(words)-1] == "&") {
			words = words[:len(words)-1]
		}
		if len(words) == 0 {
			continue
		}
		text := strings.Join(words, " ")
		e := a + utf8.RuneCountInString(text)
		if st.overlapsValue(a, e) || st.overlapsName(a, e) {
			continue
		}
		x := &ent{text: text, start: a, end: e, bs: a, ae: e}
		st.typeOf(x)
		st.ents = append(st.ents, x)
	}
}

// overlapsValue tells whether a span overlaps a literal.
func (st *sent) overlapsValue(a, e int) bool {
	for _, v := range st.values {
		if a < v.End && v.Start < e {
			return true
		}
	}
	return false
}

// typeOf reads an entity's type from a determiner phrase before it, a type word after it or an apposition.
func (st *sent) typeOf(x *ent) {
	s, a, e := st.s, x.start, x.end
	if pm := prefixRx.search(upto(s, a)); pm != nil && !anyIn(strings.Fields(pm.group(2)), function) {
		x.typ, x.bs = strings.TrimSpace(pm.group(2)), pm.start()
		if isSpace(sl(s, pm.start(), pm.start()+1)) {
			x.bs++
		}
	}
	if am := afterRx.match(from(s, e)); am != nil {
		st.postfixType(x, am)
		if x.ae > e && theEndRx.search(upto(s, a)) != nil {
			x.bs = a - 4
		}
	}
	if cm := apposRx.match(from(s, e)); cm != nil && !function[strings.Fields(cm.group(1))[0]] {
		x.typ = cm.group(1)
	}
}

// postfixType reads a type word that follows a name: a known one, or a new one after "the <Name>".
func (st *sent) postfixType(x *ent, am *match) {
	s, e := st.s, x.end
	g1, g2 := am.group(1), am.group(2)
	two := ""
	if g2 != "" {
		two = g1 + " " + g2
	}
	afterTwo := sl(s, e+am.end(), e+am.end()+1)
	det := strings.ToLower(sl(s, max(0, x.bs-4), x.bs)) == "the " || theEndRx.search(upto(s, x.start)) != nil
	end1 := e + am.gend(1)
	switch {
	case two != "" && st.r.lex[textutil.NormLabel(two)]:
		x.typ, x.ae = two, e+am.end()
	case st.r.lex[textutil.NormLabel(g1)] && !function[g1]:
		x.typ, x.ae = g1, end1
	case det && x.typ == "" && !function[g1]:
		if two != "" && oneOf(afterTwo, ".", ",", "?", "") && !function[g2] {
			x.typ, x.ae = two, e+am.end()
		} else if oneOf(sl(s, end1, end1+1), ".", ",", "?", "'", "") {
			x.typ, x.ae = g1, end1
		}
	}
}

// oneOf tells whether s is one of the options.
func oneOf(s string, opts ...string) bool {
	return slices.Contains(opts, s)
}

// pronoun adds the subject pronoun before the first entity or value, resolved by speaker, company or recency.
func (st *sent) pronoun(role string) {
	first := utf8.RuneCountInString(st.s)
	for _, x := range st.ents {
		first = min(first, x.bs)
	}
	for _, v := range st.values {
		first = min(first, v.Start)
	}
	var pron *match
	head := upto(st.s, first)
	for _, m := range pronRx.finditer(head) {
		if !strings.Contains(sl(st.s, m.end(), first), ",") {
			pron = m
		}
	}
	if pron == nil {
		return
	}
	w := strings.ToLower(pron.group(1))
	ref := ""
	switch w {
	case "we", "our":
		if role != "internal" {
			ref = st.r.we[st.speaker]
		}
	case "i", "my":
		ref = st.speaker
	case "they", "their", "it", "its":
		ref = st.r.lastSubject
	}
	if ref != "" {
		st.ents = append(st.ents, &ent{text: ref, start: pron.start(), end: pron.end(), bs: pron.start(),
			ae: pron.end(), pron: true, poss: w == "our" || w == "my" || w == "their" || w == "its"})
	}
}

// valueAt reads the literal that starts at p: a found value, else the words up to the end of the clause.
func (st *sent) valueAt(p int) *lit {
	for i, v := range st.values {
		if v.Start == p {
			st.usedVals[i] = true
			return &lit{sl(st.raw, v.Start, v.End), v.Datatype, v.End}
		}
	}
	m := literalRx.match(from(st.s, p))
	if m == nil || function[strings.ToLower(m.group(1))] {
		return nil
	}
	for i, x := range st.ents {
		if x.start >= p && x.end <= p+m.end() {
			st.dead[i] = true
		}
	}
	return &lit{sl(st.raw, p, p+m.end()), "", p + m.end()}
}

// fact records one fact of the sentence.
func (st *sent) fact(subj *ent, pred string, obj *ent, val *lit, conf float64) {
	f := &RawFact{Subject: subj.text, SubjectType: subj.typ, Predicate: pred, Status: st.status, Quote: st.raw,
		Start: st.off, End: st.off + utf8.RuneCountInString(st.s), Speaker: st.speaker, Confidence: conf}
	if subj.pron {
		f.Confidence = conf - 0.15
	}
	if obj != nil {
		f.Object, f.HasObject, f.ObjectType = obj.text, true, obj.typ
	}
	if val != nil {
		f.Value, f.HasValue, f.Datatype = val.text, true, val.dtype
	}
	st.facts = append(st.facts, f)
}

// attributes reads "<E>'s <attr> is <value>", "our <attr> is <value>" and "the <attr> for <E> is <value>".
func (st *sent) attributes() {
	s := st.s
	for _, x := range st.ents {
		var pm *match
		switch {
		case !x.pron:
			pm = possRx.match(from(s, x.end))
		case x.poss:
			pm = spaceRx.match(from(s, x.end))
		}
		if pm != nil {
			rest := x.end + pm.end()
			if am := attrIsRx.match(from(s, rest)); am != nil {
				if v := st.valueAt(rest + am.end()); v != nil {
					st.fact(x, strings.TrimSpace(am.group(1)), nil, v, 0.85)
					continue
				}
			}
		}
		bm := prepRx.search(upto(s, x.bs))
		am2 := isWasRx.match(from(s, x.ae))
		if bm != nil && am2 != nil && !x.pron {
			if v := st.valueAt(x.ae + am2.end()); v != nil {
				st.fact(x, strings.TrimSpace(bm.group(1)), nil, v, 0.85)
			}
		}
	}
}

// live lists the entities that are not literal values.
func (st *sent) live() []*ent {
	var out []*ent
	for i, x := range st.ents {
		if !st.dead[i] {
			out = append(out, x)
		}
	}
	return out
}

// verbAttributes reads "<E> <connector> <literal>" with no entity in between.
func (st *sent) verbAttributes(live []*ent) {
	s := st.s
	for vi, v := range st.values {
		if st.usedVals[vi] {
			continue
		}
		subj := subjectBefore(live, v.Start)
		if subj == nil {
			continue
		}
		numeric := v.Datatype == "integer" || v.Datatype == "number"
		var unit *match
		if numeric {
			unit = unitRx.match(from(s, v.End))
		}
		pred := ""
		if unit != nil && !function[unit.group(1)] {
			pred = unit.group(1)
		} else {
			pred = cleanConnector(sl(s, subj.ae, v.Start))
		}
		if fn := unit == nil && numeric && function[pred]; pred != "" && !fn {
			st.fact(subj, pred, nil, &lit{sl(st.raw, v.Start, v.End), v.Datatype, v.End}, 0.8)
		}
	}
}

// subjectBefore is the last entity ending by start, or nil when there is none or another entity lies between it
// and start.
func subjectBefore(live []*ent, start int) *ent {
	var subj *ent
	for _, x := range live {
		if x.ae <= start {
			subj = x
		}
	}
	if subj == nil {
		return nil
	}
	for _, x := range live {
		if x != subj && x.bs >= subj.ae && x.ae <= start {
			return nil
		}
	}
	return subj
}

// relations reads a relation between each two consecutive entities from the words between them.
func (st *sent) relations(live []*ent) {
	s := st.s
	var prevSubj *ent
	prevPred := ""
	for i := 0; i+1 < len(live); i++ {
		x, y := live[i], live[i+1]
		if y.pron || st.valueBetween(x.ae, y.bs) {
			continue
		}
		raw := sl(s, x.ae, y.bs)
		if stopRx.search(raw) != nil {
			continue
		}
		if oneOf(strings.ToLower(strings.Trim(raw, " ,")), "and", "or", "", "and also", "as well as") &&
			prevSubj != nil {
			st.fact(prevSubj, prevPred, y, nil, 0.7)
			continue
		}
		pred := cleanConnector(raw)
		if pred == "" {
			continue
		}
		if i == 0 && st.status == "requested" {
			head := strings.TrimRightFunc(strings.ToLower(upto(s, x.bs)), unicode.IsSpace) + " "
			if vm := askVerbRx.search(head); vm != nil && !function[vm.group(1)] {
				pred = vm.group(1) + " " + pred
			}
		}
		st.fact(x, pred, y, nil, 0.85)
		prevSubj, prevPred = x, pred
	}
}

// valueBetween tells whether a literal starts in [a, b).
func (st *sent) valueBetween(a, b int) bool {
	for _, v := range st.values {
		if a <= v.Start && v.Start < b {
			return true
		}
	}
	return false
}

// remember keeps the sentence's subject for "they" and "it" in the next one.
func (st *sent) remember(live []*ent) {
	var subj0 *ent
	for _, x := range live {
		if !x.poss {
			subj0 = x
			break
		}
	}
	if subj0 == nil && len(live) > 0 {
		subj0 = live[0]
	}
	switch {
	case len(st.facts) > 0 && subj0 != nil:
		st.r.lastSubject = subj0.text
	case len(live) > 0 && !live[0].pron:
		st.r.lastSubject = live[0].text
	}
}
