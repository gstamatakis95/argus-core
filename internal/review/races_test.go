// Tests of what happens when two people, or two processes, work at the same moment: one decision wins, no vote or
// verdict is lost, and the learner never writes over a person. A hooked graph runs the second action in the middle of
// the first, so nothing here depends on timing.

package review

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// hooked is a graph that runs a function once, just before a named call goes through.
type hooked struct {
	Graph
	at   string
	once func() error
}

// run runs the function when the call is the one it waits for.
func (h *hooked) run(call string) error {
	if h.at != call || h.once == nil {
		return nil
	}
	f := h.once
	h.once = nil
	return f()
}

// AcceptFact accepts a fact after the hook.
func (h *hooked) AcceptFact(ctx context.Context, id, reviewer, reason string) error {
	if err := h.run("accept"); err != nil {
		return err
	}
	return h.Graph.AcceptFact(ctx, id, reviewer, reason)
}

// Corrected reads the corrected facts after the hook.
func (h *hooked) Corrected(ctx context.Context) (map[string]bool, error) {
	if err := h.run("corrected"); err != nil {
		return nil, err
	}
	return h.Graph.Corrected(ctx)
}

// Rescore writes new confidences after the hook, apart from facts locked by then, as the knowledge domain does.
func (h *hooked) Rescore(ctx context.Context, conf map[string]float64, ids []string, author, reason string) error {
	if err := h.run("rescore"); err != nil {
		return err
	}
	var open []string
	for _, id := range ids {
		f, err := h.Fact(ctx, id)
		if err != nil {
			return err
		}
		if !store.Bool(f, "locked") {
			open = append(open, id)
		}
	}
	return h.Graph.Rescore(ctx, conf, open, author, reason)
}

// AddSuggested adds a suggested fact after the hook.
func (h *hooked) AddSuggested(ctx context.Context, s knowledge.Suggested, in knowledge.SuggestedFact,
	reviewer string) (string, error) {
	if err := h.run("suggested"); err != nil {
		return "", err
	}
	return h.Graph.AddSuggested(ctx, s, in, reviewer)
}

// hookedSchema is a schema port that runs a function once, just before a change goes through.
type hookedSchema struct {
	Schema
	once func() error
}

// Change changes the ontology after the hook.
func (h *hookedSchema) Change(ctx context.Context, ops []registry.Op, kind, author, why string) (*registry.Result,
	error) {
	if f := h.once; f != nil {
		h.once = nil
		if err := f(); err != nil {
			return nil, err
		}
	}
	return h.Schema.Change(ctx, ops, kind, author, why)
}

// hook makes the graph run f once, just before the named call.
func (e *env) hook(at string, f func() error) {
	e.r.graph = &hooked{Graph: e.r.graph, at: at, once: f}
}

// openItem adds an open review item about a target.
func (e *env) openItem(kind, target string, payload map[string]any) string {
	e.t.Helper()
	return must(e.r.AddItem(e.ctx, knowledge.Item{Kind: kind, TargetID: target, Payload: payload}))
}

// TestOneDecisionOnAnItemWins decides an item while another decision on it is being carried out.
func TestOneDecisionOnAnItemWins(t *testing.T) {
	e := newEnv(t)
	fact := e.world()[0]
	id := e.openItem("assertion", fact, nil)
	var second error
	e.hook("accept", func() error {
		_, _, second = e.r.DecideItem(e.ctx, id, "reject", "Maria", "", EditIn{})
		return nil
	})
	st, _, err := e.r.DecideItem(e.ctx, id, "accept", "Tom", "", EditIn{})
	failIf(t, err != nil || st != "accepted", "the first decision: %s %v", st, err)
	failIf(t, !errors.Is(second, ErrInvalid) || !strings.Contains(second.Error(), "is deciding this item"),
		"the second decision: %v", second)
	it := must(e.r.Item(e.ctx, id))
	failIf(t, store.Str(it, "status") != "accepted" || store.Str(it, "decided_by") != "Tom", "item %v", it)
	failIf(t, store.Str(e.row(fact), "status") != "committed", "fact %v", e.row(fact))
}

// TestAFailedDecisionLeavesTheItemOpen checks that an item can be decided again when its effect failed.
func TestAFailedDecisionLeavesTheItemOpen(t *testing.T) {
	e := newEnv(t)
	id := e.openItem("assertion", e.world()[0], nil)
	boom := errors.New("boom")
	real := e.r.graph
	e.hook("accept", func() error { return boom })
	_, _, err := e.r.DecideItem(e.ctx, id, "accept", "Tom", "sure", EditIn{})
	failIf(t, !errors.Is(err, boom), "%v", err)
	it := must(e.r.Item(e.ctx, id))
	failIf(t, store.Str(it, "status") != "open" || it["decided_by"] != nil || it["decided_at"] != nil ||
		it["reason"] != nil, "item %v", it)
	e.r.graph = real
	e.decide(id, "accept", "Tom", "", EditIn{})
}

