// Tests of which corrections go into the extraction prompt.

package extraction

import (
	"fmt"
	"testing"
)

// TestExamplesAreSpreadOverProperties checks that a prompt of a few examples covers every property.
func TestExamplesAreSpreadOverProperties(t *testing.T) {
	var payloads []map[string]any
	for i := range 10 {
		payloads = append(payloads, map[string]any{"property": "a", "quote": fmt.Sprintf("a%d", i)})
	}
	payloads = append(payloads, map[string]any{"property": "b", "quote": "b0"},
		map[string]any{"property": "c", "quote": "c0"})
	picked := pickExamples(payloads, 6)
	props := map[any]bool{}
	for _, p := range picked {
		props[p["property"]] = true
	}
	if len(picked) != 6 || len(props) != 3 || picked[0]["quote"] != "a9" {
		t.Fatalf("picked %v", picked)
	}
}
