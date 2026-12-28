// The tables of the clusters schema, as the store reads them. None of them keeps versions: a pinned cluster is an
// entity of the graph, and the graph keeps its history.

package clusters

import (
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "clusters"

// Migrations returns the schema's SQL migrations. The store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// vectors are what an embedding model made of documents, under the document ids. The vector is text, base64 of its
// 32-bit values.
var vectors = &store.Table{Name: "vectors", Unversioned: true, Columns: store.Cols("id", store.Text,
	"model", store.Text, "stamp", store.Text, "vector", store.Text, "created_at", store.Stamp)}

// pins are the clusters that people keep.
var pins = &store.Table{Name: "pins", IDPrefix: "clu", Unversioned: true, Columns: store.Cols("id", store.Text,
	"kind", store.Text, "name", store.Text, "entity_id", store.Text, "link_class", store.Text, "central", store.Text,
	"reach", store.Real, "found_by", store.Text, "author_kind", store.Text, "author", store.Text,
	"created_at", store.Stamp)}

// members are the documents of the pins.
var members = &store.Table{Name: "members", Unversioned: true, Index: []string{"pin_id", "doc_id"},
	Columns: store.Cols("id", store.Text, "pin_id", store.Text, "doc_id", store.Text, "first", store.Boolean,
		"created_at", store.Stamp)}

// readings say which model is reading documents now, or why it does not go on.
var readings = &store.Table{Name: "readings", Unversioned: true, Columns: store.Cols("id", store.Text,
	"note", store.Text, "at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{vectors, pins, members, readings}
