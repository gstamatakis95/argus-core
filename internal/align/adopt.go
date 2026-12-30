// Taking parts of a standard over: the properties and kinds that a matched standard class has, which of them the
// ontology has already, and the ontology ops and decisions that add the rest. The ops go through the review domain, so
// this file only plans them.

package align

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// datatypeOf is the datatype that holds the values of a standard term. Text is the last resort, so it is not listed.
var datatypeOf = map[string]string{
	"schema:Boolean": "boolean", "schema:Integer": "integer", "schema:Number": "number", "schema:Float": "number",
	"schema:Date": "date", "schema:DateTime": "date", "schema:MonetaryAmount": "money",
	"cmns-dt:Date": "date", "cmns-dt:DateTime": "date", "cmns-dt:ExplicitDate": "date",
	"cmns-dt:CombinedDateTime": "date", "fibo-fnd-acc-cur:MonetaryAmount": "money",
	"fibo-fnd-acc-cur:AmountOfMoney": "money", "fibo-fnd-acc-cur:MonetaryPrice": "money",
}

// Offer is one property or kind that the standard class has. Have is ours that is matched to it. Like is ours that goes
// by the same name and is not matched, so taking the offer matches it and adds nothing.
type Offer struct {
	TermBrief
	Name       string   `json:"name"`
	From       *TermRef `json:"from"`
	Range      string   `json:"range,omitempty"`
	RangeLabel string   `json:"range_label,omitempty"`
	Have       *ref     `json:"have"`
	Like       *ref     `json:"like"`
}

// Offers is what a standard class has to offer to the class of ours that is matched to it.
type Offers struct {
	Term       string  `json:"term"`
	Properties []Offer `json:"properties"`
	Kinds      []Offer `json:"kinds"`
}

// match is an element of ours that is matched to a standard term.
type match struct {
	id       string
	relation string
}

// offering is what finding offers needs to know: our class, its standard term and what is matched already. on is the
// class with those it is a kind of, whose properties it has too.
type offering struct {
	o       *registry.Ontology
	voc     *Vocabulary
	class   *registry.ClassDef
	term    *Term
	on      []string
	matched map[string][]match
	taken   map[string]bool
}

// offering reads the match of a class. The term is nil when none is accepted.
func (a *Aligner) offering(ctx context.Context, id, vocab string) (*offering, error) {
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	voc := reg.ByID[vocab]
	if voc == nil {
		return nil, fault.Invalid("%s", "unknown vocabulary "+vocab)
	}
	c := o.Classes[id]
	if c == nil || c.Status != "accepted" {
		return nil, fault.Missing(id)
	}
	slots, err := a.slots(ctx, o, reg)
	if err != nil {
		return nil, err
	}
	of := &offering{o: o, voc: voc, class: c, on: append([]string{id}, o.Ancestors(id)...),
		matched: map[string][]match{}, taken: map[string]bool{}}
	for _, el := range elements(o) {
		_, _, eid := elementInfo(el)
		if acc := slots[eid].ByID[vocab].Accepted; acc != nil {
			of.matched[acc.Term] = append(of.matched[acc.Term], match{id: eid, relation: acc.Relation})
			of.taken[eid] = true
		}
	}
	if acc := slots[id].ByID[vocab].Accepted; acc != nil {
		of.term = voc.Terms[acc.Term]
	}
	return of, nil
}

// Offers lists the properties and kinds of the standard class that a class of ours is matched to. The properties of the
// class itself come first, then those it inherits, the nearest first. Without an accepted match there are none.
func (a *Aligner) Offers(ctx context.Context, id, vocab string) (*Offers, error) {
	of, err := a.offering(ctx, id, vocab)
	if err != nil {
		return nil, err
	}
	out := &Offers{Properties: []Offer{}, Kinds: []Offer{}}
	if of.term == nil {
		return out, nil
	}
	out.Term = of.term.ID
	seen := map[string]bool{}
	for _, from := range append([]string{of.term.ID}, of.voc.Ancestors(of.term.ID, 40)...) {
		var some []Offer
		for _, t := range of.voc.List() {
			if t.Kind == "property" && !seen[t.ID] && slices.Contains(t.Domains, from) {
				seen[t.ID] = true
				some = append(some, of.property(t, from))
			}
		}
		out.Properties = append(out.Properties, byName(some)...)
	}
	for _, t := range of.voc.List() {
		if t.Kind == "class" && slices.Contains(t.Parents, of.term.ID) && !schemaDatatypes[t.ID] {
			out.Kinds = append(out.Kinds, of.kind(t))
		}
	}
	byName(out.Kinds)
	return out, nil
}

