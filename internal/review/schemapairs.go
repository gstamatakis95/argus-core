// Classes and properties that may be one: pairs that share a name, hold the same things, have the same properties, are
// described in the same words or say the same facts. Each sign is counted from the ontology and the graph, without a
// model, and a person decides. A pair that a person kept apart is not shown again.

package review

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// The bars a sign has to reach, and how many pairs a list shows.
const (
	nearName      = 0.84
	sameThings    = 0.5
	sameShape     = 0.5
	sameWords     = 0.7
	leastShared   = 2
	tooCommon     = 40
	maxSchemaPair = 30
)

// madeUp starts the definition that reading without a model gives a property. It quotes a source and defines nothing.
const madeUp = "Relates things as in:"

// SchemaSide is one class or property of a pair.
type SchemaSide struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Definition string `json:"definition"`
	Uses       int    `json:"uses"`
}

// SchemaPair is two classes, or two properties, that may be one. A is the one to keep: more of the graph uses it.
type SchemaPair struct {
	Kind    string     `json:"kind"`
	Score   float64    `json:"score"`
	Why     string     `json:"why"`
	Reasons []string   `json:"reasons"`
	A       SchemaSide `json:"a"`
	B       SchemaSide `json:"b"`
}

// sign is one reason to think that two elements are one.
type sign struct {
	score float64
	text  string
}

// schemaEl is a class or property as the search for pairs reads it.
type schemaEl struct {
	SchemaSide
	kind, value, class, root string
	names                    []string
	holds, shape, about      words
}

// words is a list of keys without repeats, with how each reads.
type words struct {
	keys  []string
	shown map[string]string
}

// note adds a key once, and keeps how it reads.
func (w *words) note(key, shown string) {
	if _, ok := w.shown[key]; ok || key == "" {
		return
	}
	if w.shown == nil {
		w.shown = map[string]string{}
	}
	w.keys, w.shown[key] = append(w.keys, key), shown
}

// pairFinder collects the signs of each pair.
type pairFinder struct {
	o     *registry.Ontology
	els   []*schemaEl
	by    map[string]*schemaEl
	signs map[[2]string][]sign
	apart map[[2]string]bool
}

// SchemaPairs lists the classes and properties that may be one, the surest first.
func (r *Review) SchemaPairs(ctx context.Context) ([]SchemaPair, error) {
	ctx = r.bound(ctx)
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	_, facts, err := r.liveFacts(ctx)
	if err != nil {
		return nil, err
	}
	return r.schemaPairs(ctx, v, facts)
}

// schemaPairs is SchemaPairs over a graph that was read already.
func (r *Review) schemaPairs(ctx context.Context, v *view, facts []store.Row) ([]SchemaPair, error) {
	rules, err := r.ActiveRules(ctx, "cannot_merge")
	if err != nil {
		return nil, err
	}
	f := &pairFinder{o: v.o, by: map[string]*schemaEl{}, signs: map[[2]string][]sign{},
		apart: map[[2]string]bool{}}
	f.read(v, facts)
	f.keepApart(rules)
	f.byName()
	f.together(func(e *schemaEl) *words { return &e.holds }, sameThings, 0.6, overlapOf, holdsText)
	f.together(func(e *schemaEl) *words { return &e.shape }, sameShape, 0.5, jaccardOf, shapeText)
	f.together(func(e *schemaEl) *words { return &e.about }, sameWords, 0.5, diceOf, aboutText)
	return f.pairs(), nil
}

