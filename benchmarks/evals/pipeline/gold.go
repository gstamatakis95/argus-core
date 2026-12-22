// The gold set as the harness reads it, and getting it into a world: ingesting the documents and locating every
// tagged mention and fact in the stored (redacted) body, and seeding the gold ontology for the gold-schema setting.

package pipeline

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// Gold is a gold set with its indexes.
type Gold struct {
	Data       *gold.Set
	Version    string
	Classes    map[string]*gold.OClass
	Relations  map[string]*gold.ORelation
	Attributes map[string]*gold.OAttribute
	Entities   map[string]*gold.Entity
	Parent     map[string]string
}

// NewGold indexes a gold set.
func NewGold(s *gold.Set) *Gold {
	g := &Gold{Data: s, Version: s.GoldVersion, Classes: map[string]*gold.OClass{},
		Relations: map[string]*gold.ORelation{}, Attributes: map[string]*gold.OAttribute{},
		Entities: map[string]*gold.Entity{}, Parent: map[string]string{}}
	for _, c := range s.Ontology.Classes {
		g.Classes[c.ID], g.Parent[c.ID] = c, c.ParentID()
	}
	for _, r := range s.Ontology.Relations {
		g.Relations[r.ID] = r
	}
	for _, a := range s.Ontology.Attributes {
		g.Attributes[a.ID] = a
	}
	for _, e := range s.Entities {
		g.Entities[e.ID] = e
	}
	return g
}

// IsA tells whether gold class c is anc or below it.
func (g *Gold) IsA(c, anc string) bool {
	for c != "" {
		if c == anc {
			return true
		}
		c = g.Parent[c]
	}
	return false
}

// Docs lists the documents of some splits (all when none is named), in set order.
func (g *Gold) Docs(splits ...string) []*gold.Document {
	var out []*gold.Document
	for _, d := range g.Data.Documents {
		if len(splits) == 0 || contains(splits, d.Split) {
			out = append(out, d)
		}
	}
	return out
}

// contains tells whether a list holds a string.
func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// NormValue is a gold value as the pipeline normalises it (e-mail addresses redacted).
func (g *Gold) NormValue(prop string, v gold.Value) string {
	dt := g.Attributes[prop].Datatype
	s := v.String()
	if strings.Contains(s, "@") {
		out, _, _ := ingest.RegexRedactor{}.Redact(s)
		return out
	}
	if dt == "string" || dt == "enum" {
		dt = ""
	}
	_, n := knowledge.Normalize(s, dt)
	return n
}

// classDepth is how many gold classes c is a kind of, itself included.
func (g *Gold) classDepth(c string) int {
	n := 0
	for a := range g.Classes {
		if g.IsA(c, a) {
			n++
		}
	}
	return n
}

// GFact is a gold fact located in a stored document.
type GFact struct {
	Doc, S, P, O, Kind, Status string
	Start, End                 int
}

// Located is one gold document in a world: its stored id and its tagged mentions and facts.
type Located struct {
	GoldID     string
	DocID      string
	Mentions   []*Mention
	Facts      []GFact
	SourceType string
	Split      string
}

// LocatedSet is the located documents in ingest order.
type LocatedSet struct {
	Order []string
	By    map[string]*Located
}

// subset keeps some gold documents, in order.
func (l *LocatedSet) subset(ids []string) *LocatedSet {
	out := &LocatedSet{By: map[string]*Located{}}
	for _, id := range ids {
		out.Order = append(out.Order, id)
		out.By[id] = l.By[id]
	}
	return out
}

// all lists the located documents in order.
func (l *LocatedSet) all() []*Located {
	out := make([]*Located, len(l.Order))
	for i, id := range l.Order {
		out[i] = l.By[id]
	}
	return out
}

// ingestGold ingests gold documents and locates every tagged piece in the stored body.
func ingestGold(w *World, g *Gold, docs []*gold.Document) (*LocatedSet, error) {
	out := &LocatedSet{By: map[string]*Located{}}
	for _, d := range docs {
		var raw parse.RawDoc
		if d.SourceType == "transcript" {
			raw = parse.TranscriptJSON(d.Raw, d.ID)
		} else {
			storage, _ := d.Raw["storage"].(string)
			raw = parse.ConfluenceStorage(storage, d.ID, d.Title, map[string]any{"date": d.Date})
		}
		id, err := w.Ing.Ingest(w.Ctx, raw)
		if err != nil {
			return nil, err
		}
		row, err := w.Ing.Store().Get(w.Ctx, ingest.Documents, id)
		if err != nil {
			return nil, err
		}
		loc, err := locate(g, d, id, store.Str(row, "body"))
		if err != nil {
			return nil, err
		}
		out.Order = append(out.Order, d.ID)
		out.By[d.ID] = loc
	}
	return out, nil
}

