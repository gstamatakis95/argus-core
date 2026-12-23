// Tests of reading the gate shapes of every suite.

package evals

import "testing"

// TestGates reads one gate of each shape, and one that was not measured.
func TestGates(t *testing.T) {
	got := Gates(M{"gates": []any{
		M{"id": "A4", "gate": "ece", "value": 0.06, "threshold": "<= 0.05", "passed": false},
		M{"gate": "T3 violations", "kind": "hard", "metric": "violations_e2e", "value": 0.0, "op": "<=",
			"threshold": 0.0, "passed": true},
		M{"metric": "ece", "op": "<=", "threshold": 0.05, "value": 0.07, "pass": false},
		M{"id": "A9", "gate": "speed", "value": nil, "passed": true, "left_out": true},
	}})
	want := []Gate{
		{ID: "A4", Metric: "ece", Value: 0.06, Threshold: 0.05, Op: "<="},
		{ID: "T3 violations", Metric: "violations_e2e", Op: "<=", Hard: true, Passed: true},
		{ID: "ece", Metric: "ece", Value: 0.07, Threshold: 0.05, Op: "<="},
		{ID: "A9", Metric: "speed", NoValue: true, LeftOut: true},
	}
	if len(got) != len(want) {
		t.Fatalf("%d gates, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("gate %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}
