// Writing facts (the knowledge side of population.py). Extraction maps what it read to the ontology. Here a fact
// takes its place in the store: the same statement again adds support to the fact already there, a value of a
// single-valued property takes its place on the timeline (it ends the value that held when it starts and ends
// itself where the next known value starts, so sources can arrive in any order), a denial ends the statement it
// denies, and a fact that breaks the schema waits for review.

package knowledge

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// FactIn is one fact to write.
type FactIn struct {
	SubjectID       string
	PropertyID      string
	ObjectID        string
	Value           any
	AssertionStatus string
	ValidFrom       string
	ValidTo         string
	Confidence      float64
	Status          string
	Speaker         string
	Origin          string
	Author          string // who wrote it, for the log
	Locked          bool
	Features        map[string]any
	RunID           string
	Evidence        []Span
	Source          *Document // the document it was read from, when that has a period of its own
	Doubts          []string  // why it waits though it fits the ontology, see NeverNamed
}

// WriteStats counts what writing did.
type WriteStats map[string]int

// ResolveEntity finds the entity a name of a class refers to, or adds it: an existing id (followed through merges),
// else an active entity with the same normalised name and class, else the entity that one of that name was merged
// into, else a new one.
func (k *Knowledge) ResolveEntity(ctx context.Context, e NewEntity) (string, bool, error) {
	if e.ID != "" {
		got, err := k.Entity(ctx, e.ID)
		if err != nil || got != nil {
			return store.Str(got, "id"), false, err
		}
	}
	rows, err := k.rows(ctx, Entities, expr.And(expr.Eq("norm", textutil.NormName(e.Name)),
		expr.Eq("class_id", e.ClassID), expr.Eq("status", "active")))
	if err != nil {
		return "", false, err
	}
	if rows = named(rows, e.Name); len(rows) > 0 {
		return store.Str(rows[0], "id"), false, nil
	}
	into, err := k.mergedInto(ctx, e)
	if err != nil || into != "" {
		return into, false, err
	}
	id, err := k.AddEntity(ctx, e)
	return id, true, err
}

// named are the entities among those of one normalised name that are called exactly this. C, C++ and C# share the
// first.
func named(rows []store.Row, name string) []store.Row {
	return slices.DeleteFunc(rows, func(r store.Row) bool {
		return textutil.EntityKey(store.Str(r, "name")) != textutil.EntityKey(name)
	})
}

// mergedInto is the active entity that the merged entities of a name and class ended in, empty when there is none or
// when they ended in different ones.
func (k *Knowledge) mergedInto(ctx context.Context, e NewEntity) (string, error) {
	rows, err := k.rows(ctx, Entities, expr.And(expr.Eq("norm", textutil.NormName(e.Name)),
		expr.Eq("class_id", e.ClassID), expr.Eq("status", "merged")))
	if err != nil {
		return "", err
	}
	into := ""
	for _, r := range named(rows, e.Name) {
		got, err := k.Entity(ctx, store.Str(r, "id"))
		if err != nil {
			return "", err
		}
		id := store.Str(got, "id")
		if store.Str(got, "status") != "active" || id == into {
			continue
		}
		if into != "" {
			return "", nil
		}
		into = id
	}
	return into, nil
}

// WriteFact writes one fact and returns its id (the id of the fact it added support to, when it was there). The
// fact and the end of the value it replaces are committed together, so no reader sees the time between them.
func (k *Knowledge) WriteFact(ctx context.Context, f FactIn, stats WriteStats) (string, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return "", err
	}
	p, ok := o.Property(f.PropertyID)
	if !ok {
		return "", fault.Invalid("unknown property %s", f.PropertyID)
	}
	if f.AssertionStatus == "" {
		f.AssertionStatus = "asserted"
	}
	if f.Origin == "" {
		f.Origin = "agent"
	}
	w := &writer{k: k, o: o, p: p, f: f, stats: stats}
	if err := w.check(ctx); err != nil {
		return "", err
	}
	var id string
	w.follows = f.Source != nil && f.Source.Period.Set()
	holds := !w.follows || w.cut()
	err = k.st.InTx(ctx, func(ctx context.Context) error {
		if !holds {
			id, err = w.never(ctx)
			return err
		}
		same, err := w.same(ctx)
		if err != nil || same != nil {
			id = store.Str(same, "id")
			return err
		}
		id, err = w.insert(ctx)
		return err
	})
	return id, err
}

