// The team of the demo with work in flight: owners, assignments, discussions, an open proposal with a vote, and shared
// views.

package demo

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// members are the demo team.
var members = []service.Invented{{Name: "George", Role: "admin"},
	{Name: "Maria Keller", Role: "steward"}, {Name: "Tomás Ortiz", Role: "curator"},
	{Name: "Priya Nair", Role: "curator"}, {Name: "Lena Fischer", Role: "viewer"}}

// team adds the demo team with owners, assignments and discussions (team.seed_demo).
func (d seeder) team(ctx context.Context) error {
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	if ms, err := r.Members(ctx); err != nil || len(ms) > 0 {
		return err
	}
	add := d.Access.Enlist
	if !d.o.Team {
		add = func(ctx context.Context, tenant string, people []service.Invented) error {
			return d.Access.Invent(ctx, tenant, "", people)
		}
	}
	if err := add(ctx, scope.DefaultTenant, members); err != nil {
		return err
	}
	busy, err := d.busyClasses(ctx)
	if err != nil {
		return err
	}
	if err := owners(ctx, r, busy); err != nil {
		return err
	}
	if err := assignWork(ctx, r); err != nil {
		return err
	}
	if err := d.entityThread(ctx, r); err != nil {
		return err
	}
	if len(busy) > 0 {
		if err := classThread(ctx, r, busy[0]); err != nil {
			return err
		}
	}
	if err := d.proposal(ctx, r, busy); err != nil {
		return err
	}
	return views(ctx, r)
}

// owners gives the busiest classes to people.
func owners(ctx context.Context, r *review.Review, busy []*registry.ClassDef) error {
	who := []string{"Maria Keller", "Tomás Ortiz", "Priya Nair", "Maria Keller"}
	for i, c := range busy[:min(len(who), len(busy))] {
		if err := r.SetOwner(ctx, c.ID, who[i], "George"); err != nil {
			return err
		}
	}
	return nil
}

// busyClasses lists the active classes by how many entities they have, most first.
func (d seeder) busyClasses(ctx context.Context) ([]*registry.ClassDef, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active")})
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, e := range ents {
		n[store.Str(e, "class_id")]++
	}
	cs := o.ActiveClasses()
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Label < cs[j].Label })
	sort.SliceStable(cs, func(i, j int) bool { return n[cs[i].ID] > n[cs[j].ID] })
	return cs, nil
}

// assignWork assigns the top facts of the queue and starts a discussion on the first.
func assignWork(ctx context.Context, r *review.Review) error {
	q, err := r.WorkQueue(ctx, review.QueueQuery{Actor: "George", Limit: 8, Order: "classic"})
	if err != nil {
		return err
	}
	var facts []review.TagTarget
	for _, it := range q.Items {
		if it.Kind == "fact" && len(facts) < 3 {
			facts = append(facts, review.TagTarget{Kind: "fact", ID: it.ID})
		}
	}
	if len(facts) == 0 {
		return nil
	}
	note := "Please check these against the call"
	if _, err := r.Assign(ctx, facts, "Tomás Ortiz", note, "Maria Keller"); err != nil {
		return err
	}
	t, err := r.Comment(ctx, "fact", facts[0].ID, "The customer corrects this later in the same call. @[Tomás Ortiz] "+
		"can you read the transcript to the end?", "", "Maria Keller")
	if err != nil {
		return err
	}
	_, err = r.Comment(ctx, "fact", facts[0].ID, "Reading it now. I think the later value is the right one.",
		store.Str(t, "id"), "Tomás Ortiz")
	return err
}

// classThread opens and resolves a discussion on the busiest class.
func classThread(ctx context.Context, r *review.Review, c *registry.ClassDef) error {
	t, err := r.Comment(ctx, "class", c.ID, fmt.Sprintf("The definition of “%s” is one line. Does it include ones "+
		"that are closed or cancelled? People in support will assume it does.", c.Label), "", "Lena Fischer")
	if err != nil {
		return err
	}
	if _, err := r.Comment(ctx, "class", c.ID, "It does. I will say so in the definition.", store.Str(t, "id"),
		"Maria Keller"); err != nil {
		return err
	}
	_, err = r.Resolve(ctx, store.Str(t, "id"), true, "Maria Keller")
	return err
}

// entityThread assigns the entity with the most aliases and asks about them.
func (d seeder) entityThread(ctx context.Context, r *review.Review) error {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	rows, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return err
	}
	var ents []store.Row
	for _, e := range rows {
		if store.Str(e, "status") == "active" {
			ents = append(ents, e)
		}
	}
	if len(ents) == 0 {
		return nil
	}
	sort.SliceStable(ents, func(i, j int) bool { return store.Str(ents[i], "name") < store.Str(ents[j], "name") })
	e := ents[0]
	for _, x := range ents[1:] {
		if len(store.List(x, "aliases")) > len(store.List(e, "aliases")) {
			e = x
		}
	}
	id := store.Str(e, "id")
	if _, err := r.Assign(ctx, []review.TagTarget{{Kind: "entity", ID: id}}, "Priya Nair", "",
		"Maria Keller"); err != nil {
		return err
	}
	_, err = r.Comment(ctx, "entity", id, "Are these aliases really the same thing? Two of them look like separate "+
		"products to me. @[Priya Nair]", "", "George")
	return err
}

// proposal has the viewer propose a clearer name for a small top-level class, with a vote and a comment.
func (d seeder) proposal(ctx context.Context, r *review.Review, busy []*registry.ClassDef) error {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	rows, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return err
	}
	inst := map[string]int{}
	for _, e := range rows {
		if store.Str(e, "status") == "active" {
			inst[store.Str(e, "class_id")]++
		}
	}
	top := map[string]bool{}
	for _, c := range busy[:min(4, len(busy))] {
		top[c.ID] = true
	}
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	for _, c := range o.ActiveClasses() {
		if c.Parent == nil && !c.Locked && inst[c.ID] > 0 && !top[c.ID] {
			return renaming(ctx, r, c)
		}
	}
	return nil
}

// renaming proposes the longer name for a class.
func renaming(ctx context.Context, r *review.Review, c *registry.ClassDef) error {
	def := c.Definition
	if def == "" {
		def = "A " + c.Label + "."
	}
	ops := []registry.Op{{"op": "rename", "target": c.ID, "label": "customer " + c.Label},
		{"op": "set_definition", "target": c.ID, "definition": strings.TrimRight(def, ".") +
			", as the support team uses the term."}}
	p, _, err := r.Propose(ctx, "Call “"+c.Label+"” by the name the support team uses", "Support and sales use "+
		"different words for this. The wiki pages say the longer form, and new joiners keep asking what the short "+
		"one means.", ops, "Lena Fischer")
	if err != nil {
		return err
	}
	pid := store.Str(p, "id")
	if _, err := r.Vote(ctx, pid, "approve", "Tomás Ortiz"); err != nil {
		return err
	}
	_, err = r.Comment(ctx, "proposal", pid, "Fine with the rename. Could we keep the old name as an alias so saved "+
		"queries keep working?", "", "Priya Nair")
	return err
}

// views saves two shared views.
func views(ctx context.Context, r *review.Review) error {
	if _, err := r.SaveView(ctx, "Low confidence, not yet reviewed", "facts", map[string]any{"review": "UNREVIEWED",
		"conf": "low", "sort": "confidence"}, true, "Maria Keller"); err != nil {
		return err
	}
	_, err := r.SaveView(ctx, "Entities with the most facts to check", "entities",
		map[string]any{"review": "UNREVIEWED", "sort": "facts"}, true, "Maria Keller")
	return err
}
