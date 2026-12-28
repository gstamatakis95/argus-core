// Understanding a question: the entities, properties and classes it names. Names are anchored in Postgres: the lexicon
// is every active entity's name and aliases as currently believed, so a renamed or merged entity is still found. A name
// given in part or misspelt is read by its words, and a follow-up carries the previous answer's entities.

package ask

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// lexicon is the names of everything in the graph, for finding them in a question.
type lexicon struct {
	O       *search.Schema
	ents    map[string]factview.Entity
	names   map[string][]string
	byToken map[string]map[string]bool
	tokens  []string
	longest int
	classes []form
	props   []form
	vocab   map[string]bool
}

// form is a class or property and the stemmed word forms of its label and aliases.
type form struct {
	c     knowledge.Class
	p     knowledge.Property
	forms [][]string
}

// propStop are the small words left out of a property's forms.
var propStop = map[string]bool{"to": true, "of": true, "by": true, "in": true, "for": true, "on": true, "at": true,
	"is": true, "has": true}

// newLexicon reads the active entities as currently believed.
func newLexicon(ctx context.Context, x *search.Explorer) (*lexicon, error) {
	g, err := x.Load(store.Live(ctx))
	if err != nil {
		return nil, err
	}
	lx := &lexicon{O: g.Schema, ents: map[string]factview.Entity{}, names: map[string][]string{},
		byToken: map[string]map[string]bool{}, longest: 1, vocab: map[string]bool{}}
	for _, e := range g.Active() {
		lx.addEntity(e)
	}
	lx.schemaForms()
	return lx, nil
}

// addEntity indexes one entity by its names and the words of its name.
func (lx *lexicon) addEntity(e store.Row) {
	id, cid := store.Str(e, "id"), store.Str(e, "class_id")
	class, _ := lx.O.Class(cid)
	lx.ents[id] = factview.Entity{ID: id, Name: store.Str(e, "name"), ClassID: cid, Class: loose.Text(class.Label)}
	for _, n := range append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...) {
		k := key(n)
		ks := keyStr(k)
		if len(k) > 0 && !slices.Contains(lx.names[ks], id) {
			lx.names[ks] = append(lx.names[ks], id)
			lx.longest = max(lx.longest, len(k))
		}
	}
	for _, t := range key(store.Str(e, "name")) {
		if utf8.RuneCountInString(t) > 2 && !stopWords[t] {
			if lx.byToken[t] == nil {
				lx.byToken[t] = map[string]bool{}
				lx.tokens = append(lx.tokens, t)
			}
			lx.byToken[t][id] = true
		}
	}
}

// schemaForms stems the labels and aliases of the active classes and properties. An alias that is only a class
// word names the class, not the property.
func (lx *lexicon) schemaForms() {
	cwords := map[string]bool{}
	for _, c := range lx.O.ActiveClasses() {
		f := form{c: c}
		for _, n := range append([]string{c.Label}, c.Aliases...) {
			if n == "" {
				continue
			}
			st := stems(n, nil)
			f.forms = append(f.forms, st)
			cwords[keyStr(st)] = true
		}
		lx.classes = append(lx.classes, f)
	}
	for _, p := range lx.O.ActiveProperties("") {
		f := form{p: p}
		for _, n := range append([]string{p.Label}, p.Aliases...) {
			if st := stems(n, propStop); n != "" && !cwords[keyStr(st)] {
				f.forms = append(f.forms, st)
			}
		}
		lx.props = append(lx.props, f)
	}
	for _, fs := range [][]form{lx.classes, lx.props} {
		for _, f := range fs {
			for _, x := range f.forms {
				for _, t := range x {
					lx.vocab[t] = true
				}
			}
		}
	}
}

// stems are the stems of the words of a name, without the words to skip.
func stems(name string, skip map[string]bool) []string {
	var out []string
	for _, t := range key(name) {
		if !skip[t] {
			out = append(out, stem(t))
		}
	}
	return out
}

// word is one word of a question.
type word struct {
	raw, n, s, used string
	i, j            int
	cap             bool
}

// understood is what a question names.
type understood struct {
	Entities   []factview.Entity
	Properties []knowledge.Property
	Classes    []knowledge.Class
	Ambiguous  []Choice
	Notes      []string
	Carried    bool
	Filter     *Filter
	Count      bool
	Listing    bool
	YesNo      bool
	Keywords   []string
	unread     []string
}