type writer struct {
	k          *Knowledge
	o          Ontology
	p          Property
	f          FactIn
	stats      WriteStats
	valueNorm  string
	violations []string
	okey       string
	endSource  string
	keptEnd    string
	follows    bool
}

// check normalises the value, follows entities that were merged and lists schema violations.
func (w *writer) check(ctx context.Context) error {
	w.violations = append(w.violations, w.f.Doubts...)
	if w.p.Kind == "data" {
		w.checkValue()
	}
	s, err := w.k.Entity(ctx, w.f.SubjectID)
	if err != nil {
		return err
	}
	if s == nil {
		return fault.Missing(w.f.SubjectID)
	}
	w.f.SubjectID = store.Str(s, "id")
	if cls := store.Str(s, "class_id"); !w.o.IsA(cls, w.p.Domain) {
		w.violations = append(w.violations, fmt.Sprintf("domain: %s is not a %s", w.label(cls), w.label(w.p.Domain)))
	}
	w.okey = w.valueNorm
	if w.p.Kind == "object" {
		ob, err := w.k.Entity(ctx, w.f.ObjectID)
		if err != nil {
			return err
		}
		if ob == nil {
			return fault.Missing(w.f.ObjectID)
		}
		w.f.ObjectID = store.Str(ob, "id")
		if cls := store.Str(ob, "class_id"); !w.o.IsA(cls, w.p.Range) {
			w.violations = append(w.violations, fmt.Sprintf("range: %s is not a %s", w.label(cls), w.label(w.p.Range)))
		}
		w.okey = w.f.ObjectID
	}
	return nil
}

// checkValue normalises a data value and lists its datatype and enum violations.
func (w *writer) checkValue() {
	w.f.ObjectID = ""
	rng := w.p.Range
	if rng == "string" {
		rng = ""
	}
	dtype, norm := Normalize(w.f.Value, rng)
	w.valueNorm = norm
	if w.p.Range == "string" && dtype != "string" {
		_, w.valueNorm = Normalize(w.f.Value, "")
	} else if !Compatible(w.p.Range, dtype) {
		w.violations = append(w.violations, fmt.Sprintf("datatype: expected %s, got %s", w.p.Range, dtype))
	}
	if w.p.Range == "enum" && len(w.p.EnumValues) > 0 && !slices.Contains(w.p.EnumValues, w.valueNorm) {
		w.violations = append(w.violations, fmt.Sprintf("enum: '%s' not in %s", w.valueNorm,
			loose.QuoteList(w.p.EnumValues)))
	}
}

// label is a class's label, its id when unknown.
func (w *writer) label(cls string) string {
	if c, ok := w.o.Class(cls); ok {
		return c.Label
	}
	return cls
}

// functional tells whether the fact is an asserted value of a single-valued property.
func (w *writer) functional() bool {
	return w.f.AssertionStatus == "asserted" && w.p.Cardinality == "one"
}

// timeline lists the asserted, live values of the subject's property, besides one fact.
func (w *writer) timeline(ctx context.Context, self string) ([]store.Row, error) {
	rows, err := w.k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", w.f.SubjectID),
		expr.Eq("property_id", w.p.ID), expr.In("status", "committed", "superseded")))
	if err != nil {
		return nil, err
	}
	var out []store.Row
	for _, a := range rows {
		if store.Str(a, "assertion_status") == "asserted" && store.Str(a, "id") != self {
			out = append(out, a)
		}
	}
	return out, nil
}

// reconcile places a value of a single-valued property on its timeline and returns its status, end and the reason
// it waits (conflict) when it does.
func (w *writer) reconcile(ctx context.Context, date, self, validTo string) (string, string, string, error) {
	tl, err := w.timeline(ctx, self)
	if err != nil {
		return "", "", "", err
	}
	status, reason := "committed", ""
	for _, a := range tl {
		conflict, err := w.against(ctx, a, date, self, &validTo)
		if err != nil {
			return "", "", "", err
		}
		if conflict {
			status, reason = "pending", "conflict"
			w.stats["conflicts"]++
		}
	}
	if status == "committed" && validTo != "" && validTo <= bitemporal.Today() {
		status = "superseded"
	}
	return status, validTo, reason, nil
}

