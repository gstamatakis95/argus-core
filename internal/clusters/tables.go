// The tables of the clusters schema, as the store reads them. None of them keeps versions: a pinned cluster is an
// entity of the graph, and the graph keeps its history.

package clusters

import (
	"embed"
	"io/fs"
	"slices"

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
	"created_at", store.Stamp, "record_kind", store.Text, "also", store.Text, "epoch", store.Text,
	"step", store.Integer, "seen", store.Text)}

// members are the documents of the pins.
var members = &store.Table{Name: "members", Unversioned: true, Index: []string{"pin_id", "doc_id"},
	Columns: store.Cols("id", store.Text, "pin_id", store.Text, "doc_id", store.Text, "first", store.Boolean,
		"left_out", store.Boolean, "created_at", store.Stamp)}

// readings say which model is reading documents now, or why it does not go on.
var readings = &store.Table{Name: "readings", Unversioned: true, Columns: store.Cols("id", store.Text,
	"note", store.Text, "at", store.Stamp)}

// places are the wordings of the documents, under the document ids. An empty one is that of a document that is gone.
var places = &store.Table{Name: "places", Unversioned: true, Index: []string{"step", "wording"},
	Columns: store.Cols("id", store.Text, "stamp", store.Text, "wording", store.Text, "taken", store.Stamp,
		"dated", store.Text, "step", store.Integer)}

// wordings are the words of texts, under the hash of them.
var wordings = &store.Table{Name: "wordings", Unversioned: true, Columns: store.Cols("id", store.Text,
	"words", store.Text)}

// states has one row that says how far the documents were taken in.
var states = &store.Table{Name: "states", Unversioned: true, Columns: store.Cols("id", store.Text, "shape", store.Text,
	"epoch", store.Text, "cursor", store.Text, "version", store.Text, "step", store.Integer)}

// fits are the centres of topics, under what they were found by and how many were asked for.
var fits = &store.Table{Name: "fits", Unversioned: true, Columns: store.Cols("id", store.Text, "centres", store.Text,
	"points", store.Integer, "fit", store.Real, "created_at", store.Stamp)}

// names are what a language model says about topics, under the centre of each. docs are the documents it was shown.
var names = &store.Table{Name: "names", IDPrefix: "nam", Index: []string{"view"}, Unversioned: true,
	Columns: store.Cols("id", store.Text, "view", store.Text, "centre", store.Text, "name", store.Text,
		"summary", store.Text, "same_as", store.Text, "docs", store.Text, "created_at", store.Stamp)}

// labellings are the runs of a language model that labels the documents.
var labellings = &store.Table{Name: "labellings", IDPrefix: "lab", Unversioned: true, Columns: store.Cols(
	"id", store.Text, "criterion", store.Text, "many", store.Integer, "each", store.Boolean, "max_calls", store.Integer,
	"calls", store.Integer, "texts", store.Integer, "left_over", store.Integer, "step", store.Integer,
	"state", store.Text, "note", store.Text, "drafted", store.Boolean, "grown", store.Boolean, "seq", store.Integer,
	"author_kind", store.Text, "author", store.Text, "created_at", store.Stamp, "at", store.Stamp)}

// tags are the labels of a labelling.
var tags = &store.Table{Name: "labels", IDPrefix: "tag", Index: []string{"labelling"}, Unversioned: true,
	Columns: store.Cols("id", store.Text, "labelling", store.Text, "name", store.Text, "about", store.Text,
		"parent", store.Text, "made", store.Boolean, "created_at", store.Stamp)}

// tagged is the label of each text.
var tagged = &store.Table{Name: "labelled", Index: []string{"labelling", "seq"}, Unversioned: true,
	Columns: store.Cols("id", store.Text, "labelling", store.Text, "text", store.Text, "label", store.Text,
		"seq", store.Integer)}

// ClonedTables tells whether the rows of a table go into a copy of a namespace. What can be made again from the
// documents does not, because the copy has another change feed.
func ClonedTables(name string) bool {
	return !slices.Contains([]string{places.Name, wordings.Name, states.Name, fits.Name, names.Name}, name)
}

// Tables lists every table of the schema.
var Tables = []*store.Table{vectors, pins, members, readings, places, wordings, states, fits, names, labellings,
	tags, tagged}
