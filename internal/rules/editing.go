// Writing rules. A rule is saved as a draft with whatever is still wrong with it, and published once nothing is.
// Publishing keeps the version for good and gives the graph the whole new set of rules.

package rules

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// maxStart is how many runs publishing may start for what already holds.
const maxStart = 500

// itself is the author of what the service does without a person.
const itself = "argus"

// change runs a change of the rules alone, so that two people do not publish different sets at once.
func (r *Rules) change(ctx context.Context, fn func(ctx context.Context) error) error {
	return r.st.Exclusive(ctx, "rules", fn)
}

// unseen refuses to change a rule that somebody else changed after a person last looked at it. The zero time looks
// away.
func unseen(rule Rule, seen time.Time) error {
	if seen.IsZero() || rule.UpdatedAt.Equal(seen.Truncate(time.Microsecond)) {
		return nil
	}
	return fault.Conflict("%s changed this rule in the meantime, load it again", rule.UpdatedBy)
}

// Save keeps a text as the draft of a rule. Without an id it makes a new rule, named as the text says. Seen is when
// the rule was last changed as far as the person knows.
func (r *Rules) Save(ctx context.Context, by, id, src string, seen time.Time) (Rule, error) {
	head, err := flow.Head(src)
	if err != nil {
		return Rule{}, fault.Invalid("%s", err.Error())
	}
	if id != "" && head.Name != id {
		return Rule{}, fault.Invalid("the name of a saved rule stays %s, make a new rule for another name", id)
	}
	err = r.change(ctx, func(ctx context.Context) error { return r.save(ctx, by, id, src, head, seen) })
	if err != nil {
		return Rule{}, err
	}
	return r.Get(ctx, head.Name)
}

// save writes the draft.
func (r *Rules) save(ctx context.Context, by, id, src string, head *flow.Rule, seen time.Time) error {
	row, err := r.st.Get(ctx, rulesTable, head.Name)
	if err != nil {
		return err
	}
	there := row != nil && store.Str(row, "state") != Deleted
	switch {
	case id == "" && there:
		return fault.Conflict("there is a rule %s already, choose another name", head.Name)
	case id != "" && !there:
		return fault.NotFound("there is no rule %s", id)
	}
	if there {
		if err := unseen(ruleOf(row), seen); err != nil {
			return err
		}
	}
	now := store.Now()
	vals := store.Row{"title": cmp.Or(head.Title, head.Name), "summary": head.Summary, "draft": src, "updated_at": now,
		"updated_by": by}
	if there && store.Str(row, "source") == src {
		vals["draft"] = nil
	}
	kind := "saved"
	if !there {
		kind = "created"
		vals["state"], vals["note"], vals["source"] = Draft, "", ""
		vals["created_at"], vals["created_by"] = now, by
		if row == nil {
			vals["version"] = 0
		}
	}
	if err := put(ctx, r.st, rulesTable, head.Name, vals); err != nil {
		return err
	}
	return r.note(ctx, "rule:"+head.Name, kind, by, "")
}

// set changes a rule.
func (r *Rules) set(ctx context.Context, id, by string, vals store.Row) error {
	vals["updated_at"], vals["updated_by"] = store.Now(), by
	_, err := r.st.Update(ctx, rulesTable, expr.Eq("id", id), "", vals)
	return err
}

// Publishing says how a rule is published. With Now it also starts for what the graph holds already. With Drop the
// runs that were held while it was paused end, else they go on. Seen is when the rule was last changed as far as the
// person knows.
type Publishing struct {
	Now  bool
	Drop bool
	Seen time.Time
}

// Publish makes the draft of a rule live, and says how many runs Now gave. The rule is live here before the graph
// matches against it, so there is never a match of a rule that nobody knows.
func (r *Rules) Publish(ctx context.Context, by, id string, o Publishing) (Rule, int, error) {
	r.catchUp(ctx)
	w, _, err := r.world(ctx)
	if err != nil {
		return Rule{}, 0, err
	}
	g, err := r.graph(ctx)
	if err != nil {
		return Rule{}, 0, err
	}
	var defs []flow.Def
	err = r.change(ctx, func(ctx context.Context) error {
		var err error
		defs, err = r.goLive(ctx, g, w, by, id, o)
		return err
	})
	if err != nil {
		return Rule{}, 0, err
	}
	if err := r.hand(ctx, w); err != nil {
		return Rule{}, 0, err
	}
	if err := r.release(ctx, id, o.Drop); err != nil {
		return Rule{}, 0, err
	}
	started := 0
	if o.Now {
		if started, err = g.StartNow(ctx, defs, 2*maxStart); err != nil {
			return Rule{}, 0, fmt.Errorf("the rule is live, but it did not start for what holds: %w", err)
		}
	}
	r.catchUp(ctx)
	if _, err := r.st.Update(ctx, rulesTable, expr.Eq("id", id), "", store.Row{"live_since": store.Now()}); err != nil {
		return Rule{}, 0, err
	}
	rule, err := r.Get(ctx, id)
	return rule, started, err
}

