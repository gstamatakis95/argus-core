// Review of a schema change set discovery already applied (review.decide_changeset and _correct_applied): accept
// confirms an op, edit and reject become a person's ops on top of the applied ones (so they lock what they touch),
// the rules a reviewer teaches are recorded, and instances are brought in line with the corrected schema.

package review

import (
	"context"
	"maps"
	"reflect"
	"sort"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// OpDecision is a reviewer's decision on one op of a change set: accept, edit (with the changed fields) or
// reject (with a reason, and for a duplicate element the element it should be merged into).
type OpDecision struct {
	OpID      string
	Action    string
	Op        map[string]any
	Reason    string
	Note      string
	MergeInto string
}

// schemaMigrator brings instances in line with applied schema corrections. The knowledge graph adapter has it.
type schemaMigrator interface {
	MigrateSchema(ctx context.Context, ops []registry.Op, o *registry.Ontology, items func(context.Context,
		string, map[string]any) error) (map[string]any, error)
}

// csReview is the state of one change set review.
type csReview struct {
	r        *Review
	reg      *registry.Store
	cs       string
	reviewer string
	onto     *registry.Ontology
	log      []store.Row
	fixes    []registry.Op
	owner    []string
	outcome  map[string]string
	order    []string
	byRow    map[string]store.Row
}

// DecideChangeset reviews a change set discovery applied. Ops without a decision are accepted with acceptRest
// and left alone otherwise.
func (r *Review) DecideChangeset(ctx context.Context, reg *registry.Store, csID string, decisions []OpDecision,
	reviewer string, acceptRest bool) (map[string]any, error) {
	if err := onlyPerson(ctx); err != nil {
		return nil, err
	}
	cs, err := reg.St.Get(ctx, registry.ChangeSets, csID)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return nil, notFound(csID)
	}
	if st := store.Str(cs, "status"); st != "applied" && st != "partially_reviewed" {
		return nil, invalid("change set is already %s", st)
	}
	ctx = r.acting(ctx, reviewer, "review of change set "+csID)
	c := &csReview{r: r, reg: reg, cs: csID, reviewer: reviewer, outcome: map[string]string{},
		byRow: map[string]store.Row{}}
	if c.onto, err = reg.Ontology(ctx, ""); err != nil {
		return nil, err
	}
	rows, err := reg.St.Rows(ctx, registry.ChangeOps, store.Query{Where: expr.Eq("changeset_id", csID),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	if c.log, err = reg.St.Rows(ctx, registry.OpLog, store.Query{Where: expr.And(expr.Eq("changeset_id", csID),
		expr.Eq("layer", "tbox")), Order: []expr.Order{expr.Asc("seq")}}); err != nil {
		return nil, err
	}
	if err := c.decideAll(ctx, rows, decisions, acceptRest); err != nil {
		return nil, err
	}
	return c.finish(ctx)
}

// decideAll walks the applied ops and turns each decision into fixes.
func (c *csReview) decideAll(ctx context.Context, rows []store.Row, decisions []OpDecision, acceptRest bool) error {
	by := map[string]OpDecision{}
	for _, d := range decisions {
		by[d.OpID] = d
	}
	rejected := map[string]bool{}
	for _, row := range rows {
		op := store.Map(row, "op")
		k := registry.Kind(op)
		if d, ok := by[store.Str(row, "id")]; ok && store.Str(row, "status") == "applied" && d.Action == "reject" &&
			(k == "add_class" || k == "add_property") {
			rejected[strOf(op, "id")] = true
		}
	}
	for _, row := range rows {
		c.byRow[store.Str(row, "id")] = row
		if store.Str(row, "status") != "applied" {
			continue
		}
		d, ok := by[store.Str(row, "id")]
		if !ok && !acceptRest {
			continue
		}
		if !ok {
			d = OpDecision{Action: "accept"}
		}
		if err := c.decide(ctx, row, d, rejected); err != nil {
			return err
		}
	}
	return nil
}

// decide handles one op.
func (c *csReview) decide(ctx context.Context, row store.Row, d OpDecision, rejected map[string]bool) error {
	id, op := store.Str(row, "id"), store.Map(row, "op")
	var fixes []registry.Op
	switch d.Action {
	case "accept":
		c.setOutcome(id, "accepted")
		return nil
	case "edit":
		edited := registry.Op{}
		maps.Copy(edited, op)
		maps.Copy(edited, d.Op)
		if err := c.rulesFromEdit(ctx, op, edited); err != nil {
			return err
		}
		fixes = editOps(ctx, op, edited)
		if _, err := c.reg.St.Update(ctx, registry.ChangeOps, expr.Eq("id", id), "", store.Row{
			"note": nullStr(d.Note), "op": edited, "reason": editKind(op, edited)}); err != nil {
			return err
		}
		c.setOutcome(id, "edited")
	case "reject":
		reason := d.Reason
		if reason == "" {
			reason = "other"
		}
		if _, err := c.reg.St.Update(ctx, registry.ChangeOps, expr.Eq("id", id), "", store.Row{"reason": reason,
			"note": nullStr(d.Note)}); err != nil {
			return err
		}
		if err := c.r.rulesFromReject(ctx, op, c.onto, c.reviewer, reason); err != nil {
			return err
		}
		fixes = undoOps(op, c.inverseOf(op), c.onto, d.MergeInto, rejected)
		c.setOutcome(id, "rejected")
	default:
		return invalid("unknown action %s", d.Action)
	}
	for _, f := range fixes {
		c.fixes = append(c.fixes, f)
		c.owner = append(c.owner, id)
	}
	return nil
}

// setOutcome records an op's outcome in decision order.
func (c *csReview) setOutcome(id, status string) {
	if _, ok := c.outcome[id]; !ok {
		c.order = append(c.order, id)
	}
	c.outcome[id] = status
}

// inverseOf is what the log recorded the op replaced.
func (c *csReview) inverseOf(op registry.Op) map[string]any {
	want := store.Normalize(op)
	for _, x := range c.log {
		if reflect.DeepEqual(store.Normalize(store.Map(x, "op")), want) {
			return store.Map(x, "inverse")
		}
	}
	return map[string]any{}
}

// finish applies the fixes as a correction change set, records the outcomes and migrates the instances.
func (c *csReview) finish(ctx context.Context) (map[string]any, error) {
	rank := func(op registry.Op) int {
		if registry.Kind(op) != "deprecate" {
			return 0
		}
		if _, ok := c.onto.Properties[strOf(op, "target")]; ok {
			return 1
		}
		return 2
	}
	idx := make([]int, len(c.fixes))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return rank(c.fixes[idx[a]]) < rank(c.fixes[idx[b]]) })
	fixes, owner := make([]registry.Op, len(idx)), make([]string, len(idx))
	for i, j := range idx {
		fixes[i], owner[i] = c.fixes[j], c.owner[j]
	}
	version := c.onto.VersionString()
	var applied []registry.Op
	var failed []registry.Failed
	if len(fixes) > 0 {
		var err error
		if applied, failed, version, err = c.correction(ctx, fixes); err != nil {
			return nil, err
		}
	}
	if err := c.record(ctx, failed, owner); err != nil {
		return nil, err
	}
	return c.result(ctx, applied, failed, version)
}