// locate finds each piece of a gold document in its stored body.
func locate(g *Gold, d *gold.Document, docID, body string) (*Located, error) {
	loc := &Located{GoldID: d.ID, DocID: docID, SourceType: d.SourceType, Split: d.Split}
	cursor := 0
	for _, p := range d.Pieces {
		text, edits, _ := ingest.RegexRedactor{}.Redact(p.Text)
		i := strings.Index(body[cursor:], text)
		if i < 0 {
			return nil, fmt.Errorf("gold piece not found in %s: %q", d.ID, text)
		}
		pos := cursor + i
		cursor = pos + len(text)
		for _, m := range p.Mentions {
			loc.Mentions = append(loc.Mentions, &Mention{Doc: docID, Start: pos + ingest.Remap(m.Start, edits),
				End: pos + ingest.Remap(m.End, edits), Entity: m.Entity, Kind: m.Kind})
		}
		for _, f := range p.Facts {
			o := f.O
			if f.V != nil {
				o = g.NormValue(f.P, *f.V)
			}
			loc.Facts = append(loc.Facts, GFact{Doc: docID, S: f.S, P: f.P, O: o, Kind: f.Kind, Status: f.Status,
				Start: pos, End: pos + len(text)})
		}
	}
	return loc, nil
}

// seedGoldOntology gives the extractor O*: labels, definitions and a few curated aliases.
func seedGoldOntology(w *World, g *Gold) error {
	order := make([]*gold.OClass, len(g.Data.Ontology.Classes))
	copy(order, g.Data.Ontology.Classes)
	sort.SliceStable(order, func(i, j int) bool { return g.classDepth(order[i].ID) < g.classDepth(order[j].ID) })
	var ops []registry.Op
	for _, c := range order {
		var parent any
		if c.Parent != nil {
			parent = *c.Parent
		}
		ops = append(ops, registry.Op{"op": "add_class", "id": c.ID, "label": c.Label, "definition": c.Definition,
			"aliases": strs(c.Aliases), "parent": parent})
	}
	for _, r := range g.Data.Ontology.Relations {
		ops = append(ops, registry.Op{"op": "add_property", "id": r.ID, "kind": "object", "label": r.Label,
			"domain": r.Domain, "range": r.Range, "cardinality": r.Cardinality, "definition": r.Definition,
			"aliases": strs(r.Aliases)})
	}
	for _, a := range g.Data.Ontology.Attributes {
		ops = append(ops, registry.Op{"op": "add_property", "id": a.ID, "kind": "data", "label": a.Label,
			"domain": a.Domain, "range": a.Datatype, "cardinality": "one", "definition": a.Definition,
			"aliases": strs(a.Aliases), "enum_values": strs(a.EnumValues)})
		if a.Key {
			ops = append(ops, registry.Op{"op": "set_key", "target": a.Domain, "property": a.ID})
		}
	}
	for _, x := range g.Data.Ontology.Disjoint {
		ops = append(ops, registry.Op{"op": "set_disjoint", "a": x[0], "b": x[1], "value": true})
	}
	cs, err := w.Reg.St.Insert(w.Ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "seed",
		"author": "gold", "base_version": "0.0.0", "rationale": "gold schema"})
	if err != nil {
		return err
	}
	_, failed, _, err := w.Reg.ApplyOps(w.Ctx, ops, "seed", "gold", cs)
	if err == nil && len(failed) > 0 {
		err = fmt.Errorf("gold ontology did not apply: %v", failed)
	}
	return err
}

// strs turns strings into a JSON list.
func strs(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// IngestGold ingests gold documents and locates every tagged piece in the stored bodies.
func IngestGold(w *World, g *Gold, docs []*gold.Document) (*LocatedSet, error) {
	return ingestGold(w, g, docs)
}

// All lists the located documents in ingest order.
func (l *LocatedSet) All() []*Located {
	return l.all()
}
