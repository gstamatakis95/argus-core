// Records over the other domains: their documents come from the document store, and what their fields say is written to
// the graph under classes and properties of the ontology.

package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// recordAuthor writes the facts of records.
const recordAuthor = "argus"

// openRecords opens the records over the documents and the graph.
func (d *Domains) openRecords(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, records.Schema, records.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, records.Tables...)
	if err != nil {
		return err
	}
	d.Records = &records.Service{Home: st, Jobs: d.Jobs, Docs: d.Docs, Graph: recordGraph{d}}
	return nil
}

// recordGraph is the graph as the records write to it.
type recordGraph struct{ d *Domains }

// Waits tells whether nothing goes to the graph unasked in the context's scope.
func (recordGraph) Waits(ctx context.Context) bool {
	s := kset.Effective(ctx)
	return s.GetExtraction().GetReadNew() == "none" || s.GetReview().GetMode() == "gated"
}

// Called maps ids of the ontology to labels.
func (g recordGraph) Called(ctx context.Context, ids []string) (map[string]string, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, id := range ids {
		switch e := o.Get(o.Resolve(id)).(type) {
		case *registry.ClassDef:
			out[id] = e.Label
		case *registry.PropertyDef:
			out[id] = e.Label
		}
	}
	return out, nil
}

// wording gives the rules of a kind their places in the ontology.
type wording struct {
	g    recordGraph
	o    *registry.Ontology
	kind string
	by   string
	why  string
}

// Words finds the classes and properties of a kind, and adds what is missing.
func (g recordGraph) Words(ctx context.Context, s records.Spec) (records.Spec, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return s, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return s, err
	}
	w := &wording{g: g, o: o, kind: "human", by: s.Author.GetId(), why: "for the records of the kind " + s.Name}
	if s.Author.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		w.kind = access.Agent
	}
	s.Class, s.Out, err = w.class(ctx, s.Class, s.Name, "Records with about the same fields, one entity for each")
	if err != nil || s.Out {
		return s, err
	}
	thingOf := map[string]records.Rule{}
	for i := range s.Rules {
		if r := &s.Rules[i]; r.Thing() {
			if err := w.thing(ctx, s, r); err != nil {
				return s, err
			}
			thingOf[r.Field] = *r
		}
	}
	for i := range s.Rules {
		if r := &s.Rules[i]; !r.Thing() {
			if err := w.fact(ctx, s, r, thingOf[r.About]); err != nil {
				return s, err
			}
		}
	}
	return s, nil
}

// class finds or adds a class. It is out when it was known and is no longer in the ontology.
func (w *wording) class(ctx context.Context, id, name, means string) (string, bool, error) {
	if id != "" {
		c, ok := w.o.Get(w.o.Resolve(id)).(*registry.ClassDef)
		if !ok || c.Status != "accepted" {
			return id, true, nil
		}
		return c.ID, false, nil
	}
	find := func() string {
		for _, c := range w.o.ActiveClasses() {
			if strings.EqualFold(c.Label, name) {
				return c.ID
			}
		}
		return ""
	}
	if id := find(); id != "" {
		return id, false, nil
	}
	err := w.edit(ctx, registry.Op{"op": "add_class", "label": name, "definition": means})
	return find(), false, err
}

// property finds or adds a property. A known one that no longer fits its class, because the rule names another class
// now, is looked for anew.
func (w *wording) property(ctx context.Context, id string, op registry.Op) (string, bool, error) {
	kind, domain := store.Str(op, "kind"), store.Str(op, "domain")
	fits := func(p *registry.PropertyDef) bool {
		return w.o.IsA(domain, p.Domain) && (kind == "data" || w.o.IsA(store.Str(op, "range"), p.Range))
	}
	if id != "" {
		p, ok := w.o.Get(w.o.Resolve(id)).(*registry.PropertyDef)
		if !ok || p.Status != "accepted" {
			return id, true, nil
		}
		if fits(p) {
			return p.ID, false, nil
		}
	}
	label := store.Str(op, "label")
	find := func() string {
		for _, p := range w.o.ActiveProperties(kind) {
			if strings.EqualFold(p.Label, label) && fits(p) {
				return p.ID
			}
		}
		return ""
	}
	if id := find(); id != "" {
		return id, false, nil
	}
	if c, ok := w.o.Get(store.Str(op, "range")).(*registry.ClassDef); ok && w.leads(label, domain) {
		label += " " + strings.ToLower(c.Label)
		op["label"] = label
		if id := find(); id != "" {
			return id, false, nil
		}
	}
	err := w.edit(ctx, op)
	return find(), false, err
}

