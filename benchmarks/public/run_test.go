// Every benchmark end to end through the pipeline with the heuristic backend, on the fixtures.

package public

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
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

// refused is a backend that reads as the rules do and could not use one answer for each document.
type refused struct {
	*extraction.Heuristic
	n atomic.Int32
}

// Prepare counts a document.
func (r *refused) Prepare(ctx context.Context, chunks []extraction.Chunk) map[string]any {
	r.n.Add(1)
	return r.Heuristic.Prepare(ctx, chunks)
}

// Failures lists the answers it could not use.
func (r *refused) Failures() []map[string]any {
	out := make([]map[string]any, r.n.Load())
	for i := range out {
		out[i] = map[string]any{"step": "extract", "stop_reason": "refusal"}
	}
	return out
}

// TestUnusableAnswersArePublished counts what one backend, shared by every document, could not use during the run only.
func TestUnusableAnswersArePublished(t *testing.T) {
	ctx := context.Background()
	env, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer env.Close()
	be, dir := &refused{Heuristic: extraction.NewHeuristic()}, t.TempDir()
	be.n.Store(5)
	res, _, err := Run(ctx, env, "dialogre", func() extraction.Backend { return be }, "model",
		Options{Split: "dev", N: 2, Seed: 13}, dir, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if n := int(be.n.Load()) - 5; n == 0 || res["failure_count"] != n || len(res["failures"].([]map[string]any)) != n {
		t.Fatalf("%v failures of %d: %v", res["failure_count"], n, res["failures"])
	}
}
