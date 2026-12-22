// The valid-time evaluation against the recorded result of the Python version, with the rules reading the snippets.

package evals

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
)

// TestValidTimeMatchesPython scores both sets and compares every count and row.
func TestValidTimeMatchesPython(t *testing.T) {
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
	var results []M
	for i, set := range []string{"natural", "plain"} {
		res, err := RunValidTime(ctx, pe, rules(), set, quiet)
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, res)
		got, err := roundTrip(res)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"set", "cases", "statements", "scored", "missing", "readers"} {
			if !reflect.DeepEqual(got[k], want[i][k]) {
				t.Errorf("%s %s: %v, Python %v", set, k, got[k], want[i][k])
			}
		}
		rows, wantRows := got["rows"].([]any), want[i]["rows"].([]any)
		for j := range min(len(rows), len(wantRows)) {
			if !reflect.DeepEqual(rows[j], wantRows[j]) {
				t.Errorf("%s row %d:\n%v, Python\n%v", set, j, rows[j], wantRows[j])
			}
		}
	}
	if md := ValidTimeMarkdown(results); !strings.Contains(md, "| natural | 40 of 43 | rules | 57.5% (23) |") {
		t.Error(md)
	}
	if _, err := RunValidTime(ctx, pe, rules(), "nope", quiet); err == nil {
		t.Error("an unknown set ran")
	}
}
