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
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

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

// Following a store that keeps no feed: its documents are compared with what was read from it last. The comparison
// runs when somebody asks for it and reads ids and stamps only.

// Seen is what is remembered of a document between two comparisons.
type Seen struct {
	SourceRef string
	Stamp     string
}

// Compare lists the changes that lead from what was seen to what the store holds now, deletions first. The changes
// carry no cursor.
func Compare(ctx context.Context, st Store, s Scope, seen map[string]Seen) ([]Change, error) {
	docs, err := st.List(ctx, s, Query{Order: Oldest})
	if err != nil {
		return nil, err
	}
	here, newest := map[string]bool{}, map[string]string{}
	var puts []Change
	for _, d := range docs {
		here[d.ID] = true
		if old, ok := seen[d.ID]; !ok || old.Stamp != d.Stamp {
			c := Change{Kind: Put, DocID: d.ID, SourceRef: d.SourceRef, ByKind: "agent", By: st.Name()}
			if ok {
				c.Previous = d.ID
			} else {
				c.Previous = newest[d.SourceRef]
			}
			puts = append(puts, c)
		}
		newest[d.SourceRef] = d.ID
	}
	var out []Change
	for id, old := range seen {
		if !here[id] {
			out = append(out, Change{Kind: Deleted, DocID: id, SourceRef: old.SourceRef, ByKind: "agent",
				By: st.Name()})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.SourceRef < b.SourceRef || (a.SourceRef == b.SourceRef && a.DocID < b.DocID)
	})
	return append(out, puts...), nil
}

// Evidence that stands alone: a quote keeps enough to be shown without the store, and to be checked with it. A store
// that cannot show the revision that was read makes a check impossible, which is not the same as a wrong quote.

// Verdict is the outcome of checking a quote.
type Verdict string

// The verdicts.
const (
	Holds       Verdict = "holds"        // the document says it where the evidence points
	Moved       Verdict = "moved"        // the document says it somewhere else
	Missing     Verdict = "missing"      // the document does not say it
	CannotCheck Verdict = "cannot_check" // the store cannot show the text that was read
)

// Quote cuts a span of characters out of a text, empty when the span is not inside it.
func Quote(body string, start, end int) string {
	r := []rune(body)
	if start < 0 || end > len(r) || start >= end {
		return ""
	}
	return string(r[start:end])
}

// Find is where a quote starts in a text, counted in characters, -1 when the text does not contain it.
func Find(body, quote string) int {
	before, _, ok := strings.Cut(body, quote)
	if !ok {
		return -1
	}
	return len([]rune(before))
}

// Check compares a quote with what the document says from start on.
func Check(ctx context.Context, st Store, s Scope, docID, quote string, start int) (Verdict, error) {
	d, err := st.Get(ctx, s, docID, At{})
	switch {
	case errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnsupported):
		return CannotCheck, nil
	case err != nil:
		return "", err
	case d.Body == "":
		return CannotCheck, nil
	case st.Capabilities().Offsets && Quote(d.Body, start, start+len([]rune(quote))) == quote:
		return Holds, nil
	case !strings.Contains(d.Body, quote):
		if st.Capabilities().Revisions {
			return Missing, nil
		}
		return CannotCheck, nil
	case !st.Capabilities().Offsets:
		return Holds, nil
	}
	return Moved, nil
}

// A document store in memory, for tests and for running the knowledge base without a database. It can also play a
// store that does less: made with fewer capabilities it keeps one text per source, hides offsets or has no feed.

// Input is a document to store in Memory.
type Input struct {
	SourceRef  string
	SourceType string
	Title      string
	Date       string
	Body       string
	Meta       map[string]any
	Segments   []Segment
	Readers    []string
}

// memScope is what one scope holds.
type memScope struct {
	docs    []*Document
	cut     map[string][]Passage
	changes []Change
	next    int
}

// Memory is a document store in memory. Its zero value is not usable, call NewMemory.
type Memory struct {
	caps   Capabilities
	mu     sync.RWMutex
	scopes map[Scope]*memScope
}

var _ Store = (*Memory)(nil)

