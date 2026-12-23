// Ported tests of tests/test_team.py that belong to the review domain: roles and the team, discussion with
// mentions, assignment and ownership, the classic queue, conflicts, proposals and the quality report.

package review

import (
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// TestTheTeamKeepsAnAdminAndNamesAreUnique ports the team parts of
// test_roles_are_enforced_and_names_cannot_be_borrowed.
func TestTheTeamKeepsAnAdminAndNamesAreUnique(t *testing.T) {
	e := newEnv(t)
	first := e.team()
	failIf(t, store.Str(first, "role") != "admin" || !strings.HasPrefix(store.Str(first, "token"), "ont_"),
		"whoever sets the team up administers it: %v", first)
	ms := must(e.r.Members(e.ctx))
	failIf(t, len(ms) != 4, "members %v", ms)
	_, err := e.r.AddMember(e.ctx, "george", "viewer", "", "George")
	failIf(t, !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "is already on the team"), "%v", err)
	_, err = e.r.AddMember(e.ctx, "Eve", "boss", "", "George")
	failIf(t, !strings.HasSuffix(err.Error(), "a name and one of these roles are required: viewer, curator, steward, "+
		"admin"), "%v", err)
	viewer := "viewer"
	_, err = e.r.PatchMember(e.ctx, store.Str(first, "id"), MemberPatch{Role: &viewer}, "George")
	failIf(t, err == nil || !strings.HasSuffix(err.Error(), "the team needs at least one admin"), "%v", err)
	byToken := must(e.r.MemberByToken(e.ctx, store.Str(first, "token")))
	failIf(t, store.Str(byToken, "name") != "George", "token lookup: %v", byToken)
	lena := must(e.r.Member(e.ctx, "Lena"))
	tok := must(e.r.RotateToken(e.ctx, store.Str(lena, "id")))
	failIf(t, store.Str(must(e.r.MemberByToken(e.ctx, tok)), "name") != "Lena", "a rotated token works")
}

// TestDiscussionAssignmentAndOwnership ports test_discussion_assignment_ownership_and_the_inbox without the inbox.
func TestDiscussionAssignmentAndOwnership(t *testing.T) {
	e := newEnv(t)
	e.world()
	e.team()
	acme := e.ids["Acme Corp"]
	e.ok(e.r.SetOwner(e.ctx, "c_acc", "Maria", "George"))
	n := must(e.r.Assign(e.ctx, []TagTarget{{"entity", acme}}, "Tom", "check the plan", "Maria"))
	failIf(t, n != 1, "assigned %d", n)
	_, err := e.r.Assign(e.ctx, []TagTarget{{"entity", acme}}, "Nobody Known", "", "Maria")
	failIf(t, !errors.Is(err, ErrInvalid), "an unknown assignee is refused: %v", err)
	c := must(e.r.Comment(e.ctx, "entity", acme, "Is this the parent company? @[Tom] @Lena", "", "Maria"))
	failIf(t, !slices.Equal(store.Strings(c, "mentions"), []string{"Tom", "Lena"}), "mentions %v", c["mentions"])
	must(e.r.Comment(e.ctx, "entity", acme, "Yes, same one.", store.Str(c, "id"), "Tom"))
	_, err = e.r.Comment(e.ctx, "entity", acme, "  ", "", "Tom")
	failIf(t, err == nil || !strings.HasSuffix(err.Error(), "write something first"), "%v", err)
	th := must(e.r.Threads(e.ctx, acme))
	failIf(t, len(th) != 1 || th[0].Resolved || len(th[0].Comments) != 2, "threads %v", th)
	failIf(t, store.Str(th[0].Comments[0], "author") != "Maria" || store.Str(th[0].Comments[1], "author") != "Tom",
		"comment authors")
	kinds := map[string]bool{}
	for _, x := range must(e.r.Notifications(e.ctx, "Tom")) {
		kinds[store.Str(x, "kind")] = true
	}
	failIf(t, !kinds["assign"] || !kinds["mention"] || len(kinds) != 2, "Tom hears %v", kinds)
	replied := false
	for _, x := range must(e.r.Notifications(e.ctx, "Maria")) {
		replied = replied || store.Str(x, "kind") == "reply" && strings.Contains(store.Str(x, "text"), "Yes, same one.")
	}
	failIf(t, !replied, "Maria hears the reply")
	failIf(t, len(must(e.r.OpenAssignments(e.ctx))) != 1, "one open assignment")
	must(e.r.Tag(e.ctx, "entity", acme, "ACCEPTED", "Tom"))
	failIf(t, len(must(e.r.OpenAssignments(e.ctx))) != 0, "reviewing the entity closes the assignment")
	must(e.r.Resolve(e.ctx, store.Str(c, "id"), true, "Lena"))
	th = must(e.r.Threads(e.ctx, acme))
	failIf(t, !th[0].Resolved || th[0].ResolvedBy != "Lena", "resolving closes the thread: %v", th[0])
}

