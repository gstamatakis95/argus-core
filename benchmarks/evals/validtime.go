// argus eval-valid-time: valid time read by the model, measured against valid time read by rules, on the same facts.
//
// Two sets of dated snippets, each with the facts it states and when each holds. "plain" is the sentences the rules
// are specified by, which asks whether the model keeps to the same conventions. "natural" is calls written the way
// people talk, where the time is in another sentence or said by the other speaker; it was written before the first
// model run and not tuned against it. Every snippet is read once under the gold schema, then each fact is timed by
// each reader. A fact the extractor missed counts against none of them.

package evals

import (
	"context"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

//go:embed validtime_cases.json
var naturalCases []byte

// timeReaders are the readers compared: the rules, the backend, the backend with the rules wherever it gave no time,
// and what population does by default.
var timeReaders = []string{"rules", "model", "model_then_rules", "pipeline_default"}

// timeCase is one dated snippet.
type timeCase struct {
	ID    string `json:"id"`
	Date  string `json:"date"`
	Turns []struct {
		Speaker string `json:"speaker"`
		Text    string `json:"text"`
	} `json:"turns"`
	Expect []timeWant `json:"expect"`
}

// timeWant is a statement of a snippet, found by a term in its object or value, and its time: none, start and a day,
// end and a day, or span and two days.
type timeWant struct {
	Term string   `json:"term"`
	Want []string `json:"want"`
}

// timeCases are the snippets of a set.
func timeCases(set string) ([]timeCase, error) {
	switch set {
	case "natural":
		var out []timeCase
		return out, json.Unmarshal(naturalCases, &out)
	case "plain":
		out := make([]timeCase, len(expressions))
		for i, e := range expressions {
			c := timeCase{ID: fmt.Sprintf("p%02d", i+1), Date: e.ref,
				Expect: []timeWant{{Want: intervalReading(e.from, e.to)}}}
			c.Turns = append(c.Turns, struct {
				Speaker string `json:"speaker"`
				Text    string `json:"text"`
			}{"Dana Agent", e.text})
			out[i] = c
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown set %q: natural or plain", set)
}

// intervalReading is an interval in the terms of the expectations.
func intervalReading(from, to string) []string {
	switch {
	case from != "" && to != "":
		return []string{"span", from, to}
	case from != "":
		return []string{"start", from}
	case to != "":
		return []string{"end", to}
	}
	return []string{"none"}
}

// factReading is what an interval says about a fact: a denial with a day says that the fact ended that day.
func factReading(status, from, to string) []string {
	if status != "negated" {
		return intervalReading(from, to)
	}
	if from == "" {
		from = to
	}
	return intervalReading("", from)
}

// readTime times one fact with every reader.
func readTime(f *extraction.RawFact, day string) map[string][]string {
	h := knowledge.Resolve(f.Quote, day, f.Value, f.Object)
	byRules := factReading(f.Status, h.ValidFrom, h.ValidTo)
	model := factReading(f.Status, f.ValidFrom, f.ValidTo)
	out := map[string][]string{"rules": byRules, "model": model, "model_then_rules": model, "pipeline_default": model}
	if f.ValidFrom == "" && f.ValidTo == "" {
		out["model_then_rules"] = byRules
		if f.TimeRead == "" || f.TimeRead == "dropped" {
			out["pipeline_default"] = byRules
		}
	}
	return out
}

// timeTally counts one reader's statements, right and in all, those with a time and those without.
type timeTally struct{ right, timedRight, timed, untimedRight, untimed int }

// add counts one statement.
func (t *timeTally) add(ok, timed bool) {
	t.right += b2i(ok)
	if timed {
		t.timed++
		t.timedRight += b2i(ok)
		return
	}
	t.untimed++
	t.untimedRight += b2i(ok)
}

// json is the tally with its shares.
func (t *timeTally) json(scored int) M {
	share := func(a, n int) float64 { return metrics.Round(float64(a)/float64(max(1, n)), 4) }
	return M{"accuracy": share(t.right, scored), "right": t.right, "wrong": scored - t.right,
		"timed_accuracy": share(t.timedRight, t.timed), "timed": t.timed,
		"untimed_accuracy": share(t.untimedRight, t.untimed), "untimed": t.untimed}
}

// validTime is one set being scored.
type validTime struct {
	tally           map[string]*timeTally
	rows            []any
	missing, scored int
}

// score scores the statements of one snippet against the facts read from it.
func (v *validTime) score(c timeCase, facts []*extraction.RawFact) {
	texts := make([]string, len(c.Turns))
	for i, t := range c.Turns {
		texts[i] = t.Text
	}
	for _, w := range c.Expect {
		mine := factsAbout(facts, w)
		if len(mine) == 0 {
			v.missing++
			v.rows = append(v.rows, M{"id": c.ID, "term": w.Term, "want": w.Want, "missing": true})
			continue
		}
		v.scored++
		row := M{"id": c.ID, "text": strings.Join(texts, " / "), "term": w.Term, "want": w.Want}
		phrases := map[string]bool{}
		got := map[string]map[string]bool{}
		for _, f := range mine {
			if f.TimePhrase != "" {
				phrases[f.TimePhrase] = true
			}
			for n, r := range readTime(f, c.Date) {
				if got[n] == nil {
					got[n] = map[string]bool{}
				}
				got[n][strings.Join(r, "|")] = true
			}
		}
		for _, n := range timeReaders {
			ok := len(got[n]) == 1 && got[n][strings.Join(w.Want, "|")]
			v.tally[n].add(ok, w.Want[0] != "none")
			row[n] = M{"ok": ok, "got": sortedKeys(got[n])}
		}
		row["phrases"] = sortedKeys(phrases)
		v.rows = append(v.rows, row)
	}
}

// factsAbout are the facts of a statement. A date's own value is never the time it holds, so dates are not scored;
// for a fact that ended, "switched from Launch to Scale" must not score the plan before against the plan after.
func factsAbout(facts []*extraction.RawFact, w timeWant) []*extraction.RawFact {
	var out []*extraction.RawFact
	for _, f := range facts {
		said := f.Object
		if said == "" {
			said = f.Value
		}
		if !strings.Contains(textutil.NormText(said), w.Term) || f.Datatype == "date" {
			continue
		}
		if w.Term != "" && w.Want[0] == "end" && f.Status != "asserted" && f.Status != "negated" {
			continue
		}
		out = append(out, f)
	}
	return out
}

// RunValidTime reads one set with a backend and scores every reader.
func RunValidTime(ctx context.Context, pe *pipeline.Env, be extraction.Backend, set string, log func(string)) (
	M, error) {
	cases, err := timeCases(set)
	if err != nil {
		return nil, err
	}
	w, err := pe.NewWorld(ctx)
	if err != nil {
		return nil, err
	}
	g, err := LoadGold("saas_support", "")
	if err != nil {
		return nil, err
	}
	if err := w.SeedGold(g); err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	schema, err := extraction.SchemaViewOf(ctx, o, w.Rv, true, nil)
	if err != nil {
		return nil, err
	}
	v := &validTime{tally: map[string]*timeTally{}, rows: []any{}}
	for _, n := range timeReaders {
		v.tally[n] = &timeTally{}
	}
	for _, c := range cases {
		facts, err := readSnippet(ctx, w, be, schema, c)
		if err != nil {
			return nil, err
		}
		v.score(c, facts)
		log(fmt.Sprintf("valid-time[%s] %s: %d facts", set, c.ID, len(facts)))
	}
	readers := M{}
	for _, n := range timeReaders {
		readers[n] = v.tally[n].json(v.scored)
	}
	return M{"set": set, "cases": len(cases), "statements": v.scored + v.missing, "scored": v.scored,
		"missing": v.missing, "readers": readers, "rows": v.rows, "usage": be.Usage()}, nil
}

// readSnippet stores one snippet as a call and reads its facts.
func readSnippet(ctx context.Context, w *pipeline.World, be extraction.Backend, schema *extraction.SchemaView,
	c timeCase) ([]*extraction.RawFact, error) {
	turns := make([]any, len(c.Turns))
	for i, t := range c.Turns {
		turns[i] = M{"speaker": t.Speaker, "role": "agent", "text": t.Text}
	}
	b, err := json.Marshal(M{"id": c.ID, "date": c.Date, "title": c.ID, "turns": turns})
	if err != nil {
		return nil, err
	}
	id, err := w.Ing.Content(ctx, string(b), "transcript_json", c.ID, "", nil)
	if err != nil {
		return nil, err
	}
	dx, err := extraction.ExtractDocument(ctx, w.Docs, be, id, schema)
	if err != nil {
		return nil, err
	}
	return dx.Facts, nil
}

// ValidTimeMarkdown is the comparison as a table.
func ValidTimeMarkdown(results []M) string {
	var b strings.Builder
	b.WriteString("| Set | Statements scored | Reader | Exact | Timed statements | Statements with no time |\n" +
		"| --- | --- | --- | --- | --- | --- |\n")
	for _, r := range results {
		for _, n := range timeReaders {
			v := r["readers"].(M)[n].(M)
			pct := func(k string) float64 { return 100 * v[k].(float64) }
			fmt.Fprintf(&b, "| %v | %v of %v | %s | %.1f%% (%v) | %.1f%% of %v | %.1f%% of %v |\n", r["set"],
				r["scored"], r["statements"], strings.ReplaceAll(n, "_", " "), pct("accuracy"), v["right"],
				pct("timed_accuracy"), v["timed"], pct("untimed_accuracy"), v["untimed"])
		}
	}
	return b.String()
}

// validTimeCmd is argus eval-valid-time.
func validTimeCmd(ctx context.Context, args []string, env Env) error {
	fs := flag.NewFlagSet("eval-valid-time", flag.ContinueOnError)
	fs.SetOutput(env.Err)
	bf := addBackendFlags(fs, "model")
	out := fs.String("out", "benchmarks/results", "directory for the results file")
	sets := fs.String("sets", "natural,plain", "natural: calls as people talk; plain: the rules' own sentences")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if env.DatabaseURL == "" {
		return ErrNoDatabase
	}
	be, err := bf.factory(ctx, env)
	if err != nil {
		return err
	}
	pe, err := pipeline.OpenEnv(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pe.Close()
	reader := be()
	var results []M
	for _, set := range slices.DeleteFunc(strings.Split(*sets, ","), func(s string) bool { return s == "" }) {
		r, err := RunValidTime(ctx, pe, reader, set, func(s string) { _, _ = fmt.Fprintln(env.Err, s) })
		if err != nil {
			return err
		}
		results = append(results, r)
	}
	file := filepath.Join(*out, "valid-time-"+*bf.name+".json")
	if err := writeJSON(file, M{"backend": reader.Name(), "results": results}); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Out, "%s\nresults: %s\n", ValidTimeMarkdown(results), file)
	return nil
}
