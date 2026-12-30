// Review of a change set that discovery already applied. Accept confirms an op. Edit and reject become a person's ops
// on top of the applied ones, so they lock what they touch. A decision teaches the agents a rule, tags the element,
// and brings the entities and facts in line with the corrected ontology.

package review

import (
	"cmp"
	"context"
	"maps"
	"reflect"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// OpDecision is a reviewer's decision on one op of a change set: accept, edit (with the changed fields) or
// reject (with a reason, and for a duplicate element the element it should be merged into).
type OpDecision struct {
	OpID      string         `json:"op_id"`
	Action    string         `json:"action"`
	Op        map[string]any `json:"op"`
	Reason    string         `json:"reason"`
	Note      string         `json:"note"`
	MergeInto string         `json:"merge_into"`
}

// Decided is what the review of a change set did.
type Decided struct {
	ChangesetID  string         `json:"changeset_id"`
	Status       string         `json:"status"`
	Applied      int            `json:"applied"`
	Version      string         `json:"version"`
	Failed       []Refused      `json:"failed"`
	Migration    Migration      `json:"migration"`
	Revalidation map[string]int `json:"revalidation"`
}

// fix is one correction and the change op it corrects.
type fix struct {
	op    registry.Op
	owner string
}

// csReview is the state of one change set review. outcome has the new status of each decided op by its id.
type csReview struct {
	r        *Review
	reg      *registry.Store
	cs       string
	reviewer string
	onto     *registry.Ontology
	rows     []store.Row
	log      []store.Row
	by       map[string]OpDecision
	rest     bool
	outcome  map[string]string
	fixes    []fix
}

// DecideChangeset reviews a change set discovery applied. Ops without a decision are accepted with acceptRest
// and left alone otherwise. All of it is kept or nothing, and two people cannot decide one change set at once.
func (r *Review) DecideChangeset(ctx context.Context, reg *registry.Store, csID string, decisions []OpDecision,
	reviewer string, acceptRest bool) (
	_ *Decided, err error) {
	ctx, done := telemetry.Work(ctx, "review", "decide_changeset")
	defer func() { done(err) }()
	if err := knowledge.OnlyPerson(ctx); err != nil {
		return nil, err
	}
	by := map[string]OpDecision{}
	for _, d := range decisions {
		if !slices.Contains([]string{"accept", "edit", "reject"}, d.Action) {
			return nil, fault.Invalid("unknown action %s", d.Action)
		}
		by[d.OpID] = d
	}
	var out *Decided
	err = r.whole(ctx, func(ctx context.Context) error {
		return reg.St.Exclusive(ctx, "changeset:"+csID, func(ctx context.Context) error {
			c := &csReview{r: r, reg: reg, cs: csID, reviewer: reviewer, rest: acceptRest, by: by,
				outcome: map[string]string{}}
			var err error
			out, err = c.run(r.acting(ctx, reviewer, "review of change set "+csID))
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// run decides the ops, applies the corrections and records what came of them.
func (c *csReview) run(ctx context.Context) (*Decided, error) {
	if err := c.load(ctx); err != nil {
		return nil, err
	}
	rejected := c.rejectedIDs()
	for _, row := range c.rows {
		d, ok := c.by[store.Str(row, "id")]
		if store.Str(row, "status") != "applied" || !ok && !c.rest {
			continue
		}
		if !ok {
			d.Action = "accept"
		}
		if err := c.decide(ctx, row, d, rejected); err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(c.fixes, func(a, b fix) int { return cmp.Compare(c.rank(a.op), c.rank(b.op)) })
	res, err := c.correct(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.record(ctx, res.Failed); err != nil {
		return nil, err
	}
	return c.finish(ctx, res)
}

// load reads the change set, which must be live and not fully decided yet, with its ops and its part of the log.
func (c *csReview) load(ctx context.Context) error {
	cs, err := c.reg.St.Get(ctx, registry.ChangeSets, c.cs)
	if err != nil {
		return err
	}
	if cs == nil {
		return fault.Missing(c.cs)
	}
	switch s := store.Str(cs, "status"); s {
	case "applied", "partially_reviewed":
	case "proposed":
		return fault.Invalid("change set is only proposed, apply it first")
	default:
		return fault.Invalid("change set is already %s", s)
	}
	if c.onto, err = c.reg.Ontology(ctx, ""); err != nil {
		return err
	}
	if c.rows, err = c.reg.St.Rows(ctx, registry.ChangeOps, store.Query{Where: expr.Eq("changeset_id", c.cs),
		Order: []expr.Order{expr.Asc("idx")}}); err != nil {
		return err
	}
	c.log, err = c.reg.St.Rows(ctx, registry.OpLog, store.Query{Where: expr.Eq("changeset_id", c.cs),
		Order: []expr.Order{expr.Asc("seq")}})
	return err
}

// adds tells whether an op adds a class or a property.
func adds(op registry.Op) bool {
	k := registry.Kind(op)
	return k == "add_class" || k == "add_property"
}

// rejectedIDs are the elements that the change set added and that are being rejected.
func (c *csReview) rejectedIDs() map[string]bool {
	out := map[string]bool{}
	for _, row := range c.rows {
		op := store.Map(row, "op")
		if store.Str(row, "status") == "applied" && c.by[store.Str(row, "id")].Action == "reject" && adds(op) {
			out[store.Str(op, "id")] = true
		}
	}
	return out
}

// decide handles one op.
func (c *csReview) decide(ctx context.Context, row store.Row, d OpDecision, rejected map[string]bool) error {
	id, op := store.Str(row, "id"), store.Map(row, "op")
	var fixes []registry.Op
	switch d.Action {
	case "accept":
		c.outcome[id] = "accepted"
		return nil
	case "edit":
		edited := with(op, d.Op)
		if err := MovesLater(edited); err != nil {
			return err
		}
		if err := c.rulesFromEdit(ctx, op, edited); err != nil {
			return err
		}
		fixes = editOps(ctx, op, edited)
		if err := c.update(ctx, id, store.Row{"note": loose.NilIfBlank(d.Note), "op": edited,
			"reason": editKind(op, edited)}); err != nil {
			return err
		}
		c.outcome[id] = "edited"
	case "reject":
		reason := cmp.Or(d.Reason, "other")
		if err := c.update(ctx, id, store.Row{"reason": reason, "note": loose.NilIfBlank(d.Note)}); err != nil {
			return err
		}
		if err := c.r.rulesFromReject(ctx, op, c.onto, c.reviewer, reason); err != nil {
			return err
		}
		fixes = undoOps(op, c.inverseOf(op), c.onto, d.MergeInto, rejected)
		c.outcome[id] = "rejected"
	}
	for _, f := range fixes {
		c.fixes = append(c.fixes, fix{op: f, owner: id})
	}
	return nil
}

// update changes the row of a change op.
func (c *csReview) update(ctx context.Context, id string, vals store.Row) error {
	_, err := c.reg.St.Update(ctx, registry.ChangeOps, expr.Eq("id", id), "", vals)
	return err
}

// with is an op with some fields changed.
func with(op registry.Op, fields map[string]any) registry.Op {
	out := maps.Clone(op)
	maps.Copy(out, fields)
	return out
}

// inverseOf is what the log recorded the op replaced.
func (c *csReview) inverseOf(op registry.Op) map[string]any {
	want := store.Normalize(op)
	for _, x := range c.log {
		if reflect.DeepEqual(store.Normalize(store.Map(x, "op")), want) {
			return store.Map(x, "inverse")
		}
	}
	return nil
}

// rank orders the corrections: properties are retired before the classes they use.
func (c *csReview) rank(op registry.Op) int {
	if registry.Kind(op) != "deprecate" {
		return 0
	}
	if _, ok := c.onto.Properties[store.Str(op, "target")]; ok {
		return 1
	}
	return 2
}

// correct applies the corrections as a person's change set.
func (c *csReview) correct(ctx context.Context) (*registry.Result, error) {
	out := &registry.Result{Version: c.onto.VersionString()}
	if len(c.fixes) == 0 {
		return out, nil
	}
	st := c.reg.St
	fcs, err := st.Insert(ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "correction",
		"author": c.reviewer, "base_version": out.Version,
		"rationale": "Review of applied change set " + c.cs, "decided_at": store.Now()})
	if err != nil {
		return nil, err
	}
	ops, rows := make([]registry.Op, len(c.fixes)), make([]store.Row, len(c.fixes))
	for i, f := range c.fixes {
		ops[i] = f.op
		rows[i] = store.Row{"changeset_id": fcs, "idx": i, "op": f.op, "confidence": 1.0, "support": 0,
			"evidence": []any{}, "status": "accepted", "note": nil}
	}
	applied, failed, version, err := c.reg.ApplyOps(ctx, ops, "human", c.reviewer, fcs)
	if err != nil {
		return nil, err
	}
	for _, f := range failed {
		rows[f.Index]["status"], rows[f.Index]["note"] = "skipped", f.Err
	}
	if err := st.InsertMany(ctx, registry.ChangeOps, rows); err != nil {
		return nil, err
	}
	out.Applied, out.Failed = applied, failed
	if len(applied) == 0 {
		return out, nil
	}
	out.Version = version
	_, err = st.Update(ctx, registry.ChangeSets, expr.Eq("id", fcs), "", store.Row{"version_after": version})
	return out, err
}

// record writes each op's outcome and tag, and the notes of corrections that failed.
func (c *csReview) record(ctx context.Context, failed []registry.Failed) error {
	o, err := c.reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	for _, row := range c.rows {
		id := store.Str(row, "id")
		status, ok := c.outcome[id]
		if !ok {
			continue
		}
		if err := c.update(ctx, id, store.Row{"status": status}); err != nil {
			return err
		}
		if err := c.r.tagOp(ctx, o, store.Map(row, "op"), status, c.reviewer); err != nil {
			return err
		}
	}
	for _, f := range failed {
		if err := c.update(ctx, c.fixes[f.Index].owner, store.Row{"note": "correction failed: " + f.Err}); err != nil {
			return err
		}
	}
	return nil
}

// finish sets the change set's status and brings the graph in line with the corrections.
func (c *csReview) finish(ctx context.Context, res *registry.Result) (*Decided, error) {
	st := c.reg.St
	left, err := st.Count(ctx, registry.ChangeOps, expr.And(expr.Eq("changeset_id", c.cs),
		expr.Eq("status", "applied")))
	if err != nil {
		return nil, err
	}
	out := &Decided{ChangesetID: c.cs, Status: "reviewed", Applied: len(res.Applied), Version: res.Version,
		Failed: Refusals(res.Failed), Revalidation: map[string]int{}}
	if left > 0 {
		out.Status = "partially_reviewed"
	}
	if _, err := st.Update(ctx, registry.ChangeSets, expr.Eq("id", c.cs), "",
		store.Row{"status": out.Status}); err != nil {
		return nil, err
	}
	if len(res.Applied) == 0 || c.r.graph == nil {
		return out, nil
	}
	if out.Migration, err = c.r.migrate(ctx, res.Applied); err != nil {
		return nil, err
	}
	out.Revalidation, err = c.r.graph.Revalidate(ctx, knowledge.Part{})
	return out, err
}

// rulesFromEdit records what an edit teaches discovery: a renamed class keeps its old label as an alias, and a
// moved class gets a force_parent rule.
func (c *csReview) rulesFromEdit(ctx context.Context, before, after registry.Op) error {
	k, moved := registry.Kind(before), !same(before, after, "parent")
	child, childLabel, _ := elementOf(c.onto, store.Str(after, "target"))
	if k == "add_class" {
		keepOldLabel(before, after)
		child, childLabel = "class", store.Str(after, "label")
	}
	parent, parentLabel, _ := elementOf(c.onto, store.Str(after, "parent"))
	if !moved || child == "" || parent == "" || k != "add_class" && k != "set_parent" {
		return nil
	}
	_, err := c.r.AddRule(ctx, "force_parent", map[string]any{"child": childLabel, "parent": parentLabel}, c.reviewer,
		"changeset")
	return err
}

// keepOldLabel adds the label that an edit replaces to the aliases of the class.
func keepOldLabel(before, after registry.Op) {
	old := store.Str(before, "label")
	if textutil.NormLabel(old) == textutil.NormLabel(store.Str(after, "label")) {
		return
	}
	al := store.List(after, "aliases")
	if !slices.Contains(al, any(old)) {
		after["aliases"] = append(slices.Clone(al), old)
	}
}

// rulesFromReject records what a rejection teaches: the op's signature, and a forbidden type, property or merge.
func (r *Review) rulesFromReject(ctx context.Context, op registry.Op, o *registry.Ontology, reviewer,
	reason string) error {
	if _, err := r.AddRule(ctx, "rejected_op", map[string]any{"signature": OpSignature(op, o), "reason": reason},
		reviewer, "changeset"); err != nil {
		return err
	}
	var err error
	switch registry.Kind(op) {
	case "add_class":
		_, err = r.AddRule(ctx, "forbid_type", map[string]any{"label": op["label"]}, reviewer, "changeset")
	case "add_property":
		_, err = r.AddRule(ctx, "forbid_property", map[string]any{"label": op["label"]}, reviewer, "changeset")
	case "add_alias":
		if _, label, ok := elementOf(o, store.Str(op, "target")); ok {
			_, err = r.AddRule(ctx, "cannot_merge", map[string]any{"a": op["alias"], "b": label}, reviewer,
				"changeset")
		}
	}
	return err
}

// same tells whether two ops say the same in some fields.
func same(a, b registry.Op, fields ...string) bool {
	return !slices.ContainsFunc(fields, func(f string) bool {
		return !reflect.DeepEqual(store.Normalize(a[f]), store.Normalize(b[f]))
	})
}

// editKind classifies an edit into a tier 5 operation type.
func editKind(before, after registry.Op) string {
	switch {
	case !same(before, after, "label"):
		return "rename"
	case !same(before, after, "parent"):
		return "move"
	case !same(before, after, "domain", "range"):
		return "redomain"
	}
	return "edit_definition"
}

// editOps are the person's ops that turn an applied agent op into its edited form. An added element keeps its id, and
// any other op is made again as it was edited.
func editOps(ctx context.Context, before, after registry.Op) []registry.Op {
	if !adds(before) {
		return []registry.Op{after}
	}
	t, isProperty := store.Str(before, "id"), registry.Kind(before) == "add_property"
	if isProperty && loose.Present(after["kind"]) && !same(before, after, "kind") {
		return []registry.Op{{"op": "deprecate", "target": t},
			with(after, registry.Op{"id": textutil.NewIDIn(ctx, "prp")})}
	}
	var out []registry.Op
	if !same(before, after, "label") {
		out = append(out, registry.Op{"op": "rename", "target": t, "label": after["label"]})
	}
	if !same(before, after, "definition") {
		out = append(out, registry.Op{"op": "set_definition", "target": t,
			"definition": store.Str(after, "definition")})
	}
	if !isProperty && !same(before, after, "parent") {
		out = append(out, registry.Op{"op": "set_parent", "target": t, "parent": after["parent"]})
	}
	if isProperty {
		out = append(out, propertyEdits(before, after, t)...)
	}
	if len(out) == 0 {
		return []registry.Op{{"op": "lock", "target": t}}
	}
	return out
}

// cardinality is how many values an op or a property allows.
func cardinality(m map[string]any) string {
	return cmp.Or(store.Str(m, "cardinality"), "many")
}

// propertyEdits are the domain, range and cardinality edits of a property.
func propertyEdits(before, after registry.Op, t string) []registry.Op {
	var out []registry.Op
	if !same(before, after, "domain", "range", "enum_values") {
		op := registry.Op{"op": "set_domain_range", "target": t, "domain": after["domain"], "range": after["range"]}
		if ev, ok := after["enum_values"]; ok {
			op["enum_values"] = ev
		}
		out = append(out, op)
	}
	if cardinality(before) != cardinality(after) {
		out = append(out, registry.Op{"op": "set_cardinality", "target": t, "cardinality": cardinality(after)})
	}
	return out
}

// setters has the ops that set fields of an element: the field of the op and the field of the element, which are named
// alike but for the key.
var setters = map[string]map[string]string{
	"set_parent":       {"parent": "parent"},
	"set_key":          {"property": "key"},
	"rename":           {"label": "label"},
	"set_definition":   {"definition": "definition"},
	"set_cardinality":  {"cardinality": "cardinality"},
	"set_domain_range": {"domain": "domain", "range": "range", "enum_values": "enum_values"},
}

// undoOps are the person's ops that take back an applied agent op without disturbing anything applied after it.
func undoOps(op registry.Op, inverse map[string]any, o *registry.Ontology, mergeInto string,
	rejected map[string]bool) []registry.Op {
	switch registry.Kind(op) {
	case "add_class", "add_property":
		return undoAdd(op, o, mergeInto, rejected)
	case "add_alias":
		return []registry.Op{{"op": "remove_alias", "target": op["target"], "alias": op["alias"]}}
	case "set_disjoint":
		return []registry.Op{with(op, registry.Op{"value": false})}
	}
	return undoSet(op, inverse, o)
}

// undoSet gives an element back what an op replaced. A field that somebody changed since keeps its value.
func undoSet(op registry.Op, inverse map[string]any, o *registry.Ontology) []registry.Op {
	t := store.Str(op, "target")
	now, _ := store.Normalize(o.Get(t)).(map[string]any)
	i := slices.IndexFunc(store.List(inverse, "elements"), func(e any) bool {
		m, _ := e.(map[string]any)
		return store.Str(m, "id") == t
	})
	if now == nil || i < 0 {
		return nil
	}
	was, _ := store.List(inverse, "elements")[i].(map[string]any)
	out := registry.Op{"op": op["op"], "target": t}
	for field, of := range setters[registry.Kind(op)] {
		_, said := op[field]
		said = said || registry.Kind(op) != "set_domain_range"
		if said && reflect.DeepEqual(loose.OrNil(store.Normalize(op[field])), loose.OrNil(now[of])) {
			out[field] = was[of]
		}
	}
	if len(out) == 2 {
		return nil
	}
	return []registry.Op{out}
}

// undoAdd takes back an added element: a merge into the element it duplicates, else a deprecation (a rejected
// class takes with it the properties that only exist because of it).
func undoAdd(op registry.Op, o *registry.Ontology, mergeInto string, rejected map[string]bool) []registry.Op {
	t := store.Str(op, "id")
	into, _, _ := elementOf(o, mergeInto)
	if kind, _, ok := elementOf(o, t); ok && kind == into {
		return []registry.Op{{"op": "merge", "source": t, "target": mergeInto}}
	}
	var out []registry.Op
	if registry.Kind(op) == "add_class" {
		for _, p := range o.ActiveProperties("") {
			if (p.Domain == t || (p.Kind == "object" && p.Range == t)) && !rejected[p.ID] {
				out = append(out, registry.Op{"op": "deprecate", "target": p.ID})
			}
		}
	}
	return append(out, registry.Op{"op": "deprecate", "target": t})
}