var (
	followRe = regexp.MustCompile(`(?i)^\s*(?:and|what about|how about|then|also|same)\b|` +
		`\b(?:it|its|it's|they|their|them|that|those|this one|the same)\b`)
	countRe   = regexp.MustCompile(`(?i)\bhow many\b|\bnumber of\b|\bcount\b`)
	listingRe = regexp.MustCompile(`(?i)^\s*(?:list|show|name)\b|\b(?:are there|do we have|exist)\b`)
	yesnoRe   = regexp.MustCompile(`(?i)^\s*(?:does|do|did|is|are|was|were|has|have|had)\b`)
)

// understand reads what a question names, spans are the stretches already read as times.
func (lx *lexicon) understand(question string, spans [][2]int, ctxEnts, ctxProps []string) *understood {
	u := &understood{}
	words := lx.words(question, spans)
	lx.names1(words, u)
	free := make([]*word, 0, len(words))
	for _, w := range words {
		if w.used == "" {
			free = append(free, w)
		}
	}
	lx.classesOf(free, u)
	props := lx.propsOf(free)
	if len(u.Entities) == 0 && len(u.Ambiguous) == 0 {
		lx.partial(free, u)
	}
	if len(u.Entities) == 0 && len(u.Ambiguous) == 0 && followRe.MatchString(question) {
		lx.carry(u, ctxEnts)
	}
	u.Entities = dedupe(u.Entities)
	props = lx.impliedProps(props, u, ctxProps)
	u.Properties = topProps(props)
	u.Filter = filterOf(question)
	u.Count, u.Listing, u.YesNo = countRe.MatchString(question), listingRe.MatchString(question),
		yesnoRe.MatchString(question)
	for _, w := range free {
		if !stopWords[w.n] && utf8.RuneCountInString(w.n) > 2 {
			u.Keywords = append(u.Keywords, w.n)
		}
	}
	u.unread = lx.unreadIn(question, free)
	u.Entities, u.Classes = u.Entities[:min(3, len(u.Entities))], u.Classes[:min(3, len(u.Classes))]
	return u
}

// carry takes over the first two entities of the answer before, for a question that goes on from there.
func (lx *lexicon) carry(u *understood, before []string) {
	for _, id := range before {
		if e, ok := lx.ents[id]; ok && len(u.Entities) < 2 {
			u.Entities = append(u.Entities, e)
		}
	}
	u.Carried = len(u.Entities) > 0
}

// unreadIn are the stems of the words of a question that name nothing the graph knows and are no small words: not a
// name, a class, a property, a time or a numeric condition.
func (lx *lexicon) unreadIn(question string, free []*word) []string {
	cond := cmpRe.FindStringIndex(question)
	var out []string
	for _, w := range free {
		read := w.used != "" || stopWords[w.n] || lx.vocab[w.s] || (cond != nil && cond[0] <= w.i && w.i < cond[1])
		if !read {
			out = append(out, w.s)
		}
	}
	return out
}

// words splits a question into words, marking those inside a time expression.
func (lx *lexicon) words(question string, spans [][2]int) []*word {
	var out []*word
	for _, ix := range askWordRe.FindAllStringIndex(question, -1) {
		raw := question[ix[0]:ix[1]]
		w := &word{raw: raw, n: norm(raw), i: ix[0], j: ix[1]}
		for _, sp := range spans {
			if sp[0] <= w.i && w.i < sp[1] {
				w.used = "time"
			}
		}
		w.s = stem(w.n)
		w.cap = isUpper(raw) && w.i > 0
		out = append(out, w)
	}
	return out
}

// isUpper tells whether a word starts with a capital letter.
func isUpper(raw string) bool {
	r, _ := utf8.DecodeRuneInString(raw)
	return unicode.IsUpper(r)
}

// names1 finds the longest runs of words that are a name or an alias.
func (lx *lexicon) names1(words []*word, u *understood) {
	for n := min(lx.longest, len(words)); n >= 1; n-- {
		for k := 0; k+n <= len(words); k++ {
			win := words[k : k+n]
			if anyUsed(win) {
				continue
			}
			ks := make([]string, n)
			for i, w := range win {
				ks[i] = w.n
			}
			ids := lx.names[keyStr(ks)]
			if len(ids) == 0 {
				continue
			}
			ids = lx.called(ids, strings.Join(ks, " "))
			if n == 1 && (stopWords[ks[0]] || utf8.RuneCountInString(ks[0]) < 3 ||
				(lx.vocab[win[0].s] && !isUpper(win[0].raw))) {
				continue
			}
			raws := make([]string, n)
			for i, w := range win {
				w.used, raws[i] = "entity", w.raw
			}
			if len(ids) == 1 {
				u.Entities = append(u.Entities, lx.ents[ids[0]])
				continue
			}
			opts := []factview.Entity{}
			for _, id := range ids[:min(6, len(ids))] {
				opts = append(opts, lx.ents[id])
			}
			u.several(strings.Join(raws, " "), opts)
		}
	}
}

