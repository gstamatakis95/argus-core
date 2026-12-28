// Tests of swapping the algorithms of the knowledge passes: another algorithm is picked by name, parameters change
// what the standard one does, and what an algorithm decides is written down the same way for all of them.

package knowledge

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// eager is a set of test algorithms that decide at once: every pair of accounts named Acme is one, the newer fact
// always ended the older, no facts are duplicates and a summary is one sentence.
type eager struct{ k *Knowledge }

// Candidates offers the two Acme accounts.
func (e eager) Candidates(ctx context.Context) ([]*Candidate, error) {
	rows, err := e.k.rows(ctx, Entities, nil)
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for _, r := range rows {
		ids[store.Str(r, "name")] = store.Str(r, "id")
	}
	return []*Candidate{{A: ids["Acme Corp"], B: ids["Acme Corporation"], Score: 1}}, nil
}

// Decision merges.
func (eager) Decision(*Candidate) string { return "merge" }

// Direction keeps the second.
func (eager) Direction(_ context.Context, a, b store.Row) (store.Row, store.Row, error) {
	return a, b, nil
}

// Judge says the older fact ended.
func (eager) Judge(context.Context, FactCard, FactCard) (verdict, error) {
	return verdict{Ended: true, Confidence: 1, Wording: "eager"}, nil
}

// Group finds nothing.
func (eager) Group([]store.Row) [][]store.Row { return nil }

// Name is the author of the summaries.
func (eager) Name() string { return "eager" }

// Write cites the first fact.
func (eager) Write(_ context.Context, _ map[string]any, facts []*SumFact) (Written, error) {
	return Written{Sentences: []Drafted{{Text: "One fact.", FactIDs: []string{facts[0].ID}}, {Text: "No source."}}}, nil
}

// init registers the test algorithms.
func init() {
	none := struct{}{}
	algo.Register(matchers, "test_eager", "", none,
		func(in matcherInput, _ struct{}) (Matcher, error) { return eager{k: in.Knowledge}, nil })
	algo.Register(contradictors, "test_eager", "", none,
		func(modelInput, struct{}) (contradictor, error) { return eager{}, nil })
	algo.Register(groupers, "test_eager", "", none, func(struct{}, struct{}) (grouper, error) { return eager{}, nil })
	algo.Register(writers, "test_eager", "", none, func(modelInput, struct{}) (Writer, error) { return eager{}, nil })
}

// chosen is the environment's context with algorithms chosen in the text form.
func chosen(t *testing.T, e *env, text string) context.Context {
	t.Helper()
	c, err := algo.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return must(kset.WithAlgorithms(e.ctx, c))
}

// TestAnotherAlgorithmForEachPass runs the passes with algorithms of the test's own.
func TestAnotherAlgorithmForEachPass(t *testing.T) {
	e, _, _ := build(t)
	ctx := chosen(t, e, "resolution=test_eager,contradiction=test_eager,dedupe=test_eager,summaries=test_eager")
	standard := must(e.k.Matcher(e.ctx))
	if _, ok := standard.(*Resolver); !ok {
		t.Fatalf("without a choice the matcher is %T", standard)
	}
	if out := must(e.k.Resolve(ctx)); out["merged"] != 1 || out["suggested"] != 0 {
		t.Fatalf("resolution did %v", out)
	}
	m := e.all(EntityMerges)
	failIf(t, len(m) != 1 || store.Str(m[0], "source_id") != e.ids["Acme Corp"], "merges %v", m)
	must(e.k.Contradictions(ctx, nil))
	found := false
	for _, it := range must(e.review.Items(e.ctx, "contradiction")) {
		found = found || it.Payload["detail"] == "eager"
	}
	for _, l := range must(e.k.Links(e.ctx, "", "")) {
		found = found || store.Str(l, "detail") == "eager"
	}
	failIf(t, !found, "no contradiction carries the test algorithm's wording")
	failIf(t, len(must(e.k.FindDuplicates(ctx, nil))) != 0, "the test algorithm finds no duplicates")
	sm := e.k.NewSummaries(ctx, nil)
	must(sm.Refresh(ctx, nil, false))
	row := must(sm.Get(ctx, e.ids["Globex"]))
	failIf(t, store.Str(row, "text") != "One fact." || store.Str(row, "author") != "eager", "summary %v", row)
}

// TestParametersChangeTheStandardMatcher raises the bar for a merge until none passes by its name.
func TestParametersChangeTheStandardMatcher(t *testing.T) {
	e, _, _ := build(t)
	out := must(e.k.Resolve(chosen(t, e, "resolution=:merge_name=2")))
	base, _, _ := build(t)
	was := must(base.k.Resolve(base.ctx))
	failIf(t, out["merged"] >= was["merged"] || out["suggested"] <= was["suggested"],
		"with a higher bar %v, with the standard one %v", out, was)
}

// TestTypoParameters checks both parameters of the near-duplicate grouper.
func TestTypoParameters(t *testing.T) {
	const a, b = "s:northwindco", "s:northwimdco"
	for p, want := range map[nearParams]bool{defaultNearParams(): true, {Typos: false, MinLength: 8}: false,
		{Typos: true, MinLength: 12}: false} {
		if p.near(a, b) != want {
			t.Errorf("%+v: near is %v", p, !want)
		}
	}
}

// TestModelAlgorithmNeedsAModel checks that the model algorithms give way to the plain ones when no model is there.
func TestModelAlgorithmNeedsAModel(t *testing.T) {
	e, _, _ := build(t)
	ctx := chosen(t, e, "contradiction=model:min_confidence=0.9,summaries=model")
	for stage, plain := range map[string]string{"contradiction": "rules", "summaries": "template"} {
		if got := e.k.choice(ctx, stage, plain, "contradict", plain); got.Name != plain || len(got.Params) != 0 {
			t.Errorf("%s runs %v", stage, got)
		}
	}
}
