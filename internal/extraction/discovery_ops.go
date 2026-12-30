// The proposal as ops: new classes (parents first) or aliases and parents for existing ones, new properties or
// aliases for existing ones, keys, and disjointness between well-supported siblings that share no instance.

package extraction

import (
	"context"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// opConf is the confidence of a proposal from its support.
func opConf(n int, defined bool, base float64) float64 {
	c := base + 0.1*math.Log2(1+float64(n))
	if defined {
		c += 0.2
	}
	return min(0.97, c)
}

// opsBuilder collects the ops of a proposal.
type opsBuilder struct {
	ops []proposed
}

// emit adds one op with its confidence, support and first three pieces of evidence.
func (b *opsBuilder) emit(op registry.Op, c float64, support int, ev []evRow) {
	if len(ev) > 3 {
		ev = ev[:3]
	}
	b.ops = append(b.ops, proposed{op: op, confidence: c, support: support, evidence: ev})
}

// Ops turns the clusters and properties into ops against the ontology.
func (d *Discovery) Ops(ctx context.Context, o *registry.Ontology) []proposed {
	b := &opsBuilder{}
	ids := map[string]string{}
	for _, k := range d.clOrder {
		if c := d.cl[k]; c.bound != "" {
			ids[k] = c.bound
		} else {
			ids[k] = textutil.NewIDIn(ctx, "cls")
		}
	}
	order := append([]string(nil), d.clOrder...)
	sort.SliceStable(order, func(i, j int) bool {
		ai, aj := len(d.anc(order[i])), len(d.anc(order[j]))
		if ai != aj {
			return ai < aj
		}
		return d.cl[order[i]].label < d.cl[order[j]].label
	})
	for _, k := range order {
		d.classOps(b, o, k, ids)
	}
	props := append([]*prop(nil), d.props...)
	sort.SliceStable(props, func(i, j int) bool {
		if props[i].kind != props[j].kind {
			return props[i].kind < props[j].kind
		}
		return props[i].label < props[j].label
	})
	for _, p := range props {
		d.propOps(ctx, b, o, p, ids)
	}
	d.disjointOps(b, o, ids)
	return b.ops
}

// freeAliases lists the words of a cluster that may become aliases: all but those that name another class, in the
// ontology or in this proposal. With such an alias a word would mean two classes, and facts would land on the wrong
// one. The label of a cluster that is bound to a class counts as one of its words.
func (d *Discovery) freeAliases(o *registry.Ontology, k string) []string {
	c := d.cl[k]
	taken := strset{}
	for word, id := range classNames(o) {
		if id != c.bound {
			taken[word] = true
		}
	}
	for other, x := range d.cl {
		if other != k && x.bound == "" {
			taken[textutil.NormLabel(x.label)] = true
		}
	}
	words := c.aliases
	if c.bound != "" {
		words = append([]string{c.label}, c.aliases...)
	}
	var out []string
	for _, w := range words {
		if !taken[textutil.NormLabel(w)] {
			out = append(out, w)
		}
	}
	return out
}

// classOps proposes one class, or aliases and a parent for the class it is bound to.
func (d *Discovery) classOps(b *opsBuilder, o *registry.Ontology, k string, ids map[string]string) {
	c, par := d.cl[k], d.parent[k]
	n := len(c.inst)
	names := d.freeAliases(o, k)
	if c.bound == "" {
		var parent any
		if par != "" {
			parent = ids[par]
		}
		defined := c.definition != "" && !strings.Contains(c.definition, "mentioned in the sources")
		b.emit(registry.Op{"op": "add_class", "id": ids[k], "label": c.label, "definition": c.definition,
			"aliases": basic.Anys(names), "parent": parent, "examples": basic.Anys(d.examplesOf(c.inst))},
			opConf(n, defined, 0.45), n, c.ev)
		return
	}
	cur := o.Classes[c.bound]
	known := strset{}
	for _, x := range append([]string{cur.Label}, cur.Aliases...) {
		known[textutil.NormLabel(x)] = true
	}
	for _, al := range names {
		if !known[textutil.NormLabel(al)] {
			b.emit(registry.Op{"op": "add_alias", "target": cur.ID, "alias": al}, opConf(n, false, 0.4), n, c.ev)
		}
	}
	if par != "" && cur.Parent == nil && ids[par] != cur.ID {
		conf := 0.6
		if c.hasParentConf {
			conf = c.parentConf
		}
		b.emit(registry.Op{"op": "set_parent", "target": cur.ID, "parent": ids[par]}, conf, n, c.ev)
	}
}

// propOps proposes one property, or aliases for the property it is bound to.
func (d *Discovery) propOps(ctx context.Context, b *opsBuilder, o *registry.Ontology, p *prop, ids map[string]string) {
	n := len(p.pairs)
	if p.bound != "" {
		cur := o.Properties[p.bound]
		known := strset{}
		for _, x := range append([]string{cur.Label}, cur.Aliases...) {
			known[knowledge.PredKey(strings.TrimLeft(x, "~"))] = true
		}
		for _, al := range append([]string{p.label}, p.aliases...) {
			k := knowledge.PredKey(strings.TrimLeft(al, "~"))
			if known[k] {
				continue
			}
			al2 := al
			if p.boundInv {
				if strings.HasPrefix(al, "~") {
					al2 = strings.TrimLeft(al, "~")
				} else {
					al2 = "~" + strings.TrimLeft(al, "~")
				}
			}
			b.emit(registry.Op{"op": "add_alias", "target": cur.ID, "alias": al2}, opConf(n, false, 0.4), n, p.ev)
			known[k] = true
		}
		return
	}
	dom, okD := ids[p.domain]
	rng, okR := ids[p.rng]
	if !okD || (p.kind == "object" && !okR) {
		return
	}
	pid := textutil.NewIDIn(ctx, "prp")
	op := registry.Op{"op": "add_property", "id": pid, "kind": p.kind, "label": p.label, "definition": p.definition,
		"aliases": basic.Anys(p.aliases), "domain": dom, "cardinality": p.cardinality, "range": p.datatype}
	if p.kind == "object" {
		op["range"] = rng
	} else {
		op["enum_values"] = basic.Anys(p.enumValues)
	}
	b.emit(op, opConf(n, false, 0.45), n, p.ev)
	if p.kind == "data" && p.isKey {
		b.emit(registry.Op{"op": "set_key", "target": dom, "property": pid}, 0.6, n, p.ev)
	}
}

// disjointOps proposes disjointness between siblings with three or more instances each and none in common.
func (d *Discovery) disjointOps(b *opsBuilder, o *registry.Ontology, ids map[string]string) {
	byParent := map[string][]string{}
	var parents []string
	for _, k := range d.clOrder {
		if p := d.parent[k]; p != "" {
			if _, ok := byParent[p]; !ok {
				parents = append(parents, p)
			}
			byParent[p] = append(byParent[p], k)
		}
	}
	for _, p := range parents {
		sibs := byParent[p]
		sort.SliceStable(sibs, func(i, j int) bool { return d.cl[sibs[i]].label < d.cl[sibs[j]].label })
		for i, a := range sibs {
			for _, c := range sibs[i+1:] {
				ia, ic := d.cl[a].inst, d.cl[c].inst
				ca := o.Classes[ids[a]]
				if min(len(ia), len(ic)) < 3 || ia.inter(ic) > 0 ||
					(ca != nil && slices.Contains(ca.DisjointWith, ids[c])) {
					continue
				}
				ev := append(append([]evRow(nil), first(d.cl[a].ev)...), first(d.cl[c].ev)...)
				b.emit(registry.Op{"op": "set_disjoint", "a": ids[a], "b": ids[c], "value": true}, 0.6,
					min(len(ia), len(ic)), ev)
			}
		}
	}
}

// first is the first evidence row, if any.
func first(ev []evRow) []evRow {
	if len(ev) > 1 {
		return ev[:1]
	}
	return ev
}