// read turns the ontology and what is filed under it into elements to compare.
func (f *pairFinder) read(v *view, facts []store.Row) {
	for _, c := range f.o.ActiveClasses() {
		f.put(&schemaEl{SchemaSide: SchemaSide{ID: c.ID, Label: c.Label, Definition: c.Definition}, kind: "class",
			class: c.ID, names: append([]string{c.Label}, c.Aliases...)})
	}
	for _, p := range f.o.ActiveProperties("") {
		line := append([]string{p.Domain}, f.o.Ancestors(p.Domain)...)
		f.put(&schemaEl{SchemaSide: SchemaSide{ID: p.ID, Label: p.Label, Definition: p.Definition}, kind: "property",
			value: p.Kind, class: p.Domain, root: line[len(line)-1], names: append([]string{p.Label}, p.Aliases...)})
		if c := f.by[p.Domain]; c != nil {
			c.shape.note(textutil.NormLabel(p.Label), p.Label)
		}
	}
	for _, id := range v.order {
		e := v.Entities[id]
		c := f.by[store.Str(e, "class_id")]
		if c == nil || store.Str(e, "status") != "active" {
			continue
		}
		c.Uses++
		c.holds.note(textutil.NameKey(store.Str(e, "name")), store.Str(e, "name"))
	}
	for _, a := range facts {
		if p := f.by[store.Str(a, "property_id")]; p != nil {
			p.Uses++
			p.holds.note(store.Str(a, "subject_id")+"\x00"+valueKey(a), "")
		}
	}
}

// put adds an element with the longer words of its definition.
func (f *pairFinder) put(e *schemaEl) {
	f.els, f.by[e.ID] = append(f.els, e), e
	if strings.HasPrefix(e.Definition, madeUp) {
		return
	}
	for _, w := range textutil.Tokens(e.Definition) {
		if utf8.RuneCountInString(w) > 3 {
			e.about.note(w, w)
		}
	}
}

// keepApart reads the pairs that people decided on. An older rule names two classes by their words only.
func (f *pairFinder) keepApart(rules []knowledge.Rule) {
	word := map[string][]string{}
	for _, e := range f.els {
		for _, n := range e.names {
			if k := textutil.NormLabel(n); e.kind == "class" {
				word[k] = append(word[k], e.ID)
			}
		}
	}
	for _, ru := range rules {
		a, b := store.Str(ru.Payload, "a_id"), store.Str(ru.Payload, "b_id")
		if a != "" && b != "" {
			f.apart[pairKey(a, b)] = true
			continue
		}
		for _, x := range word[textutil.NormLabel(store.Str(ru.Payload, "a"))] {
			for _, y := range word[textutil.NormLabel(store.Str(ru.Payload, "b"))] {
				f.apart[pairKey(x, y)] = true
			}
		}
	}
}

// pairKey is a pair in one order.
func pairKey(a, b string) [2]string {
	return [2]string{min(a, b), max(a, b)}
}

// comparable tells whether two elements could be one at all: of one kind, and for properties both a link or both a
// value, on classes of which one is the other or above it.
func (f *pairFinder) comparable(a, b *schemaEl) bool {
	if a.kind != b.kind || a.value != b.value || a.root != b.root || f.apart[pairKey(a.ID, b.ID)] {
		return false
	}
	return a.kind == "class" || f.o.IsA(a.class, b.class) || f.o.IsA(b.class, a.class)
}

// byName finds the pairs that share a name or nearly share one.
func (f *pairFinder) byName() {
	for i, a := range f.els {
		for _, b := range f.els[i+1:] {
			if a.kind != b.kind || a.root != b.root {
				continue
			}
			if s, ok := sameName(a, b); ok && f.comparable(a, b) {
				f.add(a, b, s)
			}
		}
	}
}

// sameName compares the names of two elements.
func sameName(a, b *schemaEl) (sign, bool) {
	for _, x := range a.names {
		for _, y := range b.names {
			if k := textutil.NormLabel(x); k != "" && k == textutil.NormLabel(y) {
				return sign{1, "share the name “" + y + "”"}, true
			}
		}
	}
	x, y := strings.ToLower(a.Label), strings.ToLower(b.Label)
	if n, m := utf8.RuneCountInString(x), utf8.RuneCountInString(y); float64(2*min(n, m)) < nearName*float64(n+m) {
		return sign{}, false
	}
	s := textutil.Similarity(x, y)
	return sign{s, "have nearly the same name"}, s >= nearName
}