// against places the new value against one value on the timeline: the new one ends before a later one, ends an
// earlier one that is still open (unless a person locked it), or conflicts with it.
func (w *writer) against(ctx context.Context, a store.Row, date, self string, validTo *string) (bool, error) {
	af, at := store.Str(a, "valid_from"), store.Str(a, "valid_to")
	switch {
	case date == "":
		return *validTo == "" || af == "" || af < *validTo, nil
	case af == "":
		return at == "" || at > date, nil
	case af > date:
		if *validTo == "" || af < *validTo {
			*validTo = af
		}
	case af == date:
		return true, nil
	case at == "" || at > date:
		if store.Bool(a, "locked") {
			return true, nil
		}
		if _, err := w.k.closeAt(ctx, store.Str(a, "id"), date, "a later statement replaced it", self,
			endNext); err != nil {
			return false, err
		}
		w.stats["superseded"]++
	}
	return false, nil
}

// same finds the fact this one restates and adds support to it, nil when there is none.
func (w *writer) same(ctx context.Context) (store.Row, error) {
	rows, err := w.k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", w.f.SubjectID),
		expr.Eq("property_id", w.p.ID), expr.Or(expr.Eq("object_id", w.okey), expr.Eq("value_norm", w.okey))))
	if err != nil {
		return nil, err
	}
	var same []store.Row
	for _, a := range rows {
		ok, err := w.restates(ctx, a, rows)
		if err != nil {
			return nil, err
		}
		if ok {
			same = append(same, a)
		}
	}
	if len(same) == 0 {
		return nil, nil
	}
	sort.SliceStable(same, func(i, j int) bool {
		ri, rj := store.Str(same[i], "status") == "rejected", store.Str(same[j], "status") == "rejected"
		if ri != rj {
			return !ri
		}
		ei, ej := store.Str(same[i], "valid_to") != "", store.Str(same[j], "valid_to") != ""
		if ei != ej {
			return !ei
		}
		return store.Str(same[i], "created_at") < store.Str(same[j], "created_at")
	})
	a := same[0]
	if store.Str(a, "status") == "rejected" {
		w.stats["rule_blocked"]++
		return a, nil
	}
	w.stats["support_added"]++
	return a, w.support(ctx, a)
}

// saysOf is what a fact is about as the writer compares it: its object, else its normalised value.
func saysOf(a store.Row) string {
	return cmp.Or(store.Str(a, "object_id"), store.Str(a, "value_norm"))
}

// restates tells whether an existing fact says the same as the one being written, in the same period. rows are the
// facts of the subject and property.
func (w *writer) restates(ctx context.Context, a store.Row, rows []store.Row) (bool, error) {
	st := store.Str(a, "status")
	if saysOf(a) != w.okey || store.Str(a, "assertion_status") != w.f.AssertionStatus || st == "retracted" ||
		st == "merged" {
		return false, nil
	}
	if st != "rejected" && (w.apart(a) || w.reversedSince(a, rows)) {
		return false, nil
	}
	vf, at := w.f.ValidFrom, store.Str(a, "valid_to")
	if !w.endedBefore(st, at) {
		return true, nil
	}
	tl, err := w.timeline(ctx, store.Str(a, "id"))
	if err != nil {
		return false, err
	}
	for _, o := range tl {
		if of := store.Str(o, "valid_from"); of != "" && at <= of && of <= vf {
			return false, nil
		}
	}
	return true, nil
}

