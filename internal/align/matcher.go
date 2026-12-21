// The offline matcher: which standard term a learned class or property corresponds to, how, and how surely.
//
// For a learned element e and a standard term t four signals in [0, 1] are computed: name (agreement of the
// normalised names, IDF-weighted token overlap, a trigram fallback for spelling variants), meaning (IDF-weighted
// cosine of the definitions and whether one definition names the other term), structure (whether parent, domain
// and range agree with what was matched for them) and head (the name of t is the head of the name of e). They are
// combined as raw = (0.62 N + 0.38 meaning) guard + 0.24 (structure - 0.5), N = max(name, 0.8 head), guard =
// 0.7 + 0.3 min(1, meaning / 0.3), and confidence is a logistic function of raw fitted on the labelled set.
// Nothing here calls a model service.

package align

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// Relations are the SKOS mapping relations, in the order the screen lists them.
var Relations = []string{"exactMatch", "closeMatch", "broadMatch", "narrowMatch", "relatedMatch"}

// SuggestAt is the confidence under which a candidate is kept as an alternative but not put forward.
const SuggestAt = 0.5

// stop are the words left out of definitions.
var stop = setOf(strings.Fields(`a an the of or and to in on for with by as at from that which who whom whose is are
was were be been being it its this these those such some any each other not no can may might must shall should will
would e g i etc used use one two more most also than then there their they them he she his her we us our you your
into about over under between within per via has have had do does did so if but when where what how thing things
something someone anyone relate relates kind type form given certain specific particular either both`))

// datatypeRanges are the standard terms a data property's range fits.
var datatypeRanges = map[string]map[string]bool{
	"string": setOf([]string{"schema:Text", "schema:URL", "schema:CssSelectorType", "schema:XPathType",
		"schema:PronounceableText"}),
	"enum": setOf([]string{"schema:Text", "schema:Enumeration", "schema:DefinedTerm"}),
	"date": setOf([]string{"schema:Date", "schema:DateTime"}),
	"money": setOf([]string{"schema:MonetaryAmount", "schema:Number", "schema:PriceSpecification",
		"fibo-fnd-acc-cur:MonetaryAmount", "fibo-fnd-acc-cur:AmountOfMoney", "fibo-fnd-acc-cur:MonetaryPrice"}),
	"number":  setOf([]string{"schema:Number", "schema:Float", "schema:QuantitativeValue"}),
	"integer": setOf([]string{"schema:Integer", "schema:Number", "schema:QuantitativeValue"}),
	"boolean": setOf([]string{"schema:Boolean"}),
}

// schemaDatatypes are the schema.org classes that are datatypes, never matched as classes.
var schemaDatatypes = setOf([]string{"schema:Text", "schema:URL", "schema:Number", "schema:Integer", "schema:Float",
	"schema:Boolean", "schema:Date", "schema:DateTime", "schema:Time", "schema:CssSelectorType", "schema:XPathType",
	"schema:PronounceableText", "schema:DataType"})

// cal is the logistic calibration of the raw score without a sentence embedder.
var cal = [2]float64{6.35, -2.68}

var (
	hasIsRe   = regexp.MustCompile(`^(has|is) `)
	articleRe = regexp.MustCompile(`^(a|an|the) `)
)

// setOf makes a set of strings.
func setOf(xs []string) map[string]bool {
	out := make(map[string]bool, len(xs))
	for _, x := range xs {
		out[x] = true
	}
	return out
}

// counter is a Counter that keeps insertion order, as Python's does.
type counter struct {
	keys []string
	n    map[string]int
}

// newCounter counts words in order of first appearance.
func newCounter(ws []string) *counter {
	c := &counter{n: map[string]int{}}
	for _, w := range ws {
		if _, ok := c.n[w]; !ok {
			c.keys = append(c.keys, w)
		}
		c.n[w]++
	}
	return c
}

// content returns the content words of a text, singularised.
func content(text string) []string {
	var out []string
	for _, t := range textutil.Tokens(text) {
		if !stop[t] && len(t) > 1 && !allDigits(t) {
			out = append(out, textutil.Singular(t))
		}
	}
	return out
}

// allDigits tells whether a token is a number.
func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// trigrams returns the set of three-character substrings.
func trigrams(s string) map[string]bool {
	r := []rune(s)
	out := map[string]bool{}
	for i := 0; i+3 <= len(r); i++ {
		out[string(r[i:i+3])] = true
	}
	return out
}

