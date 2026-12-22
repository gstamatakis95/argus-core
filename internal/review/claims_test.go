// Tests of what a process that dies in the middle of a decision leaves behind, and of what people see meanwhile.

package review

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry"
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
	done := must(e.r.DecideProposal(e.ctx, prop, "apply", "", "Maria"))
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
		failIf(t, l.Total != 1 || l.Counts["open"] != 1 || len(l.Counts) != 1 || l.Items[0]["status"] != "open" ||
			l.Items[0]["decided_by"] != nil, "suggestions %q: %+v", state, l)
		ps := must(e.r.ProposalsList(e.ctx, state))
		failIf(t, len(ps) != 1 || store.Str(ps[0], "status") != "open" || ps[0]["decided_by"] != nil,
			"proposals %q: %v", state, ps)
	}
	failIf(t, store.Str(must(e.r.Proposal(e.ctx, prop)), "status") != "open", "the proposal's own page")
	failIf(t, must(e.r.OpenSuggestions(e.ctx)) != 1, "the count of waiting suggestions")
	failIf(t, e.waiting("suggest_fact", args) != sug, "the same suggestion was stored twice")
	_, _, err := e.r.DecideSuggestion(e.ctx, sug, "reject", "", "Maria")
	failIf(t, !errors.Is(err, ErrInvalid), "a second decision on the suggestion: %v", err)
	_, err = e.r.DecideProposal(e.ctx, prop, "decline", "", "George")
	failIf(t, !errors.Is(err, ErrInvalid), "a second decision on the proposal: %v", err)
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