// reversedSince tells whether the opposite was said between an existing statement and the new one, so that the new one
// starts another period: asserted again after a denial ended it, or denied again after it was asserted.
func (w *writer) reversedSince(a store.Row, rows []store.Row) bool {
	vf, at := w.f.ValidFrom, store.Str(a, "valid_to")
	opposite := map[string]string{"asserted": "negated", "negated": "asserted"}[w.f.AssertionStatus]
	ended := at != "" && at <= vf
	if vf == "" || opposite == "" || (opposite == "negated" && !ended) {
		return false
	}
	if opposite == "asserted" && ended {
		return true
	}
	return w.firstBetween(rows, opposite, store.Str(a, "valid_from")) != ""
}

// firstBetween is the earliest day after from and before the new statement on which a believed statement of the same
// value with the given assertion status starts, empty when there is none.
func (w *writer) firstBetween(rows []store.Row, status, from string) string {
	first := ""
	for _, o := range rows {
		st, of := store.Str(o, "status"), store.Str(o, "valid_from")
		if (st == "committed" || st == "superseded") && store.Str(o, "assertion_status") == status &&
			saysOf(o) == w.okey && of > from && of < w.f.ValidFrom && (first == "" || of < first) {
			first = of
		}
	}
	return first
}

// endedBefore tells whether an existing value of a single-valued property ended before the new statement's start.
func (w *writer) endedBefore(status, validTo string) bool {
	vf := w.f.ValidFrom
	return w.functional() && vf != "" && validTo != "" && validTo <= vf && status == "superseded"
}

// support adds the new evidence and what it tells about time to a fact already there.
func (w *writer) support(ctx context.Context, a store.Row) error {
	id := store.Str(a, "id")
	have, err := w.k.EvidenceFor(ctx, id)
	if err != nil {
		return err
	}
	fresh := slices.DeleteFunc(slices.Clone(w.f.Evidence), func(sp Span) bool { return hasSpan(have, sp) })
	feats := store.MapCopy(a, "features")
	for _, sp := range fresh {
		if _, err := w.k.AddEvidence(ctx, "assertion", id, sp); err != nil {
			return err
		}
		feats["support"] = supportOf(store.Row{"features": feats}) + 1
	}
	w.settleDoubts(a, feats)
	upd := store.Row{"features": feats, "confidence": max(store.Float(a, "confidence"), w.f.Confidence)}
	if !w.follows && !follows(a) {
		if err := w.moreTime(ctx, a, upd); err != nil {
			return err
		}
	}
	if store.Str(a, "status") == "pending" && !store.Bool(a, "locked") && w.f.Status != "pending" &&
		len(store.List(feats, "violations")) == 0 && len(w.violations) == 0 {
		if err := w.commitPending(ctx, a, upd); err != nil {
			return err
		}
	}
	if _, err = w.k.update(ctx, Assertions, expr.Eq("id", id), upd); err != nil {
		return err
	}
	return w.refit(ctx, a)
}

// settleDoubts takes the doubts off a waiting fact that a source without any states too.
func (w *writer) settleDoubts(a store.Row, feats map[string]any) {
	if len(w.f.Doubts) == 0 && InDoubt(a) {
		feats["violations"] = slices.DeleteFunc(slices.Clone(store.List(feats, "violations")), isDoubt)
	}
}

// hasSpan tells whether a fact already has evidence at the same place.
func hasSpan(have []store.Row, sp Span) bool {
	for _, e := range have {
		if store.Str(e, "doc_id") == sp.DocID && store.Int(e, "start") == int64(sp.Start) {
			return true
		}
	}
	return false
}

// moreTime widens what is known about a fact's period from a new statement of it.
func (w *writer) moreTime(ctx context.Context, a store.Row, upd store.Row) error {
	vf, at, locked := store.Str(a, "valid_from"), store.Str(a, "valid_to"), store.Bool(a, "locked")
	nf, nt := w.f.ValidFrom, w.f.ValidTo
	if nf != "" && !locked && ((vf == "" && at != "" && nf < at) || (vf != "" && nf < vf)) {
		earlier := vf != ""
		upd["valid_from"], vf = nf, nf
		st := store.Str(a, "status")
		if earlier && w.functional() && (st == "committed" || st == "superseded") {
			if err := w.endEarlier(ctx, a, vf); err != nil {
				return err
			}
		}
	}
	w.statedEnd(a, upd, vf, nt)
	return nil
}

