// The suites: what each measures, how it runs, and the committed result it is compared with.

package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/agents"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/labelling"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/locomo"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/public"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/retrieval"
	testsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// M is a JSON object.
type M = map[string]any

// job is what a suite gets to run with.
type job struct {
	opt     *options
	env     *pipeline.Env
	backend pipeline.BackendFactory
	// gen is the model of a --model run, nil without one.
	gen llmgateway.Generator
	// view opens the kept answers from the start again, nil without a model.
	view func() llmgateway.Generator
	log  func(string)
}

// harness is the evaluation harness of a job.
func (j *job) harness(ctx context.Context) *pipeline.Harness {
	cfg := pipeline.DefaultConfig()
	cfg.Split = j.opt.split
	if j.opt.quick {
		cfg.JudgeN = 0
	}
	return &pipeline.Harness{Env: j.env, Ctx: ctx, Backend: j.backend, Cfg: cfg}
}

// suite is one benchmark.
type suite struct {
	name, about string
	// quick suites run with --quick, and model suites can read with a model.
	quick, model bool
	// only is a suite that says nothing without a model.
	only   bool
	public bool
	run    func(ctx context.Context, j *job) (M, error)
	// baseline names the committed result under benchmarks/results for a split and a reader.
	baseline func(o *options) string
}

// suites are all suites, in the order of the report.
var suites = append([]*suite{
	{name: "saas", about: "support calls and pages: schema, facts, grounding, stability, review effort", quick: true,
		model: true, run: goldSuite("saas_support"), baseline: goldFile("saas_support")},
	{name: "insurance", about: "insurance calls and pages, the same measures", quick: true, model: true,
		run: goldSuite("insurance_claims"), baseline: goldFile("insurance_claims")},
	{name: "knowledge", about: "merging duplicates, retiring contradicted facts, summaries", quick: true,
		run: runKnowledge, baseline: fixed("knowledge-scenario.json")},
	{name: "references", about: "ids and codes in a chat: kinds as classes, one entity for each thing, no clutter",
		quick: true, run: runReferences, baseline: fixed("references.json")},
	{name: "clusters", about: "reports of one error and notes on one subject end up together, without a model",
		quick: true, run: runClusters, baseline: fixed("clusters.json")},
	{name: "taxonomies",
		about: "a tree of subjects is drafted, new documents are filed and a new subject is found, without a model",
		quick: true, run: runTaxonomies, baseline: fixed("taxonomies.json")},
	{name: "subjects", about: "public texts that people sorted: a tree drafted from some, the others filed under it " +
		"(licences: " + public.SubjectsLicense + ")", public: true, model: true, run: runSubjects,
		baseline: func(o *options) string {
			return filepath.Join("bench", fmt.Sprintf("subjects-%s.json", o.reader()))
		}},
	{name: "labels", about: "public texts that people sorted: do the topics agree, by words, by meaning and by the " +
		"labels of a model (licences: " + public.SubjectsLicense + ")", public: true, model: true, run: runLabels,
		baseline: func(o *options) string {
			return filepath.Join("bench", fmt.Sprintf("labels-%s.json", o.reader()))
		}},
	{name: "records", about: "JSON records of several kinds: sorted by their fields, and which fields go to the graph",
		quick: true, run: runRecords, baseline: fixed("records.json")},
	{name: "search", about: "what answers a question is at the top, with and without a reranker", quick: true,
		run: runSearch, baseline: fixed("search.json")},
	{name: "alignment", about: "matching the ontology to schema.org and FIBO", quick: true, run: runAlignment,
		baseline: fixed("alignment.json")},
	{name: "temporal", about: "both time axes: what was true when, and what was believed when", model: true,
		run: runTemporal, baseline: func(o *options) string { return "temporal-" + o.reader() + ".json" }},
	{name: "dates", about: "when a fact held, as the model reads it from talk (--model only)", quick: true, model: true,
		only: true, run: runDates, baseline: func(o *options) string { return "valid-time-" + o.reader() + ".json" }},
	{name: "agents", about: "an agent does everyday jobs over MCP: right, with sources, in few calls and tokens",
		quick: true, model: true, run: runAgents,
		baseline: func(o *options) string { return "agents-" + o.reader() + ".json" }},
	{name: "review", about: "how fast the review queue finds wrong facts", run: runReview,
		baseline: fixed("active-test.json")},
	{name: "locomo-answers", about: "questions about long conversations, which argus reads in and answers itself " +
		"(licence: " + public.LoCoMoLicense + ", --model only)", model: true, only: true, public: true,
		run: runLoCoMoAnswers, baseline: locomoFile},
}, publicSuites()...)

