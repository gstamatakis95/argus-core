// Tests of the reader that hands out what was written down before.

package extraction

import (
	"context"
	"testing"
)

// TestKeptReader hands out only the facts that a chunk says, and reads the longest name at each place.
func TestKeptReader(t *testing.T) {
	r := &keptReader{Heuristic: NewHeuristic(), kept: Kept{
		Names: map[string]string{"Artemis I": "mission", "Artemis II": "mission"},
		Facts: []RawFact{{Subject: "Artemis II", Quote: "flies in 2023"}, {Subject: "Artemis I", Quote: "not in here"}},
	}}
	got, err := r.Extract(context.Background(), Chunk{Text: "Près de Artemis II, which flies in 2023."}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Facts) != 1 || got.Facts[0].Start != 26 || got.Facts[0].End != 39 {
		t.Errorf("facts: %+v", got.Facts)
	}
	if len(got.Mentions) != 1 || got.Mentions[0].Text != "Artemis II" {
		t.Errorf("mentions: %+v", got.Mentions)
	}
}
