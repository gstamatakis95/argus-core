// Package pipeline is the port of evals/harness.py, evals/reviewer_sim.py and evals/run.py: the heuristic (or any)
// backend runs discovery and population on a gold set through the real domains, and the five tiers, the release
// gates, the ablations and the regression test are scored the way the Python reference scores them.
package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// idSeed seeds the ids of every world. Ties and samples are settled by id, so the same code gives the same scores.
const idSeed = 20261222

// Env is the Postgres schemas the evaluation writes to: scratch schemas of its own, dropped on Close. Each run
// of the pipeline gets a fresh namespace in them, which is the Python harness's fresh in-memory store.
type Env struct {
	reg, ing, kn, rv *db.DB
	owned            bool
}

// scratchName is a schema name nobody else uses.
func scratchName(domain string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("eval_%s_%s", hex.EncodeToString(b), domain)
}

// OpenEnv makes scratch schemas on the server and applies every domain's migrations.
func OpenEnv(ctx context.Context, url string) (*Env, error) {
	e := &Env{owned: true}
	var err error
	for _, x := range []struct {
		d   **db.DB
		dom string
		fs  fs.FS
	}{{&e.reg, "registry", registry.Migrations()}, {&e.ing, "ingest", ingest.Migrations()},
		{&e.kn, "knowledge", knowledge.Migrations()}, {&e.rv, "review", review.Migrations()}} {
		if *x.d, err = db.Open(ctx, url, scratchName(x.dom)); err != nil {
			e.Close()
			return nil, err
		}
		if err = (*x.d).Migrate(ctx, store.Migrations(), x.fs); err != nil {
			e.Close()
			return nil, err
		}
	}
	return e, nil
}

// Close drops the scratch schemas.
func (e *Env) Close() {
	for _, d := range []*db.DB{e.reg, e.ing, e.kn, e.rv} {
		if d == nil {
			continue
		}
		if e.owned {
			_, _ = d.Pool.Exec(context.Background(), "DROP SCHEMA "+pgx.Identifier{d.Schema}.Sanitize()+" CASCADE")
		}
		d.Close()
	}
}

// World is one run's domains, in a namespace of its own.
type World struct {
	Ctx  context.Context
	Reg  *registry.Store
	Ing  *ingest.Ingest
	K    *knowledge.Knowledge
	Rv   *review.Review
	Docs extraction.Docs
}

// NewWorld opens every domain in a fresh namespace, with the knowledge passes off.
func (e *Env) NewWorld(ctx context.Context) (*World, error) {
	return e.newWorld(ctx, knowledge.Modes{Resolution: "off", Contradiction: "off", Summaries: "off"})
}

// NewServiceWorld opens every domain as the service runs them: the knowledge passes in their default modes
// (resolution auto, contradiction rules, summaries template) and source deletion cascading into knowledge.
func (e *Env) NewServiceWorld(ctx context.Context) (*World, error) {
	return e.newWorld(ctx, knowledge.Modes{Resolution: "auto", Contradiction: "rules", Summaries: "template"})
}

// newWorld opens every domain in a fresh namespace with the given knowledge modes.
func (e *Env) newWorld(ctx context.Context, modes knowledge.Modes) (*World, error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	sp, err := scope.New("eval", "w"+hex.EncodeToString(b))
	if err != nil {
		return nil, err
	}
	ctx = textutil.WithIDs(scope.With(ctx, sp), idSeed)
	rs, err := store.Open(ctx, e.reg, sp, registry.Tables()...)
	if err != nil {
		return nil, err
	}
	w := &World{Ctx: ctx, Reg: registry.NewStore(rs)}
	if w.Ing, err = ingest.Open(ctx, e.ing, sp, ingest.Options{Derived: derived{w}}); err != nil {
		return nil, err
	}
	if w.Rv, err = review.Open(ctx, e.rv, sp, review.Options{}); err != nil {
		return nil, err
	}
	w.K, err = knowledge.Open(ctx, e.kn, sp, knowledge.Options{Registry: extraction.OntologySource{Reg: w.Reg},
		Review: w.Rv, Docs: extraction.KnowledgeDocs{G: w.Ing}, Modes: &modes})
	if err != nil {
		return nil, err
	}
	w.Rv.SetPorts(review.KnowledgeGraph{K: w.K}, review.RegistrySchema{St: rs})
	w.Docs = extraction.IngestDocs{G: w.Ing}
	return w, nil
}

// derived is the knowledge domain as ingest needs it, for source deletion.
type derived struct{ w *World }

// SourcesRemoved settles what was derived from deleted documents.
func (d derived) SourcesRemoved(ctx context.Context, docIDs []string, ref, kind, author string, purge bool) (
	*ingest.Removal, error) {
	r, err := d.w.K.SourcesRemoved(ctx, docIDs, ref, kind, author, purge)
	if err != nil {
		return nil, err
	}
	out := ingest.Removal(*r)
	return &out, nil
}

// Revised is not used by the evaluations, which never revise a source.
func (derived) Revised(context.Context, string, string, string, int) error {
	return nil
}

// Counts is not used by the evaluations.
func (derived) Counts(context.Context, string) (int, int, error) {
	return 0, 0, nil
}

// SeedGold seeds the gold ontology, as the gold-schema setting does.
func (w *World) SeedGold(g *Gold) error {
	return seedGoldOntology(w, g)
}

// Read ingests one transcript and runs population and the knowledge passes on it, as the service does.
func (w *World) Read(be extraction.Backend, content, ref string) (string, error) {
	id, err := w.Ing.Content(w.Ctx, content, "transcript_json", ref, "", nil)
	if err != nil {
		return "", err
	}
	if _, err := w.Populate(be, extraction.DefaultPopParams(), []string{id}); err != nil {
		return "", err
	}
	_, err = w.K.AfterPopulation(w.Ctx, nil)
	return id, err
}

// Ontology is the latest ontology.
func (w *World) Ontology() (*registry.Ontology, error) {
	return w.Reg.Ontology(w.Ctx, "")
}

// rows reads a knowledge table.
func (w *World) rows(t *store.Table, where expr.Expr) ([]store.Row, error) {
	return w.K.Store().Rows(w.Ctx, t, store.Query{Where: where})
}

// ActiveEntities lists the active entities, oldest first (store.active_entities).
func (w *World) ActiveEntities() ([]store.Row, error) {
	return w.K.Store().Rows(w.Ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
}

// Assertions lists every fact.
func (w *World) Assertions() ([]store.Row, error) {
	return w.K.Store().Rows(w.Ctx, knowledge.Assertions, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
}

// Discover runs discovery over documents with parameters.
func (w *World) Discover(be extraction.Backend, p extraction.Params, ids []string) (*extraction.Result, error) {
	return extraction.NewDiscovery(w.Docs, w.Reg, w.Rv, be, p).Run(w.Ctx, ids, "", "")
}

// Populate runs population over documents.
func (w *World) Populate(be extraction.Backend, p extraction.PopParams, ids []string) (map[string]any, error) {
	return extraction.NewPopulation(w.Docs, w.Reg, w.K, be, p).Run(w.Ctx, ids, "")
}

// KnowledgeDB is the scratch knowledge schema, for evaluations that drive that domain alone.
func (e *Env) KnowledgeDB() *db.DB {
	return e.kn
}

// AcceptAll accepts every proposal of a discovery run, as a reviewer who reads none of them would.
func (w *World) AcceptAll(res *extraction.Result, reviewer string) error {
	return accept(w, res, reviewer)
}
