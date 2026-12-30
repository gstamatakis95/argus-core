// Regression tests of the logic review: merges that can be taken back whole, ends that stay where they were set,
// passes that settle in one run, and a person's word that no agent overwrites.

package knowledge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// raw is a fact written straight to the store.
type raw struct {
	s, p, o, status, from, to string
	locked, negated           bool
}

// put writes a fact straight to the store with one passage of its own as evidence.
func (e *env) put(f raw) string {
	e.t.Helper()
	ov := must(e.k.onto(e.ctx))
	n := len(e.all(Assertions))
	r := store.Row{"subject_id": e.ids[f.s], "property_id": f.p, "object_id": e.ids[f.o],
		"assertion_status": map[bool]string{false: "asserted", true: "negated"}[f.negated], "confidence": 0.9,
		"status": cmp.Or(f.status, "committed"), "valid_from": loose.NilIfBlank(f.from),
		"valid_to":         loose.NilIfBlank(f.to),
		"ontology_version": ov.Version(), "origin": "agent", "locked": f.locked,
		"features": map[string]any{"support": 1}}
	id := must(e.k.insert(e.ctx, Assertions, r))
	must(e.k.AddEvidence(e.ctx, "assertion", id, Span{DocID: e.doc(f.from), Start: n * 100, End: n*100 + 10,
		Quote: fmt.Sprintf("quote %d", n)}))
	return id
}

// write writes a fact as population does.
func (e *env) write(s, p, o, from, to string, negated bool) string {
	e.t.Helper()
	f := FactIn{SubjectID: e.ids[s], PropertyID: p, ObjectID: e.ids[o], ValidFrom: from, ValidTo: to, Confidence: 0.9}
	if negated {
		f.AssertionStatus = "negated"
	}
	return must(e.k.WriteFact(e.ctx, f, WriteStats{}))
}

// span is a fact's period and status in one string.
func (e *env) span(id string) string {
	a := e.row(Assertions, id)
	return fmt.Sprintf("%s..%s %s", store.Str(a, "valid_from"), store.Str(a, "valid_to"), a["status"])
}

// live lists the committed facts of a subject.
func (e *env) live(subject string) []store.Row {
	return must(e.k.rows(e.ctx, Assertions, expr.And(expr.Eq("subject_id", subject), expr.Eq("status", "committed"))))
}

// wantSpan fails unless a fact has the period and status given.
func (e *env) wantSpan(what, id, want string) {
	e.t.Helper()
	if got := e.span(id); got != want {
		e.t.Errorf("%s is %s, want %s", what, got, want)
	}
}

