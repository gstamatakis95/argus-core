// Package extraction is the agents: a backend reads chunks of a document into mentions, facts and type hints. The
// grounding filter keeps what the text supports. Discovery turns what was read into a change set for the registry, and
// population maps it to the ontology and writes facts to the knowledge domain.
//
// The pipeline is a deterministic workflow of narrow steps. A backend supplies the judgement in each step (read a
// chunk, define a term, compare two concepts, pick a parent, verify a fact, cluster entity records). Everything
// else is shared code, so the rule-based backend and the model backend are scored by the same harness.
package extraction

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	extractionv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1/extractionv1connect"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Documents as extraction reads them: any document store through kit/docs, and the marks of what population has read,
// which belong to this layer and not to the store.

// Marks remember which text of which document population has read.
type Marks interface {
	// Mark records that a document was read.
	Mark(ctx context.Context, d documents.Document) error
	// Marked maps the ids of the documents that were read to the stamp of the text that was read.
	Marked(ctx context.Context) (map[string]string, error)
}

// holder is what Marks can do besides when changes of the document store are followed next to them.
type holder interface {
	// hold runs fn while no change is applied, unless the document is known to be gone.
	hold(ctx context.Context, id string, fn func(ctx context.Context) error) (bool, error)
}

// StoredDocs reads documents from a document store.
type StoredDocs struct {
	R     docs.Reader
	Marks Marks
}

var _ Docs = StoredDocs{}

// notRead wraps the store's answer for a missing document in this domain's error.
func notRead(id string, err error) error {
	if errors.Is(err, documents.ErrNotFound) {
		return fault.NotFound("document %s", id)
	}
	return err
}

// Document reads one stored document.
func (d StoredDocs) Document(ctx context.Context, id string) (*Document, error) {
	r, err := d.R.Get(ctx, id)
	if err != nil {
		return nil, notRead(id, err)
	}
	return documentOf(r), nil
}

// documentOf is what extraction needs of a document.
func documentOf(r *documents.Document) *Document {
	return &Document{ID: r.ID, Title: r.Title, SourceType: r.SourceType, Body: r.Body, Date: r.Date,
		Period: r.Period, Revision: r.Revision, Stamp: r.Stamp, About: knowledge.AboutDocument(r)}
}

// Chunks reads a document's passages with their segments, without those that have only fields of a record. For a store
// that does not say where a passage lies, it is looked up in the text.
func (d StoredDocs) Chunks(ctx context.Context, id string) ([]Chunk, error) {
	doc, err := d.R.Get(ctx, id)
	if err != nil {
		return nil, notRead(id, err)
	}
	ps, err := d.R.Passages(ctx, []string{id}, true)
	if err != nil {
		return nil, err
	}
	if !d.R.Store.Capabilities().Offsets {
		for i := range ps {
			ps[i].Start = max(documents.Find(doc.Body, ps[i].Text), 0)
			ps[i].End = ps[i].Start + len([]rune(ps[i].Text))
		}
	}
	return chunksOf(doc, ps), nil
}

// chunksOf are the passages of a document as extraction reads them, without those that have only fields of a record.
func chunksOf(doc *documents.Document, ps []documents.Passage) []Chunk {
	ps = slices.DeleteFunc(ps, onlyFields)
	out := make([]Chunk, len(ps))
	for i, p := range ps {
		meta := map[string]any{}
		maps.Copy(meta, doc.Meta)
		meta["title"], meta["revision"] = doc.Title, int64(doc.Revision)
		if doc.Date != "" {
			meta["date"] = doc.Date
		}
		out[i] = Chunk{ID: p.ID, DocID: doc.ID, Idx: p.Idx, Start: p.Start, End: p.End, Text: p.Text,
			TableHeader: p.TableHeader, SourceType: doc.SourceType, DocMeta: meta}
		for _, s := range p.Segments {
			out[i].Segments = append(out[i].Segments, Segment{Start: s.Start, End: s.End, Kind: s.Kind,
				Speaker: s.Speaker, Role: s.Role, Heading: s.Heading})
		}
	}
	return out
}

// onlyFields tells whether a passage has nothing but fields of a record. They are not read as text: the mapping of the
// kind of record says which of them are facts (internal/documents/records).
func onlyFields(p documents.Passage) bool {
	return len(p.Segments) > 0 && !slices.ContainsFunc(p.Segments,
		func(s documents.Segment) bool { return s.Kind != record.Kind })
}

// Hold runs write while the document is there and still has the stamp.
func (d StoredDocs) Hold(ctx context.Context, id, stamp string, write func(ctx context.Context) error) (bool, error) {
	same := true
	checked := func(ctx context.Context) error {
		about, err := d.R.Documents(ctx, []string{id})
		if err != nil {
			return err
		}
		if doc, ok := about[id]; !ok || doc.Stamp != stamp {
			same = false
			return nil
		}
		return write(ctx)
	}
	h, ok := d.Marks.(holder)
	if !ok {
		err := checked(ctx)
		return same, err
	}
	there, err := h.hold(ctx, id, checked)
	return there && same, err
}

// MarkExtracted records that population read a document.
func (d StoredDocs) MarkExtracted(ctx context.Context, id, stamp string) error {
	about, err := d.R.Documents(ctx, []string{id})
	if err != nil {
		return err
	}
	doc, ok := about[id]
	if !ok {
		return notRead(id, documents.ErrNotFound)
	}
	doc.Stamp = cmp.Or(stamp, doc.Stamp)
	return d.Marks.Mark(ctx, doc)
}

// KeepReading records what became of the facts of a document that is held.
func (d StoredDocs) KeepReading(ctx context.Context, id string, r *extractionv1.Reading) error {
	m, ok := d.Marks.(marks)
	if !ok {
		return nil
	}
	raw, err := store.ToJSON(r)
	if err != nil {
		return err
	}
	return m.write(ctx, id, store.Row{"reading": raw})
}

// LatestDocs lists the newest revision of every source. With onlyNew, those whose text was not read yet. A
// document that was taken back is left out.
func (d StoredDocs) LatestDocs(ctx context.Context, onlyNew bool) ([]string, error) {
	all, err := d.R.List(ctx, documents.Query{Current: true})
	if err != nil {
		return nil, err
	}
	marked := map[string]string{}
	if onlyNew {
		if marked, err = d.Marks.Marked(ctx); err != nil {
			return nil, err
		}
	}
	var out []string
	for _, doc := range all {
		if stamp, ok := marked[doc.ID]; !doc.Period.Void && (!ok || stamp != doc.Stamp) {
			out = append(out, doc.ID)
		}
	}
	return out, nil
}

// What a cloned namespace must not take over from its source as it was: runs that were still under way,
// and the reading of documents.

// clonedNote is on what was under way at the moment of a clone.
const clonedNote = "this namespace was cloned while the run was under way"

// CloseClonedRuns cancels the runs that were under way at the moment of the clone, and the
// reading of documents that had not been done: they go on in the source only.
func CloseClonedRuns(ctx context.Context, _, to *store.Store) error {
	_, err := to.Update(ctx, Runs, expr.In("status", "queued", "running"), "", store.Row{"status": "cancelled",
		"error": clonedNote, "finished_at": store.Now()})
	if err != nil {
		return err
	}
	_, err = to.Update(ctx, docReads, expr.In("state", stateWaiting, stateReading), "", store.Row{
		"state": stateFailed, "stage": nil, "error": clonedNote})
	return err
}

// The errors the domain returns, and how a run learns that it was cancelled.

// ErrNoOntology is returned when population runs before any class was accepted.
var ErrNoOntology = fault.Conflict("no accepted ontology version yet: accept a discovery change set first (cold start)")

// errCancelled ends the work of a run that somebody cancelled.
var errCancelled = errors.New("the run was cancelled")

type cancelKey struct{}

// withCancel returns a context whose work asks check, between documents, whether to go on.
func withCancel(ctx context.Context, check func(ctx context.Context) error) context.Context {
	return context.WithValue(ctx, cancelKey{}, check)
}

// cancelled returns why the work of a context must end, nil when it may go on.
func cancelled(ctx context.Context) error {
	check, ok := ctx.Value(cancelKey{}).(func(context.Context) error)
	if err := ctx.Err(); err != nil || !ok {
		return err
	}
	return check(ctx)
}

// Following the document store. The knowledge layer sits above the store and hears of new, changed and deleted
// documents from its change feed, or by comparing what it holds with what was seen when it keeps no feed. Follow
// applies the changes: evidence moves to a new revision, and what rested only on a deleted document goes. It is quick
// and calls no model. Learn then reads facts out of a document. What is known of each document is a row of doc_reads.

// The states of a document in this layer.
const (
	stateSeen    = "seen"    // known, and read only when somebody asks
	stateWaiting = "waiting" // to be read
	stateReading = "reading"
	stateHeld    = "held" // not read, there is no ontology to read it with
	stateDone    = "done"
	stateFailed  = "failed"
	stateGone    = "gone" // deleted
)

// cursorKey is where the place in the feed is kept, per store.
const cursorKey = "documents.cursor."

// lockReads is the lock that Follow and what Learn writes take turns by, in this process or another. Learn asks the
// model outside of it, to read, to verify and to tell names apart, so that a deletion never waits for a model.
const lockReads = "doc_reads"

// batch is how many changes are read at a time.
const batch = 200

// marks keeps the marks of what population read in doc_reads.
type marks struct {
	st *store.Store
}

var (
	_ Marks  = marks{}
	_ holder = marks{}
)