// trigramDice is the Dice coefficient of the character trigrams of two strings.
func trigramDice(a, b string) float64 {
	ga, gb := trigrams(a), trigrams(b)
	if len(ga) == 0 || len(gb) == 0 {
		return 0
	}
	n := 0
	for g := range ga {
		if gb[g] {
			n++
		}
	}
	return 2 * float64(n) / float64(len(ga)+len(gb))
}

// Signals are the named scores of a candidate, in the order Python writes them.
type Signals struct {
	Keys []string
	Vals map[string]float64
}

// set sets a signal, appending its name the first time.
func (s *Signals) set(k string, v float64) {
	if s.Vals == nil {
		s.Vals = map[string]float64{}
	}
	if _, ok := s.Vals[k]; !ok {
		s.Keys = append(s.Keys, k)
	}
	s.Vals[k] = v
}

// Get returns a signal, zero when absent.
func (s Signals) Get(k string) float64 {
	return s.Vals[k]
}

// Candidate is one standard term put up for a learned element.
type Candidate struct {
	Term       *Term
	Confidence float64
	Relation   string
	Signals    Signals
	Why        []string
	Raw        float64
}

// Embedder is the optional sentence embedder. The Go build has none, so the matcher runs on names, glosses and
// structure alone; Name is what the state records.
type Embedder struct {
	Name string
}

// NewEmbedder reads the align.embedder setting. none, off, empty and auto (which falls back silently when no
// embedder is installed) give the lexical matcher; a named model cannot be loaded in this build.
func NewEmbedder(spec string) (Embedder, error) {
	if strings.HasPrefix(spec, "m2v:") || strings.HasPrefix(spec, "st:") {
		return Embedder{}, fmt.Errorf("cannot load the alignment embedder '%s': sentence embedders are not "+
			"available in the Go build", spec)
	}
	return Embedder{Name: "none"}, nil
}

// Index is everything precomputed about the vocabularies: names, gloss vectors, IDF and inverted indexes.
type Index struct {
	Vocabs     *Registry
	Embedder   Embedder
	terms      []*Term
	names      [][]string
	nameTokens []map[string]bool
	gloss      []*counter
	idf        map[string]float64
	idfDef     float64
	gnorm      []float64
	byName     map[string][]int
	byToken    map[string][]int
	byGloss    map[string][]int
	propsOf    map[string]map[string]bool
}

