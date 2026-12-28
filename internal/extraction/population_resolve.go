// Entity resolution during population: blocking by normalised name and aliases, then class compatibility.
// near-miss names go to the backend's set clustering. Human must-link, cannot-link and forbid rules win.

package extraction

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// pronouns are the words a reader may give as a name though they name nobody.
var pronouns = []string{"we", "us", "our", "i", "my", "they", "them", "their", "it", "its"}

// articles are the words in front of a name that are no part of it.
var articles = []string{"the", "a", "an", "our", "their"}

// determiners are words that point at a thing and are no name of it, whatever their case.
var determiners = append([]string{"this", "that", "these", "those", "my", "your", "his", "her"}, articles...)

// fullName drops a leading article: "the Apex plan" is called "Apex plan".
func fullName(name string) string {
	words := strings.Fields(name)
	if len(words) > 1 && slices.Contains(articles, strings.ToLower(words[0])) {
		words = words[1:]
	}
	return strings.Join(words, " ")
}

// bareName drops a leading article and a trailing type word of the entity's own class branch: "the Apex plan"
// and "Nordics territory" name "Apex" and "Nordics".
func (pp *population) bareName(name, cls string) string {
	words := strings.Fields(fullName(name))
	for _, n := range []int{2, 1} {
		if len(words) <= n {
			continue
		}
		if pp.typeWord(strings.Join(words[len(words)-n:], " "), cls) && !possessive(words[len(words)-n-1]) {
			words = words[:len(words)-n]
			break
		}
	}
	if len(words) == 0 {
		return name
	}
	return strings.Join(pp.bareCode(pp.bareRole(words, cls), cls), " ")
}

// possessive tells whether a word only says whose something is. "Ann's family" is not called "Ann's".
func possessive(word string) bool {
	for _, end := range []string{"'s", "’s", "s'", "s’"} {
		if strings.HasSuffix(word, end) {
			return true
		}
	}
	return false
}

// bareRole drops the type words in front of a name: "claims handler Stefan Bianchi" names "Stefan Bianchi".
func (pp *population) bareRole(words []string, cls string) []string {
	n := slices.IndexFunc(words, func(w string) bool { return strings.ToLower(w) != w })
	if n > 0 && pp.typeWord(strings.Join(words[:n], " "), cls) {
		return words[n:]
	}
	return words
}

// bareCode drops the type words in front of a code: "auto policy AP-6377" names "AP-6377". Words that may belong to
// the name, as in "Dell server R740", are kept with it.
func (pp *population) bareCode(words []string, cls string) []string {
	n := len(words) - 1
	if n < 1 || !strings.ContainsFunc(words[n], unicode.IsDigit) || !strings.ContainsFunc(words[n], unicode.IsLetter) {
		return words
	}
	named := slices.ContainsFunc(words[:n-1], func(w string) bool { return strings.ToLower(w) != w })
	if pp.typeWord(strings.Join(words[:n], " "), cls) || !named && pp.typeWord(words[n-1], cls) {
		return words[n:]
	}
	return words
}

// typeWord tells whether a text is the label or another name of a class on the branch of cls.
func (pp *population) typeWord(text, cls string) bool {
	c, ok := pp.clsIx[textutil.NormLabel(text)]
	return ok && (cls == "" || pp.o.IsA(cls, c) || pp.o.IsA(c, cls))
}

// nameless tells whether a text a reader gave as a name is none: a pronoun, or the word for the kind of thing itself,
// such as "Account" for an account.
func (pp *population) nameless(name, cls string) bool {
	if rlen(name) > 1 && strings.ToUpper(name) == name {
		return false
	}
	return slices.Contains(pronouns, strings.ToLower(name)) || cls != "" && pp.typeWord(name, cls)
}

// shownName is what a new entity is called. A type word at the end stays, because without it "LGBTQ rights" and "LGBTQ
// support group" would both be "LGBTQ". One in front goes, and so does one behind a number: "claims handler Stefan
// Bianchi" is "Stefan Bianchi", "T-204 ticket" is "T-204".
func shownName(name, bare string) string {
	if full := fullName(name); refKey(bare) == "" && strings.HasPrefix(full, bare+" ") {
		return full
	}
	return bare
}

