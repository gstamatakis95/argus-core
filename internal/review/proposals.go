// Schema change proposals (team.propose, vote and decide): a person proposes ops by label or id, the team votes,
// and a steward applies them as a person's edit (so they lock what they touch) or declines them. The author may
// withdraw.

package review

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// itoa formats a whole number.
func itoa(n int) string {
	return strconv.Itoa(n)
}

// deepCopy copies ops through JSON.
func deepCopy(ops []registry.Op) []registry.Op {
	b, _ := json.Marshal(ops)
	var out []registry.Op
	_ = json.Unmarshal(b, &out)
	return out
}

// resolveRefs turns the labels an op names into ids. It returns the problem when a label names nothing.
func resolveRefs(op registry.Op, o *registry.Ontology) string {
	for _, f := range []string{"target", "source", "parent", "a", "b", "domain", "range"} {
		v, ok := op[f].(string)
		if !ok || o.Get(v) != nil || (f == "range" && op["kind"] == "data") {
			continue
		}
		var id string
		if c := o.FindClass(v); c != nil {
			id = c.ID
		} else if f != "range" {
			if p := o.FindProperty(v, ""); p != nil {
				id = p.ID
			}
		}
		if id == "" {
			if f == "range" && registry.Kind(op) == "set_domain_range" {
				continue
			}
			return "nothing in the ontology is called “" + v + "”"
		}
		op[f] = id
	}
	return ""
}

// fixIDs gives a new class or property, and the parts of a split, the ids they will keep.
func fixIDs(op registry.Op) {
	k := registry.Kind(op)
	if _, ok := op["id"]; !ok && (k == "add_class" || k == "add_property") {
		prefix := "prp"
		if k == "add_class" {
			prefix = "cls"
		}
		op["id"] = textutil.NewID(prefix)
	}
	if parts, ok := op["into"].([]any); ok {
		for _, part := range parts {
			if pm, ok := part.(map[string]any); ok && pm["id"] == nil {
				pm["id"] = textutil.NewID("cls")
			}
		}
	}
}

// ResolveOps turns labels into ids, gives new elements ids and dry-runs the ops: it returns the ops that would
// apply and the problems of the rest.
func (r *Review) ResolveOps(ctx context.Context, ops []registry.Op) ([]registry.Op, []string, error) {
	if err := r.needSchema(); err != nil {
		return nil, nil, err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, nil, err
	}
	problems := []string{}
	var ready []registry.Op
	for _, op := range deepCopy(ops) {
		if p := resolveRefs(op, o); p != "" {
			problems = append(problems, p)
			continue
		}
		if err := MovesLater(op); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		fixIDs(op)
		ready = append(ready, op)
	}
	applied, failed, err := r.schema.DryRun(ctx, deepCopy(ready))
	if err != nil {
		return nil, nil, err
	}
	bad := map[int]bool{}
	for _, f := range failed {
		bad[f.Index] = true
		problems = append(problems, f.Err)
	}
	valid := make([]registry.Op, 0, len(applied))
	for i, op := range ready {
		if !bad[i] {
			valid = append(valid, op)
		}
	}
	return valid, problems, nil
}

// Propose opens a proposal. It needs a title and at least one op that applies.
func (r *Review) Propose(ctx context.Context, title, rationale string, ops []registry.Op, actor string) (
	store.Row, []string, error) {
	valid, problems, err := r.ResolveOps(ctx, ops)
	if err != nil {
		return nil, nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" || len(valid) == 0 {
		if len(problems) > 0 {
			return nil, nil, fault.Invalid("%s", problems[0])
		}
		return nil, nil, fault.Invalid("a proposal needs a title and at least one change")
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, nil, err
	}
	if actor, err = r.teamName(ctx, actor); err != nil {
		return nil, nil, err
	}
	ctx = r.acting(ctx, actor, "propose")
	pid, err := r.st.Insert(ctx, Proposals, store.Row{"id": textutil.NewID("tea"), "title": title,
		"rationale": strings.TrimSpace(rationale), "ops": valid, "status": "open", "author": actor,
		"base_version": o.VersionString(), "votes": map[string]any{}})
	if err != nil {
		return nil, nil, err
	}
	link := "#/proposals/" + pid
	if err := r.event(ctx, "proposal", actor, "proposed “"+title+"”", link, pid); err != nil {
		return nil, nil, err
	}
	if err := r.tellProposal(ctx, o, valid, title, link, actor); err != nil {
		return nil, nil, err
	}
	p, err := r.st.Get(ctx, Proposals, pid)
	return p, problems, err
}