// world is the whole state of the graph that undoing a merge restores.
func (e *env) world() string {
	var parts []string
	for _, r := range e.all(Entities) {
		parts = append(parts, fmt.Sprint("E", r["id"], r["status"], store.Str(r, "merged_into"), aliasesOf(r),
			r["locked"]))
	}
	for _, r := range e.all(Assertions) {
		parts = append(parts, fmt.Sprint("A", r["id"], r["subject_id"], store.Str(r, "object_id"), r["status"],
			store.Str(r, "valid_from"), store.Str(r, "valid_to"), store.Str(r, "merged_into"), r["confidence"],
			store.Map(r, "features")))
	}
	for _, r := range e.all(Evidence) {
		parts = append(parts, fmt.Sprint("V", r["id"], r["target_id"], r["doc_id"], r["start"], r["quote"]))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// undo takes a merge back and fails the test when it cannot.
func (e *env) undo(id string) {
	e.t.Helper()
	if _, _, err := e.k.UndoMerge(e.ctx, id, "rev"); err != nil {
		e.t.Fatal(err)
	}
}

// accounts makes accounts, and the features SSO and API, the plans P0 to P3 and the tools T1 and T2.
func accounts(t *testing.T, names ...string) *env {
	e := newEnv(t, nil)
	for _, n := range names {
		e.entity(n, "c_acc")
	}
	for _, n := range []string{"SSO", "API"} {
		e.entity(n, "c_feature")
	}
	for _, n := range []string{"P0", "P1", "P2", "P3"} {
		e.entity(n, "c_plan")
	}
	for _, n := range []string{"T1", "T2"} {
		e.entity(n, "c_tool")
	}
	return e
}

// TestVetoedPairNeverMeetsInAThirdEntity has two accounts on different plans, each a clear match of a third.
func TestVetoedPairNeverMeetsInAThirdEntity(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme", "Acme Corp")
	for _, n := range []string{"F1", "F2", "F3"} {
		e.entity(n, "c_feature")
		e.put(raw{s: "Acme", p: "p_uses", o: n, from: "2024-01-01"})
	}
	for _, s := range []string{"Acme Inc", "Acme", "Acme Corp"} {
		e.put(raw{s: s, p: "p_int", o: "T1", from: "2024-01-01"})
		e.put(raw{s: s, p: "p_int", o: "T2", from: "2024-01-01"})
	}
	p1 := e.put(raw{s: "Acme Inc", p: "p_sub", o: "P1", from: "2024-01-01"})
	e.put(raw{s: "Acme Corp", p: "p_sub", o: "P2", from: "2024-02-01"})
	st := must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	a, c := must(e.k.Entity(e.ctx, e.ids["Acme Inc"])), must(e.k.Entity(e.ctx, e.ids["Acme Corp"]))
	failIf(t, a["id"] == c["id"], "a vetoed pair ended in one entity: %v", st)
	errIf(t, st["merged"] != 1 || st["suggested"] != 1, "resolution did %v, want one merge and one question", st)
	must(e.k.Contradictions(e.ctx, nil))
	e.wantSpan("the first plan", p1, "2024-01-01.. committed")
	again := must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
	errIf(t, len(again) != 0, "a second run did %v", again)
}

// TestKeptApartHoldsThroughMerges keeps two entities apart and then merges each into another one.
func TestKeptApartHoldsThroughMerges(t *testing.T) {
	e := accounts(t, "Orion", "Orion Ltd", "Vega", "Orion Group")
	must(e.review.AddRule(e.ctx, "cannot_link", map[string]any{"a": textutil.EntityKey("Vega"),
		"b": e.ids["Orion"]}, "rev", ""))
	must(e.k.merge(e.ctx, e.ids["Orion"], e.ids["Orion Ltd"], "agent", "x", nil))
	must(e.k.merge(e.ctx, e.ids["Vega"], e.ids["Orion Group"], "agent", "x", nil))
	for _, c := range must(e.k.NewResolver(defaultResParams()).Candidates(e.ctx)) {
		t.Errorf("kept apart, yet a candidate: %+v", c)
	}
}

// TestUndoMergeTakesFoldsApart merges two accounts that share a fact, with one passage in common.
func TestUndoMergeTakesFoldsApart(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f1 := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01", to: "2024-03-01", status: "superseded"})
	f2 := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-02-01"})
	for _, id := range []string{f1, f2} {
		must(e.k.AddEvidence(e.ctx, "assertion", id, Span{DocID: e.doc("2024-02-01"), Start: 5000, End: 5010,
			Quote: "shared"}))
	}
	base := e.world()
	mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
	failIf(t, len(e.live(e.ids["Acme"])) != 1 || len(e.all(Evidence)) != 3, "the merge folded nothing")
	e.undo(mid)
	failIf(t, e.world() != base, "undo left\n%s\nwant\n%s", e.world(), base)
}

// TestUndoMergesInAnyOrder folds the fact of the first merge into one of the second, then undoes the first alone.
func TestUndoMergesInAnyOrder(t *testing.T) {
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		e := accounts(t, "Alpha", "Beta", "Gamma")
		for _, s := range []string{"Beta", "Alpha", "Gamma"} {
			id := e.put(raw{s: s, p: "p_uses", o: "SSO", from: "2024-01-01"})
			must(e.k.AddEvidence(e.ctx, "assertion", id, Span{DocID: e.doc("2024-01-01"), Start: 5000, End: 5010,
				Quote: "shared"}))
			if s == "Gamma" {
				must(e.k.update(e.ctx, Assertions, expr.Eq("id", id),
					store.Row{"features": map[string]any{"support": 9}}))
			}
		}
		base := e.world()
		var ids []string
		for _, s := range []string{"Alpha", "Gamma"} {
			ids = append(ids, must(e.k.merge(e.ctx, e.ids[s], e.ids["Beta"], "agent", "x", nil)))
		}
		e.undo(ids[order[0]])
		first := e.ids[[]string{"Alpha", "Gamma"}[order[0]]]
		failIf(t, len(e.live(first)) != 1 || len(e.live(e.ids["Beta"])) != 1,
			"after the first undo: %d and %d live facts", len(e.live(first)), len(e.live(e.ids["Beta"])))
		e.undo(ids[order[1]])
		for _, s := range []string{"Alpha", "Beta", "Gamma"} {
			live := e.live(e.ids[s])
			failIf(t, len(live) != 1 || len(must(e.k.EvidenceFor(e.ctx, store.Str(live[0], "id")))) != 2,
				"order %v: %s has %d live facts", order, s, len(live))
		}
		errIf(t, order[0] == 1 && e.world() != base, "newest first left\n%s\nwant\n%s", e.world(), base)
	}
}

// TestUndoMergeKeepsLaterWork undoes a merge after a person changed the surviving fact and a source was deleted.
func TestUndoMergeKeepsLaterWork(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f1 := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-03-01"})
	f2 := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-02-01"})
	mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
	keep, lost := f1, f2
	if store.Str(e.row(Assertions, f1), "status") == "merged" {
		keep, lost = f2, f1
	}
	must(e.k.SetValidity(e.ctx, keep, "2023-01-01", "", "rev", ""))
	gone := e.doc(store.Str(e.row(Assertions, lost), "valid_from"))
	must(e.k.SourcesRemoved(e.ctx, []string{gone}, "gone", "human", "rev", false))
	e.undo(mid)
	e.wantSpan("the fact a person dated", keep, "2023-01-01.. committed")
	errIf(t, store.Str(e.row(Assertions, lost), "status") != "retracted", "a fact without a source came back: %s",
		e.span(lost))
}

// TestUndoMergeAsksAgain brings back a fact that waited for a person, with its question.
func TestUndoMergeAsksAgain(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01", status: "pending"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	must(e.review.AddItem(e.ctx, Item{Kind: "violation", TargetID: f}))
	e.undo(must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil)))
	open := 0
	for _, it := range must(e.review.Items(e.ctx, "violation")) {
		if it.TargetID == f && it.Status == "open" {
			open++
		}
	}
	failIf(t, open != 1 || store.Str(e.row(Assertions, f), "status") != "pending", "%d open questions, %s", open,
		e.span(f))
}

