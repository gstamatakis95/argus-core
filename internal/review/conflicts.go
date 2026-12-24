// Trouble in the data (team.conflicts, team._dup_pairs, team._value_conflicts and active.clashing): several current
// values where a property takes one, a statement both asserted and denied, entities that look like one, schema
// elements with nearly the same name and agent ops refused on locked elements.

package review

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-core/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// valueKey is what a fact says: its object, else its normalised value, else its raw value as JSON.
func valueKey(a store.Row) string {
	if s := store.Str(a, "object_id"); s != "" {
		return s
	}
	if s := store.Str(a, "value_norm"); s != "" {
		return s
	}
	b, _ := json.Marshal(a["value"])
	return string(b)
}

// groups are rows grouped by a key, in the order the keys first came.
type groups struct {
	by    map[string][]store.Row
	order []string
}

// add puts a row in the group of a key.
func (g *groups) add(k string, a store.Row) {
	if g.by == nil {
		g.by = map[string][]store.Row{}
	}
	if _, ok := g.by[k]; !ok {
		g.order = append(g.order, k)
	}
	g.by[k] = append(g.by[k], a)
}

// differing are the groups in which two rows differ in what key says of them and hold at the same time.
func (g *groups) differing(key func(store.Row) string) [][]store.Row {
	var out [][]store.Row
	for _, k := range g.order {
		if rows := g.by[k]; slices.ContainsFunc(rows, func(a store.Row) bool {
			return slices.ContainsFunc(rows, func(b store.Row) bool { return key(a) != key(b) && together(a, b) })
		}) {
			out = append(out, rows)
		}
	}
	return out
}

// together tells whether two rows hold at the same time for a while.
func together(a, b store.Row) bool {
	return bitemporal.Overlaps(store.Str(a, "valid_from"), store.Str(a, "valid_to"), store.Str(b, "valid_from"),
		store.Str(b, "valid_to"))
}

// valueConflicts groups the live facts that cannot all be true: several current values of a property that takes
// one, and the same statement both asserted and denied.
func valueConflicts(ctx context.Context, rows []store.Row, o *registry.Ontology) ([][]store.Row, [][]store.Row) {
	var one, same groups
	for _, a := range rows {
		if !live(a) || !store.Holds(ctx, a, "") {
			continue
		}
		pid := store.Str(a, "property_id")
		st := store.Str(a, "assertion_status")
		if st == "asserted" || st == "negated" {
			same.add(store.Str(a, "subject_id")+"\x00"+pid+"\x00"+valueKey(a), a)
		}
		if p, ok := o.Properties[pid]; ok && p.Cardinality == "one" && st == "asserted" {
			one.add(store.Str(a, "subject_id")+"\x00"+pid, a)
		}
	}
	return one.differing(valueKey), same.differing(func(a store.Row) string {
		return store.Str(a, "assertion_status")
	})
}

// clashing are the ids of the facts in a conflict.
func clashing(ctx context.Context, rows []store.Row, o *registry.Ontology) map[string]bool {
	many, both := valueConflicts(ctx, rows, o)
	out := map[string]bool{}
	for _, g := range append(many, both...) {
		for _, a := range g {
			out[store.Str(a, "id")] = true
		}
	}
	return out
}

// DupPair is two entities that may be one.
type DupPair struct {
	Score float64          `json:"score"`
	A     *factview.Entity `json:"a"`
	B     *factview.Entity `json:"b"`
}

// nameKey is the name of an entity as cannot_link rules key it.
func nameKey(name string) string {
	return strings.ReplaceAll(textutil.NormName(name), " ", "")
}

// dupPairs lists likely duplicate entities, most alike first.
func (r *Review) dupPairs(ctx context.Context, v *view, limit int) ([]DupPair, error) {
	rules, err := r.ActiveRules(ctx, "cannot_link")
	if err != nil {
		return nil, err
	}
	noDup := map[[2]string]bool{}
	for _, ru := range rules {
		a, b := store.Str(ru.Payload, "a"), store.Str(ru.Payload, "b")
		noDup[[2]string{a, b}], noDup[[2]string{b, a}] = true, true
	}
	names := map[string][]string{}
	block := map[string][]string{}
	var tokens []string
	for _, id := range v.order {
		e := v.Entities[id]
		if store.Str(e, "status") != "active" {
			continue
		}
		for _, n := range append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...) {
			names[id] = append(names[id], textutil.Fold(n))
		}
		seen := map[string]bool{}
		for _, n := range names[id] {
			for _, t := range textutil.Words(n) {
				if !seen[t] && utf8.RuneCountInString(t) >= 3 {
					seen[t] = true
					if _, ok := block[t]; !ok {
						tokens = append(tokens, t)
					}
					block[t] = append(block[t], id)
				}
			}
		}
	}
	p := pairer{v: v, names: names, noDup: noDup, seen: map[[2]string]bool{}}
	for _, t := range tokens {
		p.block(block[t])
	}
	sort.SliceStable(p.out, func(i, j int) bool { return p.out[i].Score > p.out[j].Score })
	return p.out[:min(limit, len(p.out))], nil
}