// goLive writes that the newest text of a rule is live, and gives what the rule waits for.
func (r *Rules) goLive(ctx context.Context, g Graph, w flow.World, by, id string, o Publishing) ([]flow.Def, error) {
	rule, err := r.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := unseen(rule, o.Seen); err != nil {
		return nil, err
	}
	checked, problems := inspect(rule.newest(), w)
	if len(problems) > 0 {
		return nil, fault.Invalid("%s", problems.Error())
	}
	if o.Now {
		n, err := g.WouldStart(ctx, checked.Defs(id, rule.Version))
		if err != nil {
			return nil, err
		}
		if n > maxStart {
			return nil, fault.Invalid("the rule would start for %d things that are already in the graph, "+
				"the most is %d", n, maxStart)
		}
	}
	if rule.Changed || rule.Version == 0 {
		if err := r.keepVersion(ctx, by, &rule); err != nil {
			return nil, err
		}
	}
	if err := r.set(ctx, id, by, store.Row{"state": Live, "note": "", "version": rule.Version,
		"source": rule.newest(), "draft": nil}); err != nil {
		return nil, err
	}
	return checked.Defs(id, rule.Version), r.note(ctx, "rule:"+id, "published", by,
		fmt.Sprintf("version %d", rule.Version))
}

// hand gives the graph every live rule. When that fails the scope is remembered, and catchUp does it.
func (r *Rules) hand(ctx context.Context, w flow.World) error {
	err := r.change(ctx, func(ctx context.Context) error { return r.publishSet(ctx, w) })
	if err != nil {
		r.behind.Store(r.st.Scope(), true)
		return err
	}
	r.behind.Delete(r.st.Scope())
	return nil
}

// keepVersion writes the next version of a rule.
func (r *Rules) keepVersion(ctx context.Context, by string, rule *Rule) error {
	rule.Version++
	_, err := r.st.Insert(ctx, versionsTable, store.Row{"id": versionID(rule.ID, rule.Version), "rule_id": rule.ID,
		"version": rule.Version, "source": rule.newest(), "published_at": store.Now(), "published_by": by})
	return err
}

// versionID names a version.
func versionID(rule string, version int) string {
	return fmt.Sprintf("%s@%d", rule, version)
}