// TestRetimeKeepsEndsSetOnPurpose moves a neighbour of values whose ends were stated or came from a denial.
func TestRetimeKeepsEndsSetOnPurpose(t *testing.T) {
	for _, denied := range []bool{false, true} {
		e := accounts(t, "Acme")
		p0 := e.write("Acme", "p_sub", "P0", "2023-01-01", "", false)
		p1 := e.write("Acme", "p_sub", "P1", "2024-01-01", map[bool]string{false: "2024-06-01"}[denied], false)
		if denied {
			e.write("Acme", "p_sub", "P1", "2024-06-01", "", true)
		}
		e.wantSpan("P1", p1, "2024-01-01..2024-06-01 superseded")
		must(e.k.SetValidity(e.ctx, p0, "2022-06-01", "2024-01-01", "rev", ""))
		e.wantSpan("P1 after its neighbour moved", p1, "2024-01-01..2024-06-01 superseded")
	}
}

// TestRetimeFollowsNeighbours moves ends that came from the next value, also one written before sources were recorded.
func TestRetimeFollowsNeighbours(t *testing.T) {
	e := accounts(t, "Acme", "Old")
	p0 := e.write("Acme", "p_sub", "P0", "2023-01-01", "2024-03-01", false)
	p1 := e.write("Acme", "p_sub", "P1", "2024-01-01", "", false)
	e.wantSpan("P0", p0, "2023-01-01..2024-01-01 superseded")
	must(e.k.SetValidity(e.ctx, p1, "2024-02-01", "", "rev", ""))
	e.wantSpan("P0 after P1 moved", p0, "2023-01-01..2024-02-01 superseded")
	must(e.k.SetValidity(e.ctx, p1, "2024-05-01", "", "rev", ""))
	e.wantSpan("P0 after P1 moved past its stated end", p0, "2023-01-01..2024-03-01 superseded")
	o0 := e.put(raw{s: "Old", p: "p_sub", o: "P0", from: "2023-01-01", to: "2024-01-01", status: "superseded"})
	ox := e.put(raw{s: "Old", p: "p_sub", o: "P2", from: "2021-01-01", to: "2021-06-01", status: "superseded"})
	o1 := e.put(raw{s: "Old", p: "p_sub", o: "P1", from: "2024-01-01"})
	must(e.k.SetValidity(e.ctx, o1, "2024-02-01", "", "rev", ""))
	e.wantSpan("an old end that followed P1", o0, "2023-01-01..2024-02-01 superseded")
	e.wantSpan("an old end of its own", ox, "2021-01-01..2021-06-01 superseded")
}

// TestAcceptedValueTakesItsPlace accepts values before, on and after the start of the value that holds.
func TestAcceptedValueTakesItsPlace(t *testing.T) {
	for _, c := range []struct{ from, accepted, current string }{
		{"2020-01-01", "2020-01-01..2024-01-01 superseded", "2024-01-01.. committed"},
		{"2024-01-01", "2024-01-01.. committed", "2024-01-01..2024-01-01 superseded"},
		{"2024-05-01", "2024-05-01.. committed", "2024-01-01..2024-05-01 superseded"},
	} {
		for _, edited := range []bool{false, true} {
			e := accounts(t, "Acme")
			cur := e.put(raw{s: "Acme", p: "p_sub", o: "P2", from: "2024-01-01", locked: true})
			id := e.put(raw{s: "Acme", p: "p_sub", o: "P1", from: c.from, status: "pending"})
			if edited {
				id = must(e.k.EditFact(e.ctx, id, FactEdit{ObjectID: e.ids["P3"]}, "rev", ""))
			} else if err := e.k.AcceptFact(e.ctx, id, "rev", ""); err != nil {
				t.Fatal(err)
			}
			e.wantSpan("the accepted value", id, c.accepted)
			e.wantSpan("the value that held", cur, c.current)
		}
	}
}

// TestAnAcceptedPastValueLeavesTheCurrentOne accepts and corrects values that are over and have no known start, next to
// an undated one that holds from today.
func TestAnAcceptedPastValueLeavesTheCurrentOne(t *testing.T) {
	today := store.Now()[:10]
	for _, c := range []struct{ to, accepted, current string }{
		{"2023-06-01", "..2023-06-01 superseded", "2024-01-01.. committed"},
		{"2024-06-01", "..2024-06-01 superseded", "2024-01-01.. committed"},
		{today, ".." + today + " superseded", "2024-01-01.. committed"},
		{"", ".. committed", "2024-01-01.." + today + " superseded"},
	} {
		for _, edited := range []bool{false, true} {
			e := accounts(t, "Acme")
			cur := e.put(raw{s: "Acme", p: "p_sub", o: "P2", from: "2024-01-01", locked: true})
			id := e.put(raw{s: "Acme", p: "p_sub", o: "P1", to: c.to, status: "pending"})
			if edited {
				id = must(e.k.EditFact(e.ctx, id, FactEdit{ObjectID: e.ids["P3"]}, "rev", ""))
			} else if err := e.k.AcceptFact(e.ctx, id, "rev", ""); err != nil {
				t.Fatal(err)
			}
			e.wantSpan("the accepted value", id, c.accepted)
			e.wantSpan("the value that held", cur, c.current)
		}
	}
}

