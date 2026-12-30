// Package searchtest loads the dated world (80 calls, each learned the day after it took place) into a fresh knowledge
// schema, rows and version log alike, so the search and ask tests run on exactly the data the answers in
// testdata/expected.json were computed from.
package searchtest

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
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
	Library docs.Reader
	World   *World
}

// dir is the testdata folder.
func dir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "testdata")
}

// ReadJSON reads a testdata file.
func ReadJSON(t testing.TB, name string, into any) {
	t.Helper()
	b, err := fs.ReadFile(os.DirFS(dir()), name)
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
	d := dbtest.Schema(t, knowledge.Migrations()...)
	ctx := context.Background()
	err := d.InTx(ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
		for _, t := range []struct {
			table *store.Table
			rows  []map[string]any
		}{{knowledge.Entities, w.Entities}, {knowledge.Assertions, w.Assertions}, {knowledge.Evidence, w.Evidence},
			{knowledge.Mentions, w.Mentions}, {knowledge.EntitySummaries, w.EntitySummaries},
			{store.Versions, w.Versions}} {
			rows := make([]map[string]any, len(t.rows))
			for i, r := range t.rows {
				rows[i] = clean(r)
			}
			spec := t.table.Spec()
			if _, err := tx.Insert(ctx, spec, spec.Names(), rows); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sch := schemaOf(&w)
	named := knowledge.NewMemDocs()
	var ds []documents.Document
	var ps []documents.Passage
	for _, r := range w.Documents {
		doc := documentOf(r)
		ds = append(ds, doc)
		named.Put(knowledge.Document{ID: doc.ID, Title: doc.Title, SourceRef: doc.SourceRef, Date: doc.Date,
			CreatedAt: doc.CreatedAt})
	}
	for _, r := range w.Chunks {
		ps = append(ps, documents.Passage{ID: basic.String(r["id"]), DocID: basic.String(r["doc_id"]), Idx: n(r["idx"]),
			Start: n(r["start"]),
			End:   n(r["end"]), Text: basic.String(r["text"])})
	}
	lib := documents.NewMemory()
	lib.Load(scope.Default, ds, ps)
	k, err := knowledge.Open(ctx, d, scope.Default, knowledge.Options{Registry: memOntology(sch), Docs: named,
		Modes: &knowledge.Modes{Resolution: "auto", Contradiction: "rules", Summaries: "template"}})
	if err != nil {
		t.Fatal(err)
	}
	return &Env{Ctx: ctx, K: k, Schema: sch, World: &w,
		Library: docs.Reader{Store: docs.Over(lib, docs.FinderOptions{})}}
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

// schemaOf builds the ontology of the world.
func schemaOf(w *World) *search.Schema {
	var cs []knowledge.Class
	for _, c := range w.Classes {
		cs = append(cs, knowledge.Class{ID: basic.String(c["id"]), Label: basic.String(c["label"]),
			Definition: basic.String(c["definition"]),
			Aliases:    strs(c["aliases"]), Parent: basic.String(c["parent"]), Status: basic.String(c["status"]),
			Origin: basic.String(c["origin"]),
			Locked: c["locked"] == true})
	}
	var ps []knowledge.Property
	for _, p := range w.Properties {
		ps = append(ps, knowledge.Property{ID: basic.String(p["id"]), Label: basic.String(p["label"]),
			Definition: basic.String(p["definition"]),
			Aliases:    strs(p["aliases"]), Kind: basic.String(p["kind"]), Domain: basic.String(p["domain"]),
			Range:       basic.String(p["range"]),
			Cardinality: basic.String(p["cardinality"]), Status: basic.String(p["status"]),
			Origin: basic.String(p["origin"]),
			Locked: p["locked"] == true})
	}
	return search.NewSchema(w.Version, cs, ps)
}

// memOntology is the same ontology as the knowledge domain's port reads it.
func memOntology(sch *search.Schema) *knowledge.MemOntology {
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

// documentOf reads a fixture document.
func documentOf(r map[string]any) documents.Document {
	meta, _ := r["meta"].(map[string]any)
	return documents.Document{ID: basic.String(r["id"]), Title: basic.String(r["title"]),
		SourceRef:  basic.String(r["source_ref"]),
		SourceType: basic.String(r["source_type"]), Body: basic.String(r["body"]), Date: basic.String(meta["date"]),
		Superseded: basic.String(r["status"]) == "superseded",
		Revision:   n(r["revision"]), CreatedAt: basic.String(r["created_at"])}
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
		out = append(out, basic.String(x))
	}
	return out
}
