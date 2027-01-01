// Package retrieval asks whether search puts what answers a question at the top. The questions come from the facts of a
// gold set, in the words of the ontology: a thing and a relation, or a relation and what it leads to. An answer is a
// passage that states one of the facts asked for, or a fact read from it. The chosen reranker is scored next to no
// reranking at all.
package retrieval

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	gateway "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/providers"
)

// M is a JSON object.
type M = map[string]any

// shown is how many results count.
const shown = 10

// ranking are the scores of a list of results, averaged over the questions.
type ranking struct{ mrr, ndcg, first, recall float64 }

// result is one gold set: how many questions, and the scores with the chosen reranker and with none.
type result struct {
	asked         int
	chosen, plain ranking
}

// question is what is asked and the facts that answer it.
type question struct {
	text string
	is   func(s, p, o string) bool
}

// library is a gold set that was read into a graph, ready to be searched.
type library struct {
	ctx    context.Context
	search *search.Bound
	gold   *pipeline.Gold
	docs   *pipeline.LocatedSet
	facts  map[string]pipeline.PredFact
}

// fixedOntology is the ontology of a world as search reads it.
type fixedOntology struct{ w *pipeline.World }

// Schema reads the latest ontology.
func (f fixedOntology) Schema(context.Context) (*search.Schema, error) {
	o, err := f.w.Ontology()
	if err != nil {
		return nil, err
	}
	return core.SchemaOf(o), nil
}

// Run scores the search over both gold sets, with the algorithms of the environment and without a reranker.
func Run(ctx context.Context, pe *pipeline.Env, log func(string)) (M, error) {
	domains := []string{"saas_support", "insurance_claims"}
	results := make([]result, len(domains))
	runs := make([]func() error, len(domains))
	for i, domain := range domains {
		runs[i] = func() (err error) {
			results[i], err = contest(ctx, pe, domain)
			return err
		}
	}
	if err := pipeline.Parallel(runs...); err != nil {
		return nil, err
	}
	m, gates := M{}, []M{}
	for i, r := range results {
		log(fmt.Sprintf("%s: %d questions, nDCG %.3f, without a reranker %.3f", domains[i], r.asked, r.chosen.ndcg,
			r.plain.ndcg))
		m[domains[i]] = M{"questions": r.asked, "chosen": r.chosen.json(), "none": r.plain.json()}
		gates = append(gates, searchGates(domains[i], r.chosen, r.plain)...)
	}
	return M{"metrics": m, "gates": gates}, nil
}

// contest asks the questions of one gold set twice, with the chosen reranker and with none.
func contest(ctx context.Context, pe *pipeline.Env, domain string) (result, error) {
	l, err := openLibrary(ctx, pe, domain)
	if err != nil {
		return result{}, err
	}
	bare, err := kset.WithAlgorithms(l.ctx, algo.Choices{"reranker": {Name: "none"}})
	if err != nil {
		return result{}, err
	}
	qs := l.questions()
	r := result{asked: len(qs)}
	if r.chosen, err = l.score(l.ctx, qs); err != nil {
		return r, err
	}
	r.plain, err = l.score(bare, qs)
	return r, err
}

// searchGates are the scores of one gold set, and that reranking does not make the order worse.
func searchGates(domain string, chosen, plain ranking) []M {
	gate := func(name string, v, thr float64) M {
		return M{"gate": domain + ": " + name, "value": basic.Round(v, 4), "threshold": fmt.Sprintf(">= %v", thr),
			"hard": false, "passed": basic.Round(v, 4) >= thr}
	}
	return []M{
		gate("order of the first 10 results (nDCG)", chosen.ndcg, 0.75),
		gate("first right answer near the top (MRR)", chosen.mrr, 0.9),
		gate("right answer in first place", chosen.first, 0.9),
		gate("answers among the first 10", chosen.recall, 0.75),
		gate("what reranking adds to the order", chosen.ndcg-plain.ndcg, 0),
	}
}

// json is the scores by name.
func (r ranking) json() M {
	return M{"mrr": basic.Round(r.mrr, 4), "ndcg": basic.Round(r.ndcg, 4), "first": basic.Round(r.first, 4),
		"recall": basic.Round(r.recall, 4)}
}

// openLibrary reads the documents of a gold set with the rules, under the gold ontology, and opens the search.
func openLibrary(ctx context.Context, pe *pipeline.Env, domain string) (*library, error) {
	g, err := evals.LoadGold(domain, "")
	if err != nil {
		return nil, err
	}
	w, err := pe.NewWorld(ctx)
	if err != nil {
		return nil, err
	}
	l := &library{ctx: w.Ctx, gold: g}
	if l.docs, err = pipeline.IngestGold(w, g, g.Docs("train", "test")); err != nil {
		return nil, err
	}
	if err := w.SeedGold(g); err != nil {
		return nil, err
	}
	var ids []string
	for _, d := range l.docs.All() {
		ids = append(ids, d.DocID)
	}
	if _, err := w.Populate(extraction.NewHeuristic(), extraction.DefaultPopParams(), ids); err != nil {
		return nil, err
	}
	if l.facts, err = pipeline.StateFacts(w, g, l.docs, pipeline.DefaultConfig()); err != nil {
		return nil, err
	}
	gw := gateway.New(nil)
	gw.Register(providers.NewHash(0))
	l.search, err = search.New(search.Options{Knowledge: w.K, Registry: fixedOntology{w}, Docs: w.Library,
		Index: pe.Index, Embed: gw}).For(w.Ctx)
	return l, err
}

