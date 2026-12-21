// Schema change proposals (team.propose, vote and decide): a person proposes ops by label or id, the team votes,
// and a steward applies them as a person's edit (so they lock what they touch) or declines them; the author may
// withdraw.

package review

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/registry"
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

// resolveRefs turns the labels an op names into ids; it returns the problem when a label names nothing.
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

// Propose opens a proposal; it needs a title and at least one op that applies.
func (r *Review) Propose(ctx context.Context, title, rationale string, ops []registry.Op, actor string) (
	store.Row, []string, error) {
	valid, problems, err := r.ResolveOps(ctx, ops)
	if err != nil {
		return nil, nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" || len(valid) == 0 {
		if len(problems) > 0 {
			return nil, nil, invalid("%s", problems[0])
		}
		return nil, nil, invalid("a proposal needs a title and at least one change")
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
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
	ms, err := r.rows(ctx, Members, expr.Eq("active", true))
	if err != nil {
		return err
	}
	for _, m := range ms {
		if Rank(store.Str(m, "role")) >= 2 {
			add(store.Str(m, "name"))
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
	var where expr.Expr
	if state != "" {
		where = expr.Eq("status", state)
	}
	rows, err := r.rows(ctx, Proposals, where)
	if err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	return rows[:min(200, len(rows))], nil
}

// Vote records a member's vote on an open proposal: approve, changes or none (taking a vote back).
func (r *Review) Vote(ctx context.Context, pid, vote, actor string) (store.Row, error) {
	p, err := r.st.Get(ctx, Proposals, pid)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, notFound(pid)
	}
	if store.Str(p, "status") != "open" {
		return nil, invalid("this proposal is closed")
	}
	if vote != "approve" && vote != "changes" && vote != "none" {
		return nil, invalid("vote approve, changes or none")
	}
	votes := map[string]any{}
	for k, v := range store.Map(p, "votes") {
		votes[k] = v
	}
	delete(votes, actor)
	if vote != "none" {
		votes[actor] = vote
	}
	ctx = r.acting(ctx, actor, "vote")
	if _, err := r.update(ctx, Proposals, expr.Eq("id", pid), store.Row{"votes": votes}); err != nil {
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

// DecideProposal applies, declines or withdraws an open proposal. Only its author may withdraw it; applying it
// fails when none of its ops apply any more.
func (r *Review) DecideProposal(ctx context.Context, pid, action, note, actor string) (store.Row, error) {
	p, err := r.st.Get(ctx, Proposals, pid)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, notFound(pid)
	}
	if s := store.Str(p, "status"); s != "open" {
		return nil, invalid("this proposal is already %s", s)
	}
	title, link, author := store.Str(p, "title"), "#/proposals/"+pid, store.Str(p, "author")
	ctx = r.acting(ctx, actor, "decide proposal")
	switch action {
	case "withdraw", "decline":
		return r.closeProposal(ctx, p, action, note, actor)
	case "apply":
	default:
		return nil, invalid("unknown action %s", action)
	}
	var ops []registry.Op
	for _, op := range store.List(p, "ops") {
		if m, ok := op.(map[string]any); ok {
			ops = append(ops, m)
		}
	}
	res, err := r.HumanOps(ctx, deepCopy(ops), actor, "Proposal “"+title+"” by "+author)
	if err != nil {
		return nil, err
	}
	if res["applied"] == 0 {
		var errs []string
		for _, f := range res["failed"].([]any) {
			errs = append(errs, f.(map[string]any)["error"].(string))
		}
		return nil, invalid("none of the changes apply any more: %s", strings.Join(errs, "; "))
	}
	version, _ := res["version"].(string)
	if _, err := r.update(ctx, Proposals, expr.Eq("id", pid), store.Row{"status": "applied", "decided_by": actor,
		"decided_at": store.Now(), "decision_note": note, "changeset_id": res["changeset_id"],
		"version_after": version}); err != nil {
		return nil, err
	}
	if err := r.event(ctx, "proposal", actor, "applied “"+title+"” as version "+version, link, pid); err != nil {
		return nil, err
	}
	if err := r.notify(ctx, author, "proposal", actor+" applied your proposal “"+title+
		"”. The ontology is now version "+version, link, actor); err != nil {
		return nil, err
	}
	return r.st.Get(ctx, Proposals, pid)
}

// closeProposal withdraws or declines a proposal.
func (r *Review) closeProposal(ctx context.Context, p store.Row, action, note, actor string) (store.Row, error) {
	pid, title, author := store.Str(p, "id"), store.Str(p, "title"), store.Str(p, "author")
	link := "#/proposals/" + pid
	status := "declined"
	if action == "withdraw" {
		if author != actor {
			return nil, fmt.Errorf("%w: only its author can withdraw a proposal", ErrForbidden)
		}
		status = "withdrawn"
	}
	if _, err := r.update(ctx, Proposals, expr.Eq("id", pid), store.Row{"status": status, "decided_by": actor,
		"decided_at": store.Now(), "decision_note": note}); err != nil {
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
