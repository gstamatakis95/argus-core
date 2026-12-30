// The benchmarks, how each is run, and the runner that writes the scores. Splits: "dev" is a benchmark's tuning
// split and may be run as often as needed. "test" is the reported split, run once per frozen configuration.

package public

import (
	"context"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// Options are one benchmark run's choices.
type Options struct {
	Split   string
	N       int
	Seed    int
	Setting string
	Log     func(string)
}

// runner runs one benchmark with a backend.
type runner func(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error)

// Benchmark is one public benchmark.
type Benchmark struct {
	Name     string
	Task     string
	Settings []string
	DefaultN map[string]int
	License  string
	run      runner
}

// Benchmarks are the benchmarks in the order they are listed.
var Benchmarks = []*Benchmark{
	{Name: "dialogre", Task: "dialogue relation extraction", Settings: []string{"standard", "end_to_end"},
		DefaultN: map[string]int{"dev": 60, "test": -1}, License: DialogRELicense, run: runDialogRE},
	{Name: "redocred", Task: "document-level relation extraction", Settings: []string{"end_to_end", "entities_given"},
		DefaultN: map[string]int{"dev": 30, "test": 150}, License: ReDocREDLicense, run: runReDocRED},
	{Name: "text2kg", Task: "ontology-driven triple extraction",
		Settings: []string{"ontology_given", "ontology_and_examples"},
		DefaultN: map[string]int{"dev": 5, "test": 25}, License: Text2KGLicense, run: runText2KG},
	{Name: "sgd", Task: "slot schema induction", Settings: []string{"schema_induction"},
		DefaultN: map[string]int{"dev": 25, "test": 25}, License: SGDLicense, run: runSGD},
	{Name: "llms4ol", Task: "taxonomy discovery", Settings: []string{"types_given"},
		DefaultN: map[string]int{"dev": -1, "test": -1}, License: LLMs4OLLicense, run: runLLMs4OL},
	{Name: "scope", Task: "ontology from texts with typed relations",
		Settings: []string{"facts_given", "facts_mixed", "patterns"},
		DefaultN: map[string]int{"dev": 400, "test": 400}, License: SCOPELicense, run: runSCOPE},
	{Name: "picks", Task: "which relations and solved examples a prompt shows", Settings: []string{"by_words"},
		DefaultN: map[string]int{"dev": 25, "test": 25}, License: Text2KGLicense + ", Re-DocRED " + ReDocREDLicense,
		run: runPicks},
	{Name: "locomo", Task: "finding what was said in long conversations", Settings: []string{"passages"},
		DefaultN: map[string]int{"dev": 2, "test": -1}, License: LoCoMoLicense, run: runLoCoMo},
}

// Find is a benchmark by name.
func Find(name string) *Benchmark {
	for _, b := range Benchmarks {
		if b.Name == name {
			return b
		}
	}
	return nil
}

// headline is the P, R and F1 of a score with the document count.
func headline(s M, docs int) M {
	return M{"f1": s["f1"], "p": s["p"], "r": s["r"], "docs": docs}
}

// predsJSON is the predictions as JSON values.
func predsJSON(p Preds) M {
	out := M{}
	for k, v := range p {
		out[k] = v
	}
	return out
}

// runDialogRE runs DialogRE.
func runDialogRE(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	docs, gold, err := LoadDialogRE(ctx, o.Split, o.N, o.Seed, o.Setting == "standard")
	if err != nil {
		return nil, err
	}
	preds, err := RunClosed(ctx, env, DialogRESchema(), docs, be, o.Log)
	if err != nil {
		return nil, err
	}
	s := ScoreDialogRE(preds, gold, 0)
	return M{"scores": s, "headline": headline(s, len(docs)), "predictions": predsJSON(preds)}, nil
}

// runReDocRED runs Re-DocRED.
func runReDocRED(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	split := "test"
	if o.Split == "dev" {
		split = "dev"
	}
	docs, gold, err := LoadReDocRED(ctx, split, o.N, o.Seed, o.Setting == "entities_given")
	if err != nil {
		return nil, err
	}
	sch, err := ReDocREDSchema(ctx)
	if err != nil {
		return nil, err
	}
	preds, err := RunClosed(ctx, env, sch, docs, be, o.Log)
	if err != nil {
		return nil, err
	}
	s := ScoreReDocRED(sch, preds, gold, 0)
	head, closed := headline(s, len(docs)), s["under_inverse_closure"].(M)
	head["under_inverse_closure"] = M{"f1": closed["f1"], "p": closed["p"], "r": closed["r"]}
	return M{"scores": s, "headline": head, "predictions": predsJSON(preds)}, nil
}

// avgOf is the mean of one metric over the ontologies that have it.
func avgOf(per M, kind, m string) float64 {
	var sum float64
	n := 0
	for _, v := range per {
		if x, ok := v.(M)[kind].(M)[m].(float64); ok {
			sum += x
			n++
		}
	}
	return basic.Round(metrics.Div(sum, float64(n)), 4)
}

// runText2KG runs Text2KGBench over every ontology.
func runText2KG(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	parts, err := LoadText2KG(ctx, o.Split, o.N, o.Seed)
	if err != nil {
		return nil, err
	}
	per, all := M{}, Preds{}
	sentences := 0
	for _, part := range parts {
		sch, err := Text2KGSchema(ctx, part.Ontology)
		if err != nil {
			return nil, err
		}
		if o.Setting == "ontology_and_examples" {
			if sch.Solved, err = Text2KGExamples(ctx, part); err != nil {
				return nil, err
			}
		}
		preds, err := RunClosed(ctx, env, sch, part.Docs, be, nil)
		if err != nil {
			return nil, err
		}
		strict, relaxed := ScoreText2KG(preds, part.Gold, false), ScoreText2KG(preds, part.Gold, true)
		per[part.Ontology] = M{"strict": strict, "date_by_year": relaxed}
		sentences += len(part.Gold)
		maps.Copy(all, preds)
		o.Log(fmt.Sprintf("    %s: F1 %v (dates by year %v)", part.Ontology, strict["f1"], relaxed["f1"]))
	}
	head := M{"sentences": sentences, "f1_dates_by_year": avgOf(per, "date_by_year", "f1")}
	for _, m := range []string{"p", "r", "f1", "subject_hallucination", "object_hallucination"} {
		head[m] = avgOf(per, "strict", m)
	}
	return M{"scores": per, "headline": head, "predictions": predsJSON(all)}, nil
}

// runSGD runs slot schema induction over each service.
func runSGD(ctx context.Context, env *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	services, err := LoadSGD(ctx, o.Split, o.N, o.Seed)
	if err != nil {
		return nil, err
	}
	per, induced := M{}, M{}
	var names []any
	var sp, sr, sf, vf float64
	for _, sv := range services {
		in, err := Induce(ctx, env, be(), sv.Docs)
		if err != nil {
			return nil, err
		}
		s := ScoreSGD(in, sv.Gold, 2)
		s["dialogues"], s["ontology"] = len(sv.Docs), in.Ontology
		per[sv.Name], induced[sv.Name] = s, in.SlotMap()
		names = append(names, sv.Name)
		slot, value := s["slot"].(M), s["value"].(M)
		sp, sr, sf, vf = sp+slot["p"].(float64), sr+slot["r"].(float64), sf+slot["f1"].(float64),
			vf+value["f1"].(float64)
		o.Log(fmt.Sprintf("    %s: slot F1 %v (P %v R %v), value F1 %v", sv.Name, slot["f1"], slot["p"], slot["r"],
			value["f1"]))
	}
	n := float64(max(1, len(services)))
	head := M{"slot_f1": basic.Round(sf/n, 4), "slot_p": basic.Round(sp/n, 4), "slot_r": basic.Round(sr/n, 4),
		"value_f1": basic.Round(vf/n, 4), "services": names}
	return M{"scores": per, "headline": head, "induced": induced}, nil
}

// runLLMs4OL runs taxonomy discovery on each ontology.
func runLLMs4OL(ctx context.Context, _ *pipeline.Env, be pipeline.BackendFactory, o Options) (M, error) {
	split := "heldout"
	if o.Split == "dev" {
		split = "dev"
	}
	per, head := M{}, M{}
	for _, ont := range LLMs4OLOntologies {
		types, gold, err := LoadLLMs4OL(ctx, ont[0], ont[1], split)
		if err != nil {
			return nil, err
		}
		pred, info, err := PredictParents(ctx, be(), types, 3)
		if err != nil {
			return nil, err
		}
		s := ScoreLLMs4OL(pred, gold)
		s["types"] = len(types)
		maps.Copy(s, info)
		per[ont[0]], head[ont[0]] = s, M{"f1": s["f1"], "p": s["p"], "r": s["r"]}
		o.Log(fmt.Sprintf("    %s: %d types, F1 %v P %v R %v", ont[0], len(types), s["f1"], s["p"], s["r"]))
	}
	return M{"scores": per, "headline": head}, nil
}

// gitHead is the code version a run was made on.
func gitHead(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "--short=12", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Run runs one benchmark and writes its scores to outDir (slimmed, without benchmark text) and the full record,
// predictions included, to fullDir.
func Run(ctx context.Context, env *pipeline.Env, name string, be pipeline.BackendFactory, backend string, o Options,
	outDir, fullDir, tag string) (M, string, error) {
	spec := Find(name)
	if spec == nil {
		return nil, "", fmt.Errorf("unknown benchmark %q", name)
	}
	if o.Setting == "" {
		o.Setting = spec.Settings[0]
	}
	if o.Log == nil {
		o.Log = func(string) {}
	}
	t0 := time.Now()
	unusable := &pipeline.Unusable{}
	be = unusable.Factory(be)
	res, err := spec.run(ctx, env, be, o)
	if err != nil {
		return nil, "", err
	}
	b := be()
	res["benchmark"], res["split"], res["setting"], res["backend"] = name, o.Split, o.Setting, b.Name()
	res["seed"], res["code"], res["license"] = o.Seed, gitHead(ctx), spec.License
	res["seconds"], res["usage"], res["failures"] = basic.Round(time.Since(t0).Seconds(), 1), b.Usage(), []any{}
	unusable.Into(res)
	fname := fmt.Sprintf("%s-%s-%s%s-%s.json", name, o.Setting, o.Split, suffix(tag), backend)
	if err := Dump(filepath.Join(fullDir, fname), res); err != nil {
		return nil, "", err
	}
	plain, err := generic(res)
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(outDir, fname)
	return res, path, Dump(path, Slim(plain, 12))
}

// suffix is "-tag", or nothing.
func suffix(tag string) string {
	if tag == "" {
		return ""
	}
	return "-" + tag
}

// HeuristicFactory is the backend the command line runs: the heuristic one, never a model.
func HeuristicFactory() extraction.Backend { return extraction.NewHeuristic() }
