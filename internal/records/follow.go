// Following the documents. A change of the documents files one job per scope and window. The job takes the fields of
// new records, sorts records into kinds and applies the rules of the kinds. It works in small steps, each of which can
// be repeated, and files another job when a minute was not enough.

package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	// FollowKind is the kind of the jobs that keep the records current.
	FollowKind = "records.follow"

	// window is how long changes are collected before a job looks at them together.
	window = 2 * time.Second
	// shift is how long one job goes on.
	shift = time.Minute
	// pageSize is how many documents are read at a time.
	pageSize = 200
	// lock keeps two jobs of a scope from changing the same records at once.
	lock = "records"

	// The places in the store of a scope where a job notes how far it got.
	versionKey = "records.version"
	cursorKey  = "records.cursor"
	scopeKey   = "records.scope"
)

// Changed files a job after something in a scope changed. It costs next to nothing when it is called again in the same
// window, and two small reads when no document changed.
func (s *Service) Changed(ctx context.Context, sc scope.Scope) error {
	end := time.Now().UnixNano()/int64(window) + 1
	s.mu.Lock()
	done := s.filed[sc] >= end
	s.mu.Unlock()
	if done {
		return nil
	}
	c, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	version, err := s.Docs.Version(c)
	if err != nil {
		return err
	}
	known, err := st.KVGet(c, versionKey, "")
	if err != nil || known == version {
		return err
	}
	if err := s.file(ctx, sc, strconv.FormatInt(end, 10), time.Unix(0, end*int64(window))); err != nil {
		return err
	}
	s.mu.Lock()
	if s.filed == nil {
		s.filed = map[scope.Scope]int64{}
	}
	s.filed[sc] = max(s.filed[sc], end)
	s.mu.Unlock()
	return nil
}

// soon files a job that runs now.
func (s *Service) soon(ctx context.Context, sc scope.Scope) error {
	return s.file(ctx, sc, "now "+strconv.FormatInt(time.Now().UnixNano(), 10), time.Time{})
}

// Follow is the handler of records.follow jobs.
func (s *Service) Follow(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	left, err := s.CatchUp(ctx, j.Scope, time.Now().Add(shift))
	if left {
		err = errors.Join(err, s.soon(ctx, j.Scope))
	}
	return nil, err
}

// CatchUp brings the records of a scope and what they say in the graph up to date. It stops at a deadline, unless that
// is zero, and tells whether something is left to do.
func (s *Service) CatchUp(ctx context.Context, sc scope.Scope, until time.Time) (bool, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return false, err
	}
	if err := kset.Known(ctx); err != nil {
		return false, err
	}
	version, err := s.Docs.Version(ctx)
	if err != nil {
		return false, err
	}
	if err := s.take(ctx, st); err != nil {
		return false, err
	}
	if err := st.Exclusive(ctx, lock, func(ctx context.Context) error { return s.sort(ctx, st) }); err != nil {
		return false, err
	}
	left, err := s.clear(ctx, st, until)
	if err != nil || left {
		return left, err
	}
	left, err = s.apply(ctx, st, until)
	if err != nil || left {
		return left, err
	}
	return false, st.KVSet(ctx, versionKey, version)
}

