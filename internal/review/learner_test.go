// The learner and the review order (tests/test_active.py, the parts without a service): before any verdict the
// learner repeats the out-of-the-box confidence, rejections of one wording move only that wording, suspects do
// not drag the baseline down, spot checks take every fifth place, examples spread over properties, and the scores.

package review

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// fact is a fact row as the first version's tests build it.
func fact(i int, prop, pred string, conf float64) FactRow {
	return FactRow{ID: fmt.Sprintf("f%03d", i), Features: map[string]any{"backend_conf": conf, "predicate": pred,
		"support": 1.0, "verify_conf": 0.0}, PropertyID: prop, AssertionStatus: "asserted", ClassID: "c1",
		Impact: 0.5}
}

// TestBeforeAnyVerdictTheLearnerRepeatsThePrior ports
// test_before_any_verdict_the_learner_repeats_the_out_of_the_box_confidence.
func TestBeforeAnyVerdictTheLearnerRepeatsThePrior(t *testing.T) {
	var rows []FactRow
	for i, c := range []float64{0.55, 0.7, 0.85, 0.95} {
		rows = append(rows, fact(i, "p1", "has", c))
	}
	model := Fit(nil, rows, nil)
	p, _, v := model.Predict(rows)
	for i, r := range rows {
		if basic.Round(p[i], 4) != basic.Round(priorOf(r.Features), 4) || v[i] <= 0 {
			t.Fatalf("fact %d: p %v prior %v var %v", i, p[i], priorOf(r.Features), v[i])
		}
	}
	w := DefaultWeights()
	w.SpotEvery = 0
	order := acquisition(model, rows, w, 40)
	if order[0].ID != "f000" {
		t.Fatalf("first %s", order[0].ID)
	}
	for i := 1; i < len(order); i++ {
		if order[i].Score > order[i-1].Score {
			t.Fatalf("scores not descending: %+v", order)
		}
	}
}

// TestRejectionsOfOneWordingLowerThatWording ports
// test_rejections_of_one_wording_lower_that_wording_and_leave_the_rest.
func TestRejectionsOfOneWordingLowerThatWording(t *testing.T) {
	var bad, good []FactRow
	for i := range 10 {
		bad = append(bad, fact(i, "p_excl", "exclud", 0.85))
		good = append(good, fact(100+i, "p_carry", "carri", 0.85))
	}
	rows := append(append([]FactRow(nil), bad...), good...)
	before, _, _ := Fit(nil, rows, nil).Predict(rows)
	var lab []Labelled
	for _, r := range bad[:3] {
		lab = append(lab, Labelled{Row: r})
	}
	model := Fit(lab, rows, nil)
	after, _, _ := model.Predict(rows)
	for i := 3; i < 10; i++ {
		if !(after[i] < 0.5 && 0.5 < before[i]) {
			t.Fatalf("fact %d: before %v after %v", i, before[i], after[i])
		}
	}
	for i := 10; i < 20; i++ {
		if math.Abs(after[i]-before[i]) >= 0.08 {
			t.Fatalf("other property moved: %v -> %v", before[i], after[i])
		}
	}
	w := DefaultWeights()
	w.SpotEvery = 0
	top := acquisition(model, append(append([]FactRow(nil), bad[3:]...), good...), w, 40)
	for _, o := range top[:7] {
		if o.ID >= "f010" {
			t.Fatalf("top 7 %+v", top[:7])
		}
	}
	if top[0].Parts["wrong"] <= 0.5 {
		t.Fatalf("wrong %v", top[0].Parts)
	}
	mw, sd := model.Weight("pred:p_excl|exclud")
	_, sd0 := Fit(nil, rows, nil).Weight("pred:p_excl|exclud")
	if mw >= -0.5 || sd >= sd0 {
		t.Fatalf("weight %v sd %v (prior sd %v)", mw, sd, sd0)
	}
}

// TestSuspectsDoNotDragTheBaselineDown ports test_suspects_found_by_the_queue_do_not_drag_the_baseline_down.
func TestSuspectsDoNotDragTheBaselineDown(t *testing.T) {
	var rows []FactRow
	for i := range 200 {
		rows = append(rows, fact(i, fmt.Sprintf("p%d", i%20), fmt.Sprintf("w%d", i%20), 0.85))
	}
	var wrong []Labelled
	spot := map[string]bool{}
	for _, r := range rows[:12] {
		wrong = append(wrong, Labelled{Row: r})
		spot[r.ID] = true
	}
	naive := Fit(wrong, rows, spot)
	aware := Fit(wrong, rows, map[string]bool{})
	var untouched []FactRow
	for i, r := range rows {
		if i%20 >= 12 {
			untouched = append(untouched, r)
		}
	}
	mean := func(l *Learner) float64 {
		p, _, _ := l.Predict(untouched)
		s := 0.0
		for _, x := range p {
			s += x
		}
		return s / float64(len(p))
	}
	pn, pa := mean(naive), mean(aware)
	if !(pa > pn+0.15 && pa > 0.6) {
		t.Fatalf("naive %v aware %v", pn, pa)
	}
}

// TestSpotChecksTakeEveryFifthPlace ports test_spot_checks_take_every_fifth_place_and_form_a_fair_sample.
func TestSpotChecksTakeEveryFifthPlace(t *testing.T) {
	var rows []FactRow
	var ids []string
	for i := range 30 {
		rows = append(rows, fact(i, "p1", "has", 0.5+float64(i)/100))
		ids = append(ids, rows[i].ID)
	}
	order := acquisition(Fit(nil, rows, nil), rows, DefaultWeights(), 20)
	var spots []int
	for k, o := range order[:20] {
		if o.Spot {
			spots = append(spots, k)
		}
	}
	if !slices.Equal(spots, []int{4, 9, 14, 19}) {
		t.Fatalf("spots at %v", spots)
	}
	lot := lottery(ids)
	for _, k := range spots {
		if !slices.Contains(lot[:24], order[k].ID) {
			t.Fatalf("spot %s not from the front of the lottery", order[k].ID)
		}
	}
	got := SpotSample(ids, map[string]bool{lot[0]: true, lot[1]: true, lot[2]: true, lot[7]: true})
	if len(got) != 3 || !got[lot[0]] || !got[lot[1]] || !got[lot[2]] {
		t.Fatalf("spot sample %v", got)
	}
}

