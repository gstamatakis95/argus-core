// Tests of facts whose subject the document never names.

package extraction

import (
	"context"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// stranger reads like the rules, and says of the first fact of every chunk that it is about somebody else.
type stranger struct {
	*Heuristic
}

// Extract reads a chunk.
func (s stranger) Extract(ctx context.Context, ch Chunk, v *SchemaView, dc map[string]any) (*Extraction, error) {
	ex, err := s.Heuristic.Extract(ctx, ch, v, dc)
	if err == nil && len(ex.Facts) > 0 {
		ex.Facts[0].Subject = "Zzyzx Holdings"
	}
	return ex, err
}

// TestAFactAboutAStrangerWaits populates with a reader that names a subject which is in no document. Those facts are
// kept and wait for a person, and the others count.
func TestAFactAboutAStrangerWaits(t *testing.T) {
	fx, docs := loadFixture(t)
	reg, review, ctx := openRegistry(t), knowledge.NewMemReview(), context.Background()
	disc := newDiscovery(docs, reg, review, NewHeuristic(), DefaultParams())
	if _, err := disc.Run(ctx, fx.Train, "", ""); err != nil {
		t.Fatal(err)
	}
	k := openKnowledge(t, reg, review)
	stats, err := newPopulation(docs, reg, k, stranger{NewHeuristic()}, DefaultPopParams()).Run(ctx, fx.Test, "")
	if err != nil {
		t.Fatal(err)
	}
	facts, err := k.AllFacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waiting, counting := 0, 0
	for _, a := range facts {
		doubt := slices.Contains(store.Strings(store.Map(a, "features"), "violations"),
			knowledge.NeverNamed("Zzyzx Holdings"))
		switch st := store.Str(a, "status"); {
		case doubt && st == "pending":
			waiting++
		case doubt:
			t.Errorf("%v is %s", a["id"], st)
		case st == "committed":
			counting++
		}
	}
	if waiting == 0 || counting == 0 || stats["subject_unnamed"].(int) < waiting {
		t.Errorf("%d wait and %d count, stats %v", waiting, counting, stats)
	}
}
