// Package pipeline runs the evaluations: the heuristic (or any) backend runs discovery and population on a gold set
// through the real domains, and the five tiers, the release gates, the ablations and the regression test are scored on
// what comes out.
package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/ontoview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// idSeed seeds the ids of every world. Ties and samples are settled by id, so the same code gives the same scores.
const idSeed = 20261222

// Env is the Postgres schemas the evaluation writes to: scratch schemas of its own, dropped on Close. Each run of the
// pipeline gets a fresh namespace in them.
//
// Algorithms are the algorithms every world runs instead of the standard ones. Set it before the first world is made.
type Env struct {
	Algorithms algo.Choices

	reg, ing, kn, rv db.DB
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
		d   *db.DB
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

// Choose returns a context whose work runs the environment's algorithms. Every world does this for itself.
func (e *Env) Choose(ctx context.Context) (context.Context, error) {
	return kset.WithAlgorithms(ctx, e.Algorithms)
}

// Close drops the scratch schemas.
func (e *Env) Close() {
	for _, d := range []db.DB{e.reg, e.ing, e.kn, e.rv} {
		if d == nil {
			continue
		}
		if e.owned {
			_ = d.Drop(context.Background())
		}
		d.Close()
	}
}

// World is one run's domains, in a namespace of its own.
type World struct {
	Ctx     context.Context
	Reg     *registry.Store
	Ing     *ingest.Ingest
	K       *knowledge.Knowledge
	Rv      *review.Review
	Docs    extraction.Docs
	Library docs.Reader
	Solved  []extraction.Solved // examples for the reader, in place of those that people confirmed
}

// NewWorld opens every domain in a fresh namespace, with the knowledge passes off.
func (e *Env) NewWorld(ctx context.Context) (*World, error) {
	return e.newWorld(ctx, knowledge.Modes{Resolution: "off", Contradiction: "off", Summaries: "off"})
}

// NewServiceWorld opens every domain as the service runs them: the knowledge passes in their default modes
// (resolution auto, contradiction rules, summaries template).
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
	if ctx, err = e.Choose(textutil.WithIDs(scope.With(ctx, sp), idSeed)); err != nil {
		return nil, err
	}
	rs, err := store.Open(ctx, e.reg, sp, registry.Tables()...)
	if err != nil {
		return nil, err
	}
	w := &World{Ctx: ctx, Reg: registry.NewStore(rs)}
	if w.Ing, err = ingest.Open(ctx, e.ing, sp, ingest.Options{}); err != nil {
		return nil, err
	}
	w.Library = docs.Reader{Store: w.Ing.Library()}
	if w.Rv, err = review.Open(ctx, e.rv, sp, review.Options{}); err != nil {
		return nil, err
	}
	w.K, err = knowledge.Open(ctx, e.kn, sp, knowledge.Options{Registry: ontoview.Source{Reg: w.Reg},
		Review: w.Rv, Docs: w.Library, Modes: &modes})
	if err != nil {
		return nil, err
	}
	w.Rv.SetPorts(review.KnowledgeGraph{K: w.K}, review.RegistrySchema{St: rs})
	w.Docs = extraction.StoredDocs{R: w.Library, Marks: extraction.NewMemMarks()}
	return w, nil
}

// Remove deletes a source and settles what was read from it, as the service does.
func (w *World) Remove(docID, by string) (*knowledge.Removal, error) {
	del, err := w.Ing.DeleteDocument(w.Ctx, docID, by, "human", false)
	if err != nil {
		return nil, err
	}
	return w.K.SourcesRemoved(w.Ctx, del.Documents, del.SourceRef, "human", by, false)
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

// Discovery is the chosen discovery algorithm, which starts from parameters p.
func (w *World) Discovery(be extraction.Backend, p extraction.Params) (extraction.Discoverer, error) {
	return extraction.Discoveries.Build(extraction.DiscoveryInput{Docs: w.Docs, Registry: w.Reg, Review: w.Rv,
		Reader: be, AutoApply: p.AutoApply}, kset.Algorithm(w.Ctx, extraction.Discoveries.Name()), algo.ParamsOf(p))
}

// Discover runs the chosen discovery algorithm over documents.
func (w *World) Discover(be extraction.Backend, p extraction.Params, ids []string) (*extraction.Result, error) {
	d, err := w.Discovery(be, p)
	if err != nil {
		return nil, err
	}
	return d.Run(w.Ctx, ids, "", "")
}

// Populate runs the chosen population algorithm over documents. It starts from parameters p.
func (w *World) Populate(be extraction.Backend, p extraction.PopParams, ids []string) (map[string]any, error) {
	pop, err := extraction.Populations.Build(extraction.PopulationInput{Docs: w.Docs, Registry: w.Reg, Knowledge: w.K,
		Reader: be, HoldLowConfidence: p.HoldLowConfidence, Solved: w.Solved},
		kset.Algorithm(w.Ctx, extraction.Populations.Name()), algo.ParamsOf(p))
	if err != nil {
		return nil, err
	}
	return pop.Run(w.Ctx, ids, "")
}

// KnowledgeDB is the scratch knowledge schema, for evaluations that drive that domain alone.
func (e *Env) KnowledgeDB() db.DB {
	return e.kn
}

// AcceptAll accepts every proposal of a discovery run, as a reviewer who reads none of them would.
func (w *World) AcceptAll(res *extraction.Result, reviewer string) error {
	return accept(w, res, reviewer)
}