// statedEnd takes an end the wording states when it is earlier than the one known and after the start.
func (w *writer) statedEnd(a, upd store.Row, vf, nt string) {
	at := store.Str(a, "valid_to")
	rule := store.Str(store.Map(w.f.Features, "temporal"), "rule")
	if nt == "" || store.Bool(a, "locked") || (at != "" && nt >= at) || (vf != "" && nt <= vf) || rule == "" {
		return
	}
	upd["valid_to"] = nt
	upd["features"] = stampEnd(store.Map(upd, "features"), endStated, "")
	if store.Str(a, "status") == "committed" && nt <= bitemporal.Today() {
		upd["status"] = "superseded"
	}
}

// endEarlier ends the values that held when a fact turned out to start earlier than known.
func (w *writer) endEarlier(ctx context.Context, a store.Row, vf string) error {
	tl, err := w.timeline(ctx, store.Str(a, "id"))
	if err != nil {
		return err
	}
	for _, o := range tl {
		of, ot := store.Str(o, "valid_from"), store.Str(o, "valid_to")
		if of != "" && of < vf && (ot == "" || ot > vf) && !store.Bool(o, "locked") {
			if _, err := w.k.closeAt(ctx, store.Str(o, "id"), vf, "the next value started earlier than known",
				store.Str(a, "id"), endNext); err != nil {
				return err
			}
		}
	}
	return nil
}

// commitPending makes a waiting fact live once a new statement backs it.
func (w *writer) commitPending(ctx context.Context, a, upd store.Row) error {
	vf := store.Str(a, "valid_from")
	if v, ok := upd["valid_from"].(string); ok {
		vf = v
	}
	vt := store.Str(a, "valid_to")
	if v, ok := upd["valid_to"].(string); ok {
		vt = v
	}
	status, was := "committed", vt
	if w.functional() {
		var err error
		if status, vt, _, err = w.reconcile(ctx, vf, store.Str(a, "id"), vt); err != nil {
			return err
		}
	}
	if vt != was && status != "pending" {
		now := store.Row{"features": upd["features"], "valid_to": loose.NilIfBlank(was)}
		upd["features"] = stampEnd(store.Map(upd, "features"), endNext, keptEnd(now))
	}
	if status == "pending" {
		return nil
	}
	upd["status"], upd["valid_to"] = status, loose.NilIfBlank(vt)
	w.stats["committed"]++
	return w.k.review.SupersedeOpen(ctx, store.Str(a, "id"))
}

// insert writes a new fact with its evidence.
func (w *writer) insert(ctx context.Context) (string, error) {
	status, reason := "committed", ""
	if len(w.violations) > 0 || w.f.Status == "pending" {
		status = "pending"
	}
	vt := w.f.ValidTo
	var err error
	switch {
	case status == "committed" && w.functional():
		if status, vt, reason, err = w.reconcile(ctx, w.f.ValidFrom, "", vt); err != nil {
			return "", err
		}
	case status == "committed" && vt != "" && vt <= bitemporal.Today():
		status = "superseded"
	}
	if status == "committed" {
		if status, vt, err = w.denials(ctx, vt); err != nil {
			return "", err
		}
	}
	w.sourceOfEnd(vt)
	id, err := w.store(ctx, status, vt)
	if err != nil {
		return "", err
	}
	return id, w.queue(ctx, id, status, reason)
}

// sourceOfEnd notes where the new fact's end came from, unless a denial gave it.
func (w *writer) sourceOfEnd(vt string) {
	switch {
	case w.endSource != "" || vt == "":
	case vt == w.f.ValidTo:
		w.endSource = endStated
	default:
		w.endSource, w.keptEnd = endNext, w.f.ValidTo
	}
}

// denials settles a committed statement against denials: a value denied later ends then, and a denial ends the
// matching statements.
func (w *writer) denials(ctx context.Context, vt string) (string, string, error) {
	status := "committed"
	if w.f.AssertionStatus == "asserted" && !w.functional() && w.f.ValidFrom != "" && (vt == "" || w.follows) {
		denied, err := w.deniedLater(ctx)
		if err != nil {
			return "", "", err
		}
		if denied != "" && (vt == "" || denied < vt) {
			w.endSource, w.keptEnd, vt = endDenied, vt, denied
			status = statusAt(vt)
		}
	}
	if w.f.AssertionStatus == "negated" && w.f.ValidFrom != "" {
		if err := w.endDenied(ctx); err != nil {
			return "", "", err
		}
	}
	return status, vt, nil
}