// TestTheClassicQueueOrdersByDoubtImpactAndTrouble ports test_the_queue_orders_by_doubt_impact_and_trouble.
func TestTheClassicQueueOrdersByDoubtImpactAndTrouble(t *testing.T) {
	e := newEnv(t)
	e.world()
	e.team()
	q := must(e.r.WorkQueue(e.ctx, QueueQuery{Actor: "Tom", Limit: 200, Order: "classic"}))
	failIf(t, q.Order != "classic" || len(q.Items) == 0, "queue %v", q)
	scores := make([]int, len(q.Items))
	for i, it := range q.Items {
		scores[i] = it.Score
		p := it.Parts
		want := int(math.RoundToEven(100 * (0.45*p["uncertainty"] + 0.25*p["impact"] + 0.30*p["risk"])))
		failIf(t, it.Score != want || len(it.Reasons) == 0, "score of %s: %d, want %d", it.ID, it.Score, want)
		failIf(t, (it.Detail["fact"] != nil) != (it.Kind == "fact"), "only facts carry a fact: %v", it)
	}
	failIf(t, !sort.SliceIsSorted(scores, func(i, j int) bool { return scores[i] > scores[j] }), "scores %v", scores)
	kinds := 0
	for _, k := range []string{"fact", "entity", "class", "property"} {
		kinds += q.Facets[k]
	}
	failIf(t, q.Total != kinds, "total %d, facets %v", q.Total, q.Facets)
	mine := must(e.r.WorkQueue(e.ctx, QueueQuery{Actor: "Maria", Scope: "mine"}))
	failIf(t, mine.Total != 0, "Maria owns nothing yet: %d", mine.Total)
	e.ok(e.r.SetOwner(e.ctx, "c_acc", "Maria", "George"))
	mine = must(e.r.WorkQueue(e.ctx, QueueQuery{Actor: "Maria", Scope: "mine", Limit: 200, Order: "classic"}))
	failIf(t, mine.Total == 0, "Maria owns accounts")
	for _, it := range mine.Items {
		failIf(t, it.Owner != "Maria", "mine holds only what Maria owns: %v", it)
	}
	first := mine.Items[0]
	must(e.r.Tag(e.ctx, first.Kind, first.ID, "ACCEPTED", "Maria"))
	again := must(e.r.WorkQueue(e.ctx, QueueQuery{Actor: "Maria", Scope: "mine", Order: "classic"}))
	failIf(t, again.Total != mine.Total-1, "reviewing takes it off the queue: %d then %d", mine.Total, again.Total)
}

