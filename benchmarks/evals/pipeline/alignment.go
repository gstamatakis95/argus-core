// Linking and alignment (harness.build_alignment): predicted mentions and live facts read from the world, the
// predicted and gold schema elements with their extensions, and the matching of each kind.

package pipeline

import (
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// Config is EvalConfig.
type Config struct {
	Theta, Alpha       float64
	Split              string
	Bootstrap          int
	StabilityRuns      int
	CommitThreshold    float64
	Seed               int
	UseRules           bool
	JudgeN             int
	Subsample          bool
	StabilityResamples int
}

// DefaultConfig is the configuration the committed results were made with.
func DefaultConfig() Config {
	return Config{Theta: 0.5, Alpha: 0.5, Split: "test", Bootstrap: 1000, StabilityRuns: 3, CommitThreshold: 0.75,
		Seed: 13, UseRules: true, JudgeN: 40, Subsample: true, StabilityResamples: 400}
}

// predMentions reads the stored mentions of the documents, with each entity's current class, in the order the
// documents were read.
func (w *World) predMentions(docOrder []string) ([]*Mention, error) {
	pos := map[string]int{}
	for i, d := range docOrder {
		pos[d] = i
	}
	rows, err := w.rows(knowledge.Mentions, expr.In("doc_id", anys(docOrder)...))
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if pos[store.Str(a, "doc_id")] != pos[store.Str(b, "doc_id")] {
			return pos[store.Str(a, "doc_id")] < pos[store.Str(b, "doc_id")]
		}
		if store.Int(a, "start") != store.Int(b, "start") {
			return store.Int(a, "start") < store.Int(b, "start")
		}
		return store.Int(a, "end") < store.Int(b, "end")
	})
	cache := map[string]store.Row{}
	var out []*Mention
	for _, m := range rows {
		eid := store.Str(m, "entity_id")
		e, ok := cache[eid]
		if !ok {
			if e, err = w.K.Entity(w.Ctx, eid); err != nil {
				return nil, err
			}
			cache[eid] = e
		}
		if e != nil {
			out = append(out, &Mention{Doc: store.Str(m, "doc_id"), Start: int(store.Int(m, "start")),
				End: int(store.Int(m, "end")), Entity: store.Str(e, "id"), Class: store.Str(e, "class_id")})
		}
	}
	return out, nil
}

