// Package searchtest loads the dated world of the Python reference (evals.replay.read_dated: 80 calls, each learned
// the day after it took place) into a fresh knowledge schema, rows and version log alike, so the search and ask
// tests run on exactly the data the Python answers in testdata/expected.json were computed from. Regenerate both
// files with python3 internal/search/searchtest/testdata/gen_fixture.py.
package searchtest

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/search"
)

// World is the fixture as written by the generator.
type World struct {
	Today           string           `json:"today"`
	Entities        []map[string]any `json:"entities"`
	Assertions      []map[string]any `json:"assertions"`
	Evidence        []map[string]any `json:"evidence"`
	Mentions        []map[string]any `json:"mentions"`
	Versions        []map[string]any `json:"versions"`
	EntitySummaries []map[string]any `json:"entity_summaries"`
	Documents       []map[string]any `json:"documents"`
	Chunks          []map[string]any `json:"chunks"`
	Classes         []map[string]any `json:"classes"`
	Properties      []map[string]any `json:"properties"`
	Version         string           `json:"ontology_version"`
}

// Env is one test's world: the knowledge domain over it, the ontology and the sources.
type Env struct {
	Ctx     context.Context
	K       *knowledge.Knowledge
	Schema  *search.Schema
	Sources *search.MemSources
	World   *World
}

// Dir is the testdata folder.
func Dir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "testdata")
}

// ReadJSON reads a testdata file.
func ReadJSON(t testing.TB, name string, into any) {
	t.Helper()
	b, err := fs.ReadFile(os.DirFS(Dir()), name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, into); err != nil {
		t.Fatal(err)
	}
}

// Load builds the world in a fresh schema.
func Load(t testing.TB) *Env {
	t.Helper()
	var w World
	ReadJSON(t, "world.json", &w)
	d := dbtest.Schema(t, store.Migrations(), knowledge.Migrations())
	ctx := context.Background()
	err := d.InTx(ctx, scope.Default, func(ctx context.Context, tx pgx.Tx) error {
		for _, t := range []struct {
			name string
			rows []map[string]any
		}{{"entities", w.Entities}, {"assertions", w.Assertions}, {"evidence", w.Evidence},
			{"mentions", w.Mentions}, {"entity_summaries", w.EntitySummaries}, {"versions", w.Versions}} {
			if err := insert(ctx, tx, t.name, t.rows); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sch := SchemaOf(&w)
	docs := knowledge.NewMemDocs()
	src := search.NewMemSources()
	for _, r := range w.Documents {
		doc := DocumentOf(r)
		src.PutDocument(doc)
		docs.Put(knowledge.Document{ID: doc.ID, Title: doc.Title, SourceRef: doc.SourceRef, Date: doc.Date,
			CreatedAt: doc.CreatedAt})
	}
	for _, r := range w.Chunks {
		src.PutChunk(search.Chunk{ID: s(r["id"]), DocID: s(r["doc_id"]), Idx: n(r["idx"]), Start: n(r["start"]),
			End: n(r["end"]), Text: s(r["text"])})
	}
	k, err := knowledge.Open(ctx, d, scope.Default, knowledge.Options{Registry: MemOntology(sch), Docs: docs,
		Modes: &knowledge.Modes{Resolution: "auto", Contradiction: "rules", Summaries: "template"}})
	if err != nil {
		t.Fatal(err)
	}
	return &Env{Ctx: ctx, K: k, Schema: sch, Sources: src, World: &w}
}

// insert writes fixture rows into a table of the current scope.
func insert(ctx context.Context, tx pgx.Tx, table string, rows []map[string]any) error {
	for _, r := range rows {
		r = clean(r)
		r["tenant"], r["namespace"] = scope.Default.Tenant, scope.Default.Namespace
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		sql := "INSERT INTO " + pgx.Identifier{table}.Sanitize() + " SELECT * FROM jsonb_populate_record(NULL::" +
			pgx.Identifier{table}.Sanitize() + ", $1::jsonb)"
		if _, err := tx.Exec(ctx, sql, string(b)); err != nil {
			return err
		}
	}
	return nil
}

// clean drops the scope from a row and from a version's data.
func clean(r map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range r {
		if k == "tenant" || k == "namespace" {
			continue
		}
		out[k] = v
	}
	if d, ok := out["data"].(map[string]any); ok {
		out["data"] = clean(d)
	}
	return out
}

// SchemaOf builds the ontology of the world.
func SchemaOf(w *World) *search.Schema {
	var cs []search.Class
	for _, c := range w.Classes {
		cs = append(cs, search.Class{ID: s(c["id"]), Label: s(c["label"]), Definition: s(c["definition"]),
			Aliases: strs(c["aliases"]), Parent: s(c["parent"]), Status: s(c["status"]), Origin: s(c["origin"]),
			Locked: c["locked"] == true})
	}
	var ps []search.Property
	for _, p := range w.Properties {
		ps = append(ps, search.Property{ID: s(p["id"]), Label: s(p["label"]), Definition: s(p["definition"]),
			Aliases: strs(p["aliases"]), Kind: s(p["kind"]), Domain: s(p["domain"]), Range: s(p["range"]),
			Cardinality: s(p["cardinality"]), Status: s(p["status"]), Origin: s(p["origin"]),
			Locked: p["locked"] == true})
	}
	return search.NewSchema(w.Version, cs, ps)
}

// MemOntology is the same ontology as the knowledge domain's port reads it.
func MemOntology(sch *search.Schema) *knowledge.MemOntology {
	o := knowledge.NewMemOntology()
	for _, c := range sch.Classes() {
		o.AddClass(knowledge.Class{ID: c.ID, Label: c.Label, Parent: c.Parent, Status: c.Status})
	}
	for _, p := range sch.Properties() {
		o.AddProperty(knowledge.Property{ID: p.ID, Label: p.Label, Kind: p.Kind, Domain: p.Domain, Range: p.Range,
			Cardinality: p.Cardinality, Aliases: p.Aliases, Status: p.Status})
	}
	return o
}

// DocumentOf reads a fixture document.
func DocumentOf(r map[string]any) search.Document {
	meta, _ := r["meta"].(map[string]any)
	return search.Document{ID: s(r["id"]), Title: s(r["title"]), SourceRef: s(r["source_ref"]),
		SourceType: s(r["source_type"]), Body: s(r["body"]), Status: s(r["status"]), Date: s(meta["date"]),
		Revision: n(r["revision"]), CreatedAt: s(r["created_at"])}
}

// s reads a string.
func s(v any) string {
	x, _ := v.(string)
	return x
}

// n reads a number.
func n(v any) int {
	x, _ := v.(float64)
	return int(x)
}

// strs reads a list of strings.
func strs(v any) []string {
	xs, _ := v.([]any)
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		out = append(out, s(x))
	}
	return out
}
