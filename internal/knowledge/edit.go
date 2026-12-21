// A person's corrections of the graph (the port of review._edit, review._reject and review.retype_entity, and the
// checks of explore.edit_fact): a corrected fact replaces the wrong one, which is rejected and kept for audit, and a
// re-typed entity is locked to its new class.

package knowledge

import (
	"context"
	"fmt"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// FactEdit is what a person changes in a fact; empty fields keep the fact's own.
type FactEdit struct {
	PropertyID      string
	ObjectID        string
	Value           any
	HasValue        bool
	AssertionStatus string
}

// EditFact corrects a fact: the old one is rejected (with a block_fact rule and an example), and a committed,
// locked fact by the person takes its place with the same evidence. It returns the new fact's id.
func (k *Knowledge) EditFact(ctx context.Context, id string, e FactEdit, reviewer, reason string) (string, error) {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return "", err
	}
	if a == nil {
		return "", notFound(id)
	}
	switch store.Str(a, "status") {
	case "rejected", "retracted", "superseded":
		return "", invalid("this fact is %s and can no longer be edited", store.Str(a, "status"))
	}
	o, err := k.onto(ctx)
	if err != nil {
		return "", err
	}
	pid := firstNonEmpty(e.PropertyID, store.Str(a, "property_id"))
	p, ok := o.Property(pid)
	if !ok {
		return "", notFound(pid)
	}
	if p.Kind == "object" && e.ObjectID == "" && store.Str(a, "object_id") == "" {
		return "", invalid("choose the entity this fact points to")
	}
	if e.ObjectID != "" {
		if got, err := k.Entity(ctx, e.ObjectID); err != nil || got == nil {
			return "", firstErr(err, notFound(e.ObjectID))
		}
	}
	ctx = k.acting(ctx, "human", reviewer, "edit fact", true)
	var out string
	err = k.st.InTx(ctx, func(ctx context.Context) error {
		var err error
		out, err = k.edit(ctx, a, p, e, reviewer, reason)
		if err != nil {
			return err
		}
		return k.review.SupersedeOpen(ctx, id)
	})
	return out, err
}

// edit writes a correction once the checks passed.
func (k *Knowledge) edit(ctx context.Context, a store.Row, p Property, e FactEdit, reviewer, reason string) (string,
	error) {
	if e.PropertyID == "" && e.ObjectID == "" && !e.HasValue && e.AssertionStatus == "" {
		return store.Str(a, "id"), k.commit(ctx, a, reviewer)
	}
	value := a["value"]
	if e.HasValue {
		value = e.Value
	}
	var vnorm any
	if p.Kind == "data" {
		dt := p.Range
		if dt == "string" {
			dt = ""
		}
		_, n := Normalize(value, dt)
		vnorm = n
	}
	if err := k.reject(ctx, a, reviewer, firstNonEmpty(reason, "wrong_value")); err != nil {
		return "", err
	}
	if err := k.statusRule(ctx, a, p.ID, e.AssertionStatus, reviewer); err != nil {
		return "", err
	}
	nf, err := k.insertCorrection(ctx, a, p, e, value, vnorm)
	if err != nil {
		return "", err
	}
	if err := k.copyEvidence(ctx, a, nf, p.ID, firstNonEmpty(e.ObjectID, fmt.Sprint(vnorm)), reviewer); err != nil {
		return "", err
	}
	if err := k.review.SetTag(ctx, "fact", nf, "REVIEWED", reviewer); err != nil {
		return "", err
	}
	return nf, k.logABox(ctx, map[string]any{"op": "assert", "id": nf, "corrects": store.Str(a, "id")}, "human",
		reviewer)
}

// statusRule remembers a corrected reading of a wording, so later extractions take the corrected status.
func (k *Knowledge) statusRule(ctx context.Context, a store.Row, pid, status, reviewer string) error {
	wording, _ := store.Map(a, "features")["predicate"].(string)
	if wording == "" || status == "" || status == store.Str(a, "assertion_status") ||
		pid != store.Str(a, "property_id") {
		return nil
	}
	_, err := k.review.AddRule(ctx, "predicate_status", map[string]any{"predicate": wording, "property": pid,
		"status": status}, reviewer, "review")
	return err
}

// insertCorrection writes the person's fact that replaces a wrong one.
func (k *Knowledge) insertCorrection(ctx context.Context, a store.Row, p Property, e FactEdit, value, vnorm any) (
	string, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return "", err
	}
	r := store.Row{"subject_id": a["subject_id"], "property_id": p.ID, "object_id": nil, "value": nil,
		"value_norm": vnorm, "assertion_status": firstNonEmpty(e.AssertionStatus, store.Str(a, "assertion_status")),
		"confidence": 1.0, "status": "committed", "speaker": a["speaker"], "valid_from": a["valid_from"],
		"valid_to": nil, "ontology_version": o.Version(), "origin": "human", "locked": true,
		"features": map[string]any{}, "run_id": nil}
	if p.Kind == "object" {
		r["object_id"] = firstNonEmpty(e.ObjectID, store.Str(a, "object_id"))
	} else {
		r["value"] = value
	}
	return k.insert(ctx, Assertions, r)
}