// TestOneDecisionOnAProposalWins declines a proposal while it is being applied, and checks that one that cannot be
// applied stays open.
func TestOneDecisionOnAProposalWins(t *testing.T) {
	e := newEnv(t)
	e.team()
	ops := []registry.Op{{"op": "rename", "target": "c_plan", "label": "subscription"}}
	p, _ := must2(e.r.Propose(e.ctx, "Rename", "", ops, "Lena"))
	pid := store.Str(p, "id")
	real := e.r.schema
	var second error
	e.r.schema = &hookedSchema{Schema: real, once: func() error {
		_, second = e.r.DecideProposal(e.ctx, pid, "decline", "", "George")
		return nil
	}}
	done := must(e.r.DecideProposal(e.ctx, pid, "apply", "", "Maria"))
	failIf(t, store.Str(done, "status") != "applied" || store.Str(done, "decided_by") != "Maria", "%v", done)
	failIf(t, second == nil || !strings.Contains(second.Error(), "is deciding this proposal"), "second %v", second)

	p, _ = must2(e.r.Propose(e.ctx, "Again", "", []registry.Op{{"op": "rename", "target": "c_feat",
		"label": "capability"}}, "Lena"))
	pid = store.Str(p, "id")
	boom := errors.New("boom")
	e.r.schema = &hookedSchema{Schema: real, once: func() error { return boom }}
	_, err := e.r.DecideProposal(e.ctx, pid, "apply", "", "Maria")
	now := must(e.r.Store().Get(e.ctx, Proposals, pid))
	failIf(t, !errors.Is(err, boom) || store.Str(now, "status") != "open" || now["decided_by"] != nil, "%v %v",
		err, now)
}

// TestOneDecisionOnASuggestionWins accepts a suggestion while it is being accepted.
func TestOneDecisionOnASuggestionWins(t *testing.T) {
	e := suggestEnv(t)
	id := e.waiting("suggest_fact", `{"subject": "Acme", "property": "uses", "object": "Alerts", "agent": "Scout",
		"why": "they said so", "quote": "Acme uses Alerts"}`)
	var second error
	e.hook("suggested", func() error {
		_, _, second = e.r.DecideSuggestion(e.ctx, id, "accept", "", "Maria")
		return nil
	})
	fact := e.accept(id)
	failIf(t, !errors.Is(second, ErrInvalid), "the second decision: %v", second)
	s := must(e.r.Store().Get(e.ctx, Suggestions, id))
	failIf(t, store.Str(s, "decided_by") != "Dana" || store.Str(s, "result_id") != store.Str(fact, "id"), "%v", s)
}

// TestAFailedAcceptKeepsTheSuggestion checks that a suggestion whose effect failed still waits.
func TestAFailedAcceptKeepsTheSuggestion(t *testing.T) {
	e := suggestEnv(t)
	id := e.waiting("suggest_fact", `{"subject": "Acme", "property": "uses", "object": "Alerts", "agent": "Scout",
		"why": "they said so", "quote": "Acme uses Alerts"}`)
	boom := errors.New("boom")
	e.hook("suggested", func() error { return boom })
	_, _, err := e.r.DecideSuggestion(e.ctx, id, "accept", "yes", "Dana")
	s := must(e.r.Store().Get(e.ctx, Suggestions, id))
	failIf(t, !errors.Is(err, boom) || store.Str(s, "status") != "open" || s["note"] != nil, "%v %v", err, s)
}

