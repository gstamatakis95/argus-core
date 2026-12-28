// A second opinion on benchmark results from the judge model, a stronger model than the extractor, on two fixed
// random samples of a run. False positives: the benchmark counted these predictions as wrong. Does the whole source
// support them? A high share means that the gold is incomplete or stricter than the text. Evidence: reading only what
// was cited for a prediction, is the fact entailed?

package public

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// auditWorkers is how many facts are judged at a time.
const auditWorkers = 4

// recorded is the part of a full results file an audit reads.
type recorded struct {
	Benchmark   string            `json:"benchmark"`
	Split       string            `json:"split"`
	Setting     string            `json:"setting"`
	Seed        int               `json:"seed"`
	Predictions map[string][]Pred `json:"predictions"`
}

// docPred is one prediction with its document.
type docPred struct {
	doc string
	p   Pred
}

// auditSet is the sample a results file was made from: its schema, its documents in order and what counts as a false
// positive.
type auditSet struct {
	schema *Schema
	docs   []*Doc
	wrong  func(doc string, p Pred) bool
}

// loadAudit reads the documents and gold a results file was scored against.
func loadAudit(ctx context.Context, r *recorded) (*auditSet, error) {
	switch r.Benchmark {
	case "dialogre":
		docs, gold, err := LoadDialogRE(ctx, r.Split, len(r.Predictions), r.Seed, r.Setting == "standard")
		if err != nil {
			return nil, err
		}
		by := map[string][]PairGold{}
		for _, g := range gold {
			by[g.ID] = g.Pairs
		}
		return &auditSet{schema: DialogRESchema(), docs: docs,
			wrong: func(doc string, p Pred) bool { return wrongPair(by[doc], p) }}, nil
	case "redocred":
		split := "test"
		if r.Split == "dev" {
			split = "dev"
		}
		docs, gold, err := LoadReDocRED(ctx, split, len(r.Predictions), r.Seed, r.Setting == "entities_given")
		if err != nil {
			return nil, err
		}
		sch, err := ReDocREDSchema(ctx)
		if err != nil {
			return nil, err
		}
		by := map[string]DocTriples{}
		for _, g := range gold {
			by[g.ID] = g
		}
		return &auditSet{schema: sch, docs: docs,
			wrong: func(doc string, p Pred) bool { return wrongTriple(sch, by[doc], p) }}, nil
	}
	return nil, fmt.Errorf("benchmark %q has no audit: dialogre or redocred", r.Benchmark)
}

// wrongPair tells whether a prediction names an annotated pair with a relation the pair does not have.
func wrongPair(pairs []PairGold, p Pred) bool {
	found := false
	for _, g := range pairs {
		if !NamesMatch(p.S, []string{g.X}) || !NamesMatch(p.O, []string{g.Y}) {
			continue
		}
		found = true
		if basic.SetOf(g.R)[p.P] {
			return false
		}
	}
	return found
}

// wrongTriple tells whether a prediction is between annotated entities and neither it nor its inverse is a gold triple.
func wrongTriple(s *Schema, g DocTriples, p Pred) bool {
	want := map[Triple]bool{}
	for _, t := range g.Triples {
		want[t] = true
	}
	for _, q := range CloseInverses([]Pred{p}, s) {
		if _, ok := goldTriple(q, want, g.Entities); ok {
			return false
		}
	}
	return len(matching(p.S, g.Entities)) > 0 && len(matching(p.O, g.Entities)) > 0
}

// sourceText is a document as the judge reads it.
func sourceText(d *Doc) string {
	if d.Kind != "transcript" {
		return d.Text
	}
	lines := make([]string, len(d.Turns))
	for i, t := range d.Turns {
		lines[i] = t["speaker"] + ": " + t["text"]
	}
	return strings.Join(lines, "\n")
}

