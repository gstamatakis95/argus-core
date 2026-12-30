// Package documents is the port between the two layers of the design. Below it is a document store: it takes files in,
// keeps their text and answers searches over it, and it needs no model. Above it is the knowledge base: the facts,
// entities, relations and the ontology read out of those documents. The knowledge base reads documents only through
// Store, so another store can take the place of the one core ships.
//
// The least a store must give is a stable id, the text and the scope of each document. What it can do beyond that
// it says in Capabilities, and the knowledge base makes do without the rest. Every call names the scope, and a
// store must confine its answer to it.
package documents

import (
	"context"
	"errors"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// ErrNotFound marks a document that the store does not hold in the scope, or did not hold at the time asked about.
var ErrNotFound = fault.NotFound("document not found")

// ErrUnsupported marks a call that the store cannot answer, as its Capabilities say.
var ErrUnsupported = errors.New("not supported by this document store")

// Scope is the tenant and namespace a call works in.
type Scope = scope.Scope

// At is the time a read is about: what was true on a day (Valid) as the store knew it at an instant (Recorded).
// Both are ISO-8601 and empty means now.
type At struct {
	Valid    string
	Recorded string
}

// Now tells whether a read is about the present.
func (a At) Now() bool {
	return a == At{}
}

// Capabilities are what a store can do beyond the least.
type Capabilities struct {
	Revisions bool // an older revision keeps its own id and can still be read
	Offsets   bool // passages and segments carry exact offsets into the body
	History   bool // reads accept a time in the past
	Search    bool // the store ranks passages and documents for a text
	Feed      bool // Changes lists what happened, deletions included
}

// Document is one revision of a source. Body and Segments are filled by Get, and Body by List when it is asked for.
type Document struct {
	ID         string
	SourceRef  string // what the source is called where it came from, the same for every revision of it
	SourceType string // transcript, page or another kind of source
	Title      string
	Revision   int            // 1 for the first, 0 when the store counts none
	Superseded bool           // a newer revision of the same source exists
	Date       string         // the day the source is about, empty when it has none
	Period     Period         // when it holds, as far as its source or another one says
	CreatedAt  string         // when the store took it in
	Stamp      string         // changes whenever the text of this id changes
	Meta       map[string]any // what else the source says about itself
	Body       string
	Segments   []Segment
	Readers    []string // who may read it, empty for everyone in the namespace
}

// Name is the title, or the source reference of an untitled document.
func (d Document) Name() string {
	if d.Title != "" {
		return d.Title
	}
	return d.SourceRef
}

// Segment is a speaker's turn, a section or a table. Start and End count characters into the body of the document,
// or into the text of the passage it is listed in.
type Segment struct {
	ID      string
	Idx     int
	Start   int
	End     int
	Kind    string
	Speaker string
	Role    string
	Heading string
	TStart  string // the offset into a recording, as written
	Meta    map[string]any
}

// Passage is a span of a document small enough to be read or ranked by itself. A store leaves TableHeader empty. The
// reader of the knowledge layer (internal/kit/docs) fills it in, for whatever store there is.
type Passage struct {
	ID       string
	DocID    string
	Idx      int
	Start    int
	End      int
	Text     string
	Segments []Segment // the segments it overlaps, cut to it

	TableHeader string // the header row of a table that began before the passage and goes on in it
}

// The orders List knows.
const (
	Oldest     = "oldest"      // by the time the store took them in, the first one first
	Newest     = "newest"      // by the time the store took them in, the last one first
	LatestDate = "latest_date" // by the day they are about, the last one first
)

// Query selects documents. Every field narrows the answer and the zero value selects all revisions of all sources.
type Query struct {
	IDs        []string // nil for any, empty for none
	SourceRef  string
	SourceType string
	Text       string // words in the title or the body, letter case ignored
	Current    bool   // leave out superseded revisions
	Order      string // Oldest when empty
	Offset     int
	Limit      int  // 0 for no limit
	Body       bool // fill Body
	At         At
}

// PassageQuery selects passages by the documents they are in, nil for every document.
type PassageQuery struct {
	DocIDs   []string
	Segments bool // fill Segments
	At       At
}

// The kinds of change.
const (
	Put     = "put"     // a document was stored, or the text behind its id changed
	Deleted = "deleted" // a document is gone, and with Purged its words must go as well
	Readers = "readers" // who may read it changed
	Timed   = "timed"   // its period changed and its text did not
)

// Change is one thing that happened to a document. Cursor orders the changes of a scope and is passed back to
// Changes to go on after it.
type Change struct {
	Cursor    string
	Kind      string
	DocID     string
	SourceRef string
	Previous  string // for Put: the revision this one replaces
	Purged    bool
	By        string // who did it, and whether that is a human or an agent
	ByKind    string
}

// Store is a document store.
type Store interface {
	// Name says which store it is, for evidence to name.
	Name() string
	// Capabilities say what the store can do.
	Capabilities() Capabilities
	// Get reads one document with its body and segments, ErrNotFound when there is none.
	Get(ctx context.Context, s Scope, id string, at At) (*Document, error)
	// List reads documents without their segments.
	List(ctx context.Context, s Scope, q Query) ([]Document, error)
	// Count says how many documents a query selects, whatever its Offset and Limit.
	Count(ctx context.Context, s Scope, q Query) (int, error)
	// Passages reads passages, ordered by document and by their place in it.
	Passages(ctx context.Context, s Scope, q PassageQuery) ([]Passage, error)
	// Changes lists what happened after a cursor, oldest first and at most limit of them. The empty cursor is the
	// beginning. A change may be listed again and is never left out. ErrUnsupported without a feed.
	Changes(ctx context.Context, s Scope, after string, limit int) ([]Change, error)
	// Version changes whenever any document of the scope does.
	Version(ctx context.Context, s Scope) (string, error)
	// Search ranks passages, or whole documents, for a text, the best first. A superseded revision is never found.
	// ErrUnsupported without Search in the capabilities.
	Search(ctx context.Context, s Scope, q SearchQuery) ([]Hit, error)
}
