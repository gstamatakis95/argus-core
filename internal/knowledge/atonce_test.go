// Tests of merges and undos that start at the same moment. Without turns both of two succeed on Postgres, and leave
// entities that are gone for good or a graph that nobody made.

package knowledge

import (
	"sync"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// atOnce runs two functions at the same moment and returns how many succeeded.
func atOnce(fn func(i int) error) int {
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { errs[i] = fn(i) })
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	return ok
}

// TestAMergeIsTakenBackOnce takes one merge back twice at once: one is told it was too late, and the world
// is as it was.
func TestAMergeIsTakenBackOnce(t *testing.T) {
	for round := range 8 {
		e := accounts(t, "Acme Inc", "Acme")
		f1 := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01", to: "2024-03-01",
			status: "superseded"})
		f2 := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-02-01"})
		for _, id := range []string{f1, f2} {
			must(e.k.AddEvidence(e.ctx, "assertion", id, Span{DocID: e.doc("2024-02-01"), Start: 5000, End: 5010,
				Quote: "shared"}))
		}
		base := e.world()
		mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
		ok := atOnce(func(int) error {
			_, _, err := e.k.UndoMerge(e.ctx, mid, "rev")
			return err
		})
		ops := 0
		for _, o := range must(e.k.st.Rows(e.ctx, Oplog, store.Query{})) {
			if store.Str(store.Map(o, "op"), "op") == "unmerge_entities" {
				ops++
			}
		}
		if ok != 1 || ops != 1 || e.world() != base {
			t.Fatalf("round %d: %d undos succeeded, %d in the log, the world is as before: %v", round, ok, ops,
				e.world() == base)
		}
	}
}

// TestAPairIsMergedOnce merges a pair at once, both ways and twice the same way: one merge is made, one entity is left.
func TestAPairIsMergedOnce(t *testing.T) {
	for round := range 16 {
		e := accounts(t, "Acme Inc", "Acme")
		e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01"})
		a, b := e.ids["Acme Inc"], e.ids["Acme"]
		atOnce(func(i int) error {
			src, dst := a, b
			if round%2 == 0 && i == 1 {
				src, dst = b, a
			}
			_, err := e.k.merge(e.ctx, src, dst, "agent", "x", nil)
			return err
		})
		active := 0
		for _, id := range []string{a, b} {
			if store.Str(e.row(Entities, id), "status") == "active" {
				active++
			}
		}
		applied := must(e.k.rows(e.ctx, EntityMerges, expr.Eq("status", "applied")))
		if active != 1 || len(applied) != 1 {
			t.Fatalf("round %d: %d entities are active and %d merges were made", round, active, len(applied))
		}
	}
}
