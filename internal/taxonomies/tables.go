// The tables of the taxonomies schema, as the store reads them. The trees and what people decided keep versions, which
// undoing a change puts back. The rest is worked out from the documents.

package taxonomies

import (
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "taxonomies"

// Migrations returns the schema's SQL migrations. The store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// trees are the taxonomies.
var trees = &store.Table{Name: "taxonomies", IDPrefix: "tax", Columns: store.Cols("id", store.Text,
	"name", store.Text, "purpose", store.Text, "depth", store.Integer, "upkeep", store.Text,
	"in_graph", store.Boolean, "author_kind", store.Text, "author", store.Text, "created_at", store.Stamp)}

// subjects are the nodes of the trees.
var subjects = &store.Table{Name: "subjects", IDPrefix: "sbj", Index: []string{"taxonomy_id"},
	Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text, "parent_id", store.Text, "label", store.Text,
		"other_names", store.JSON, "definition", store.Text, "absorbed", store.JSON, "without", store.JSON,
		"by_person", store.Boolean, "author_kind", store.Text, "author", store.Text, "created_at", store.Stamp)}

// choices are what people decided about single documents.
var choices = &store.Table{Name: "choices", IDPrefix: "cho", Index: []string{"source_ref"},
	Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text, "subject_id", store.Text,
		"source_ref", store.Text, "keep_out", store.Boolean, "author_kind", store.Text, "author", store.Text,
		"created_at", store.Stamp, "doc_id", store.Text)}

// profiles are the words of the subjects.
var profiles = &store.Table{Name: "profiles", Unversioned: true, Index: []string{"taxonomy_id"},
	Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text, "words", store.JSON, "docs", store.Integer,
		"created_at", store.Stamp)}

// filings are the documents of the subjects.
var filings = &store.Table{Name: "filings", IDPrefix: "fil", Unversioned: true,
	Index: []string{"subject_id", "doc_id"}, Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text,
		"subject_id", store.Text, "doc_id", store.Text, "score", store.Real, "found_by", store.Text,
		"quote", store.Text, "from_at", store.Integer, "to_at", store.Integer, "day", store.Text, "step", store.Integer,
		"created_at", store.Stamp, "several", store.Boolean)}

// suggestions are changes that wait for a person, and those that were decided.
var suggestions = &store.Table{Name: "suggestions", IDPrefix: "sug", Unversioned: true,
	Columns: store.Cols("id", store.Text, "taxonomy_id", store.Text, "key", store.Text, "title", store.Text,
		"reason", store.Text, "steps", store.JSON, "status", store.Text, "by_model", store.Boolean,
		"decided_by", store.Text, "created_at", store.Stamp)}

// changes are what was done to the trees.
var changes = &store.Table{Name: "changes", IDPrefix: "txc", Unversioned: true, Columns: store.Cols("id", store.Text,
	"taxonomy_id", store.Text, "title", store.Text, "reason", store.Text, "things", store.JSON,
	"author_kind", store.Text, "author", store.Text, "undone_by", store.Text, "created_at", store.Stamp,
	"doc_id", store.Text)}

// lessons are what the algorithm that files has learned, for one that learns.
var lessons = &store.Table{Name: "lessons", Unversioned: true, Columns: store.Cols("id", store.Text,
	"taxonomy_id", store.Text, "filer", store.Text, "tree", store.Text, "docs", store.Integer, "sure", store.Integer,
	"learned", store.Text, "created_at", store.Stamp)}

// progress is how far the work on each taxonomy is.
var progress = &store.Table{Name: "progress", Unversioned: true, Columns: store.Cols("id", store.Text,
	"state", store.Text, "note", store.Text, "held_until", store.Stamp, "floor", store.Real, "common", store.JSON,
	"scope", store.Text, "feed", store.Text, "version", store.Text, "tree", store.JSON, "looked", store.Integer,
	"counted", store.Integer, "filer", store.Text, "step", store.Integer,
	"seen", store.JSON, "stats", store.JSON, "created_at", store.Stamp, "asked", store.Integer,
	"relearn", store.Boolean)}

// entities are the subjects that are in the graph.
var entities = &store.Table{Name: "entities", Unversioned: true, Columns: store.Cols("id", store.Text,
	"taxonomy_id", store.Text, "entity_id", store.Text, "label", store.Text, "parent_id", store.Text,
	"created_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{trees, subjects, choices, profiles, filings, suggestions, changes, progress, entities,
	lessons}

// ofTaxonomy are the tables whose rows go with a taxonomy.
var ofTaxonomy = []*store.Table{subjects, choices, profiles, filings, suggestions, changes, entities, lessons}
