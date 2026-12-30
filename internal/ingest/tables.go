// The tables of the ingest schema, as the store reads, versions and snapshots them. A document is valid from the day
// its source was said or written, or for the period the source states. What is cut from it (segments, chunks, the PII
// map) from the same day, an upload for as long as it ran.

package ingest

import (
	"cmp"
	"context"
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the ingest schema's SQL migrations. The store's own come first.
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
		store.Stamp, "ended_at", store.Moment, "voided", store.Boolean, "line", store.Text, "rank", store.Text)}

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

// cancelTable says which source cancels which other source: from when, and whether the other one never held. Its rows
// belong to the newest revision of the cancelling source and go with it.
var cancelTable = &store.Table{Name: "doc_cancels", IDPrefix: "can", Unversioned: true,
	Index: []string{"doc_id", "target_ref"}, Columns: store.Cols(
		"id", store.Text, "doc_id", store.Text, "source_ref", store.Text, "target_ref", store.Text, "at", store.Text,
		"void", store.Boolean)}

// tables lists every table of the schema.
var tables = []*store.Table{docTable, segmentTable, chunkTable, piiTable, runTable, eventTable, cancelTable}

// docOwnValid is when a document holds: from the start of its period, else the day it is about, else when it was
// stored, until its period ends. One that was cancelled before it began keeps its start and has no end, because an
// interval cannot be empty, and its row says that it never held.
func docOwnValid(_ context.Context, _ *store.Store, r store.Row, tx string) (string, string) {
	d := documentOf(r)
	from := cmp.Or(d.Start(), d.CreatedAt, tx)
	if to := d.Period.Until(); to > from {
		return from, to
	}
	return from, ""
}

// docValid dates a row cut from a document by the start of that document.
func docValid(ctx context.Context, s *store.Store, r store.Row, tx string) (string, string) {
	did := store.Str(r, "doc_id")
	if did == "" {
		return tx, ""
	}
	d, err := s.Get(ctx, docTable, did)
	if err != nil || d == nil {
		return tx, ""
	}
	from, _ := docOwnValid(ctx, s, d, tx)
	return from, ""
}

// runValid makes an upload valid for as long as it ran.
func runValid(_ context.Context, _ *store.Store, r store.Row, tx string) (string, string) {
	from := store.Str(r, "started_at")
	if from == "" {
		from = tx
	}
	return from, store.Str(r, "finished_at")
}