// TestWhatAVerdictTeachesIsTheSumOverTheOthers compares what the queue computes over the weights of the model with the
// plain definition over every pair of facts, before and after an answer.
func TestWhatAVerdictTeachesIsTheSumOverTheOthers(t *testing.T) {
	var rows []FactRow
	for i := range 40 {
		rows = append(rows, fact(i, fmt.Sprint("p", i%3), fmt.Sprint("w", i%7), 0.5+float64(i)/100))
	}
	model := Fit(nil, rows, nil)
	x := model.design(rows)
	noise := slices.Repeat([]float64{4}, len(x))
	teach := newLessons(x, model.Cov, noise, 3)
	left, cov := x, teach.cov
	for range 3 {
		for i := range left {
			v, sum := left[i].quad(cov, left[i]), 0.0
			for j := range left {
				if c := left[j].quad(cov, left[i]); j != i {
					sum += c * c
				}
			}
			if want := 1 - math.Exp(-sum/(v+4)/3); math.Abs(teach.learn(i)-want) > 1e-9 {
				t.Fatalf("fact %d of %d teaches %v, want %v", i, len(left), teach.learn(i), want)
			}
		}
		teach.answered(len(left) - 1)
		left = left[:len(left)-1]
	}
}

// TestTheOrderOfManyFactsNeedsLittleMemory orders 4,000 facts, for which one number per pair would take 128 MB.
func TestTheOrderOfManyFactsNeedsLittleMemory(t *testing.T) {
	rows := make([]FactRow, 4000)
	for i := range rows {
		rows[i] = fact(i, fmt.Sprint("p", i%5), "has", 0.7)
	}
	model := Fit(nil, rows, nil)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	acquisition(model, rows, DefaultWeights(), 40)
	runtime.ReadMemStats(&after)
	if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 64 {
		t.Errorf("ordering took %d MB", used)
	}
}

// TestMetrics ports test_metrics.
func TestMetrics(t *testing.T) {
	eq := func(p *float64, v float64) bool { return p != nil && *p == v }
	if !eq(Brier([]float64{1, 0}, []bool{true, false}), 0) || !eq(Brier([]float64{0.5}, []bool{true}), 0.25) {
		t.Fatal("brier")
	}
	if !eq(AUROC([]float64{0.9, 0.8, 0.2}, []bool{true, true, false}), 1) ||
		!eq(AUROC([]float64{0.5, 0.5}, []bool{true, false}), 0.5) {
		t.Fatal("auroc")
	}
	y := []bool{true, true, true, true, true, true, true, true, false, false}
	p := []float64{0.8, 0.8, 0.8, 0.8, 0.8, 0.8, 0.8, 0.8, 0.8, 0.8}
	if !eq(ECE(p, y, 10), 0) {
		t.Fatalf("ece %v", *ECE(p, y, 10))
	}
	if Brier(nil, nil) != nil || AUROC([]float64{0.4}, []bool{true}) != nil {
		t.Fatal("empty scores")
	}
}

// TestTiedPatternsKeepOneOrder checks that groups which taught equally much are listed in the same order every time.
func TestTiedPatternsKeepOneOrder(t *testing.T) {
	var labels []Labelled
	var rows []FactRow
	o := &registry.Ontology{Properties: map[string]*registry.PropertyDef{}}
	a := &Active{groups: map[string]*[2]int{}}
	for i := range 120 {
		prop := fmt.Sprintf("p%02d", i%20)
		o.Properties[prop] = &registry.PropertyDef{ID: prop, Label: prop}
		row := fact(i, prop, "has", 0.9)
		row.ClassID = ""
		rows = append(rows, row)
		labels = append(labels, Labelled{Row: row, Kept: i%2 == 0})
		a.groups["prop:"+prop] = &[2]int{6 * (1 - i%2), 6 * (i % 2)}
	}
	a.model = Fit(labels, rows, nil)
	keys := func() []string {
		var out []string
		for _, p := range a.patterns(&view{o: o}, nil, nil, nil) {
			out = append(out, p.(map[string]any)["key"].(string))
		}
		return out
	}
	first := keys()
	if len(first) != 12 {
		t.Fatalf("patterns %v", first)
	}
	for range 20 {
		if again := keys(); !slices.Equal(first, again) {
			t.Fatalf("%v, then %v", first, again)
		}
	}
}

// TestWeightsOutOfRangeAreRefused checks that settings the score cannot be worked out with are refused at the start,
// and that the edges of the ranges are not.
func TestWeightsOutOfRangeAreRefused(t *testing.T) {
	for _, bad := range []string{"learn_scale=0", "learn_scale=-1", "fix=-0.1", "learn=-1", "risk=-1",
		"impact_floor=1.5", "impact_floor=-0.5", "spot_every=-1"} {
		if _, err := algo.Parse("review_order=:" + bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
		if _, err := algo.Parse("review_order=learned:" + bad); err == nil {
			t.Errorf("learned with %s was accepted", bad)
		}
	}
	const edges = "review_order=:fix=0,learn=0,risk=1,impact_floor=0,learn_scale=0.1,spot_every=0"
	if _, err := algo.Parse(edges); err != nil {
		t.Error(err)
	}
}