// NewMemory makes an empty store with revisions, offsets and a feed.
func NewMemory() *Memory {
	return NewMemoryWith(Capabilities{Revisions: true, Offsets: true, Feed: true})
}

// NewMemoryWith makes an empty store that can do only what is said. It never keeps history and never ranks.
func NewMemoryWith(c Capabilities) *Memory {
	c.History, c.Search = false, false
	return &Memory{caps: c, scopes: map[Scope]*memScope{}}
}

// Name is memory.
func (m *Memory) Name() string {
	return "memory"
}

// Capabilities say what the store was made with.
func (m *Memory) Capabilities() Capabilities {
	return m.caps
}

// in returns what a scope holds, creating it. The caller holds the lock.
func (m *Memory) in(s Scope) *memScope {
	if m.scopes[s] == nil {
		m.scopes[s] = &memScope{}
	}
	return m.scopes[s]
}

// log appends a change. The caller holds the lock.
func (sc *memScope) log(c Change) {
	c.Cursor = strconv.Itoa(len(sc.changes) + 1)
	sc.changes = append(sc.changes, c)
}

// Put stores a document and returns its id. The same text under the same source reference changes nothing, another
// text is a new revision, or takes the place of the old one in a store without revisions.
func (m *Memory) Put(s Scope, in Input) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	sc := m.in(s)
	var prev *Document
	for _, d := range sc.docs {
		if d.SourceRef == in.SourceRef && !d.Superseded {
			prev = d
		}
	}
	if prev != nil && prev.Body == in.Body {
		return prev.ID
	}
	sum := sha256.Sum256([]byte(in.Body))
	d := &Document{SourceRef: in.SourceRef, SourceType: in.SourceType, Title: in.Title, Revision: 1, Date: in.Date,
		CreatedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00"), Stamp: hex.EncodeToString(sum[:]),
		Meta: in.Meta, Body: in.Body, Segments: in.Segments, Readers: in.Readers}
	change := Change{Kind: Put, SourceRef: in.SourceRef, ByKind: "agent", By: "memory"}
	switch {
	case prev == nil || m.caps.Revisions:
		sc.next++
		d.ID = fmt.Sprintf("mem_%04d", sc.next)
		if prev != nil {
			prev.Superseded, d.Revision, change.Previous = true, prev.Revision+1, prev.ID
		}
		sc.docs = append(sc.docs, d)
	default:
		d.ID, d.CreatedAt, change.Previous = prev.ID, prev.CreatedAt, prev.ID
		*prev = *d
	}
	change.DocID = d.ID
	sc.log(change)
	return d.ID
}

// Load stores documents that have their ids already, with the passages they were cut into.
func (m *Memory) Load(s Scope, docs []Document, passages []Passage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sc := m.in(s)
	sc.cut = map[string][]Passage{}
	for _, d := range docs {
		sc.docs = append(sc.docs, &d)
		sc.cut[d.ID] = []Passage{}
		sc.log(Change{Kind: Put, DocID: d.ID, SourceRef: d.SourceRef, ByKind: "agent", By: "memory"})
	}
	for _, p := range passages {
		sc.cut[p.DocID] = append(sc.cut[p.DocID], p)
	}
}

// Delete removes every revision of a document's source.
func (m *Memory) Delete(s Scope, id string, purge bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sc := m.in(s)
	i := slices.IndexFunc(sc.docs, func(d *Document) bool { return d.ID == id })
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	ref := sc.docs[i].SourceRef
	var kept []*Document
	for _, d := range sc.docs {
		if d.SourceRef != ref {
			kept = append(kept, d)
			continue
		}
		sc.log(Change{Kind: Deleted, DocID: d.ID, SourceRef: ref, Purged: purge, ByKind: "human", By: "reviewer"})
	}
	sc.docs = kept
	return nil
}

