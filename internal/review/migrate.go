// The knowledge graph after a schema change. A merge rewrites entities and facts in place. A split or a deprecation
// gives the entities of the class another one where that is clear, and asks a person about the rest. A retired property
// retracts its facts. When a change is undone, what it moved goes back.

package review

import (
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Migration counts what bringing the graph in line with the ontology changed. Restored counts the facts and entities
// that an undo brought back to life.
type Migration struct {
	Retyped   int `json:"retyped"`
	Repointed int `json:"repointed"`
	Queued    int `json:"queued"`
	Retracted int `json:"retracted"`
	Restored  int `json:"restored,omitempty"`
}

// movesData tells whether an op can leave entities or facts without their class or property.
func movesData(op registry.Op) bool {
	return slices.Contains([]string{"merge", "split", "deprecate"}, registry.Kind(op))
}

// retiree is the element that a merge, a split or a deprecation retires.
func retiree(op registry.Op) string {
	if id := store.Str(op, "source"); id != "" {
		return id
	}
	return store.Str(op, "target")
}

// partsOf are the ids of the classes that a split makes.
func partsOf(op registry.Op) []string {
	var out []string
	for _, p := range store.List(op, "into") {
		if m, ok := p.(map[string]any); ok {
			out = append(out, store.Str(m, "id"))
		}
	}
	return out
}

// inUse tells whether an element is accepted. It is false for one that does not exist.
func inUse(o *registry.Ontology, id string) bool {
	switch el := o.Get(id).(type) {
	case *registry.ClassDef:
		return el.Status == "accepted"
	case *registry.PropertyDef:
		return el.Status == "accepted"
	}
	return false
}

// migrator moves entities and facts under one ontology and counts them.
type migrator struct {
	k   *knowledge.Knowledge
	o   *registry.Ontology
	out Migration
	// back are the entities that got their class back.
	back []string
}

// MigrateSchema brings entities and facts in line with applied ops. What an op did not retire yet, because it is
// planned or because a split kept its source, keeps its data.
func (g KnowledgeGraph) MigrateSchema(ctx context.Context, ops []registry.Op, o *registry.Ontology) (Migration, error) {
	k, err := g.k(ctx)
	if err != nil {
		return Migration{}, err
	}
	m := &migrator{k: k, o: o}
	for _, op := range ops {
		id := retiree(op)
		if !movesData(op) || o.Get(id) == nil || inUse(o, id) {
			continue
		}
		if err := m.migrate(ctx, id, op); err != nil {
			return m.out, err
		}
	}
	return m.out, nil
}

// migrate moves what is filed under an element that an op retired.
func (m *migrator) migrate(ctx context.Context, id string, op registry.Op) (err error) {
	ctx, done := telemetry.Work(ctx, "review", "migrate")
	defer func() { done(err) }()
	c, isClass := m.o.Classes[id]
	merge := registry.Kind(op) == "merge"
	switch {
	case isClass && merge:
		return m.set(ctx, knowledge.Entities, expr.Eq("class_id", id), store.Row{"class_id": op["target"]},
			&m.out.Retyped)
	case merge:
		return m.set(ctx, knowledge.Assertions, expr.Eq("property_id", id), store.Row{"property_id": op["target"]},
			&m.out.Repointed)
	case !isClass:
		return m.set(ctx, knowledge.Assertions, expr.And(expr.Eq("property_id", id),
			expr.In("status", "committed", "pending")), store.Row{"status": "retracted"}, &m.out.Retracted)
	}
	ents, err := m.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", id),
		expr.Eq("status", "active"))})
	if err != nil {
		return err
	}
	for _, e := range ents {
		if err := m.retype(ctx, c, e, partsOf(op)); err != nil {
			return err
		}
	}
	return nil
}

// set changes the rows that a filter matches and adds their number to a count.
func (m *migrator) set(ctx context.Context, t *store.Table, where expr.Expr, vals store.Row, count *int) error {
	n, err := m.k.Store().Update(ctx, t, where, "", vals)
	*count += n
	return err
}

// retype gives an entity of a retired class its new one when that is clear, else asks a person.
func (m *migrator) retype(ctx context.Context, c *registry.ClassDef, e store.Row, parts []string) error {
	guess := basic.Deref(c.Parent)
	if len(parts) > 0 {
		var err error
		if guess, err = m.guessPart(ctx, e, parts); err != nil {
			return err
		}
	}
	it := expr.Eq("id", store.Str(e, "id"))
	if guess != "" && len(parts) <= 1 {
		return m.set(ctx, knowledge.Entities, it, store.Row{"class_id": guess}, &m.out.Retyped)
	}
	if len(parts) == 0 {
		if _, err := m.k.Store().Update(ctx, knowledge.Entities, it, "", store.Row{"status": "untyped"}); err != nil {
			return err
		}
	}
	m.out.Queued++
	_, err := m.k.Review().AddItem(ctx, knowledge.Item{Kind: "retype", TargetID: store.Str(e, "id"), Status: "open",
		Priority: 0.8, Payload: map[string]any{"candidates": append([]string{}, parts...),
			"suggested": loose.OrNil(guess), "from": c.ID}})
	return err
}