// samples are the false positives and all asserted predictions, each shuffled.
func (a *auditSet) samples(r *recorded, seed int) (wrong, all []docPred, err error) {
	for _, d := range a.docs {
		ps, ok := r.Predictions[d.ID]
		if !ok {
			return nil, nil, fmt.Errorf("document %s of the sample is not in the results file", d.ID)
		}
		for _, p := range ps {
			if p.Status != "asserted" {
				continue
			}
			all = append(all, docPred{d.ID, p})
			if a.wrong(d.ID, p) {
				wrong = append(wrong, docPred{d.ID, p})
			}
		}
	}
	rng := seeded.New(uint64(seed))
	seeded.Shuffle(rng, wrong)
	seeded.Shuffle(rng, all)
	return wrong, all, nil
}

// firstOf is the first name of a list, or nothing.
func firstOf(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return xs[0]
}

// judgeAll asks the judge about each prediction with its evidence, a few at a time, and counts the entailed ones.
func judgeAll(ctx context.Context, j extraction.Judge, sch *Schema, ps []docPred, verdict string,
	evidence func(docPred) string) ([]M, int, error) {
	label := map[string]string{}
	for _, r := range sch.Relations {
		label[r.ID] = r.Label
	}
	rows, errs := make([]M, len(ps)), make([]error, len(ps))
	slots := make(chan struct{}, auditWorkers)
	var wg sync.WaitGroup
	for i, x := range ps {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			s, o := firstOf(x.p.S), firstOf(x.p.O)
			f := &extraction.RawFact{Subject: s, Predicate: label[x.p.P], Object: o, HasObject: true,
				Status: "asserted"}
			ok, why, err := j.JudgeEntailment(ctx, f, evidence(x))
			errs[i] = err
			rows[i] = M{"doc": x.doc, "fact": []string{s, label[x.p.P], o}, verdict: ok, "reason": why}
		}()
	}
	wg.Wait()
	n := 0
	for i, r := range rows {
		if errs[i] != nil {
			return nil, 0, errs[i]
		}
		if r[verdict] == true {
			n++
		}
	}
	return rows, n, nil
}

// Audit judges n false positives and n cited pieces of evidence of a full results file, and writes the verdicts to
// outDir and, with the cited text, to fullDir.
func Audit(ctx context.Context, file string, j extraction.Judge, n, seed int, outDir, fullDir string) (M, string,
	error) {
	raw, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return nil, "", err
	}
	var r recorded
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, "", err
	}
	if len(r.Predictions) == 0 {
		return nil, "", fmt.Errorf("%s holds no predictions: use the record under runs/bench-full", file)
	}
	set, err := loadAudit(ctx, &r)
	if err != nil {
		return nil, "", err
	}
	wrong, all, err := set.samples(&r, seed)
	if err != nil {
		return nil, "", err
	}
	text := map[string]string{}
	for _, d := range set.docs {
		text[d.ID] = sourceText(d)
	}
	fp, supported, err := judgeAll(ctx, j, set.schema, wrong[:min(n, len(wrong))], "supported_by_source",
		func(x docPred) string { return "(the whole source document)\n" + text[x.doc] })
	if err != nil {
		return nil, "", err
	}
	cited := func(x docPred) string { return extraction.EvidenceText(x.p.Quote, x.p.Context) }
	picked := all[:min(n, len(all))]
	ev, entailed, err := judgeAll(ctx, j, set.schema, picked, "entailed_by_cited_evidence", cited)
	if err != nil {
		return nil, "", err
	}
	res := M{"benchmark": r.Benchmark, "setting": r.Setting, "split": r.Split, "judge_model": j.JudgeModel(),
		"false_positives": M{"population": len(wrong), "judged": len(fp), "supported_by_source": supported, "rows": fp},
		"evidence": M{"population": len(all), "judged": len(ev), "entailed_by_cited_evidence": entailed,
			"rows": ev}}
	name := strings.TrimSuffix(filepath.Base(file), ".json") + "-audit.json"
	path := filepath.Join(outDir, name)
	if err := Dump(path, res); err != nil {
		return nil, "", err
	}
	for i, x := range picked {
		ev[i]["evidence"], ev[i]["confidence"] = cited(x), x.p.Confidence
	}
	return res, path, Dump(filepath.Join(fullDir, name), res)
}
