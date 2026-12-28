// Running discovery: the schema view the extractor reads with, the extraction passes, one complete reading (or a
// consensus of several), and the ops handed over to be recorded.

package extraction

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// SchemaViewOf is the slice of an ontology shown to the extractor, with the reviewers' examples and refusals.
func SchemaViewOf(ctx context.Context, o *registry.Ontology, review knowledge.Review, closed bool,
	lexicon []string) (*SchemaView, error) {
	lab := func(id string) string {
		if c, ok := o.Classes[id]; ok && id != "" {
			return c.Label
		}
		return ""
	}
	v := &SchemaView{Closed: closed, TypeLexicon: lexicon}
	for _, c := range o.ActiveClasses() {
		parent := ""
		if c.Parent != nil {
			parent = lab(*c.Parent)
		}
		v.Classes = append(v.Classes, SchemaClass{Label: c.Label, Definition: c.Definition, Aliases: c.Aliases,
			Parent: parent, Examples: c.Examples})
	}
	for _, p := range o.ActiveProperties("") {
		rng := p.Range
		if p.Kind == "object" {
			rng = lab(p.Range)
		}
		v.Properties = append(v.Properties, SchemaProperty{Label: p.Label, Kind: p.Kind, Domain: lab(p.Domain),
			Range: rng, Definition: p.Definition, Aliases: p.Aliases, EnumValues: p.EnumValues,
			Cardinality: p.Cardinality})
	}
	if review == nil {
		return v, nil
	}
	rs, err := review.ActiveRules(ctx, "")
	if err != nil {
		return nil, err
	}
	taughtBy(v, o, rs)
	return v, nil
}

// taughtBy adds what reviewers taught to the view, in the words of the ontology. A correction about a class or property
// that is gone teaches nothing any more, and a label that was rejected and is in use again is not forbidden.
func taughtBy(v *SchemaView, o *registry.Ontology, rs []knowledge.Rule) {
	var examples []map[string]any
	for _, r := range rs {
		label, _ := r.Payload["label"].(string)
		switch r.Kind {
		case "fact_example", "type_example":
			if e := inWords(o, r.Payload); e != nil {
				examples = append(examples, e)
			}
		case "forbid_type", "forbid_term":
			if o.FindClass(label) == nil {
				v.Forbidden = append(v.Forbidden, label)
			}
		case "forbid_property":
			if o.FindProperty(label, "") == nil {
				v.ForbiddenProperties = append(v.ForbiddenProperties, label)
			}
		}
	}
	v.Examples = pickExamples(examples, 12)
}

// inWords is a correction with labels in the place of ids, nil when its class or property is not in use. Corrections
// kept before the entity was named hold its id as the object, which is left out.
func inWords(o *registry.Ontology, payload map[string]any) map[string]any {
	out := maps.Clone(payload)
	for _, field := range []string{"property", "class"} {
		id, ok := payload[field].(string)
		if !ok {
			continue
		}
		id = o.Resolve(id)
		if p, ok := o.Properties[id]; ok && p.Status == "accepted" {
			out[field] = p.Label
		} else if c, ok := o.Classes[id]; ok && c.Status == "accepted" {
			out[field] = c.Label
		} else {
			return nil
		}
	}
	if s, ok := out["object"].(string); ok && (strings.HasPrefix(s, "ent_") || s == "<nil>") {
		delete(out, "object")
	}
	return out
}

// pickExamples chooses which corrections go into the extraction prompt: round-robin over properties, the most
// corrected first, newest first within one, so a prompt of fixed size covers as many kinds of mistake as it can.
func pickExamples(payloads []map[string]any, n int) []map[string]any {
	by := map[string][]map[string]any{}
	for _, p := range payloads {
		k := fmt.Sprint(firstSet(p, "property", "label"))
		by[k] = append(by[k], p)
	}
	keys := basic.SortedKeys(by)
	sort.SliceStable(keys, func(i, j int) bool { return len(by[keys[i]]) > len(by[keys[j]]) })
	lanes := make([][]map[string]any, len(keys))
	for i, k := range keys {
		for _, v := range slices.Backward(by[k]) {
			lanes[i] = append(lanes[i], v)
		}
	}
	var out []map[string]any
	for len(out) < n {
		took := false
		for i := range lanes {
			if len(lanes[i]) > 0 && len(out) < n {
				out = append(out, lanes[i][0])
				lanes[i] = lanes[i][1:]
				took = true
			}
		}
		if !took {
			break
		}
	}
	return out
}

// firstSet is the first truthy field of a payload, empty when none is.
func firstSet(p map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := p[k]; ok && v != nil && v != "" {
			return v
		}
	}
	return ""
}