// resolve returns the entity a name of a class refers to and whether it was created. "" when the name names
// no entity (a forbidden name, a pronoun, a type word, or an untyped name nobody knows). said tells that the text
// itself gives the name its class. When documents give a name unrelated classes, the one that more of them state wins.
func (pp *population) resolve(ctx context.Context, name, cls string, said bool) (string, bool, error) {
	bare := pp.bareName(name, cls)
	shown := shownName(name, bare)
	keys := slices.Compact([]string{textutil.EntityKey(shown), textutil.EntityKey(bare)})
	if pp.nameless(name, cls) || slices.ContainsFunc(keys, func(k string) bool { return pp.noEntity[k] }) {
		return "", false, nil
	}
	if id, err := pp.forced(ctx, keys); id != "" || err != nil {
		return id, false, err
	}
	cands, err := pp.candidates(ctx, bare, keys, cls)
	if err != nil {
		return "", false, err
	}
	cands = slices.DeleteFunc(cands, func(e *pent) bool {
		return slices.ContainsFunc(keys, func(k string) bool { return pp.cannotLink[[2]string{k, e.id}] })
	})
	for _, e := range cands {
		if cls == "" || pp.o.IsA(cls, e.class) || pp.o.IsA(e.class, cls) {
			pp.join(e, shown, keys[0], cls)
			e.heard(cls, said)
			return e.id, false, nil
		}
	}
	if cls == "" {
		return "", false, nil
	}
	for _, e := range cands {
		if textutil.EntityKey(e.name) != keys[0] || pp.disjoint(cls, e.class) {
			continue
		}
		pp.disagree(e, shown, cls, said)
		return e.id, false, nil
	}
	id := pp.add(ctx, shown, bare, cls)
	pp.ents[id].heard(cls, said)
	return id, true, nil
}

// disagree settles that a name is given a class unrelated to the one its entity has: the one that more documents state
// wins, and otherwise a person is asked.
func (pp *population) disagree(e *pent, shown, cls string, said bool) {
	e.heard(cls, said)
	current := e.class
	if said && !e.locked && pp.support(e, cls) > pp.support(e, current) {
		pp.retype(e, cls, "more sources say so")
		pp.inc("reclassed", 1)
		return
	}
	pp.later(func(ctx context.Context) error { return pp.typeConflict(ctx, e.id, shown, current, cls) })
}

// heard notes that the text of one more document gives an entity a class.
func (e *pent) heard(cls string, said bool) {
	if !said || cls == "" {
		return
	}
	if e.said == nil {
		e.said = map[string]int{}
	}
	e.said[cls]++
}

// support is how many documents give an entity a class or one on the same branch.
func (pp *population) support(e *pent, cls string) int {
	n := 0
	for c, docs := range e.said {
		if pp.o.IsA(c, cls) || pp.o.IsA(cls, c) {
			n += docs
		}
	}
	return n
}

// forced is the entity a reviewer's must-link rule ties one of the names to, "" when there is none.
func (pp *population) forced(ctx context.Context, keys []string) (string, error) {
	for _, k := range keys {
		if pp.mustLink[k] == "" {
			continue
		}
		e, err := pp.k.Entity(ctx, pp.mustLink[k])
		if id := store.Str(e, "id"); id != "" || err != nil {
			return id, err
		}
	}
	return "", nil
}

// shortName tells whether a name without its type word is a name of its own that nothing else has: "Apex" of "Apex
// plan" is, "tasty and easy" of a recipe and "Ann's family" of a trip are not.
func (pp *population) shortName(bare string) bool {
	for w := range strings.FieldsSeq(bare) {
		if r, _ := utf8.DecodeRuneInString(w); unicode.IsLower(r) || possessive(w) {
			return false
		}
	}
	return !slices.Contains(determiners, strings.ToLower(bare)) && len(pp.entIx[textutil.EntityKey(bare)]) == 0
}

// add adds a new entity and indexes it. Its name without the type word is another name of it when it can stand alone.
func (pp *population) add(ctx context.Context, name, bare, cls string) string {
	id := textutil.NewIDIn(ctx, knowledge.Entities.IDPrefix)
	aliases := []string{}
	if bare != name && pp.shortName(bare) {
		aliases = append(aliases, bare)
	}
	pp.later(func(ctx context.Context) error {
		_, err := pp.k.AddEntity(ctx, knowledge.NewEntity{ID: id, ClassID: cls, Name: name, Aliases: aliases,
			Origin: "agent"})
		return err
	})
	pp.indexEntity(&pent{id: id, name: name, class: cls, status: "active", aliases: slices.Clone(aliases)})
	pp.inc("entities_created", 1)
	return id
}

// candidates are the active entities with one of the keys, those with the first one first. A reference nobody has gets
// the thing of its class with the same number, and another long name the near misses the backend clusters with it.
func (pp *population) candidates(ctx context.Context, name string, keys []string, cls string) ([]*pent, error) {
	var cands []*pent
	for _, k := range keys {
		for _, e := range pp.entIx[k] {
			if e.status == "active" && !containsEnt(cands, e) {
				cands = append(cands, e)
			}
		}
	}
	if len(cands) > 0 || !pp.p.FuzzyNames {
		return cands, nil
	}
	if e := pp.sameRef(name, cls); e != nil {
		return []*pent{e}, nil
	}
	k := textutil.EntityKey(name)
	if rlen(k) < 8 {
		return nil, nil
	}
	return pp.nearMisses(ctx, name, k)
}

// nearMisses are the entities one edit away from a name that the backend clusters with it.
func (pp *population) nearMisses(ctx context.Context, name, k string) ([]*pent, error) {
	var cands []*pent
	near := pp.nearKeys(name, k)
	if len(near) == 0 {
		return nil, nil
	}
	names := []string{name}
	for _, e := range near {
		names = append(names, e.name)
	}
	groups, err := pp.be.ClusterEntities(ctx, names)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if !containsInt(g, 0) {
			continue
		}
		for _, i := range g {
			if i > 0 {
				cands = append(cands, near[i-1])
			}
		}
	}
	return cands, nil
}

