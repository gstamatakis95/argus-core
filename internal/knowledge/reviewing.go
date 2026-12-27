// What the review domain asks of the graph (the knowledge halves of review.tag, review.decide_item,
// review.revalidate, resolution.decide_duplicate and the learner's re-scoring): accepting and rejecting facts,
// tagging entities, bringing facts in line with the schema, settling duplicate items and the reads the review
// queue and the learner need.

package knowledge

import (
	"context"
	"fmt"
	"slices"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// kindSuperseder is the optional part of the review port that supersedes only the open items of one kind.
type kindSuperseder interface {
	SupersedeOpenKind(ctx context.Context, targetID, kind string) error
}

// AcceptFact commits a fact unchanged on a person's word: locked, confidence one, tagged ACCEPTED.
func (k *Knowledge) AcceptFact(ctx context.Context, id, reviewer, reason string) error {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	if a == nil {
		return notFound(id)
	}
	if err := onlyPerson(ctx); err != nil {
		return err
	}
	if store.Str(a, "status") == "merged" {
		return invalid("this fact was merged into %s", store.Str(a, "merged_into"))
	}
	ctx = k.acting(ctx, "human", reviewer, reason, true)
	return k.st.InTx(ctx, func(ctx context.Context) error { return k.commit(ctx, a, reviewer) })
}

// RejectFact rejects a fact on a person's word: kept for audit, out of the live view, blocked from coming back.
func (k *Knowledge) RejectFact(ctx context.Context, id, reviewer, why, reason string) error {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	if a == nil {
		return notFound(id)
	}
	if err := Yields(ctx, a); err != nil {
		return err
	}
	if why == "" {
		why = "other"
	}
	ctx = k.acting(ctx, "human", reviewer, reason, true)
	return k.st.InTx(ctx, func(ctx context.Context) error {
		if err := k.reject(ctx, a, reviewer, why); err != nil {
			return err
		}
		_, err := k.OnFactsRemoved(ctx, []string{id}, reviewer)
		return err
	})
}

// ReviewEntity sets an entity's review tag. ACCEPTED locks it. REJECTED sets it aside and locked, forbids its
// names and revalidates the facts.
func (k *Knowledge) ReviewEntity(ctx context.Context, id, tag, reviewer, reason string) error {
	e, err := k.Entity(ctx, id)
	if err != nil {
		return err
	}
	if e == nil {
		return notFound(id)
	}
	if err := Yields(ctx, e); err != nil {
		return err
	}
	if tag != "REJECTED" {
		if err := onlyPerson(ctx); err != nil {
			return err
		}
	}
	eid := store.Str(e, "id")
	ctx = k.acting(ctx, "human", reviewer, reason, false)
	if err := k.review.SetTag(ctx, "entity", eid, tag, reviewer); err != nil {
		return err
	}
	switch tag {
	case "ACCEPTED":
		_, err = k.update(ctx, Entities, expr.Eq("id", eid), store.Row{"locked": true})
		return err
	case "REJECTED":
		if _, err := k.update(ctx, Entities, expr.Eq("id", eid), store.Row{"status": "rejected",
			"locked": !access.ByAgent(ctx)}); err != nil {
			return err
		}
		for _, n := range namesOf(e) {
			if _, err := k.review.AddRule(ctx, "forbid_entity", map[string]any{"name": n}, reviewer,
				"review"); err != nil {
				return err
			}
		}
		_, err = k.Revalidate(ctx)
	}
	return err
}

// DecideDuplicate answers a duplicate item: accept merges the pair (the weaker into the stronger), reject keeps
// them apart for good.
func (k *Knowledge) DecideDuplicate(ctx context.Context, it Item, accept bool, reviewer string) (map[string]any,
	error) {
	pair := store.Strings(it.Payload, "pair")
	if len(pair) != 2 {
		return nil, invalid("not a duplicate item")
	}
	if err := onlyPerson(ctx); err != nil {
		return nil, err
	}
	a, err := k.Entity(ctx, pair[0])
	if err != nil {
		return nil, err
	}
	b, err := k.Entity(ctx, pair[1])
	if err != nil {
		return nil, err
	}
	if a == nil || b == nil || store.Str(a, "id") == store.Str(b, "id") {
		return map[string]any{"note": "already merged"}, nil
	}
	if !accept {
		for _, p := range [][2]store.Row{{a, b}, {b, a}} {
			if _, err := k.review.AddRule(ctx, "cannot_link", map[string]any{
				"a": textutil.EntityKey(store.Str(p[0], "name")), "b": store.Str(p[1], "id")},
				reviewer, "review"); err != nil {
				return nil, err
			}
		}
		return map[string]any{"kept_apart": []any{store.Str(a, "id"), store.Str(b, "id")}}, nil
	}
	return k.mergePair(ctx, a, b, reviewer)
}

// mergePair merges the two entities of an accepted duplicate item and keeps the merged names linked.
func (k *Knowledge) mergePair(ctx context.Context, a, b store.Row, reviewer string) (map[string]any, error) {
	m, err := k.Matcher(ctx)
	if err != nil {
		return nil, err
	}
	src, dst, err := m.Direction(ctx, a, b)
	if err != nil {
		return nil, err
	}
	sid, did := store.Str(src, "id"), store.Str(dst, "id")
	mid, err := k.merge(ctx, sid, did, access.Hand(ctx), reviewer, nil)
	if err != nil {
		return nil, err
	}
	if err := k.review.SetTag(ctx, "entity", did, "REVIEWED", reviewer); err != nil {
		return nil, err
	}
	for _, n := range namesOf(src) {
		if _, err := k.review.AddRule(ctx, "must_link", map[string]any{"name": n, "entity_id": did}, reviewer,
			"review"); err != nil {
			return nil, err
		}
	}
	return map[string]any{"merged": sid, "into": did, "merge_id": mid}, nil
}

// Revalidate brings agent facts in line with the current schema after a correction. A fact that no longer fits is
// held with a violation item, a held fact that now fits becomes available again, and values are re-normalised
// when a datatype changed. Facts a person committed or edited are never touched.
func (k *Knowledge) Revalidate(ctx context.Context) (map[string]int, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	ents, err := k.rows(ctx, Entities, expr.Eq("status", "active"))
	if err != nil {
		return nil, err
	}
	cls := map[string]string{}
	for _, e := range ents {
		cls[store.Str(e, "id")] = store.Str(e, "class_id")
	}
	facts, err := k.rows(ctx, Assertions, expr.In("status", "committed", "pending"))
	if err != nil {
		return nil, err
	}
	out := map[string]int{"held": 0, "released": 0, "renormalised": 0}
	for _, a := range facts {
		if err := k.revalidateOne(ctx, o, cls, a, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// recheckable gives the property of an agent fact a schema change may hold or release: not locked, of a live
// property, and not held for another reason.
func recheckable(o Ontology, a store.Row) (Property, bool) {
	if store.Bool(a, "locked") || store.Str(a, "origin") != "agent" {
		return Property{}, false
	}
	p, ok := o.Property(store.Str(a, "property_id"))
	if !ok || p.Status == "deprecated" {
		return Property{}, false
	}
	held := len(store.List(store.Map(a, "features"), "violations")) > 0
	return p, store.Str(a, "status") != "pending" || held
}

// renormalised tells whether a re-check gives a data fact a new normalised value.
func renormalised(a, upd store.Row) bool {
	vn, ok := upd["value_norm"]
	return ok && vn != a["value_norm"]
}

// revalidateOne checks one fact and holds, releases or re-normalises it.
func (k *Knowledge) revalidateOne(ctx context.Context, o Ontology, cls map[string]string, a store.Row,
	out map[string]int) error {
	p, ok := recheckable(o, a)
	if !ok {
		return nil
	}
	feats := store.MapCopy(a, "features")
	status := store.Str(a, "status")
	v, upd := schemaViolations(o, cls, p, a)
	if len(v) == 0 && renormalised(a, upd) {
		out["renormalised"]++
	} else {
		delete(upd, "value_norm")
	}
	id := store.Str(a, "id")
	switch {
	case len(v) > 0 && status == "committed":
		feats["violations"] = anyList(v)
		upd["status"], upd["features"] = "pending", feats
		if err := k.holdItem(ctx, a, v); err != nil {
			return err
		}
		out["held"]++
	case len(v) == 0 && status == "pending":
		feats["violations"] = []any{}
		upd["status"], upd["features"] = "committed", feats
		if err := k.supersedeViolations(ctx, id); err != nil {
			return err
		}
		out["released"]++
	}
	if len(upd) == 0 {
		return nil
	}
	_, err := k.update(ctx, Assertions, expr.Eq("id", id), upd)
	return err
}

// schemaViolations lists what a fact breaks in the schema, and the re-normalised value of a data fact.
func schemaViolations(o Ontology, cls map[string]string, p Property, a store.Row) ([]string, store.Row) {
	var v []string
	upd := store.Row{}
	label := func(id string) string {
		if c, ok := o.Class(id); ok {
			return c.Label
		}
		return id
	}
	if s, ok := cls[store.Str(a, "subject_id")]; !ok || !o.IsA(s, p.Domain) {
		v = append(v, "domain: subject is not a "+label(p.Domain))
	}
	if p.Kind == "object" {
		if c, ok := cls[store.Str(a, "object_id")]; !ok || !o.IsA(c, p.Range) {
			v = append(v, "range: object is not a "+label(p.Range))
		}
		return v, upd
	}
	dt := p.Range
	if dt == "string" {
		dt = ""
	}
	dtype, vn := Normalize(a["value"], dt)
	if p.Range == "string" && dtype != "string" {
		_, vn = Normalize(a["value"], "")
	} else if !Compatible(p.Range, dtype) {
		v = append(v, fmt.Sprintf("datatype: expected %s, got %s", p.Range, dtype))
	}
	if p.Range == "enum" && len(p.EnumValues) > 0 && !slices.Contains(p.EnumValues, vn) {
		v = append(v, fmt.Sprintf("enum: '%s' not in %s", vn, loose.QuoteList(p.EnumValues)))
	}
	upd["value_norm"] = vn
	return v, upd
}

// holdItem opens a violation item for a held fact unless one is open already.
func (k *Knowledge) holdItem(ctx context.Context, a store.Row, v []string) error {
	items, err := k.review.Items(ctx, "")
	if err != nil {
		return err
	}
	id := store.Str(a, "id")
	for _, it := range items {
		if it.TargetID == id && it.Status == "open" {
			return nil
		}
	}
	_, err = k.review.AddItem(ctx, Item{Kind: "violation", TargetID: id, Status: "open", Priority: 0.7,
		Confidence: store.Float(a, "confidence"), Payload: map[string]any{"violations": anyList(v),
			"cause": "schema correction"}})
	return err
}

// supersedeViolations closes the open violation items of a released fact.
func (k *Knowledge) supersedeViolations(ctx context.Context, id string) error {
	if ks, ok := k.review.(kindSuperseder); ok {
		return ks.SupersedeOpenKind(ctx, id, "violation")
	}
	return k.review.SupersedeOpen(ctx, id)
}

// Rescore writes new confidences on facts as an agent (the learner): one version per fact, under its name. A fact that
// is locked, that a person has decided or that is no longer believed keeps its confidence, also when that happened
// after the learner read it. It returns how many facts changed.
func (k *Knowledge) Rescore(ctx context.Context, conf map[string]float64, ids []string, author, reason string) (int,
	error) {
	tags, err := k.review.Tags(ctx)
	if err != nil {
		return 0, err
	}
	ctx = k.acting(ctx, "agent", author, reason, false)
	n := 0
	for _, id := range ids {
		if t := tags[id]; t != "" && t != "UNREVIEWED" {
			continue
		}
		got, err := k.update(ctx, Assertions, expr.And(expr.Eq("id", id), expr.Eq("locked", false),
			expr.In("status", dedupeLive...)), store.Row{"confidence": conf[id]})
		if err != nil {
			return n, err
		}
		n += got
	}
	return n, nil
}

// AllFacts reads every fact, in the order they were made.
func (k *Knowledge) AllFacts(ctx context.Context) ([]store.Row, error) {
	return k.rows(ctx, Assertions, nil)
}

// AllEntities reads every entity, in the order they were made.
func (k *Knowledge) AllEntities(ctx context.Context) ([]store.Row, error) {
	return k.rows(ctx, Entities, nil)
}

// EvidenceCounts counts the evidence rows of every target.
func (k *Knowledge) EvidenceCounts(ctx context.Context) (map[string]int, error) {
	gs, err := k.st.GroupBy(ctx, Evidence, nil, "target_id")
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, g := range gs {
		if len(g.Keys) > 0 {
			if s, ok := g.Keys[0].(string); ok {
				out[s] = int(g.N)
			}
		}
	}
	return out, nil
}

// Corrected returns the ids of the facts a person corrected with an edit (an assert op that corrects one).
func (k *Knowledge) Corrected(ctx context.Context) (map[string]bool, error) {
	log, err := k.st.Rows(ctx, Oplog, store.Query{Where: expr.Eq("layer", "abox")})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range log {
		op := store.Map(r, "op")
		if store.Str(op, "op") == "assert" && store.Str(op, "corrects") != "" {
			out[store.Str(op, "corrects")] = true
		}
	}
	return out, nil
}

// Stamp changes whenever the graph does: the number of facts and entities and the last op logged.
func (k *Knowledge) Stamp(ctx context.Context) (string, error) {
	na, err := k.st.Count(ctx, Assertions, nil)
	if err != nil {
		return "", err
	}
	ne, err := k.st.Count(ctx, Entities, nil)
	if err != nil {
		return "", err
	}
	agg, err := k.st.Aggregate(ctx, Oplog, nil, store.Agg{Fn: "max", Col: "seq"})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%d.%v", na, ne, agg[0]), nil
}

// SeqRatio is how alike two texts are spelled.
func SeqRatio(a, b string) float64 {
	return textutil.Similarity(a, b)
}