// questions asks for every relation of every thing the documents tell of, and for every relation backwards, in a fixed
// order. Relations are asked for by an alias where there is one, which is how people word them. Every third question is
// kept, so that the suite stays short.
func (l *library) questions() []question {
	qs := map[string]question{}
	for _, d := range l.docs.All() {
		for _, f := range d.Facts {
			s := l.gold.Entities[f.S]
			if s == nil || f.Status != "" && f.Status != "asserted" {
				continue
			}
			words := l.wording(f.P)
			ahead := s.Name + " " + words
			qs[ahead] = question{ahead, func(s, p, _ string) bool { return s == f.S && p == f.P }}
			if o := l.gold.Entities[f.O]; o != nil {
				back := words + " " + o.Name
				qs[back] = question{back, func(_, p, o string) bool { return p == f.P && o == f.O }}
			}
		}
	}
	out := make([]question, 0, len(qs))
	for i, k := range slices.Sorted(maps.Keys(qs)) {
		if i%3 == 0 {
			out = append(out, qs[k])
		}
	}
	return out
}

// wording is how a question names a property.
func (l *library) wording(prop string) string {
	if r := l.gold.Relations[prop]; r != nil {
		if len(r.Aliases) > 0 {
			return r.Aliases[0]
		}
		return r.Label
	}
	if a := l.gold.Attributes[prop]; a != nil {
		return a.Label
	}
	return prop
}

// score asks every question and averages the scores of the answers.
func (l *library) score(ctx context.Context, qs []question) (ranking, error) {
	var sum ranking
	for _, q := range qs {
		res, err := l.search.Search(ctx, search.Request{Q: q.text, Kinds: []string{"facts", "chunks"}, Limit: 50})
		if err != nil {
			return sum, fmt.Errorf("%q: %w", q.text, err)
		}
		rows, _ := res["results"].([]map[string]any)
		hits := make([]bool, min(len(rows), shown))
		for i := range hits {
			hits[i] = l.answers(q, rows[i])
		}
		r := rank(hits, l.known(q))
		sum.mrr, sum.ndcg = sum.mrr+r.mrr, sum.ndcg+r.ndcg
		sum.first, sum.recall = sum.first+r.first, sum.recall+r.recall
	}
	n := float64(max(1, len(qs)))
	return ranking{mrr: sum.mrr / n, ndcg: sum.ndcg / n, first: sum.first / n, recall: sum.recall / n}, nil
}

// rank scores one list of results, of which known could have been right.
func rank(hits []bool, known int) ranking {
	var r ranking
	found, best := 0, 0.0
	for i := range min(known, shown) {
		best += 1 / math.Log2(float64(i)+2)
	}
	for i, hit := range hits {
		if !hit {
			continue
		}
		if found++; found == 1 {
			r.mrr = 1 / float64(i+1)
		}
		if i == 0 {
			r.first = 1
		}
		r.ndcg += 1 / math.Log2(float64(i)+2)
	}
	if best > 0 {
		r.ndcg /= best
		r.recall = float64(found) / float64(min(known, shown))
	}
	return r
}

// answers tells whether a result answers the question: a fact asked for, or a passage that states one.
func (l *library) answers(q question, row map[string]any) bool {
	id, _ := row["id"].(string)
	if f, ok := l.facts[id]; ok {
		return q.is(f.S, f.P, f.O)
	}
	doc, _ := row["doc_id"].(string)
	start, end := whole(row["start"]), whole(row["end"])
	for _, d := range l.docs.All() {
		if d.DocID != doc {
			continue
		}
		for _, f := range d.Facts {
			if f.Start < end && f.End > start && q.is(f.S, f.P, f.O) {
				return true
			}
		}
	}
	return false
}

// known is how many answers there are: the facts that were read, and the places that state one.
func (l *library) known(q question) int {
	n := 0
	for _, f := range l.facts {
		if q.is(f.S, f.P, f.O) {
			n++
		}
	}
	for _, d := range l.docs.All() {
		at := map[string]bool{}
		for _, f := range d.Facts {
			if q.is(f.S, f.P, f.O) {
				at[fmt.Sprint(f.Start)] = true
			}
		}
		n += len(at)
	}
	return n
}

// whole reads a number of a row.
func whole(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}
