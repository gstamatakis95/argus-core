// The parts of the demo seed beyond the corpus and the first discussions (team.seed_demo and active.seed_demo):
// an entity under discussion, an open proposal with a vote, two shared views, and a first review history by two
// of the team, answering as the known answers of the synthetic corpus say.

package rest

import (
	"context"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// demoGold is the gold set the demo read and where each of its pieces landed.
type demoGold struct {
	g   *pipeline.Gold
	loc *pipeline.LocatedSet
}

// world is the domains bound to the context's scope, as the evaluation pipeline reads them.
func (d *Domains) world(ctx context.Context) (*pipeline.World, error) {
	w := &pipeline.World{Ctx: ctx, Library: d.Docs}
	var err error
	if w.Reg, err = d.Reg(ctx); err != nil {
		return nil, err
	}
	if w.Ing, err = d.G(ctx); err != nil {
		return nil, err
	}
	if w.K, err = d.K(ctx); err != nil {
		return nil, err
	}
	if w.Rv, err = d.R(ctx); err != nil {
		return nil, err
	}
	w.Docs = extraction.StoredDocs{R: d.Docs, Marks: extraction.NewMemMarks()}
	return w, nil
}

// ingestLocated ingests a gold set's documents as the gold harness does and locates every tagged piece.
func (d *Domains) ingestLocated(ctx context.Context, path string) (*demoGold, error) {
	s, err := gold.Load(path)
	if err != nil {
		return nil, err
	}
	w, err := d.world(ctx)
	if err != nil {
		return nil, err
	}
	g := pipeline.NewGold(s)
	loc, err := pipeline.IngestGold(w, g, g.Docs())
	if err != nil {
		return nil, err
	}
	return &demoGold{g: g, loc: loc}, nil
}

// oracle is what a reviewer who knows the gold answers would say about every fact: keep it or not.
func (d *Domains) oracle(ctx context.Context, dg *demoGold) (map[string]bool, error) {
	w, err := d.world(ctx)
	if err != nil {
		return nil, err
	}
	facts, err := pipeline.StateFacts(w, dg.g, dg.loc, pipeline.DefaultConfig())
	if err != nil {
		return nil, err
	}
	truth := map[[3]string]map[string]bool{}
	for _, v := range dg.loc.All() {
		for _, f := range v.Facts {
			k := [3]string{f.S, f.P, f.O}
			if truth[k] == nil {
				truth[k] = map[string]bool{}
			}
			truth[k][f.Status] = true
		}
	}
	rows, err := w.K.Store().Rows(ctx, knowledge.Assertions, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, a := range rows {
		id := store.Str(a, "id")
		p, ok := facts[id]
		out[id] = ok && truth[[3]string{p.S, p.P, p.O}][p.Status]
	}
	return out, nil
}

// demoLearning lets two of the demo team work through the first fifteen facts of the queue, three at a time,
// then takes their verdicts in, so the Learning screen opens with a history.
func (d *Domains) demoLearning(ctx context.Context, dg *demoGold) (int, error) {
	verdicts, err := d.oracle(ctx, dg)
	if err != nil {
		return 0, err
	}
	r, err := d.R(ctx)
	if err != nil {
		return 0, err
	}
	people := []string{"Tomás Ortiz", "Priya Nair"}
	done := 0
	for done < 15 {
		q, err := r.WorkQueue(ctx, review.QueueQuery{Actor: people[0], Kind: "fact", Limit: 8})
		if err != nil {
			return done, err
		}
		var pg []string
		for _, it := range q.Items {
			if _, ok := verdicts[it.ID]; ok && it.Assignee == "" && len(pg) < 3 {
				pg = append(pg, it.ID)
			}
		}
		if len(pg) == 0 {
			break
		}
		for _, id := range pg {
			tag := "REJECTED"
			if verdicts[id] {
				tag = "ACCEPTED"
			}
			if _, err := r.Tag(ctx, "fact", id, tag, people[(done/3)%len(people)]); err != nil {
				return done, err
			}
			done++
		}
	}
	_, err = r.WorkQueue(ctx, review.QueueQuery{Actor: people[0], Kind: "fact", Limit: 1})
	return done, err
}

// demoEntityThread assigns the entity with the most aliases and asks about them.
func (d *Domains) demoEntityThread(ctx context.Context, r *review.Review) error {
	k, err := d.K(ctx)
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

// demoProposal has the viewer propose a clearer name for a small top-level class, with a vote and a comment.
func (d *Domains) demoProposal(ctx context.Context, r *review.Review, busy []*registry.ClassDef) error {
	k, err := d.K(ctx)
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
	reg, err := d.Reg(ctx)
	if err != nil {
		return err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	for _, c := range o.ActiveClasses() {
		if c.Parent == nil && !c.Locked && inst[c.ID] > 0 && !top[c.ID] {
			return demoRename(ctx, r, c)
		}
	}
	return nil
}

// demoRename proposes the longer name for a class.
func demoRename(ctx context.Context, r *review.Review, c *registry.ClassDef) error {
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

// demoViews saves two shared views.
func demoViews(ctx context.Context, r *review.Review) error {
	if _, err := r.SaveView(ctx, "Low confidence, not yet reviewed", "facts", map[string]any{"review": "UNREVIEWED",
		"conf": "low", "sort": "confidence"}, true, "Maria Keller"); err != nil {
		return err
	}
	_, err := r.SaveView(ctx, "Entities with the most facts to check", "entities",
		map[string]any{"review": "UNREVIEWED", "sort": "facts"}, true, "Maria Keller")
	return err
}
