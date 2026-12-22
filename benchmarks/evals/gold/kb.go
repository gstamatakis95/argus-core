// The sampled KB of gold.py: named instances of the seed classes, relation facts (with planted changes over time
// for temporal relations) and attribute values.

package gold

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pyrand"
)

// KB is the sampled knowledge base.
type KB struct {
	d        *Domain
	s        *seeds
	rng      *pyrand.Rand
	cls      map[string]*ClassSpec
	rel      map[string]*PropSpec
	att      map[string]*PropSpec
	order    []string
	entities map[string]*Entity
	facts    []*Fact
}

// newKB samples a KB.
func newKB(d *Domain, s *seeds, rng *pyrand.Rand) *KB {
	kb := &KB{d: d, s: s, rng: rng, cls: map[string]*ClassSpec{}, rel: map[string]*PropSpec{},
		att: map[string]*PropSpec{}, entities: map[string]*Entity{}}
	for _, c := range d.Classes {
		kb.cls[c.ID] = c
	}
	for _, r := range d.Relations {
		kb.rel[r.ID] = r
	}
	for _, a := range d.Attributes {
		kb.att[a.ID] = a
	}
	kb.build()
	return kb
}

// prop is a relation or attribute by id.
func (kb *KB) prop(id string) *PropSpec {
	if r, ok := kb.rel[id]; ok {
		return r
	}
	return kb.att[id]
}

// ancestors lists a class's ancestors, nearest first.
func (kb *KB) ancestors(cid string) []string {
	var out []string
	for kb.cls[cid].Parent != "" {
		cid = kb.cls[cid].Parent
		out = append(out, cid)
	}
	return out
}

// isA tells whether cid is anc or below it.
func (kb *KB) isA(cid, anc string) bool {
	if cid == anc {
		return true
	}
	for _, a := range kb.ancestors(cid) {
		if a == anc {
			return true
		}
	}
	return false
}

// instances lists the entities of a class and its subclasses, in creation order.
func (kb *KB) instances(cid string) []string {
	var out []string
	for _, id := range kb.order {
		if kb.isA(kb.entities[id].Cls, cid) {
			out = append(out, id)
		}
	}
	return out
}

// names draws n unused names.
func (kb *KB) names(spec *NameSpec, n int, used map[string]bool) []string {
	var out []string
	for len(out) < n {
		var name string
		switch spec.Kind {
		case "person":
			a := pyrand.Choice(kb.rng, kb.s.First)
			name = a + " " + pyrand.Choice(kb.rng, kb.s.Last)
		case "combo":
			a := pyrand.Choice(kb.rng, spec.A)
			name = a + " " + pyrand.Choice(kb.rng, spec.B)
		case "code":
			name = fmt.Sprintf("%s-%d", spec.Prefix, kb.rng.RandInt(100, 9999))
		default:
			name = spec.Items[len(out)]
		}
		if !used[name] {
			used[name] = true
			out = append(out, name)
		}
	}
	return out
}

// nonEmail drops everything but letters and dots.
var nonEmail = regexp.MustCompile(`[^a-z.]`)

// value draws an attribute value.
func (kb *KB) value(p *PropSpec, name string) Value {
	kind, lo, hi, enum := p.gen()
	switch kind {
	case "int":
		return IntValue(kb.rng.RandInt(lo, hi))
	case "date":
		m := kb.rng.RandInt(1, 12)
		return StrValue(fmt.Sprintf("%04d-%02d-%02d", lo, m, kb.rng.RandInt(1, 28)))
	case "money":
		return StrValue(fmt.Sprintf("%d.00 USD", kb.rng.RandInt(lo, hi)*1000))
	case "enum":
		return StrValue(pyrand.Choice(kb.rng, enum))
	case "email":
		return StrValue(nonEmail.ReplaceAllString(strings.ReplaceAll(strings.ToLower(name), " ", "."), "") +
			"@example.org")
	}
	panic("unknown value generator " + kind)
}

// build samples entities and facts.
func (kb *KB) build() {
	used := map[string]bool{}
	for _, c := range kb.d.Classes {
		if c.Names == nil {
			continue
		}
		for _, name := range kb.names(c.Names, c.N, used) {
			id := c.ID + ":" + name
			kb.entities[id] = &Entity{ID: id, Cls: c.ID, Name: name}
			kb.order = append(kb.order, id)
		}
	}
	for _, r := range kb.d.Relations {
		kb.relationFacts(r)
	}
	for _, a := range kb.d.Attributes {
		for _, s := range kb.instances(a.Domain) {
			v := kb.value(a, kb.entities[s].Name)
			kb.facts = append(kb.facts, &Fact{S: s, P: a.ID, V: &v, Kind: "attr"})
		}
	}
}

// relationFacts samples one relation's facts, with a planted earlier value for some subjects of a temporal one.
func (kb *KB) relationFacts(r *PropSpec) {
	objs := kb.instances(r.Range)
	for _, s := range kb.instances(r.Domain) {
		k := kb.rng.RandInt(r.PerSubject[0], r.PerSubject[1])
		for _, o := range pyrand.Sample(kb.rng, objs, min(len(objs), k)) {
			kb.facts = append(kb.facts, &Fact{S: s, P: r.ID, O: o, Kind: "rel"})
		}
		if !r.Temporal || kb.rng.Random() >= 0.35 || len(objs) <= 1 {
			continue
		}
		var cur *Fact
		for _, f := range kb.facts {
			if f.S == s && f.P == r.ID {
				cur = f
				break
			}
		}
		var others []string
		for _, o := range objs {
			if o != cur.O {
				others = append(others, o)
			}
		}
		old := pyrand.Choice(kb.rng, others)
		m := kb.rng.RandInt(5, 8)
		change := fmt.Sprintf("2026-%02d-%02d", m, kb.rng.RandInt(1, 28))
		cur.ValidFrom = change
		kb.facts = append(kb.facts, &Fact{S: s, P: r.ID, O: old, Kind: "rel", ValidTo: change})
	}
}

// about lists the facts an entity takes part in, valid on date when one is given.
func (kb *KB) about(eid, date string) []*Fact {
	var out []*Fact
	for _, f := range kb.facts {
		if eid != f.S && (f.V != nil || eid != f.O) {
			continue
		}
		if date != "" && ((f.ValidTo != "" && date >= f.ValidTo) || (f.ValidFrom != "" && date < f.ValidFrom)) {
			continue
		}
		out = append(out, f)
	}
	return out
}