// correction applies the fixes as a person's change set.
func (c *csReview) correction(ctx context.Context, fixes []registry.Op) ([]registry.Op, []registry.Failed, string,
	error) {
	st := c.reg.St
	fcs, err := st.Insert(ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "correction",
		"author": c.reviewer, "base_version": c.onto.VersionString(),
		"rationale": "Review of applied change set " + c.cs, "decided_at": store.Now()})
	if err != nil {
		return nil, nil, "", err
	}
	applied, failed, version, err := c.reg.ApplyOps(ctx, fixes, "human", c.reviewer, fcs)
	if err != nil {
		return nil, nil, "", err
	}
	bad := map[int]string{}
	for _, f := range failed {
		bad[f.Index] = f.Err
	}
	rows := make([]store.Row, len(fixes))
	for i, f := range fixes {
		status, note := "accepted", any(nil)
		if msg, ok := bad[i]; ok {
			status, note = "skipped", msg
		}
		rows[i] = store.Row{"changeset_id": fcs, "idx": i, "op": f, "confidence": 1.0,
			"support": 0, "evidence": []any{}, "status": status, "note": note}
	}
	if err := st.InsertMany(ctx, registry.ChangeOps, rows); err != nil {
		return nil, nil, "", err
	}
	after := any(nil)
	if len(applied) > 0 {
		after = version
	}
	_, err = st.Update(ctx, registry.ChangeSets, expr.Eq("id", fcs), "", store.Row{"version_after": after})
	return applied, failed, version, err
}

