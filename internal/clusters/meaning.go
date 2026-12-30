// Topics by meaning need a vector from an embedding model for each wording. A job has the model read one document of
// each, a slice at a time, so that a slow model on the same machine is fine too. Only one job reads for a scope at a
// time, and nothing is read twice.

package clusters

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	// ReadKind is the kind of the jobs that have a model read documents.
	ReadKind = "clusters.read"

	slice     = 960              // the documents of one job
	batch     = 96               // the documents of one call
	readChars = 6000             // of a document
	silent    = 2 * time.Minute  // a job that said nothing for this long is lost
	pause     = 10 * time.Minute // after a model did not answer

	// readingKey is where it says that a model is reading, or why it is not, with the name of the model behind it.
	readingKey = "clusters.reading "
)

// know loads what the model has read from the store. A corpus that was asked before has most of it already.
func (s *Service) know(ctx context.Context, st *store.Store, c *corpus, model string) error {
	if c.model != model {
		c.model, c.dims, c.read = model, 0, map[string]grouping.Vector{}
		c.forget()
		return pages(ctx, st, vectors, expr.Eq("model", model), c.learn)
	}
	for some := range slices.Chunk(c.unread(), pageSize) {
		rows, err := st.Rows(ctx, vectors, store.Query{Where: expr.And(expr.Eq("model", model),
			expr.In("id", some...))})
		if err != nil {
			return err
		}
		if err := c.learn(rows); err != nil {
			return err
		}
	}
	return nil
}

// learn takes in vectors. One of an older text of its document does not count.
func (c *corpus) learn(rows []store.Row) error {
	for _, r := range rows {
		i, ok := c.at[store.Str(r, "id")]
		if !ok || c.docs[i].stamp != store.Str(r, "stamp") {
			continue
		}
		v, err := unpack(store.Str(r, "vector"))
		if err != nil {
			return err
		}
		if c.dims == 0 {
			c.dims = len(v.Small)
		}
		if len(v.Small) == c.dims && c.read[c.docs[i].id].Empty() {
			c.read[c.docs[i].id] = v
			c.forget()
		}
	}
	return nil
}

// enough tells whether the model has read so much that topics can be found by meaning. The few documents that are left
// go to the topic whose wording is the closest until they are read too.
func enough(r *pb.Reading) bool { return r == nil || 10*(r.Total-r.Done) <= r.Total }

// ready brings what the model read up to date. While documents are missing, it has them read
// and tells how far that is.
func (s *Service) ready(ctx context.Context, st *store.Store, c *corpus, model string) (*pb.Reading, error) {
	if err := s.know(ctx, st, c, model); err != nil {
		return nil, err
	}
	left := len(c.unread())
	if left == 0 {
		return nil, nil
	}
	out := &pb.Reading{Done: basic.Int32(len(c.base) - left), Total: basic.Int32(len(c.base))}
	note, at, err := heard(ctx, st, model)
	if err != nil {
		return nil, err
	}
	if note != "" && time.Since(at) < pause {
		out.Note = note
		return out, nil
	}
	return out, s.fileReading(ctx, st)
}

// fileReading files a job that goes on reading, at most one every ten seconds. Nothing is read for somebody who may
// not ask a model.
func (s *Service) fileReading(ctx context.Context, st *store.Store) error {
	if !mayAsk(ctx) {
		return nil
	}
	return s.file(ctx, st.Scope(), ReadKind, strconv.FormatInt(time.Now().Unix()/10, 10), time.Time{})
}

// claim takes the right to read for a job, false when another one is reading.
func claim(ctx context.Context, st *store.Store, model string) (bool, error) {
	mine := false
	err := st.Exclusive(ctx, "clusters.read", func(ctx context.Context) error {
		note, at, err := heard(ctx, st, model)
		if err != nil {
			return err
		}
		if note == "" && time.Since(at) < silent {
			return nil
		}
		mine = true
		return say(ctx, st, model, "")
	})
	return mine, err
}

// say writes that a model is reading, or why it is not.
func say(ctx context.Context, st *store.Store, model, note string) error {
	return st.KVSet(ctx, readingKey+model, map[string]any{"note": note, "at": store.Now()})
}

// heard is what say wrote last about a model and when, long ago when it is not reading.
func heard(ctx context.Context, st *store.Store, model string) (note string, at time.Time, err error) {
	v, err := st.KVGet(ctx, readingKey+model, nil)
	r, _ := v.(map[string]any)
	return store.Str(r, "note"), bitemporal.Moment(store.Str(r, "at")), err
}

