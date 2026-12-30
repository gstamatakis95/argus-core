// Tests of what a process that dies in the middle of a decision leaves behind, and of what people see meanwhile.

package review

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// leftBehind puts a row in the state that a decision leaves while it runs, begun some time ago.
func (e *env) leftBehind(t *store.Table, id string, ago time.Duration) {
	e.t.Helper()
	n := must(e.r.update(e.ctx, t, expr.Eq("id", id), store.Row{"status": deciding, "decided_by": "Tom",
		"decided_at": bitemporal.Micros(time.Now().Add(-ago))}))
	failIf(e.t, n != 1, "no row %s", id)
}

// wantOpen checks that a row waits for a decision again.
func (e *env) wantOpen(what string, t *store.Table, id string) {
	e.t.Helper()
	row := must(e.r.st.Get(e.ctx, t, id))
	failIf(e.t, store.Str(row, "status") != "open" || row["decided_by"] != nil || row["decided_at"] != nil,
		"%s: %v", what, row)
}

// proposal opens a proposal to rename the class of plans.
func (e *env) proposal() string {
	e.t.Helper()
	p, _ := must2(e.r.Propose(e.ctx, "Rename", "", []registry.Op{{"op": "rename", "target": "c_plan",
		"label": "subscription"}}, "Lena"))
	return store.Str(p, "id")
}

// TestAnUnfinishedDecisionIsOpenedAgain leaves an item, a suggestion and a proposal in the middle of a decision, reads
// each queue, and decides them.
func TestAnUnfinishedDecisionIsOpenedAgain(t *testing.T) {
	e := suggestEnv(t)
	item := e.openItem("retype", "gone", nil)
	sug := e.waiting("suggest_fact", `{"subject": "Acme", "property": "uses", "object": "Alerts", "agent": "Scout",
		"why": "they said so", "quote": "Acme uses Alerts"}`)
	prop := e.proposal()
	reads := []struct {
		name string
		t    *store.Table
		id   string
		read func() error
	}{
		{"work queue", Items, item, func() error { _, err := e.r.WorkQueue(e.ctx, QueueQuery{}); return err }},
		{"every queue", Items, item, func() error { return e.r.Reopen(e.ctx) }},
		{"suggestions", Suggestions, sug, func() error {
			_, err := e.r.SuggestionsList(e.ctx, "open", 0, 10)
			return err
		}},
		{"count of suggestions", Suggestions, sug, func() error { _, err := e.r.OpenSuggestions(e.ctx); return err }},
		{"proposals", Proposals, prop, func() error { _, err := e.r.ProposalsList(e.ctx, ""); return err }},
		{"one proposal", Proposals, prop, func() error { _, err := e.r.Proposal(e.ctx, prop); return err }},
	}
	for _, c := range reads {
		e.leftBehind(c.t, c.id, time.Minute)
		e.ok(c.read())
		now := store.Str(must(e.r.st.Get(e.ctx, c.t, c.id)), "status")
		failIf(t, now != deciding, "%s: a decision that still runs is %s", c.name, now)
		e.leftBehind(c.t, c.id, time.Hour)
		e.ok(c.read())
		e.wantOpen(c.name, c.t, c.id)
	}
	e.leftBehind(Items, item, time.Hour)
	e.decide(item, "reject", "Maria", "", EditIn{})
	e.leftBehind(Suggestions, sug, time.Hour)
	failIf(t, e.accept(sug) == nil, "no fact came of the suggestion")
	e.leftBehind(Proposals, prop, time.Hour)
	done, _ := must2(e.r.DecideProposal(e.ctx, prop, "apply", "", "Maria"))
	failIf(t, store.Str(done, "status") != "applied" || store.Str(done, "changeset_id") == "", "%v", done)
}