// record writes each op's outcome and tag, and the notes of corrections that failed.
func (c *csReview) record(ctx context.Context, failed []registry.Failed, owner []string) error {
	st := c.reg.St
	for _, id := range c.order {
		status := c.outcome[id]
		row := store.Row{"status": status}
		if _, err := st.Update(ctx, registry.ChangeOps, expr.Eq("id", id), "", row); err != nil {
			return err
		}
		o, err := c.reg.Ontology(ctx, "")
		if err != nil {
			return err
		}
		if err := c.r.tagOp(ctx, o, store.Map(c.byRow[id], "op"), status, c.reviewer); err != nil {
			return err
		}
	}
	for _, f := range failed {
		if _, err := st.Update(ctx, registry.ChangeOps, expr.Eq("id", owner[f.Index]), "", store.Row{
			"note": "correction failed: " + f.Err}); err != nil {
			return err
		}
	}
	return nil
}

// result sets the change set's status, migrates instances and reports.
func (c *csReview) result(ctx context.Context, applied []registry.Op, failed []registry.Failed, version string) (
	map[string]any, error) {
	st := c.reg.St
	left, err := st.Count(ctx, registry.ChangeOps, expr.And(expr.Eq("changeset_id", c.cs),
		expr.Eq("status", "applied")))
	if err != nil {
		return nil, err
	}
	status := "reviewed"
	if left > 0 {
		status = "partially_reviewed"
	}
	if _, err := st.Update(ctx, registry.ChangeSets, expr.Eq("id", c.cs), "", store.Row{"status": status}); err != nil {
		return nil, err
	}
	fl := []any{}
	for _, f := range failed {
		fl = append(fl, map[string]any{"op": f.Op, "error": f.Err})
	}
	out := map[string]any{"changeset_id": c.cs, "status": status, "applied": len(applied), "version": version,
		"failed": fl, "migration": map[string]any{}, "revalidation": map[string]any{}}
	if len(applied) == 0 {
		return out, nil
	}
	if out["migration"], err = c.r.migrate(ctx, applied); err != nil {
		return nil, err
	}
	if c.r.graph != nil {
		if out["revalidation"], err = c.r.graph.Revalidate(ctx); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// migrate brings instances in line with applied schema ops through the knowledge graph, when it can.
func (r *Review) migrate(ctx context.Context, ops []registry.Op) (map[string]any, error) {
	m, ok := r.graph.(schemaMigrator)
	if !ok || r.schema == nil {
		return map[string]any{}, nil
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	return m.MigrateSchema(ctx, ops, o, func(ctx context.Context, target string, payload map[string]any) error {
		_, err := r.AddItem(ctx, knowledge.Item{Kind: "retype", TargetID: target, Status: "open", Priority: 0.8,
			Payload: payload})
		return err
	})
}

// rulesFromEdit records what an edit teaches discovery: a renamed class keeps its old label as an alias, and a
// moved class gets a force_parent rule.
func (c *csReview) rulesFromEdit(ctx context.Context, before, after registry.Op) error {
	k := registry.Kind(before)
	if k == "add_class" {
		if textutil.NormLabel(strOf(before, "label")) != textutil.NormLabel(strOf(after, "label")) {
			if _, ok := after["aliases"]; !ok {
				after["aliases"] = append([]any{}, anyList(before["aliases"])...)
			}
			al := anyList(after["aliases"])
			if !containsAny(al, strOf(before, "label")) {
				after["aliases"] = append(append([]any{}, al...), strOf(before, "label"))
			}
		}
		if !reflect.DeepEqual(before["parent"], after["parent"]) && loose.Present(after["parent"]) {
			if par := c.onto.Get(strOf(after, "parent")); par != nil {
				par := labelOf(c.onto, strOf(after, "parent"))
				if err := c.forceParent(ctx, strOf(after, "label"), par); err != nil {
					return err
				}
			}
		}
	}
	if k == "set_parent" && !reflect.DeepEqual(before["parent"], after["parent"]) {
		ch, par := strOf(after, "target"), strOf(after, "parent")
		if c.onto.Get(ch) != nil && c.onto.Get(par) != nil {
			return c.forceParent(ctx, labelOf(c.onto, ch), labelOf(c.onto, par))
		}
	}
	return nil
}

// forceParent records a force_parent rule.
func (c *csReview) forceParent(ctx context.Context, child, parent string) error {
	_, err := c.r.AddRule(ctx, "force_parent", map[string]any{"child": child, "parent": parent}, c.reviewer,
		"changeset")
	return err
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
		if o.Get(strOf(op, "target")) != nil {
			_, err = r.AddRule(ctx, "cannot_merge", map[string]any{"a": op["alias"],
				"b": labelOf(o, strOf(op, "target"))}, reviewer, "changeset")
		}
	}
	return err
}

// editKind classifies an edit into a tier 5 operation type.
func editKind(before, after registry.Op) string {
	switch {
	case !reflect.DeepEqual(before["label"], after["label"]):
		return "rename"
	case !reflect.DeepEqual(before["parent"], after["parent"]):
		return "move"
	case !reflect.DeepEqual(before["domain"], after["domain"]) || !reflect.DeepEqual(before["range"], after["range"]):
		return "redomain"
	}
	return "edit_definition"
}

// editOps are the person's ops that turn an applied agent op into its edited form, keeping the element id.
func editOps(ctx context.Context, before, after registry.Op) []registry.Op {
	k, t := registry.Kind(before), strOf(before, "id")
	if k != "add_class" && k != "add_property" {
		return nil
	}
	if k == "add_property" && orDefault(after, "kind", before["kind"]) != before["kind"] {
		n := registry.Op{}
		maps.Copy(n, after)
		n["id"] = textutil.NewIDIn(ctx, "prp")
		return []registry.Op{{"op": "deprecate", "target": t}, n}
	}
	var out []registry.Op
	if !reflect.DeepEqual(after["label"], before["label"]) {
		out = append(out, registry.Op{"op": "rename", "target": t, "label": after["label"]})
	}
	if !reflect.DeepEqual(after["definition"], before["definition"]) {
		out = append(out, registry.Op{"op": "set_definition", "target": t, "definition": orDefault(after,
			"definition", "")})
	}
	if k == "add_class" && !reflect.DeepEqual(after["parent"], before["parent"]) {
		out = append(out, registry.Op{"op": "set_parent", "target": t, "parent": after["parent"]})
	}
	if k == "add_property" {
		out = append(out, propertyEdits(before, after, t)...)
	}
	if len(out) == 0 {
		return []registry.Op{{"op": "lock", "target": t}}
	}
	return out
}

// propertyEdits are the domain, range and cardinality edits of a property.
func propertyEdits(before, after registry.Op, t string) []registry.Op {
	var out []registry.Op
	for _, f := range []string{"domain", "range", "enum_values"} {
		if !reflect.DeepEqual(after[f], before[f]) {
			op := registry.Op{"op": "set_domain_range", "target": t, "domain": after["domain"], "range": after["range"]}
			if ev, ok := after["enum_values"]; ok {
				op["enum_values"] = ev
			}
			out = append(out, op)
			break
		}
	}
	if orDefault(after, "cardinality", "many") != orDefault(before, "cardinality", "many") {
		out = append(out, registry.Op{"op": "set_cardinality", "target": t,
			"cardinality": orDefault(after, "cardinality", "many")})
	}
	return out
}

// undoOps are the person's ops that take back an applied agent op without disturbing anything applied after it.
func undoOps(op registry.Op, inverse map[string]any, o *registry.Ontology, mergeInto string,
	alsoRejected map[string]bool) []registry.Op {
	k := registry.Kind(op)
	prev := map[string]map[string]any{}
	for _, e := range anyList(inverse["elements"]) {
		if m, ok := e.(map[string]any); ok {
			prev[strOf(m, "id")] = m
		}
	}
	if k == "add_class" || k == "add_property" {
		return undoAdd(op, o, mergeInto, alsoRejected)
	}
	switch k {
	case "add_alias":
		return []registry.Op{{"op": "remove_alias", "target": op["target"], "alias": op["alias"]}}
	case "set_disjoint":
		n := registry.Op{}
		maps.Copy(n, op)
		n["value"] = false
		return []registry.Op{n}
	}
	t := strOf(op, "target")
	was := prev[t]
	if was == nil {
		was = map[string]any{}
	}
	switch k {
	case "set_parent":
		return []registry.Op{{"op": "set_parent", "target": t, "parent": was["parent"]}}
	case "set_key":
		return []registry.Op{{"op": "set_key", "target": t, "property": was["key"]}}
	case "set_cardinality":
		return []registry.Op{{"op": "set_cardinality", "target": t, "cardinality": orDefault(was, "cardinality",
			"many")}}
	case "set_domain_range":
		return []registry.Op{{"op": "set_domain_range", "target": t, "domain": was["domain"], "range": was["range"]}}
	case "rename":
		return []registry.Op{{"op": "rename", "target": t, "label": was["label"]}}
	case "set_definition":
		return []registry.Op{{"op": "set_definition", "target": t, "definition": orDefault(was, "definition", "")}}
	}
	return nil
}

// undoAdd takes back an added element: a merge into the element it duplicates, else a deprecation (a rejected
// class takes with it the properties that only exist because of it).
func undoAdd(op registry.Op, o *registry.Ontology, mergeInto string, alsoRejected map[string]bool) []registry.Op {
	t := strOf(op, "id")
	if mergeInto != "" && o.Get(mergeInto) != nil && o.Get(t) != nil &&
		reflect.TypeOf(o.Get(mergeInto)) == reflect.TypeOf(o.Get(t)) {
		return []registry.Op{{"op": "merge", "source": t, "target": mergeInto}}
	}
	var out []registry.Op
	if registry.Kind(op) == "add_class" {
		for _, p := range o.ActiveProperties("") {
			if (p.Domain == t || (p.Kind == "object" && p.Range == t)) && !alsoRejected[p.ID] {
				out = append(out, registry.Op{"op": "deprecate", "target": p.ID})
			}
		}
	}
	return append(out, registry.Op{"op": "deprecate", "target": t})
}

// strOf reads a string field.
func strOf(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// orDefault is m[k] when the key is there, else def.
func orDefault(m map[string]any, k string, def any) any {
	if v, ok := m[k]; ok {
		return v
	}
	return def
}

// anyList reads a list field.
func anyList(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	}
	return nil
}

// containsAny tells whether a list holds a string.
func containsAny(xs []any, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// labelOf is an element's label.
func labelOf(o *registry.Ontology, id string) string {
	_, l, _ := elementOf(o, id)
	return l
}

// nullStr stores an empty note as NULL.
func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