// TestConflictsInTheDataAreFoundAndSettled ports test_conflicts_in_the_data_are_found_and_settled.
func TestConflictsInTheDataAreFoundAndSettled(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	failIf(t, must(e.r.Conflicts(e.ctx))["values"] != 0, "no conflicts at first")
	second := e.fact("Acme Corp", "p_seats", "95", 0.6)
	e.entity("Acme Corp.", "c_plan")
	con := must(e.r.Conflicts(e.ctx))
	failIf(t, con["values"] != 1 || con["duplicates"] < 1, "conflicts %v", con)
	top := must(e.r.WorkQueue(e.ctx, QueueQuery{Kind: "fact", Limit: 1, Order: "classic"})).Items[0]
	failIf(t, !slices.Contains(top.Reasons, "conflicts with another fact"), "top reasons %v", top.Reasons)
	_, failed, err := e.r.TagMany(e.ctx, []TagTarget{{"fact", facts[2]}}, "ACCEPTED", "Tom")
	failIf(t, err != nil || len(failed) > 0, "%v %v", failed, err)
	must(e.r.Tag(e.ctx, "fact", second, "REJECTED", "Tom"))
	failIf(t, must(e.r.Conflicts(e.ctx))["values"] != 0, "settled")
}

// TestAProposalIsVotedOnAndApplied ports test_a_proposal_is_discussed_voted_on_and_applied.
func TestAProposalIsVotedOnAndApplied(t *testing.T) {
	e := newEnv(t)
	e.world()
	e.team()
	before := must(e.reg.Ontology(e.ctx, "")).VersionString()
	ops := []registry.Op{{"op": "rename", "target": "c_plan", "label": "subscription plan"},
		{"op": "add_class", "label": "partner", "definition": "A company that resells our product.",
			"parent": "account"}}
	p, _ := must2(e.r.Propose(e.ctx, "Clearer plan name, and partners", "Sales asked.", ops, "Lena"))
	pid := store.Str(p, "id")
	_, _, err := e.r.Propose(e.ctx, "", "", ops, "Lena")
	failIf(t, !errors.Is(err, ErrInvalid), "a proposal needs a title: %v", err)
	failIf(t, must(e.reg.Ontology(e.ctx, "")).VersionString() != before, "nothing changed yet")
	added := store.List(p, "ops")[1].(map[string]any)
	failIf(t, added["parent"] != "c_acc" || !strings.HasPrefix(store.Str(added, "id"), "cls_"),
		"label resolved, id fixed at proposal time: %v", added)
	_, _, err = e.r.Propose(e.ctx, "x", "", []registry.Op{{"op": "rename", "target": "nothing-like-this",
		"label": "x"}}, "Lena")
	failIf(t, err == nil, "an unknown target is refused")
	must(e.r.Vote(e.ctx, pid, "approve", "Tom"))
	must(e.r.Vote(e.ctx, pid, "changes", "George"))
	_, err = e.r.DecideProposal(e.ctx, pid, "withdraw", "", "Tom")
	failIf(t, !errors.Is(err, ErrForbidden), "only its author can withdraw: %v", err)
	done := must(e.r.DecideProposal(e.ctx, pid, "apply", "agreed in standup", "Maria"))
	failIf(t, store.Str(done, "status") != "applied" || store.Str(done, "decided_by") != "Maria", "%v", done)
	o := must(e.reg.Ontology(e.ctx, ""))
	failIf(t, o.VersionString() == before || store.Str(done, "version_after") != o.VersionString(), "version")
	plan := o.Classes["c_plan"]
	failIf(t, plan.Label != "subscription plan" || !slices.Contains(plan.Aliases, "plan") || !plan.Locked,
		"renamed %v", plan)
	_, err = e.r.DecideProposal(e.ctx, pid, "apply", "", "Maria")
	failIf(t, err == nil || !strings.HasSuffix(err.Error(), "this proposal is already applied"), "%v", err)
	told := false
	for _, x := range must(e.r.Notifications(e.ctx, "Lena")) {
		told = told || strings.Contains(store.Str(x, "text"), "applied your proposal")
	}
	failIf(t, !told, "the author hears it was applied")
	d, _ := must2(e.r.Propose(e.ctx, "Call accounts clients", "", []registry.Op{{"op": "rename", "target": "c_acc",
		"label": "client org"}}, "Lena"))
	dec := must(e.r.DecideProposal(e.ctx, store.Str(d, "id"), "decline", "still needed", "Maria"))
	failIf(t, store.Str(dec, "status") != "declined", "%v", dec)
}