// Read is the handler of clusters.read jobs. It reads a slice of the documents and files the next one.
func (s *Service) Read(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	e, model, err := s.model(ctx)
	if err != nil || e == nil {
		return nil, err
	}
	if mine, err := claim(ctx, st, model); err != nil || !mine {
		return nil, err
	}
	more, err := s.readSlice(ctx, st, e)
	if err != nil {
		slog.WarnContext(ctx, "documents could not be read for clusters", "model", model, "error", err)
		return nil, say(context.WithoutCancel(ctx), st, model, "The embedding model did not answer: "+
			grouping.Short(err.Error(), 200))
	}
	if err := st.KVSet(ctx, readingKey+model, nil); err != nil {
		return nil, err
	}
	if more {
		return nil, s.file(ctx, j.Scope, ReadKind, "after "+strconv.FormatInt(j.ID, 10), time.Time{})
	}
	return nil, s.Changed(ctx, j.Scope)
}

// readSlice reads the next documents and tells whether there are more.
func (s *Service) readSlice(ctx context.Context, st *store.Store, e index.Embedder) (bool, error) {
	var ids []string
	stamps, all := map[string]string{}, map[string]bool{}
	more := false
	err := s.withCorpus(ctx, st, func(c *corpus) error {
		if err := s.know(ctx, st, c, e.Name()); err != nil {
			return err
		}
		ids = c.unread()
		more = len(ids) > slice
		ids = ids[:min(len(ids), slice)]
		for _, id := range ids {
			stamps[id] = c.docs[c.at[id]].stamp
		}
		if len(ids) == 0 {
			for id := range c.at {
				all[id] = true
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if len(ids) == 0 {
		return false, forgetOld(ctx, st, all)
	}
	for some := range slices.Chunk(ids, batch) {
		if err := s.readSome(ctx, st, e, some, stamps); err != nil {
			return false, err
		}
	}
	return more, nil
}

// readSome has the model read a few documents and keeps the vectors.
func (s *Service) readSome(ctx context.Context, st *store.Store, e index.Embedder, ids []string,
	stamps map[string]string) error {
	body, err := s.bodies(ctx, ids)
	if err != nil {
		return err
	}
	texts := make([]string, len(ids))
	for i, id := range ids {
		texts[i] = wordsFor(body[id])
	}
	vs, err := e.Embed(ctx, texts)
	if err != nil {
		return err
	}
	if len(vs) != len(ids) {
		return fmt.Errorf("it gave %d vectors for %d texts", len(vs), len(ids))
	}
	rows := make([]store.Row, len(ids))
	for i, id := range ids {
		rows[i] = store.Row{"id": id, "model": e.Name(), "stamp": stamps[id], "vector": pack(vs[i])}
	}
	err = st.InTx(ctx, func(ctx context.Context) error {
		if _, err := st.Delete(ctx, vectors, expr.In("id", ids...)); err != nil {
			return err
		}
		if err := st.InsertMany(ctx, vectors, rows); err != nil {
			return err
		}
		return say(ctx, st, e.Name(), "")
	})
	if err != nil {
		return err
	}
	counted(stepRead, len(ids))
	return s.lost(ctx, ids, func(gone []string) error {
		_, err := st.Delete(ctx, vectors, expr.In("id", gone...))
		return err
	})
}

// wordsFor is what the model reads of a document: its title and its beginning. A source without a title is called by
// its reference, such as the number of a ticket, which says nothing about its subject.
func wordsFor(d documents.Document) string {
	s := d.Body
	if d.Title != "" && d.Title != d.SourceRef {
		s = d.Title + "\n" + s
	}
	if utf8.RuneCountInString(s) > readChars {
		s = string([]rune(s)[:readChars])
	}
	return s
}

// forgetOld drops the vectors of documents that are not grouped any more.
func forgetOld(ctx context.Context, st *store.Store, all map[string]bool) error {
	have, err := st.Distinct(ctx, vectors, nil, "id")
	if err != nil {
		return err
	}
	var old []string
	for id := range have {
		if s, ok := id.(string); ok && !all[s] {
			old = append(old, s)
		}
	}
	for some := range slices.Chunk(old, pageSize) {
		if _, err := st.Delete(ctx, vectors, expr.In("id", some...)); err != nil {
			return err
		}
	}
	return nil
}

//nolint:gosec // it is cut to fit
