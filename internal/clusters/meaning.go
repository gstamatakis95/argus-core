// Topics by meaning need a vector from an embedding model for each wording. A job has the model read one document of
// each, a slice at a time, so that a slow model on the same machine is fine too. Only one job reads for a scope at a
// time, and nothing is read twice.

package clusters

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	// ReadKind is the kind of the jobs that have a model read documents.
	ReadKind = "clusters.read"

	slice     = 960              // the documents of one job
	batch     = 96               // the documents of one call
	readChars = 6000             // of a document
	silent    = 2 * time.Minute  // a job that said nothing for this long is lost
	pause     = 10 * time.Minute // after a model did not answer
)

// know loads what the model has read from the store. A corpus that comes after another one has most of it already.
func (s *Service) know(ctx context.Context, st *store.Store, c *corpus, model string) error {
	if c.model != model {
		c.model, c.dims, c.read = model, 0, map[string]grouping.Vector{}
		clear(c.views)
		rows, err := st.Rows(ctx, vectors, store.Query{Where: expr.Eq("model", model)})
		if err != nil {
			return err
		}
		return c.learn(rows)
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
		if !ok || c.docs[i].Stamp != store.Str(r, "stamp") {
			continue
		}
		v, err := unpack(store.Str(r, "vector"))
		if err != nil {
			return err
		}
		if c.dims == 0 {
			c.dims = len(v)
		}
		if len(v) == c.dims {
			c.read[c.docs[i].ID] = grouping.Dense(v)
		}
	}
	return nil
}

// ready brings what the model read up to date for a view by meaning. While documents are missing, it has them read
// and tells how far that is.
func (s *Service) ready(ctx context.Context, st *store.Store, c *corpus, v view, model string) (*pb.Reading, error) {
	if v.by != pb.By_BY_MEANING {
		return nil, nil
	}
	if err := s.know(ctx, st, c, model); err != nil {
		return nil, err
	}
	left := len(c.unread())
	if left == 0 {
		return nil, nil
	}
	out := &pb.Reading{Done: count(len(c.base) - left), Total: count(len(c.base))}
	row, err := st.Get(ctx, readings, model)
	if err != nil {
		return nil, err
	}
	if note := store.Str(row, "note"); note != "" && time.Since(when(store.Str(row, "at"))) < pause {
		out.Note = note
		return out, nil
	}
	return out, s.fileReading(ctx, st)
}

// fileReading files a job that goes on reading, at most one every ten seconds.
func (s *Service) fileReading(ctx context.Context, st *store.Store) error {
	return s.file(ctx, st.Scope(), ReadKind, strconv.FormatInt(time.Now().Unix()/10, 10), time.Time{})
}

// claim takes the right to read for a job, false when another one is reading.
func claim(ctx context.Context, st *store.Store, model string) (bool, error) {
	mine := false
	err := st.Exclusive(ctx, "clusters.read", func(ctx context.Context) error {
		row, err := st.Get(ctx, readings, model)
		if err != nil {
			return err
		}
		if row != nil && store.Str(row, "note") == "" && time.Since(when(store.Str(row, "at"))) < silent {
			return nil
		}
		mine = true
		return say(ctx, st, model, "")
	})
	return mine, err
}

// say writes that a model is reading, or why it is not.
func say(ctx context.Context, st *store.Store, model, note string) error {
	if _, err := st.Delete(ctx, readings, expr.Eq("id", model)); err != nil {
		return err
	}
	_, err := st.Insert(ctx, readings, store.Row{"id": model, "note": note, "at": store.Now()})
	return err
}

// Read is the handler of clusters.read jobs. It reads a slice of the documents and files the next one.
func (s *Service) Read(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	ctx, st, err := s.in(ctx, j.Scope)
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
	if _, err := st.Delete(ctx, readings, expr.Eq("id", model)); err != nil {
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
	err := s.withCorpus(ctx, func(c *corpus) error {
		if err := s.know(ctx, st, c, e.Name()); err != nil {
			return err
		}
		ids = c.unread()
		more = len(ids) > slice
		ids = ids[:min(len(ids), slice)]
		for _, id := range ids {
			stamps[id] = c.docs[c.at[id]].Stamp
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
		texts[i] = wordsFor(body[id].Title, body[id].Body)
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
	return st.InTx(ctx, func(ctx context.Context) error {
		if _, err := st.Delete(ctx, vectors, expr.In("id", ids...)); err != nil {
			return err
		}
		if err := st.InsertMany(ctx, vectors, rows); err != nil {
			return err
		}
		return say(ctx, st, e.Name(), "")
	})
}

// wordsFor is what the model reads of a document: its title and its beginning.
func wordsFor(title, body string) string {
	s := title + "\n" + body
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

// pack writes a vector as text.
func pack(v []float32) string {
	b := make([]byte, 0, 4*len(v))
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(x))
	}
	return base64.StdEncoding.EncodeToString(b)
}

// unpack reads it back.
func unpack(s string) ([]float32, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b)%4 != 0 {
		return nil, errors.Join(errors.New("a vector of a document is not readable"), err)
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return out, nil
}

// count is a number of documents for a message. There are never more than fit.
func count(n int) int32 { return int32(min(n, math.MaxInt32)) } //nolint:gosec // it is cut to fit