// counts tells whether an existing statement takes part in a denial: one that is current, or one that is over because
// the period of its document is.
func (w *writer) counts(a store.Row) bool {
	return store.Str(a, "status") == "committed" || w.follows || follows(a)
}

// deniedLater is the day a denial read before this statement ends it, empty when there is none.
func (w *writer) deniedLater(ctx context.Context) (string, error) {
	rows, err := w.k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", w.f.SubjectID),
		expr.Eq("property_id", w.p.ID), expr.In("status", "committed", "superseded")))
	if err != nil {
		return "", err
	}
	out := ""
	for _, a := range rows {
		if w.counts(a) && factValue(a) == w.okey && store.Str(a, "assertion_status") == "negated" &&
			store.Str(a, "valid_from") > w.f.ValidFrom && (out == "" || store.Str(a, "valid_from") < out) {
			out = store.Str(a, "valid_from")
		}
	}
	return out, nil
}

// endDenied ends the matching statements on the day a denial starts, and an older denial on the day the value was
// asserted again after it (never one a person locked).
func (w *writer) endDenied(ctx context.Context) error {
	rows, err := w.k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", w.f.SubjectID),
		expr.Eq("property_id", w.p.ID), expr.In("status", "committed", "superseded")))
	if err != nil {
		return err
	}
	vf := w.f.ValidFrom
	for _, a := range rows {
		at := store.Str(a, "valid_to")
		if w.counts(a) && factValue(a) == w.okey && store.Str(a, "assertion_status") == "asserted" &&
			!store.Bool(a, "locked") && store.Str(a, "valid_from") < vf && (at == "" || at > vf) {
			if _, err := w.k.closeAt(ctx, store.Str(a, "id"), vf, "later denied", "", endDenied); err != nil {
				return err
			}
			w.stats["superseded"]++
		}
	}
	return w.endOldDenials(ctx)
}

// endOldDenials ends each earlier, still open denial of the value where the value was asserted again.
func (w *writer) endOldDenials(ctx context.Context) error {
	rows, err := w.k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", w.f.SubjectID),
		expr.Eq("property_id", w.p.ID), expr.In("status", "committed", "superseded")))
	if err != nil {
		return err
	}
	for _, d := range rows {
		if saysOf(d) != w.okey || store.Str(d, "assertion_status") != "negated" || store.Bool(d, "locked") ||
			(store.Str(d, "valid_to") != "" && !follows(d)) {
			continue
		}
		again := w.firstBetween(rows, "asserted", store.Str(d, "valid_from"))
		if at := store.Str(d, "valid_to"); again == "" || (at != "" && at <= again) {
			continue
		}
		if _, err := w.k.closeAt(ctx, store.Str(d, "id"), again, "asserted again after a denial", "",
			endDenied); err != nil {
			return err
		}
	}
	return nil
}

// store inserts the fact row, its evidence and its log entry.
func (w *writer) store(ctx context.Context, status, vt string) (string, error) {
	feats := stampEnd(w.f.Features, w.endSource, w.keptEnd)
	if _, ok := feats["support"]; !ok {
		feats["support"] = 1
	}
	if len(w.violations) > 0 {
		feats["violations"] = basic.Anys(w.violations)
	}
	var value any
	if w.p.Kind == "data" {
		value = w.f.Value
	}
	r := store.Row{"subject_id": w.f.SubjectID, "property_id": w.p.ID, "object_id": loose.NilIfBlank(w.f.ObjectID),
		"value": value, "value_norm": loose.NilIfBlank(w.valueNorm), "assertion_status": w.f.AssertionStatus,
		"confidence": w.f.Confidence, "status": status, "speaker": loose.NilIfBlank(w.f.Speaker),
		"valid_from": loose.NilIfBlank(w.f.ValidFrom), "valid_to": loose.NilIfBlank(vt),
		"ontology_version": w.o.Version(),
		"origin":           w.f.Origin, "locked": w.f.Locked, "features": feats, "run_id": loose.NilIfBlank(w.f.RunID)}
	id, err := w.k.insert(ctx, Assertions, r)
	if err != nil {
		return "", err
	}
	for _, sp := range w.f.Evidence {
		if _, err := w.k.AddEvidence(ctx, "assertion", id, sp); err != nil {
			return "", err
		}
	}
	op := map[string]any{"op": "assert", "id": id, "s": w.f.SubjectID, "p": w.p.ID, "o": loose.NilIfBlank(w.okey),
		"status": status}
	return id, w.k.logABox(ctx, op, w.f.Origin, cmp.Or(w.f.Author, "population"))
}