// tellProposal tells the owners of what a proposal touches and every steward and admin.
func (r *Review) tellProposal(ctx context.Context, o *registry.Ontology, ops []registry.Op, title, link,
	actor string) error {
	own, err := r.OwnerMap(ctx, o)
	if err != nil {
		return err
	}
	var tell []string
	add := func(m string) {
		if !slices.Contains(tell, m) {
			tell = append(tell, m)
		}
	}
	for _, op := range ops {
		for _, id := range registry.Touched(op) {
			if w := own[id]; w != "" {
				add(w)
			}
		}
	}
	ms, err := r.Members(ctx)
	if err != nil {
		return err
	}
	for _, m := range ms {
		if m.Can(access.OntologyEdit) {
			add(m.Name)
		}
	}
	for _, m := range tell {
		if err := r.notify(ctx, m, "proposal", actor+" proposed “"+title+"”", link, actor); err != nil {
			return err
		}
	}
	return nil
}

// ProposalsList lists the proposals in a state (every state when empty), newest first, at most 200.
func (r *Review) ProposalsList(ctx context.Context, state string) ([]store.Row, error) {
	if err := r.reopen(ctx, Proposals); err != nil {
		return nil, err
	}
	var where expr.Expr
	if state != "" {
		where = InState(state)
	}
	rows, err := r.rows(ctx, Proposals, where)
	if err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	return shownAll(rows[:min(200, len(rows))]), nil
}

// Proposal reads one proposal, nil when there is none.
func (r *Review) Proposal(ctx context.Context, id string) (store.Row, error) {
	if err := r.reopen(ctx, Proposals); err != nil {
		return nil, err
	}
	p, err := r.st.Get(ctx, Proposals, id)
	if err != nil || p == nil {
		return nil, err
	}
	return Shown(p), nil
}

// castVote puts a vote among the others of an open proposal and returns the proposal as it was. Votes on one
// proposal are taken one at a time, since they are kept in one row.
func (r *Review) castVote(ctx context.Context, pid, vote, actor string) (store.Row, error) {
	var p store.Row
	err := r.st.Exclusive(ctx, "vote:"+pid, func(ctx context.Context) error {
		var err error
		if p, err = r.st.Get(ctx, Proposals, pid); err != nil {
			return err
		}
		if p == nil {
			return fault.Missing(pid)
		}
		votes := map[string]any{}
		for k, v := range store.Map(p, "votes") {
			if !textutil.SameName(k, actor) {
				votes[k] = v
			}
		}
		if vote != "none" {
			votes[actor] = vote
		}
		n, err := r.update(ctx, Proposals, expr.And(expr.Eq("id", pid), expr.Eq("status", "open")),
			store.Row{"votes": votes})
		if err == nil && n == 0 {
			return fault.Invalid("this proposal is closed")
		}
		return err
	})
	return p, err
}

// Vote records a member's vote on an open proposal: approve, changes or none (taking a vote back).
func (r *Review) Vote(ctx context.Context, pid, vote, actor string) (store.Row, error) {
	if vote != "approve" && vote != "changes" && vote != "none" {
		return nil, fault.Invalid("vote approve, changes or none")
	}
	actor, err := r.teamName(ctx, actor)
	if err != nil {
		return nil, err
	}
	ctx = r.acting(ctx, actor, "vote")
	p, err := r.castVote(ctx, pid, vote, actor)
	if err != nil {
		return nil, err
	}
	if vote != "none" {
		say := "asked for changes to"
		if vote == "approve" {
			say = "approved"
		}
		title, link := store.Str(p, "title"), "#/proposals/"+pid
		if err := r.event(ctx, "vote", actor, say+" “"+title+"”", link, pid); err != nil {
			return nil, err
		}
		if err := r.notify(ctx, store.Str(p, "author"), "vote", actor+" "+say+" your proposal “"+title+"”", link,
			actor); err != nil {
			return nil, err
		}
	}
	return r.st.Get(ctx, Proposals, pid)
}

// DecideProposal applies, declines or withdraws an open proposal. Only its author may withdraw it. Applying it
// fails when none of its ops apply any more. It returns the proposal and, when it was applied, what that did.
func (r *Review) DecideProposal(ctx context.Context, pid, action, note, actor string) (store.Row, *Edited, error) {
	if err := r.reopen(ctx, Proposals); err != nil {
		return nil, nil, err
	}
	p, err := r.st.Get(ctx, Proposals, pid)
	if err != nil {
		return nil, nil, err
	}
	if p == nil {
		return nil, nil, fault.Missing(pid)
	}
	if s := store.Str(p, "status"); s != "open" {
		return nil, nil, takenError("this proposal", s)
	}
	if actor, err = r.teamName(ctx, actor); err != nil {
		return nil, nil, err
	}
	if action != "withdraw" {
		if err := onlyPerson(ctx); err != nil {
			return nil, nil, err
		}
	}
	ctx = r.acting(ctx, actor, "decide proposal")
	switch action {
	case "withdraw", "decline":
		p, err = r.closeProposal(ctx, p, action, note, actor)
		return p, nil, err
	case "apply":
		return r.applyProposal(ctx, p, note, actor)
	}
	return nil, nil, fault.Invalid("unknown action %s", action)
}