// put writes some columns of a document's row, creating it.
func (m marks) put(ctx context.Context, id string, vals store.Row) error {
	return m.st.Exclusive(ctx, lockReads, func(ctx context.Context) error { return m.write(ctx, id, vals) })
}

// hold runs fn while no change is applied, and not at all for a document whose deletion was applied.
func (m marks) hold(ctx context.Context, id string, fn func(ctx context.Context) error) (bool, error) {
	there := false
	err := m.st.Exclusive(ctx, lockReads, func(ctx context.Context) error {
		r, err := m.st.Get(ctx, docReads, id)
		if err != nil || store.Str(r, "state") == stateGone {
			return err
		}
		there = true
		return fn(ctx)
	})
	return there, err
}

// note writes how far the reading of a document got. What a deletion settled stays as it is.
func (m marks) note(ctx context.Context, id string, vals store.Row) error {
	_, err := m.hold(ctx, id, func(ctx context.Context) error { return m.write(ctx, id, vals) })
	return err
}

// write is put for a caller that holds the lock.
func (m marks) write(ctx context.Context, id string, vals store.Row) error {
	vals["updated_at"] = store.Now()
	n, err := m.st.Update(ctx, docReads, expr.Eq("id", id), "", vals)
	if err != nil || n > 0 {
		return err
	}
	vals["id"] = id
	_, err = m.st.Insert(ctx, docReads, vals)
	return err
}

// Mark records that population read a document. The stamp that was seen stays, so that Follow still finds a text that
// is newer than it.
func (m marks) Mark(ctx context.Context, d documents.Document) error {
	_, err := m.hold(ctx, d.ID, func(ctx context.Context) error {
		vals := store.Row{"extracted": d.Stamp}
		r, err := m.st.Get(ctx, docReads, d.ID)
		if err != nil {
			return err
		}
		if store.Str(r, "stamp") == "" {
			vals["source_ref"], vals["stamp"] = d.SourceRef, d.Stamp
		}
		return m.write(ctx, d.ID, vals)
	})
	return err
}

// Marked maps the documents that population read to the stamp of what it read.
func (m marks) Marked(ctx context.Context) (map[string]string, error) {
	rows, err := m.st.Rows(ctx, docReads, store.Query{Where: expr.NotNull("extracted")})
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[store.Str(r, "id")] = store.Str(r, "extracted")
	}
	return out, nil
}

// readable tells whether a document has a text to read facts from. A record without prose has none.
func readable(d documents.Document) bool {
	about, ok := record.Of(d.Meta)
	return !ok || len(about.Prose) > 0
}

// wants tells whether facts are read from a new document without being asked.
func wants(ctx context.Context, d documents.Document) bool {
	if !readable(d) {
		return false
	}
	switch kset.Effective(ctx).GetExtraction().GetReadNew() {
	case "all":
		return true
	case "none":
		return false
	}
	return d.Meta["upload"] != nil
}

// Follow applies what happened to the documents of the context's scope since it last ran, and returns every document
// that waits to be read, the ones an earlier call found included.
func (s *Service) Follow(ctx context.Context) ([]string, error) {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return nil, err
	}
	f := &follower{b: b, m: marks{st: b.st}, s: s}
	if s.Read.Store.Capabilities().Feed {
		err = f.feed(ctx)
	} else {
		err = b.st.Exclusive(ctx, lockReads, f.compare)
	}
	if err != nil {
		return nil, err
	}
	return f.m.waiting(ctx)
}

// Reads are the marks that say which documents of the context's scope facts were read from.
func (s *Service) Reads(ctx context.Context) ([]store.Row, error) {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return nil, err
	}
	return b.st.Rows(ctx, docReads, store.Query{Where: expr.Eq("state", stateDone)})
}

// TakeOver keeps the marks of documents that came from another scope with their facts, so that nobody reads them
// again. ids has the id of each document here.
func (s *Service) TakeOver(ctx context.Context, reads []store.Row, ids map[string]string, added []string) error {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return err
	}
	known, err := b.st.Rows(ctx, docReads, store.Query{Where: expr.In("id", added...), Cols: []string{"id"}})
	if err != nil {
		return err
	}
	fresh, had := basic.SetOf(added), map[string]bool{}
	for _, r := range known {
		had[store.Str(r, "id")] = true
	}
	var rows []store.Row
	for _, r := range reads {
		id := ids[store.Str(r, "id")]
		if !fresh[id] {
			continue
		}
		if r = store.Copy(r); had[id] {
			delete(r, "id")
			if err := (marks{st: b.st}).put(ctx, id, r); err != nil {
				return err
			}
			continue
		}
		r["id"] = id
		rows = append(rows, r)
	}
	return b.st.InsertMany(ctx, docReads, rows)
}

// Waiting tells how many documents of the context's scope wait to be read, as far as Follow knows.
func (s *Service) Waiting(ctx context.Context) (int, error) {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return 0, err
	}
	ids, err := marks{st: b.st}.waiting(ctx)
	return len(ids), err
}

