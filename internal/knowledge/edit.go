// A person's corrections of the graph: a corrected fact replaces the wrong one, which is rejected and kept for audit,
// and a re-typed entity is locked to its new class.

package knowledge

import (
	"cmp"
	"context"
	"maps"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// FactEdit is what a person changes in a fact. Empty fields keep the fact's own.
type FactEdit struct {
	PropertyID      string
	ObjectID        string
	Value           any
	HasValue        bool
	AssertionStatus string
}

// EditFact corrects a fact: the old one is rejected (with a block_fact rule and an example), and a committed,
// locked fact by the person takes its place with the same evidence. An agent's correction is neither locked nor a rule.
// It returns the new fact's id.
func (k *Knowledge) EditFact(ctx context.Context, id string, e FactEdit, reviewer, reason string) (string, error) {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return "", err
	}
	if a == nil {
		return "", fault.Missing(id)
	}
	if err := Yields(ctx, a); err != nil {
		return "", err
	}
	switch store.Str(a, "status") {
	case "rejected", "retracted", "superseded", "merged":
		return "", fault.Invalid("this fact is %s and can no longer be edited", store.Str(a, "status"))
	}
	o, err := k.onto(ctx)
	if err != nil {
		return "", err
	}
	p, err := checkEdit(o, a, e)
	if err != nil {
		return "", err
	}
	if e.ObjectID != "" {
		got, err := k.Entity(ctx, e.ObjectID)
		if err != nil || got == nil {
			return "", firstErr(err, fault.Missing(e.ObjectID))
		}
		e.ObjectID = store.Str(got, "id")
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

// checkEdit refuses a correction that would leave a fact without its object or value, or that names something that does
// not exist or was retired. It returns the property the corrected fact has.
func checkEdit(o Ontology, a store.Row, e FactEdit) (Property, error) {
	pid := cmp.Or(e.PropertyID, store.Str(a, "property_id"))
	if err := CheckProperty(o, pid); err != nil {
		return Property{}, err
	}
	p, _ := o.Property(pid)
	if e.AssertionStatus != "" {
		if err := CheckStance(e.AssertionStatus); err != nil {
			return p, err
		}
	}
	switch {
	case p.Kind == "object" && e.ObjectID == "" && store.Str(a, "object_id") == "":
		return p, fault.Invalid("choose the entity this fact points to")
	case p.Kind == "data" && e.HasValue:
		return p, CheckValue(e.Value)
	case p.Kind == "data" && e.PropertyID != "":
		return p, CheckValue(a["value"])
	}
	return p, nil
}

// edit writes a correction once the checks passed.
func (k *Knowledge) edit(ctx context.Context, a store.Row, p Property, e FactEdit, reviewer, reason string) (string,
	error) {
	if e.PropertyID == "" && e.ObjectID == "" && !e.HasValue && e.AssertionStatus == "" {
		if err := onlyPerson(ctx); err != nil {
			return "", err
		}
		return store.Str(a, "id"), k.commit(ctx, a, reviewer)
	}
	value := a["value"]
	if e.HasValue {
		value = e.Value
	}
	if err := k.reject(ctx, a, reviewer, cmp.Or(reason, "wrong_value")); err != nil {
		return "", err
	}
	if err := k.statusRule(ctx, a, p.ID, e.AssertionStatus, reviewer); err != nil {
		return "", err
	}
	nf, err := k.insertCorrection(ctx, a, p, e, value)
	if err != nil {
		return "", err
	}
	if err := k.takeOver(ctx, a, nf, reviewer); err != nil {
		return "", err
	}
	if err := k.copyEvidence(ctx, a, nf, reviewer); err != nil {
		return "", err
	}
	if err := k.review.SetTag(ctx, "fact", nf, "REVIEWED", reviewer); err != nil {
		return "", err
	}
	return nf, k.logABox(ctx, map[string]any{"op": "assert", "id": nf, "corrects": store.Str(a, "id")}, "human",
		reviewer)
}

// statusRule remembers a corrected reading of a wording, so later extractions take the corrected status. A wording
// is the key of a predicate with its polarity. A fact from before the two were told apart has it as its predicate.
func (k *Knowledge) statusRule(ctx context.Context, a store.Row, pid, status, reviewer string) error {
	feats := store.Map(a, "features")
	wording := cmp.Or(store.Str(feats, "wording"), store.Str(feats, "predicate"))
	if wording == "" || status == "" || status == store.Str(a, "assertion_status") ||
		pid != store.Str(a, "property_id") {
		return nil
	}
	_, err := k.review.AddRule(ctx, "predicate_status", map[string]any{"predicate": wording, "property": pid,
		"status": status}, reviewer, "review")
	return err
}

// insertCorrection writes the person's fact that replaces a wrong one. It keeps the end the wrong one had of its own,
// so that correcting a value that is over does not make it hold today.
func (k *Knowledge) insertCorrection(ctx context.Context, a store.Row, p Property, e FactEdit, value any) (string,
	error) {
	o, err := k.onto(ctx)
	if err != nil {
		return "", err
	}
	r := store.Row{"subject_id": a["subject_id"], "property_id": p.ID, "object_id": nil, "value": nil,
		"value_norm": nil, "assertion_status": cmp.Or(e.AssertionStatus, store.Str(a, "assertion_status")),
		"confidence": SureOf(ctx), "speaker": a["speaker"], "valid_from": a["valid_from"],
		"valid_to": nil, "ontology_version": o.Version(), "origin": access.Hand(ctx),
		"locked":   !access.ByAgent(ctx),
		"features": map[string]any{}, "run_id": nil}
	if p.Kind == "object" {
		r["object_id"] = cmp.Or(e.ObjectID, store.Str(a, "object_id"))
	} else {
		r["value"] = value
	}
	if p.Kind == "data" {
		_, r["value_norm"] = normalized(p, value)
	}
	if end := ownEnd(a); end != "" {
		r["valid_to"] = end
		r["features"] = stampEnd(nil, cmp.Or(strings.TrimPrefix(endSource(a), endNext), endStated), "")
	}
	if p.Cardinality == "one" && store.Str(r, "assertion_status") == "asserted" {
		vt, feats, err := k.place(ctx, r)
		if err != nil {
			return "", err
		}
		r["valid_to"], r["features"] = nullable(vt), feats
	}
	r["status"] = statusAt(store.Str(r, "valid_to"))
	return k.insert(ctx, Assertions, r)
}

// copyEvidence gives the corrected fact the evidence of the wrong one, each quote kept as a corrected example.
func (k *Knowledge) copyEvidence(ctx context.Context, a store.Row, nf, reviewer string) error {
	right, err := k.get(ctx, Assertions, nf)
	if err != nil {
		return err
	}
	said, err := k.exampleOf(ctx, right)
	if err != nil {
		return err
	}
	said["verdict"] = "corrected"
	evs, err := k.EvidenceFor(ctx, store.Str(a, "id"))
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if _, err := k.AddEvidence(ctx, "assertion", nf, spanOf(ev)); err != nil {
			return err
		}
		example := maps.Clone(said)
		example["quote"] = ev["quote"]
		if _, err := k.review.AddRule(ctx, "fact_example", example, reviewer, "review"); err != nil {
			return err
		}
	}
	return nil
}

// exampleOf is what a fact says, as an example for later extractions: the entities by name, a value as it was read, and
// the property by its id, whose label may still change.
func (k *Knowledge) exampleOf(ctx context.Context, a store.Row) (map[string]any, error) {
	out := map[string]any{"property": a["property_id"], "status": a["assertion_status"], "object": a["value"]}
	for field, col := range map[string]string{"subject": "subject_id", "object": "object_id"} {
		id := store.Str(a, col)
		if id == "" {
			continue
		}
		e, err := k.Entity(ctx, id)
		if err != nil {
			return nil, err
		}
		out[field] = e["name"]
	}
	return out, nil
}

// spanOf reads an evidence row back as a span.
func spanOf(ev store.Row) Span {
	return Span{DocID: store.Str(ev, "doc_id"), Revision: int(store.Int(ev, "revision")),
		Start: int(store.Int(ev, "start")), End: int(store.Int(ev, "end")), Quote: store.Str(ev, "quote"),
		Speaker: store.Str(ev, "speaker"), Context: store.Str(ev, "context"), Dated: store.Bool(ev, "dated"),
		From: store.Str(ev, "says_from"), To: store.Str(ev, "says_to")}
}

// takeOver settles what followed from a corrected fact, now that the correction stands in its place.
func (k *Knowledge) takeOver(ctx context.Context, a store.Row, nf, reviewer string) error {
	right, err := k.get(ctx, Assertions, nf)
	if err != nil {
		return err
	}
	if err := k.relink(ctx, a, right, reviewer); err != nil {
		return err
	}
	return k.settleEnds(ctx, a, right)
}

// relink settles what a corrected fact had ended by its wording: the correction ends it instead when it says the same
// of another value, else it holds again.
func (k *Knowledge) relink(ctx context.Context, a, right store.Row, reviewer string) error {
	id := store.Str(a, "id")
	if store.Str(right, "assertion_status") == "asserted" && store.Str(a, "assertion_status") == "asserted" &&
		store.Str(right, "property_id") == store.Str(a, "property_id") {
		_, err := k.update(ctx, FactLinks, expr.And(expr.Eq("a_id", id), expr.Eq("status", "applied")),
			store.Row{"a_id": right["id"]})
		return err
	}
	_, err := k.OnFactsRemoved(ctx, []string{id}, reviewer)
	return err
}

// reject takes a fact out of the live view on a person's word, with a block_fact rule and an example. The caller
// settles the ends that followed from it.
func (k *Knowledge) reject(ctx context.Context, a store.Row, reviewer, reason string) error {
	id := store.Str(a, "id")
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), store.Row{"status": "rejected",
		"locked": !access.ByAgent(ctx)}); err != nil {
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
	example, err := k.exampleOf(ctx, a)
	if err != nil {
		return err
	}
	example["quote"], example["verdict"], example["reason"] = evs[0]["quote"], "reject", reason
	_, err = k.review.AddRule(ctx, "fact_example", example, reviewer, "review")
	return err
}