// TestACorrectedStatusIsLearnedPerPolarity corrects the status of a fact and looks at which wording the rule is about:
// the one with its polarity, or the predicate of a fact from before the two were told apart.
func TestACorrectedStatusIsLearnedPerPolarity(t *testing.T) {
	for want, feats := range map[string]map[string]any{
		"not use": {"predicate": "use", "wording": "not use"},
		"use":     {"predicate": "use"},
	} {
		e := accounts(t, "Acme")
		id := e.put(raw{s: "Acme", p: "p_uses", o: "SSO"})
		must(e.k.update(e.ctx, Assertions, expr.Eq("id", id), store.Row{"features": feats}))
		must(e.k.EditFact(e.ctx, id, FactEdit{AssertionStatus: "negated"}, "rev", ""))
		var got []any
		for _, r := range must(e.k.review.ActiveRules(e.ctx, "predicate_status")) {
			got = append(got, r.Payload["predicate"])
		}
		failIf(t, len(got) != 1 || got[0] != want, "the rule is about %v, want %q", got, want)
	}
}

// TestUndoMergeTakesLaterFoldsApart merges two accounts whose facts have periods that do not touch, widens one so that
// the duplicate pass folds them, and undoes the merge.
func TestUndoMergeTakesLaterFoldsApart(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f1 := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01"})
	f2 := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2022-01-01", to: "2022-06-01", status: "superseded"})
	mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
	failIf(t, must(e.k.st.Count(e.ctx, factFolds, nil)) != 0, "the merge folded facts that do not touch")
	must(e.k.update(e.ctx, Assertions, expr.Eq("id", f1), store.Row{"valid_from": "2022-03-01"}))
	n, _ := must2(e.k.MergeDuplicates(e.ctx, nil, ""))
	failIf(t, n != 1 || must(e.k.st.Count(e.ctx, factFolds, nil)) != 1, "%d facts folded", n)
	e.undo(mid)
	e.wantSpan("the source's fact", f1, "2022-03-01.. committed")
	e.wantSpan("the target's fact", f2, "2022-01-01..2022-06-01 superseded")
	for name, f := range map[string]string{"Acme Inc": f1, "Acme": f2} {
		failIf(t, store.Str(e.row(Assertions, f), "subject_id") != e.ids[name] ||
			len(must(e.k.EvidenceFor(e.ctx, f))) != 1, "%s: %v", name, e.row(Assertions, f))
	}
}

// failsAt is a review that fails to close the questions of one fact.
type failsAt struct {
	Review
	at string
}

// SupersedeOpen closes the questions about a fact.
func (r failsAt) SupersedeOpen(ctx context.Context, id string) error {
	if id == r.at {
		return errors.New("boom")
	}
	return r.Review.SupersedeOpen(ctx, id)
}

// TestEachGroupOfDuplicatesFoldsOnItsOwn keeps the first fold of a pass when a later one fails, and takes back a whole
// entity merge when one of its folds does.
func TestEachGroupOfDuplicatesFoldsOnItsOwn(t *testing.T) {
	e := accounts(t, "Alpha", "Beta")
	e.put(raw{s: "Alpha", p: "p_uses", o: "SSO", from: "2024-01-01"})
	first := e.put(raw{s: "Alpha", p: "p_uses", o: "SSO", from: "2024-01-01"})
	e.put(raw{s: "Beta", p: "p_uses", o: "SSO", from: "2024-01-01"})
	last := e.put(raw{s: "Beta", p: "p_uses", o: "SSO", from: "2024-01-01"})
	real := e.k.review
	e.k.review = failsAt{real, last}
	n, folds, err := e.k.MergeDuplicates(e.ctx, nil, "")
	failIf(t, err == nil || n != 1 || len(folds) != 1, "%d folded, %v", n, err)
	failIf(t, store.Str(e.row(Assertions, first), "status") != "merged" ||
		store.Str(e.row(Assertions, last), "status") != "committed", "%s and %s", e.span(first), e.span(last))
	_, err = e.k.merge(e.ctx, e.ids["Alpha"], e.ids["Beta"], "agent", "x", nil)
	failIf(t, err == nil || store.Str(e.row(Entities, e.ids["Alpha"]), "status") != "active", "half a merge: %v", err)
	e.k.review = real
	n, _ = must2(e.k.MergeDuplicates(e.ctx, nil, ""))
	failIf(t, n != 1, "the next pass folded %d", n)
}