// fixed is a baseline that does not depend on the options.
func fixed(name string) func(*options) string {
	return func(*options) string { return name }
}

// goldFile names the committed results of a gold set.
func goldFile(domain string) func(*options) string {
	return func(o *options) string { return fmt.Sprintf("%s-%s-%s.json", domain, o.split, o.reader()) }
}

// goldSuite runs the gold-set evaluation of a domain.
func goldSuite(domain string) func(context.Context, *job) (M, error) {
	return func(ctx context.Context, j *job) (M, error) {
		g, err := evals.LoadGold(domain, "")
		if err != nil {
			return nil, err
		}
		return evals.RunAll(j.harness(ctx), g,
			evals.Options{Quick: j.opt.quick, Ablations: j.opt.ablations, Log: j.log})
	}
}

// runKnowledge runs the planted scenario.
func runKnowledge(ctx context.Context, j *job) (M, error) {
	return evals.RunKnowledge(ctx, j.env)
}

// runReferences loads the invented chat.
func runReferences(ctx context.Context, j *job) (M, error) {
	return evals.RunReferences(ctx, j.env)
}

// runClusters groups the invented reports and notes.
func runClusters(ctx context.Context, j *job) (M, error) {
	return evals.RunClusters(ctx, j.env)
}

// runTaxonomies drafts a tree from invented notes and files others under it.
func runTaxonomies(ctx context.Context, j *job) (M, error) {
	return evals.RunTaxonomies(ctx, j.env)
}

// runSubjects drafts trees from public texts, with the model of a --model run where the chosen algorithms ask one.
func runSubjects(ctx context.Context, j *job) (M, error) {
	tools := shape.Tools{Group: core.TextGroups(nil)}
	if j.gen != nil {
		tools.Ask = taxonomies.AskerOf(j.gen)
	}
	return public.RunSubjects(ctx, j.env, tools,
		public.Options{N: j.opt.n, Seed: 13, Setting: j.opt.setting, Log: j.log})
}

// runLabels groups the public texts in every way there is.
func runLabels(ctx context.Context, j *job) (M, error) {
	c, _, err := config.Load(j.opt.config, j.opt.set)
	if err != nil {
		return nil, err
	}
	if ctx, err = j.env.Choose(ctx); err != nil {
		return nil, err
	}
	return labelling.Run(ctx, labelling.Options{Config: c, Model: j.view, N: j.opt.n, Set: j.opt.setting, Log: j.log})
}

// runRecords sorts invented records.
func runRecords(_ context.Context, _ *job) (M, error) {
	return evals.RunRecords()
}

// runSearch asks the questions of both gold sets.
func runSearch(ctx context.Context, j *job) (M, error) {
	return retrieval.Run(ctx, j.env, j.log)
}

// runAlignment scores the matcher on the labelled set.
func runAlignment(ctx context.Context, j *job) (M, error) {
	r, err := evals.RunAlign(ctx, j.env, "none")
	if err != nil {
		return nil, err
	}
	if len(r.MissingTerms) > 0 {
		return nil, fmt.Errorf("labelled terms missing from the vocabularies: %v", r.MissingTerms)
	}
	return evals.Plain(r)
}

// runTemporal runs the temporal gates.
func runTemporal(ctx context.Context, j *job) (M, error) {
	h := j.harness(ctx)
	h.Cfg = pipeline.DefaultConfig()
	return evals.RunTemporal(j.env, h, 11, 4, j.log)
}

