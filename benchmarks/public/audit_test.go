// The audit of a recorded run on the fixtures, with a stand-in for the judge.

package public

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// kindJudge accepts what it is shown the whole source of and rejects the rest.
type kindJudge struct{ asked atomic.Int32 }

// JudgeModel names the judge.
func (*kindJudge) JudgeModel() string { return "stand-in" }

// JudgeEntailment gives the verdict.
func (j *kindJudge) JudgeEntailment(_ context.Context, f *extraction.RawFact, evidence string) (bool, string, error) {
	j.asked.Add(1)
	return strings.HasPrefix(evidence, "(the whole source document)\n") && f.Predicate != "", "seen", nil
}

// recordRun writes a results file whose first document has one right prediction, one wrong, one denied and one about
// somebody who is not annotated.
func recordRun(t *testing.T, file string) M {
	t.Helper()
	docs, gold, err := LoadDialogRE(context.Background(), "dev", 2, 13, true)
	if err != nil {
		t.Fatal(err)
	}
	g := gold[0].Pairs[0]
	other := ""
	for _, r := range DialogRESchema().Relations {
		if !basic.SetOf(g.R)[r.ID] {
			other = r.ID
		}
	}
	pred := func(p, status, o string) Pred {
		return Pred{S: []string{g.X}, P: p, O: []string{o}, Status: status, Quote: "said so"}
	}
	preds := Preds{}
	for _, d := range docs {
		preds[d.ID] = []Pred{}
	}
	preds[gold[0].ID] = []Pred{pred(g.R[0], "asserted", g.Y), pred(other, "asserted", g.Y),
		pred(other, "negated", g.Y), pred(other, "asserted", "nobody in particular")}
	run := M{"benchmark": "dialogre", "split": "dev", "setting": "standard", "seed": 13, "predictions": preds}
	if err := Dump(file, run); err != nil {
		t.Fatal(err)
	}
	return run
}

// TestAudit judges a wrong relation between an annotated pair as a false positive, leaves out what is right, denied or
// not annotated, and refuses a file without predictions.
func TestAudit(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	file := filepath.Join(dir, "dialogre-standard-dev-model.json")
	run := recordRun(t, file)
	j := &kindJudge{}
	res, path, err := Audit(ctx, file, j, 25, 13, filepath.Join(dir, "out"), filepath.Join(dir, "full"))
	if err != nil {
		t.Fatal(err)
	}
	fp, ev := res["false_positives"].(M), res["evidence"].(M)
	if fp["population"] != 1 || fp["supported_by_source"] != 1 || ev["judged"] != 3 ||
		ev["entailed_by_cited_evidence"] != 0 || j.asked.Load() != 4 {
		t.Errorf("false positives %v, evidence %v", fp, ev)
	}
	public, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	full, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "full", filepath.Base(path))))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(public), "said so") || !strings.Contains(string(full), "said so") {
		t.Error("the cited text belongs in the full record only")
	}
	delete(run, "predictions")
	if err := Dump(file, run); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Audit(ctx, file, j, 25, 13, dir, dir); err == nil {
		t.Error("a file without predictions was audited")
	}
}
