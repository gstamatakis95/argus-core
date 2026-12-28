// LoCoMo on a made-up conversation: which questions count, how untidy evidence is read and what is found.

package public

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
)

// TestLoCoMo leaves out questions without an answer or without turns, and finds the turns of the others.
func TestLoCoMo(t *testing.T) {
	ctx := context.Background()
	env, err := pipeline.OpenEnv(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer env.Close()
	res, err := runLoCoMo(ctx, env, nil, Options{N: -1, Log: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	head := res["headline"].(M)
	if head["questions"] != 3 {
		t.Errorf("questions %v, want 3", head["questions"])
	}
	if got := head["first_5"].(M); got["turns_found"] != 1.0 || got["all_found"] != 1.0 {
		t.Errorf("first five: %v, want every turn", got)
	}
	if len(res["scores"].(M)) != 2 {
		t.Errorf("kinds %v, want two", res["scores"])
	}
}

// TestLoCoMoScore counts part of the turns as part, and only results of the right document.
func TestLoCoMoScore(t *testing.T) {
	s := &locomoScore{}
	need := map[[2]string]bool{{"a", "Ines: hi"}: true, {"b", "Tom: hello"}: true}
	s.add(need, []M{{"doc_id": "a", "text": "Ines: hi\nTom: hello"}})
	got := s.json()["first_5"].(M)
	if got["turns_found"] != 0.5 || got["all_found"] != 0.0 || got["tokens"] != 5.0 {
		t.Errorf("score %v", got)
	}
}
