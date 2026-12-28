// The tables of the extraction schema, as the store reads and versions them: the runs of discovery and population,
// what population read that the ontology has no class or property for, and what is remembered of each document.

package extraction

import (
	"context"
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the extraction schema's SQL migrations. The store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Runs holds the discovery and population runs.
var Runs = &store.Table{Name: "runs", ValidOf: runValid, Columns: store.Cols(
	"id", store.Text, "kind", store.Text, "status", store.Text, "params", store.JSON, "stats", store.JSON,
	"error", store.Text, "started_at", store.Stamp, "finished_at", store.Stamp)}

// Unmapped holds the type words and predicates population could not map to the ontology.
var Unmapped = &store.Table{Name: "unmapped", Unversioned: true, Columns: store.Cols(
	"id", store.Text, "doc_id", store.Text, "kind", store.Text, "label", store.Text, "context", store.Text)}

// docReads holds what is remembered of each document: the stamp of the text that was seen and of the text population
// read, how far the reading got, and what a deletion settled.
var docReads = &store.Table{Name: "doc_reads", Index: []string{"state"}, Columns: store.Cols(
	"id", store.Text, "source_ref", store.Text, "stamp", store.Text, "extracted", store.Text, "state", store.Text,
	"stage", store.Text, "note", store.Text, "error", store.Text, "stats", store.JSON, "updated_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{Runs, Unmapped, docReads}

// runValid makes a run valid for as long as it ran.
func runValid(_ context.Context, _ *store.Store, r store.Row, tx string) (string, string) {
	from := store.Str(r, "started_at")
	if from == "" {
		from = tx
	}
	return from, store.Str(r, "finished_at")
}
