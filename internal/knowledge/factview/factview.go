// Package factview says how a fact, its ends, its property and its evidence read in an answer. Search, review, alerts,
// ask and the REST API all show facts, and all of them build them here, so a fact looks the same wherever it is read.
package factview

import (
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// maxShown is how many passages a fact carries in a list. The count beside them covers all.
const maxShown = 4

// Value is the value of a fact as a person reads it: the normalised form, which has one way to write a date or an
// amount, or the words of the source when normalising only changed their case.
func Value(d map[string]any) any {
	norm := loose.String(d["value_norm"])
	if raw := loose.String(d["value"]); norm == "" || strings.EqualFold(raw, norm) {
		return d["value"]
	}
	return norm
}

// Entity names an entity and its class.
type Entity struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	ClassID string     `json:"class_id"`
	Class   loose.Text `json:"class"`
}

// Property names a property and what it takes. An id the ontology does not know is its own label.
type Property struct {
	ID          string     `json:"id"`
	Label       string     `json:"label"`
	Kind        loose.Text `json:"kind"`
	Range       loose.Text `json:"range"`
	Cardinality loose.Text `json:"cardinality"`
}

// Fact is one fact with its ends resolved through merges. Object is nil for a fact with a value.
type Fact struct {
	ID              string     `json:"id"`
	Subject         *Entity    `json:"subject"`
	Object          *Entity    `json:"object"`
	Property        Property   `json:"property"`
	Value           any        `json:"value"`
	ValueNorm       loose.Text `json:"value_norm"`
	AssertionStatus string     `json:"assertion_status"`
	Confidence      float64    `json:"confidence"`
	State           string     `json:"state"`
	Review          string     `json:"review"`
	Flagged         bool       `json:"flagged"`
	Violations      []any      `json:"violations"`
	Support         any        `json:"support"`
	Locked          bool       `json:"locked"`
	Origin          loose.Text `json:"origin"`
	Speaker         loose.Text `json:"speaker"`
	SuggestedBy     loose.Text `json:"suggested_by"`
	ValidFrom       loose.Text `json:"valid_from"`
	ValidTo         loose.Text `json:"valid_to"`
	CreatedAt       loose.Text `json:"created_at"`
	Sentence        string     `json:"sentence,omitempty"` // the fact as told to a reader who does not have the source
	TimeSaid        string     `json:"-"`                  // the words that give the start, such as "last week"
	SourceDay       bool       `json:"-"`                  // whether ValidFrom is only the day of the source
}

// Evidence is one passage that says a fact.
type Evidence struct {
	ID         string     `json:"id"`
	TargetKind string     `json:"target_kind"`
	TargetID   string     `json:"target_id"`
	DocID      string     `json:"doc_id"`
	DocTitle   string     `json:"doc_title,omitempty"`
	Revision   int        `json:"revision"`
	Start      int        `json:"start"`
	End        int        `json:"end"`
	Quote      string     `json:"quote"`
	Speaker    loose.Text `json:"speaker"`
	Context    loose.Text `json:"context"`
}

// Cited is a fact with passages that say it, and how many there are.
type Cited struct {
	Fact
	Evidence      []Evidence `json:"evidence"`
	EvidenceCount int        `json:"evidence_count"`
}

// Vocabulary looks up the classes and properties facts are written in.
type Vocabulary interface {
	Class(id string) (knowledge.Class, bool)
	Property(id string) (knowledge.Property, bool)
}

// Graph is what one read loads once to show facts: the vocabulary, every entity and the review tags.
type Graph struct {
	Words    Vocabulary
	Entities map[string]store.Row
	Tags     map[string]string
}

// Resolve follows merges to the entity that stands for an id now, nil when there is none.
func (g *Graph) Resolve(id string) store.Row {
	return knowledge.Survivor(g.Entities, id)
}

// ReviewTag is the review tag of a fact or an entity.
func (g *Graph) ReviewTag(r store.Row) string {
	return knowledge.ReviewTag(r, g.Tags)
}

// ClassLabel is the label of a class, empty when the ontology does not know it.
func (g *Graph) ClassLabel(id string) string {
	c, _ := g.Words.Class(id)
	return c.Label
}

// Entity names an entity, nil for none.
func (g *Graph) Entity(e store.Row) *Entity {
	if e == nil {
		return nil
	}
	cid := store.Str(e, "class_id")
	return &Entity{ID: store.Str(e, "id"), Name: store.Str(e, "name"), ClassID: cid,
		Class: loose.Text(g.ClassLabel(cid))}
}