// runDates reads dated snippets, in the words of a call and in plain sentences.
func runDates(ctx context.Context, j *job) (M, error) {
	be := j.backend()
	unusable := &pipeline.Unusable{}
	unusable.Watch(be)
	var results []any
	for _, set := range []string{"natural", "plain"} {
		r, err := evals.RunValidTime(ctx, j.env, be, set, j.log)
		if err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	res := M{"backend": be.Name(), "results": results}
	unusable.Into(res)
	return res, nil
}

// runAgents gives the jobs to the script, or to the model of a --model run.
func runAgents(ctx context.Context, j *job) (M, error) {
	res, err := agents.Run(ctx, j.gen, j.opt.budget, j.log)
	if err != nil {
		return nil, err
	}
	return evals.Plain(res)
}

// runReview runs the review-order experiment.
func runReview(ctx context.Context, j *job) (M, error) {
	res, err := evals.RunActive(ctx, j.env, evals.TestSeeds, j.log)
	if err == nil {
		res["split"] = "test"
	}
	return res, err
}

// locomoTalks is how many conversations a run reads: what the flags say, else one, since each costs money.
func locomoTalks(o *options) int { return cmp.Or(o.n, 1) }

// locomoSetup names the settings of a run. A file that cannot be read is an error once the suite runs.
func locomoSetup(o *options) string {
	c, _, err := config.Load(o.config, o.set)
	if err != nil {
		return locomo.Standard
	}
	return locomo.SetupOf(c, o.config)
}

// locomoFile names the committed result for a number of conversations and a way to load and ask.
func locomoFile(o *options) string {
	name := cmp.Or(o.setting, "in_turn")
	if s := locomoSetup(o); s != locomo.Standard {
		name = s + "-" + name
	}
	if o.ask != "" {
		sum := sha256.Sum256([]byte(o.ask))
		name += "-" + hex.EncodeToString(sum[:4])
	}
	return filepath.Join("bench", fmt.Sprintf("locomo-answers-%s-%d-%s.json", name, locomoTalks(o), o.reader()))
}

// askOptions reads how questions are asked: nothing, reflect, or any options as JSON.
func askOptions(s string) (*testsv1.AskOptions, error) {
	switch s {
	case "":
		return nil, nil
	case "reflect":
		return &testsv1.AskOptions{Mode: askv1.AnswerMode_ANSWER_MODE_REFLECT}, nil
	}
	o := &testsv1.AskOptions{}
	if err := protojson.Unmarshal([]byte(s), o); err != nil {
		return nil, fmt.Errorf("--ask is reflect or the options of a question as JSON: %w", err)
	}
	return o, nil
}

// runLoCoMoAnswers has argus read conversations and answer the questions about them, with the settings of argus.yaml.
func runLoCoMoAnswers(ctx context.Context, j *job) (M, error) {
	way, err := locomo.ReadWay(j.opt.setting)
	if err != nil {
		return nil, err
	}
	how, err := askOptions(j.opt.ask)
	if err != nil {
		return nil, err
	}
	c, _, err := config.Load(j.opt.config, j.opt.set)
	if err != nil {
		return nil, err
	}
	setup, dir := locomoSetup(j.opt), "locomo-answers"
	if setup != locomo.Standard {
		dir += "-" + setup
	}
	return locomo.Run(ctx, locomo.Options{Config: c, Setup: setup, Model: j.view, N: locomoTalks(j.opt), Way: way,
		Ask:   how,
		Again: max(0, j.opt.times-1),
		Dir:   filepath.Join(j.opt.out, dir), Log: j.log})
}

// publicSuites are the public benchmarks, one suite each.
func publicSuites() []*suite {
	var out []*suite
	for _, b := range public.Benchmarks {
		out = append(out, &suite{
			name: b.Name, about: b.Task + " (licence: " + b.License + ")", public: true, model: true,
			run: publicSuite(b), baseline: func(o *options) string {
				return filepath.Join("bench", fmt.Sprintf("%s-%s-%s-%s.json", b.Name, settingOf(b, o), o.publicSplit(),
					o.reader()))
			}})
	}
	return out
}

// settingOf is the setting asked for when the benchmark has it, else its first.
func settingOf(b *public.Benchmark, o *options) string {
	for _, s := range b.Settings {
		if s == o.setting {
			return s
		}
	}
	return b.Settings[0]
}

// publicSuite runs one public benchmark. Its data is downloaded once, to a cache outside the repository.
func publicSuite(b *public.Benchmark) func(context.Context, *job) (M, error) {
	return func(ctx context.Context, j *job) (M, error) {
		n := j.opt.n
		if n == 0 {
			n = b.DefaultN[j.opt.publicSplit()]
		}
		be := j.backend()
		res, _, err := public.Run(ctx, j.env, b.Name, func() extraction.Backend { return be }, j.opt.reader(),
			public.Options{Split: j.opt.publicSplit(), N: n, Seed: 13, Setting: settingOf(b, j.opt), Log: j.log},
			filepath.Join(j.opt.out, "public"), filepath.Join(j.opt.out, "public-full"), "")
		return res, err
	}
}
