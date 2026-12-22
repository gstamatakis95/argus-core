// argus eval-align (evals/alignment.run): the alignment matcher scored on the labelled set of the two demo
// domains, whose ontologies are what the heuristic agents learn from each synthetic corpus.

package evals

import (
	"context"
	"math"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/align"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// alignDomains are the demo domains of the labelled set, in the Python order.
var alignDomains = []string{"saas_support", "insurance_claims"}

// demoOntology is the ontology discovery learns from every document of a domain's synthetic corpus.
func demoOntology(ctx context.Context, pe *pipeline.Env, domain string) (*registry.Ontology, error) {
	g, err := LoadGold(domain, "")
	if err != nil {
		return nil, err
	}
	return pipeline.DemoOntology(ctx, pe, g, extraction.NewHeuristic())
}

// AlignResult is the labelled-set evaluation.
type AlignResult struct {
	Embedder     string                   `json:"embedder"`
	MissingTerms []string                 `json:"missing_terms"`
	Domains      map[string]align.Metrics `json:"domains"`
	All          align.Metrics            `json:"all"`
	Gates        []align.Gate             `json:"gates"`
	Rows         []align.EvalRow          `json:"-"`
}

// RunAlign scores the matcher on both demo domains.
func RunAlign(ctx context.Context, pe *pipeline.Env, embedder string) (*AlignResult, error) {
	ix, err := align.GetIndex(embedder)
	if err != nil {
		return nil, err
	}
	reg, err := align.Vocabularies()
	if err != nil {
		return nil, err
	}
	out := &AlignResult{Embedder: ix.Embedder.Name, MissingTerms: align.CheckGold(reg),
		Domains: map[string]align.Metrics{}}
	if out.MissingTerms == nil {
		out.MissingTerms = []string{}
	}
	for _, dom := range alignDomains {
		o, err := demoOntology(ctx, pe, dom)
		if err != nil {
			return nil, err
		}
		rows := align.EvalSlots(o, dom, ix)
		out.Rows = append(out.Rows, rows...)
		out.Domains[dom] = align.EvalMetrics(rows)
	}
	out.All = align.EvalMetrics(out.Rows)
	out.Gates = align.Gates(out.All)
	return out, nil
}

// FitPlatt fits Platt scaling of the top candidate's raw score against the labels by plain gradient descent.
func FitPlatt(rows []align.EvalRow, steps int, lr float64) (float64, float64) {
	type xy struct{ x, y float64 }
	var data []xy
	for _, r := range rows {
		if r.Top != "" && r.Verdict != "maybe" && !r.Inherited {
			y := 0.0
			if r.Verdict == "true" {
				y = 1
			}
			data = append(data, xy{r.Raw, y})
		}
	}
	a, b := 5.0, -2.5
	if len(data) == 0 {
		return a, b
	}
	n := float64(len(data))
	for range steps {
		ga, gb := 0.0, 0.0
		for _, d := range data {
			p := 1 / (1 + math.Exp(-(a*d.x + b)))
			ga += (p - d.y) * d.x
			gb += p - d.y
		}
		a, b = a-lr*(ga/n+0.002*a), b-lr*gb/n
	}
	return metrics.Round(a, 2), metrics.Round(b, 2)
}
