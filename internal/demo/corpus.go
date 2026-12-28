// The demos of a gold set: its documents read through ingest, discovery and population, and a first review history by
// two of the team, who answer as the known answers of the synthetic corpus say.

package demo

import (
	"context"
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// goldSet seeds a gold-set domain: the corpus, the team and a review history to learn from.
func (d seeder) goldSet(ctx context.Context) error {
	dg, err := d.corpus(ctx)
	if err != nil {
		return err
	}
	if err := d.team(ctx); err != nil {
		return err
	}
	n, err := d.learning(ctx, dg)
	if err != nil {
		return err
	}
	d.o.Log("%d facts reviewed by the demo team, so the Trust screen has a history", n)
	return nil
}

// corpus ingests the gold set's documents and runs discovery and population. It returns where each gold
// piece landed, for the known answers of the learning demo.
func (d seeder) corpus(ctx context.Context) (*located, error) {
	if d.o.Domain != "saas_support" && d.o.Domain != "insurance_claims" {
		return nil, fmt.Errorf("demo domain %q is unknown (saas_support, insurance_claims, knowledge, temporal)",
			d.o.Domain)
	}
	dg, err := d.ingestLocated(ctx, d.o.Domain)
	if err != nil {
		return nil, err
	}
	for _, kind := range []string{"discovery", "population"} {
		r, err := d.Extraction.Run(ctx, nil, kind, nil, &extraction.RunParams{Author: "demo"})
		if err != nil {
			return nil, err
		}
		d.o.Log("%s: %s %s", kind, store.Str(r, "status"), store.Str(r, "error"))
	}
	return dg, nil
}

// located is the gold set the demo read and where each of its pieces landed.
type located struct {
	g   *pipeline.Gold
	loc *pipeline.LocatedSet
}

// world is the domains bound to the context's scope, as the evaluation pipeline reads them.
func (d seeder) world(ctx context.Context) (*pipeline.World, error) {
	w := &pipeline.World{Ctx: ctx, Library: d.Docs}
	var err error
	if w.Reg, err = d.RegistryIn(ctx); err != nil {
		return nil, err
	}
	if w.Ing, err = d.IngestIn(ctx); err != nil {
		return nil, err
	}
	if w.K, err = d.KnowledgeIn(ctx); err != nil {
		return nil, err
	}
	if w.Rv, err = d.ReviewIn(ctx); err != nil {
		return nil, err
	}
	w.Docs = extraction.StoredDocs{R: d.Docs, Marks: extraction.NewMemMarks()}
	return w, nil
}

// ingestLocated makes the gold set of a domain, so that the demo needs no file, ingests its documents as the gold
// harness does and locates every tagged piece.
func (d seeder) ingestLocated(ctx context.Context, domain string) (*located, error) {
	s, err := gold.Generate(domain, gold.Seed)
	if err != nil {
		return nil, err
	}
	w, err := d.world(ctx)
	if err != nil {
		return nil, err
	}
	g := pipeline.NewGold(s)
	loc, err := pipeline.IngestGold(w, g, g.Docs())
	if err != nil {
		return nil, err
	}
	return &located{g: g, loc: loc}, nil
}

// oracle is what a reviewer who knows the gold answers would say about every fact: keep it or not.
func (d seeder) oracle(ctx context.Context, dg *located) (map[string]bool, error) {
	w, err := d.world(ctx)
	if err != nil {
		return nil, err
	}
	facts, err := pipeline.StateFacts(w, dg.g, dg.loc, pipeline.DefaultConfig())
	if err != nil {
		return nil, err
	}
	truth := map[[3]string]map[string]bool{}
	for _, v := range dg.loc.All() {
		for _, f := range v.Facts {
			k := [3]string{f.S, f.P, f.O}
			if truth[k] == nil {
				truth[k] = map[string]bool{}
			}
			truth[k][f.Status] = true
		}
	}
	rows, err := w.K.Store().Rows(ctx, knowledge.Assertions, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, a := range rows {
		id := store.Str(a, "id")
		p, ok := facts[id]
		out[id] = ok && truth[[3]string{p.S, p.P, p.O}][p.Status]
	}
	return out, nil
}

// learning lets two of the demo team work through the first fifteen facts of the queue, three at a time,
// then takes their verdicts in, so the Trust screen opens with a history.
func (d seeder) learning(ctx context.Context, dg *located) (int, error) {
	verdicts, err := d.oracle(ctx, dg)
	if err != nil {
		return 0, err
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return 0, err
	}
	people := []string{"Tomás Ortiz", "Priya Nair"}
	done := 0
	for done < 15 {
		q, err := r.WorkQueue(ctx, review.QueueQuery{Actor: people[0], Kind: "fact", Limit: 8})
		if err != nil {
			return done, err
		}
		var pg []string
		for _, it := range q.Items {
			if _, ok := verdicts[it.ID]; ok && it.Assignee == "" && len(pg) < 3 {
				pg = append(pg, it.ID)
			}
		}
		if len(pg) == 0 {
			break
		}
		for _, id := range pg {
			tag := "REJECTED"
			if verdicts[id] {
				tag = "ACCEPTED"
			}
			if _, err := r.Tag(ctx, "fact", id, tag, people[(done/3)%len(people)]); err != nil {
				return done, err
			}
			done++
		}
	}
	_, err = r.WorkQueue(ctx, review.QueueQuery{Actor: people[0], Kind: "fact", Limit: 1})
	return done, err
}