// TestMergeOfAMergedEntity repeats a merge and tries to merge a source that went somewhere else.
func TestMergeOfAMergedEntity(t *testing.T) {
	e := accounts(t, "Alpha", "Beta", "Gamma")
	a, b, c := e.ids["Alpha"], e.ids["Beta"], e.ids["Gamma"]
	e.put(raw{s: "Alpha", p: "p_uses", o: "SSO", from: "2024-01-01"})
	must(e.k.MergeByPerson(e.ctx, b, []string{a}, "rev"))
	again := must(e.k.MergeByPerson(e.ctx, b, []string{a}, "rev"))
	failIf(t, len(again.MergeIDs) != 0 || len(must(e.k.Merges(e.ctx, "applied"))) != 1, "a repeated merge was recorded")
	_, err := e.k.MergeByPerson(e.ctx, c, []string{a}, "rev")
	errIf(t, !errors.Is(err, fault.ErrInvalid), "merging an entity that is part of another: %v", err)
	err = e.k.MergeEntities(e.ctx, a, c, "human", "rev")
	errIf(t, !errors.Is(err, fault.ErrInvalid), "the same without a record: %v", err)
	errIf(t, e.row(Entities, a)["merged_into"] != b || len(e.live(b)) != 1, "the redirect moved")
}

// TestUndoMergeKeepsWhatOthersGave undoes merges into one target in the order they were made.
func TestUndoMergeKeepsWhatOthersGave(t *testing.T) {
	e := accounts(t, "Alpha", "Target", "Gamma")
	tid := e.ids["Target"]
	m1 := must(e.k.merge(e.ctx, e.ids["Alpha"], tid, "agent", "x", nil))
	m2 := must(e.k.MergeByPerson(e.ctx, tid, []string{e.ids["Gamma"]}, "rev")).MergeIDs[0]
	e.undo(m1)
	d := e.row(Entities, tid)
	failIf(t, !slices.Equal(aliasesOf(d), []string{"Gamma"}) || !store.Bool(d, "locked"), "after the first undo: %v", d)
	e.undo(m2)
	d = e.row(Entities, tid)
	failIf(t, len(aliasesOf(d)) != 0 || store.Bool(d, "locked"), "after both: %v %v", aliasesOf(d), d["locked"])
	m3 := must(e.k.MergeByPerson(e.ctx, tid, []string{e.ids["Alpha"]}, "rev")).MergeIDs[0]
	must(e.k.Retype(e.ctx, tid, "c_org", "rev"))
	e.undo(m3)
	errIf(t, !store.Bool(e.row(Entities, tid), "locked"), "the lock of a new class was lost")
}

// TestSingleValuedSettlesInOneRun has two values on one day before a third.
func TestSingleValuedSettlesInOneRun(t *testing.T) {
	e := accounts(t, "Acme")
	for i, from := range []string{"2024-01-01", "2024-01-01", "2024-02-01"} {
		e.put(raw{s: "Acme", p: "p_sub", o: fmt.Sprintf("P%d", i+1), from: from})
	}
	first := must(e.k.Contradictions(e.ctx, nil))
	second := must(e.k.Contradictions(e.ctx, nil))
	failIf(t, first["retired"] != 2 || second["retired"] != 0 || len(e.live(e.ids["Acme"])) != 1, "runs did %v and %v",
		first, second)
}

// TestDuplicatesDoNotDependOnOrder folds periods that only touch through a third, in every order.
func TestDuplicatesDoNotDependOnOrder(t *testing.T) {
	spans := [][2]string{{"2020-01-01", "2021-01-01"}, {"2023-01-01", "2024-01-01"}, {"2021-01-01", "2023-01-01"}}
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		e := accounts(t, "Acme")
		for _, i := range order {
			e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: spans[i][0], to: spans[i][1], status: "superseded"})
		}
		n, _ := must2(e.k.MergeDuplicates(e.ctx, nil, ""))
		again, _ := must2(e.k.MergeDuplicates(e.ctx, nil, ""))
		errIf(t, n != 2 || again != 0, "order %v folded %d, then %d", order, n, again)
	}
}

// TestLockedFactTakesOnlyWhatItCovers has a person's ended fact, one inside it and two that go on after it.
func TestLockedFactTakesOnlyWhatItCovers(t *testing.T) {
	e := accounts(t, "Acme")
	l := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2020-01-01", to: "2022-01-01", status: "superseded",
		locked: true})
	in := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2020-06-01", to: "2021-01-01", status: "superseded"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2021-06-01"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2021-09-01"})
	n, _ := must2(e.k.MergeDuplicates(e.ctx, nil, ""))
	live := e.live(e.ids["Acme"])
	failIf(t, n != 2 || len(live) != 1 || store.Str(live[0], "valid_from") != "2021-06-01", "folded %d, live %v", n,
		live)
	e.wantSpan("the person's fact", l, "2020-01-01..2022-01-01 superseded")
	errIf(t, e.row(Assertions, in)["merged_into"] != l, "the covered fact was not folded into it")
}