// publishSet gives the graph every live rule. One that does not fit the ontology or the connections any more is
// paused, so it cannot hold up the others.
func (r *Rules) publishSet(ctx context.Context, w flow.World) error {
	rows, err := r.st.Rows(ctx, rulesTable, store.Query{Where: expr.Eq("state", Live),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return err
	}
	defs := []flow.Def{}
	for _, row := range rows {
		rule := ruleOf(row)
		checked, problems := inspect(rule.Source, w)
		if len(problems) > 0 {
			if err := r.stop(ctx, rule.ID, itself, "It no longer fits: "+problems.Error()); err != nil {
				return err
			}
			continue
		}
		defs = append(defs, checked.Defs(rule.ID, rule.Version)...)
	}
	g, err := r.graph(ctx)
	if err != nil {
		return err
	}
	return g.Publish(ctx, defs)
}

// stop writes that a rule is paused, and holds its runs.
func (r *Rules) stop(ctx context.Context, id, by, why string) error {
	if err := r.set(ctx, id, by, store.Row{"state": Paused, "note": why}); err != nil {
		return err
	}
	if _, err := r.st.Update(ctx, runsTable, expr.And(expr.Eq("rule_id", id), expr.Eq("state", RunWaiting)), "",
		store.Row{"state": RunHeld, "updated_at": store.Now()}); err != nil {
		return err
	}
	return r.note(ctx, "rule:"+id, "paused", by, why)
}

// Sync gives the graph the live rules again. It repairs a set that could not be published, and pauses rules that no
// longer fit the ontology.
func (r *Rules) Sync(ctx context.Context) error {
	w, _, err := r.world(ctx)
	if err != nil {
		return err
	}
	return r.hand(ctx, w)
}

// Pause stops a rule. Its open runs stay where they are until it is published again.
func (r *Rules) Pause(ctx context.Context, by, id, why string) (Rule, error) {
	return r.leave(ctx, id, func(ctx context.Context, rule Rule) error {
		if rule.State != Live {
			return fault.Conflict("the rule is not live")
		}
		return r.stop(ctx, id, by, why)
	})
}

// Delete takes a rule away. Its open runs end, and its history stays.
func (r *Rules) Delete(ctx context.Context, by, id string) error {
	_, err := r.leave(ctx, id, func(ctx context.Context, _ Rule) error {
		if err := r.set(ctx, id, by, store.Row{"state": Deleted, "note": "", "draft": nil}); err != nil {
			return err
		}
		if _, err := r.st.Update(ctx, runsTable, expr.And(expr.Eq("rule_id", id), expr.In("state", open...)), "",
			store.Row{"state": RunStopped, "updated_at": store.Now()}); err != nil {
			return err
		}
		return r.note(ctx, "rule:"+id, "deleted", by, "")
	})
	return err
}

// leave changes a rule so that it is not live any more, and publishes the rest.
func (r *Rules) leave(ctx context.Context, id string, fn func(ctx context.Context, rule Rule) error) (Rule, error) {
	w, _, err := r.world(ctx)
	if err != nil {
		return Rule{}, err
	}
	var rule Rule
	err = r.change(ctx, func(ctx context.Context) error {
		var err error
		if rule, err = r.row(ctx, id); err != nil {
			return err
		}
		return fn(ctx, rule)
	})
	if err != nil {
		return Rule{}, err
	}
	if err := r.hand(ctx, w); err != nil {
		return Rule{}, err
	}
	if rule, err = r.row(ctx, id); err == nil {
		look(&rule, w)
	}
	if rule.ID == "" {
		return rule, nil
	}
	return rule, err
}

// Restore makes an earlier version the draft of a rule.
func (r *Rules) Restore(ctx context.Context, by, id string, version int) (Rule, error) {
	row, err := r.st.Get(ctx, versionsTable, versionID(id, version))
	if err != nil {
		return Rule{}, err
	}
	if row == nil {
		return Rule{}, fault.NotFound("rule %s has no version %d", id, version)
	}
	return r.Save(ctx, by, id, store.Str(row, "source"), time.Time{})
}

// uses lists the live rules that call a tool.
func (r *Rules) uses(ctx context.Context, w flow.World, tool func(name string) bool) ([]string, error) {
	rows, err := r.st.Rows(ctx, rulesTable, store.Query{Where: expr.Eq("state", Live)})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, row := range rows {
		if rule, _ := inspect(store.Str(row, "source"), w); rule != nil && slices.ContainsFunc(rule.Tools(), tool) {
			out = append(out, store.Str(row, "id"))
		}
	}
	return out, nil
}

// Resume publishes the live rules again, takes the matches that were left and ends the waiting of runs whose job is
// dead, when the scope has rules at all. A process calls it when it starts to work.
func (r *Rules) Resume(ctx context.Context) error {
	n, err := r.st.Count(ctx, rulesTable, expr.Ne("state", Draft))
	if err != nil || n == 0 {
		return err
	}
	if err := r.Sync(ctx); err != nil {
		return err
	}
	if err := r.revive(ctx); err != nil {
		return err
	}
	_, err = r.Follow(ctx)
	return err
}

// Checked is a text with what is wrong with it. Form is the text as a form, when a form can show all of it.
type Checked struct {
	Rule
	Form *flow.Form `json:"form"`
}

// CheckForm writes a form as a text and checks it. A form that is not complete yet stays a form.
func (r *Rules) CheckForm(ctx context.Context, f flow.Form) (Checked, error) {
	src, err := flow.WriteForm(f)
	if err != nil {
		return Checked{}, fault.Invalid("%v", err)
	}
	out, err := r.Check(ctx, src)
	out.Form = &f
	return out, err
}

// Check says what is wrong with a text, and what it waits for and does.
func (r *Rules) Check(ctx context.Context, src string) (Checked, error) {
	w, _, err := r.world(ctx)
	if err != nil {
		return Checked{}, err
	}
	rule := Rule{Source: src}
	if head, err := flow.Head(src); err == nil {
		rule.ID, rule.Title, rule.Summary = head.Name, head.Title, head.Summary
	}
	look(&rule, w)
	return Checked{Rule: rule, Form: flow.ReadForm(src)}, nil
}