// take brings the fields in line with the documents, by the change feed when the document store keeps one. A scope that
// was copied from another one starts with a full comparison, because the feed of its documents is another one.
func (s *Service) take(ctx context.Context, st *store.Store) (err error) {
	ctx, done := telemetry.Work(ctx, "records", "read")
	defer func() { done(err) }()
	own := st.Scope().Key()
	was, err := st.KVGet(ctx, scopeKey, "")
	if err != nil {
		return err
	}
	if !s.Docs.Store.Capabilities().Feed {
		return s.compare(ctx, st)
	}
	if was != "" && was != own {
		if err := s.compare(ctx, st); err != nil {
			return err
		}
		if err := st.KVSet(ctx, cursorKey, ""); err != nil {
			return err
		}
	}
	if was != own {
		if err := st.KVSet(ctx, scopeKey, own); err != nil {
			return err
		}
	}
	for more := true; more; {
		err := st.Exclusive(ctx, lock, func(ctx context.Context) error {
			more, err = s.next(ctx, st)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// next takes one page of the feed. It is false at the end of it.
func (s *Service) next(ctx context.Context, st *store.Store) (bool, error) {
	at, err := st.KVGet(ctx, cursorKey, "")
	if err != nil {
		return false, err
	}
	cursor, _ := at.(string)
	changes, err := s.Docs.Changes(ctx, cursor, pageSize)
	if err != nil || len(changes) == 0 {
		return false, err
	}
	var ids []string
	about := map[string]bool{}
	for _, c := range changes {
		for _, id := range []string{c.Previous, c.DocID} {
			if id != "" && !about[id] {
				about[id], ids = true, append(ids, id)
			}
		}
	}
	if err := s.settle(ctx, st, ids, nil); err != nil {
		return false, err
	}
	return true, st.KVSet(ctx, cursorKey, changes[len(changes)-1].Cursor)
}

// compare takes the documents that are not known with the text they have now, and lets go of the others.
func (s *Service) compare(ctx context.Context, st *store.Store) error {
	return st.Exclusive(ctx, lock, func(ctx context.Context) error {
		have, err := st.Rows(ctx, rows, store.Query{Cols: []string{"id", "stamp"}})
		if err != nil {
			return err
		}
		stamps := map[string]string{}
		for _, r := range have {
			stamps[store.Str(r, "id")] = store.Str(r, "stamp")
		}
		ds, err := s.Docs.List(ctx, documents.Query{Current: true})
		if err != nil {
			return err
		}
		var ids []string
		for _, d := range ds {
			stamp, known := stamps[d.ID]
			delete(stamps, d.ID)
			if _, ok := record.Of(d.Meta); (ok || known) && stamp != d.Stamp || ok && !known {
				ids = append(ids, d.ID)
			}
		}
		for id := range stamps {
			ids = append(ids, id)
		}
		for len(ids) > 0 {
			n := min(len(ids), pageSize)
			if err := s.settle(ctx, st, ids[:n], nil); err != nil {
				return err
			}
			ids = ids[n:]
		}
		return nil
	})
}

// settle brings the rows of some documents in line with them. A document that is gone, replaced or taken back, or that
// is no record, has none. Texts are read by the form of the kind that they are to go into, if there is one.
func (s *Service) settle(ctx context.Context, st *store.Store, ids []string, into *kind) error {
	ds, err := s.Docs.List(ctx, documents.Query{IDs: ids, Body: true})
	if err != nil {
		return err
	}
	have, err := st.Rows(ctx, rows, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return err
	}
	old := map[string]store.Row{}
	for _, r := range have {
		old[store.Str(r, "id")] = r
	}
	r := &reading{into: into}
	if err := r.prepare(ctx, st, ds); err != nil {
		return err
	}
	var fresh []store.Row
	var newer [][2]store.Row
	for _, d := range ds {
		if d.Superseded || d.Period.Void {
			continue
		}
		have, was := old[d.ID], r.before[d.SourceRef]
		if r.settled(have, d) {
			delete(old, d.ID)
			continue
		}
		row := r.row(d, was)
		if row == nil {
			continue
		}
		fresh = append(fresh, row)
		if was != nil {
			old[store.Str(was, "id")], newer = nil, append(newer, [2]store.Row{was, row})
		}
	}
	if err := s.replace(ctx, st, old, fresh); err != nil {
		return err
	}
	return s.moved(ctx, st, old, newer)
}

// moved has the records written again that point to records that are gone, or whose newer text has another id.
func (*Service) moved(ctx context.Context, st *store.Store, gone map[string]store.Row, newer [][2]store.Row) error {
	ks, err := allKinds(ctx, st)
	if err != nil {
		return err
	}
	var others []store.Row
	for _, n := range newer {
		if renamed(ks, n[0], n[1]) {
			others = append(others, n[0], n[1])
		}
	}
	for _, r := range gone {
		if r != nil {
			others = append(others, r)
		}
	}
	_, err = touch(ctx, st, ks, others)
	return err
}

// replace deletes the rows of documents that are gone, with what they said in the graph, and writes the fresh ones. A
// row without content stands for a record whose newer text takes over what it said.
func (s *Service) replace(ctx context.Context, st *store.Store, old map[string]store.Row, fresh []store.Row) error {
	var gone []string
	for id, r := range old {
		gone = append(gone, id)
		if store.Str(r, "entity_id") == "" {
			continue
		}
		if _, _, err := s.Graph.Write(ctx, Entry{Doc: documents.Document{ID: id, SourceRef: store.Str(r, "source_ref")},
			Wrote: rawOf(r["wrote"])}); err != nil {
			return err
		}
	}
	if len(gone) > 0 {
		if _, err := st.Delete(ctx, rows, expr.In("id", gone...)); err != nil {
			return err
		}
	}
	return st.InsertMany(ctx, rows, fresh)
}

// since is when a record happened, as its document says, else when it was stored.
func since(d documents.Document) string {
	if at := d.Start(); at != "" {
		return at
	}
	return d.CreatedAt
}

// sameMoment tells whether two texts are the same moment, in whatever form they write it.
func sameMoment(a, b string) bool {
	x, err := bitemporal.NormTime(a)
	if err != nil {
		return a == b
	}
	y, err := bitemporal.NormTime(b)
	return err == nil && bitemporal.Day(x) == bitemporal.Day(y)
}

// rowOf is the row of a record. A newer text keeps the kind and takes over what the one before said in the graph. What
// is new in it holds since the date it gives, or since it was stored when that date is not a later one.
func rowOf(d documents.Document, read []reads, was store.Row) store.Row {
	fields := map[string]any{}
	size := 0
	for _, f := range read {
		key := record.Key(f.Path)
		texts, _ := fields[key].([]any)
		fields[key] = append(texts, f.Value)
		size++
	}
	r := store.Row{"id": d.ID, "source_ref": d.SourceRef, "title": d.Name(), "date": since(d), "stamp": d.Stamp,
		"fields": fields, "size": size, "applied": "", "kind_id": nil, "entity_id": nil, "wrote": nil, "older": nil,
		"changed": nil}
	if was == nil {
		return r
	}
	r["kind_id"], r["entity_id"], r["wrote"] = was["kind_id"], was["entity_id"], was["wrote"]
	if store.Str(was, "id") == d.ID {
		return r
	}
	r["older"], r["changed"] = store.Str(was, "id"), d.CreatedAt
	if at := since(d); at > store.Str(was, "date") {
		r["changed"] = at
	}
	return r
}

// rawOf is a JSON value of a row as text.
func rawOf(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

// Gone lets go of the records of deleted documents. What they said in the graph went with the documents, save for what
// a job wrote while they were deleted, which goes now. Records that point to them are written again by the next job.
func (s *Service) Gone(ctx context.Context, sc scope.Scope, ids []string) error {
	c, st, err := s.Home.In(ctx, sc)
	if err != nil || len(ids) == 0 {
		return err
	}
	where := expr.In("id", ids...)
	if n, err := st.Count(c, rows, where); err != nil || n == 0 {
		return err
	}
	again := false
	err = st.Exclusive(c, lock, func(c context.Context) error {
		gone, err := st.Rows(c, rows, store.Query{Where: where})
		if err != nil {
			return err
		}
		ks, err := allKinds(c, st)
		if err != nil {
			return err
		}
		old := map[string]store.Row{}
		for _, r := range gone {
			old[store.Str(r, "id")] = r
		}
		if err := s.replace(c, st, old, nil); err != nil {
			return err
		}
		again, err = touch(c, st, ks, gone)
		return err
	})
	if err != nil || !again {
		return err
	}
	return s.soon(ctx, sc)
}

// appliedOf is how the rows of a kind note that its rules were applied.
func (k *kind) appliedOf() string {
	if !k.active {
		return "off"
	}
	return fmt.Sprint(k.version)
}