// TestReplacedByNamesTheNewValue reads who replaced whom.
func TestReplacedByNamesTheNewValue(t *testing.T) {
	for q, ended := range map[string]string{"Teams was replaced by Slack.": "Teams",
		"We replaced Teams with Slack.": "Teams", "Teams has been superseded by Slack.": "Teams",
		"Teams was recently replaced by Slack.": "Teams", "We dropped Teams in favour of Slack.": "Teams",
		"Slack replaced Teams.": "Teams", "We are on Slack instead of Teams.": "Teams",
		"They no longer use Teams.": "Teams"} {
		for _, name := range []string{"Teams", "Slack"} {
			v, _, w := ruleContradicts(FactCard{Quotes: []string{q}}, FactCard{Names: []string{name}})
			errIf(t, (v == "contradicts") != (name == ended), "%q says %s about %s (%q)", q, v, name, w)
		}
	}
}

// TestDecisionThatCannotEndTheFact accepts a contradiction with a day before the older fact starts.
func TestDecisionThatCannotEndTheFact(t *testing.T) {
	e := accounts(t, "Acme")
	o := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	n := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2024-02-01"})
	it := Item{Payload: map[string]any{"pair": []any{n, o}}}
	id, _, err := e.k.DecideContradiction(e.ctx, it, "accept", "rev", "2023-01-01")
	failIf(t, id != "" || !errors.Is(err, fault.ErrInvalid) || len(e.all(FactLinks)) != 0, "retired %q, %v", id, err)
	e.wantSpan("the older fact", o, "2024-01-01.. committed")
}

// TestSummaryOfAFutureEndAndAMovedStart checks the tense of a fact that ends later and that a new start is noticed.
func TestSummaryOfAFutureEndAndAMovedStart(t *testing.T) {
	e := accounts(t, "Acme")
	x := e.ids["Acme"]
	f := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2024-01-01", to: "2099-01-01"})
	s := e.k.NewSummaries(e.ctx, nil)
	must(s.Refresh(e.ctx, nil, false))
	text := store.Str(must(s.Get(e.ctx, x)), "text")
	errIf(t, text != "Acme uses API (since 2024-01-01).", "summary %q", text)
	must(e.k.update(e.ctx, Assertions, expr.Eq("id", f), store.Row{"valid_from": "2023-01-01"}))
	errIf(t, !store.Bool(must(s.Get(e.ctx, x)), "stale"), "the summary is not stale after the start moved")
	must(s.Refresh(e.ctx, nil, false))
	text = store.Str(must(s.Get(e.ctx, x)), "text")
	errIf(t, text != "Acme uses API (since 2023-01-01).", "summary after the move %q", text)
	old := signature(must(s.Facts(e.ctx, x)), "Acme", false)
	must(e.k.update(e.ctx, EntitySummaries, expr.Eq("entity_id", x), store.Row{"locked": true, "source_hash": old}))
	st := must(s.Refresh(e.ctx, []string{x}, false))
	errIf(t, st["marked_stale"] != 0, "an upgrade marked a person's summary stale")
}