// TestARunningDecisionIsShownAsOpen reads the lists while something is being decided, and tries to decide it too.
func TestARunningDecisionIsShownAsOpen(t *testing.T) {
	e := suggestEnv(t)
	args := `{"subject": "Acme", "property": "uses", "object": "Alerts", "agent": "Scout", "why": "they said so",
		"quote": "Acme uses Alerts"}`
	sug, prop := e.waiting("suggest_fact", args), e.proposal()
	e.leftBehind(Suggestions, sug, time.Second)
	e.leftBehind(Proposals, prop, time.Second)
	for _, state := range []string{"", "open"} {
		l := must(e.r.SuggestionsList(e.ctx, state, 0, 10))
		failIf(t, l.Total != 1 || l.Counts["open"] != 1 || len(l.Counts) != 1 || l.Items[0].Status != "open" ||
			l.Items[0].DecidedBy != "", "suggestions %q: %+v", state, l)
		ps := must(e.r.ProposalsList(e.ctx, state))
		failIf(t, len(ps) != 1 || store.Str(ps[0], "status") != "open" || ps[0]["decided_by"] != nil,
			"proposals %q: %v", state, ps)
	}
	failIf(t, store.Str(must(e.r.Proposal(e.ctx, prop)), "status") != "open", "the proposal's own page")
	failIf(t, must(e.r.OpenSuggestions(e.ctx)) != 1, "the count of waiting suggestions")
	failIf(t, e.waiting("suggest_fact", args) != sug, "the same suggestion was stored twice")
	_, _, err := e.r.DecideSuggestion(e.ctx, sug, "reject", "", "Maria")
	failIf(t, !errors.Is(err, fault.ErrInvalid), "a second decision on the suggestion: %v", err)
	_, _, err = e.r.DecideProposal(e.ctx, prop, "decline", "", "George")
	failIf(t, !errors.Is(err, fault.ErrInvalid), "a second decision on the proposal: %v", err)
}

// TestADecisionLeavesItsMarkFirst looks at each row while its effect is under way.
func TestADecisionLeavesItsMarkFirst(t *testing.T) {
	e := newEnv(t)
	id := e.openItem("assertion", e.world()[0], nil)
	e.hook("accept", func() error {
		it := must(e.r.Item(context.Background(), id))
		failIf(t, store.Str(it, "status") != deciding || store.Str(it, "decided_by") != "Tom", "item %v", it)
		return nil
	})
	e.decide(id, "accept", "Tom", "sure", EditIn{})
	it := must(e.r.Item(e.ctx, id))
	failIf(t, store.Str(it, "status") != "accepted" || store.Str(it, "reason") != "sure", "item %v", it)
}

// TestARunningDecisionStaysOnTheOpenPages reads what a suggestion would replace, the work queue and the count of
// conflicts while each row is being decided, and expects what they said before.
func TestARunningDecisionStaysOnTheOpenPages(t *testing.T) {
	e := suggestEnv(t)
	first := e.waiting("suggest_fact", `{"subject": "Acme", "property": "subscribes to", "object": "Basic",
		"agent": "Scout", "why": "they said so"}`)
	acme := store.Str(e.accept(first), "subject_id")
	sug := e.waiting("suggest_fact", `{"subject": "Acme", "property": "subscribes to", "object": "Pro",
		"agent": "Scout", "why": "they moved"}`)
	retype, lock := e.openItem("retype", acme, nil), e.openItem("lock_conflict", "c_plan", nil)
	look := func() string {
		l := must(e.r.SuggestionsList(e.ctx, "open", 0, 10))
		failIf(t, len(l.Items) != 1 || len(l.Items[0].Replaces) != 1, "suggestions %+v", l)
		why := ""
		for _, it := range must(e.r.WorkQueue(e.ctx, QueueQuery{Limit: 200})).Items {
			why += fmt.Sprintln(it.Kind, it.ID, it.Score, it.Reasons)
		}
		return fmt.Sprint(why, must(e.r.Conflicts(e.ctx))["asks"])
	}
	before := look()
	failIf(t, !strings.Contains(before, "seen under two classes") || !strings.HasSuffix(before, "2"), "%s", before)
	e.leftBehind(Suggestions, sug, time.Second)
	e.leftBehind(Items, retype, time.Second)
	e.leftBehind(Items, lock, time.Second)
	if now := look(); now != before {
		t.Errorf("before %s\nwhile deciding %s", before, now)
	}
}

// TestAnEditDuringADecisionKeepsItsWord closes an item as an edit of its fact does, while a decision on it is carried
// out, once with an effect that works and once with one that fails.
func TestAnEditDuringADecisionKeepsItsWord(t *testing.T) {
	boom := errors.New("boom")
	for _, fails := range []error{nil, boom} {
		e := newEnv(t)
		id := e.openItem("assertion", e.world()[0], nil)
		e.hook("accept", func() error {
			must(e.r.update(e.ctx, Items, expr.And(expr.Eq("id", id), InState(StateOpen)),
				store.Row{"status": "edited", "decided_by": "Maria", "decided_at": store.Now()}))
			return fails
		})
		_, _, err := e.r.DecideItem(e.ctx, id, "accept", "Tom", "", EditIn{})
		failIf(t, !errors.Is(err, fails), "the decision: %v", err)
		it := must(e.r.Item(e.ctx, id))
		failIf(t, store.Str(it, "status") != "edited" || store.Str(it, "decided_by") != "Maria", "item %v", it)
	}
}