// byName sorts offers by their name.
func byName(xs []Offer) []Offer {
	slices.SortStableFunc(xs, func(x, y Offer) int { return strings.Compare(x.Name, y.Name) })
	return xs
}

// property is the offer of a property that a standard class declares.
func (of *offering) property(t *Term, from string) Offer {
	out := Offer{TermBrief: t.Brief(), Name: spoken(t.Label), Have: of.have(t)}
	if from != of.term.ID {
		out.From = &refs(of.voc, []string{from})[0]
	}
	out.Range = of.rangeOf(t)
	out.RangeLabel = out.Range
	if c := of.o.Classes[out.Range]; c != nil {
		out.RangeLabel = c.Label
	}
	if out.Have == nil {
		out.Like = of.sameProperty(out.Name)
	}
	return out
}

// kind is the offer of a class right under the standard class.
func (of *offering) kind(t *Term) Offer {
	out := Offer{TermBrief: t.Brief(), Name: spoken(t.Label), Have: of.have(t)}
	if first := []rune(of.class.Label); len(first) > 0 && unicode.IsUpper(first[0]) {
		out.Name = capital(out.Name)
	}
	if out.Have != nil {
		return out
	}
	for _, c := range of.o.ActiveClasses() {
		if !of.taken[c.ID] && c.ID != of.class.ID && goesBy(out.Name, c.Label, c.Aliases) {
			out.Like = &ref{ID: &c.ID, Label: c.Label}
			break
		}
	}
	return out
}

// have is the element of ours that is matched to a term, nil when none is. A property counts when our class has it.
func (of *offering) have(t *Term) *ref {
	for _, m := range of.matched[t.ID] {
		if p := of.o.Properties[m.id]; p != nil && !slices.Contains(of.on, p.Domain) {
			continue
		}
		_, label, _ := elementInfo(of.o.Get(m.id))
		return &ref{ID: &m.id, Label: label}
	}
	return nil
}

// sameProperty is an unmatched property that our class has or inherits and that goes by a name, nil when none does.
func (of *offering) sameProperty(name string) *ref {
	for _, p := range of.o.ActiveProperties("") {
		if slices.Contains(of.on, p.Domain) && !of.taken[p.ID] && goesBy(name, p.Label, p.Aliases) {
			return &ref{ID: &p.ID, Label: p.Label}
		}
	}
	return nil
}

// goesBy tells whether a label or one of the aliases is a name.
func goesBy(name, label string, aliases []string) bool {
	want := textutil.NormLabel(name)
	return textutil.NormLabel(spoken(label)) == want || slices.ContainsFunc(aliasesOf(aliases), func(a string) bool {
		return textutil.NormLabel(spoken(a)) == want
	})
}

// rangeOf is what a property taken over should hold: a class of ours that is the same as one of its ranges, or nearly,
// else the datatype that fits, else text.
func (of *offering) rangeOf(t *Term) string {
	for _, rel := range []string{"exactMatch", "closeMatch"} {
		for _, r := range t.Ranges {
			for _, m := range of.matched[r] {
				if m.relation == rel {
					return m.id
				}
			}
		}
	}
	for _, r := range t.Ranges {
		if d := datatypeOf[r]; d != "" {
			return d
		}
	}
	return "string"
}

// spoken writes the name of a standard term as people say it: legalName is "legal name". Acronyms stay as they are.
func spoken(label string) string {
	rs := []rune(strings.ReplaceAll(label, "_", " "))
	var words []string
	start := 0
	for i := 1; i <= len(rs); i++ {
		if i < len(rs) && !breaks(rs, i) {
			continue
		}
		if w := strings.TrimSpace(string(rs[start:i])); w != "" {
			words = append(words, w)
		}
		start = i
	}
	for i, w := range words {
		if strings.ToUpper(w) != w || len([]rune(w)) == 1 {
			words[i] = strings.ToLower(w)
		}
	}
	return strings.Join(words, " ")
}

// breaks tells whether a new word begins at a place: after a space, at a capital after a small letter, and at the last
// capital of a run that a small letter follows.
func breaks(rs []rune, i int) bool {
	if unicode.IsSpace(rs[i-1]) {
		return true
	}
	if !unicode.IsUpper(rs[i]) {
		return false
	}
	return unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1]) ||
		unicode.IsUpper(rs[i-1]) && i+1 < len(rs) && unicode.IsLower(rs[i+1])
}