// TestQualityCountsTheVerdicts ports the quality part of test_quality_views_glossary_and_exports.
func TestQualityCountsTheVerdicts(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	n, _, _ := e.r.TagMany(e.ctx, []TagTarget{{"fact", facts[0]}, {"fact", facts[1]}, {"fact", facts[2]},
		{"fact", facts[3]}}, "ACCEPTED", "Tom")
	m, _, _ := e.r.TagMany(e.ctx, []TagTarget{{"fact", facts[4]}, {"fact", facts[5]}}, "REJECTED", "Tom")
	failIf(t, n != 4 || m != 2, "tagged %d %d", n, m)
	q := must(e.r.Quality(e.ctx))
	h := q["headline"].(map[string]any)
	failIf(t, h["checked"] != 6 || h["precision"] != basic.Round(4.0/6, 3), "headline %v", h)
	kept, wrong := 0, 0
	for _, x := range q["bands"].([]any) {
		b := x.(map[string]any)
		kept += b["kept"].(int)
		wrong += b["wrong"].(int)
	}
	failIf(t, kept != 4 || wrong != 2, "bands kept %d wrong %d", kept, wrong)
}

// TestNamesAreKeptAsTheTeamWritesThem hands work, a class and a vote to members named in another case.
func TestNamesAreKeptAsTheTeamWritesThem(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	e.team()
	must(e.r.Assign(e.ctx, []TagTarget{{"fact", facts[0]}}, "tom", "", "Maria"))
	mine := must(e.r.WorkQueue(e.ctx, QueueQuery{Actor: "Tom", Scope: "mine", Order: "classic"}))
	failIf(t, mine.Total != 1 || mine.Items[0].Assignee != "Tom", "Tom's queue: %v", mine.Items)
	failIf(t, len(must(e.r.Notifications(e.ctx, "Tom"))) != 1, "Tom hears of it")
	e.ok(e.r.SetOwner(e.ctx, "c_plan", " maria ", "George"))
	own := must(e.r.OwnerMap(e.ctx, must(e.reg.Ontology(e.ctx, ""))))
	failIf(t, own["c_plan"] != "Maria", "owner %q", own["c_plan"])
	p, _ := must2(e.r.Propose(e.ctx, "Rename", "", []registry.Op{{"op": "rename", "target": "c_plan",
		"label": "subscription"}}, "lena"))
	must(e.r.Vote(e.ctx, store.Str(p, "id"), "changes", "Tom"))
	p = must(e.r.Vote(e.ctx, store.Str(p, "id"), "approve", "tom"))
	v := store.Map(p, "votes")
	failIf(t, store.Str(p, "author") != "Lena" || len(v) != 1 || v["Tom"] != "approve", "one vote each: %v", p)
}

// TestAReplyToAReplyJoinsTheThread answers the second comment of a thread, which was resolved.
func TestAReplyToAReplyJoinsTheThread(t *testing.T) {
	e := newEnv(t)
	e.world()
	e.team()
	acme := e.ids["Acme Corp"]
	root := must(e.r.Comment(e.ctx, "entity", acme, "One", "", "Maria"))
	reply := must(e.r.Comment(e.ctx, "entity", acme, "Two", store.Str(root, "id"), "Tom"))
	must(e.r.Resolve(e.ctx, store.Str(root, "id"), true, "Maria"))
	must(e.r.Comment(e.ctx, "entity", acme, "Three", store.Str(reply, "id"), "George"))
	th := must(e.r.Threads(e.ctx, acme))
	failIf(t, len(th) != 1 || len(th[0].Comments) != 3 || th[0].Resolved, "threads %v", th)
	_, err := e.r.Comment(e.ctx, "entity", e.ids["Globex"], "Elsewhere", store.Str(reply, "id"), "George")
	failIf(t, !errors.Is(err, ErrNotFound), "a thread of another target: %v", err)
}

