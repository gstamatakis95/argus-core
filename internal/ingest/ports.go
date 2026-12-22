// The seams to other domains. Ingest owns documents and what is cut from them; what is derived from them
// (evidence, mentions, facts, entities) belongs to the knowledge domain, and reading facts out of a document to
// extraction. Each is an interface here, implemented there and faked in tests.

package ingest

import (
	"context"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
)

// Removal is what removing sources did to the derived data; the knowledge domain's answer, field for field.
type Removal struct {
	Evidence          int `json:"evidence"`
	Mentions          int `json:"mentions"`
	FactsRetracted    int `json:"facts_retracted"`
	FactsKept         int `json:"facts_kept"`
	FactsFlagged      int `json:"facts_flagged"`
	EntitiesOrphaned  int `json:"entities_orphaned"`
	TimelinesRejoined int `json:"timelines_rejoined"`
	Reopened          int `json:"reopened"`
	PurgedVersions    int `json:"purged_versions,omitempty"`
}

// DerivedData is the knowledge domain as ingest needs it.
type DerivedData interface {
	// SourcesRemoved settles what was derived from deleted documents (every revision of one source): their
	// mentions and evidence go, facts left with no evidence are retracted, orphaned entities set aside. With purge
	// the words are also erased from the version log.
	SourcesRemoved(ctx context.Context, docIDs []string, sourceRef, kind, author string, purge bool) (*Removal,
		error)
	// Revised re-points evidence of an older revision whose quote survives in the new body; the rest goes to
	// review, never deleted.
	Revised(ctx context.Context, oldDoc, newDoc, newBody string, revision int) error
	// Counts says how many facts and entities a document gave.
	Counts(ctx context.Context, docID string) (facts, entities int, err error)
}

// Run is the outcome of one discovery or population run.
type Run struct {
	ID     string
	Status string // done, failed
	Error  string
}

// Extractor reads facts out of stored documents: discovery proposes classes and properties, population extracts
// facts with the ontology as it is. Both take the request's models (resolved with llmgateway.Resolve on their side).
type Extractor interface {
	// HasOntology tells whether there is any active class to read with.
	HasOntology(ctx context.Context) (bool, error)
	// Discover looks for new classes and properties in the documents.
	Discover(ctx context.Context, docIDs []string, models *commonv1.Models) (Run, error)
	// Populate extracts facts from the documents and marks each one extracted.
	Populate(ctx context.Context, docIDs []string, models *commonv1.Models) (Run, error)
}
