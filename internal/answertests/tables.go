// The tables of the answertests schema, as the store reads and versions them. Datasets and questions keep their
// history. Runs and results are records of what happened, so they have none.

package answertests

import (
	"embed"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "answertests"

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables...)
}

// datasets are the named sets of questions. One with only_in belongs to that namespace alone.
var datasets = &store.Table{Name: "datasets", IDPrefix: "ads", Columns: store.Cols("id", store.Text, "name", store.Text,
	"description", store.Text, "author_kind", store.Text, "author", store.Text, "created_at", store.Stamp,
	"only_in", store.Text)}

// questions are the questions of the datasets. The body is the Question message.
var questions = &store.Table{Name: "questions", IDPrefix: "aqu", Index: []string{"dataset_id"}, Columns: store.Cols(
	"id", store.Text, "dataset_id", store.Text, "position", store.Integer, "about", store.Text, "body", store.JSON,
	"created_at", store.Stamp)}

// runs are the runs of the datasets. The body is the Run message without what is counted from the results.
var runs = &store.Table{Name: "runs", IDPrefix: "aru", Unversioned: true, Index: []string{"dataset_id"},
	Columns: store.Cols("id", store.Text, "dataset_id", store.Text, "target", store.Text, "state", store.Text,
		"body", store.JSON, "created_at", store.Stamp)}

// results hold one question of a run each. The body is the Result message.
var results = &store.Table{Name: "results", IDPrefix: "are", Unversioned: true, Index: []string{"run_id"},
	Unique: [][]string{{"run_id", "question_id"}}, Columns: store.Cols("id", store.Text, "run_id", store.Text,
		"question_id", store.Text, "position", store.Integer, "about", store.Text, "done", store.Boolean,
		"verdict", store.Text, "by_model", store.Boolean, "corrected", store.Boolean, "spend", store.Real,
		"body", store.JSON, "finished_at", store.Stamp)}

// quotes say which sources the answer of a result quotes, so that its words can be erased when a source is deleted.
var quotes = &store.Table{Name: "quotes", IDPrefix: "aqt", Unversioned: true, Index: []string{"doc_id", "run_id"},
	Columns: store.Cols("id", store.Text, "result_id", store.Text, "run_id", store.Text, "target", store.Text,
		"doc_id", store.Text)}

// removed are the deleted sources of the namespaces, so that an answer that was under way when its source was deleted
// does not keep its words.
var removed = &store.Table{Name: "removed_sources", IDPrefix: "ars", Unversioned: true, Index: []string{"doc_id"},
	Columns: store.Cols("id", store.Text, "target", store.Text, "doc_id", store.Text, "created_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{datasets, questions, runs, results, quotes, removed}