// containsInt tells whether a list holds a number.
func containsInt(xs []int, x int) bool {
	return slices.Contains(xs, x)
}

// join links a name to an entity: a more specific class retypes it (unless a person fixed its type) and a new
// wording of its name becomes an alias.
func (pp *population) join(e *pent, name, k, cls string) {
	if cls != "" && cls != e.class && pp.o.IsA(cls, e.class) && !e.locked {
		pp.retype(e, cls, "")
	}
	if textutil.EntityKey(e.name) == k || slices.Contains(e.aliases, name) {
		return
	}
	e.aliases = append(e.aliases, name)
	pp.later(func(ctx context.Context) error { return pp.alias(ctx, e.id, name) })
	pp.indexEntity(e)
}

// alias adds a wording to the names an entity has by now.
func (pp *population) alias(ctx context.Context, id, name string) error {
	r, err := pp.k.Store().Get(ctx, knowledge.Entities, id)
	if err != nil || r == nil {
		return err
	}
	had := store.Strings(r, "aliases")
	if slices.Contains(had, name) {
		return nil
	}
	_, err = pp.k.Store().Update(ctx, knowledge.Entities, expr.Eq("id", id), "",
		store.Row{"aliases": anyStrings(append(had, name))})
	return err
}

// retype gives an entity a more specific class and logs it, unless a person fixed its type by then.
func (pp *population) retype(e *pent, cls, why string) {
	op := map[string]any{"op": "retype_entity", "id": e.id, "from": e.class, "to": cls}
	if why != "" {
		op["why"] = why
	}
	pp.later(func(ctx context.Context) error {
		n, err := pp.k.Store().Update(ctx, knowledge.Entities, expr.And(expr.Eq("id", e.id),
			expr.Eq("locked", false)), "", store.Row{"class_id": cls})
		if err != nil || n == 0 {
			return err
		}
		_, err = pp.k.Store().Insert(ctx, knowledge.Oplog, store.Row{"layer": "abox", "op": op,
			"author_kind": "agent", "author": "population", "version": "", "created_at": store.NowOf(ctx)})
		return err
	})
	e.class = cls
	pp.inc("retyped", 1)
}

// typeConflict notes that one name was used with two unrelated classes: one thing, with a retype for review.
func (pp *population) typeConflict(ctx context.Context, id, name, current, cls string) error {
	items, err := pp.k.Review().Items(ctx, "retype")
	if err != nil {
		return err
	}
	open := false
	for _, it := range items {
		open = open || (it.TargetID == id && it.Status == "open")
	}
	if !open {
		if _, err := pp.k.Review().AddItem(ctx, knowledge.Item{Kind: "retype", TargetID: id, Status: "open",
			Confidence: 0.5, Priority: 0.6, Payload: map[string]any{"suggested": cls, "current": current, "name": name,
				"note": "the same name was used with two unrelated classes"}}); err != nil {
			return err
		}
	}
	pp.inc("type_conflicts", 1)
	return nil
}

// disjoint tells whether two classes, or any of their ancestors, are declared disjoint.
func (pp *population) disjoint(a, b string) bool {
	ys := strset{b: true}
	for _, x := range pp.o.Ancestors(b) {
		ys[x] = true
	}
	for _, x := range append([]string{a}, pp.o.Ancestors(a)...) {
		c, ok := pp.o.Classes[x]
		if !ok {
			continue
		}
		for _, d := range c.DisjointWith {
			if ys[d] {
				return true
			}
		}
	}
	return false
}

// edit1 tells whether two strings are within one edit.
func edit1(a, b string) bool {
	if a == b {
		return true
	}
	if !oneEditApart(a, b) {
		return false
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra)-len(rb) > 1 || len(rb)-len(ra) > 1 {
		return false
	}
	if len(ra) > len(rb) {
		ra, rb = rb, ra
	}
	i := 0
	for i < len(ra) && ra[i] == rb[i] {
		i++
	}
	if string(ra[i:]) == string(rb[min(i+1, len(rb)):]) {
		return true
	}
	return len(ra) == len(rb) && string(ra[min(i+1, len(ra)):]) == string(rb[min(i+1, len(rb)):])
}

// oneEditApart tells whether two strings may be one edit apart: but for one character of at most four bytes, they start
// and end the same. Each name is compared with all others, and this rules out nearly all of them at once.
func oneEditApart(a, b string) bool {
	n, long := min(len(a), len(b)), max(len(a), len(b))
	if long-n > utf8.UTFMax {
		return false
	}
	start, end := 0, 0
	for start < n && a[start] == b[start] {
		start++
	}
	for end < n && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	return start+end >= long-utf8.UTFMax
}

// anyStrings turns strings into a JSON array value.
func anyStrings(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}
