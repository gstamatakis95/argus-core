// A person's decisions on an agent change set (review.decide_changeset): accept, edit or reject each op. A
// proposed set applies what was accepted. A set that is already live is corrected by human ops on top, which lock
// what they touch, and the knowledge graph follows. Each decision teaches the agents a rule and tags the element.

package rest

import (
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sort"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// decision is one decision on an op.
type decision struct {
	OpID      string         `json:"op_id"`
	Action    string         `json:"action"`
	Op        map[string]any `json:"op"`
	Reason    string         `json:"reason"`
	Note      *string        `json:"note"`
	MergeInto string         `json:"merge_into"`
}

// decisionsIn is the body of POST /changesets/{id}/decisions.
type decisionsIn struct {
	Decisions  []decision `json:"decisions"`
	AcceptRest bool       `json:"accept_rest"`
	Reviewer   string     `json:"reviewer"`
}

// schemaReview is one decision run over a change set.
type schemaReview struct {
	w     *wb
	csID  string
	by    map[string]decision
	rest  bool
	who   string
	rows  []store.Row
	out   map[string]string
	fixes []schemaFix
}

// schemaFix is one correction and the op row it corrects.
type schemaFix struct {
	op    registry.Op
	owner string
}

// decide answers POST /changesets/{id}/decisions.
func (g *API) decide(c *call) (any, error) {
	body := decisionsIn{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	if access.ByAgent(c.ctx) {
		return nil, status(http.StatusForbidden, "%s", access.OnlyPerson)
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	id := c.path("id")
	cs, err := w.reg.St.Get(c.ctx, registry.ChangeSets, id)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return nil, notFoundErr(id)
	}
	switch s := store.Str(cs, "status"); s {
	case "accepted", "rejected", "reverted", "reviewed":
		return nil, status(400, "change set is already %s", s)
	case "applied", "partially_reviewed":
	default:
		return nil, status(400, "deciding a proposed change set is not ported yet")
	}
	rows, err := w.regRows(registry.ChangeOps, expr.Eq("changeset_id", id), expr.Asc("idx"))
	if err != nil {
		return nil, err
	}
	sr := &schemaReview{w: w, csID: id, by: map[string]decision{}, rest: body.AcceptRest, who: body.Reviewer,
		rows: rows, out: map[string]string{}}
	for _, d := range body.Decisions {
		if d.Action != "accept" && d.Action != "edit" && d.Action != "reject" {
			return nil, status(400, "unknown action %s", d.Action)
		}
		sr.by[d.OpID] = d
	}
	return sr.correctApplied()
}

// correctApplied reviews a live change set.
func (sr *schemaReview) correctApplied() (map[string]any, error) {
	log, err := sr.w.regRows(registry.OpLog, expr.And(expr.Eq("changeset_id", sr.csID), expr.Eq("layer", "tbox")),
		expr.Asc("seq"))
	if err != nil {
		return nil, err
	}
	rejected := sr.rejectedIDs()
	for _, r := range sr.rows {
		if err := sr.one(r, log, rejected); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(sr.fixes, func(i, j int) bool { return sr.rank(sr.fixes[i].op) < sr.rank(sr.fixes[j].op) })
	applied, failed, version, err := sr.applyFixes()
	if err != nil {
		return nil, err
	}
	if err := sr.record(failed); err != nil {
		return nil, err
	}
	return sr.finish(applied, failed, version)
}

// decisionOf is the decision on an op row, if any.
func (sr *schemaReview) decisionOf(r store.Row) (decision, bool) {
	if d, ok := sr.by[store.Str(r, "id")]; ok {
		return d, true
	}
	return decision{Action: "accept"}, sr.rest
}

// rejectedIDs are the elements added by applied ops that are being rejected.
func (sr *schemaReview) rejectedIDs() map[string]bool {
	out := map[string]bool{}
	for _, r := range sr.rows {
		op := store.Map(r, "op")
		d, ok := sr.by[store.Str(r, "id")]
		if store.Str(r, "status") == "applied" && ok && d.Action == "reject" &&
			(op["op"] == "add_class" || op["op"] == "add_property") {
			out[loose.String(op["id"])] = true
		}
	}
	return out
}

// one decides one op row.
func (sr *schemaReview) one(r store.Row, log []store.Row, rejected map[string]bool) error {
	if store.Str(r, "status") != "applied" {
		return nil
	}
	d, ok := sr.decisionOf(r)
	if !ok {
		return nil
	}
	rid, op := store.Str(r, "id"), store.Map(r, "op")
	var fixes []registry.Op
	switch d.Action {
	case "accept":
		sr.out[rid] = "accepted"
		return nil
	case "edit":
		edited := merged(op, d.Op)
		if err := sr.rulesFromEdit(op, edited); err != nil {
			return err
		}
		fixes = editOps(op, edited)
		vals := store.Row{"note": d.Note, "op": edited, "reason": editKind(op, edited)}
		if err := sr.updateOp(rid, vals); err != nil {
			return err
		}
		sr.out[rid] = "edited"
	case "reject":
		reason := d.Reason
		if reason == "" {
			reason = "other"
		}
		if err := sr.updateOp(rid, store.Row{"reason": reason, "note": d.Note}); err != nil {
			return err
		}
		if err := sr.rulesFromReject(op, reason); err != nil {
			return err
		}
		fixes = undoOps(op, inverseOf(log, op), sr.w.o, d.MergeInto, rejected)
		sr.out[rid] = "rejected"
	default:
		return status(400, "unknown action %s", d.Action)
	}
	for _, f := range fixes {
		sr.fixes = append(sr.fixes, schemaFix{op: f, owner: rid})
	}
	return nil
}

// merged is an op with a person's changes on top.
func merged(op, with map[string]any) map[string]any {
	out := map[string]any{}
	maps.Copy(out, op)
	maps.Copy(out, with)
	return out
}

// updateOp changes a change op row.
func (sr *schemaReview) updateOp(id string, vals store.Row) error {
	_, err := sr.w.reg.St.Update(sr.w.ctx, registry.ChangeOps, expr.Eq("id", id), "", vals)
	return err
}

// inverseOf is what the log recorded before an op applied.
func inverseOf(log []store.Row, op map[string]any) map[string]any {
	for _, x := range log {
		if reflect.DeepEqual(store.Map(x, "op"), op) {
			return store.Map(x, "inverse")
		}
	}
	return map[string]any{"elements": []any{}}
}

// rank orders the fixes: properties are retired before the classes they use.
func (sr *schemaReview) rank(op registry.Op) int {
	if op["op"] != "deprecate" {
		return 0
	}
	if _, ok := sr.w.o.Properties[loose.String(op["target"])]; ok {
		return 1
	}
	return 2
}

// applyFixes applies the corrections as one accepted change set of a person's.
func (sr *schemaReview) applyFixes() ([]registry.Op, []registry.Failed, string, error) {
	version := sr.w.o.VersionString()
	if len(sr.fixes) == 0 {
		return nil, nil, version, nil
	}
	ctx, st := sr.w.ctx, sr.w.reg.St
	fcs, err := st.Insert(ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "correction",
		"author": sr.who, "base_version": version, "rationale": "Review of applied change set " + sr.csID,
		"decided_at": store.Now(), "created_at": store.Now()})
	if err != nil {
		return nil, nil, "", err
	}
	ops := make([]registry.Op, len(sr.fixes))
	for i, f := range sr.fixes {
		ops[i] = f.op
	}
	applied, failed, v, err := sr.w.reg.ApplyOps(ctx, ops, "human", sr.who, fcs)
	if err != nil {
		return nil, nil, "", err
	}
	bad := map[int]string{}
	for _, f := range failed {
		bad[f.Index] = f.Err
	}
	var rows []store.Row
	for i, op := range ops {
		s, note := "accepted", any(nil)
		if m, ok := bad[i]; ok {
			s, note = "skipped", m
		}
		rows = append(rows, store.Row{"changeset_id": fcs, "idx": i, "op": op, "confidence": 1.0, "support": 0,
			"evidence": []any{}, "status": s, "note": note})
	}
	if err := st.InsertMany(ctx, registry.ChangeOps, rows); err != nil {
		return nil, nil, "", err
	}
	var after any
	if len(applied) > 0 {
		after = v
	} else {
		v = version
	}
	_, err = st.Update(ctx, registry.ChangeSets, expr.Eq("id", fcs), "", store.Row{"version_after": after})
	return applied, failed, v, err
}

// record writes each op's outcome, tags its element and notes failed corrections.
func (sr *schemaReview) record(failed []registry.Failed) error {
	for _, r := range sr.rows {
		s, ok := sr.out[store.Str(r, "id")]
		if !ok {
			continue
		}
		if err := sr.updateOp(store.Str(r, "id"), store.Row{"status": s}); err != nil {
			return err
		}
		if err := sr.tagOp(store.Map(r, "op"), s); err != nil {
			return err
		}
	}
	for _, f := range failed {
		if err := sr.updateOp(sr.fixes[f.Index].owner, store.Row{"note": "correction failed: " + f.Err}); err != nil {
			return err
		}
	}
	return nil
}

// finish sets the change set's status and brings the knowledge graph in line.
func (sr *schemaReview) finish(applied []registry.Op, failed []registry.Failed, version string) (map[string]any,
	error) {
	ctx, st := sr.w.ctx, sr.w.reg.St
	left, err := st.Count(ctx, registry.ChangeOps, expr.And(expr.Eq("changeset_id", sr.csID),
		expr.Eq("status", "applied")))
	if err != nil {
		return nil, err
	}
	s := "reviewed"
	if left > 0 {
		s = "partially_reviewed"
	}
	if _, err := st.Update(ctx, registry.ChangeSets, expr.Eq("id", sr.csID), "", store.Row{"status": s}); err != nil {
		return nil, err
	}
	out := map[string]any{"changeset_id": sr.csID, "status": s, "applied": len(applied), "version": version,
		"failed": failedList(failed), "migration": map[string]any{}, "revalidation": map[string]any{}}
	if len(applied) == 0 {
		return out, nil
	}
	mig, err := sr.w.g.migrate(ctx, applied, sr.who)
	if err != nil {
		return nil, err
	}
	rv, err := sr.w.k.Revalidate(ctx)
	out["migration"], out["revalidation"] = mig, rv
	return out, err
}

// failedList is the failed ops as the API shows them.
func failedList(failed []registry.Failed) []map[string]any {
	out := []map[string]any{}
	for _, f := range failed {
		out = append(out, map[string]any{"op": f.Op, "error": f.Err})
	}
	return out
}

// tagOps maps an op outcome to the tag of its element.
var tagOps = map[string]string{"accepted": "ACCEPTED", "edited": "REVIEWED", "rejected": "REJECTED"}

// tagOp carries a decision on a schema op over to the review tag of the class or property it is about.
func (sr *schemaReview) tagOp(op map[string]any, outcome string) error {
	tag, target := tagOps[outcome], loose.String(firstOf(op, "id", "target"))
	if tag == "" || target == "" {
		return nil
	}
	adds := op["op"] == "add_class" || op["op"] == "add_property"
	if tag == "REJECTED" && !adds && op["op"] != "deprecate" {
		tag = "REVIEWED"
	}
	tags, err := sr.w.r.Tags(sr.w.ctx)
	if err != nil {
		return err
	}
	if cur := tags[target]; tag == "ACCEPTED" && (!adds || cur == "REVIEWED" || cur == "REJECTED") {
		return nil
	}
	reg, err := sr.w.reg.Ontology(sr.w.ctx, "")
	if err != nil {
		return err
	}
	switch reg.Get(target).(type) {
	case *registry.ClassDef:
		return sr.w.r.SetTag(sr.w.ctx, "class", target, tag, sr.who)
	case *registry.PropertyDef:
		return sr.w.r.SetTag(sr.w.ctx, "property", target, tag, sr.who)
	}
	return nil
}

// rule records a rule a schema decision teaches.
func (sr *schemaReview) rule(kind string, payload map[string]any) error {
	_, err := sr.w.r.AddRule(sr.w.ctx, kind, payload, sr.who, "changeset")
	return err
}

// rulesFromReject teaches the agents not to propose a rejected op again.
func (sr *schemaReview) rulesFromReject(op map[string]any, reason string) error {
	if err := sr.rule("rejected_op", map[string]any{"signature": review.OpSignature(op, sr.w.o),
		"reason": reason}); err != nil {
		return err
	}
	switch op["op"] {
	case "add_class":
		return sr.rule("forbid_type", map[string]any{"label": op["label"]})
	case "add_property":
		return sr.rule("forbid_property", map[string]any{"label": op["label"]})
	case "add_alias":
		if el := sr.w.o.Get(loose.String(op["target"])); el != nil {
			return sr.rule("cannot_merge", map[string]any{"a": op["alias"], "b": elementLabel(el)})
		}
	}
	return nil
}

// rulesFromEdit keeps an edited class's old label as an alias and teaches the parent a person chose.
func (sr *schemaReview) rulesFromEdit(before, after map[string]any) error {
	if before["op"] == "add_class" {
		if textutil.NormLabel(loose.String(before["label"])) != textutil.NormLabel(loose.String(after["label"])) {
			if _, ok := after["aliases"]; !ok {
				after["aliases"] = list(strList(before["aliases"]))
			}
			if al := strList(after["aliases"]); !slices.Contains(al, loose.String(before["label"])) {
				after["aliases"] = anyList(append(al, loose.String(before["label"])))
			}
		}
		if p := loose.String(after["parent"]); before["parent"] != after["parent"] && p != "" {
			if par := sr.w.o.Get(p); par != nil {
				return sr.rule("force_parent", map[string]any{"child": after["label"], "parent": elementLabel(par)})
			}
		}
	}
	if before["op"] == "set_parent" && before["parent"] != after["parent"] {
		child, par := sr.w.o.Get(loose.String(after["target"])), sr.w.o.Get(loose.String(after["parent"]))
		if child != nil && par != nil {
			return sr.rule("force_parent", map[string]any{"child": elementLabel(child), "parent": elementLabel(par)})
		}
	}
	return nil
}

// editKind classifies an edit into a tier 5 operation type.
func editKind(before, after map[string]any) string {
	switch {
	case before["label"] != after["label"]:
		return "rename"
	case before["parent"] != after["parent"]:
		return "move"
	case before["domain"] != after["domain"] || before["range"] != after["range"]:
		return "redomain"
	}
	return "edit_definition"
}

// editOps are the human ops that turn an applied agent op into its edited form, keeping the element id.
func editOps(before, after map[string]any) []registry.Op {
	k := loose.String(before["op"])
	if k != "add_class" && k != "add_property" {
		return []registry.Op{after}
	}
	t := before["id"]
	if k == "add_property" && firstOr(after["kind"], before["kind"]) != before["kind"] {
		fresh := merged(after, map[string]any{"id": textutil.NewID("prp")})
		return []registry.Op{{"op": "deprecate", "target": t}, fresh}
	}
	var out []registry.Op
	if after["label"] != before["label"] {
		out = append(out, registry.Op{"op": "rename", "target": t, "label": after["label"]})
	}
	if after["definition"] != before["definition"] {
		def := firstOr(after["definition"], "")
		out = append(out, registry.Op{"op": "set_definition", "target": t, "definition": def})
	}
	if k == "add_class" && after["parent"] != before["parent"] {
		out = append(out, registry.Op{"op": "set_parent", "target": t, "parent": after["parent"]})
	}
	if k == "add_property" {
		out = append(out, propertyEdits(t, before, after)...)
	}
	if len(out) == 0 {
		return []registry.Op{{"op": "lock", "target": t}}
	}
	return out
}

// propertyEdits are the domain, range and cardinality edits of a property.
func propertyEdits(t any, before, after map[string]any) []registry.Op {
	var out []registry.Op
	if !reflect.DeepEqual(after["domain"], before["domain"]) || !reflect.DeepEqual(after["range"], before["range"]) ||
		!reflect.DeepEqual(after["enum_values"], before["enum_values"]) {
		op := registry.Op{"op": "set_domain_range", "target": t, "domain": after["domain"], "range": after["range"]}
		if ev, ok := after["enum_values"]; ok {
			op["enum_values"] = ev
		}
		out = append(out, op)
	}
	if firstOr(after["cardinality"], "many") != firstOr(before["cardinality"], "many") {
		out = append(out, registry.Op{"op": "set_cardinality", "target": t,
			"cardinality": firstOr(after["cardinality"], "many")})
	}
	return out
}

// undoSetters say which field of the element before a setter op restores it.
var undoSetters = map[string][2]string{"set_parent": {"parent", "parent"}, "set_key": {"property", "key"},
	"rename": {"label", "label"}}

// undoOps are the human ops that take back an applied agent op without disturbing anything applied after it.
func undoOps(op, inverse map[string]any, o *registry.Ontology, mergeInto string,
	rejected map[string]bool) []registry.Op {
	k := loose.String(op["op"])
	if k == "add_class" || k == "add_property" {
		return undoAdd(op, o, mergeInto, rejected)
	}
	switch k {
	case "add_alias":
		return []registry.Op{{"op": "remove_alias", "target": op["target"], "alias": op["alias"]}}
	case "set_disjoint":
		return []registry.Op{merged(op, map[string]any{"value": false})}
	}
	t := op["target"]
	was := map[string]any{}
	els, _ := inverse["elements"].([]any)
	for _, e := range els {
		if m, ok := e.(map[string]any); ok && m["id"] == t {
			was = m
		}
	}
	if f, ok := undoSetters[k]; ok {
		return []registry.Op{{"op": k, "target": t, f[0]: was[f[1]]}}
	}
	switch k {
	case "set_cardinality":
		return []registry.Op{{"op": k, "target": t, "cardinality": firstOr(was["cardinality"], "many")}}
	case "set_domain_range":
		return []registry.Op{{"op": k, "target": t, "domain": was["domain"], "range": was["range"]}}
	case "set_definition":
		return []registry.Op{{"op": k, "target": t, "definition": firstOr(was["definition"], "")}}
	}
	return nil
}

// undoAdd takes back an added class or property: merged into another, else retired with the properties that
// only exist because of it.
func undoAdd(op map[string]any, o *registry.Ontology, mergeInto string, rejected map[string]bool) []registry.Op {
	t := loose.String(op["id"])
	if mergeInto != "" {
		if m, el := o.Get(mergeInto), o.Get(t); m != nil && el != nil && reflect.TypeOf(m) == reflect.TypeOf(el) {
			return []registry.Op{{"op": "merge", "source": t, "target": mergeInto}}
		}
	}
	var out []registry.Op
	if op["op"] == "add_class" {
		for _, p := range o.ActiveProperties("") {
			if (p.Domain == t || (p.Kind == "object" && p.Range == t)) && !rejected[p.ID] {
				out = append(out, registry.Op{"op": "deprecate", "target": p.ID})
			}
		}
	}
	return append(out, registry.Op{"op": "deprecate", "target": t})
}
