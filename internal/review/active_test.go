// Ported service tests of tests/test_active.py: a verdict is taken in, recorded and re-scored without blocking
// anything, and the learner writes nothing when nothing is new. Also the calibrator's floor.

package review

import (
	"math"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// learnerVersions counts the knowledge versions the learner wrote, and all of them.
func (e *env) learnerVersions() (mine, all int) {
	e.t.Helper()
	st := e.k.Store()
	return must(st.Count(e.ctx, store.Versions, expr.Eq("author", learnerAuthor))),
		must(st.Count(e.ctx, store.Versions, nil))
}

// firstLook reads the active queue before any verdict and checks its shape against the classic one.
func (e *env) firstLook() *QueueResult {
	t := e.t
	t.Helper()
	q := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact", Limit: 200}))
	failIf(t, q.Order != "active" || q.Learned["labels"] != 0 || len(q.Items) == 0, "queue %v %v", q.Order, q.Learned)
	first := q.Items[0]
	for _, k := range []string{"fix", "learn", "risk", "wrong", "impact"} {
		_, ok := first.Parts[k]
		failIf(t, !ok, "part %s missing: %v", k, first.Parts)
	}
	failIf(t, first.Learn["p"] < 0 || first.Learn["p"] > 1, "p %v", first.Learn)
	for i := 1; i < len(q.Items); i++ {
		failIf(t, q.Items[i].Score > q.Items[i-1].Score, "scores fall")
	}
	classic := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact", Limit: 200, Order: "classic"}))
	failIf(t, classic.Order != "classic" || classic.Items[0].Learn != nil || classic.Total != q.Total, "classic")
	empty := must(e.r.Overview(e.ctx))
	failIf(t, empty["labels"] != 0 || empty["unchecked"] != q.Total, "empty overview %v %v", empty["labels"],
		empty["unchecked"])

	return q
}

// TestAVerdictIsTakenInRecordedAndRescored ports
// test_a_verdict_is_taken_in_recorded_and_rescored_without_blocking_anything.
func TestAVerdictIsTakenInRecordedAndRescored(t *testing.T) {
	e := newEnv(t)
	e.world()
	q := e.firstLook()
	first := q.Items[0]
	mine0, before := e.learnerVersions()
	said := first.Learn["p"]
	must(e.r.Tag(e.ctx, "fact", first.ID, "REJECTED", "Tom"))
	q2 := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact", Limit: 200}))
	failIf(t, q2.Learned["labels"] != 1 || q2.Total != q.Total-1, "after a verdict %v %d", q2.Learned, q2.Total)
	for _, it := range q2.Items {
		failIf(t, it.ID == first.ID, "the rejected fact left the queue")
	}
	ev := must(e.r.Store().Rows(e.ctx, learnEvents, store.Query{}))
	failIf(t, len(ev) != 1 || store.Str(ev[0], "fact_id") != first.ID || store.Bool(ev[0], "label") ||
		store.Str(ev[0], "verdict") != "rejected" || store.Str(ev[0], "reviewer") != "Tom", "event %v", ev)
	failIf(t, math.Abs(store.Float(ev[0], "p")-said) > 1e-3 || store.Float(ev[0], "n_before") != 0,
		"what it believed before the verdict: %v vs %v", ev[0], said)
	d := must(e.r.Overview(e.ctx))
	failIf(t, d["labels"] != 1 || d["wrong"] != 1, "overview %v %v", d["labels"], d["wrong"])
	last := d["last"].(map[string]any)
	failIf(t, last["because"].(*factBrief).ID != first.ID || toInt(last["verdicts"]) != 1, "last %v", last)
	mine, all := e.learnerVersions()
	failIf(t, mine-mine0 != toInt(last["moved"]) || all <= before, "versions by the learner %d, moved %v", mine-mine0,
		last["moved"])
	live := must(e.k.Store().Count(e.ctx, knowledge.Assertions, expr.In("status", knowledge.LiveFactStates...)))
	failIf(t, live < q2.Total, "facts stay live")

	second := q2.Items[0]
	must(e.r.Tag(e.ctx, "fact", second.ID, "ACCEPTED", "Tom"))
	failIf(t, must(e.r.Overview(e.ctx))["labels"] != 2, "two labels")
	a := e.row(second.ID)
	failIf(t, store.Float(a, "confidence") != 1 || !store.Bool(a, "locked"), "an accepted fact keeps 1.0: %v", a)
	_, n := e.learnerVersions()
	must(e.r.WorkQueue(e.ctx, QueueQuery{}))
	must(e.r.Overview(e.ctx))
	_, n2 := e.learnerVersions()
	failIf(t, n2 != n || len(must(e.r.Store().Rows(e.ctx, learnEvents, store.Query{}))) != 2,
		"nothing new writes nothing: %d then %d", n, n2)
}

// TestLookingAtThePastNeverWrites ports test_looking_at_the_past_never_writes.
func TestLookingAtThePastNeverWrites(t *testing.T) {
	e := newEnv(t)
	e.world()
	first := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact"})).Items[0]
	must(e.r.Tag(e.ctx, "fact", first.ID, "REJECTED", "Tom"))
	past := store.WithView(e.ctx, bitemporal.Point{ValidAt: "2026-05-02"})
	r := must(e.r.WorkQueue(past, QueueQuery{Kind: "fact"}))
	failIf(t, r.Order != "classic", "the past is in the classic order: %s", r.Order)
	failIf(t, len(must(e.r.Store().Rows(e.ctx, learnEvents, store.Query{}))) != 0, "the past writes no event")
	failIf(t, must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact"})).Learned["labels"] != 1,
		"the next look at the present takes the verdict in")
}

// TestTheCalibratorNeedsFifteenVerdicts checks Calibrate leaves the weights alone under the floor.
func TestTheCalibratorNeedsFifteenVerdicts(t *testing.T) {
	e := newEnv(t)
	e.world()
	res := must(e.r.Calibrate(e.ctx))
	failIf(t, res["fitted"] != false, "not fitted: %v", res)
}

// TestTheCalibratorIsKeptWhereExtractionReadsIt fits on sixteen decided items and finds the weights in the
// knowledge store.
func TestTheCalibratorIsKeptWhereExtractionReadsIt(t *testing.T) {
	e := newEnv(t)
	for i, id := range e.world() {
		status := []string{"accepted", "accepted", "rejected"}[i%3]
		must(e.r.Store().Insert(e.ctx, Items, store.Row{"id": "rev_" + id, "kind": "assertion", "target_id": id,
			"payload": map[string]any{}, "status": status, "created_at": "2026-05-01T00:00:00+00:00"}))
	}
	res := must(e.r.Calibrate(e.ctx))
	kept, _ := must(e.k.Store().KVGet(e.ctx, "calibrator", nil)).([]any)
	failIf(t, res["fitted"] != true || res["verdicts"] != 16, "fitted: %v", res)
	failIf(t, len(kept) != len(res["weights"].([]float64)), "the knowledge store holds %v", kept)
}

// toInt reads a JSON-ish number.
func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return -1
}
