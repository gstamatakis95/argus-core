// Repair: a text is read freely, and a fact that then fits no property, or one made for other kinds of things, gets a
// second look. A model picks among the properties that do fit, one way or the other, or says that none means the same,
// and the fact stays as it was read. No rule turns a relation around by the kinds of its two ends alone, because
// "Acme sued Alice" may just be something that the ontology has no property for.

package extraction

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// mostRepairs is how many properties a model picks from.
const mostRepairs = 12

// Repairer is a backend that can say which of several properties states what a sentence says.
type Repairer interface {
	// Repair returns the place of the option that says the same as the fact's quote, -1 when none does.
	Repair(ctx context.Context, f *RawFact, options []string) (int, error)
}

// Repair has the model pick among the options.
func (b *Model) Repair(ctx context.Context, f *RawFact, options []string) (int, error) {
	if len(options) == 0 || !settings.LLMOn(ctx, "repair") {
		return -1, nil
	}
	lines := make([]string, len(options))
	for i, o := range options {
		lines[i] = fmt.Sprintf("%d. %s", i, o)
	}
	data, err := b.call(ctx, "repair", stepPrompt(ctx, "repair").System, prompts.Fill("extraction/repair_message",
		"quote", f.Quote, "context", cmp.Or(f.Context, "n/a"), "fact", factText(f), "options",
		strings.Join(lines, "\n")), 0, objSchema(map[string]any{"index": tInteger}))
	if err != nil || data == nil {
		return -1, err
	}
	i := int(loose.Number(data, "index", -1))
	if i < 0 || i >= len(options) {
		return -1, nil
	}
	return i, nil
}

// mended is a fact as it is after its repair, with the property it goes to.
type mended struct {
	f   *RawFact
	ref propRef
	how string
}

// turned is a fact with its two ends in each other's place.
func turned(f *RawFact) *RawFact {
	g := *f
	g.Subject, g.SubjectType, g.Object, g.ObjectType = f.Object, f.ObjectType, f.Subject, f.SubjectType
	return &g
}

// reworded is a fact that says a property's name in place of the words that were read, which it remembers.
func reworded(f *RawFact, label string) *RawFact {
	g := *f
	g.Predicate, g.ReadAs = label, cmp.Or(f.ReadAs, f.Predicate)
	return &g
}

// repairRelation looks at a relation again that has no property, or one whose ends do not fit both of the classes. It
// returns nil when nothing better is found.
func (pp *population) repairRelation(ctx context.Context, f *RawFact, ref propRef, found bool, s, o string) *mended {
	if !pp.p.Repair || s == "" || o == "" {
		return nil
	}
	if found {
		if a, b := pp.sides(ref, s, o); a && b {
			return nil
		}
	}
	refs, options := pp.fitting(f, s, o)
	i := pp.pick(ctx, f, options)
	if i < 0 {
		return nil
	}
	g := reworded(f, pp.o.Properties[refs[i].id].Label)
	if refs[i].inv {
		g = turned(g)
	}
	return &mended{g, propRef{id: refs[i].id}, "repaired"}
}

// fitting are the object properties that fit the classes of a fact's two ends, one way or the other, each with what the
// fact would say.
func (pp *population) fitting(f *RawFact, s, o string) ([]propRef, []string) {
	var refs []propRef
	var options []string
	for _, p := range pp.closestTo(f.Predicate, "object") {
		for _, r := range []propRef{{id: p.ID}, {id: p.ID, inv: true}} {
			if a, b := pp.sides(r, s, o); !a || !b || len(refs) == mostRepairs {
				continue
			}
			from, to := f.Subject, f.Object
			if r.inv {
				from, to = to, from
			}
			refs = append(refs, r)
			options = append(options, optionLine(p, from, to))
		}
	}
	return refs, options
}

// repairAttribute looks at an attribute again that has no property, or one made for another kind of thing. It returns
// nil when nothing better is found.
func (pp *population) repairAttribute(ctx context.Context, f *RawFact, pid, s, dtype string) *mended {
	if !pp.p.Repair || s == "" || (pid != "" && pp.compatible(s, pp.o.Properties[pid].Domain)) {
		return nil
	}
	var ids, options []string
	for _, p := range pp.closestTo(f.Predicate, "data") {
		if pp.compatible(s, p.Domain) && knowledge.Compatible(p.Range, dtype) && len(ids) < mostRepairs {
			ids = append(ids, p.ID)
			options = append(options, optionLine(p, f.Subject, f.Value))
		}
	}
	i := pp.pick(ctx, f, options)
	if i < 0 {
		return nil
	}
	return &mended{reworded(f, pp.o.Properties[ids[i]].Label), propRef{id: ids[i]}, "repaired"}
}

// closestTo are the active properties of a kind, those whose names are spelled most like a predicate first.
func (pp *population) closestTo(predicate, kind string) []*registry.PropertyDef {
	ps := slices.Clone(pp.o.ActiveProperties(kind))
	v, score := pp.emb.Embed(predicate), map[string]float64{}
	for _, p := range ps {
		for _, l := range append([]string{p.Label}, p.Aliases...) {
			score[p.ID] = max(score[p.ID], textutil.Cosine(v, pp.emb.Embed(trimTilde(l))))
		}
	}
	slices.SortStableFunc(ps, func(a, b *registry.PropertyDef) int { return cmp.Compare(score[b.ID], score[a.ID]) })
	return ps
}

// optionLine shows what a fact would say with a property.
func optionLine(p *registry.PropertyDef, from, to string) string {
	line := "(" + from + ") -[" + p.Label + "]-> (" + to + ")"
	if p.Definition != "" {
		line += ": " + p.Definition
	}
	return line
}

// pick asks the backend which option says the same as the fact, -1 when none does or it cannot tell.
func (pp *population) pick(ctx context.Context, f *RawFact, options []string) int {
	r, ok := pp.be.(Repairer)
	if !ok || len(options) == 0 {
		return -1
	}
	i, err := r.Repair(ctx, f, options)
	if err != nil {
		pp.failure = cmp.Or(pp.failure, err)
		return -1
	}
	if i >= 0 {
		pp.inc("facts_repaired", 1)
	}
	return i
}