// anys turns strings into values for expr.In.
func anys(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// liveAssertions are the facts not rejected or retracted.
func (w *World) liveAssertions() ([]store.Row, error) {
	all, err := w.Assertions()
	if err != nil {
		return nil, err
	}
	var out []store.Row
	for _, a := range all {
		switch store.Str(a, "status") {
		case "committed", "pending", "superseded":
			out = append(out, a)
		}
	}
	return out, nil
}

// linkState is the alignment, the entity link and the matched mention pairs.
type linkState struct {
	al    *Alignment
	link  map[string]string
	pairs []MentionPair
	el    map[string][]*Element
}

// buildAlignment links entities and aligns the schema.
func buildAlignment(w *World, o *registry.Ontology, g *Gold, loc *LocatedSet, cfg Config, emb *embedCache) (
	*linkState, error) {
	var docOrder []string
	var gm []*Mention
	seenGold := map[string]bool{}
	for _, v := range loc.all() {
		docOrder = append(docOrder, v.DocID)
		for _, m := range v.Mentions {
			if m.Kind != "pronoun" {
				gm = append(gm, m)
				seenGold[m.Entity] = true
			}
		}
		for _, f := range v.Facts {
			seenGold[f.S] = true
		}
	}
	pm, err := w.predMentions(docOrder)
	if err != nil {
		return nil, err
	}
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	names, order := map[string]string{}, []string{}
	for _, e := range ents {
		names[store.Str(e, "id")] = store.Str(e, "name")
		order = append(order, store.Str(e, "id"))
	}
	var gnames []Pair
	for _, e := range g.Data.Entities {
		gnames = append(gnames, Pair{e.ID, e.Name})
	}
	link, pairs := linkEntities(pm, gm, names, gnames, order)
	el, err := elements(w, o, g, loc, ents, link, seenGold)
	if err != nil {
		return nil, err
	}
	al := newAlignment(cfg.Theta, cfg.Alpha, emb.e.Version())
	for _, k := range []struct {
		kind string
		inv  bool
	}{{"class", false}, {"relation", true}, {"attribute", false}} {
		m, ord := match(el["pred_"+k.kind], el["gold_"+k.kind], emb, cfg.Theta, cfg.Alpha, k.inv)
		al.set(k.kind, m, ord)
	}
	return &linkState{al: al, link: link, pairs: pairs, el: el}, nil
}

// extSet is extensions by element.
type extSet map[string]map[Pair]bool

// add puts a pair in an element's extension.
func (m extSet) add(k string, p Pair) {
	if m[k] == nil {
		m[k] = map[Pair]bool{}
	}
	m[k][p] = true
}

// classExtensions are the linked entities of each predicted class and its ancestors.
func classExtensions(o *registry.Ontology, ents []store.Row, link map[string]string) extSet {
	out := extSet{}
	for _, e := range ents {
		ge, ok := link[store.Str(e, "id")]
		if !ok {
			continue
		}
		cid := o.Resolve(store.Str(e, "class_id"))
		for _, c := range append([]string{cid}, o.Ancestors(cid)...) {
			out.add(c, Pair{ge, ""})
		}
	}
	return out
}

// propertyExtensions are the linked subject and object (or value) pairs of each predicted property.
func propertyExtensions(w *World, o *registry.Ontology, link map[string]string) (extSet, error) {
	out := extSet{}
	live, err := w.liveAssertions()
	if err != nil {
		return nil, err
	}
	for _, a := range live {
		s, ok := link[store.Str(a, "subject_id")]
		if store.Str(a, "assertion_status") != "asserted" || !ok {
			continue
		}
		pid := o.Resolve(store.Str(a, "property_id"))
		if ob := store.Str(a, "object_id"); ob != "" {
			if lo, ok := link[ob]; ok {
				out.add(pid, Pair{s, lo})
			}
		} else {
			out.add(pid, Pair{s, store.Str(a, "value_norm")})
		}
	}
	return out, nil
}

// elements builds the predicted and gold schema elements with their extensions.
func elements(w *World, o *registry.Ontology, g *Gold, loc *LocatedSet, ents []store.Row, link map[string]string,
	seenGold map[string]bool) (map[string][]*Element, error) {
	pcExt := classExtensions(o, ents, link)
	prExt, err := propertyExtensions(w, o, link)
	if err != nil {
		return nil, err
	}
	el := map[string][]*Element{}
	for _, c := range o.ActiveClasses() {
		el["pred_class"] = append(el["pred_class"], &Element{ID: c.ID, Label: c.Label, Aliases: c.Aliases,
			Ext: orEmpty(pcExt[c.ID]), Parent: basic.Deref(c.Parent), Definition: c.Definition})
	}
	for _, p := range o.ActiveProperties("") {
		kind := "pred_attribute"
		if p.Kind == "object" {
			kind = "pred_relation"
		}
		el[kind] = append(el[kind], &Element{ID: p.ID, Label: p.Label, Aliases: p.Aliases, Ext: orEmpty(prExt[p.ID]),
			Domain: p.Domain, Range: p.Range})
	}
	goldElements(g, loc, seenGold, el)
	return el, nil
}

// goldElements adds the gold schema elements with their extensions.
func goldElements(g *Gold, loc *LocatedSet, seenGold map[string]bool, el map[string][]*Element) {
	gExt := extSet{}
	for _, v := range loc.all() {
		for _, f := range v.Facts {
			if f.Status == "asserted" {
				gExt.add(f.P, Pair{f.S, f.O})
			}
		}
	}
	for _, c := range g.Data.Ontology.Classes {
		ext := map[Pair]bool{}
		for e := range seenGold {
			if g.IsA(g.Entities[e].Cls, c.ID) {
				ext[Pair{e, ""}] = true
			}
		}
		el["gold_class"] = append(el["gold_class"], &Element{ID: c.ID, Label: c.Label, Aliases: c.Aliases, Ext: ext,
			Parent: c.ParentID()})
	}
	for _, r := range g.Data.Ontology.Relations {
		el["gold_relation"] = append(el["gold_relation"], &Element{ID: r.ID, Label: r.Label, Aliases: r.Aliases,
			Ext: orEmpty(gExt[r.ID]), Domain: r.Domain, Range: r.Range})
	}
	for _, a := range g.Data.Ontology.Attributes {
		el["gold_attribute"] = append(el["gold_attribute"], &Element{ID: a.ID, Label: a.Label, Aliases: a.Aliases,
			Ext: orEmpty(gExt[a.ID]), Domain: a.Domain, Range: a.Datatype})
	}
}

// orEmpty is a set, empty for nil.
func orEmpty(m map[Pair]bool) map[Pair]bool {
	if m == nil {
		return map[Pair]bool{}
	}
	return m
}