// guessPart suggests the part of a split from the evidence quotes about the entity: the one part they name.
func (m *migrator) guessPart(ctx context.Context, e store.Row, parts []string) (string, error) {
	st := m.k.Store()
	facts, err := st.Rows(ctx, knowledge.Assertions, store.Query{Where: expr.Eq("subject_id", store.Str(e, "id")),
		Limit: 20})
	if err != nil || len(facts) == 0 {
		return "", err
	}
	ids := make([]string, len(facts))
	for i, f := range facts {
		ids[i] = store.Str(f, "id")
	}
	evs, err := st.Rows(ctx, knowledge.Evidence, store.Query{Where: expr.In("target_id", ids...)})
	if err != nil {
		return "", err
	}
	quotes := make([]string, len(evs))
	for i, ev := range evs {
		quotes[i] = store.Str(ev, "quote")
	}
	text := textutil.NormLabel(strings.ToLower(strings.Join(quotes, " ")))
	hits := slices.DeleteFunc(slices.Clone(parts), func(id string) bool { return !named(m.o.Classes[id], text) })
	if len(hits) == 1 {
		return hits[0], nil
	}
	return "", nil
}

// named tells whether a text has the label or an alias of a class.
func named(c *registry.ClassDef, text string) bool {
	return c != nil && slices.ContainsFunc(append([]string{c.Label}, c.Aliases...),
		func(l string) bool { return strings.Contains(text, textutil.NormLabel(l)) })
}

// UndoMigration puts back what retiring some elements at a time moved, now that they are in use again. ops has the op
// that retired each, and was is the ontology before the undo. What somebody moved elsewhere since stays there, and what
// lost its only source since stays away.
func (g KnowledgeGraph) UndoMigration(ctx context.Context, ops map[string]registry.Op, was *registry.Ontology,
	at string) (Migration, error) {
	k, err := g.k(ctx)
	if err != nil {
		return Migration{}, err
	}
	m := &migrator{k: k, o: was}
	for _, id := range basic.SortedKeys(ops) {
		if _, ok := was.Classes[id]; ok {
			err = m.returnEntities(ctx, id, ops[id], at)
		} else {
			err = m.returnFacts(ctx, id, at)
		}
		if err != nil {
			return m.out, err
		}
	}
	return m.out, k.SetAside(ctx, m.back)
}

// returnEntities gives a class the entities back that it had at a time: those that the change filed under another
// class, and those that it left without one.
func (m *migrator) returnEntities(ctx context.Context, id string, op registry.Op, at string) error {
	had, err := m.filed(ctx, knowledge.Entities, "class_id", id, at)
	if err != nil {
		return err
	}
	moved := partsOf(op)
	if into := m.o.Resolve(id); into != id {
		moved = []string{into}
	} else if len(moved) == 0 {
		moved = []string{m.o.Resolve(basic.Deref(m.o.Classes[id].Parent))}
	}
	for status, ids := range had {
		mine := expr.In("id", ids...)
		if err := m.set(ctx, knowledge.Entities, expr.And(mine, expr.In("class_id", moved...)),
			store.Row{"class_id": id}, &m.out.Retyped); err != nil {
			return err
		}
		if status != "active" {
			continue
		}
		m.back = append(m.back, ids...)
		if err := m.set(ctx, knowledge.Entities, expr.And(mine, expr.Eq("class_id", id), expr.Eq("status", "untyped")),
			store.Row{"status": status}, &m.out.Restored); err != nil {
			return err
		}
	}
	return nil
}