// claimProposal gives an open proposal its next status, unless someone else decided it first. It returns what it set.
func (r *Review) claimProposal(ctx context.Context, p store.Row, status, note, actor string) (store.Row, error) {
	vals := store.Row{"status": status, "decided_by": actor, "decided_at": store.Now(), "decision_note": note}
	won, err := r.claim(ctx, Proposals, p, vals)
	if err != nil || won {
		return vals, err
	}
	now, err := r.st.Get(ctx, Proposals, store.Str(p, "id"))
	if err != nil {
		return nil, err
	}
	return nil, takenError("this proposal", store.Str(now, "status"))
}

// applyProposal applies a proposal's ops as a person's edit, and tells its author what was refused. When none applies
// the proposal stays open.
func (r *Review) applyProposal(ctx context.Context, p store.Row, note, actor string) (store.Row, *Edited, error) {
	pid, title, author := store.Str(p, "id"), store.Str(p, "title"), store.Str(p, "author")
	link := "#/proposals/" + pid
	claimed, err := r.claimProposal(ctx, p, deciding, note, actor)
	if err != nil {
		return nil, nil, err
	}
	res, err := r.proposedOps(ctx, p, actor)
	if err != nil {
		return nil, nil, r.release(ctx, Proposals, p, claimed, err)
	}
	if err := r.finish(ctx, Proposals, p, claimed, store.Row{"status": "applied",
		"changeset_id": res.ChangesetID, "version_after": res.Version}); err != nil {
		return nil, nil, err
	}
	left := ""
	if n := len(res.Failed); n > 0 {
		left = fmt.Sprintf(". %d of %d changes were refused: %s", n, n+res.Applied, reasons(res.Failed))
	}
	if err := r.event(ctx, "proposal", actor, "applied “"+title+"” as version "+res.Version+left, link,
		pid); err != nil {
		return nil, nil, err
	}
	if err := r.notify(ctx, author, "proposal", actor+" applied your proposal “"+title+
		"”. The ontology is now version "+res.Version+left, link, actor); err != nil {
		return nil, nil, err
	}
	p, err = r.st.Get(ctx, Proposals, pid)
	return p, res, err
}

// reasons says why ops were refused.
func reasons(failed []Refused) string {
	out := make([]string, len(failed))
	for i, f := range failed {
		out[i] = f.Error
	}
	return strings.Join(out, ", ")
}

// proposedOps carries out the ops of a proposal and returns what they did. It fails when none applies.
func (r *Review) proposedOps(ctx context.Context, p store.Row, actor string) (*Edited, error) {
	var ops []registry.Op
	for _, op := range store.List(p, "ops") {
		if m, ok := op.(map[string]any); ok {
			ops = append(ops, m)
		}
	}
	res, err := r.HumanOps(ctx, deepCopy(ops), actor, "Proposal “"+store.Str(p, "title")+"” by "+
		store.Str(p, "author"))
	if err == nil && res.Applied == 0 {
		err = fault.Invalid("none of the changes apply any more: %s", reasons(res.Failed))
	}
	return res, err
}

// closeProposal withdraws or declines a proposal.
func (r *Review) closeProposal(ctx context.Context, p store.Row, action, note, actor string) (store.Row, error) {
	pid, title, author := store.Str(p, "id"), store.Str(p, "title"), store.Str(p, "author")
	link := "#/proposals/" + pid
	status := "declined"
	if action == "withdraw" {
		if !textutil.SameName(author, actor) {
			return nil, fault.Forbidden("only its author can withdraw a proposal")
		}
		status = "withdrawn"
	}
	if _, err := r.claimProposal(ctx, p, status, note, actor); err != nil {
		return nil, err
	}
	verb := map[string]string{"withdrawn": "withdrew", "declined": "declined"}[status]
	if err := r.event(ctx, "proposal", actor, verb+" “"+title+"”", link, pid); err != nil {
		return nil, err
	}
	if status == "declined" {
		text := actor + " declined your proposal “" + title + "”"
		if note != "" {
			text += ": " + note
		}
		if err := r.notify(ctx, author, "proposal", text, link, actor); err != nil {
			return nil, err
		}
	}
	return r.st.Get(ctx, Proposals, pid)
}