// TestRescoreLeavesDecidedFactsAlone rescores an open fact, a locked one, a tagged one and a rejected one.
func TestRescoreLeavesDecidedFactsAlone(t *testing.T) {
	e := accounts(t, "Acme", "Beta", "Gamma", "Delta")
	conf, ids := map[string]float64{}, []string{}
	for _, s := range []string{"Acme", "Beta", "Gamma", "Delta"} {
		ids = append(ids, e.put(raw{s: s, p: "p_uses", o: "SSO", from: "2024-01-01"}))
		conf[ids[len(ids)-1]] = 0.4
	}
	for _, err := range []error{e.k.AcceptFact(e.ctx, ids[1], "rev", ""),
		e.review.SetTag(e.ctx, "fact", ids[2], "REVIEWED", "rev"), e.k.RejectFact(e.ctx, ids[3], "rev", "", "")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	n := must(e.k.Rescore(e.ctx, conf, ids, "learner", "x"))
	errIf(t, n != 1, "%d facts changed, want 1", n)
	for i, want := range []float64{0.4, 1, 0.9, 0.9} {
		errIf(t, store.Float(e.row(Assertions, ids[i]), "confidence") != want, "fact %d has confidence %v", i,
			e.row(Assertions, ids[i])["confidence"])
	}
}

// TestDenialAfterAnotherDenial denies a value, asserts it and denies it again. The last denial ends the assertion.
func TestDenialAfterAnotherDenial(t *testing.T) {
	e := accounts(t, "Acme")
	d := e.write("Acme", "p_uses", "SSO", "2024-01-01", "", true)
	a := e.write("Acme", "p_uses", "SSO", "2024-03-01", "", false)
	d2 := e.write("Acme", "p_uses", "SSO", "2024-06-01", "", true)
	failIf(t, d2 == d, "the second denial was taken for the first")
	e.wantSpan("the first denial", d, "2024-01-01..2024-03-01 superseded")
	e.wantSpan("the assertion", a, "2024-03-01..2024-06-01 superseded")
	a2 := e.write("Acme", "p_uses", "SSO", "2024-09-01", "", false)
	failIf(t, a2 == a, "the second assertion was added to the one that had ended")
	must(e.k.Contradictions(e.ctx, nil))
	e.wantSpan("the second denial", d2, "2024-06-01..2024-09-01 superseded")
	e.wantSpan("the second assertion", a2, "2024-09-01.. committed")
}

// TestMergedNamesAndIdsStillLead resolves a name and writes and edits facts by the ids of a merged entity.
func TestMergedNamesAndIdsStillLead(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	a, b := e.ids["Acme Inc"], e.ids["Acme"]
	must(e.k.merge(e.ctx, a, b, "agent", "x", nil))
	id, isNew := must2(e.k.ResolveEntity(e.ctx, NewEntity{ClassID: "c_acc", Name: "Acme Inc"}))
	errIf(t, id != b || isNew, "the merged name leads to %s, new %v", id, isNew)
	f := e.write("Acme Inc", "p_uses", "SSO", "2024-01-01", "", false)
	errIf(t, e.row(Assertions, f)["subject_id"] != b, "the fact was written on the merged entity")
	must(e.k.merge(e.ctx, e.ids["API"], e.ids["SSO"], "agent", "x", nil))
	f = must(e.k.EditFact(e.ctx, f, FactEdit{ObjectID: e.ids["API"]}, "rev", ""))
	errIf(t, e.row(Assertions, f)["object_id"] != e.ids["SSO"], "the correction points at the merged entity")
}

// TestMergedFactCannotBeDecided edits and accepts a fact that was folded into another.
func TestMergedFactCannotBeDecided(t *testing.T) {
	e := accounts(t, "Acme")
	keep := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	lost := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	must(e.k.MergeFacts(e.ctx, keep, []string{lost}, "x"))
	_, err := e.k.EditFact(e.ctx, lost, FactEdit{ObjectID: e.ids["API"]}, "rev", "")
	errIf(t, !errors.Is(err, fault.ErrInvalid), "edit: %v", err)
	errIf(t, !errors.Is(e.k.AcceptFact(e.ctx, lost, "rev", ""), fault.ErrInvalid), "a merged fact was accepted")
}

// TestReopenAFutureEnd takes back a link that ended a fact on a day still to come.
func TestReopenAFutureEnd(t *testing.T) {
	e := accounts(t, "Acme")
	o := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	n := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2099-01-01"})
	if err := e.k.closeFact(e.ctx, e.row(Assertions, o), e.row(Assertions, n), "replacement", "", 1, "agent", "x",
		""); err != nil {
		t.Fatal(err)
	}
	e.wantSpan("the ended fact", o, "2024-01-01..2099-01-01 committed")
	must(e.k.UndoLink(e.ctx, store.Str(e.all(FactLinks)[0], "id"), "rev"))
	e.wantSpan("the fact after undo", o, "2024-01-01.. committed")
}

// TestFoldKeepsWhatWasSettled folds each fact of a settled pair into a new one and runs the pass again.
func TestFoldKeepsWhatWasSettled(t *testing.T) {
	e := accounts(t, "Acme")
	older := planted{s: "Acme", p: "p_int", o: "T1", status: "asserted", date: "2024-01-01", quote: "Acme is on T1."}
	newer := planted{s: "Acme", p: "p_int", o: "T2", status: "asserted", date: "2024-05-01",
		quote: "Acme moved from T1 to T2."}
	o1, n1 := e.fact(older), e.fact(newer)
	must(e.k.Contradictions(e.ctx, nil))
	must(e.k.UndoLink(e.ctx, store.Str(e.all(FactLinks)[0], "id"), "rev"))
	must(e.k.update(e.ctx, Assertions, expr.In("id", o1, n1), store.Row{"locked": false}))
	o2, n2 := e.fact(older), e.fact(newer)
	must(e.k.MergeFacts(e.ctx, o2, []string{o1}, "x"))
	must(e.k.MergeFacts(e.ctx, n2, []string{n1}, "x"))
	st := must(e.k.Contradictions(e.ctx, nil))
	errIf(t, st["retired"]+st["asked"] != 0, "a settled pair was judged again: %v", st)
	errIf(t, len(must(e.k.Links(e.ctx, o2, ""))) != 1, "the survivor does not show the link")
}

// TestRemovedFactReopensThroughFolds removes a fact into which the one that ended another was folded.
func TestRemovedFactReopensThroughFolds(t *testing.T) {
	e := accounts(t, "Acme")
	o := e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	n1 := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2024-05-01"})
	n2 := e.put(raw{s: "Acme", p: "p_uses", o: "API", from: "2024-05-01"})
	if err := e.k.closeFact(e.ctx, e.row(Assertions, o), e.row(Assertions, n1), "replacement", "", 1, "agent", "x",
		""); err != nil {
		t.Fatal(err)
	}
	must(e.k.MergeFacts(e.ctx, n2, []string{n1}, "x"))
	errIf(t, must(e.k.OnFactsRemoved(e.ctx, []string{n2}, "")) != 1, "nothing was reopened")
	e.wantSpan("the older fact", o, "2024-01-01.. committed")
}

// failingReview is a review store that refuses to close items and to set tags.
type failingReview struct{ *MemReview }

// errRefused is what failingReview answers.
var errRefused = errors.New("refused")

// SupersedeOpen refuses.
func (failingReview) SupersedeOpen(context.Context, string) error { return errRefused }

// SetTag refuses.
func (failingReview) SetTag(context.Context, string, string, string, string) error { return errRefused }

// TestGroupedWritesAreAllOrNothing breaks each operation half way. Nothing of it may stay.
func TestGroupedWritesAreAllOrNothing(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	f := e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	base := e.world()
	e.k.review = failingReview{e.review}
	for name, run := range map[string]func() error{
		"SetValidity": func() error {
			_, err := e.k.SetValidity(e.ctx, f, "2023-01-01", "", "rev", "")
			return err
		},
		"MergeDuplicates": func() error {
			_, _, err := e.k.MergeDuplicates(e.ctx, nil, "")
			return err
		},
		"MergeEntities": func() error {
			return e.k.MergeEntities(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "human", "rev")
		},
	} {
		if err := run(); !errors.Is(err, errRefused) {
			t.Fatalf("%s: %v", name, err)
		}
		errIf(t, e.world() != base, "%s left a half-done change", name)
	}
}

// TestUndoMergeIsOneMoment checks that every version an undo writes has the same transaction time.
func TestUndoMergeIsOneMoment(t *testing.T) {
	e := accounts(t, "Acme Inc", "Acme")
	e.put(raw{s: "Acme Inc", p: "p_uses", o: "SSO", from: "2024-01-01"})
	e.put(raw{s: "Acme", p: "p_uses", o: "SSO", from: "2024-01-01"})
	mid := must(e.k.merge(e.ctx, e.ids["Acme Inc"], e.ids["Acme"], "agent", "x", nil))
	at := txNow()
	e.undo(mid)
	times := map[string]bool{}
	for _, v := range must(e.k.st.Rows(e.ctx, store.Versions, store.Query{Where: expr.Gt("tx_from", at)})) {
		times[store.Str(v, "tx_from")] = true
	}
	failIf(t, len(times) != 1, "the undo is spread over %d moments", len(times))
}

// TestRejectingAFactBringsBackWhatItEnded checks that what held before a wrong fact holds again when a person rejects
// that fact or says it was a denial, also when a person had confirmed the earlier value.
func TestRejectingAFactBringsBackWhatItEnded(t *testing.T) {
	reject := func(e *env, id string) { errIf(t, e.k.RejectFact(e.ctx, id, "ann", "", "") != nil, "reject") }
	deny := func(e *env, id string) {
		must(e.k.EditFact(e.ctx, id, FactEdit{AssertionStatus: "negated"}, "ann", ""))
	}
	for name, c := range map[string]struct {
		property, before, after string
		denial, locked          bool
		settle                  func(*env, string)
	}{
		"a newer value": {property: "p_sub", before: "Basic", after: "Pro", settle: reject},
		"a newer value after a confirmed": {property: "p_sub", before: "Basic", after: "Pro", locked: true,
			settle: reject},
		"a denial": {property: "p_uses", before: "SSO", after: "SSO", denial: true,
			settle: reject},
		"a value that was a denial": {property: "p_sub", before: "Basic", after: "Pro", settle: deny},
	} {
		t.Run(name, func(t *testing.T) {
			e := accounts(t, "Acme")
			e.entity("Basic", "c_plan")
			e.entity("Pro", "c_plan")
			old := e.write("Acme", c.property, c.before, "2024-01-01", "", false)
			wrong := e.write("Acme", c.property, c.after, "2025-01-01", "", c.denial)
			if c.locked {
				errIf(t, e.k.AcceptFact(e.ctx, old, "ann", "") != nil, "accept")
			}
			failIf(t, e.span(old) != "2024-01-01..2025-01-01 superseded", "before: %s", e.span(old))
			c.settle(e, wrong)
			errIf(t, e.span(old) != "2024-01-01.. committed", "after: %s", e.span(old))
		})
	}
}

// TestRejectingAReplacementReopensWhatItEnded checks the values that the pass over contradictions had ended, which a
// corrected value still ends.
func TestRejectingAReplacementReopensWhatItEnded(t *testing.T) {
	for name, want := range map[string]string{"reject": "2024-01-01.. committed",
		"correct": "2024-01-01..2025-01-01 superseded"} {
		e := accounts(t, "Acme")
		e.entity("Audit", "c_feature")
		old := e.write("Acme", "p_uses", "SSO", "2024-01-01", "", false)
		wrong := e.write("Acme", "p_uses", "Audit", "2025-01-01", "", false)
		if err := e.k.closeFact(e.ctx, e.row(Assertions, old), e.row(Assertions, wrong), "replacement",
			"instead of SSO", 0.9, "agent", "contradiction", ""); err != nil {
			t.Fatal(err)
		}
		if name == "reject" {
			errIf(t, e.k.RejectFact(e.ctx, wrong, "ann", "", "") != nil, "reject")
		} else {
			id := must(e.k.EditFact(e.ctx, wrong, FactEdit{ObjectID: e.entity("Export", "c_feature")}, "ann", ""))
			errIf(t, len(must(e.k.Links(e.ctx, id, "applied"))) != 1, "the correction ends nothing")
		}
		errIf(t, e.span(old) != want, "%s: %s", name, e.span(old))
	}
}
