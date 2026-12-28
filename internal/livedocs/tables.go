// The tables of the livedocs schema, as the store reads and versions them.

package livedocs

import (
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "livedocs"

// Migrations returns the schema's SQL migrations. The store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// documents are what people describe. The body is the Definition message.
var documents = &store.Table{Name: "documents", IDPrefix: "ldo", Columns: store.Cols("id", store.Text,
	"name", store.Text, "body", store.JSON, "author_kind", store.Text, "author", store.Text,
	"created_at", store.Stamp)}

// texts are what was written, one row per document under the document's id. The body is the Text message.
var texts = &store.Table{Name: "texts", Columns: store.Cols("id", store.Text, "body", store.JSON,
	"created_at", store.Stamp)}

// states say what is being done with a document and what its sections rest on, under the document's id.
var states = &store.Table{Name: "states", Unversioned: true, Columns: store.Cols("id", store.Text,
	"status", store.Text, "since", store.Stamp, "turn", store.Text, "again", store.Boolean, "stale", store.Boolean,
	"reasons", store.JSON, "sections", store.JSON, "note", store.Text, "checked_at", store.Stamp,
	"written_at", store.Stamp, "spend_usd", store.Real)}

// removed are the deleted sources, under their document ids.
var removed = &store.Table{Name: "removed_sources", Unversioned: true, Columns: store.Cols("id", store.Text,
	"created_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{documents, texts, states, removed}