// Get reads one document.
func (m *Memory) Get(_ context.Context, s Scope, id string, at At) (*Document, error) {
	if !at.Now() {
		return nil, ErrUnsupported
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if sc := m.scopes[s]; sc != nil {
		for _, d := range sc.docs {
			if d.ID == id {
				out := *d
				return &out, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
}

// matches tells whether a document is selected.
func (q Query) matches(d *Document) bool {
	text := strings.ToLower(strings.TrimSpace(q.Text))
	return (q.IDs == nil || slices.Contains(q.IDs, d.ID)) && (q.SourceRef == "" || d.SourceRef == q.SourceRef) &&
		(q.SourceType == "" || d.SourceType == q.SourceType) && (!q.Current || !d.Superseded) &&
		(text == "" || strings.Contains(strings.ToLower(d.Body), text) ||
			strings.Contains(strings.ToLower(d.Title), text))
}

// Sort puts documents, given oldest first, in one of List's orders.
func Sort(docs []Document, order string) {
	switch order {
	case Newest:
		slices.Reverse(docs)
	case LatestDate:
		slices.SortStableFunc(docs, func(a, b Document) int {
			return cmp.Or(cmp.Compare(b.Date, a.Date), cmp.Compare(b.Name(), a.Name()))
		})
	}
}

// Cut is the part of a list that an offset and a limit select.
func Cut[T any](xs []T, offset, limit int) []T {
	xs = xs[min(max(offset, 0), len(xs)):]
	if limit > 0 {
		xs = xs[:min(limit, len(xs))]
	}
	return xs
}

// List reads documents.
func (m *Memory) List(_ context.Context, s Scope, q Query) ([]Document, error) {
	if !q.At.Now() {
		return nil, ErrUnsupported
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Document{}
	if sc := m.scopes[s]; sc != nil {
		for _, d := range sc.docs {
			if q.matches(d) {
				c := *d
				c.Segments = nil
				if !q.Body {
					c.Body = ""
				}
				out = append(out, c)
			}
		}
	}
	Sort(out, q.Order)
	return Cut(out, q.Offset, q.Limit), nil
}

// Count says how many documents a query selects.
func (m *Memory) Count(ctx context.Context, s Scope, q Query) (int, error) {
	q.Offset, q.Limit = 0, 0
	docs, err := m.List(ctx, s, q)
	return len(docs), err
}

// Passages cuts documents at their empty lines.
func (m *Memory) Passages(_ context.Context, s Scope, q PassageQuery) ([]Passage, error) {
	if !q.At.Now() {
		return nil, ErrUnsupported
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Passage{}
	sc := m.scopes[s]
	if sc == nil {
		return out, nil
	}
	for _, d := range sc.docs {
		if q.DocIDs != nil && !slices.Contains(q.DocIDs, d.ID) {
			continue
		}
		if cut, ok := sc.cut[d.ID]; ok {
			out = append(out, cut...)
			continue
		}
		for i, sp := range paragraphs(d.Body) {
			p := Passage{ID: fmt.Sprintf("%s_%d", d.ID, i), DocID: d.ID, Idx: i,
				Text: Quote(d.Body, sp[0], sp[1])}
			if m.caps.Offsets {
				p.Start, p.End = sp[0], sp[1]
			}
			if q.Segments {
				p.Segments = Overlapping(d.Segments, sp[0], sp[1])
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// paragraphs are the spans of a text between its empty lines.
func paragraphs(body string) [][2]int {
	var out [][2]int
	pos := 0
	for part := range strings.SplitSeq(body, "\n\n") {
		n := len([]rune(part))
		if n > 0 {
			out = append(out, [2]int{pos, pos + n})
		}
		pos += n + 2
	}
	return out
}

// Overlapping are the segments that reach into a span, cut to it and counted from its start.
func Overlapping(segs []Segment, start, end int) []Segment {
	out := []Segment{}
	for _, s := range segs {
		if s.Start >= end || s.End <= start {
			continue
		}
		s.Start, s.End = max(s.Start, start)-start, min(s.End, end)-start
		out = append(out, s)
	}
	return out
}

// Changes lists what happened after a cursor.
func (m *Memory) Changes(_ context.Context, s Scope, after string, limit int) ([]Change, error) {
	if !m.caps.Feed {
		return nil, ErrUnsupported
	}
	from := 0
	if after != "" {
		var err error
		if from, err = strconv.Atoi(after); err != nil {
			return nil, fmt.Errorf("cursor %q: %w", after, err)
		}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.scopes[s] == nil {
		return nil, nil
	}
	return slices.Clone(Cut(m.scopes[s].changes, from, limit)), nil
}

// Version is the number of changes so far.
func (m *Memory) Version(_ context.Context, s Scope) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.scopes[s] == nil {
		return "0", nil
	}
	return strconv.Itoa(len(m.scopes[s].changes)), nil
}

// Search is not something this store does. The knowledge base ranks its passages itself.
func (m *Memory) Search(context.Context, Scope, SearchQuery) ([]Hit, error) {
	return nil, ErrUnsupported
}

// The period a document speaks for. A source can say from when and until when what it tells holds, and it can cancel
// what an earlier source told: end it on a day, or take it back as if it had never been said. A store works this out
// from its sources and reports it, so the knowledge base never has to know which source cancels which.

// Period is what is known of when a document holds. Times are written as bitemporal.Day writes them, and an empty one
// is open. The end is the first moment at which the document no longer holds.
type Period struct {
	From  string // stated by the source, the day it is about when empty
	To    string // stated by the source
	Ended string // the earliest day on which another source ends it
	Void  bool   // another source takes it back, so it never held
}

// Set tells whether anything is known of the period besides the day the document is about.
func (p Period) Set() bool {
	return p != Period{}
}

// Until is where the period ends, whoever ends it.
func (p Period) Until() string {
	return Earlier(p.To, p.Ended)
}

// Earlier is the earlier of two ends, where an empty one is open.
func Earlier(a, b string) string {
	if a == "" || (b != "" && b < a) {
		return b
	}
	return a
}

// Start is the first moment a document holds: what its period says, else the day it is about.
func (d Document) Start() string {
	return cmp.Or(d.Period.From, d.Date)
}

// Never tells whether a document is taken back, or was ended before it began.
func (d Document) Never() bool {
	return d.Period.Void || (d.Period.Ended != "" && d.Period.Ended <= d.Start())
}

// The keys of a document's Meta that say when it holds and what it cancels.
const (
	MetaDate    = "date"       // the day it is about
	MetaFrom    = "valid_from" // from when it holds
	MetaTo      = "valid_to"   // the first moment it no longer holds
	MetaCancels = "cancels"    // a list of what it cancels, each a source reference or an object with the keys below
	CancelRef   = "ref"        // the source reference of what is cancelled
	CancelFrom  = "from"       // the day it ends, by default the day on which the cancelling document starts
	CancelVoid  = "void"       // true when it is taken back as if it had never been said
)

// Searching a document store: what is asked, and what comes back with enough said about the ranking that a caller can
// blend it with results of its own.

// The ways a store ranks. A store may know only one of them.
const (
	Lexical = "lexical" // by the words of the text
	Vector  = "vector"  // by likeness of meaning
)

// SearchQuery asks for the passages that fit a text best.
type SearchQuery struct {
	Text       string
	Whole      bool     // rank whole documents instead of passages
	DocIDs     []string // nil for every document, empty for none
	SourceType string
	Methods    []string // Lexical, Vector, every one the store knows when empty
	Pool       int      // how many candidates each method brings, 50 when 0
	Limit      int      // 0 for every candidate
	Vectors    bool     // fill Hit.Vector where the store has one
	At         At
	// Since makes it a question about a period: found is what held at some time from Since up to At.Valid, and not
	// only what holds at At.Valid. A store that does not know when documents end may pass over it.
	Since string
}

// Placed is where one method put a hit: its score, and its rank from 1.
type Placed struct {
	Score float64
	Rank  int
}

// Hit is one result. Document comes without segments, and with its body when whole documents were ranked.
type Hit struct {
	Document Document
	Passage  *Passage // nil when whole documents were ranked
	Score    float64
	Methods  map[string]Placed
	Vector   []float32
}

// Indexed is offered by a store whose search index can be brought up to date, counted and built again. The counts are
// by kind: documents and chunks.
type Indexed interface {
	Refresh(ctx context.Context, s Scope) (int, error)
	Counts(ctx context.Context, s Scope) (map[string]int, error)
	Reindex(ctx context.Context, s Scope) (map[string]int, error)
}