// TestThePastShowsNoClosedAssignment reads the queue at a past point while an assignment is waiting to be closed.
func TestThePastShowsNoClosedAssignment(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	e.team()
	must(e.r.Assign(e.ctx, []TagTarget{{"fact", facts[0]}, {"fact", facts[1]}}, "Tom", "", "Maria"))
	must(e.r.Tag(e.ctx, "fact", facts[0], "ACCEPTED", "Tom"))
	past := store.WithView(e.ctx, bitemporal.Point{TxAt: store.Now()})
	must(e.r.WorkQueue(past, QueueQuery{Order: "classic"}))
	open := must(e.r.OpenAssignments(past))
	failIf(t, len(open) != 1 || store.Str(open[0], "target_id") != facts[1], "open %v", open)
	n := must(e.r.Store().Count(e.ctx, Assignments, expr.Eq("status", "open")))
	failIf(t, n != 2, "looking at the past closed an assignment")
}

// TestTheFeedNamesWhatWasAssigned skips a target of no known kind and tells of the one after it.
func TestTheFeedNamesWhatWasAssigned(t *testing.T) {
	e := newEnv(t)
	e.world()
	e.team()
	n := must(e.r.Assign(e.ctx, []TagTarget{{"mapping", "zzz"}, {"entity", e.ids["Acme Corp"]}}, "Tom", "", "Maria"))
	text := store.Str(must(e.r.Notifications(e.ctx, "Tom"))[0], "text")
	failIf(t, n != 1 || !strings.Contains(text, "Acme Corp"), "%d: %s", n, text)
}

// TestNobodysQueueIsEmpty asks for the work of a caller without a name.
func TestNobodysQueueIsEmpty(t *testing.T) {
	e := newEnv(t)
	e.world()
	q := must(e.r.WorkQueue(e.ctx, QueueQuery{Scope: "mine", Order: "classic"}))
	failIf(t, q.Total != 0, "%d items are nobody's", q.Total)
}

// TestEveryOpenItemCountsAsRisk opens two kinds of item on one fact and on one entity.
func TestEveryOpenItemCountsAsRisk(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	acme := e.ids["Acme Corp"]
	for _, it := range [][2]string{{"audit", facts[0]}, {"assertion", facts[0]}, {"retype", acme},
		{"duplicate", acme}} {
		e.openItem(it[0], it[1], nil)
	}
	why := map[string][]string{}
	for _, it := range must(e.r.WorkQueue(e.ctx, QueueQuery{Order: "classic", Limit: 200})).Items {
		why[it.ID] = it.Reasons
	}
	failIf(t, !slices.Contains(why[facts[0]], "picked for a spot check"), "fact: %v", why[facts[0]])
	failIf(t, !slices.Contains(why[acme], "seen under two classes"), "entity: %v", why[acme])
}

// TestARefusedChangeCannotBeEdited checks that an edit verdict on a refused change teaches no rule.
func TestARefusedChangeCannotBeEdited(t *testing.T) {
	e := newEnv(t)
	for _, kind := range []string{"lock_conflict", "planned_conflict"} {
		id := e.openItem(kind, "c_plan", map[string]any{"op": map[string]any{"op": "rename", "target": "c_plan",
			"label": "tier"}})
		_, _, err := e.r.DecideItem(e.ctx, id, "edit", "Maria", "", EditIn{})
		failIf(t, !errors.Is(err, ErrInvalid), "%s: %v", kind, err)
		failIf(t, store.Str(must(e.r.Item(e.ctx, id)), "status") != "open", "%s stays open", kind)
	}
	failIf(t, len(must(e.r.ActiveRules(e.ctx, "rejected_op"))) != 0, "a rule was taught")
}

// must2 is must for calls with two results.
func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}
