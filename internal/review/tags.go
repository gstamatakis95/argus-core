// Review tags set by hand (review.tag), a person's direct schema edits (review.human_ops) and how a decision on
// a schema op carries over to the tag of the element it is about (review._tag_op). ACCEPTED locks a target
// against later agent runs. REJECTED takes it out of the live view.

package review

import (
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// elementOf returns the kind (class or property) and label of an element, ok false when there is none.
func elementOf(o *registry.Ontology, id string) (string, string, bool) {
	if c, ok := o.Classes[id]; ok {
		return "class", c.Label, true
	}
	if p, ok := o.Properties[id]; ok {
		return "property", p.Label, true
	}
	return "", "", false
}

// Tag sets a review tag by hand. On a fact, ACCEPTED commits and REJECTED rejects it. On an entity ACCEPTED locks
// it and REJECTED sets it aside. On a class or property ACCEPTED locks it and REJECTED deprecates it. An agent can only
// reject what no person confirmed, and that leaves no tag.
func (r *Review) Tag(ctx context.Context, kind, id, tag, reviewer string) (map[string]any, error) {
	telemetry.Count("argus.review.decisions", 1, map[string]string{"kind": kind,
		"action": "tag:" + strings.ToLower(tag)})
	if tag != "REJECTED" {
		if err := knowledge.OnlyPerson(ctx); err != nil {
			return nil, err
		}
	}
	ctx = r.acting(ctx, reviewer, "tag")
	var err error
	switch kind {
	case "fact":
		err = r.tagFact(ctx, id, tag, reviewer)
	case "entity":
		if err = r.needGraph(); err == nil {
			err = r.tagEntity(ctx, id, tag, reviewer)
		}
	case "class", "property":
		var res map[string]any
		res, err = r.tagElement(ctx, kind, id, tag, reviewer)
		if res != nil || err != nil {
			return res, err
		}
	default:
		return nil, fault.Invalid("unknown kind '%s' (fact, entity, class, property)", kind)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"kind": kind, "id": id, "review": tag}, nil
}

// tagEntity tags an entity after checking the tag.
func (r *Review) tagEntity(ctx context.Context, id, tag, reviewer string) error {
	if !validTag(tag) {
		return fault.Invalid("unknown review tag '%s'", tag)
	}
	return r.graph.ReviewEntity(ctx, id, tag, reviewer, "tag")
}

// validTag tells whether a tag is one of the four.
func validTag(tag string) bool {
	return slices.Contains(TagNames, tag)
}

// tagFact tags a fact and settles its open review items.
func (r *Review) tagFact(ctx context.Context, id, tag, reviewer string) error {
	if err := r.needGraph(); err != nil {
		return err
	}
	a, err := r.graph.Fact(ctx, id)
	if err != nil {
		return err
	}
	if a == nil {
		return fault.Missing(id)
	}
	switch tag {
	case "ACCEPTED":
		err = r.graph.AcceptFact(ctx, id, reviewer, "tag")
	case "REJECTED":
		err = r.graph.RejectFact(ctx, id, reviewer, "other", "tag")
	default:
		err = r.SetTag(ctx, "fact", id, tag, reviewer)
	}
	if err != nil {
		return err
	}
	status := map[string]string{"ACCEPTED": "accepted", "REJECTED": "rejected"}[tag]
	if status == "" {
		status = "superseded"
	}
	_, err = r.update(ctx, Items, expr.And(expr.Eq("target_id", id), expr.Eq("status", "open")),
		store.Row{"status": status, "decided_by": reviewer, "decided_at": store.NowOf(ctx)})
	return err
}

// tagElement tags a class or property. A rejection deprecates it and returns what that change did.
func (r *Review) tagElement(ctx context.Context, kind, id, tag, reviewer string) (map[string]any, error) {
	if err := r.needSchema(); err != nil {
		return nil, err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	if o.Get(id) == nil {
		return nil, fault.Missing(id)
	}
	if !validTag(tag) {
		return nil, fault.Invalid("unknown review tag '%s'", tag)
	}
	switch tag {
	case "REJECTED":
		res, err := r.HumanOps(ctx, []registry.Op{{"op": "deprecate", "target": id}}, reviewer, "rejected in review")
		if err != nil {
			return nil, err
		}
		return res.object(), nil
	case "ACCEPTED":
		if err := r.schema.Lock(ctx, id, reviewer); err != nil {
			return nil, err
		}
	}
	return nil, r.SetTag(ctx, kind, id, tag, reviewer)
}

// TagTarget is one target of a bulk tag.
type TagTarget struct {
	Kind string
	ID   string
}

// TagFailed is a target a bulk tag could not tag, and why.
type TagFailed struct {
	TagTarget
	Error string
}

// TagMany tags many targets. Each succeeds or fails on its own.
func (r *Review) TagMany(ctx context.Context, targets []TagTarget, tag, reviewer string) (int, []TagFailed, error) {
	done := 0
	var failed []TagFailed
	for _, t := range targets {
		if _, err := r.Tag(ctx, t.Kind, t.ID, tag, reviewer); err != nil {
			if fault.KindOf(err) == nil {
				return done, failed, err
			}
			failed = append(failed, TagFailed{t, err.Error()})
			continue
		}
		done++
	}
	return done, failed, nil
}

// Refused is an op that the ontology refused, and why.
type Refused struct {
	Op    registry.Op `json:"op"`
	Error string      `json:"error"`
}

// Refusals lists the refused ops of a change, never nil.
func Refusals(failed []registry.Failed) []Refused {
	out := make([]Refused, len(failed))
	for i, f := range failed {
		out[i] = Refused{Op: f.Op, Error: f.Err}
	}
	return out
}

// Edited is what an edit of the ontology did, there and to the entities and facts that hang on it. Result has the ops
// as they were applied. Revalidation counts the facts that fit the ontology differently now, see Refit.
type Edited struct {
	ChangesetID  string           `json:"changeset_id"`
	Applied      int              `json:"applied"`
	Version      string           `json:"version"`
	Failed       []Refused        `json:"failed"`
	Migration    Migration        `json:"migration"`
	Revalidation map[string]int   `json:"revalidation"`
	Result       *registry.Result `json:"-"`
}

// object is an edit as the plain object that a decision answers with.
func (e *Edited) object() map[string]any {
	m, _ := store.Normalize(e).(map[string]any)
	return m
}

// HumanOps applies a person's schema edits at once as an accepted change set. What they touch is locked, and
// structure edits also steer later discovery runs (force_parent, forbid_type and forbid_property rules). An agent's
// edits do neither, and an agent cannot lock.
func (r *Review) HumanOps(ctx context.Context, ops []registry.Op, reviewer, rationale string) (*Edited, error) {
	return r.Edit(ctx, ops, "human", reviewer, rationale)
}

// Edit applies schema edits as one change set and brings the entities and facts in line with them, all of it or
// nothing. Only a person's edits tag what they touched and teach the agents.
func (r *Review) Edit(ctx context.Context, ops []registry.Op, kind, author, rationale string) (*Edited, error) {
	if err := r.needSchema(); err != nil {
		return nil, err
	}
	for _, op := range ops {
		if err := MovesLater(op); err != nil {
			return nil, err
		}
	}
	out := &Edited{}
	err := r.whole(ctx, func(ctx context.Context) error {
		ctx = r.acting(ctx, author, "human ops")
		if kind != "human" {
			ctx = r.st.Acting(ctx, kind, author, "schema change", false)
		}
		change := func(ctx context.Context) error { return r.change(ctx, ops, kind, author, rationale, out) }
		if !slices.ContainsFunc(ops, movesFit) {
			out.Revalidation = map[string]int{}
			return change(ctx)
		}
		o, err := r.schema.Ontology(ctx)
		if err != nil {
			return err
		}
		out.Revalidation, err = r.Refit(ctx, partOfOps(ops, o), change)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// change applies the ops of an edit and moves the entities and facts that hang on them.
func (r *Review) change(ctx context.Context, ops []registry.Op, kind, author, rationale string, out *Edited) error {
	res, err := r.schema.Change(ctx, ops, kind, author, rationale)
	if err != nil {
		return err
	}
	if kind == "human" {
		if err := r.afterHumanOps(ctx, res.Applied, author); err != nil {
			return err
		}
	}
	out.ChangesetID, out.Applied, out.Version = res.ChangesetID, len(res.Applied), res.Version
	out.Failed, out.Result = Refusals(res.Failed), res
	out.Migration, err = r.migrate(ctx, res.Applied)
	return err
}

// MovesLater refuses an op that would have to move entities or facts on a later day, which nothing does.
func MovesLater(op registry.Op) error {
	day, err := bitemporal.NormTime(store.Str(op, "effective"))
	if err != nil || !movesData(op) || day <= bitemporal.Today() {
		return nil
	}
	return fault.Invalid("a %s cannot be planned for %s, because its entities and facts move at once. Make it on the "+
		"day, "+
		"or give the element an end with set_validity", registry.Kind(op), day)
}

// afterHumanOps tags what applied edits touched and records the rules they teach.
func (r *Review) afterHumanOps(ctx context.Context, ops []registry.Op, reviewer string) error {
	for _, op := range ops {
		if err := r.afterHumanOp(ctx, op, reviewer); err != nil {
			return err
		}
	}
	return nil
}

// afterHumanOp tags what one applied edit touched and records the rule it teaches.
func (r *Review) afterHumanOp(ctx context.Context, op registry.Op, reviewer string) error {
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return err
	}
	k := registry.Kind(op)
	status := "edited"
	if k == "deprecate" {
		status = "rejected"
	}
	if err := r.tagOp(ctx, o, op, status, reviewer); err != nil {
		return err
	}
	target, _ := op["target"].(string)
	switch {
	case k == "set_parent" && op["parent"] != nil && op["parent"] != "":
		parent, _ := op["parent"].(string)
		_, child, _ := elementOf(o, target)
		_, par, _ := elementOf(o, parent)
		_, err = r.AddRule(ctx, "force_parent", map[string]any{"child": child, "parent": par}, reviewer, "human")
	case k == "deprecate":
		kind, label, _ := elementOf(o, target)
		rule := "forbid_property"
		if kind == "class" {
			rule = "forbid_type"
		}
		_, err = r.AddRule(ctx, rule, map[string]any{"label": label}, reviewer, "human")
	}
	return err
}

// tagOp carries a decision on a schema op over to the review tag of the class or property it is about.
func (r *Review) tagOp(ctx context.Context, o *registry.Ontology, op registry.Op, status, reviewer string) error {
	tag := map[string]string{"accepted": "ACCEPTED", "edited": "REVIEWED", "rejected": "REJECTED"}[status]
	target, _ := op["id"].(string)
	if target == "" {
		target, _ = op["target"].(string)
	}
	if tag == "" || target == "" {
		return nil
	}
	k := registry.Kind(op)
	adds := k == "add_class" || k == "add_property"
	if tag == "REJECTED" && !adds && k != "deprecate" {
		tag = "REVIEWED"
	}
	tags, err := r.Tags(ctx)
	if err != nil {
		return err
	}
	if cur := tags[target]; tag == "ACCEPTED" && (!adds || cur == "REVIEWED" || cur == "REJECTED") {
		return nil
	}
	if kind, _, ok := elementOf(o, target); ok {
		return r.SetTag(ctx, kind, target, tag, reviewer)
	}
	return nil
}

// sigLabel is the normalised label of an element an op names by id, else of the value itself.
func sigLabel(o *registry.Ontology, x any) string {
	s, isStr := x.(string)
	if isStr {
		if _, l, ok := elementOf(o, s); ok {
			return textutil.NormLabel(l)
		}
	}
	if x == nil || s == "" && isStr {
		return ""
	}
	return textutil.NormLabel(predicateText(x))
}

// OpSignature is the label-based identity of a proposed op, stable across runs (ids of new elements are not).
func OpSignature(op registry.Op, o *registry.Ontology) string {
	lab := func(x any) string { return sigLabel(o, x) }
	str := func(k string) string { s, _ := op[k].(string); return s }
	switch k := registry.Kind(op); k {
	case "add_class":
		return "add_class|" + textutil.NormLabel(str("label"))
	case "add_property":
		kind := str("kind")
		if kind == "" {
			kind = "object"
		}
		return "add_property|" + kind + "|" + textutil.NormLabel(str("label")) + "|" + lab(op["domain"])
	case "add_alias":
		return "add_alias|" + lab(op["target"]) + "|" + textutil.NormLabel(strings.TrimLeft(str("alias"), "~"))
	case "set_parent":
		return "set_parent|" + lab(op["target"]) + "|" + lab(op["parent"])
	case "set_disjoint":
		a, b := lab(op["a"]), lab(op["b"])
		if b < a {
			a, b = b, a
		}
		return "set_disjoint|" + a + "|" + b
	default:
		parts := []string{}
		for _, f := range []string{"target", "source", "property"} {
			if loose.Present(op[f]) {
				parts = append(parts, lab(op[f]))
			}
		}
		return k + "|" + strings.Join(parts, "|")
	}
}