// pairer scores the pairs of one name block at a time.
type pairer struct {
	v     *view
	names map[string][]string
	noDup map[[2]string]bool
	seen  map[[2]string]bool
	out   []DupPair
}

// block scores every new pair in a block of entities sharing a token.
func (p *pairer) block(ids []string) {
	if len(ids) > 40 {
		return
	}
	for i, a := range ids {
		for _, b := range ids[i+1:] {
			k := [2]string{min(a, b), max(a, b)}
			if p.seen[k] {
				continue
			}
			p.seen[k] = true
			if d, ok := p.pair(a, b); ok {
				p.out = append(p.out, d)
			}
		}
	}
}

// pair scores two entities, ok false when they are not alike enough or kept apart.
func (p *pairer) pair(a, b string) (DupPair, bool) {
	ea, eb := p.v.Entities[a], p.v.Entities[b]
	if p.noDup[[2]string{nameKey(store.Str(ea, "name")), b}] || p.noDup[[2]string{nameKey(store.Str(eb, "name")), a}] {
		return DupPair{}, false
	}
	if !knowledge.SameNumbers(store.Str(ea, "name"), store.Str(eb, "name")) {
		return DupPair{}, false
	}
	ca, cb := store.Str(ea, "class_id"), store.Str(eb, "class_id")
	related := p.v.o.IsA(ca, cb) || p.v.o.IsA(cb, ca)
	score := 0.0
	for _, x := range p.names[a] {
		for _, y := range p.names[b] {
			score = max(score, knowledge.SeqRatio(x, y))
		}
	}
	limit := 0.93
	if related {
		limit = 0.8
	}
	if score < limit {
		return DupPair{}, false
	}
	return DupPair{Score: basic.Round(score, 2), A: p.v.Entity(ea), B: p.v.Entity(eb)}, true
}

// liveFacts reads the facts in a live state.
func (r *Review) liveFacts(ctx context.Context) ([]store.Row, []store.Row, error) {
	if r.graph == nil {
		return nil, nil, nil
	}
	all, err := r.graph.Facts(ctx)
	if err != nil {
		return nil, nil, err
	}
	var out []store.Row
	for _, a := range all {
		if live(a) {
			out = append(out, a)
		}
	}
	return all, out, nil
}

// Conflicts counts what the conflicts screen lists: values, contradictions, duplicates, schema near-names and
// lock conflicts.
func (r *Review) Conflicts(ctx context.Context) (map[string]int, error) {
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	_, liveRows, err := r.liveFacts(ctx)
	if err != nil {
		return nil, err
	}
	many, both := valueConflicts(ctx, liveRows, v.o)
	dups, err := r.dupPairs(ctx, v, 40)
	if err != nil {
		return nil, err
	}
	locks, err := r.st.Count(ctx, Items, expr.And(InState(StateOpen),
		expr.Eq("kind", "lock_conflict")))
	if err != nil {
		return nil, err
	}
	out := map[string]int{"values": len(many), "contradictions": len(both), "duplicates": len(dups),
		"schema": min(30, schemaNearNames(v.o)), "locks": locks}
	out["total"] = out["values"] + out["contradictions"] + out["duplicates"] + out["schema"] + out["locks"]
	return out, nil
}

// schemaNearNames counts the pairs of classes, or of properties of one domain, that share or nearly share a name.
func schemaNearNames(o *registry.Ontology) int {
	type el struct {
		kind, label, domain string
		names               map[string]bool
	}
	var els []el
	for _, c := range o.ActiveClasses() {
		els = append(els, el{"class", c.Label, "", lowerSet(c.Label, c.Aliases)})
	}
	for _, p := range o.ActiveProperties("") {
		els = append(els, el{"property", p.Label, p.Domain, lowerSet(p.Label, p.Aliases)})
	}
	n := 0
	for i, a := range els {
		for _, b := range els[i+1:] {
			if a.kind != b.kind || (a.kind == "property" && a.domain != b.domain) {
				continue
			}
			score := knowledge.SeqRatio(strings.ToLower(a.label), strings.ToLower(b.label))
			for k := range a.names {
				if b.names[k] {
					score = 1
				}
			}
			if score >= 0.84 {
				n++
			}
		}
	}
	return n
}

// lowerSet is the lower-cased label and aliases of an element.
func lowerSet(label string, aliases []string) map[string]bool {
	out := map[string]bool{strings.ToLower(label): true}
	for _, a := range aliases {
		out[strings.ToLower(a)] = true
	}
	return out
}

// Clashing are the ids of the live facts that cannot all be true: two values for a property that takes one, or
// the same statement both asserted and denied (active.clashing, for the active-review evaluation).
func Clashing(ctx context.Context, rows []store.Row, o *registry.Ontology) map[string]bool {
	return clashing(ctx, rows, o)
}
