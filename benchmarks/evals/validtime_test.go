// The valid-time evaluation against the recorded result of the first version, with the rules reading the snippets.

package evals

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
)

// TestValidTimeMatchesTheRecording scores both sets and compares every count and row.
func TestValidTimeMatchesTheRecording(t *testing.T) {
	ctx := context.Background()
	pe, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pe.Close()
	raw, err := os.ReadFile("testdata/valid-time-heuristic-expected.json")
	if err != nil {
		t.Fatal(err)
	}
	var want []M
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for i, set := range []string{"natural", "plain"} {
		res, err := RunValidTime(ctx, pe, Rules(), set, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		got, err := Plain(res)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"set", "cases", "statements", "scored", "missing", "readers"} {
			if !reflect.DeepEqual(got[k], want[i][k]) {
				t.Errorf("%s %s: %v, recorded %v", set, k, got[k], want[i][k])
			}
		}
		rows, wantRows := got["rows"].([]any), want[i]["rows"].([]any)
		for j := range min(len(rows), len(wantRows)) {
			if !reflect.DeepEqual(rows[j], wantRows[j]) {
				t.Errorf("%s row %d:\n%v, recorded\n%v", set, j, rows[j], wantRows[j])
			}
		}
	}
	if _, err := RunValidTime(ctx, pe, Rules(), "nope", func(string) {}); err == nil {
		t.Error("an unknown set ran")
	}
}
