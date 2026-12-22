// Every benchmark end to end through the pipeline with the heuristic backend, on the fixtures.

package public

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
)

// TestRunHeuristic runs each benchmark, checks the result files and that the committed copy quotes no text.
func TestRunHeuristic(t *testing.T) {
	ctx := context.Background()
	env, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer env.Close()
	dir := t.TempDir()
	for _, b := range Benchmarks {
		o := Options{Split: "dev", N: b.DefaultN["dev"], Seed: 13, Log: func(s string) { t.Log(s) }}
		res, path, err := Run(ctx, env, b.Name, HeuristicFactory, "heuristic", o, filepath.Join(dir, "out"),
			filepath.Join(dir, "full"), "")
		if b.Name == "llms4ol" {
			if err == nil {
				t.Error("llms4ol needs a backend that proposes parents")
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", b.Name, err)
		}
		if res["headline"] == nil || !strings.HasPrefix(res["backend"].(string), "heuristic") {
			t.Errorf("%s: headline %v, backend %v", b.Name, res["headline"], res["backend"])
		}
		raw, err := os.ReadFile(filepath.Clean(path))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %v", b.Name, res["headline"])
		for _, quoted := range []string{`"predictions": {`, `"induced": {`, `"quote":`, `"sent":`} {
			if strings.Contains(string(raw), quoted) {
				t.Errorf("%s: the slim file keeps %s", b.Name, quoted)
			}
		}
	}
}
