// argus eval-align (evals/alignment.run): the alignment matcher scored on the labelled set of the two demo
// domains, whose ontologies are what the heuristic agents learn from each synthetic corpus.

package evals

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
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

// alignCmd is argus eval-align.
func alignCmd(ctx context.Context, args []string, env Env) error {
	fs := flag.NewFlagSet("eval-align", flag.ContinueOnError)
	fs.SetOutput(env.Err)
	strict := fs.Bool("strict", false, "fail when a gate fails or a labelled term is missing")
	embedder := fs.String("embedder", "none", "alignment embedder")
	rows := fs.Bool("rows", false, "print every slot")
	fit := fs.Bool("fit", false, "fit the calibration on saas_support and print it")
	known := fs.String("known-fail", "", "comma-separated gate metrics known to fail, not counted by --strict")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if env.DatabaseURL == "" {
		return ErrNoDatabase
	}
	pe, err := pipeline.OpenEnv(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pe.Close()
	r, err := RunAlign(ctx, pe, *embedder)
	if err != nil {
		return err
	}
	printAlign(env, r, *rows, *fit)
	allowed := knownFails(*known)
	bad := len(r.MissingTerms) > 0
	for _, g := range r.Gates {
		if g.Pass {
			continue
		}
		note := ""
		if allowed[g.Metric] {
			note = " (known failure, not counted)"
		} else {
			bad = true
		}
		_, _ = fmt.Fprintf(env.Err, "gate %s failed%s\n", g.Metric, note)
	}
	if *strict && bad {
		return ErrGates
	}
	return nil
}

// printAlign prints the evaluation, with the fit and the rows when asked.
func printAlign(env Env, r *AlignResult, rows, fit bool) {
	if fit {
		var saas []align.EvalRow
		for _, x := range r.Rows {
			if x.Domain == "saas_support" {
				saas = append(saas, x)
			}
		}
		a, b := FitPlatt(saas, 4000, 0.5)
		_, _ = fmt.Fprintf(env.Out, "calibration fitted on saas_support: (%v, %v)\n", a, b)
	}
	if rows {
		for _, x := range r.Rows {
			if x.Top != "" || len(x.OK) > 0 {
				_, _ = fmt.Fprintf(env.Out, "%-5.5s %-5.5s %-24s %-6s %-44s %.2f rank=%d %s\n", x.Domain, x.Kind,
					x.Label, x.Vocab, x.Top, x.Conf, x.Rank, x.Verdict)
			}
		}
	}
	b, _ := json.MarshalIndent(r, "", " ")
	_, _ = fmt.Fprintln(env.Out, string(b))
}