// copyEvidence gives the corrected fact the evidence of the wrong one, each quote kept as a corrected example.
func (k *Knowledge) copyEvidence(ctx context.Context, a store.Row, nf, pid, object, reviewer string) error {
	evs, err := k.EvidenceFor(ctx, store.Str(a, "id"))
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if _, err := k.AddEvidence(ctx, "assertion", nf, spanOf(ev)); err != nil {
			return err
		}
		if _, err := k.review.AddRule(ctx, "fact_example", map[string]any{"quote": ev["quote"],
			"verdict": "corrected", "property": pid, "object": object}, reviewer, "review"); err != nil {
			return err
		}
	}
	return nil
}

// spanOf reads an evidence row back as a span.
func spanOf(ev store.Row) Span {
	return Span{DocID: store.Str(ev, "doc_id"), Revision: int(store.Int(ev, "revision")),
		Start: int(store.Int(ev, "start")), End: int(store.Int(ev, "end")), Quote: store.Str(ev, "quote"),
		Speaker: store.Str(ev, "speaker"), Context: store.Str(ev, "context")}
}

// reject takes a fact out of the live view on a person's word, with a block_fact rule and an example.
func (k *Knowledge) reject(ctx context.Context, a store.Row, reviewer, reason string) error {
	id := store.Str(a, "id")
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), store.Row{"status": "rejected",
		"locked": true}); err != nil {
		return err
	}
	if err := k.review.SetTag(ctx, "fact", id, "REJECTED", reviewer); err != nil {
		return err
	}
	if err := k.logABox(ctx, map[string]any{"op": "retract", "id": id, "reason": reason}, "human",
		reviewer); err != nil {
		return err
	}
	obj := a["object_id"]
	if store.Str(a, "object_id") == "" {
		obj = a["value_norm"]
	}
	if _, err := k.review.AddRule(ctx, "block_fact", map[string]any{"subject": a["subject_id"],
		"property": a["property_id"], "object": obj}, reviewer, "review"); err != nil {
		return err
	}
	evs, err := k.EvidenceFor(ctx, id)
	if err != nil || len(evs) == 0 {
		return err
	}
	_, err = k.review.AddRule(ctx, "fact_example", map[string]any{"quote": evs[0]["quote"], "verdict": "reject",
		"reason": reason, "property": a["property_id"]}, reviewer, "review")
	return err
}

// commit accepts a fact unchanged: a single-valued property's other open statements are superseded.
func (k *Knowledge) commit(ctx context.Context, a store.Row, reviewer string) error {
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	p, ok := o.Property(store.Str(a, "property_id"))
	if ok && p.Cardinality == "one" && store.Str(a, "assertion_status") == "asserted" {
		if err := k.supersedeOthers(ctx, a); err != nil {
			return err
		}
	}
	id := store.Str(a, "id")
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), store.Row{"status": "committed", "locked": true,
		"confidence": 1.0}); err != nil {
		return err
	}
	if err := k.review.SetTag(ctx, "fact", id, "ACCEPTED", reviewer); err != nil {
		return err
	}
	return k.logABox(ctx, map[string]any{"op": "approve", "id": id}, "human", reviewer)
}

// supersedeOthers ends the other open committed statements of a single-valued property.
func (k *Knowledge) supersedeOthers(ctx context.Context, a store.Row) error {
	others, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", a["subject_id"]),
		expr.Eq("property_id", a["property_id"]), expr.Eq("status", "committed")))
	if err != nil {
		return err
	}
	end := firstNonEmpty(store.Str(a, "valid_from"), store.Now()[:10])
	for _, o := range others {
		if store.Str(o, "id") == store.Str(a, "id") || store.Str(o, "assertion_status") != "asserted" ||
			store.Str(o, "valid_to") != "" {
			continue
		}
		if _, err := k.update(ctx, Assertions, expr.Eq("id", o["id"]), store.Row{"status": "superseded",
			"valid_to": end}); err != nil {
			return err
		}
	}
	return nil
}

// Retype moves an entity to another class on a person's word: it is locked there, tagged REVIEWED and kept as a
// type example.
func (k *Knowledge) Retype(ctx context.Context, id, classID, reviewer string) (store.Row, error) {
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, notFound(id)
	}
	if _, ok := o.Class(classID); !ok {
		return nil, notFound(classID)
	}
	eid := store.Str(e, "id")
	vals := store.Row{"class_id": classID, "locked": true}
	if store.Str(e, "status") == "untyped" {
		vals["status"] = "active"
	}
	ctx = k.acting(ctx, "human", reviewer, "retype entity", true)
	err = k.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := k.update(ctx, Entities, expr.Eq("id", eid), vals); err != nil {
			return err
		}
		if err := k.review.SetTag(ctx, "entity", eid, "REVIEWED", reviewer); err != nil {
			return err
		}
		if err := k.logABox(ctx, map[string]any{"op": "retype_entity", "id": eid, "from": e["class_id"],
			"to": classID}, "human", reviewer); err != nil {
			return err
		}
		_, err := k.review.AddRule(ctx, "type_example", map[string]any{"name": e["name"], "class": classID},
			reviewer, "review")
		return err
	})
	if err != nil {
		return nil, err
	}
	return k.get(ctx, Entities, eid)
}

// firstErr returns the first non-nil error.
func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
