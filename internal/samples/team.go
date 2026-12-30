// The made-up team of a sample and what an agent suggests to it. The people have names and roles in the namespace of
// the sample only, nobody can sign in as one, and they leave with it.

package samples

import (
	"context"
	"fmt"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// team has the team do its work.
func (r *replay) team(ctx context.Context) error {
	t := r.s.Team
	var people []service.Invented
	for _, p := range t.People {
		people = append(people, service.Invented{Name: p.Name, Role: p.Role})
	}
	if err := r.Access.Invent(ctx, r.sc.Tenant, r.sc.Namespace, people); err != nil {
		return err
	}
	rv, err := r.Review.For(ctx, r.sc)
	if err != nil {
		return err
	}
	for class, who := range t.Owners {
		if err := rv.SetOwner(ctx, class, who, Author); err != nil {
			return err
		}
	}
	for _, x := range t.Checked {
		id, err := r.fact(ctx, x.On)
		if err != nil {
			return err
		}
		if _, err := rv.Tag(ctx, "fact", id, "ACCEPTED", x.By); err != nil {
			return err
		}
	}
	if err := r.discuss(ctx, rv, t); err != nil {
		return err
	}
	if err := propose(ctx, rv, t.Proposal); err != nil {
		return err
	}
	if err := r.join(ctx, rv, t.Joined); err != nil {
		return err
	}
	for _, v := range t.Views {
		if _, err := rv.SaveView(ctx, v.Name, v.View, v.Query, true, v.By); err != nil {
			return err
		}
	}
	return nil
}

// join merges classes, and retires the properties of the one that goes when no fact uses them.
func (r *replay) join(ctx context.Context, rv *review.Review, all []Joined) error {
	for _, x := range all {
		o, err := r.reg.Ontology(ctx, "")
		if err != nil {
			return err
		}
		from, into := o.FindClass(x.From), o.FindClass(x.Into)
		if from == nil || into == nil {
			return fmt.Errorf("no class %s or %s to merge", x.From, x.Into)
		}
		ops := []registry.Op{{"op": "merge", "source": from.ID, "target": into.ID}}
		for _, p := range o.ActiveProperties("") {
			if p.Domain != from.ID {
				continue
			}
			n, err := r.k.Store().Count(ctx, knowledge.Assertions, expr.And(
				expr.Eq("property_id", p.ID), expr.In("status", "committed", "pending")))
			if err != nil {
				return err
			}
			if n == 0 {
				ops = append(ops, registry.Op{"op": "deprecate", "target": p.ID})
			}
		}
		if _, err := rv.Edit(ctx, ops, "human", x.By, x.Why); err != nil {
			return err
		}
	}
	return nil
}

// target is the kind and id of what something is about.
func (r *replay) target(ctx context.Context, x On) (kind, id string, err error) {
	switch {
	case x.Class != "":
		return "class", x.Class, nil
	case x.Thing != "":
		id, err = r.entity(ctx, x.Thing)
		return "entity", id, err
	}
	id, err = r.fact(ctx, x)
	return "fact", id, err
}

// discuss hands work over and holds the discussions.
func (r *replay) discuss(ctx context.Context, rv *review.Review, t Team) error {
	for _, x := range t.Assigned {
		kind, id, err := r.target(ctx, x.On)
		if err != nil {
			return err
		}
		if _, err := rv.Assign(ctx, []review.TagTarget{{Kind: kind, ID: id}}, x.To, x.Note, x.By); err != nil {
			return err
		}
	}
	for _, x := range t.Talks {
		kind, id, err := r.target(ctx, x.On)
		if err != nil {
			return err
		}
		if err := talk(ctx, rv, kind, id, x); err != nil {
			return err
		}
	}
	return nil
}

// talk holds one discussion.
func talk(ctx context.Context, rv *review.Review, kind, id string, x Talk) error {
	thread := ""
	for _, l := range x.Lines {
		c, err := rv.Comment(ctx, kind, id, l.Says, thread, l.By)
		if err != nil {
			return err
		}
		if thread == "" {
			thread = store.Str(c, "id")
		}
	}
	if x.Settled == "" {
		return nil
	}
	_, err := rv.Resolve(ctx, thread, true, x.Settled)
	return err
}

// propose puts a change to the vote.
func propose(ctx context.Context, rv *review.Review, x Proposal) error {
	if x.Title == "" {
		return nil
	}
	p, _, err := rv.Propose(ctx, x.Title, x.Why, slices.Clone(x.Ops), x.By)
	if err != nil {
		return err
	}
	id := store.Str(p, "id")
	for _, who := range x.Yes {
		if _, err := rv.Vote(ctx, id, "approve", who); err != nil {
			return err
		}
	}
	return talk(ctx, rv, "proposal", id, Talk{Lines: x.Lines})
}

// agents hands in what agents suggest.
func (r *replay) agents(ctx context.Context) error {
	rv, err := r.Review.For(ctx, r.sc)
	if err != nil {
		return err
	}
	for _, x := range r.s.Agents.Suggested {
		got, err := rv.SuggestFact(ctx, review.FactClaim{Claim: r.claim(x.Claim), Subject: x.Subject,
			Property: x.Property, Object: x.Object})
		if err := waiting(got, err); err != nil {
			return fmt.Errorf("%s: %w", x.Subject, err)
		}
	}
	for _, x := range r.s.Agents.Wrong {
		id, err := r.fact(ctx, x.On)
		if err != nil {
			return err
		}
		got, err := rv.ReportWrong(ctx, review.WrongClaim{Claim: r.claim(x.Claim), FactID: id, EndedOn: x.Ended})
		if err := waiting(got, err); err != nil {
			return fmt.Errorf("%s: %w", x.On.About, err)
		}
	}
	return nil
}

// waiting checks that a suggestion waits for a person.
func waiting(got *review.Received, err error) error {
	if err == nil && got.Status != "waiting" {
		err = fmt.Errorf("the suggestion is %s: %s", got.Status, got.Note)
	}
	return err
}

// claim is a claim in the words of the review, with the id that its document has here.
func (r *replay) claim(c Claim) review.Claim {
	out := review.Claim{Agent: c.Agent, Why: c.Why, Quote: c.Quote}
	for id, source := range r.docs {
		if source == c.Source {
			out.DocID = id
		}
	}
	return out
}
