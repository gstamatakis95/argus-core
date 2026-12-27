// The labelled-set evaluation (the alignment benchmark): the same numbers as the first version on the same demo
// ontologies, and the floors of tests/test_align.py.

package align

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// evalAll runs the evaluation over both demo domains.
func evalAll(t *testing.T) (map[string]Metrics, Metrics) {
	t.Helper()
	ix := index(t)
	var all []EvalRow
	doms := map[string]Metrics{}
	for _, dom := range []string{"saas_support", "insurance_claims"} {
		rows := EvalSlots(demo(t, dom), dom, ix)
		doms[dom] = EvalMetrics(rows)
		all = append(all, rows...)
	}
	return doms, EvalMetrics(all)
}

// TestLabelledSetMatchesTheRecording compares every metric with the first version's run.
func TestLabelledSetMatchesTheRecording(t *testing.T) {
	var want struct {
		Domains map[string]map[string]any `json:"domains"`
		All     map[string]any            `json:"all"`
	}
	b, err := os.ReadFile("testdata/eval.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	doms, all := evalAll(t)
	asMap := func(m Metrics) map[string]any {
		b, _ := json.Marshal(m)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out
	}
	if got := asMap(all); !reflect.DeepEqual(got, want.All) {
		t.Errorf("all:\n got %v\nwant %v", got, want.All)
	}
	for d, m := range doms {
		if got := asMap(m); !reflect.DeepEqual(got, want.Domains[d]) {
			t.Errorf("%s:\n got %v\nwant %v", d, got, want.Domains[d])
		}
	}
}

// TestLabelledSetFloors ports test_labelled_set_floors: hit@1 0.80, precision 0.86, recall 0.69, restraint 0.93
// today, against these floors.
func TestLabelledSetFloors(t *testing.T) {
	doms, m := evalAll(t)
	if *m.Hit1 < 0.70 || *m.Hit3 < 0.80 || *m.Precision < 0.80 || *m.Recall < 0.60 || *m.Restraint < 0.85 ||
		*m.ECE > 0.20 {
		t.Errorf("below the floors: %+v", m)
	}
	if *doms["insurance_claims"].Hit1 < 0.70 {
		t.Errorf("held-out domain hit@1 %v", *doms["insurance_claims"].Hit1)
	}
	if *m.Hit1 != 0.8 || *m.Precision != 0.857 || *m.Recall != 0.686 || *m.Restraint != 0.927 {
		t.Errorf("eval-align numbers moved: %+v", m)
	}
}

// TestOnlyCalibrationMissesItsGate checks the gates of the labelled sets, of which the calibration is the known miss.
func TestOnlyCalibrationMissesItsGate(t *testing.T) {
	_, m := evalAll(t)
	failed := []string{}
	for _, g := range Gates(m) {
		if !g.Pass {
			failed = append(failed, g.Metric)
		}
	}
	if !reflect.DeepEqual(failed, []string{"ece"}) {
		t.Errorf("gates failed: %v", failed)
	}
}
