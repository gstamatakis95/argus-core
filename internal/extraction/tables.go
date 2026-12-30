// The tables of the extraction schema, as the store reads and versions them: the runs of discovery and population,
// what population read that the ontology has no class or property for, and what is remembered of each document.

package extraction

import (
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
	"stage", store.Text, "note", store.Text, "error", store.Text, "stats", store.JSON, "updated_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{Runs, Unmapped, docReads}