// Gather runs open, schema-aware extraction. A backend that learns type words from the corpus gets extra passes.
func (d *Discovery) Gather(ctx context.Context, be Backend, docIDs []string, o *registry.Ontology) (
	[]*DocExtraction, error) {
	var lexicon []string
	passes := 1
	if needsLexicon(be) {
		passes = d.p.MaxPasses
	}
	var dxs []*DocExtraction
	for range passes {
		view, err := SchemaViewOf(ctx, o, d.review, false, lexicon)
		if err != nil {
			return nil, err
		}
		prefetch(ctx, d.docs, be, docIDs, view, false)
		dxs = dxs[:0:0]
		for _, id := range docIDs {
			dx, err := ExtractDocument(ctx, d.docs, be, id, view)
			if err != nil {
				return nil, err
			}
			dxs = append(dxs, dx)
		}
		next := lexiconOf(dxs)
		if strings.Join(next, "\x00") == strings.Join(lexicon, "\x00") && len(next) == len(lexicon) {
			break
		}
		lexicon = next
	}
	names := classNames(o)
	tidyRefs(dxs, func(word string) bool { return names[textutil.NormLabel(word)] != "" })
	return dxs, nil
}

// lexiconOf lists the type words that two or more names (or a definition) carry.
func lexiconOf(dxs []*DocExtraction) []string {
	inst := map[string]strset{}
	add := func(k, v string) {
		if inst[k] == nil {
			inst[k] = strset{}
		}
		inst[k][v] = true
	}
	for _, dx := range dxs {
		for _, m := range dx.Mentions {
			if m.TypeLabel != "" && !m.Pronoun {
				add(textutil.NormLabel(m.TypeLabel), textutil.EntityKey(m.Text))
			}
		}
		for _, h := range dx.Hints {
			if h.Kind == "definition" {
				add(textutil.NormLabel(h.A), "#def1")
				add(textutil.NormLabel(h.A), "#def2")
			}
		}
	}
	var out []string
	for _, k := range basic.SortedKeys(inst) {
		if len(inst[k]) >= 2 {
			out = append(out, k)
		}
	}
	return out
}

// Result is what a discovery run did.
type Result struct {
	ChangesetID string
	Stats       map[string]any
}

// Run reads the documents, proposes the change set and, with auto-apply, applies it.
func (d *Discovery) Run(ctx context.Context, docIDs []string, runID, author string) (*Result, error) {
	if author == "" {
		author = "discovery"
	}
	o, err := d.reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	if err := d.loadRules(ctx); err != nil {
		return nil, err
	}
	views := d.p.Views
	vw, canView := d.backend.(Viewer)
	if views == 0 && canView {
		views = vw.DiscoveryViews()
	}
	if views <= 1 || !canView {
		dxs, err := d.Gather(ctx, d.backend, docIDs, o)
		if err != nil {
			return nil, err
		}
		d.read(ctx, dxs, o, nil)
	} else if err := d.consensus(ctx, docIDs, o, vw, views); err != nil {
		return nil, err
	}
	if d.err != nil {
		return nil, d.err
	}
	return d.proposer().propose(ctx, o, d.Ops(ctx, o), proposal{algorithm: "evidence", documents: len(docIDs),
		runID: runID, author: author, stats: d.stats()})
}

// proposer is what records this discovery's proposals.
func (d *Discovery) proposer() *proposer {
	return &proposer{reg: d.reg, review: d.review, autoApply: d.p.AutoApply}
}

// stats are the figures of the reading.
func (d *Discovery) stats() map[string]any {
	out := map[string]any{"dropped_ungrounded": d.dropped(), "facts_seen": d.factsSeen(), "backend": d.backend.Name()}
	if d.report != nil {
		out["consensus"] = d.report
	}
	return out
}

// read is one complete reading: consolidate the vocabulary, then cluster classes and properties.
func (d *Discovery) read(ctx context.Context, dxs []*DocExtraction, o *registry.Ontology, samples []int) {
	d.dxs = dxs
	d.canonicalize(ctx, dxs, samples)
	d.observe(dxs)
	d.classes(ctx, o)
	d.hierarchy(ctx)
	d.properties(ctx, o)
}

// dropped counts the facts the grounding filter dropped.
func (d *Discovery) dropped() int {
	n := 0
	for _, dx := range d.dxs {
		n += dx.Dropped
	}
	return n
}

// factsSeen counts the facts read.
func (d *Discovery) factsSeen() int {
	n := 0
	for _, dx := range d.dxs {
		n += len(dx.Facts)
	}
	return n
}