// returnFacts gives a property the facts back that it had at a time: those that the change moved to another property,
// and those that it retracted and that did not lose their source since.
func (m *migrator) returnFacts(ctx context.Context, id, at string) error {
	had, err := m.filed(ctx, knowledge.Assertions, "property_id", id, at)
	if err != nil {
		return err
	}
	into := m.o.Resolve(id)
	for status, ids := range had {
		mine := expr.And(expr.In("id", ids...), expr.Eq("property_id", into))
		if into != id {
			err = m.set(ctx, knowledge.Assertions, mine, store.Row{"property_id": id}, &m.out.Repointed)
		} else if status == "committed" || status == "pending" {
			err = m.revive(ctx, ids, expr.And(mine, expr.Eq("status", "retracted")), status)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// revive gives retracted facts their status back, apart from those that lost every source since.
func (m *migrator) revive(ctx context.Context, ids []string, where expr.Expr, status string) error {
	gone, err := m.k.Sourceless(ctx, ids)
	if err != nil {
		return err
	}
	return m.set(ctx, knowledge.Assertions, expr.And(where, expr.Not(expr.In("id", basic.SortedKeys(gone)...))),
		store.Row{"status": status}, &m.out.Restored)
}

// filed are the ids of the rows that had a value in a column at a time, by the status they had then.
func (m *migrator) filed(ctx context.Context, t *store.Table, col, value, at string) (map[string][]string, error) {
	then, err := m.k.Store().Snapshot(ctx, t.Name, "", at, false)
	if err != nil {
		return nil, err
	}
	out, seen := map[string][]string{}, map[string]bool{}
	for _, v := range then {
		id, data := store.Str(v, "id"), store.Map(v, "data")
		if store.Str(data, col) == value && !seen[id] {
			seen[id] = true
			out[store.Str(data, "status")] = append(out[store.Str(data, "status")], id)
		}
	}
	return out, nil
}

// Migrate brings the graph in line with ops that were applied for a person.
func (r *Review) Migrate(ctx context.Context, ops []registry.Op, by string) (Migration, error) {
	return r.migrate(r.acting(ctx, by, "schema migration"), ops)
}

// migrate brings the graph in line with applied schema ops.
func (r *Review) migrate(ctx context.Context, ops []registry.Op) (Migration, error) {
	if r.graph == nil || !slices.ContainsFunc(ops, movesData) {
		return Migration{}, nil
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return Migration{}, err
	}
	return r.graph.MigrateSchema(ctx, ops, o)
}

// FollowUndo brings the graph in line with the ontology after a change set was undone. was is the ontology before the
// undo. What the change moved goes back, and the questions it raised are closed. The undo of an undo moves it again.
func (r *Review) FollowUndo(ctx context.Context, was *registry.Ontology, changeset, by string) (Migration, error) {
	if err := r.needGraph(); err != nil {
		return Migration{}, err
	}
	ctx = r.acting(ctx, by, "undo schema change")
	now, err := r.schema.Ontology(ctx)
	if err != nil {
		return Migration{}, err
	}
	at, retired, err := r.schema.Retirements(ctx, changeset)
	if err != nil {
		return Migration{}, err
	}
	back, again := map[string]registry.Op{}, []registry.Op{}
	for _, id := range basic.SortedKeys(retired) {
		switch {
		case was.Get(id) != nil && !inUse(was, id) && inUse(now, id):
			back[id] = retired[id]
		case inUse(was, id) && now.Get(id) != nil && !inUse(now, id):
			again = append(again, retired[id])
		}
	}
	out, err := r.moveBack(ctx, back, again, was, now, at)
	if err != nil {
		return out, err
	}
	_, err = r.graph.Revalidate(ctx, knowledge.Part{})
	return out, err
}

// moveBack moves the entities and facts of the elements that an undo brought back or retired again.
func (r *Review) moveBack(ctx context.Context, back map[string]registry.Op, again []registry.Op,
	was, now *registry.Ontology, at string) (Migration, error) {
	out, err := r.graph.MigrateSchema(ctx, again, now)
	if err != nil || len(back) == 0 {
		return out, err
	}
	if err := r.closeRetypes(ctx, back); err != nil {
		return out, err
	}
	put, err := r.graph.UndoMigration(ctx, back, was, at)
	put.Retyped, put.Repointed = put.Retyped+out.Retyped, put.Repointed+out.Repointed
	put.Queued, put.Retracted = out.Queued, out.Retracted
	return put, err
}

// closeRetypes closes the open questions about the entities of classes that are in use again.
func (r *Review) closeRetypes(ctx context.Context, back map[string]registry.Op) error {
	open, err := r.rows(ctx, Items, expr.And(expr.Eq("kind", "retype"), expr.Eq("status", "open")))
	if err != nil {
		return err
	}
	var done []string
	for _, it := range open {
		if _, ok := back[store.Str(store.Map(it, "payload"), "from")]; ok {
			done = append(done, store.Str(it, "id"))
		}
	}
	if len(done) == 0 {
		return nil
	}
	_, err = r.update(ctx, Items, expr.In("id", done...), store.Row{"status": "superseded"})
	return err
}
