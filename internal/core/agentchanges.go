// The changes agents make over MCP. Each can be tried first: it runs, what it would change is shown, and it is taken
// back at once. Each is kept with the versions it replaced, so that the agent or a person can undo it later. What a
// person changes in the workbench is kept the same way, for the Undo it offers.

package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

const (
	// maxShown is the most things of a change that are listed one by one.
	maxShown = 20
	// changeSets is the kind of the ontology's change sets, which know how to undo themselves.
	changeSets = "change_sets"
	// ByPerson is the operation of a change that a person made in the workbench, kept so that they can undo it.
	ByPerson = "workbench"
)

// ErrNoChange is a change that is not on record.
var ErrNoChange = errors.New("there is no such change, list_agent_changes lists them")

// Touched is one thing of a change, for an agent or a person to read.
type Touched struct {
	What   string         `json:"what"`
	ID     string         `json:"id"`
	Label  string         `json:"label"`
	How    string         `json:"how"`
	Fields map[string]any `json:"fields,omitempty"`
}

// Summary is what a change touches: the things people know, one by one, and how many there are of each kind. DecidedBy
// is the person who told the agent to make it, when one did.
type Summary struct {
	Counts    map[string]int `json:"counts"`
	Things    []Touched      `json:"things"`
	More      int            `json:"more,omitempty"`
	DecidedBy string         `json:"decided_by,omitempty"`
}

// shownKinds are the kinds of thing a summary lists, under the names people know them by. The rest are bookkeeping.
var shownKinds = map[string]string{"assertions": "fact", "entities": "entity", "class": "class",
	"property": "property", "review_tags": "review status", "review_items": "review item", "rules": "guidance",
	"fact_suggestions": "suggestion", "team_comments": "comment", "team_assignments": "assignment",
	"team_owners": "owner", "team_proposals": "proposal", "team_views": "view",
	"alignments": "match", "entity_summaries": "summary"}

// passing are the kinds that tell people what happened. They stay when a change is undone.
var passing = []string{review.Notifications.Name, review.Events.Name}

// changeable are the stores that a change can be tried in and taken back from, bound to a scope.
func (d *Domains) changeable(ctx context.Context, sc scope.Scope) ([]*store.Store, error) {
	all := []*store.Store{d.RegStore, d.Knowledge.Store(), d.Review.Store(), d.Extraction.St, d.Aligner.St,
		d.Alerts.Store()}
	for i, st := range all {
		b, err := st.For(ctx, sc)
		if err != nil {
			return nil, err
		}
		all[i] = b
	}
	return all, nil
}

// within runs fn in one transaction of each store, opened by open.
func within(ctx context.Context, sts []*store.Store, open func(*store.Store, context.Context,
	func(context.Context) error) error, fn func(context.Context) error) error {
	if len(sts) == 0 {
		return fn(ctx)
	}
	return open(sts[0], ctx, func(ctx context.Context) error { return within(ctx, sts[1:], open, fn) })
}

// Together runs a change that writes to several stores. All of it is kept, or nothing when it fails.
func (d *Domains) Together(ctx context.Context, fn func(ctx context.Context) error) error {
	sts, err := d.changeable(ctx, scope.Of(ctx))
	if err != nil {
		return err
	}
	return within(ctx, sts, (*store.Store).InTx, fn)
}

// TryChange runs a change, says what it would touch and takes it back.
func (d *Domains) TryChange(ctx context.Context, sc scope.Scope, run func(ctx context.Context)) (*Summary, error) {
	sts, err := d.changeable(ctx, sc)
	if err != nil {
		return nil, err
	}
	ctx, rec := store.Keeping(ctx)
	if err := within(ctx, sts, (*store.Store).Try, func(ctx context.Context) error {
		run(ctx)
		return nil
	}); err != nil {
		return nil, err
	}
	return d.summary(scope.With(ctx, sc), rec.Changes())
}

// KeepChange runs a change and keeps what it touched. The id is empty when it touched nothing.
func (d *Domains) KeepChange(ctx context.Context, sc scope.Scope, operation, actor string,
	run func(ctx context.Context)) (string, error) {
	kept, rec := store.Keeping(ctx)
	run(kept)
	things := slices.DeleteFunc(rec.Changes(), func(k store.Kept) bool { return slices.Contains(passing, k.Kind) })
	if len(things) == 0 {
		return "", nil
	}
	ctx = scope.With(ctx, sc)
	sum, err := d.summary(ctx, things)
	if err != nil {
		return "", err
	}
	if access.Decided(ctx) {
		sum.DecidedBy = actor
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return "", err
	}
	return r.Store().Insert(ctx, review.AgentChanges, store.Row{"operation": operation, "actor": actor,
		"things": store.Normalize(things), "summary": store.Normalize(sum)})
}