// several reads a name that could mean several things. The person asking picks one, unless all have the same name: a
// choice between them would say nothing, so the answer is about all of them.
func (u *understood) several(text string, opts []factview.Entity) {
	name := textutil.NormName(opts[0].Name)
	if slices.ContainsFunc(opts, func(e factview.Entity) bool { return textutil.NormName(e.Name) != name }) {
		u.Ambiguous = append(u.Ambiguous, Choice{Text: text, Options: opts})
		return
	}
	u.Entities = append(u.Entities, opts...)
	u.Notes = append(u.Notes, "Several things on record are called "+opts[0].Name+". This may mix them.")
}

// called picks, of several entities that a name may mean, the ones with exactly this name when there are any, and else
// those whose own name it is: "Ann" is the person called so, not "Ann's", and "Ann's family" is the family, not a trip
// that also goes by that name.
func (lx *lexicon) called(ids []string, name string) []string {
	exact := func(id string) bool {
		return strings.Join(strings.Fields(textutil.Fold(lx.ents[id].Name)), " ") == name
	}
	own := func(id string) bool {
		n := lx.ents[id].Name
		return !strings.HasSuffix(n, "'s") && !strings.HasSuffix(n, "’s") && strings.Join(key(n), " ") == name
	}
	for _, fits := range []func(string) bool{exact, own} {
		if got := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !fits(id) }); len(got) > 0 {
			return got
		}
	}
	return ids
}

// anyUsed tells whether any word of a window is already read.
func anyUsed(ws []*word) bool {
	for _, w := range ws {
		if w.used != "" {
			return true
		}
	}
	return false
}

// classesOf finds the classes the free words name, in the order of the question.
func (lx *lexicon) classesOf(free []*word, u *understood) {
	stems := make([]string, len(free))
	for i, w := range free {
		stems[i] = w.s
	}
	at := map[string]int{}
	for _, c := range lx.classes {
		if k := firstOf(c.forms, stems); k >= 0 {
			at[c.c.ID] = k
			u.Classes = append(u.Classes, c.c)
		}
	}
	slices.SortStableFunc(u.Classes, func(a, b knowledge.Class) int { return at[a.ID] - at[b.ID] })
}

// firstOf is where the first of the forms begins among the words, -1 when none is there.
func firstOf(forms [][]string, stems []string) int {
	for k := range stems {
		for _, f := range forms {
			if len(f) > 0 && k+len(f) <= len(stems) && slices.Equal(stems[k:k+len(f)], f) {
				return k
			}
		}
	}
	return -1
}

// scored is a property and how well the question names it.
type scored struct {
	sc float64
	p  knowledge.Property
}

// propsOf scores the properties by the share of their words in the question.
func (lx *lexicon) propsOf(free []*word) []scored {
	sset := map[string]bool{}
	for _, w := range free {
		if !stopWords[w.n] {
			sset[w.s] = true
		}
	}
	var out []scored
	for _, p := range lx.props {
		best := 0.0
		for _, f := range p.forms {
			got := 0
			for _, t := range f {
				if sset[t] {
					got++
				}
			}
			if got > 0 {
				best = max(best, float64(got)/float64(len(f))+0.05*float64(got))
			}
		}
		if best >= 0.5 {
			out = append(out, scored{best, p.p})
		}
	}
	return out
}