// TestEveryVoteCounts has many members vote on one proposal at once.
func TestEveryVoteCounts(t *testing.T) {
	e := newEnv(t)
	p, _ := must2(e.r.Propose(e.ctx, "Rename", "", []registry.Op{{"op": "rename", "target": "c_plan",
		"label": "subscription"}}, "Lena"))
	pid := store.Str(p, "id")
	names := []string{"A", "B", "C", "D", "E", "F", "G", "H"}
	var wg sync.WaitGroup
	for _, n := range names {
		wg.Go(func() {
			if _, err := e.r.Vote(e.ctx, pid, "approve", n); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	votes := store.Map(must(e.r.Store().Get(e.ctx, Proposals, pid)), "votes")
	failIf(t, len(votes) != len(names), "votes %v", votes)
	must(e.r.DecideProposal(e.ctx, pid, "decline", "", "A"))
	_, err := e.r.Vote(e.ctx, pid, "approve", "A")
	failIf(t, !errors.Is(err, ErrInvalid), "a vote on a closed proposal: %v", err)
}

// TestTheLearnerLeavesDecidedFactsAlone accepts a fact while the learner is between reading the facts and writing the
// confidences.
func TestTheLearnerLeavesDecidedFactsAlone(t *testing.T) {
	e := newEnv(t)
	ids := e.world()
	e.hook("corrected", func() error {
		_, err := e.r.Tag(e.ctx, "fact", ids[0], "ACCEPTED", "Maria")
		return err
	})
	must(e.r.active().Sync(e.ctx, e.r, false))
	f := e.row(ids[0])
	failIf(t, store.Float(f, "confidence") != 1 || !store.Bool(f, "locked"), "the learner wrote over a person: %v", f)
}

// TestTheLearnerReportsOnlyWhatItWrote accepts a fact at the last moment, so that its new confidence is not written.
func TestTheLearnerReportsOnlyWhatItWrote(t *testing.T) {
	e := newEnv(t)
	ids := e.world()
	before, _ := e.learnerVersions()
	e.hook("rescore", func() error {
		_, err := e.r.Tag(e.ctx, "fact", ids[0], "ACCEPTED", "Maria")
		return err
	})
	delta := must(e.r.active().Sync(e.ctx, e.r, false))
	after, _ := e.learnerVersions()
	failIf(t, after == before || toInt(delta["moved"]) != after-before, "%d written, %v reported", after-before,
		delta["moved"])
	for _, m := range delta["top"].([]any) {
		failIf(t, m.(map[string]any)["id"] == ids[0], "a fact that was left alone is reported: %v", m)
	}
}

// TestAVerdictDuringASyncIsTakenInNext rejects a fact while the learner works, and looks again.
func TestAVerdictDuringASyncIsTakenInNext(t *testing.T) {
	e := newEnv(t)
	ids := e.world()
	e.hook("corrected", func() error {
		_, err := e.r.Tag(e.ctx, "fact", ids[0], "REJECTED", "Maria")
		return err
	})
	a := e.r.active()
	must(a.Sync(e.ctx, e.r, false))
	failIf(t, len(a.labels) != 0, "the first look read the facts before the verdict")
	must(a.Sync(e.ctx, e.r, false))
	failIf(t, len(a.labels) != 1 || e.events() != 1, "%d labels, %d events", len(a.labels), e.events())
}

// events counts the learner's events.
func (e *env) events() int {
	e.t.Helper()
	return must(e.r.Store().Count(e.ctx, learnEvents, nil))
}

// TestTwoProcessesRecordAVerdictOnce syncs a second process in the middle of the sync of the first.
func TestTwoProcessesRecordAVerdictOnce(t *testing.T) {
	e := newEnv(t)
	ids := e.world()
	other := must(Open(e.ctx, e.r.Store().DB(), scope.Default, Options{Graph: e.r.graph, Schema: e.r.schema}))
	must(e.r.Tag(e.ctx, "fact", ids[0], "REJECTED", "Maria"))
	e.hook("corrected", func() error {
		_, err := other.active().Sync(e.ctx, other, false)
		return err
	})
	must(e.r.active().Sync(e.ctx, e.r, false))
	failIf(t, e.events() != 1, "%d events for one verdict", e.events())
	failIf(t, len(e.r.active().labels) != 1, "both processes know the verdict")
}

// TestFirstWritesAtOnce has many callers make the first tag of a target, the first member and the same claim at once.
func TestFirstWritesAtOnce(t *testing.T) {
	e := suggestEnv(t)
	var wg sync.WaitGroup
	for _, n := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		wg.Go(func() {
			if err := e.r.SetTag(e.ctx, "class", "c_acc", "ACCEPTED", n); err != nil {
				t.Error(err)
			}
			if _, err := e.r.AddMember(e.ctx, n, "viewer", "", n); err != nil {
				t.Error(err)
			}
			if _, err := e.r.AddMember(e.ctx, "Same", "viewer", "", n); err != nil && !errors.Is(err, ErrInvalid) {
				t.Error(err)
			}
			_, err := e.r.keep(e.ctx, suggestAdd, Claim{Agent: "Scout", Quote: "q"}, "", map[string]any{})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	ms := must(e.r.Members(e.ctx))
	admins := slices.DeleteFunc(slices.Clone(ms), func(m store.Row) bool { return store.Str(m, "role") != "admin" })
	failIf(t, len(ms) != 9 || len(admins) != 1, "%d members, %d admins", len(ms), len(admins))
	tags := must(e.r.Store().Count(e.ctx, ReviewTags, expr.Eq("target_id", "c_acc")))
	failIf(t, tags != 1, "%d tags", tags)
	ss := must(e.r.Store().Rows(e.ctx, Suggestions, store.Query{}))
	failIf(t, len(ss) != 1 || store.Int(ss[0], "times") != 8, "suggestions %v", ss)
}

// TestTheLastAdminsCannotBothLeave demotes the only two admins at once.
func TestTheLastAdminsCannotBothLeave(t *testing.T) {
	e := newEnv(t)
	viewer := "viewer"
	for range 10 {
		var ids []string
		for _, m := range must(e.r.Members(e.ctx)) {
			must(e.r.Store().Delete(e.ctx, Members, expr.Eq("id", store.Str(m, "id"))))
		}
		for _, n := range []string{"George", "Maria"} {
			ids = append(ids, store.Str(must(e.r.AddMember(e.ctx, n, "admin", "", n)), "id"))
		}
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Go(func() { _, _ = e.r.PatchMember(e.ctx, id, MemberPatch{Role: &viewer}, "George") })
		}
		wg.Wait()
		n := must(e.r.Store().Count(e.ctx, Members, expr.Eq("role", "admin")))
		failIf(t, n != 1, "%d admins left", n)
	}
}