// summary says what a change touched.
func (d *Domains) summary(ctx context.Context, ks []store.Kept) (*Summary, error) {
	out := &Summary{Counts: map[string]int{}, Things: []Touched{}}
	a, err := d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	label, err := a.Labeller(ctx, newEntities(ks))
	if err != nil {
		return nil, err
	}
	for _, k := range ks {
		what := shownKinds[k.Kind]
		if what == "" {
			continue
		}
		out.Counts[what]++
		if len(out.Things) == maxShown {
			out.More++
			continue
		}
		data := k.New
		t := Touched{What: what, ID: k.ID, How: "changed", Fields: store.FieldsChanged(k)}
		switch {
		case len(k.Was) == 0:
			t.How, t.Fields = "added", nil
		case k.Gone:
			t.How, t.Fields, data = "removed", nil, k.Old
		}
		t.Label = label(k.Kind, data)
		out.Things = append(out.Things, t)
	}
	return out, nil
}

// newEntities are the entities a change wrote. One that was only tried is nowhere else.
func newEntities(ks []store.Kept) []store.Row {
	var out []store.Row
	for _, k := range ks {
		if k.Kind == "entities" && k.New != nil {
			out = append(out, k.New)
		}
	}
	return out
}

// AgentChange is a change on record.
type AgentChange struct {
	ID        string   `json:"id"`
	Operation string   `json:"operation"`
	By        string   `json:"by"`
	Who       string   `json:"who,omitempty"`
	At        string   `json:"at"`
	UndoneBy  string   `json:"undone_by,omitempty"`
	UndoneAt  string   `json:"undone_at,omitempty"`
	Summary   any      `json:"summary"`
	Kinds     []string `json:"-"`
	things    []any
}

// changeOf reads a change from its row.
func changeOf(r store.Row) *AgentChange {
	c := &AgentChange{ID: store.Str(r, "id"), Operation: store.Str(r, "operation"), By: store.Str(r, "actor"),
		At: store.Str(r, "created_at"), UndoneBy: store.Str(r, "undone_by"), UndoneAt: store.Str(r, "undone_at"),
		Summary: r["summary"], things: store.List(r, "things")}
	for _, k := range c.kept() {
		if !slices.Contains(c.Kinds, k.Kind) {
			c.Kinds = append(c.Kinds, k.Kind)
		}
	}
	return c
}

// kept are the things of a change, as the store restores them.
func (c *AgentChange) kept() []store.Kept {
	out := make([]store.Kept, 0, len(c.things))
	for _, x := range c.things {
		m, _ := x.(map[string]any)
		out = append(out, store.Kept{Schema: store.Str(m, "schema"), Kind: store.Str(m, "kind"),
			ID: store.Str(m, "id"), Was: store.Strings(m, "was"), Own: store.Strings(m, "own"),
			Gone: store.Bool(m, "gone")})
	}
	return out
}

// AgentChanges lists the changes agents made, newest first, those of one agent when by names it.
func (d *Domains) AgentChanges(ctx context.Context, by string, limit int) ([]*AgentChange, error) {
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	where := expr.Ne("operation", ByPerson)
	if by != "" {
		where = expr.And(where, expr.Eq("actor", by))
	}
	rows, err := r.Store().Rows(ctx, review.AgentChanges, store.Query{Where: where,
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}, Limit: limit})
	if err != nil {
		return nil, err
	}
	agents, err := r.Agents(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*AgentChange, len(rows))
	for i, row := range rows {
		out[i] = changeOf(row)
		out[i].Who = cmp.Or(agents[out[i].By], "an agent")
	}
	return out, nil
}

// AgentChange reads one change, ErrNoChange when there is none.
func (d *Domains) AgentChange(ctx context.Context, id string) (*AgentChange, error) {
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.Store().Get(ctx, review.AgentChanges, id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, ErrNoChange
	}
	return changeOf(row), nil
}

