// Following the document store. The knowledge layer sits above the store and hears of new, changed and deleted
// documents from its change feed, or by comparing what it holds with what was seen when it keeps no feed. Follow
// applies the changes: evidence moves to a new revision, and what rested only on a deleted document goes. It is quick
// and calls no model. Learn then reads facts out of a document. What is known of each document is a row of doc_reads.

package extraction

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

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

// wants tells whether facts are read from a new document without being asked. A record without prose has nothing to
// read.
func wants(ctx context.Context, d documents.Document) bool {
	if about, ok := record.Of(d.Meta); ok && len(about.Prose) == 0 {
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
			"stage": nil, "note": nil, "error": nil, "stats": toMap(got)}); err != nil {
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

// toMap turns a value into its JSON object.
func toMap(v any) map[string]any {
	out := map[string]any{}
	if raw, err := json.Marshal(v); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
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
