// What the review domain asks of the graph (the knowledge halves of review.tag, review.decide_item,
// review.revalidate, resolution.decide_duplicate and the learner's re-scoring): accepting and rejecting facts,
// tagging entities, bringing facts in line with the schema, settling duplicate items and the reads the review
// queue and the learner need.

package knowledge

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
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
		return fault.Missing(id)
	}
	if err := onlyPerson(ctx); err != nil {
		return err
	}
	if store.Str(a, "status") == "merged" {
		return fault.Invalid("this fact was merged into %s", store.Str(a, "merged_into"))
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
		return fault.Missing(id)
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
		if _, err := k.OnFactsRemoved(ctx, []string{id}, reviewer); err != nil {
			return err
		}
		return k.settleEnds(ctx, a)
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
		return fault.Missing(id)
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
		return nil, fault.Invalid("not a duplicate item")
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

// Part narrows a look at the facts to those of some entities or some properties. An empty one means all of them.
type Part struct {
	Entities   []string
	Properties []string
}

// where finds the facts of the part that count or wait.
func (p Part) where() expr.Expr {
	live := expr.In("status", "committed", "pending")
	switch {
	case len(p.Entities) > 0:
		return expr.And(live, expr.Or(expr.In("subject_id", p.Entities...), expr.In("object_id", p.Entities...)))
	case len(p.Properties) > 0:
		return expr.And(live, expr.In("property_id", p.Properties...))
	}
	return live
}

// PartOf reads the facts of a part that count or wait.
func (k *Knowledge) PartOf(ctx context.Context, p Part) ([]store.Row, error) {
	return k.rows(ctx, Assertions, p.where())
}

// recheck compares facts with the schema as it is now. asked holds the facts and the questions of the open review
// items, and is read when it is first needed.
type recheck struct {
	k     *Knowledge
	o     Ontology
	cls   map[string]string
	asked map[string]bool
	out   map[string]int
}

// recheckOf reads the schema and the classes that the ends of the facts have.
func (k *Knowledge) recheckOf(ctx context.Context, facts []store.Row) (*recheck, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	ends := map[string]bool{}
	for _, a := range facts {
		ends[store.Str(a, "subject_id")] = true
		ends[store.Str(a, "object_id")] = true
	}
	where := expr.Eq("status", "active")
	if len(ends) <= fewEnds {
		where = expr.And(where, expr.In("id", basic.SortedKeys(ends)...))
	}
	ents, err := k.rows(ctx, Entities, where)
	if err != nil {
		return nil, err
	}
	r := &recheck{k: k, o: o, cls: map[string]string{}, out: map[string]int{"held": 0, "released": 0,
		"renormalised": 0}}
	for _, e := range ents {
		r.cls[store.Str(e, "id")] = store.Str(e, "class_id")
	}
	return r, nil
}

// fewEnds is up to how many entities are looked up one by one instead of reading all.
const fewEnds = 500

// Revalidate brings agent facts in line with the current schema after a correction. A fact that no longer fits is
// held with a violation item, a held fact that now fits becomes available again, and values are re-normalised
// when a datatype changed. Facts a person committed or edited are never touched.
func (k *Knowledge) Revalidate(ctx context.Context) (map[string]int, error) {
	return k.RevalidatePart(ctx, Part{})
}

// RevalidatePart does what Revalidate does for a part of the facts.
func (k *Knowledge) RevalidatePart(ctx context.Context, p Part) (map[string]int, error) {
	facts, err := k.PartOf(ctx, p)
	if err != nil {
		return nil, err
	}
	r, err := k.recheckOf(ctx, facts)
	if err != nil {
		return nil, err
	}
	for _, a := range facts {
		if err := r.one(ctx, a); err != nil {
			return nil, err
		}
	}
	return r.out, nil
}

// Misfits counts the facts of a part that do not fit the schema and still count, because a person stands behind them.
func (k *Knowledge) Misfits(ctx context.Context, p Part) (int, error) {
	facts, err := k.PartOf(ctx, p)
	if err != nil {
		return 0, err
	}
	r, err := k.recheckOf(ctx, facts)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, a := range facts {
		prop, ok := r.o.Property(store.Str(a, "property_id"))
		if _, held := recheckable(r.o, a); held || !ok || prop.Status == "deprecated" ||
			store.Str(a, "status") != "committed" {
			continue
		}
		if v, _ := schemaViolations(r.o, r.cls, prop, a); len(v) > 0 {
			n++
		}
	}
	return n, nil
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

// one checks one fact and holds, releases or re-normalises it.
func (r *recheck) one(ctx context.Context, a store.Row) error {
	p, ok := recheckable(r.o, a)
	if !ok {
		return nil
	}
	feats := store.MapCopy(a, "features")
	status := store.Str(a, "status")
	v, upd := schemaViolations(r.o, r.cls, p, a)
	if len(v) == 0 && renormalised(a, upd) {
		r.out["renormalised"]++
	} else {
		delete(upd, "value_norm")
	}
	v = append(v, doubtsOf(a)...)
	id := store.Str(a, "id")
	switch {
	case len(v) > 0 && status == "committed":
		feats["violations"] = anyList(v)
		upd["status"], upd["features"] = "pending", feats
		if err := r.hold(ctx, a, v); err != nil {
			return err
		}
		r.out["held"]++
	case len(v) == 0 && status == "pending":
		feats["violations"] = []any{}
		upd["status"], upd["features"] = "committed", feats
		if err := r.k.supersedeViolations(ctx, id); err != nil {
			return err
		}
		r.out["released"]++
	}
	if len(upd) == 0 {
		return nil
	}
	_, err := r.k.update(ctx, Assertions, expr.Eq("id", id), upd)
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
	dtype, vn := normalized(p, a["value"])
	if p.Range != "string" && !Compatible(p.Range, dtype) {
		v = append(v, fmt.Sprintf("datatype: expected %s, got %s", p.Range, dtype))
	}
	if p.Range == "enum" && len(p.EnumValues) > 0 && !slices.Contains(p.EnumValues, vn) {
		v = append(v, fmt.Sprintf("enum: '%s' not in %s", vn, loose.QuoteList(p.EnumValues)))
	}
	upd["value_norm"] = vn
	return v, upd
}

// hold opens a violation item for a held fact, unless one is open for it or one asks the same question about the
// property already.
func (r *recheck) hold(ctx context.Context, a store.Row, v []string) error {
	if r.asked == nil {
		items, err := r.k.review.Items(ctx, "")
		if err != nil {
			return err
		}
		r.asked = map[string]bool{}
		for _, it := range items {
			if it.Status == "open" {
				r.asked[it.TargetID] = true
				r.asked[question(loose.String(it.Payload["property"]), store.List(it.Payload, "violations"))] = true
			}
		}
	}
	id, pid := store.Str(a, "id"), store.Str(a, "property_id")
	same := question(pid, anyList(v))
	if r.asked[id] || r.asked[same] && OnlyKinds(anyList(v)) {
		return nil
	}
	r.asked[id], r.asked[same] = true, true
	_, err := r.k.review.AddItem(ctx, Item{Kind: "violation", TargetID: id, Status: "open", Priority: 0.7,
		Confidence: store.Float(a, "confidence"), Payload: map[string]any{"violations": anyList(v),
			"property": pid, "cause": "schema correction"}})
	return err
}

// doubtPrefix starts what speaks against a fact that is not about the schema, so no change of the schema settles it.
const doubtPrefix = "subject: "

// isDoubt tells whether an objection to a fact is such a doubt.
func isDoubt(v any) bool {
	return strings.HasPrefix(loose.String(v), doubtPrefix)
}

// InDoubt tells whether a fact waits because its source does not say enough, whether or not it fits the ontology.
func InDoubt(a store.Row) bool {
	return len(doubtsOf(a)) > 0
}

// doubtsOf are the doubts that a fact waits with.
func doubtsOf(a store.Row) []string {
	var out []string
	for _, v := range store.List(store.Map(a, "features"), "violations") {
		if isDoubt(v) {
			out = append(out, loose.String(v))
		}
	}
	return out
}

// question is what an item asks about a property, as one text.
func question(property string, violations []any) string {
	return fmt.Sprint(property, violations)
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
	log, err := k.st.Rows(ctx, Oplog, store.Query{})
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