// partial reads a name given in part ("Juniper") or with a typo ("Junipr Retail") by its words.
func (lx *lexicon) partial(free []*word, u *understood) {
	cs := lx.coulds(free)
	if len(cs) == 0 {
		return
	}
	ids := maps.Clone(cs[0].ids)
	for _, c := range cs[1:] {
		for id := range ids {
			if !c.ids[id] {
				delete(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		ids = cs[0].ids
	}
	var raws []string
	fuzzy := false
	for _, c := range cs {
		if overlaps(c.ids, ids) {
			c.w.used = "entity"
			raws = append(raws, c.w.raw)
			fuzzy = fuzzy || c.fuzzy
		}
	}
	text := strings.Join(raws, " ")
	lx.readPartial(u, ids, text, fuzzy)
}

// could is a word that may be part of a name, the entities it may name and whether it was read through a typo.
type could struct {
	w     *word
	ids   map[string]bool
	fuzzy bool
}

// coulds are the free words that may be part of a name. A word with a digit is never a typo: INC-12197 is another
// incident than INC-12987.
func (lx *lexicon) coulds(free []*word) []could {
	var cs []could
	for _, w := range free {
		if stopWords[w.n] || utf8.RuneCountInString(w.n) < 4 || lx.vocab[w.s] {
			continue
		}
		ids, fuzzy := maps.Clone(lx.byToken[w.n]), false
		if len(ids) == 0 && (w.cap || utf8.RuneCountInString(w.n) > 5) && !strings.ContainsFunc(w.n, unicode.IsDigit) {
			if c, ok := textutil.Closest(w.n, lx.tokens, 0.82); ok {
				ids, fuzzy = maps.Clone(lx.byToken[c]), true
			}
		}
		if len(ids) > 0 {
			cs = append(cs, could{w, ids, fuzzy})
		}
	}
	return cs
}

// readPartial records what a partial name was read as.
func (lx *lexicon) readPartial(u *understood, ids map[string]bool, text string, fuzzy bool) {
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	sort.Slice(list, func(i, j int) bool {
		if a, b := lx.ents[list[i]].Name, lx.ents[list[j]].Name; a != b {
			return a < b
		}
		return list[i] < list[j]
	})
	switch {
	case len(list) == 1:
		e := lx.ents[list[0]]
		u.Entities = append(u.Entities, e)
		if fuzzy || keyStr(key(text)) != keyStr(key(e.Name)) {
			u.Notes = append(u.Notes, "Read “"+text+"” as "+e.Name+".")
		}
	case len(list) <= 6:
		opts := []factview.Entity{}
		for _, id := range list {
			opts = append(opts, lx.ents[id])
		}
		u.several(text, opts)
	}
}

// overlaps tells whether two sets share a member.
func overlaps(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

// dedupe keeps the first of each entity.
func dedupe(es []factview.Entity) []factview.Entity {
	seen := map[string]bool{}
	return slices.DeleteFunc(es, func(e factview.Entity) bool {
		again := seen[e.ID]
		seen[e.ID] = true
		return again
	})
}

// impliedProps adds the properties a class word implies for a named entity ("which plan is Acme on"), or the
// previous answer's properties for a follow-up.
func (lx *lexicon) impliedProps(props []scored, u *understood, ctxProps []string) []scored {
	o := lx.O
	if len(props) == 0 && len(u.Entities) > 0 && len(u.Classes) > 0 {
		for _, p := range o.ActiveProperties("object") {
			for _, e := range u.Entities {
				for _, c := range u.Classes {
					if links(o, p, e.ClassID, c.ID) {
						props = append(props, scored{0.6, p})
					}
				}
			}
		}
	}
	if len(props) == 0 && u.Carried && len(ctxProps) > 0 && len(u.Classes) == 0 {
		for _, id := range ctxProps {
			if p, ok := o.Property(id); ok {
				props = append(props, scored{0.5, p})
			}
		}
	}
	return props
}

// links tells whether a property links an entity's class to a named class, either way round.
func links(o *search.Schema, p knowledge.Property, ec, cc string) bool {
	return (o.IsA(ec, p.Domain) && (o.IsA(cc, p.Range) || o.IsA(p.Range, cc))) ||
		(o.IsA(ec, p.Range) && (o.IsA(cc, p.Domain) || o.IsA(p.Domain, cc)))
}

// topProps keeps the best-named properties, at most three.
func topProps(props []scored) []knowledge.Property {
	sort.SliceStable(props, func(i, j int) bool { return props[i].sc > props[j].sc })
	var out []knowledge.Property
	if len(props) == 0 {
		return nil
	}
	top, seen := props[0].sc, map[string]bool{}
	for _, x := range props {
		if x.sc >= top-0.26 && !seen[x.p.ID] && len(out) < 3 {
			seen[x.p.ID] = true
			out = append(out, x.p)
		}
	}
	return out
}

// filterOf reads a numeric condition ("more than 500").
func filterOf(question string) *Filter {
	mm := cmpRe.FindStringSubmatch(question)
	if mm == nil {
		return nil
	}
	n, _ := strconv.ParseFloat(strings.ReplaceAll(mm[2], ",", ""), 64)
	switch strings.ToLower(mm[3]) {
	case "k":
		n *= 1e3
	case "m":
		n *= 1e6
	}
	op := map[string]string{"more than": ">", "over": ">", "above": ">", "greater than": ">", "at least": ">=",
		"less than": "<", "under": "<", "below": "<", "fewer than": "<", "at most": "<=",
		"exactly": "=="}[strings.ToLower(mm[1])]
	return &Filter{Op: op, N: n, Label: strings.ToLower(mm[1]) + " " + mm[2] + mm[3]}
}