// Property names a property.
func (g *Graph) Property(id string) Property {
	p, ok := g.Words.Property(id)
	if !ok {
		return Property{ID: id, Label: id}
	}
	return Property{ID: id, Label: p.Label, Kind: loose.Text(p.Kind), Range: loose.Text(p.Range),
		Cardinality: loose.Text(p.Cardinality)}
}

// Fact shows one fact.
func (g *Graph) Fact(a store.Row) Fact {
	features := store.Map(a, "features")
	f := Fact{ID: store.Str(a, "id"), Subject: g.Entity(g.Resolve(store.Str(a, "subject_id"))),
		Object: g.Entity(g.Resolve(store.Str(a, "object_id"))), Property: g.Property(store.Str(a, "property_id")),
		Value: a["value"], ValueNorm: text(a, "value_norm"), AssertionStatus: store.Str(a, "assertion_status"),
		Confidence: store.Float(a, "confidence"), State: store.Str(a, "status"), Review: g.ReviewTag(a),
		Flagged: loose.Present(features["flagged"]), Violations: store.List(features, "violations"),
		Support: features["support"], Locked: store.Bool(a, "locked"), Origin: text(a, "origin"),
		Speaker: text(a, "speaker"), SuggestedBy: text(features, "suggested_by"), ValidFrom: text(a, "valid_from"),
		ValidTo: text(a, "valid_to"), CreatedAt: text(a, "created_at")}
	f.Sentence = store.Str(features, "sentence")
	f.TimeSaid = store.Str(store.Map(features, "temporal"), "phrase")
	f.SourceDay = f.ValidFrom != "" && !f.Locked && !loose.Present(features["temporal"])
	if f.Value == nil {
		f.Value = loose.OrNil(string(f.ValueNorm))
	}
	if f.Violations == nil {
		f.Violations = []any{}
	}
	return f
}

// Cite adds the first passages that say a fact, and counts all of them.
func (f Fact) Cite(evidence []Evidence) Cited {
	return f.CiteAll(evidence).short()
}

// CiteAll adds every passage that says a fact.
func (f Fact) CiteAll(evidence []Evidence) Cited {
	if evidence == nil {
		evidence = []Evidence{}
	}
	return Cited{Fact: f, Evidence: evidence, EvidenceCount: len(evidence)}
}

// short keeps the passages a list shows.
func (c Cited) short() Cited {
	c.Evidence = c.Evidence[:min(maxShown, len(c.Evidence))]
	return c
}

// Live tells whether a fact is in use: committed, or held for review.
func (f Fact) Live() bool {
	return f.State == "committed" || f.State == "pending"
}

// SubjectID is the id of what a fact is about, empty when it is gone.
func (f Fact) SubjectID() string {
	return f.Subject.id()
}

// ObjectID is the id of what a fact points to, empty for a fact with a value.
func (f Fact) ObjectID() string {
	return f.Object.id()
}

// SubjectName is the name of what a fact is about, empty when it is gone.
func (f Fact) SubjectName() string {
	return f.Subject.name()
}

// ObjectName is the name of what a fact points to, empty for a fact with a value.
func (f Fact) ObjectName() string {
	return f.Object.name()
}

// TouchesClass tells whether an end of a fact is of one of the classes. Every fact is when there is no set.
func (f Fact) TouchesClass(classes map[string]bool) bool {
	return classes == nil || f.Subject.in(classes) || f.Object.in(classes)
}

// Says is what a fact says of its subject: the name of its object, else its value.
func (f Fact) Says() any {
	if f.Object != nil {
		return f.Object.Name
	}
	return f.Value
}

// id is an entity's id, empty for none.
func (e *Entity) id() string {
	if e == nil {
		return ""
	}
	return e.ID
}

// name is an entity's name, empty for none.
func (e *Entity) name() string {
	if e == nil {
		return ""
	}
	return e.Name
}

// in tells whether an entity is of one of the classes.
func (e *Entity) in(classes map[string]bool) bool {
	return e != nil && classes[e.ClassID]
}

// EvidenceOf reads an evidence row.
func EvidenceOf(r store.Row) Evidence {
	return Evidence{ID: store.Str(r, "id"), TargetKind: store.Str(r, "target_kind"),
		TargetID: store.Str(r, "target_id"), DocID: store.Str(r, "doc_id"), Revision: int(store.Int(r, "revision")),
		Start: int(store.Int(r, "start")), End: int(store.Int(r, "end")), Quote: store.Str(r, "quote"),
		Speaker: text(r, "speaker"), Context: text(r, "context")}
}

// text reads a text that may be missing.
func text(r store.Row, k string) loose.Text {
	return loose.Text(store.Str(r, k))
}