// commit accepts a fact unchanged. A value of a single-valued property takes its place on the timeline: it ends the
// value that held when it starts, and ends itself where a later value starts.
func (k *Knowledge) commit(ctx context.Context, a store.Row, reviewer string) error {
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	p, ok := o.Property(store.Str(a, "property_id"))
	vals := store.Row{"locked": true, "confidence": 1.0, "status": statusAt(store.Str(a, "valid_to"))}
	if ok && p.Cardinality == "one" && store.Str(a, "assertion_status") == "asserted" {
		vt, feats, err := k.place(ctx, a)
		if err != nil {
			return err
		}
		vals["status"], vals["valid_to"], vals["features"] = statusAt(vt), nullable(vt), feats
	}
	id := store.Str(a, "id")
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), vals); err != nil {
		return err
	}
	if err := k.review.SetTag(ctx, "fact", id, "ACCEPTED", reviewer); err != nil {
		return err
	}
	return k.logABox(ctx, map[string]any{"op": "approve", "id": id}, "human", reviewer)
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
		return nil, fault.Missing(id)
	}
	if err := CheckClass(o, classID); err != nil {
		return nil, err
	}
	if err := Yields(ctx, e); err != nil {
		return nil, err
	}
	eid := store.Str(e, "id")
	vals := store.Row{"class_id": classID, "locked": !access.ByAgent(ctx)}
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
