// Running discovery: the schema view the extractor reads with, the extraction passes, one complete reading (or a
// consensus of several), and the proposal: ops validated on a copy of the ontology, recorded as a change set in
// the registry and, with auto-apply, applied at once.

package extraction

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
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
	var examples []map[string]any
	for _, r := range rs {
		switch r.Kind {
		case "fact_example", "type_example":
			examples = append(examples, r.Payload)
		case "forbid_type", "forbid_term":
			s, _ := r.Payload["label"].(string)
			v.Forbidden = append(v.Forbidden, s)
		}
	}
	v.Examples = PickExamples(examples, 12)
	return v, nil
}

// PickExamples chooses which corrections go into the extraction prompt: round-robin over properties, the most
// corrected first, newest first within one, so a prompt of fixed size covers as many kinds of mistake as it can.
func PickExamples(payloads []map[string]any, n int) []map[string]any {
	by := map[string][]map[string]any{}
	for _, p := range payloads {
		k := fmt.Sprint(firstSet(p, "property", "label"))
		by[k] = append(by[k], p)
	}
	keys := sortedKeys(by)
	sort.SliceStable(keys, func(i, j int) bool { return len(by[keys[i]]) > len(by[keys[j]]) })
	lanes := make([][]map[string]any, len(keys))
	for i, k := range keys {
		for j := len(by[k]) - 1; j >= 0; j-- {
			lanes[i] = append(lanes[i], by[k][j])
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

// Gather runs open, schema-aware extraction; a backend that learns type words from the corpus gets extra passes.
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
		Prefetch(ctx, d.docs, be, docIDs, view, false)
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
				add(textutil.NormLabel(m.TypeLabel), NameKey(m.Text))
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
	for _, k := range sortedKeys(inst) {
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
	ops := d.Ops(ctx, o)
	if ops, err = d.dropRejected(ctx, o, ops); err != nil {
		return nil, err
	}
	return d.propose(ctx, o, ops, docIDs, runID, author)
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

// proposed is one op with what backs it.
type proposed struct {
	op         registry.Op
	confidence float64
	support    int
	evidence   []evRow
	err        string
}

// dropRejected leaves out what a reviewer already rejected.
func (d *Discovery) dropRejected(ctx context.Context, o *registry.Ontology, ops []proposed) ([]proposed, error) {
	if d.review == nil {
		return ops, nil
	}
	rs, err := d.review.ActiveRules(ctx, "rejected_op")
	if err != nil || len(rs) == 0 {
		return ops, err
	}
	rejected := strset{}
	for _, r := range rs {
		s, _ := r.Payload["signature"].(string)
		rejected[s] = true
	}
	preview := o.Copy()
	for _, it := range ops {
		_, _ = preview.Apply(store.Normalize(it.op).(map[string]any), "seed")
	}
	var out []proposed
	for _, it := range ops {
		if !rejected[OpSignature(it.op, preview)] {
			out = append(out, it)
		}
	}
	return out, nil
}

// OpSignature is the label-based identity of a proposal, stable across runs (ids of new elements are not).
func OpSignature(op registry.Op, o *registry.Ontology) string {
	lab := func(x any) string { return sigLabel(o, x) }
	str := func(k string) string { s, _ := op[k].(string); return s }
	switch k := str("op"); k {
	case "add_class":
		return "add_class|" + textutil.NormLabel(str("label"))
	case "add_property":
		kind := str("kind")
		if kind == "" {
			kind = "object"
		}
		return "add_property|" + kind + "|" + textutil.NormLabel(str("label")) + "|" + lab(op["domain"])
	case "add_alias":
		return "add_alias|" + lab(op["target"]) + "|" + textutil.NormLabel(strings.TrimLeft(str("alias"), "~"))
	case "set_parent":
		return "set_parent|" + lab(op["target"]) + "|" + lab(op["parent"])
	case "set_disjoint":
		ab := []string{lab(op["a"]), lab(op["b"])}
		sort.Strings(ab)
		return "set_disjoint|" + strings.Join(ab, "|")
	default:
		var parts []string
		for _, f := range []string{"target", "source", "property"} {
			if v, ok := op[f]; ok && v != nil && v != "" {
				parts = append(parts, lab(v))
			}
		}
		return k + "|" + strings.Join(parts, "|")
	}
}

// sigLabel is the normalised label of the element an op field names, or of the field's own text.
func sigLabel(o *registry.Ontology, x any) string {
	s, _ := x.(string)
	if el := o.Get(s); el != nil && s != "" {
		if c, ok := el.(*registry.ClassDef); ok {
			return textutil.NormLabel(c.Label)
		}
		if p, ok := el.(*registry.PropertyDef); ok {
			return textutil.NormLabel(p.Label)
		}
	}
	if x == nil {
		return ""
	}
	return textutil.NormLabel(fmt.Sprint(x))
}

// propose validates the ops on a copy, records the change set and applies it when auto-apply is on.
func (d *Discovery) propose(ctx context.Context, o *registry.Ontology, ops []proposed, docIDs []string,
	runID, author string) (*Result, error) {
	sim := o.Copy()
	var good, locks, invalid []proposed
	for _, it := range ops {
		op := store.Normalize(it.op).(map[string]any)
		_, err := sim.Apply(op, "agent")
		var oe *registry.OpError
		switch {
		case err == nil:
			good = append(good, proposed{op: op, confidence: it.confidence, support: it.support,
				evidence: it.evidence})
		case errors.As(err, &oe) && oe.Code == "locked":
			it.err = err.Error()
			locks = append(locks, it)
		case errors.As(err, &oe):
			it.err = err.Error()
			invalid = append(invalid, it)
		default:
			return nil, err
		}
	}
	if err := d.askAbout(ctx, "lock_conflict", locks); err != nil {
		return nil, err
	}
	stats := map[string]any{"documents": len(docIDs), "ops": len(good), "lock_conflicts": len(locks),
		"invalid": len(invalid), "dropped_ungrounded": d.dropped(), "facts_seen": d.factsSeen(),
		"backend": d.backend.Name()}
	if d.report != nil {
		stats["consensus"] = d.report
	}
	if len(good) == 0 {
		return &Result{Stats: stats}, nil
	}
	cs, err := d.record(ctx, o, good, len(docIDs), runID, author, stats)
	if err != nil {
		return nil, err
	}
	if d.p.AutoApply {
		applied, version, err := d.apply(ctx, cs, good, author)
		if err != nil {
			return nil, err
		}
		stats["applied"], stats["version"] = applied, version
	}
	return &Result{ChangesetID: cs, Stats: stats}, nil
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

// askAbout opens a review item for each refused op: a lock_conflict would change what a person locked, and a
// planned_conflict clashes with a change planned for a later day.
func (d *Discovery) askAbout(ctx context.Context, kind string, refused []proposed) error {
	if d.review == nil {
		return nil
	}
	for _, lc := range refused {
		target, _ := lc.op["target"].(string)
		it := knowledge.Item{Kind: kind, TargetID: target, Status: "open", Priority: 0.9,
			Confidence: lc.confidence, Payload: map[string]any{"op": lc.op, "error": lc.err}}
		if _, err := d.review.AddItem(ctx, it); err != nil {
			return err
		}
	}
	return nil
}

// record writes the proposed change set and its ops.
func (d *Discovery) record(ctx context.Context, o *registry.Ontology, good []proposed, nDocs int, runID,
	author string, stats map[string]any) (string, error) {
	st := d.reg.St
	cs, err := st.Insert(ctx, registry.ChangeSets, store.Row{"status": "proposed", "kind": "discovery",
		"author": author, "base_version": o.VersionString(), "rationale": fmt.Sprintf("Discovery over %d documents",
			nDocs), "run_id": nullable(runID), "stats": stats})
	if err != nil {
		return "", err
	}
	rows := make([]store.Row, len(good))
	for i, it := range good {
		ev := make([]any, len(it.evidence))
		for j, e := range it.evidence {
			ev[j] = e
		}
		rows[i] = store.Row{"changeset_id": cs, "idx": i, "op": it.op, "status": "proposed",
			"confidence": pyRound(it.confidence, 3), "support": it.support, "evidence": ev}
	}
	return cs, st.InsertMany(ctx, registry.ChangeOps, rows)
}

// apply applies a proposed agent change set at once; its ops stay applied until a person looks at them.
func (d *Discovery) apply(ctx context.Context, cs string, good []proposed, author string) (int, string, error) {
	st := d.reg.St
	ops := make([]registry.Op, len(good))
	for i, it := range good {
		ops[i] = it.op
	}
	applied, failed, version, err := d.reg.ApplyOps(ctx, ops, "agent", author, cs)
	if err != nil {
		return 0, "", err
	}
	bad := map[int]string{}
	var clashes []proposed
	for _, f := range failed {
		bad[f.Index] = f.Err
		if f.Code == "planned" {
			c := good[f.Index]
			c.err = f.Err
			clashes = append(clashes, c)
		}
	}
	if err := d.askAbout(ctx, "planned_conflict", clashes); err != nil {
		return 0, "", err
	}
	for i := range good {
		vals := store.Row{"status": "applied", "note": nil}
		if msg, ok := bad[i]; ok {
			vals = store.Row{"status": "skipped", "note": msg}
		}
		where := expr.And(expr.Eq("changeset_id", cs), expr.Eq("idx", i))
		if _, err := st.Update(ctx, registry.ChangeOps, where, "", vals); err != nil {
			return 0, "", err
		}
	}
	vals := store.Row{"status": "rejected", "decided_at": store.Now(), "version_after": nil}
	if len(applied) > 0 {
		vals = store.Row{"status": "applied", "decided_at": store.Now(), "version_after": version}
	}
	if _, err := st.Update(ctx, registry.ChangeSets, expr.Eq("id", cs), "", vals); err != nil {
		return 0, "", err
	}
	return len(applied), version, nil
}

// nullable maps the empty string to nil.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// pyRound rounds half to even at a number of decimals, as Python's round does for the values seen here.
func pyRound(x float64, n int) float64 {
	p := math.Pow(10, float64(n))
	return math.RoundToEven(x*p) / p
}