// Undo takes a change back, all of it or nothing. It returns a store.MovedOn when somebody changed one of the things
// since or built on one that would go, unless force is set.
func (d *Domains) Undo(ctx context.Context, c *AgentChange, by string, force bool) error {
	if c.UndoneBy != "" {
		return fmt.Errorf("%s was undone already, by %s", c.ID, c.UndoneBy)
	}
	sts, err := d.changeable(ctx, scope.Of(ctx))
	if err != nil {
		return err
	}
	return within(ctx, sts, (*store.Store).InTx, func(ctx context.Context) error {
		gone, err := d.undoOntology(ctx, c, by, force)
		if err != nil {
			return err
		}
		if err := restore(ctx, sts, c, by, force); err != nil {
			return err
		}
		if err := d.Unused(ctx, append(gone, c.addedEntities()...), force); err != nil {
			return err
		}
		if err := d.logUndo(ctx, c.ID, by); err != nil {
			return err
		}
		r, err := d.ReviewIn(ctx)
		if err != nil {
			return err
		}
		n, err := r.Store().Update(ctx, review.AgentChanges, expr.And(expr.Eq("id", c.ID), expr.IsNull("undone_at")),
			"", store.Row{"undone_by": cmp.Or(by, "somebody"), "undone_at": store.Now()})
		if err == nil && n == 0 {
			err = fmt.Errorf("%s was undone meanwhile", c.ID)
		}
		return err
	})
}

// addedEntities are the ids of the entities that a change added.
func (c *AgentChange) addedEntities() []string {
	var out []string
	for _, k := range c.kept() {
		if len(k.Was) == 0 && k.Kind == knowledge.Entities.Name {
			out = append(out, k.ID)
		}
	}
	return out
}

// Unused returns a store.MovedOn when a live fact or entity still needs one of the entities, classes or properties that
// were just taken away, unless force is set. It is called in the transaction that took them away, after everything else
// went back, so what it finds was built on them since.
func (d *Domains) Unused(ctx context.Context, gone []string, force bool) error {
	if len(gone) == 0 || force {
		return nil
	}
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	for _, id := range gone {
		by, err := k.Uses(ctx, id)
		if err != nil {
			return err
		}
		if by != "" {
			return &store.MovedOn{ID: id, UsedBy: by}
		}
	}
	return nil
}

// restore puts back what a change replaced, the last thing it touched first.
func restore(ctx context.Context, sts []*store.Store, c *AgentChange, by string, force bool) error {
	at := map[string]*store.Store{}
	for _, st := range sts {
		at[st.DB().Schema()] = st
	}
	for _, k := range slices.Backward(c.kept()) {
		st := at[k.Schema]
		if st == nil || st.Table(k.Kind) == nil || k.Schema == registry.Schema && !ownSets(k) {
			continue
		}
		ctx := st.Acting(ctx, "human", by, "undo "+c.ID, true)
		err := st.Restore(ctx, k, force || k.Schema == registry.Schema)
		if later, ok := errors.AsType[*store.MovedOn](err); ok {
			later.Kind = cmp.Or(shownKinds[later.Kind], later.Kind)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// logUndo notes an undo in the log of the graph, for those who follow it.
func (d *Domains) logUndo(ctx context.Context, id, by string) error {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	_, err = k.Store().Insert(ctx, knowledge.Oplog, store.Row{"op": map[string]any{"op": "undo_change",
		"change": id}, "author_kind": access.Hand(ctx), "author": by, "version": "", "created_at": store.NowOf(ctx)})
	return err
}

// ownSets tells whether a thing of the registry is an older change set that a change marked, such as a draft that was
// applied. The rest follows from reverting.
func ownSets(k store.Kept) bool {
	return len(k.Was) > 0 && (k.Kind == changeSets || k.Kind == registry.ChangeOps.Name)
}

// undoOntology reverts the change sets a change made, newest first, and returns the classes and properties that
// are gone with them.
func (d *Domains) undoOntology(ctx context.Context, c *AgentChange, by string, force bool) ([]string, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, k := range slices.Backward(c.kept()) {
		if k.Schema != registry.Schema || k.Kind != changeSets || len(k.Was) > 0 {
			continue
		}
		ops, err := reg.OpsOf(ctx, k.ID)
		if err != nil {
			return nil, err
		}
		if len(ops) == 0 {
			continue
		}
		res, err := reg.RevertBy(ctx, k.ID, by, force)
		if errors.Is(err, fault.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(res.Conflicts) > 0 {
			return nil, &store.MovedOn{Kind: "ontology change", ID: k.ID,
				By: "a later change to the same classes or properties"}
		}
		gone = append(gone, res.Removed()...)
	}
	return gone, nil
}
