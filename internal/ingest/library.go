// The document layer as others read it: ingest's tables behind the public port (ports/documents). The facts and
// entities read out of documents live above this port, and nothing outside this package names a table of it.

package ingest

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// StoreName is what evidence calls the store core ships.
const StoreName = "argus"

// superseded is the status of a document with a newer revision.
const superseded = "superseded"

// Library is ingest as a document store.
type Library struct {
	g *Ingest
}

var (
	_ documents.Store   = Library{}
	_ documents.Indexed = Library{}
)

// Library returns the domain as a document store, for every scope.
func (g *Ingest) Library() Library {
	return Library{g: g}
}

// Name is argus.
func (Library) Name() string {
	return StoreName
}

// Capabilities say that revisions, offsets and history are kept, that there is a feed and that passages are ranked.
func (Library) Capabilities() documents.Capabilities {
	return documents.Capabilities{Revisions: true, Offsets: true, History: true, Search: true, Feed: true}
}

// at binds a read to its scope and its time, whatever the context looked at before.
func (l Library) at(ctx context.Context, s scope.Scope, at documents.At) (*Ingest, context.Context, error) {
	g, err := l.g.For(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	p, err := bitemporal.PointOf(at.Valid, at.Recorded)
	if err != nil {
		return nil, nil, fault.Invalid("%v", err)
	}
	return g, store.WithView(ctx, p), nil
}

// Get reads one document with its body and segments.
func (l Library) Get(ctx context.Context, s scope.Scope, id string, at documents.At) (*documents.Document, error) {
	g, ctx, err := l.at(ctx, s, at)
	if err != nil {
		return nil, err
	}
	r, err := g.st.Get(ctx, docTable, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fmt.Errorf("%w: %s", documents.ErrNotFound, id)
	}
	segs, err := g.segments(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	d := documentOf(r)
	d.Segments = segs[id]
	return &d, nil
}

// documentOf shapes a row.
func documentOf(r store.Row) documents.Document {
	meta := store.Map(r, "meta")
	if meta == nil {
		meta = map[string]any{}
	}
	rev := int(store.Int(r, "revision"))
	return documents.Document{ID: store.Str(r, "id"), SourceRef: store.Str(r, "source_ref"),
		SourceType: store.Str(r, "source_type"), Title: store.Str(r, "title"), Revision: rev,
		Superseded: store.Str(r, "status") == superseded, Date: store.Str(meta, "date"),
		CreatedAt: store.Str(r, "created_at"), Stamp: "r" + strconv.Itoa(rev), Meta: meta, Body: store.Str(r, "body"),
		Period: periodOf(r, meta)}
}

// segments reads the segments of documents, in order.
func (g *Ingest) segments(ctx context.Context, ids []string) (map[string][]documents.Segment, error) {
	q := store.Query{Order: []expr.Order{expr.Asc("doc_id"), expr.Asc("idx")}}
	if ids != nil {
		q.Where = expr.In("doc_id", ids...)
	}
	rows, err := g.st.Rows(ctx, segmentTable, q)
	if err != nil {
		return nil, err
	}
	out := map[string][]documents.Segment{}
	for _, r := range rows {
		meta := store.Map(r, "meta")
		if meta == nil {
			meta = map[string]any{}
		}
		id := store.Str(r, "doc_id")
		out[id] = append(out[id], documents.Segment{ID: store.Str(r, "id"), Idx: int(store.Int(r, "idx")),
			Start: int(store.Int(r, "start")), End: int(store.Int(r, "end")), Kind: store.Str(r, "kind"),
			Speaker: store.Str(r, "speaker"), Role: store.Str(r, "role"), Heading: store.Str(r, "heading"),
			TStart: store.Str(r, "t_start"), Meta: meta})
	}
	return out, nil
}

// where is the part of a query the database answers.
func where(q documents.Query) expr.Expr {
	var all []expr.Expr
	if q.IDs != nil {
		all = append(all, expr.In("id", q.IDs...))
	}
	if q.SourceRef != "" {
		all = append(all, expr.Eq("source_ref", q.SourceRef))
	}
	if q.SourceType != "" {
		all = append(all, expr.Eq("source_type", q.SourceType))
	}
	if q.Current {
		all = append(all, expr.Ne("status", superseded))
	}
	if len(all) == 0 {
		return nil
	}
	return expr.And(all...)
}

// pageOf is the database's part of a query, and whether the database cuts the page.
func pageOf(q documents.Query, text string) (store.Query, bool) {
	sq := store.Query{Where: where(q), Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}}
	paged := text == "" && q.Offset == 0 && q.Limit > 0 && q.Order != documents.LatestDate
	if paged {
		sq.Limit = q.Limit
	}
	if paged && q.Order == documents.Newest {
		sq.Order = []expr.Order{expr.Desc("created_at"), expr.Desc("id")}
	}
	if !q.Body && text == "" {
		sq.Cols = []string{"id", "source_type", "source_ref", "title", "revision", "meta", "status", "created_at",
			"ended_at", "voided"}
	}
	return sq, paged
}

// List reads documents without their segments. The database cuts the page unless the text or the order needs every
// row.
func (l Library) List(ctx context.Context, s scope.Scope, q documents.Query) ([]documents.Document, error) {
	if q.IDs != nil && len(q.IDs) == 0 {
		return []documents.Document{}, nil
	}
	g, ctx, err := l.at(ctx, s, q.At)
	if err != nil {
		return nil, err
	}
	text := strings.ToLower(strings.TrimFunc(q.Text, isSpace))
	sq, paged := pageOf(q, text)
	rows, err := g.st.Rows(ctx, docTable, sq)
	if err != nil {
		return nil, err
	}
	out := make([]documents.Document, 0, len(rows))
	for _, r := range rows {
		d := documentOf(r)
		if text != "" && !strings.Contains(strings.ToLower(d.Body), text) &&
			!strings.Contains(strings.ToLower(d.Title), text) {
			continue
		}
		if !q.Body {
			d.Body = ""
		}
		out = append(out, d)
	}
	if paged {
		return out, nil
	}
	documents.Sort(out, q.Order)
	return documents.Cut(out, q.Offset, q.Limit), nil
}

// Count says how many documents a query selects.
func (l Library) Count(ctx context.Context, s scope.Scope, q documents.Query) (int, error) {
	q.Offset, q.Limit = 0, 0
	if q.Text != "" || (q.IDs != nil && len(q.IDs) == 0) {
		docs, err := l.List(ctx, s, q)
		return len(docs), err
	}
	g, ctx, err := l.at(ctx, s, q.At)
	if err != nil {
		return 0, err
	}
	return g.st.Count(ctx, docTable, where(q))
}

// Passages reads the chunks of documents.
func (l Library) Passages(ctx context.Context, s scope.Scope, q documents.PassageQuery) ([]documents.Passage, error) {
	if q.DocIDs != nil && len(q.DocIDs) == 0 {
		return []documents.Passage{}, nil
	}
	g, ctx, err := l.at(ctx, s, q.At)
	if err != nil {
		return nil, err
	}
	sq := store.Query{Order: []expr.Order{expr.Asc("doc_id"), expr.Asc("idx")}}
	if q.DocIDs != nil {
		sq.Where = expr.In("doc_id", q.DocIDs...)
	}
	rows, err := g.st.Rows(ctx, chunkTable, sq)
	if err != nil {
		return nil, err
	}
	var segs map[string][]documents.Segment
	if q.Segments {
		if segs, err = g.segments(ctx, q.DocIDs); err != nil {
			return nil, err
		}
	}
	out := make([]documents.Passage, 0, len(rows))
	for _, r := range rows {
		p := documents.Passage{ID: store.Str(r, "id"), DocID: store.Str(r, "doc_id"), Idx: int(store.Int(r, "idx")),
			Start: int(store.Int(r, "start")), End: int(store.Int(r, "end")), Text: store.Str(r, "text")}
		if q.Segments {
			p.Segments = documents.Overlapping(segs[p.DocID], p.Start, p.End)
		}
		out = append(out, p)
	}
	return out, nil
}

// Changes reads the feed after a cursor. No change with a lower number can appear after what it returns.
func (l Library) Changes(ctx context.Context, s scope.Scope, after string, limit int) ([]documents.Change, error) {
	seq := int64(0)
	if after != "" {
		var err error
		if seq, err = strconv.ParseInt(after, 10, 64); err != nil {
			return nil, fault.Invalid("not a cursor: %s", after)
		}
	}
	g, ctx, err := l.at(ctx, s, documents.At{})
	if err != nil {
		return nil, err
	}
	rows, err := g.allEvents(ctx, seq, limit)
	if err != nil {
		return nil, err
	}
	out := make([]documents.Change, len(rows))
	for i, r := range rows {
		out[i] = documents.Change{Cursor: strconv.FormatInt(store.Int(r, "seq"), 10), Kind: store.Str(r, "kind"),
			DocID: store.Str(r, "doc_id"), SourceRef: store.Str(r, "source_ref"), Previous: store.Str(r, "previous"),
			Purged: store.Bool(r, "purged"), By: store.Str(r, "author"), ByKind: store.Str(r, "author_kind")}
	}
	return out, nil
}

// settledEvents reads rows of the feed after a number once the writes under way have ended, so that no row with a lower
// number appears after them. It waits for writers only when there is something to read. When log runs out of patience
// there are none, and a later call from the same number has them.
func (g *Ingest) settledEvents(ctx context.Context, log *store.Patience, after int64, limit int) ([]store.Row, error) {
	rows, err := g.events(ctx, after, 1)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	ok, err := log.Settled(ctx, g.st, func(ctx context.Context) error {
		rows, err = g.events(ctx, after, limit)
		return err
	})
	if err != nil || !ok {
		return nil, err
	}
	return rows, nil
}

// allEvents is settledEvents for a reader that takes an empty answer for the end of the feed: it goes on until it gets
// through, and lets writers in between its waits.
func (g *Ingest) allEvents(ctx context.Context, after int64, limit int) ([]store.Row, error) {
	rows, err := g.events(ctx, after, 1)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	err = new(store.Patience).Wait(ctx, g.st, func(ctx context.Context) error {
		rows, err = g.events(ctx, after, limit)
		return err
	})
	return rows, err
}

// events reads rows of the feed after a number.
func (g *Ingest) events(ctx context.Context, after int64, limit int) ([]store.Row, error) {
	return g.st.Rows(ctx, eventTable, store.Query{Where: expr.Gt("seq", after), Order: []expr.Order{expr.Asc("seq")},
		Limit: limit})
}

// Version is the number of documents and of the last change.
func (l Library) Version(ctx context.Context, s scope.Scope) (string, error) {
	g, ctx, err := l.at(ctx, s, documents.At{})
	if err != nil {
		return "", err
	}
	n, err := g.st.Count(ctx, docTable, nil)
	if err != nil {
		return "", err
	}
	last, err := g.st.Aggregate(ctx, eventTable, nil, store.Agg{Fn: "max", Col: "seq"})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%v", n, last[0]), nil
}

// Search ranks passages or documents.
func (l Library) Search(ctx context.Context, s scope.Scope, q documents.SearchQuery) ([]documents.Hit, error) {
	return l.g.find.Search(ctx, s, q)
}

// Refresh brings the search index up to date.
func (l Library) Refresh(ctx context.Context, s scope.Scope) (int, error) {
	return l.g.find.Refresh(ctx, s)
}

// Counts says how many documents and passages the search index holds.
func (l Library) Counts(ctx context.Context, s scope.Scope) (map[string]int, error) {
	return l.g.find.Counts(ctx, s)
}

// Reindex builds the search index again.
func (l Library) Reindex(ctx context.Context, s scope.Scope) (map[string]int, error) {
	return l.g.find.Reindex(ctx, s)
}