// queue opens a review item for a fact that waits.
func (w *writer) queue(ctx context.Context, id, status, reason string) error {
	if status != "pending" {
		w.stats["committed"]++
		return nil
	}
	kind := "assertion"
	switch {
	case len(w.violations) > 0:
		kind = "violation"
	case reason != "":
		kind = reason
	}
	quote, doc := "", ""
	if len(w.f.Evidence) > 0 {
		quote, doc = w.f.Evidence[0].Quote, w.f.Evidence[0].DocID
	}
	w.stats["queued"]++
	if len(w.violations) > 0 {
		w.stats["violations_queued"]++
	}
	if shown, err := w.shown(ctx); err != nil || shown {
		return err
	}
	conf := w.f.Confidence
	_, err := w.k.review.AddItem(ctx, Item{Kind: kind, TargetID: id, Status: "open", Confidence: conf,
		Priority: basic.Round(1-math.Abs(conf-0.5), 3), Payload: map[string]any{"violations": basic.Anys(w.violations),
			"property": w.p.ID, "quote": quote, "doc_id": doc}})
	return err
}

// shown tells whether an open item already asks what this fact would ask: whether its property may join things of
// these kinds. That is one question about the ontology, however many facts raise it. What a person wrote always gets
// an item of its own.
func (w *writer) shown(ctx context.Context) (bool, error) {
	if w.f.Origin != "agent" || !OnlyKinds(basic.Anys(w.violations)) {
		return false, nil
	}
	items, err := w.k.review.Items(ctx, "violation")
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(items, func(it Item) bool {
		return it.Status == "open" && loose.String(it.Payload["property"]) == w.p.ID &&
			slices.Equal(store.List(it.Payload, "violations"), basic.Anys(w.violations))
	}), nil
}

// OnlyKinds tells whether all that speaks against a fact is that its ends are of other kinds than its property was made
// for. That is a doubt about the ontology and not about what was said.
func OnlyKinds(violations []any) bool {
	return len(violations) > 0 && !slices.ContainsFunc(violations, func(v any) bool {
		return !strings.HasPrefix(loose.String(v), "domain: ") && !strings.HasPrefix(loose.String(v), "range: ")
	})
}

// AfterPopulation runs the passes in order (resolution, contradiction, summaries), each in its mode, and returns
// what each did. only limits it to some of them.
func (k *Knowledge) AfterPopulation(ctx context.Context, models *commonv1.Models, only ...string) (
	map[string]map[string]int, error) {
	todo := map[string]bool{"resolution": true, "contradiction": true, "summaries": true}
	if len(only) > 0 {
		todo = map[string]bool{}
		for _, o := range only {
			todo[o] = true
		}
	}
	out := map[string]map[string]int{}
	var err error
	if todo["resolution"] && k.modesFor(ctx).Resolution != "off" {
		if out["resolution"], err = k.Resolve(ctx); err != nil {
			return nil, err
		}
	}
	if todo["contradiction"] && k.modesFor(ctx).Contradiction != "off" {
		if out["contradiction"], err = k.Contradictions(ctx, models); err != nil {
			return nil, err
		}
	}
	if todo["summaries"] && k.modesFor(ctx).Summaries != "off" {
		if out["summaries"], err = k.NewSummaries(ctx, models).Refresh(ctx, nil, false); err != nil {
			return nil, err
		}
	}
	return out, nil
}