// termNames returns the normalised names of a term, label first.
func termNames(t *Term) []string {
	names := []string{textutil.NormLabel(t.Label)}
	for _, a := range t.Alt {
		names = append(names, textutil.NormLabel(a))
	}
	local := textutil.NormLabel(t.ID[strings.Index(t.ID, ":")+1:])
	if local != "" && !contains(names, local) {
		names = append(names, local)
	}
	if t.Kind == "property" {
		for _, nm := range append([]string(nil), names...) {
			bare := hasIsRe.ReplaceAllString(nm, "")
			if bare != nm && !contains(names, bare) {
				names = append(names, bare)
			}
		}
	}
	out := names[:0:0]
	for _, n := range names {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

// contains tells whether a list holds a value.
func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// NewIndex precomputes the index of a set of vocabularies.
func NewIndex(vocabs *Registry, emb Embedder) *Index {
	ix := &Index{Vocabs: vocabs, Embedder: emb, byName: map[string][]int{}, byToken: map[string][]int{},
		byGloss: map[string][]int{}, propsOf: map[string]map[string]bool{}}
	df := map[string]int{}
	for _, v := range vocabs.List() {
		for _, t := range v.List() {
			if t.Kind == "class" && schemaDatatypes[t.ID] {
				continue
			}
			ix.terms = append(ix.terms, t)
			names := termNames(t)
			ix.names = append(ix.names, names)
			toks := map[string]bool{}
			if len(names) > 0 {
				toks = setOf(strings.Fields(names[0]))
			}
			ix.nameTokens = append(ix.nameTokens, toks)
			g := newCounter(content(t.Comment))
			ix.gloss = append(ix.gloss, g)
			seen := map[string]bool{}
			for _, w := range g.keys {
				seen[w] = true
			}
			for w := range toks {
				seen[w] = true
			}
			for w := range seen {
				df[w]++
			}
		}
	}
	ix.finish(df)
	return ix
}

// finish computes IDF, gloss norms and the inverted indexes.
func (ix *Index) finish(df map[string]int) {
	n := float64(len(ix.terms))
	ix.idfDef = math.Log(1 + n)
	ix.idf = make(map[string]float64, len(df))
	for w, c := range df {
		ix.idf[w] = math.Log(1 + n/float64(c))
	}
	for i, t := range ix.terms {
		g := ix.gloss[i]
		s := 0.0
		for _, w := range g.keys {
			x := float64(g.n[w]) * ix.idfOf(w)
			s += x * x
		}
		ix.gnorm = append(ix.gnorm, orOne(math.Sqrt(s)))
		for _, nm := range ix.names[i] {
			ix.byName[nm] = append(ix.byName[nm], i)
			for _, w := range strings.Fields(nm) {
				ix.byToken[w] = append(ix.byToken[w], i)
			}
		}
		for _, w := range g.keys {
			ix.byGloss[w] = append(ix.byGloss[w], i)
		}
		if t.Kind == "property" {
			for _, d := range t.Domains {
				if ix.propsOf[d] == nil {
					ix.propsOf[d] = map[string]bool{}
				}
				for _, nm := range ix.names[i] {
					ix.propsOf[d][nm] = true
				}
			}
		}
	}
}

// orOne is Python's `x or 1.0`.
func orOne(x float64) float64 {
	if x == 0 {
		return 1
	}
	return x
}

// idfOf is the IDF of a word, the default for unseen words.
func (ix *Index) idfOf(w string) float64 {
	if v, ok := ix.idf[w]; ok {
		return v
	}
	return ix.idfDef
}

// w is the summed IDF of a set of words.
func (ix *Index) w(toks map[string]bool) float64 {
	keys := make([]string, 0, len(toks))
	for t := range toks {
		keys = append(keys, t)
	}
	sort.Strings(keys)
	s := 0.0
	for _, t := range keys {
		s += ix.idfOf(t)
	}
	return s
}

// ancestors returns up to 40 ancestors of a standard term.
func (ix *Index) ancestors(tid string) []string {
	t := ix.Vocabs.Find(tid)
	if t == nil {
		return nil
	}
	return ix.Vocabs.ByID[t.Vocab].Ancestors(tid, 40)
}

var (
	indexMu  sync.Mutex
	indexKey string
	indexVal *Index
)

// GetIndex returns the index of every known vocabulary for an embedder setting, built once per change.
func GetIndex(embedder string) (*Index, error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	emb, err := NewEmbedder(embedder)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%p|%s", reg, emb.Name)
	indexMu.Lock()
	defer indexMu.Unlock()
	if indexVal == nil || indexKey != key {
		indexVal, indexKey = NewIndex(reg, emb), key
	}
	return indexVal, nil
}

// pname is one name of a learned element: the normalised name, its weight and its source (label or alias).
type pname struct {
	name   string
	weight float64
	src    string
}

// Profile is what the matcher knows about one learned element.
type Profile struct {
	ID        string
	Kind      string
	names     []pname
	gloss     *counter
	context   map[string]bool
	Parent    string
	Domain    string
	Range     string
	PKind     string
	propNames []map[string]bool
}

// definitionOf drops the placeholder definition the heuristic backend writes.
func definitionOf(d string) string {
	if strings.HasPrefix(strings.ToLower(d), "relates things as in") {
		return ""
	}
	return d
}

// aliasIsInverse tells whether a normalised alias is the name of the inverse (written ~name).
func aliasIsInverse(aliases []string, alias string) bool {
	for _, a := range aliases {
		if strings.HasPrefix(a, "~") && textutil.NormLabel(a[1:]) == alias {
			return true
		}
	}
	return false
}

// profileNames returns the names of an element: its label, then its aliases at a discount.
func profileNames(label string, aliases []string) []pname {
	names := []pname{{textutil.NormLabel(label), 1.0, "label"}}
	for _, a := range aliases {
		a = articleRe.ReplaceAllString(textutil.NormLabel(strings.TrimLeft(a, "~")), "")
		if a == "" || aliasIsInverse(aliases, a) {
			continue
		}
		dup := false
		for _, n := range names {
			dup = dup || n.name == a
		}
		if !dup {
			names = append(names, pname{a, 0.92, "alias"})
		}
	}
	return names
}

// addContent adds the content words of a text to a set.
func addContent(set map[string]bool, text string) {
	for _, w := range content(text) {
		set[w] = true
	}
}

// NewProfile reads what the matcher needs of a class or property.
func NewProfile(o *registry.Ontology, el registry.Element) *Profile {
	var label, def string
	var aliases []string
	c, isClass := el.(*registry.ClassDef)
	p, _ := el.(*registry.PropertyDef)
	if isClass {
		label, def, aliases = c.Label, c.Definition, c.Aliases
	} else {
		label, def, aliases = p.Label, p.Definition, p.Aliases
	}
	pr := &Profile{names: profileNames(label, aliases), gloss: newCounter(content(definitionOf(def))),
		context: map[string]bool{}}
	for _, w := range pr.gloss.keys {
		pr.context[w] = true
	}
	for _, n := range pr.names {
		for _, w := range strings.Fields(n.name) {
			pr.context[w] = true
		}
	}
	if isClass {
		pr.ID, pr.Kind, pr.Parent = c.ID, "class", deref(c.Parent)
		if pc, ok := o.Classes[pr.Parent]; ok {
			addContent(pr.context, pc.Label)
		}
		pr.propNames = classPropNames(o, c.ID)
		return pr
	}
	pr.ID, pr.Kind, pr.Domain, pr.Range, pr.PKind = p.ID, "property", p.Domain, p.Range, p.Kind
	for _, cid := range []string{p.Domain, objectRange(p)} {
		if cc, ok := o.Classes[cid]; ok && cid != "" {
			addContent(pr.context, cc.Label)
		}
	}
	return pr
}

// objectRange is the range class of an object property, empty for a data property.
func objectRange(p *registry.PropertyDef) string {
	if p.Kind == "object" {
		return p.Range
	}
	return ""
}

// classPropNames returns the names of each property declared on a class or below it.
func classPropNames(o *registry.Ontology, id string) []map[string]bool {
	family := setOf(append(o.Descendants(id), id))
	var out []map[string]bool
	for _, p := range o.ActiveProperties("") {
		if !family[p.Domain] {
			continue
		}
		names := map[string]bool{textutil.NormLabel(p.Label): true}
		for _, a := range p.Aliases {
			if !strings.HasPrefix(a, "~") {
				names[articleRe.ReplaceAllString(textutil.NormLabel(a), "")] = true
			}
		}
		out = append(out, names)
	}
	return out
}

// deref reads an optional string.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// ByVocab is the ranked candidates of one element per vocabulary, vocabularies in the order first seen.
type ByVocab struct {
	Order []string
	Cands map[string][]*Candidate
}

// Get returns the candidates of a vocabulary.
func (b *ByVocab) Get(vid string) []*Candidate {
	return b.Cands[vid]
}

// put sets the candidates of a vocabulary.
func (b *ByVocab) put(vid string, cs []*Candidate) {
	if b.Cands == nil {
		b.Cands = map[string][]*Candidate{}
	}
	if _, ok := b.Cands[vid]; !ok {
		b.Order = append(b.Order, vid)
	}
	b.Cands[vid] = cs
}

// Matcher matches the elements of one ontology against the index.
type Matcher struct {
	o         *registry.Ontology
	ix        *Index
	TopK      int
	vocabIDs  map[string]bool
	classBest map[string]map[string][]string
	conf      map[[2]string]float64
	lead      map[[2]string]float64
}

// NewMatcher makes a matcher; vocabs limits it to some vocabularies (all when empty).
func NewMatcher(o *registry.Ontology, ix *Index, vocabs []string, topK int) *Matcher {
	if len(vocabs) == 0 {
		vocabs = ix.Vocabs.Order
	}
	ids := map[string]bool{}
	for _, v := range vocabs {
		if _, ok := ix.Vocabs.ByID[v]; ok {
			ids[v] = true
		}
	}
	return &Matcher{o: o, ix: ix, TopK: topK, vocabIDs: ids, classBest: map[string]map[string][]string{},
		conf: map[[2]string]float64{}, lead: map[[2]string]float64{}}
}

// nameMatch is the outcome of the name signal.
type nameMatch struct {
	score, head float64
	how, via    string
}

// overlap scores two names that are not equal: shared words weighted by IDF, with a head-noun check.
func (m *Matcher) overlap(p *Profile, nm pname, tn string, head float64) (float64, float64) {
	ix := m.ix
	ltoks, ttoks := strings.Fields(nm.name), strings.Fields(tn)
	lset, tset := setOf(ltoks), setOf(ttoks)
	common, backed, union, extra := map[string]bool{}, map[string]bool{}, map[string]bool{}, false
	for w := range lset {
		union[w] = true
		if tset[w] {
			common[w] = true
		}
	}
	for w := range tset {
		union[w] = true
		if !lset[w] && p.context[w] {
			backed[w] = true
		} else if !lset[w] {
			extra = true
		}
	}
	if len(common) == 0 {
		return 0, head
	}
	s := (ix.w(common) + 0.8*ix.w(backed)) / ix.w(union)
	sameHead := ttoks[len(ttoks)-1] == ltoks[len(ltoks)-1]
	if !sameHead {
		s *= 0.6
	} else if extra {
		s *= 0.75
	}
	if len(common) == len(tset) && len(tset) < len(lset) && sameHead {
		head = math.Max(head, nm.weight*(0.6+0.4*ix.w(tset)/ix.w(lset)))
	}
	return s, head
}

// name computes the name and head signals of a term for an element.
func (m *Matcher) name(p *Profile, i int) nameMatch {
	var out nameMatch
	for _, nm := range p.names {
		for _, tn := range m.ix.names[i] {
			var s float64
			h := "overlap"
			switch {
			case tn == nm.name:
				s, h = 1.0, "equal"
			default:
				s, out.head = m.overlap(p, nm, tn, out.head)
				if s == 0 && !sharesWord(nm.name, tn) && len([]rune(nm.name)) > 5 && len([]rune(tn)) > 5 {
					if d := trigramDice(nm.name, tn); d >= 0.72 {
						s, h = 0.9*d, "spelling"
					}
				}
			}
			if s*nm.weight > out.score {
				out.score, out.how, out.via = s*nm.weight, h+":"+nm.src, nm.name
			}
		}
	}
	return out
}

// sharesWord tells whether two names have a word in common.
func sharesWord(a, b string) bool {
	bs := setOf(strings.Fields(b))
	for _, w := range strings.Fields(a) {
		if bs[w] {
			return true
		}
	}
	return false
}

// meaning computes the meaning signal and its parts (gloss, mention).
func (m *Matcher) meaning(p *Profile, i int) (float64, float64, float64) {
	ix, g := m.ix, m.ix.gloss[i]
	gl, mention := 0.0, 0.0
	if len(p.gloss.keys) > 0 {
		dot, pn := 0.0, 0.0
		for _, w := range p.gloss.keys {
			c := float64(p.gloss.n[w])
			if gc, ok := g.n[w]; ok {
				dot += c * ix.idfOf(w) * float64(gc) * ix.idfOf(w)
			}
			x := c * ix.idfOf(w)
			pn += x * x
		}
		gl = math.Min(1.0, 2.5*dot/(orOne(math.Sqrt(pn))*ix.gnorm[i]))
	}
	tname := ix.nameTokens[i]
	if len(tname) > 0 {
		all := true
		for w := range tname {
			_, ok := p.gloss.n[w]
			all = all && ok
		}
		if all {
			mention = 0.85
		}
	}
	return math.Max(gl, mention), gl, mention
}

// familyOf returns the best matches of a learned class in a vocabulary with all their ancestors.
func (m *Matcher) familyOf(cid, vocab string) map[string]bool {
	out := map[string]bool{}
	for _, tid := range m.classBest[cid][vocab] {
		out[tid] = true
		for _, a := range m.ix.ancestors(tid) {
			out[a] = true
		}
	}
	return out
}

// meets tells whether a set holds any of a list.
func meets(set map[string]bool, xs []string) bool {
	for _, x := range xs {
		if set[x] {
			return true
		}
	}
	return false
}

// classStructure scores whether a standard class fits where the learned class sits.
func (m *Matcher) classStructure(p *Profile, t *Term) (float64, string) {
	ix := m.ix
	score, note := 0.5, ""
	if above := m.classBest[p.Parent][t.Vocab]; len(above) > 0 {
		mine := setOf(append(ix.ancestors(t.ID), t.ID))
		score = 0.3
		if meets(mine, above) {
			score, note = 1.0, "sits under the match of its parent class"
		}
	}
	if len(p.propNames) > 0 {
		theirs := map[string]bool{}
		for _, tid := range append([]string{t.ID}, ix.ancestors(t.ID)...) {
			for n := range ix.propsOf[tid] {
				theirs[n] = true
			}
		}
		hits := 0
		for _, names := range p.propNames {
			for n := range names {
				if theirs[n] {
					hits++
					break
				}
			}
		}
		if hits > 0 {
			score = math.Max(score, map[bool]float64{true: 0.75, false: 1.0}[hits == 1])
			if note != "" {
				note += "; "
			}
			note += fmt.Sprintf("%d of its properties exist on this term", hits)
		}
	}
	return score, note
}

// rangeScore scores the range of a standard property against the learned property's range.
func (m *Matcher) rangeScore(p *Profile, t *Term) (float64, string, bool) {
	if p.PKind == "data" {
		want := datatypeRanges[p.Range]
		rng := setOf(t.Ranges)
		for _, r := range t.Ranges {
			for _, a := range m.ix.ancestors(r) {
				rng[a] = true
			}
		}
		ok := false
		for w := range want {
			ok = ok || rng[w]
		}
		if t.Vocab != "schema" && !ok {
			return 0, "", false
		}
		if ok {
			return 1.0, "its range fits a " + p.Range + " value", true
		}
		return 0.2, "", true
	}
	mine := m.familyOf(p.Range, t.Vocab)
	if len(mine) == 0 {
		return 0, "", false
	}
	if meets(mine, t.Ranges) {
		return 1.0, "its range fits the match of " + m.o.Classes[p.Range].Label, true
	}
	onlyData := t.Vocab == "schema"
	for _, r := range t.Ranges {
		onlyData = onlyData && schemaDatatypes[r]
	}
	if onlyData {
		return 0.1, "", true
	}
	return 0.3, "", true
}

// propertyStructure scores whether a standard property's domain and range fit the learned property's.
func (m *Matcher) propertyStructure(p *Profile, t *Term) (float64, string) {
	var scores []float64
	var notes []string
	if len(t.Domains) > 0 {
		if mine := m.familyOf(p.Domain, t.Vocab); len(mine) > 0 {
			if meets(mine, t.Domains) {
				scores = append(scores, 1.0)
				notes = append(notes, "its domain fits the match of "+m.o.Classes[p.Domain].Label)
			} else {
				scores = append(scores, 0.15)
			}
		}
	}
	if len(t.Ranges) > 0 {
		if s, note, ok := m.rangeScore(p, t); ok {
			scores = append(scores, s)
			if note != "" {
				notes = append(notes, note)
			}
		}
	}
	if len(scores) == 0 {
		return 0.5, strings.Join(notes, "; ")
	}
	sum := 0.0
	for _, s := range scores {
		sum += s
	}
	return sum / float64(len(scores)), strings.Join(notes, "; ")
}

// structure scores the neighbourhood of a term against the element's.
func (m *Matcher) structure(p *Profile, t *Term) (float64, string) {
	if p.Kind == "class" {
		return m.classStructure(p, t)
	}
	return m.propertyStructure(p, t)
}

// pool gathers the terms worth scoring: those sharing a name, a word of a name or a rare word of the definition.
func (m *Matcher) pool(p *Profile) []int {
	ix := m.ix
	pool := map[int]bool{}
	add := func(is []int) {
		for _, i := range is {
			pool[i] = true
		}
	}
	for _, nm := range p.names {
		add(ix.byName[nm.name])
		for _, w := range strings.Fields(nm.name) {
			if len(ix.byToken[w]) < 400 {
				add(ix.byToken[w])
			}
		}
	}
	var rare []string
	for _, w := range p.gloss.keys {
		if _, ok := ix.byGloss[w]; ok {
			rare = append(rare, w)
		}
	}
	sort.SliceStable(rare, func(a, b int) bool { return len(ix.byGloss[rare[a]]) < len(ix.byGloss[rare[b]]) })
	for k, w := range rare {
		if k < 8 && len(ix.byGloss[w]) < 250 {
			add(ix.byGloss[w])
		}
	}
	if len(pool) == 0 {
		lab := p.names[0].name
		for i, ns := range ix.names {
			if len(ns) > 0 && trigramDice(lab, ns[0]) > 0.6 {
				pool[i] = true
			}
		}
	}
	out := make([]int, 0, len(pool))
	for i := range pool {
		out = append(out, i)
	}
	sort.Ints(out)
	return out
}

// relationOf reads the relation off the kind of evidence.
func relationOf(nm nameMatch, src string, meaning, conf float64) string {
	switch {
	case nm.score >= 0.999 && src == "label":
		return "exactMatch"
	case nm.head > nm.score:
		return "broadMatch"
	case nm.score >= 0.9 || (nm.score >= 0.6 && meaning >= 0.5), conf >= 0.6:
		return "closeMatch"
	}
	return "relatedMatch"
}

// whyOf says in words why a term was put up.
func (m *Matcher) whyOf(nm nameMatch, i int, gl, mention float64, note string) []string {
	kind, src, _ := strings.Cut(nm.how, ":")
	why := []string{}
	switch {
	case kind == "equal" && src == "label":
		why = append(why, "same name")
	case kind == "equal":
		why = append(why, "same name as the alias “"+nm.via+"”")
	case nm.head > nm.score:
		why = append(why, "“"+m.ix.names[i][0]+"” is the head of the name: a broader term")
	case kind == "spelling":
		why = append(why, "a spelling variant of the name")
	case nm.score >= 0.3 && src == "label":
		why = append(why, "the names share words")
	case nm.score >= 0.3:
		why = append(why, "shares words with the alias “"+nm.via+"”")
	}
	if gl >= mention && gl >= 0.35 {
		why = append(why, "the definitions use the same words")
	} else if mention > gl && mention >= 0.35 {
		why = append(why, "our own description names this term")
	}
	if note != "" {
		why = append(why, note)
	}
	return why
}

// score scores one term for an element, nil when the name says nothing.
func (m *Matcher) score(p *Profile, i int) *Candidate {
	t := m.ix.terms[i]
	nm := m.name(p, i)
	meaning, gl, mention := m.meaning(p, i)
	if nm.score < 0.3 && nm.head < 0.5 {
		return nil
	}
	st, note := m.structure(p, t)
	n := math.Max(nm.score, 0.8*nm.head)
	guard := 0.7 + 0.3*math.Min(1.0, meaning/0.3)
	raw := (0.62*n+0.38*meaning)*guard + 0.24*(st-0.5)
	conf := 1 / (1 + math.Exp(-(cal[0]*raw + cal[1])))
	_, src, _ := strings.Cut(nm.how, ":")
	c := &Candidate{Term: t, Confidence: conf, Relation: relationOf(nm, src, meaning, conf), Raw: raw,
		Why: m.whyOf(nm, i, gl, mention, note)}
	for _, kv := range []struct {
		k string
		v float64
	}{{"name", nm.score}, {"head", nm.head}, {"meaning", meaning}, {"structure", st}, {"gloss", gl},
		{"mention", mention}} {
		c.Signals.set(kv.k, kv.v)
	}
	return c
}

// sortCands orders candidates by raw score, then term id.
func sortCands(cs []*Candidate) {
	sort.SliceStable(cs, func(a, b int) bool {
		if cs[a].Raw != cs[b].Raw {
			return cs[a].Raw > cs[b].Raw
		}
		return cs[a].Term.ID < cs[b].Term.ID
	})
}

// Candidates scores every term of the pool for an element, best first.
func (m *Matcher) Candidates(p *Profile) []*Candidate {
	var out []*Candidate
	for _, i := range m.pool(p) {
		t := m.ix.terms[i]
		if t.Kind != p.Kind || !m.vocabIDs[t.Vocab] {
			continue
		}
		if c := m.score(p, i); c != nil {
			out = append(out, c)
		}
	}
	sortCands(out)
	return out
}

// top keeps the best TopK candidates per vocabulary.
func (m *Matcher) top(cands []*Candidate) *ByVocab {
	by := &ByVocab{Cands: map[string][]*Candidate{}}
	for _, c := range cands {
		v := c.Term.Vocab
		if len(by.Cands[v]) < m.TopK {
			by.put(v, append(by.Cands[v], c))
		}
	}
	return by
}

// capByParent caps a child's candidate at the parent's confidence for a term the parent ranked under its best.
func (m *Matcher) capByParent(c *registry.ClassDef, cands []*Candidate) {
	parent := deref(c.Parent)
	for _, x := range cands {
		seen, ok := m.conf[[2]string{parent, x.Term.ID}]
		lead := m.lead[[2]string{parent, x.Term.Vocab}]
		if ok && seen < lead && x.Confidence > seen {
			x.Confidence = seen
			x.Raw = math.Min(x.Raw, (math.Log(seen/(1-seen))-cal[1])/cal[0])
			x.Why = append(x.Why, "“"+m.o.Classes[parent].Label+"”, its parent, already preferred another term")
		}
	}
	sortCands(cands)
}

// inherit gives a class with no match of its own the match of its parent, as a broader term.
func (m *Matcher) inherit(c *registry.ClassDef, by *ByVocab) {
	parent := deref(c.Parent)
	for _, vid := range m.ix.Vocabs.Order {
		above, ok := m.classBest[parent][vid]
		if !ok || len(above) == 0 {
			continue
		}
		best := by.Get(vid)
		t := m.ix.Vocabs.Find(above[0])
		pc := m.conf[[2]string{parent, above[0]}]
		if t == nil || pc < SuggestAt {
			continue
		}
		dup := false
		for _, b := range best {
			dup = dup || b.Term.ID == t.ID
		}
		if dup {
			continue
		}
		inh := &Candidate{Term: t, Confidence: 0.85 * pc, Relation: "broadMatch",
			Why: []string{"its parent class “" + m.o.Classes[parent].Label + "” matches this term"}}
		for _, k := range []string{"name", "head", "meaning"} {
			inh.Signals.set(k, 0)
		}
		inh.Signals.set("structure", 1)
		inh.Signals.set("inherited", 1)
		all := append([]*Candidate{inh}, best...)
		sort.SliceStable(all, func(a, b int) bool { return all[a].Confidence > all[b].Confidence })
		by.put(vid, all[:min(m.TopK, len(all))])
	}
}

// Run matches the whole ontology: classes first, parents before children, so that structure can use what was
// found above; then properties, which lean on the matches of their domain and range classes.
func (m *Matcher) Run() map[string]*ByVocab {
	o, out := m.o, map[string]*ByVocab{}
	classes := o.ActiveClasses()
	sort.SliceStable(classes, func(a, b int) bool {
		da, db := o.Depth(classes[a].ID), o.Depth(classes[b].ID)
		if da != db {
			return da < db
		}
		return classes[a].Label < classes[b].Label
	})
	for _, c := range classes {
		cands := m.Candidates(NewProfile(o, c))
		if deref(c.Parent) != "" {
			m.capByParent(c, cands)
		}
		by := m.top(cands)
		if deref(c.Parent) != "" {
			m.inherit(c, by)
		}
		out[c.ID] = by
		m.classBest[c.ID] = map[string][]string{}
		for _, vid := range by.Order {
			cs := by.Cands[vid]
			best := []string{}
			if len(cs) > 0 && cs[0].Confidence >= SuggestAt {
				best = append(best, cs[0].Term.ID)
			}
			m.classBest[c.ID][vid] = best
			m.lead[[2]string{c.ID, vid}] = 0
			if len(cs) > 0 {
				m.lead[[2]string{c.ID, vid}] = cs[0].Confidence
			}
			for _, x := range cs {
				m.conf[[2]string{c.ID, x.Term.ID}] = x.Confidence
			}
		}
	}
	for _, p := range o.ActiveProperties("") {
		out[p.ID] = m.top(m.Candidates(NewProfile(o, p)))
	}
	return out
}

// searchScore scores a term's names against a query for picking a term by hand, false when it does not match.
func (ix *Index) searchScore(i int, n string, qt map[string]bool) (float64, bool) {
	nm := ix.names[i][0]
	common := 0
	for w := range qt {
		if ix.nameTokens[i][w] {
			common++
		}
	}
	switch {
	case nm == n:
		return 3.0, true
	case strings.HasPrefix(nm, n) || anyPrefix(ix.names[i], n):
		return 2.0, true
	case common == len(qt) || strings.Contains(nm, n):
		return 1.5, true
	case common > 0:
		return 0.6 * float64(common) / float64(len(qt)), true
	}
	for x := range qt {
		hit := false
		for _, w := range ix.gloss[i].keys {
			hit = hit || strings.HasPrefix(w, x)
		}
		if !hit {
			return 0, false
		}
	}
	return 0.4, true
}

// anyPrefix tells whether any name starts with a prefix.
func anyPrefix(names []string, p string) bool {
	for _, x := range names {
		if strings.HasPrefix(x, p) {
			return true
		}
	}
	return false
}

// SearchTerms looks standard terms up by name, then by words of their definition (for picking one by hand).
func (ix *Index) SearchTerms(q, kind, vocab string, limit int) []*Term {
	n := textutil.NormLabel(q)
	if n == "" {
		return []*Term{}
	}
	qt := setOf(strings.Fields(n))
	type hit struct {
		i int
		s float64
	}
	var hits []hit
	for i, t := range ix.terms {
		if (kind != "" && t.Kind != kind) || (vocab != "" && t.Vocab != vocab) || len(ix.names[i]) == 0 {
			continue
		}
		if s, ok := ix.searchScore(i, n, qt); ok {
			hits = append(hits, hit{i, s - 0.002*float64(len([]rune(ix.names[i][0])))})
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].s != hits[b].s {
			return hits[a].s > hits[b].s
		}
		return ix.terms[hits[a].i].ID < ix.terms[hits[b].i].ID
	})
	out := []*Term{}
	for k, h := range hits {
		if k < limit {
			out = append(out, ix.terms[h.i])
		}
	}
	return out
}

// elements returns the active classes, then the active properties, each by label.
func elements(o *registry.Ontology) []registry.Element {
	var out []registry.Element
	for _, c := range o.ActiveClasses() {
		out = append(out, c)
	}
	for _, p := range o.ActiveProperties("") {
		out = append(out, p)
	}
	return out
}

// elementInfo returns the kind, label and id of an element.
func elementInfo(el registry.Element) (string, string, string) {
	if c, ok := el.(*registry.ClassDef); ok {
		return "class", c.Label, c.ID
	}
	p := el.(*registry.PropertyDef)
	return "property", p.Label, p.ID
}
