// The tables of the records schema, as the store reads them. None of them keeps versions: the documents keep theirs,
// and the graph keeps the history of what the records say.

package records

import (
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "records"

// Migrations returns the schema's SQL migrations. The store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// rows are the records, under the ids of their documents.
var rows = &store.Table{Name: "records", Unversioned: true, Index: []string{"kind_id", "source_ref", "entity_id"},
	Columns: store.Cols("id", store.Text, "source_ref", store.Text, "title", store.Text, "date", store.Moment,
		"stamp", store.Text, "kind_id", store.Text, "fields", store.JSON, "size", store.Integer, "applied", store.Text,
		"entity_id", store.Text, "wrote", store.JSON, "older", store.Text, "changed", store.Text,
		"created_at", store.Stamp)}

// kinds are the kinds of records.
var kinds = &store.Table{Name: "kinds", IDPrefix: "knd", Unversioned: true, Columns: store.Cols("id", store.Text,
	"name", store.Text, "class_id", store.Text, "name_field", store.Text, "rules", store.JSON, "base", store.JSON,
	"active", store.Boolean, "version", store.Integer, "profile", store.JSON, "learned", store.Integer,
	"note", store.Text, "form", store.JSON,
	"author_kind", store.Text, "author", store.Text, "created_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{rows, kinds}