// leads tells whether a class has a link with a name, which then leads to things of another class than the one wanted.
func (w *wording) leads(label, domain string) bool {
	return slices.ContainsFunc(w.o.ActiveProperties("object"), func(p *registry.PropertyDef) bool {
		return p.Domain == domain && strings.EqualFold(p.Label, label)
	})
}

// thing finds the class of a thing and the property that links records to it.
func (w *wording) thing(ctx context.Context, s records.Spec, r *records.Rule) error {
	var err error
	r.Class, r.Out, err = w.class(ctx, r.Class, r.Name, "Named in the field "+r.Field+" of "+s.Name)
	if err != nil || r.Out {
		return err
	}
	r.Property, r.Out, err = w.property(ctx, r.Property, registry.Op{"op": "add_property", "kind": "object",
		"label": r.Link, "definition": "The field " + r.Field + " of the record", "domain": s.Class,
		"range": r.Class, "cardinality": oneOrMany(r.Field)})
	return err
}

// fact finds the property of a fact about the record, or about one of its things.
func (w *wording) fact(ctx context.Context, s records.Spec, r *records.Rule, about records.Rule) error {
	domain := s.Class
	if r.About != "" {
		if r.Out = about.Out; r.Out {
			return nil
		}
		domain = about.Class
	}
	var err error
	r.Property, r.Out, err = w.property(ctx, r.Property, registry.Op{"op": "add_property", "kind": "data",
		"label": r.Name, "definition": "The field " + r.Field + " of the record", "domain": domain, "range": r.Range,
		"cardinality": oneOrMany(r.Field)})
	return err
}

// oneOrMany is how many values a field has in one record.
func oneOrMany(field string) string {
	if strings.Contains(field, "[]") {
		return "many"
	}
	return "one"
}

// edit changes the ontology on behalf of whoever set the kind up, and reads it again.
func (w *wording) edit(ctx context.Context, op registry.Op) error {
	r, err := w.g.d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	got, err := r.Edit(ctx, []registry.Op{op}, w.kind, w.by, w.why)
	if err != nil {
		return err
	}
	if len(got.Failed) > 0 {
		return fault.Invalid("The ontology does not take " + store.Str(op, "label") + ": " + got.Failed[0].Error)
	}
	reg, err := w.g.d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	w.o, err = reg.Ontology(ctx, "")
	return err
}

// Write brings the graph in line with a record.
func (g recordGraph) Write(ctx context.Context, e records.Entry) (string, json.RawMessage, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", nil, err
	}
	in := knowledge.RecordIn{DocID: e.Doc.ID, Older: e.Older, SourceRef: e.Doc.SourceRef, Kind: e.Kind,
		ClassID: e.Class, Names: e.Names, At: valueSpan(e.Doc, e.At), From: e.Doc.Start(), Changed: e.Changed,
		Claimed: e.Claimed}
	if len(e.Wrote) > 0 {
		if err := json.Unmarshal(e.Wrote, &in.Before); err != nil {
			return "", nil, err
		}
	}
	if e.Doc.Period.Set() {
		in.Source = &e.Doc
	}
	for i, t := range e.Things {
		in.Things = append(in.Things, knowledge.RecordThing{ClassID: t.Rule.Class, Name: t.Line.Value,
			At: valueSpan(e.Doc, t.Line), Entity: t.Entity, Self: t.Self})
		in.Facts = append(in.Facts, knowledge.RecordFact{PropertyID: t.Rule.Property, Subject: knowledge.Itself,
			Object: i, At: lineSpan(e.Doc, t.Line)})
	}
	for _, f := range e.Facts {
		in.Facts = append(in.Facts, knowledge.RecordFact{PropertyID: f.Rule.Property, Subject: f.About,
			Object: knowledge.Itself, Value: f.Line.Value, At: lineSpan(e.Doc, f.Line)})
	}
	out, err := k.WriteRecord(ctx, in, recordAuthor)
	if err != nil || out.Entity == "" {
		return "", nil, err
	}
	raw, err := json.Marshal(out)
	return out.Entity, raw, err
}

// lineSpan is a line of a record as evidence.
func lineSpan(d documents.Document, l records.Line) knowledge.Span {
	return knowledge.Span{DocID: d.ID, Start: l.Start, End: l.End, Quote: l.Quote}
}

// valueSpan is the value of a line as evidence.
func valueSpan(d documents.Document, l records.Line) knowledge.Span {
	quote := []rune(l.Quote)
	return knowledge.Span{DocID: d.ID, Start: l.ValueAt, End: l.ValueEnd,
		Quote: string(quote[l.ValueAt-l.Start : l.ValueEnd-l.Start])}
}