// capital makes the first letter of a name a capital.
func capital(s string) string {
	rs := []rune(s)
	rs[0] = unicode.ToUpper(rs[0])
	return string(rs)
}

// Take asks for one offer. Label and Range replace the proposed ones when they are set.
type Take struct {
	Term  string `json:"term"`
	Label string `json:"label"`
	Range string `json:"range"`
}

// Taking is what taking offers over comes down to: the ops that add what is missing, and the matches to accept. The
// match of an op has its element's id.
type Taking struct {
	Ops     []registry.Op
	Matches []Decision
}

// Taking plans taking offers over. An offer that ours is matched to already is left out.
func (a *Aligner) Taking(ctx context.Context, id, vocab, by string, takes []Take) (*Taking, error) {
	offers, err := a.Offers(ctx, id, vocab)
	if err != nil {
		return nil, err
	}
	if offers.Term == "" {
		return nil, fault.Invalid("%s", "accept a match in "+vocab+" first, what can be taken over depends on it")
	}
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	all := map[string]Offer{}
	for _, x := range append(slices.Clone(offers.Properties), offers.Kinds...) {
		all[x.ID] = x
	}
	out := &Taking{}
	for _, t := range takes {
		x, ok := all[t.Term]
		if !ok {
			return nil, fault.Invalid("%s", t.Term+" is not a property or kind of "+offers.Term)
		}
		delete(all, t.Term)
		if x.Have != nil {
			continue
		}
		m := Decision{Vocab: vocab, Action: "accept", Term: x.ID, Relation: "closeMatch", By: by}
		if x.Like != nil {
			m.ElementID = *x.Like.ID
		} else {
			op := x.op(ctx, o, id, t)
			m.ElementID, _ = op["id"].(string)
			out.Ops = append(out.Ops, op)
			if x.Kind == "class" {
				m.Relation = "exactMatch"
			}
		}
		out.Matches = append(out.Matches, m)
	}
	return out, nil
}

// op is the op that adds an offer to our class. A property is matched as nearly the same, not as the same, because ours
// belongs to one class and the standard one may belong to more.
func (x Offer) op(ctx context.Context, o *registry.Ontology, classID string, t Take) registry.Op {
	name := cmp.Or(strings.TrimSpace(t.Label), x.Name)
	if x.Kind == "class" {
		return registry.Op{"op": "add_class", "id": textutil.NewIDIn(ctx, "cls"), "label": name, "parent": classID,
			"definition": x.Comment, "aliases": []any{}}
	}
	holds, kind := cmp.Or(t.Range, x.Range), "data"
	if o.Classes[holds] != nil {
		kind = "object"
	}
	return registry.Op{"op": "add_property", "id": textutil.NewIDIn(ctx, "prp"), "label": name, "kind": kind,
		"domain": classID, "range": holds, "cardinality": "many", "definition": x.Comment}
}

// Refused is an op that the ontology refused, and why.
type Refused struct {
	Op    registry.Op `json:"op"`
	Error string      `json:"error"`
}

// Taken is what taking terms over did.
type Taken struct {
	ChangesetID string     `json:"changeset_id"`
	Added       []BulkItem `json:"added"`
	Matched     []BulkItem `json:"matched"`
	Failed      []Refused  `json:"failed"`
}

// take adds terms to the ontology and accepts their matches.
func (a *Aligner) take(ctx context.Context, edits Edits, id, vocab, by string, picks []Take) (*Taken, error) {
	plan, err := a.Taking(ctx, id, vocab, by, picks)
	if err != nil {
		return nil, err
	}
	out, added := &Taken{}, []string{}
	if len(plan.Ops) > 0 {
		out.ChangesetID, added, out.Failed, err = edits.Edit(ctx, plan.Ops, by, "taken over from "+vocab)
		if err != nil {
			return nil, err
		}
	}
	for _, m := range plan.Matches {
		planned := slices.ContainsFunc(plan.Ops, func(op registry.Op) bool { return op["id"] == m.ElementID })
		isNew := slices.Contains(added, m.ElementID)
		if planned && !isNew {
			continue
		}
		if _, err := a.Decide(ctx, m); err != nil {
			return nil, err
		}
		item := BulkItem{Element: m.ElementID, Term: m.Term}
		if isNew {
			out.Added = append(out.Added, item)
		} else {
			out.Matched = append(out.Matched, item)
		}
	}
	return out, nil
}
