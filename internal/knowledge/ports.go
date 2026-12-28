// The seams to the other domains. Knowledge reads the ontology from the registry, writes review items, tags and
// rules through the review domain and reads document titles and dates from ingest. Each is a small interface, the
// in-memory implementations in mem.go serve tests and a process that runs without those domains.

package knowledge

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Class is one class of the ontology.
type Class struct {
	ID         string
	Label      string
	Definition string
	Aliases    []string
	Parent     string
	Key        string
	Status     string
	Origin     string
	Locked     bool
	MergedInto string
}

// Property is one property of the ontology.
type Property struct {
	ID          string
	Label       string
	Definition  string
	Aliases     []string
	Kind        string
	Domain      string
	Range       string
	Cardinality string
	EnumValues  []string
	Status      string
	Origin      string
	Locked      bool
	MergedInto  string
}

// Ontology answers class and property lookups and subsumption, as of the context's point of view.
type Ontology interface {
	Class(id string) (Class, bool)
	Property(id string) (Property, bool)
	Classes() []string
	Properties() []Property
	IsA(class, ancestor string) bool
	Ancestors(class string) []string
	Descendants(class string) []string
	Version() string
}

// Registry gives the ontology as of the context's view (the registry domain implements it).
type Registry interface {
	Ontology(ctx context.Context) (Ontology, error)
}

// Item is one review item.
type Item struct {
	ID         string
	Kind       string
	TargetID   string
	Payload    map[string]any
	Status     string
	Priority   float64
	Confidence float64
}

// Rule is one active review rule (cannot_link, must_link, not_contradiction, block_fact, ...).
type Rule struct {
	ID      string
	Kind    string
	Payload map[string]any
}

// Review is what knowledge writes and reads in the review domain.
type Review interface {
	AddItem(ctx context.Context, it Item) (string, error)
	Items(ctx context.Context, kind string) ([]Item, error)
	SupersedeOpen(ctx context.Context, targetID string) error
	Tags(ctx context.Context) (map[string]string, error)
	SetTag(ctx context.Context, kind, targetID, tag, by string) error
	AddRule(ctx context.Context, kind string, payload map[string]any, by, source string) (string, error)
	ActiveRules(ctx context.Context, kind string) ([]Rule, error)
	DeactivateRule(ctx context.Context, id string) error
	// PurgeQuotes erases what items, suggestions and examples quote from documents that were purged, and the wording in
	// questions that a fact read from them raised.
	PurgeQuotes(ctx context.Context, docIDs, facts, quotes []string) error
}

// Document is what knowledge needs of a source document.
type Document = documents.Document

// Docs reads documents by id. The scope and the point in time are the context's, and ids that do not exist are left
// out.
type Docs interface {
	Documents(ctx context.Context, ids []string) (map[string]Document, error)
}
