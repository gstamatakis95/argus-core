// The tables of the ingest schema, as the store reads, versions and snapshots them. Names and columns are the
// Python store's. A document is valid from the day its source was said or written; what is cut from it (segments,
// chunks, the PII map) from the same day; an upload for as long as it ran.

package ingest

import (
	"context"
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the ingest schema's SQL migrations; the store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// docTable holds one row per revision of a source, with its canonical text body.
var docTable = &store.Table{Name: "documents", Hashed: []string{"body"}, ValidOf: docOwnValid,
	Defaults: store.Row{"revision": 1, "status": "chunked"},
	Unique:   [][]string{{"source_ref", "revision"}}, Columns: store.Cols(
		"id", store.Text, "source_type", store.Text, "source_ref", store.Text, "title", store.Text,
		"revision", store.Integer, "body", store.Text, "meta", store.JSON, "status", store.Text, "created_at",
		store.Stamp)}

// segmentTable are the speaker turns, page sections and tables of a document, as offsets into its body.
var segmentTable = &store.Table{Name: "segments", ValidOf: docValid, Index: []string{"doc_id"}, Columns: store.Cols(
	"id", store.Text, "doc_id", store.Text, "idx", store.Integer, "start", store.Integer, "end", store.Integer,
	"kind", store.Text, "speaker", store.Text, "role", store.Text, "heading", store.Text, "t_start", store.Text,
	"meta", store.JSON)}

// chunkTable are the spans of a document that extraction reads one at a time.
var chunkTable = &store.Table{Name: "chunks", Hashed: []string{"text"}, ValidOf: docValid,
	Index: []string{"doc_id"}, Columns: store.Cols(
		"id", store.Text, "doc_id", store.Text, "idx", store.Integer, "start", store.Integer, "end", store.Integer,
		"text", store.Text)}

// piiTable maps each redaction token of a document to the value it replaced. The value never reaches the version
// log.
var piiTable = &store.Table{Name: "pii_map", Dropped: []string{"original"}, ValidOf: docValid, Columns: store.Cols(
	"id", store.Text, "doc_id", store.Text, "token", store.Text, "original", store.Text, "kind", store.Text)}

// runTable holds the uploads (kind upload): what was dropped, by whom, and how far its reading got.
var runTable = &store.Table{Name: "runs", ValidOf: runValid, Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "status", store.Text, "params", store.JSON, "stats", store.JSON,
	"error", store.Text, "started_at", store.Stamp, "finished_at", store.Stamp)}

// eventTable is the change feed: a document was put or deleted, by whom, and which revision it replaces.
var eventTable = &store.Table{Name: "doc_events", Key: "seq", Serial: true, Unversioned: true, Columns: store.Cols(
	"seq", store.Integer, "kind", store.Text, "doc_id", store.Text, "created_at", store.Stamp, "source_ref", store.Text,
	"previous", store.Text, "purged", store.Boolean, "author", store.Text, "author_kind", store.Text)}

// Tables lists every table of the schema.
var Tables = []*store.Table{docTable, segmentTable, chunkTable, piiTable, runTable, eventTable}

// docOwnValid dates a document by its meta date, else when it was stored.
func docOwnValid(_ context.Context, _ *store.Store, r store.Row, tx string) (string, string) {
	if d := store.Str(store.Map(r, "meta"), "date"); d != "" {
		return d, ""
	}
	if c := store.Str(r, "created_at"); c != "" {
		return c, ""
	}
	return tx, ""
}

// docValid dates a row cut from a document by that document's date.
func docValid(ctx context.Context, s *store.Store, r store.Row, tx string) (string, string) {
	did := store.Str(r, "doc_id")
	if did == "" {
		return tx, ""
	}
	d, err := s.Get(ctx, docTable, did)
	if err != nil || d == nil {
		return tx, ""
	}
	if v := store.Str(store.Map(d, "meta"), "date"); v != "" {
		return v, ""
	}
	if c := store.Str(d, "created_at"); c != "" {
		return c, ""
	}
	return tx, ""
}

// runValid makes an upload valid for as long as it ran.
func runValid(_ context.Context, _ *store.Store, r store.Row, tx string) (string, string) {
	from := store.Str(r, "started_at")
	if from == "" {
		from = tx
	}
	return from, store.Str(r, "finished_at")
}