// overlapOf is how much of the smaller list is in the other.
func overlapOf(shared, a, b int) float64 {
	return float64(shared) / float64(min(a, b))
}

// jaccardOf is how much of all that either has, both have.
func jaccardOf(shared, a, b int) float64 {
	return float64(shared) / float64(a+b-shared)
}

// diceOf is how much of the two lists is shared.
func diceOf(shared, a, b int) float64 {
	return float64(2*shared) / float64(a+b)
}

// holdsText says that two classes hold the same things, or that two properties say the same.
func holdsText(kind string, names []string) string {
	if kind == "property" {
		return fmt.Sprintf("say the same in %d facts", len(names))
	}
	return "both hold " + someOf(names)
}

// shapeText names the properties that two classes both have.
func shapeText(_ string, names []string) string {
	return "both have " + someOf(names)
}

// aboutText says that two definitions are alike.
func aboutText(string, []string) string {
	return "are described in nearly the same words"
}

// someOf lists the first names and how many more there are.
func someOf(names []string) string {
	if n := len(names); n > 3 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:2], ", "), n-2)
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// together finds the pairs whose lists have much in common. A word that many elements have says nothing about two of
// them, and a class shares its things and properties with the classes above it by nature.
func (f *pairFinder) together(list func(*schemaEl) *words, bar, base float64, part func(shared, a, b int) float64,
	text func(kind string, names []string) string) {
	where := map[string][]*schemaEl{}
	for _, e := range f.els {
		for _, w := range list(e).keys {
			where[w] = append(where[w], e)
		}
	}
	shared := map[[2]string][]string{}
	for _, a := range f.els {
		for _, w := range list(a).keys {
			if len(where[w]) > tooCommon {
				continue
			}
			for _, b := range where[w] {
				if a.ID < b.ID {
					k := pairKey(a.ID, b.ID)
					shared[k] = append(shared[k], list(a).shown[w])
				}
			}
		}
	}
	for k, both := range shared {
		a, b := f.by[k[0]], f.by[k[1]]
		s := part(len(both), len(list(a).keys), len(list(b).keys))
		if len(both) < leastShared || s < bar || !f.comparable(a, b) || a.kind == "class" && f.inLine(a, b) {
			continue
		}
		f.add(a, b, sign{base + (1-base)*s, text(a.kind, both)})
	}
}

// inLine tells whether one class is above the other.
func (f *pairFinder) inLine(a, b *schemaEl) bool {
	return f.o.IsA(a.ID, b.ID) || f.o.IsA(b.ID, a.ID)
}

// add notes a sign of a pair.
func (f *pairFinder) add(a, b *schemaEl, s sign) {
	k := pairKey(a.ID, b.ID)
	f.signs[k] = append(f.signs[k], s)
}

// pairs scores every pair by its best sign, and a little more for each further one.
func (f *pairFinder) pairs() []SchemaPair {
	out := make([]SchemaPair, 0, len(f.signs))
	for k, signs := range f.signs {
		a, b := f.by[k[0]], f.by[k[1]]
		if c := cmp.Or(cmp.Compare(b.Uses, a.Uses), cmp.Compare(a.Label, b.Label), cmp.Compare(a.ID, b.ID)); c > 0 {
			a, b = b, a
		}
		p := SchemaPair{Kind: a.kind, Why: signs[0].text, A: a.SchemaSide, B: b.SchemaSide}
		for _, s := range signs {
			p.Score = max(p.Score, s.score)
			p.Reasons = append(p.Reasons, s.text)
		}
		p.Score = basic.Round(min(1, p.Score+0.05*float64(len(signs)-1)), 2)
		out = append(out, p)
	}
	slices.SortFunc(out, func(x, y SchemaPair) int {
		return cmp.Or(cmp.Compare(y.Score, x.Score), cmp.Compare(len(y.Reasons), len(x.Reasons)),
			cmp.Compare(x.A.Label, y.A.Label), cmp.Compare(x.A.ID+x.B.ID, y.A.ID+y.B.ID))
	})
	return out[:min(maxSchemaPair, len(out))]
}