// waiting lists the documents that wait to be read, the one that waits longest first.
func (m marks) waiting(ctx context.Context) ([]string, error) {
	rows, err := m.st.Rows(ctx, docReads, store.Query{Where: expr.Eq("state", stateWaiting),
		Order: []expr.Order{expr.Asc("updated_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if x := store.Str(r, "extracted"); x == "" || x != store.Str(r, "stamp") {
			out = append(out, store.Str(r, "id"))
		}
	}
	return out, nil
}

// Unread counts the documents of a scope that no facts were read from: those that will be read, those that are only
// read when somebody asks, and those that could not be read.
type Unread struct {
	Waiting, Never, Failed int
	More                   bool // there may be more than Never says
}

// looked is how many documents that nobody asked to read are looked at one by one.
const looked = 200

// Unread counts what was not read yet, as far as Follow knows. Of the documents that are only read when somebody asks,
// those count that hold today and have a text to read.
func (s *Service) Unread(ctx context.Context) (Unread, error) {
	var out Unread
	b, err := s.bind(ctx, nil)
	if err != nil {
		return out, err
	}
	never := expr.Or(expr.IsNull("extracted"), expr.Eq("extracted", ""))
	if out.Waiting, err = b.st.Count(ctx, docReads, expr.And(never, expr.In("state", stateWaiting, stateReading,
		stateHeld))); err != nil {
		return out, err
	}
	if out.Failed, err = b.st.Count(ctx, docReads, expr.And(never, expr.Eq("state", stateFailed))); err != nil {
		return out, err
	}
	rows, err := b.st.Rows(ctx, docReads, store.Query{Where: expr.And(never, expr.Eq("state", stateSeen)),
		Order: []expr.Order{expr.Desc("updated_at"), expr.Desc("id")}, Limit: looked})
	if err != nil || len(rows) == 0 {
		return out, err
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = store.Str(r, "id")
	}
	ds, err := s.Read.List(ctx, documents.Query{IDs: ids, Current: true})
	if err != nil {
		return out, err
	}
	for _, d := range ds {
		if !d.Period.Void && readable(d) {
			out.Never++
		}
	}
	out.More = len(rows) == looked
	return out, nil
}

// lockOf takes a scope's lock out of a set of locks and returns the call that gives it back.
func lockOf(locks *sync.Map, sc scope.Scope) func() {
	mu, _ := locks.LoadOrStore(sc, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// follower is one run of Follow.
type follower struct {
	s *Service
	b *bound
	m marks
}

// compare applies what differs between the store and what was seen of it.
func (f *follower) compare(ctx context.Context) error {
	seen, err := f.seen(ctx)
	if err != nil {
		return err
	}
	changes, err := f.s.Read.Compare(ctx, seen)
	if err != nil {
		return err
	}
	return f.apply(ctx, changes)
}

// seen lists the documents that were there the last time.
func (f *follower) seen(ctx context.Context) (map[string]documents.Seen, error) {
	rows, err := f.b.st.Rows(ctx, docReads, store.Query{Where: expr.Ne("state", stateGone)})
	if err != nil {
		return nil, err
	}
	out := map[string]documents.Seen{}
	for _, r := range rows {
		out[store.Str(r, "id")] = documents.Seen{SourceRef: store.Str(r, "source_ref"), Stamp: store.Str(r, "stamp")}
	}
	return out, nil
}

// feed applies the change feed from where the last run stopped. A run that is cut short applies its last batch
// again, which changes nothing.
func (f *follower) feed(ctx context.Context) error {
	for more := true; more; {
		err := f.b.st.Exclusive(ctx, lockReads, func(ctx context.Context) error {
			var err error
			more, err = f.next(ctx, cursorKey+f.s.Read.Store.Name())
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// next applies one batch of the feed and moves the cursor kept under a key. It returns false at the end of the feed.
func (f *follower) next(ctx context.Context, key string) (bool, error) {
	at, err := f.b.st.KVGet(ctx, key, "")
	if err != nil {
		return false, err
	}
	cursor, _ := at.(string)
	changes, err := f.s.Read.Changes(ctx, cursor, batch)
	if err != nil || len(changes) == 0 {
		return false, err
	}
	if err := f.apply(ctx, changes); err != nil {
		return false, err
	}
	return true, f.b.st.KVSet(ctx, key, changes[len(changes)-1].Cursor)
}

// apply applies changes in order. The revisions of one deleted source are settled together.
func (f *follower) apply(ctx context.Context, changes []documents.Change) error {
	changes, err := f.fresh(ctx, changes)
	if err != nil {
		return err
	}
	for i := 0; i < len(changes); {
		c := changes[i]
		n := 1
		for c.Kind == documents.Deleted && i+n < len(changes) && changes[i+n].Kind == documents.Deleted &&
			changes[i+n].SourceRef == c.SourceRef {
			n++
		}
		var err error
		switch c.Kind {
		case documents.Deleted:
			err = f.gone(ctx, changes[i:i+n])
		case documents.Timed:
			err = f.timed(ctx, c)
		default:
			err = f.arrived(ctx, c)
		}
		if err != nil {
			return err
		}
		i += n
	}
	return nil
}

// fresh takes notice, all at once, of the documents of a batch that nothing here knows of yet and that nothing else in
// the batch is about, which is every document while many are loaded. It returns the other changes.
func (f *follower) fresh(ctx context.Context, changes []documents.Change) ([]documents.Change, error) {
	ids := unrelated(changes)
	if len(ids) < 2 {
		return changes, nil
	}
	known, err := f.b.st.Rows(ctx, docReads, store.Query{Where: expr.In("id", ids...), Cols: []string{"id"}})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range known {
		out[store.Str(r, "id")] = true
	}
	told, err := f.b.k.Told(ctx, ids)
	if err != nil {
		return nil, err
	}
	docs, err := f.s.Read.List(ctx, documents.Query{IDs: ids})
	if err != nil {
		return nil, err
	}
	var rows []store.Row
	done := map[string]bool{}
	for _, d := range docs {
		if out[d.ID] || told[d.ID] {
			continue
		}
		vals := f.first(ctx, &d)
		vals["id"], vals["updated_at"] = d.ID, store.Now()
		rows, done[d.ID] = append(rows, vals), true
	}
	if err := f.b.st.InsertMany(ctx, docReads, rows); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(changes), func(c documents.Change) bool { return done[c.DocID] }), nil
}

// unrelated are the documents of a batch that are written once in it and replace nothing.
func unrelated(changes []documents.Change) []string {
	about := map[string]int{}
	for _, c := range changes {
		about[c.DocID]++
		about[c.Previous]++
	}
	var ids []string
	for _, c := range changes {
		if c.Kind == documents.Put && c.Previous == "" && about[c.DocID] == 1 {
			ids = append(ids, c.DocID)
		}
	}
	return ids
}

// first is the row of a text that nobody read, which waits when facts are to be read from it.
func (f *follower) first(ctx context.Context, d *documents.Document) store.Row {
	vals := store.Row{"source_ref": d.SourceRef, "stamp": d.Stamp, "extracted": nil, "state": stateSeen, "stage": nil,
		"note": nil, "error": nil, "stats": map[string]any{}}
	if wants(ctx, *d) && !d.Superseded && !d.Period.Void {
		vals["state"] = stateWaiting
	}
	return vals
}

// gone settles what was derived from the deleted revisions of a source.
func (f *follower) gone(ctx context.Context, changes []documents.Change) error {
	c, ids := changes[0], make([]string, len(changes))
	for i, x := range changes {
		ids[i] = x.DocID
	}
	rows, err := f.b.st.Rows(ctx, docReads, store.Query{Where: expr.And(expr.In("id", ids...),
		expr.Eq("state", stateGone))})
	if err != nil || len(rows) == len(ids) {
		return err
	}
	got, err := f.b.k.SourcesRemoved(ctx, ids, c.SourceRef, c.ByKind, c.By, c.Purged)
	if err != nil {
		return err
	}
	if _, err := f.b.st.Delete(ctx, Unmapped, expr.In("doc_id", ids...)); err != nil {
		return err
	}
	if f.s.Gone != nil {
		if err := f.s.Gone(ctx, ids, c.Purged); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if err := f.m.put(ctx, id, store.Row{"source_ref": c.SourceRef, "state": stateGone, "extracted": nil,
			"stage": nil, "note": nil, "error": nil, "stats": basic.Object(got)}); err != nil {
			return err
		}
	}
	return nil
}

// remember starts the row of a new text, and has the document wait when facts are to be read from it. A
// document that is news here, though facts were read from it before, counts as read.
func (f *follower) remember(ctx context.Context, d *documents.Document, news bool) error {
	vals := f.first(ctx, d)
	if news {
		facts, entities, err := f.b.k.Yield(ctx, d.ID)
		if err != nil {
			return err
		}
		if facts+entities > 0 {
			vals["extracted"], vals["state"] = d.Stamp, stateDone
			vals["stats"] = map[string]any{"facts": facts, "entities": entities}
			return f.m.put(ctx, d.ID, vals)
		}
	}
	return f.m.put(ctx, d.ID, vals)
}

// notice compares a document with its row. A new text is remembered, unless population read it before it was seen.
func (f *follower) notice(ctx context.Context, d *documents.Document, row store.Row, back bool) error {
	switch {
	case row == nil || back:
		return f.remember(ctx, d, row == nil)
	case store.Str(row, "stamp") == d.Stamp:
		return nil
	case store.Str(row, "extracted") == d.Stamp:
		return f.m.put(ctx, d.ID, store.Row{"stamp": d.Stamp})
	}
	return f.remember(ctx, d, false)
}

// arrived takes notice of a new or changed document. One that is not open to everyone counts as gone, because what
// was read out of it would be shown to everyone.
func (f *follower) arrived(ctx context.Context, c documents.Change) error {
	d, err := f.s.Read.Get(ctx, c.DocID)
	if errors.Is(err, documents.ErrNotFound) {
		return f.gone(ctx, []documents.Change{c})
	}
	if err != nil {
		return err
	}
	row, err := f.b.st.Get(ctx, docReads, c.DocID)
	if err != nil {
		return err
	}
	back := store.Str(row, "state") == stateGone
	if back && f.s.Returned != nil {
		if err := f.s.Returned(ctx, []string{c.DocID}); err != nil {
			return err
		}
	}
	if err := f.notice(ctx, d, row, back); err != nil {
		return err
	}
	if c.Previous == "" {
		return nil
	}
	if err := f.b.k.SourceRevised(ctx, c.Previous, d); err != nil || c.Previous == d.ID {
		return err
	}
	if d.Period.Set() {
		if _, err := f.b.k.SourceTimed(ctx, []string{d.ID}, d.SourceRef, c.ByKind, c.By); err != nil {
			return err
		}
	}
	_, err = f.b.st.Update(ctx, docReads, expr.And(expr.Eq("id", c.Previous),
		expr.In("state", stateWaiting, stateHeld)), "", store.Row{"state": stateSeen, "note": nil})
	return err
}

// timed settles the facts of a document that now holds for another time. One that was taken back no longer waits to be
// read, and one that holds again does when nobody read it.
func (f *follower) timed(ctx context.Context, c documents.Change) error {
	d, err := f.s.Read.Get(ctx, c.DocID)
	if errors.Is(err, documents.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	row, err := f.b.st.Get(ctx, docReads, c.DocID)
	if err != nil || row == nil {
		return err
	}
	if next := timedState(ctx, d, row); next != "" {
		if err := f.m.put(ctx, d.ID, store.Row{"state": next, "note": nil}); err != nil {
			return err
		}
	}
	_, err = f.b.k.SourceTimed(ctx, []string{d.ID}, d.SourceRef, c.ByKind, c.By)
	return err
}

// timedState is the state that a document gets with its new time, "" when it keeps the one it has.
func timedState(ctx context.Context, d *documents.Document, row store.Row) string {
	state := store.Str(row, "state")
	switch {
	case d.Period.Void && (state == stateWaiting || state == stateHeld):
		return stateSeen
	case !d.Period.Void && state == stateSeen && store.Str(row, "extracted") == "" && !d.Superseded && wants(ctx, *d):
		return stateWaiting
	}
	return ""
}

// Extracted maps the documents that population read to the stamp of the text it read.
func (s *Service) Extracted(ctx context.Context) (map[string]string, error) {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return nil, err
	}
	return marks{st: b.st}.Marked(ctx)
}

// Known records that what a document says is in the knowledge base already, so that no run reads it again.
func (s *Service) Known(ctx context.Context, docID string) error {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return err
	}
	return b.docs.MarkExtracted(ctx, docID, "")
}

// Settled is what the deletion of documents did to the facts and entities read from them. It is empty until the
// deletion was followed.
func (s *Service) Settled(ctx context.Context, docID string) (knowledge.Removal, error) {
	var out knowledge.Removal
	b, err := s.bind(ctx, nil)
	if err != nil {
		return out, err
	}
	r, err := b.st.Get(ctx, docReads, docID)
	if err != nil || r == nil || store.Str(r, "state") != stateGone {
		return out, err
	}
	raw, err := json.Marshal(store.Map(r, "stats"))
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

// Progress is how far the reading of a document got.
type Progress struct {
	State    string // waiting, reading, held, failed or done
	Stage    string // while reading: schema, facts or linking
	Note     string
	Error    string
	Facts    int
	Entities int
	Stamp    string // of the text it is about
}

// Unread tells whether the document waits to be read, or could not be read the last time.
func (p Progress) Unread() bool {
	return p.State == stateWaiting || p.State == stateHeld || p.State == stateFailed
}

// Waiting tells whether the document was never tried.
func (p Progress) Waiting() bool {
	return p.State == stateWaiting
}

// Progress says how far the reading of documents got. A document that the feed has not brought yet is waiting when it
// is one that will be read, and done with nothing found when it is not.
func (s *Service) Progress(ctx context.Context, docIDs []string) (map[string]Progress, error) {
	out := map[string]Progress{}
	if len(docIDs) == 0 {
		return out, nil
	}
	b, err := s.bind(ctx, nil)
	if err != nil {
		return nil, err
	}
	rows, err := b.st.Rows(ctx, docReads, store.Query{Where: expr.In("id", docIDs...)})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		p, err := progressOf(ctx, b.k, r)
		if err != nil {
			return nil, err
		}
		out[store.Str(r, "id")] = p
	}
	about, err := s.Read.Documents(ctx, slices.DeleteFunc(slices.Clone(docIDs), func(id string) bool {
		_, known := out[id]
		return known
	}))
	if err != nil {
		return nil, err
	}
	for id, d := range about {
		out[id] = Progress{State: stateDone, Stamp: d.Stamp}
		if wants(ctx, d) && !d.Superseded {
			out[id] = Progress{State: stateWaiting, Stamp: d.Stamp}
		}
	}
	return out, nil
}

// progressOf reads one row. A document that was held or only seen and that a later run read is done.
func progressOf(ctx context.Context, k *knowledge.Knowledge, r store.Row) (Progress, error) {
	stats := store.Map(r, "stats")
	p := Progress{State: store.Str(r, "state"), Stage: store.Str(r, "stage"), Note: store.Str(r, "note"),
		Error: store.Str(r, "error"), Stamp: store.Str(r, "stamp"),
		Facts: int(store.Int(stats, "facts")), Entities: int(store.Int(stats, "entities"))}
	read := store.Str(r, "extracted") != "" && store.Str(r, "extracted") == store.Str(r, "stamp")
	switch {
	case p.State == stateReading && p.Stage == "facts" && read:
		p.Stage = "linking"
	case read && p.State != stateReading && p.State != stateDone && p.State != stateGone:
		f, e, err := k.Yield(ctx, store.Str(r, "id"))
		return Progress{State: stateDone, Facts: f, Entities: e, Stamp: p.Stamp}, err
	case p.State == stateSeen || p.State == stateGone || p.State == "":
		p.State = stateDone
	}
	return p, nil
}

// The Connect procedures of ExtractionService over Service: runs started, read, listed, cancelled and watched,
// and the preview of one document or text.

// stateOf maps a run's status to the API's state.
func stateOf(status string) string {
	if status == "" {
		return "queued"
	}
	return status
}

// runOf converts a run row.
func runOf(r store.Row) *extractionv1.Run {
	stats := store.Map(r, "stats")
	params := store.Map(r, "params")
	out := &extractionv1.Run{Id: store.Str(r, "id"), Kind: store.Str(r, "kind"), State: stateOf(store.Str(r, "status")),
		StartedAt:  bitemporal.Stamp(store.Str(r, "started_at")),
		FinishedAt: bitemporal.Stamp(store.Str(r, "finished_at")),
		Error:      store.Str(r, "error"), RegistryChangesetId: gstr(stats, "changeset_id")}
	out.Documents = int32(basic.Number(stats, "documents", basic.Number(params, "documents",
		float64(len(store.List(params, "doc_ids"))))))
	out.StatementsProposed = int32(basic.Number(stats, "ops", 0))
	out.StatementsApplied = int32(basic.Number(stats, "applied", basic.Number(stats, "ops", 0)))
	out.FactsWritten, out.FactsFlagged = int32(basic.Number(stats, "committed", 0)),
		int32(basic.Number(stats, "flagged", 0))
	out.Algorithm = gstr(stats, "algorithm")
	if u, ok := stats["usage"].(map[string]any); ok {
		out.SpendUsd = basic.Number(u, "cost_usd", 0)
	}
	return out
}

// reply wraps a run row.
func reply(r store.Row, err error) (*extractionv1.Run, error) {
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fault.ErrNotFound
	}
	return runOf(r), nil
}

// StartDiscovery runs discovery over the documents (all latest ones when none are named).
func (s *Service) StartDiscovery(ctx context.Context, m *extractionv1.StartDiscoveryRequest) (
	*extractionv1.Run, error) {
	p := paramsOf(m.GetOptions(), m.GetAuthor())
	p.OnlyNew = m.GetOnlyNew()
	return reply(s.Run(ctx, m.GetScope(), "discovery", m.GetDocumentIds(), p))
}

// StartPopulation runs population over the documents (all latest ones when none are named).
func (s *Service) StartPopulation(ctx context.Context, m *extractionv1.StartPopulationRequest) (
	*extractionv1.Run, error) {
	p := paramsOf(m.GetOptions(), m.GetAuthor())
	p.OnlyNew = m.GetOnlyNew()
	return reply(s.Run(ctx, m.GetScope(), "population", m.GetDocumentIds(), p))
}

// getRun reads one run row.
func (s *Service) getRun(ctx context.Context, sc *commonv1.Scope, id string) (*bound, store.Row, error) {
	b, err := s.bind(ctx, sc)
	if err != nil {
		return nil, nil, err
	}
	row, err := b.st.Get(ctx, Runs, id)
	return b, row, err
}

// GetRun reads one run.
func (s *Service) GetRun(ctx context.Context, m *extractionv1.GetRunRequest) (*extractionv1.Run, error) {
	_, row, err := s.getRun(ctx, m.GetScope(), m.GetId())
	return reply(row, err)
}

// ListRuns lists the runs, newest first, a page at a time.
func (s *Service) ListRuns(ctx context.Context, m *extractionv1.ListRunsRequest) (
	*extractionv1.ListRunsResponse, error) {
	b, err := s.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	rows, err := b.st.Rows(ctx, Runs, store.Query{Order: []expr.Order{expr.Desc("started_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	size := int(m.GetPage().GetSize())
	if size <= 0 {
		size = 50
	}
	off, _ := strconv.Atoi(m.GetPage().GetCursor())
	off = min(max(off, 0), len(rows))
	end := min(off+size, len(rows))
	out := &extractionv1.ListRunsResponse{Page: &commonv1.PageResponse{Total: int64(len(rows))}}
	for _, row := range rows[off:end] {
		out.Runs = append(out.Runs, runOf(row))
	}
	if end < len(rows) {
		out.Page.Next = strconv.Itoa(end)
	}
	return out, nil
}

// CancelRun marks a run that has not finished as cancelled, and the run stops before it writes another document. A
// finished run cannot be cancelled.
func (s *Service) CancelRun(ctx context.Context, m *extractionv1.GetRunRequest) (*extractionv1.Run, error) {
	b, row, err := s.getRun(ctx, m.GetScope(), m.GetId())
	if err != nil || row == nil {
		return reply(row, err)
	}
	if st := store.Str(row, "status"); st == "done" || st == "failed" || st == "cancelled" {
		return nil, fault.Conflict("%s", "run already "+st)
	}
	n, err := b.st.Update(ctx, Runs, expr.And(expr.Eq("id", m.GetId()), expr.In("status", "queued", "running")), "",
		store.Row{"status": "cancelled", "finished_at": store.Now()})
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, fault.Conflict("run already finished")
	}
	return reply(b.st.Get(ctx, Runs, m.GetId()))
}

// WatchRun sends the run's state. Runs complete within the call that starts them, so one event closes the stream.
func (s *Service) WatchRun(ctx context.Context, m *extractionv1.GetRunRequest,
	stream *connect.ServerStream[extractionv1.RunEvent]) error {
	_, row, err := s.getRun(ctx, m.GetScope(), m.GetId())
	if err != nil {
		return err
	}
	if row == nil {
		return fault.ErrNotFound
	}
	run := runOf(row)
	return stream.Send(&extractionv1.RunEvent{Stage: "commit", Done: run.GetDocuments(), Total: run.GetDocuments(),
		Message: run.GetState(), Run: run})
}

// Preview reads one document, or a pasted text, against the ontology as it is, writing nothing.
func (s *Service) Preview(ctx context.Context, m *extractionv1.PreviewRequest) (*extractionv1.PreviewResponse, error) {
	b, err := s.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	if sp, err := rpc.ScopeOf(ctx, m.GetScope()); err == nil {
		ctx = scope.With(ctx, sp)
	}
	docs, id := b.docs, m.GetDocumentId()
	if m.GetText() != "" {
		id = "preview"
		d, ps, err := s.Unstored(ctx, id, m.GetText(), m.GetFormat())
		if err != nil {
			return nil, err
		}
		mem := newMemDocs()
		mem.Put(documentOf(d), chunksOf(d, ps))
		docs = mem
	} else if id == "" {
		return nil, fault.Invalid("document_id or text is required")
	}
	o, err := b.reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	view, err := SchemaViewOf(ctx, o.ForReading(), b.k.Review(), len(o.ActiveClasses()) > 0, nil)
	if err != nil {
		return nil, err
	}
	be, err := s.Backend(ctx, paramsOf(m.GetOptions(), nil), "")
	if err != nil {
		return nil, err
	}
	if showsExamples(be) {
		if view.Solved, err = approvedExamples(ctx, b.k, o); err != nil {
			return nil, err
		}
	}
	dx, err := ExtractDocument(ctx, docs, be, id, view)
	if errors.Is(err, fault.ErrNotFound) {
		return nil, fault.As(fault.ErrNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	return previewOf(dx, be), nil
}

// GetReading tells what became of the facts of a document when it was read the last time.
func (s *Service) GetReading(ctx context.Context, m *extractionv1.GetReadingRequest) (*extractionv1.Reading, error) {
	b, err := s.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	r, err := b.st.Get(ctx, docReads, m.GetDocumentId())
	if err != nil {
		return nil, err
	}
	if r["reading"] == nil {
		return nil, fault.NotFound("nothing is kept about the reading of %s. Read it again to see it",
			m.GetDocumentId())
	}
	out := &extractionv1.Reading{}
	return out, store.FromJSON(r["reading"], out)
}

// previewOf converts what was read from one document.
func previewOf(dx *DocExtraction, be Backend) *extractionv1.PreviewResponse {
	out := &extractionv1.PreviewResponse{SpendUsd: be.Usage().CostUSD}
	for _, mn := range dx.Mentions {
		out.Mentions = append(out.Mentions, &extractionv1.Mention{Text: mn.Text, ClassIri: mn.TypeLabel,
			Span:       &commonv1.Span{DocId: dx.DocID, Start: int32(mn.Start), End: int32(mn.End), Quote: mn.Text},
			Confidence: 1})
	}
	for _, f := range dx.Facts {
		t := &extractionv1.Triple{Subject: f.Subject, Predicate: f.Predicate, Object: f.target(),
			Span:       &commonv1.Span{DocId: dx.DocID, Start: int32(f.Start), End: int32(f.End), Quote: f.Quote},
			Confidence: f.Confidence, AssertionStatus: cmp.Or(f.Status, "asserted")}
		if f.ValidFrom != "" || f.ValidTo != "" {
			t.Validity = &commonv1.Validity{From: bitemporal.Stamp(f.ValidFrom), To: bitemporal.Stamp(f.ValidTo)}
		}
		out.Triples = append(out.Triples, t)
	}
	return out
}

// How much has to speak for a class or property: what the settings say, and what that means for what was read so far.

// evidenceParams are the settings about evidence as parameters of discovery. Those that the settings of the algorithm
// name win over them.
func evidenceParams(ctx context.Context) map[string]any {
	e := kset.Effective(ctx).GetEvidence()
	return map[string]any{"min_instances": int(e.GetExamples()), "min_docs": int(e.GetDocuments()),
		"min_pairs": int(e.GetPairs()), "link_pairs": int(e.GetLinkPairs()), "min_share": e.GetDocumentShare()}
}

// needed is the support that discovery asks for in the context's scope, and whether parameters of its algorithm say so.
func needed(ctx context.Context) (Params, bool) {
	all, own := evidenceParams(ctx), kset.Algorithm(ctx, Discoveries.Name()).Params
	byAlgorithm := false
	for k := range all {
		if v, ok := own[k]; ok {
			all[k], byAlgorithm = v, true
		}
	}
	n := func(k string) int { return int(basic.Number(all, k, 0)) }
	return Params{MinInstances: n("min_instances"), MinDocs: n("min_docs"), MinPairs: n("min_pairs"),
		LinkPairs: n("link_pairs"), MinShare: basic.Number(all, "min_share", 0)}, byAlgorithm
}

// Window is how many documents discovery has to look at together so that the support it asks for can be found.
func Window(ctx context.Context) int {
	p, _ := needed(ctx)
	return p.window()
}

// support is what speaks for a class or property.
type support struct {
	*extractionv1.Supported
	examples, docs strset
}

// newSupport starts to count for one.
func newSupport(kind, id, label string) *support {
	return &support{Supported: &extractionv1.Supported{Kind: kind, Id: id, Label: label}, examples: strset{},
		docs: strset{}}
}

// mostSupported is how many classes and properties of each list a preview shows.
const mostSupported = 200

// PreviewEvidence says what the settings about evidence, with those of the request on top, mean for what was read.
func (s *Service) PreviewEvidence(ctx context.Context, m *extractionv1.PreviewEvidenceRequest) (
	_ *extractionv1.PreviewEvidenceResponse, err error) {
	ctx, done := telemetry.Work(ctx, "extraction", "evidence")
	defer func() { done(err) }()
	b, err := s.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	if sp, err := rpc.ScopeOf(ctx, m.GetScope()); err == nil {
		ctx = scope.With(ctx, sp)
	}
	tried := &settingsv1.Settings{Evidence: m.GetEvidence()}
	if err := kset.Validate(tried); err != nil {
		return nil, fault.Invalid("%s", err)
	}
	p, byAlgorithm := needed(kset.WithOverrides(ctx, tried))
	docs, err := b.docs.LatestDocs(ctx, false)
	if err != nil {
		return nil, err
	}
	o, err := b.reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	present, err := b.present(ctx, o)
	if err != nil {
		return nil, err
	}
	missing, err := b.missing(ctx, o)
	if err != nil {
		return nil, err
	}
	out := &extractionv1.PreviewEvidenceResponse{ByAlgorithm: byAlgorithm, Documents: int32(len(docs)),
		DocumentsNeeded: int32(p.docsOf(len(docs))), Evidence: &settingsv1.Evidence{
			Examples:  new(int32(p.MinInstances)),
			Documents: new(int32(p.MinDocs)), Pairs: new(int32(p.MinPairs)), LinkPairs: new(int32(p.LinkPairs)),
			DocumentShare: new(p.MinShare)}}
	out.Present, out.PresentTotal, out.PresentEnough = judged(present, p, len(docs), 1)
	out.Missing, out.MissingTotal, out.MissingEnough = judged(missing, p, len(docs), -1)
	return out, nil
}

// judged says which have enough, and lists the least supported first, or the most with -1.
func judged(all []*support, p Params, docs, order int) (_ []*extractionv1.Supported, total, enough int32) {
	need := p.docsOf(docs)
	out := make([]*extractionv1.Supported, len(all))
	for i, x := range all {
		x.Examples, x.Documents, out[i] = int32(len(x.examples)), int32(len(x.docs)), x.Supported
		least := p.MinPairs
		if x.Kind == "class" {
			least = p.MinInstances
		}
		if x.Enough = len(x.examples) >= least && len(x.docs) >= need; x.Enough {
			enough++
		}
	}
	slices.SortFunc(out, func(a, b *extractionv1.Supported) int {
		return cmp.Or(order*cmp.Compare(a.Documents, b.Documents), order*cmp.Compare(a.Examples, b.Examples),
			cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Label, b.Label), cmp.Compare(a.Id, b.Id))
	})
	return out[:min(len(out), mostSupported)], int32(len(all)), enough
}

// present counts what speaks for each class and property of the ontology: the entities of a class and of those below
// it, and the facts of a property. A document that states a fact also speaks for the class of what the fact is about.
func (b *bound) present(ctx context.Context, o *registry.Ontology) ([]*support, error) {
	by := map[string]*support{}
	var out []*support
	add := func(kind, id, label string) {
		by[id] = newSupport(kind, id, label)
		out = append(out, by[id])
	}
	for _, c := range o.ActiveClasses() {
		add("class", c.ID, c.Label)
	}
	for _, p := range o.ActiveProperties("") {
		add("property", p.ID, p.Label)
	}
	st := b.k.Store()
	of := map[string][]*support{}
	entities, err := st.Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active")})
	if err != nil {
		return nil, err
	}
	for _, e := range entities {
		id := store.Str(e, "id")
		for c := o.Classes[store.Str(e, "class_id")]; c != nil && !slices.Contains(of[id], by[c.ID]); {
			if x := by[c.ID]; x != nil {
				x.examples[id], x.Example, of[id] = true, store.Str(e, "name"), append(of[id], x)
			}
			if c.Parent == nil {
				break
			}
			c = o.Classes[*c.Parent]
		}
	}
	facts, err := st.Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.In("status", "committed", "pending"), expr.Eq("assertion_status", "asserted"))})
	if err != nil {
		return nil, err
	}
	for _, a := range facts {
		of[store.Str(a, "id")] = slices.Clone(of[store.Str(a, "subject_id")])
		if x := by[store.Str(a, "property_id")]; x != nil {
			x.examples[strings.Join([]string{store.Str(a, "subject_id"), store.Str(a, "object_id"),
				store.Str(a, "value_norm")}, "\x00")] = true
			of[store.Str(a, "id")] = append(of[store.Str(a, "id")], x)
		}
	}
	return out, b.sources(ctx, of)
}

// sources adds the documents that name each entity and state each fact to what they speak for.
func (b *bound) sources(ctx context.Context, of map[string][]*support) error {
	for t, col := range map[*store.Table]string{knowledge.Mentions: "entity_id", knowledge.Evidence: "target_id"} {
		groups, err := b.k.Store().GroupBy(ctx, t, nil, col, "doc_id")
		if err != nil {
			return err
		}
		for _, g := range groups {
			id, _ := g.Keys[0].(string)
			doc, _ := g.Keys[1].(string)
			for _, x := range of[id] {
				if doc != "" {
					x.docs[doc] = true
				}
			}
		}
	}
	return nil
}

// missing counts the words that were read and have no place in the ontology, but for those that people do not want.
func (b *bound) missing(ctx context.Context, o *registry.Ontology) ([]*support, error) {
	d := newDiscovery(b.docs, b.reg, b.k.Review(), nil, Params{})
	if err := d.loadRules(ctx); err != nil {
		return nil, err
	}
	rows, err := b.st.Rows(ctx, Unmapped, store.Query{})
	if err != nil {
		return nil, err
	}
	known := placesOf(o)
	by := map[string]*support{}
	var out []*support
	for _, r := range rows {
		kind, label, said := store.Str(r, "kind"), store.Str(r, "label"), store.Str(r, "context")
		word, no := textutil.NormLabel(label), d.forbidType
		if kind == "property" {
			word, no = knowledge.PredKey(label), d.forbidProp
		}
		key := kind + " " + word
		if word == "" || no[word] || known[key] {
			continue
		}
		x := by[key]
		if x == nil {
			x = newSupport(kind, "", strings.ToLower(label))
			x.Example = said
			by[key], out = x, append(out, x)
		}
		x.examples[textutil.EntityKey(said)], x.docs[store.Str(r, "doc_id")] = true, true
	}
	return out, nil
}

// placesOf are the words that the ontology has for its classes and properties, each with its kind in front.
func placesOf(o *registry.Ontology) strset {
	out := strset{}
	for w := range classNames(o) {
		out["class "+w] = true
	}
	for _, p := range o.ActiveProperties("") {
		for _, w := range append([]string{p.Label}, p.Aliases...) {
			out["property "+knowledge.PredKey(strings.TrimLeft(w, "~"))] = true
		}
	}
	return out
}

// Learning from one document: what the workbench starts for a dropped file. Discovery looks for new classes and
// properties in it first, when the settings say so, and population then reads its facts together with those of every
// document still unread. With no ontology and too little text to propose one, the document is held until there is.

// JobKind is the kind of the job that learns from a document.
const JobKind = "extraction.learn"

// heldNote is the note on a document stored while there was no ontology to read it with.
const heldNote = "Stored, not read yet. There is no ontology, and the files so far do not repeat themselves " +
	"enough to propose one. It is read as soon as more files arrive or you add classes."

// discoveryNote is the note on a document whose discovery run failed.
const discoveryNote = "The ontology could not be updated from this file. Facts were extracted with the ontology " +
	"as it was."

// unreadNote is the error on a document with a part that gave no usable answer.
const unreadNote = "The model gave no usable answer for a part of this file. What it did answer is stored, and the " +
	"file is read again with the next one."

// compareWith is how many documents discovery looks at together, at least, when files arrive one by one.
const compareWith = 10

// mostCompared is the most documents that are looked at together then.
const mostCompared = 500

// window is how many documents are looked at together when files arrive one by one: twice as many as a class or
// property needs, or with a share as many as it takes for the share to ask for more than the plain number does.
func (p Params) window() int {
	n := max(compareWith, 2*p.MinDocs)
	if p.MinShare > 0 {
		n = max(n, int(math.Ceil(2*float64(p.MinDocs)/p.MinShare)))
	}
	return min(n, mostCompared)
}

// lesson is what the job carries.
type lesson struct {
	DocumentID string `json:"document_id"`
}

// LearnJob is the job that learns from a document. The same key queues the same work once.
func LearnJob(docID, key string) jobs.Job {
	raw, _ := json.Marshal(lesson{DocumentID: docID})
	return jobs.Job{Kind: JobKind, Payload: raw, DedupeKey: docID + "@" + key}
}

// Handle runs a job of JobKind. While the settings of its scope cannot be read it fails and is tried again, since a
// document read without the model the namespace wants would count as read.
func (s *Service) Handle(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var l lesson
	if err := json.Unmarshal(j.Payload, &l); err != nil {
		return nil, jobs.Fatal(err)
	}
	if j.Scope.Tenant != "" {
		ctx = scope.With(ctx, j.Scope)
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	if _, err := s.Follow(ctx); err != nil {
		return nil, err
	}
	return nil, s.Learn(ctx, l.DocumentID)
}

// Learn reads one document unless it was read before. A run that fails leaves its reason on the document, and only a
// failure of a store is returned. One document of a scope is learned from at a time, because a run also reads the
// others that wait.
func (s *Service) Learn(ctx context.Context, docID string) error {
	sc, err := rpc.ScopeOf(ctx, nil)
	if err != nil {
		return err
	}
	defer lockOf(&s.learning, sc)()
	p, err := s.Progress(ctx, []string{docID})
	if err != nil || (!p[docID].Unread() && p[docID].State != stateReading) {
		return err
	}
	b, err := s.bind(ctx, nil)
	if err != nil {
		return err
	}
	l := &learner{s: s, b: b, m: marks{st: b.st}, id: docID}
	return l.run(ctx)
}

// learner is one run of Learn.
type learner struct {
	s  *Service
	b  *bound
	m  marks
	id string
}

// stage records what is being done.
func (l *learner) stage(ctx context.Context, name string) error {
	return l.m.note(ctx, l.id, store.Row{"state": stateReading, "stage": name, "note": nil, "error": nil})
}

// unread lists the document and every other one that was not read yet.
func (l *learner) unread(ctx context.Context) ([]string, error) {
	waiting, err := l.b.docs.LatestDocs(ctx, true)
	if err != nil {
		return nil, err
	}
	out := []string{l.id}
	for _, id := range waiting {
		if id != l.id {
			out = append(out, id)
		}
	}
	return out, nil
}

// hasOntology tells whether there is any active class to read with.
func (l *learner) hasOntology(ctx context.Context) (bool, error) {
	o, err := l.b.reg.Ontology(ctx, "")
	if err != nil {
		return false, err
	}
	return len(o.ActiveClasses()) > 0, nil
}

// run runs discovery (when on) and population over the document and the ones still unread.
func (l *learner) run(ctx context.Context) error {
	todo, err := l.unread(ctx)
	if err != nil {
		return err
	}
	has, err := l.hasOntology(ctx)
	if err != nil {
		return err
	}
	note := ""
	if kset.Effective(ctx).GetExtraction().GetDiscoveryOnUpload() {
		if note, err = l.discover(ctx, todo); err != nil {
			return err
		}
		if has, err = l.hasOntology(ctx); err != nil {
			return err
		}
	}
	if !has {
		return l.m.note(ctx, l.id, store.Row{"state": stateHeld, "stage": nil, "note": heldNote})
	}
	if err := l.stage(ctx, "facts"); err != nil {
		return err
	}
	r, err := l.s.Run(ctx, nil, "population", todo, &RunParams{})
	if err != nil {
		return err
	}
	if store.Str(r, "status") != stateDone {
		why, _, _ := strings.Cut(store.Str(r, "error"), "\n")
		if store.Str(r, "status") == "cancelled" {
			why = errCancelled.Error()
		}
		if why == "" {
			why = "extraction failed"
		}
		err := l.m.note(context.WithoutCancel(ctx), l.id, store.Row{"state": stateFailed, "stage": nil, "error": why})
		return errors.Join(err, ctx.Err())
	}
	return l.finish(ctx, todo, r, note)
}

// finish records what each document that was read gave. The note is about the one that started the run.
func (l *learner) finish(ctx context.Context, read []string, run store.Row, note string) error {
	failed := store.Strings(store.Map(run, "stats"), "failed_documents")
	for _, id := range read {
		if _, err := l.m.hold(ctx, id, func(ctx context.Context) error {
			f, e, err := l.b.k.Yield(ctx, id)
			if err != nil {
				return err
			}
			vals := store.Row{"state": stateDone, "stage": nil, "note": nil, "error": nil,
				"stats": map[string]any{"facts": f, "entities": e, "population_run": store.Str(run, "id")}}
			if id == l.id {
				vals["note"] = basic.NilIfBlank(note)
			}
			r, err := l.m.st.Get(ctx, docReads, id)
			if err != nil {
				return err
			}
			switch {
			case slices.Contains(failed, id):
				vals["state"], vals["error"] = stateFailed, unreadNote
			case store.Str(r, "extracted") == "":
				vals = store.Row{"state": stateWaiting, "stage": nil}
			}
			return l.m.write(ctx, id, vals)
		}); err != nil {
			return err
		}
	}
	return nil
}

// compared adds to the documents to read, now and then, the last ones that were read before, as many as the window has.
// A class needs several documents that speak of it, so files that arrive one by one would otherwise add none. It does
// so each time half a window of new ones is in, or half of what there is while that is less. So a document is
// read for this about three times, however large the window is.
func (l *learner) compared(ctx context.Context, todo []string) ([]string, error) {
	where := expr.And(expr.NotNull("extracted"), expr.Ne("state", stateGone), expr.Not(expr.In("id", todo...)))
	n, err := l.b.st.Count(ctx, docReads, where)
	p, _ := needed(ctx)
	with := p.window()
	every := max(compareWith, min(with, n)) / 2
	if err != nil || len(todo) >= with || (n+len(todo))/every == n/every {
		return todo, err
	}
	rows, err := l.b.st.Rows(ctx, docReads, store.Query{Where: where,
		Order: []expr.Order{expr.Desc("updated_at"), expr.Desc("id")}, Limit: with - len(todo)})
	if err != nil {
		return nil, err
	}
	out := slices.Clone(todo)
	for _, r := range rows {
		out = append(out, store.Str(r, "id"))
	}
	return out, nil
}

// discover looks for classes and properties in every unread document, and now and then in the last ones that were read
// as well. It returns the note to keep when it failed.
func (l *learner) discover(ctx context.Context, todo []string) (string, error) {
	if err := l.stage(ctx, "schema"); err != nil {
		return "", err
	}
	seen, err := l.compared(ctx, todo)
	if err != nil {
		return "", err
	}
	r, err := l.s.Run(ctx, nil, "discovery", seen, &RunParams{})
	if err != nil {
		return "", err
	}
	if store.Str(r, "status") != stateDone {
		return discoveryNote, nil
	}
	return "", nil
}

// In-memory documents: a preview of pasted text, and tests that read fixtures instead of a document store.

// memDocs holds documents and their chunks in memory.
type memDocs struct {
	Docs   map[string]*Document
	Parts  map[string][]Chunk
	Order  []string
	Marked map[string]bool
}

// newMemDocs makes an empty store.
func newMemDocs() *memDocs {
	return &memDocs{Docs: map[string]*Document{}, Parts: map[string][]Chunk{}, Marked: map[string]bool{}}
}

// Put adds a document with its chunks.
func (m *memDocs) Put(d *Document, chunks []Chunk) {
	if _, ok := m.Docs[d.ID]; !ok {
		m.Order = append(m.Order, d.ID)
	}
	m.Docs[d.ID], m.Parts[d.ID] = d, chunks
}

// Document returns a document.
func (m *memDocs) Document(_ context.Context, id string) (*Document, error) {
	d, ok := m.Docs[id]
	if !ok {
		return nil, fault.NotFound("document %s", id)
	}
	return d, nil
}

// Chunks returns a document's chunks.
func (m *memDocs) Chunks(_ context.Context, id string) ([]Chunk, error) {
	if _, ok := m.Docs[id]; !ok {
		return nil, fault.NotFound("document %s", id)
	}
	return m.Parts[id], nil
}

// MarkExtracted records that a document was read.
func (m *memDocs) MarkExtracted(_ context.Context, id, _ string) error {
	m.Marked[id] = true
	if d, ok := m.Docs[id]; ok {
		d.Status = "extracted"
	}
	return nil
}

// Hold runs write: nothing is deleted or revised here.
func (m *memDocs) Hold(ctx context.Context, _, _ string, write func(ctx context.Context) error) (bool, error) {
	return true, write(ctx)
}

// LatestDocs lists the documents in the order they were added.
func (m *memDocs) LatestDocs(_ context.Context, onlyNew bool) ([]string, error) {
	var out []string
	for _, id := range m.Order {
		if !onlyNew || m.Docs[id].Status != "extracted" {
			out = append(out, id)
		}
	}
	return out, nil
}

// MemMarks keeps the marks of what was read in memory.
type MemMarks struct {
	mu   sync.Mutex
	read map[string]string
}

// NewMemMarks makes an empty set of marks.
func NewMemMarks() *MemMarks {
	return &MemMarks{read: map[string]string{}}
}

// Mark records that a document was read.
func (m *MemMarks) Mark(_ context.Context, d documents.Document) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.read[d.ID] = d.Stamp
	return nil
}

// Marked lists what was read.
func (m *MemMarks) Marked(context.Context) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.read), nil
}

// What a finished run reports to telemetry.

// factOutcomes names the statistic of a population run behind each outcome of argus.extraction.facts.
var factOutcomes = map[string]string{"committed": "committed", "flagged": "flagged", "queued": "queued",
	"superseded": "superseded", "conflicts": "conflict", "dropped_ungrounded": "dropped"}

// algorithm names the algorithm that a run of a kind uses.
func algorithm(ctx context.Context, kind string) string {
	if kind == "population" {
		return Populations.Known(kset.Algorithm(ctx, Populations.Name()).Name)
	}
	return Discoveries.Known(kset.Algorithm(ctx, Discoveries.Name()).Name)
}

// report sends a run's metrics. docs is how many documents it was given.
func report(ctx context.Context, kind string, start time.Time, docs int, stats map[string]any, runErr error) {
	outcome := "done"
	if runErr != nil {
		outcome = "failed"
	}
	tags := map[string]string{"kind": kind, "algorithm": algorithm(ctx, kind), "outcome": outcome}
	telemetry.Timed(ctx, "argus.run.duration", start, tags)
	telemetry.Count("argus.runs", 1, tags)
	if runErr != nil {
		return
	}
	telemetry.Count("argus.run.documents", basic.Number(stats, "documents", float64(docs)),
		map[string]string{"kind": kind})
	if kind == "discovery" {
		telemetry.Count("argus.discovery.ops", basic.Number(stats, "ops", 0), nil)
		return
	}
	for key, out := range factOutcomes {
		if n := basic.Number(stats, key, 0); n > 0 {
			telemetry.Count("argus.extraction.facts", n, map[string]string{"outcome": out})
		}
	}
}

// ExtractionService: discovery and population runs recorded in the runs table (the run row is the error report),
// and a preview that reads one document or a pasted text and writes nothing. The feature choices come from the
// effective settings: the backend (heuristic, or model when model calls are on), readings, valid time, time
// source, gleanings, the review mode (gated holds what a person must see) and the commit threshold.

// Service runs extraction over the domains it reads and writes.
type Service struct {
	St   *store.Store
	Reg  *registry.Store
	K    *knowledge.Knowledge
	Read docs.Reader
	Gen  llmgateway.Generator
	Docs Docs // in place of Read, for tests
	// Unstored reads a text in a format as the document store would, and stores nothing.
	Unstored func(ctx context.Context, id, text, format string) (*documents.Document, []documents.Passage, error)
	// Meaning, when set, gives the embedding model that finds similar examples and properties for a text.
	Meaning Meaning
	// Gone, when set, is told of deleted documents after what was derived from them is settled, so that others who
	// keep their words can let go of them. purged says that their history goes too. It may be told twice.
	Gone func(ctx context.Context, docIDs []string, purged bool) error
	// Returned, when set, is told of documents that are there again after Gone was told of them.
	Returned func(ctx context.Context, docIDs []string) error

	learning sync.Map // the lock of each scope's Learn
}

// The access actions of ExtractionService: reading runs and previews is ontology.read, a run is for
// who may edit the ontology, and whoever may add sources can stop one.

// Calls are the procedures that the domain serves, each with the right it takes.
func (s *Service) Calls() []rpc.Mount {
	edit, read, upload := access.OntologyEdit, access.OntologyRead, access.SourcesUpload
	return []rpc.Mount{
		rpc.Call(extractionv1connect.ExtractionServiceGetRunProcedure, read, s.GetRun),
		rpc.Call(extractionv1connect.ExtractionServiceListRunsProcedure, read, s.ListRuns),
		rpc.Stream(extractionv1connect.ExtractionServiceWatchRunProcedure, read, s.WatchRun),
		rpc.Call(extractionv1connect.ExtractionServicePreviewProcedure, read, s.Preview),
		rpc.Call(extractionv1connect.ExtractionServiceGetReadingProcedure, read, s.GetReading),
		rpc.Call(extractionv1connect.ExtractionServicePreviewEvidenceProcedure, read, s.PreviewEvidence),
		rpc.Call(extractionv1connect.ExtractionServiceStartDiscoveryProcedure, edit, s.StartDiscovery),
		rpc.Call(extractionv1connect.ExtractionServiceStartPopulationProcedure, edit, s.StartPopulation),
		rpc.Call(extractionv1connect.ExtractionServiceCancelRunProcedure, upload, s.CancelRun),
	}
}

// bound is the service bound to one scope.
type bound struct {
	st   *store.Store
	reg  *registry.Store
	k    *knowledge.Knowledge
	docs Docs
}

// bind binds every domain the service uses to the call's scope.
func (s *Service) bind(ctx context.Context, sc *commonv1.Scope) (*bound, error) {
	sp, err := rpc.ScopeOf(ctx, sc)
	if err != nil {
		return nil, err
	}
	st, err := s.St.For(ctx, sp)
	if err != nil {
		return nil, err
	}
	rs, err := s.Reg.St.For(ctx, sp)
	if err != nil {
		return nil, err
	}
	k, err := s.K.For(ctx, sp)
	if err != nil {
		return nil, err
	}
	b := &bound{st: st, reg: registry.NewStore(rs), k: k, docs: s.Docs}
	if b.docs == nil {
		b.docs = StoredDocs{R: s.Read, Marks: marks{st: st}}
	}
	return b, nil
}

// RunParams are the options of one run, on top of the effective settings. With Kept nothing is read: the facts are the
// ones written down before.
type RunParams struct {
	Backend       string
	Readings      int
	BudgetUSD     float64
	ReadValidTime bool
	Models        *commonv1.Models
	Author        string
	OnlyNew       bool
	Kept          *Kept
	NoPasses      bool // leave out the passes over the whole graph, for a caller that runs more and then calls Passes
}

// paramsOf reads a request's run options.
func paramsOf(o *extractionv1.RunOptions, a *commonv1.Author) *RunParams {
	p := &RunParams{Readings: int(o.GetReadings()), BudgetUSD: o.GetBudgetUsd(), ReadValidTime: o.GetReadValidTime(),
		Models: o.GetModels(), Author: a.GetId()}
	switch o.GetBackend() {
	case extractionv1.Backend_BACKEND_HEURISTIC:
		p.Backend = "heuristic"
	case extractionv1.Backend_BACKEND_CLAUDE:
		p.Backend = "model"
	}
	return p
}

// Backend builds the reader for a run: the one the run names, else the settings' algorithm, else the settings'
// backend. No model is called when there is no generator or the settings turn model calls for extraction off.
func (s *Service) Backend(ctx context.Context, p *RunParams, runID string) (Backend, error) {
	if p == nil {
		p = &RunParams{}
	}
	if p.Kept != nil {
		return &keptReader{Heuristic: NewHeuristic(), kept: *p.Kept}, nil
	}
	st := kset.Effective(ctx)
	ex := st.GetExtraction()
	in := readerInput{Config: modelConfig{Models: p.Models, BudgetUSD: st.GetLlm().GetBudgetUsd(), RunID: runID,
		Meaning: s.Meaning}}
	if p.BudgetUSD > 0 {
		in.Config.BudgetUSD = p.BudgetUSD
	}
	if s.Gen != nil && kset.LLMOn(ctx, "extract") {
		in.Gen = s.Gen
	}
	under := map[string]any{"gleanings": ex.GetGleanings(), "readings": ex.GetReadings(),
		"read_valid_time": ex.GetReadValidTime() || p.ReadValidTime}
	spec := readerSpec(kset.Algorithm(ctx, readers.Name()), ex.GetBackend(), p.Backend)
	if p.Readings > 0 {
		under["readings"] = p.Readings
		spec.Params = maps.Clone(spec.Params)
		delete(spec.Params, "readings")
	}
	return readers.Build(in, spec, under)
}

// readerSpec picks the reader: the run's word wins, then the algorithm settings, then the backend setting. The
// backend's older names all mean the model reader. Parameters stay with the reader they were set for.
func readerSpec(spec algo.Spec, setting, run string) algo.Spec {
	if spec.Name == "" {
		spec.Name = readerName(setting)
	}
	if run = readerName(run); run != "" && run != spec.Name {
		return algo.Spec{Name: run}
	}
	return spec
}

// readerName is the registered name of a backend as settings and requests write it.
func readerName(name string) string {
	if name == "llm" || name == "claude" {
		return "model"
	}
	return name
}

// mostNamed is how many documents the row of a run names. It always says how many there were.
const mostNamed = 1000

// Run records and runs one discovery or population run and returns its row. A run that fails is recorded as
// failed with its error, one that was cancelled stays cancelled, and only a store failure is returned as an error.
func (s *Service) Run(ctx context.Context, sc *commonv1.Scope, kind string, docIDs []string, p *RunParams) (
	store.Row, error) {
	if kind != "discovery" && kind != "population" {
		return nil, fault.Invalid("%s", "unknown run kind "+kind)
	}
	b, err := s.bind(ctx, sc)
	if err != nil {
		return nil, err
	}
	if sp, err := rpc.ScopeOf(ctx, sc); err == nil {
		ctx = scope.With(ctx, sp)
	}
	if len(docIDs) == 0 {
		if docIDs, err = b.docs.LatestDocs(ctx, kind == "population" && p.OnlyNew); err != nil {
			return nil, err
		}
	}
	params := map[string]any{"doc_ids": basic.Anys(docIDs[:min(len(docIDs), mostNamed)]), "documents": len(docIDs),
		"backend": p.Backend, "readings": p.Readings, "only_new": p.OnlyNew}
	if chosen := kset.Chosen(ctx).String(); chosen != "" {
		params["algorithms"] = chosen
	}
	id, err := b.st.Insert(ctx, Runs, store.Row{"kind": kind, "status": "queued", "params": params,
		"stats": map[string]any{}, "started_at": store.NowOf(ctx)})
	if err != nil {
		return nil, err
	}
	if _, err := b.st.Update(ctx, Runs, expr.And(expr.Eq("id", id), expr.Eq("status", "queued")), "",
		store.Row{"status": "running"}); err != nil {
		return nil, err
	}
	start := time.Now()
	rctx, end := telemetry.Span(ctx, "argus.run", kind, map[string]string{"kind": kind, "run_id": id})
	rctx = llmgateway.WithPatience(rctx, llmgateway.LongPatience)
	stats, runErr := s.execute(withCancel(rctx, stillWanted(b, id)), b, kind, docIDs, id, p)
	end(runErr)
	report(ctx, kind, start, len(docIDs), stats, runErr)
	vals := store.Row{"status": "done", "stats": stats, "finished_at": store.NowOf(ctx)}
	if runErr != nil {
		vals["status"], vals["error"] = "failed", runErr.Error()
	}
	ctx = context.WithoutCancel(ctx)
	if _, err := b.st.Update(ctx, Runs, expr.And(expr.Eq("id", id), expr.Eq("status", "running")), "",
		vals); err != nil {
		return nil, err
	}
	return b.st.Get(ctx, Runs, id)
}

// stillWanted is the check a run makes between documents: it ends when its row was cancelled.
func stillWanted(b *bound, id string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		r, err := b.st.Get(ctx, Runs, id)
		if err != nil {
			return err
		}
		if store.Str(r, "status") == "cancelled" {
			return errCancelled
		}
		return nil
	}
}

// execute runs one run's work. What it used comes back with an error too.
func (s *Service) execute(ctx context.Context, b *bound, kind string, docIDs []string, runID string,
	p *RunParams) (map[string]any, error) {
	be, err := s.Backend(ctx, p, runID)
	if err != nil {
		return map[string]any{}, err
	}
	gated := kset.Effective(ctx).GetReview().GetMode() == "gated"
	var stats map[string]any
	if kind == "discovery" {
		stats, err = s.discover(ctx, b, be, docIDs, runID, p, gated)
	} else {
		stats, err = s.populate(ctx, b, be, docIDs, runID, p, gated)
	}
	if err != nil {
		stats = map[string]any{}
	}
	u := be.Usage()
	stats["usage"] = map[string]any{"calls": u.Calls, "input_tokens": u.InputTokens, "output_tokens": u.OutputTokens,
		"cost_usd": u.CostUSD, "cache_hits": u.CacheHits}
	if m, ok := be.(*Model); ok {
		m.tell(stats)
	}
	return stats, err
}

// discover runs discovery. With the review mode gated the change set waits for a person.
func (s *Service) discover(ctx context.Context, b *bound, be Backend, docIDs []string, runID string, p *RunParams,
	gated bool) (map[string]any, error) {
	disc, err := Discoveries.Build(DiscoveryInput{Docs: b.docs, Registry: b.reg, Review: b.k.Review(), Reader: be,
		AutoApply: !gated}, kset.Algorithm(ctx, Discoveries.Name()), evidenceParams(ctx))
	if err != nil {
		return nil, err
	}
	author := p.Author
	if author == "" {
		author = "discovery"
	}
	res, err := disc.Run(ctx, docIDs, runID, author)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"changeset_id": basic.NilIfBlank(res.ChangesetID)}
	for k, v := range res.Stats {
		out[k] = v
	}
	return out, nil
}

// unmapped replaces what is kept of the documents that were read by what the ontology could not take this time.
func (b *bound) unmapped(ctx context.Context, docIDs []string, rows []store.Row) error {
	return b.st.InTx(ctx, func(ctx context.Context) error {
		for ids := range slices.Chunk(docIDs, mostNamed) {
			if _, err := b.st.Delete(ctx, Unmapped, expr.In("doc_id", ids...)); err != nil {
				return err
			}
		}
		for some := range slices.Chunk(rows, mostNamed) {
			if err := b.st.InsertMany(ctx, Unmapped, some); err != nil {
				return err
			}
		}
		return nil
	})
}

// populate runs population, records what it could not map and runs the knowledge passes after it.
func (s *Service) populate(ctx context.Context, b *bound, be Backend, docIDs []string, runID string, p *RunParams,
	gated bool) (map[string]any, error) {
	st := kset.Effective(ctx)
	under := map[string]any{"commit_threshold": st.GetReview().GetCommitThreshold()}
	if ts := st.GetExtraction().GetTimeSource(); ts != "" {
		under["time_source"] = ts
	}
	pop, err := Populations.Build(PopulationInput{Docs: b.docs, Registry: b.reg, Knowledge: b.k, Reader: be,
		HoldLowConfidence: gated}, kset.Algorithm(ctx, Populations.Name()), under)
	if err != nil {
		return nil, err
	}
	stats, err := pop.Run(ctx, docIDs, runID)
	if err != nil {
		return nil, err
	}
	if err := b.unmapped(ctx, docIDs, pop.Unmapped()); err != nil {
		return nil, err
	}
	if p.NoPasses {
		return stats, nil
	}
	kn, err := b.k.AfterPopulation(ctx, p.Models)
	if err != nil {
		return nil, err
	}
	stats["knowledge"] = kn
	return stats, nil
}

// Passes runs what a run with NoPasses left out.
func (s *Service) Passes(ctx context.Context, models *commonv1.Models) (map[string]map[string]int, error) {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return nil, err
	}
	return b.k.AfterPopulation(ctx, models)
}

// Ready tells whether the context's scope has any class to read facts with.
func (s *Service) Ready(ctx context.Context) (bool, error) {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return false, err
	}
	o, err := b.reg.Ontology(ctx, "")
	if err != nil {
		return false, err
	}
	return len(o.ActiveClasses()) > 0, nil
}

// The tables of the extraction schema, as the store reads and versions them: the runs of discovery and population,
// what population read that the ontology has no class or property for, and what is remembered of each document.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables...)
}

// Runs holds the discovery and population runs.
var Runs = &store.Table{Name: "runs", ValidOf: store.WhileRun, Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "status", store.Text, "params", store.JSON, "stats", store.JSON,
	"error", store.Text, "started_at", store.Stamp, "finished_at", store.Stamp)}

// Unmapped holds the type words and predicates population could not map to the ontology.
var Unmapped = &store.Table{Name: "unmapped", Unversioned: true, Columns: store.Cols(
	"id", store.Text, "doc_id", store.Text, "kind", store.Text, "label", store.Text, "context", store.Text)}

// docReads holds what is remembered of each document: the stamp of the text that was seen and of the text population
// read, how far the reading got, and what a deletion settled.
var docReads = &store.Table{Name: "doc_reads", Index: []string{"state"}, Columns: store.Cols(
	"id", store.Text, "source_ref", store.Text, "stamp", store.Text, "extracted", store.Text, "state", store.Text,
	"stage", store.Text, "note", store.Text, "error", store.Text, "stats", store.JSON, "reading", store.JSON,
	"updated_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{Runs, Unmapped, docReads}
