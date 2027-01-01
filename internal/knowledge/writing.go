// Writing facts. Extraction maps what it read to the ontology. Here a fact
// takes its place in the store: the same statement again adds support to the fact already there, a value of a
// single-valued property takes its place on the timeline (it ends the value that held when it starts and ends
// itself where the next known value starts, so sources can arrive in any order), a denial ends the statement it
// denies, and a fact that breaks the schema waits for review.

package knowledge

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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
// else an entity with the same normalised name and class, else the entity that one of that name was merged into, else
// the one on the fixed list of the class that has the name as another name, else a new one. A person who names an
// entity that waits puts it on its list.
func (k *Knowledge) ResolveEntity(ctx context.Context, e NewEntity) (string, bool, error) {
	id, err := k.existing(ctx, e)
	if err != nil || id != "" {
		return id, false, err
	}
	id, err = k.AddEntity(ctx, e)
	return id, true, err
}

// existing is the entity that a name of a class refers to, empty when there is none yet.
func (k *Knowledge) existing(ctx context.Context, e NewEntity) (string, error) {
	if e.ID != "" {
		got, err := k.Entity(ctx, e.ID)
		if err != nil || got != nil {
			return store.Str(got, "id"), err
		}
	}
	rows, err := k.rows(ctx, Entities, expr.And(expr.Eq("norm", textutil.NormName(e.Name)),
		expr.Eq("class_id", e.ClassID), Present))
	if err != nil {
		return "", err
	}
	if rows = named(rows, e.Name); len(rows) > 0 {
		return k.known(ctx, rows, e)
	}
	into, err := k.mergedInto(ctx, e)
	if err != nil || into != "" {
		return into, err
	}
	return k.member(ctx, e)
}

// known picks one of the entities with a name: one that counts before one that waits. A person who names one that waits
// puts it on its list.
func (k *Knowledge) known(ctx context.Context, rows []store.Row, e NewEntity) (string, error) {
	for _, r := range rows {
		if store.Str(r, "status") == "active" {
			return store.Str(r, "id"), nil
		}
	}
	id := store.Str(rows[0], "id")
	if e.Origin == "" || access.HandOf(ctx, e.Origin) == access.Agent {
		return id, nil
	}
	if err := k.admit(ctx, rows[0], e.Author, "let the entity count"); err != nil {
		return "", err
	}
	_, err := k.RevalidatePart(ctx, Part{Entities: []string{id}})
	return id, err
}

// Fixed lists. A person can mark a class as complete: agents link to the entities that it has and add none. What they
// would have added is kept with its facts and its mentions, but it waits, and its facts are held: no search, answer,
// graph or export shows them, and a list or a page says that they wait, until a person puts it on the list, says whose
// other name it is, or rejects it.

// Waiting is the status of an entity that an agent found and that is not on the fixed list of its class.
const Waiting = "waiting"

// Present matches the entities that a name can mean: those that count and those that wait.
var Present = expr.In("status", "active", Waiting)

// IsPresent tells whether an entity counts or waits.
func IsPresent(e store.Row) bool {
	s := store.Str(e, "status")
	return s == "active" || s == Waiting
}

// IsAside tells whether an entity waits for the fixed list of its class or was rejected. Answers, searches, the graph
// and exports show neither it nor what is said about it.
func IsAside(e store.Row) bool {
	s := store.Str(e, "status")
	return s == Waiting || s == "rejected"
}

// AsideIn are the ids of the entities of a store that are set aside.
func AsideIn(ctx context.Context, st *store.Store) (map[string]bool, error) {
	rows, err := st.Rows(ctx, Entities, store.Query{Where: expr.In("status", Waiting, "rejected"),
		Cols: []string{"id"}})
	out := map[string]bool{}
	for _, e := range rows {
		out[store.Str(e, "id")] = true
	}
	return out, err
}

// FixedList is the class whose fixed list the entities of a class are on: the class itself or the nearest one above it
// that is one. It is empty when agents may add such entities.
func FixedList(o Ontology, class string) string {
	for _, id := range append([]string{class}, o.Ancestors(class)...) {
		if c, _ := o.Class(id); c.Fixed {
			return id
		}
	}
	return ""
}

// Joins is the fixed list that an entity would come onto when it goes from one class to another, empty when it comes
// onto none. from is empty for a new entity.
func Joins(o Ontology, from, to string) string {
	if list := FixedList(o, to); list != "" && !o.IsA(from, list) {
		return list
	}
	return ""
}

// member is the one entity on the fixed list of a class that has a name, or has it as another name. It is empty when
// the class has no fixed list, and when none or several have the name.
func (k *Knowledge) member(ctx context.Context, e NewEntity) (string, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return "", err
	}
	list := FixedList(o, e.ClassID)
	if list == "" {
		return "", nil
	}
	rows, err := k.rows(ctx, Entities, expr.And(expr.In("class_id", append(o.Descendants(list), list)...),
		expr.Eq("status", "active")))
	if err != nil {
		return "", err
	}
	key, found := textutil.EntityKey(e.Name), ""
	for _, r := range rows {
		if !slices.ContainsFunc(namesOf(r), func(n string) bool { return textutil.EntityKey(n) == key }) {
			continue
		}
		if found != "" {
			return "", nil
		}
		found = store.Str(r, "id")
	}
	return found, nil
}

// openList is the reason in the versions of an entity that counts only because the list of its class was open then.
const openList = "its class has no fixed list"

// admit lets an entity that waits count, for a reason that its versions keep. The caller brings its facts in line.
func (k *Knowledge) admit(ctx context.Context, e store.Row, author, reason string) error {
	kind, author := actorOf(ctx, "human", author)
	id := store.Str(e, "id")
	if _, err := k.update(k.acting(ctx, kind, author, reason, false), Entities, expr.Eq("id", id),
		store.Row{"status": "active"}); err != nil {
		return err
	}
	return k.logABox(ctx, map[string]any{"op": "admit_entity", "id": id, "class": e["class_id"], "name": e["name"]},
		kind, author)
}

// admitFree lets the entities count that wait although the list of their class is not fixed any more.
func (k *Knowledge) admitFree(ctx context.Context) error {
	rows, err := k.rows(ctx, Entities, expr.Eq("status", Waiting))
	if err != nil || len(rows) == 0 {
		return err
	}
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	for _, e := range rows {
		if FixedList(o, store.Str(e, "class_id")) != "" {
			continue
		}
		if err := k.admit(ctx, e, "pipeline", openList); err != nil {
			return err
		}
	}
	return nil
}

// HoldAgain sets the entities waiting again that counted only because the list of their class was open in the ontology
// was, now that it is fixed. The ones that a person decided about since stay. The caller brings the facts in line.
func (k *Knowledge) HoldAgain(ctx context.Context, was Ontology) error {
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	closed := slices.DeleteFunc(o.Classes(), func(id string) bool {
		before, _ := was.Class(id)
		return FixedList(o, id) == "" || before.Status == "accepted" && FixedList(was, id) != ""
	})
	if len(closed) == 0 {
		return nil
	}
	rows, err := k.rows(ctx, Entities, expr.And(expr.In("class_id", closed...), expr.Eq("status", "active"),
		expr.Eq("locked", false)))
	if err != nil {
		return err
	}
	tags, err := k.review.Tags(ctx)
	if err != nil {
		return err
	}
	for _, e := range rows {
		id := store.Str(e, "id")
		if tag := tags[id]; tag != "" && tag != "UNREVIEWED" {
			continue
		}
		if came, err := k.cameOpen(ctx, id); err != nil {
			return err
		} else if !came {
			continue
		}
		if _, err := k.update(ctx, Entities, expr.Eq("id", id), store.Row{"status": Waiting}); err != nil {
			return err
		}
	}
	return nil
}

// cameOpen tells whether an entity last came to count because the list of its class was open.
func (k *Knowledge) cameOpen(ctx context.Context, id string) (bool, error) {
	versions, err := k.st.VersionsOf(ctx, Entities.Name, id)
	came, status := false, ""
	for _, v := range versions {
		now := store.Str(store.Map(v, "data"), "status")
		if status == Waiting && now == "active" {
			came = store.Str(v, "reason") == openList
		}
		status = now
	}
	return came, err
}

// settledEnds refuses to let a person confirm a fact while one of its entities waits. Whether that entity is on the
// list comes first.
func (k *Knowledge) settledEnds(ctx context.Context, ids ...string) error {
	for _, id := range ids {
		if id == "" {
			continue
		}
		e, err := k.Entity(ctx, id)
		if err != nil {
			return err
		}
		if store.Str(e, "status") == Waiting {
			return fault.Invalid("“%s” is not on the fixed list of its class. Accept it, or merge it into the entity "+
				"it is another name of, and then confirm this fact", store.Str(e, "name"))
		}
	}
	return nil
}

// listPrefix starts what speaks against a fact when one of its entities waits.
const listPrefix = "list: "

// unlisted says that an entity waits, empty when it does not.
func unlisted(o Ontology, name, class string) string {
	c, _ := o.Class(cmp.Or(FixedList(o, class), class))
	return fmt.Sprintf("%s%s is not on the fixed list of %s", listPrefix, name, c.Label)
}

// OnlyUnlisted tells whether all that speaks against a fact is that an entity waits. What becomes of the entity settles
// the fact as well, so nobody is asked about the fact.
func OnlyUnlisted(violations []any) bool {
	return len(violations) > 0 && !slices.ContainsFunc(violations, func(v any) bool {
		return !strings.HasPrefix(basic.String(v), listPrefix)
	})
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
	if err := w.listed(ctx, s); err != nil {
		return err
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
		if err := w.listed(ctx, ob); err != nil {
			return err
		}
		w.okey = w.f.ObjectID
	}
	return nil
}

// listed holds an agent's fact about an entity that waits, and refuses a person's.
func (w *writer) listed(ctx context.Context, e store.Row) error {
	if store.Str(e, "status") != Waiting {
		return nil
	}
	if w.f.Origin != access.Agent {
		return w.k.settledEnds(ctx, store.Str(e, "id"))
	}
	w.violations = append(w.violations, unlisted(w.o, store.Str(e, "name"), store.Str(e, "class_id")))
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
	if !registry.Allows(w.p.Range, w.p.EnumValues, w.valueNorm) {
		w.violations = append(w.violations, fmt.Sprintf("enum: '%s' not in %s", w.valueNorm,
			basic.QuoteList(w.p.EnumValues)))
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
		now := store.Row{"features": upd["features"], "valid_to": basic.NilIfBlank(was)}
		upd["features"] = stampEnd(store.Map(upd, "features"), endNext, keptEnd(now))
	}
	if status == "pending" {
		return nil
	}
	upd["status"], upd["valid_to"] = status, basic.NilIfBlank(vt)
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
	if _, ok := feats[ReaderSure]; !ok {
		feats[ReaderSure] = w.f.Confidence
	}
	if len(w.violations) > 0 {
		feats["violations"] = basic.Anys(w.violations)
	}
	var value any
	if w.p.Kind == "data" {
		value = w.f.Value
	}
	r := store.Row{"subject_id": w.f.SubjectID, "property_id": w.p.ID, "object_id": basic.NilIfBlank(w.f.ObjectID),
		"value": value, "value_norm": basic.NilIfBlank(w.valueNorm), "assertion_status": w.f.AssertionStatus,
		"confidence": w.f.Confidence, "status": status, "speaker": basic.NilIfBlank(w.f.Speaker),
		"valid_from": basic.NilIfBlank(w.f.ValidFrom), "valid_to": basic.NilIfBlank(vt),
		"ontology_version": w.o.Version(),
		"origin":           w.f.Origin, "locked": w.f.Locked, "features": feats, "run_id": basic.NilIfBlank(w.f.RunID)}
	id, err := w.k.insert(ctx, Assertions, r)
	if err != nil {
		return "", err
	}
	for _, sp := range w.f.Evidence {
		if _, err := w.k.AddEvidence(ctx, "assertion", id, sp); err != nil {
			return "", err
		}
	}
	op := map[string]any{"op": "assert", "id": id, "s": w.f.SubjectID, "p": w.p.ID, "o": basic.NilIfBlank(w.okey),
		"status": status}
	return id, w.k.logABox(ctx, op, w.f.Origin, cmp.Or(w.f.Author, "population"))
}

// queue opens a review item for a fact that waits.
func (w *writer) queue(ctx context.Context, id, status, reason string) error {
	if status != "pending" {
		w.stats["committed"]++
		return nil
	}
	if OnlyUnlisted(basic.Anys(w.violations)) {
		w.stats["unlisted"]++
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
		return it.Status == "open" && basic.String(it.Payload["property"]) == w.p.ID &&
			slices.Equal(store.List(it.Payload, "violations"), basic.Anys(w.violations))
	}), nil
}

// OnlyKinds tells whether all that speaks against a fact is that its ends are of other kinds than its property was made
// for. That is a doubt about the ontology and not about what was said.
func OnlyKinds(violations []any) bool {
	return len(violations) > 0 && !slices.ContainsFunc(violations, func(v any) bool {
		return !strings.HasPrefix(basic.String(v), "domain: ") && !strings.HasPrefix(basic.String(v), "range: ")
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

// What the writing of one record reads only once: the ontology and the documents. Each step of a write asks for them
// again, and they stay the same while one record is written.

// onceKey is the key of what a context has read already in a scope.
type onceKey struct{ sc scope.Scope }

// once holds what was read since the write began.
type once struct {
	mu   sync.Mutex
	onto Ontology
	docs map[string]Document
}

// readingOnce is a context for one short write that reads the ontology and each document at most once. Do not share it
// between writes, because what changes in between is not seen.
func (k *Knowledge) readingOnce(ctx context.Context) context.Context {
	return context.WithValue(ctx, onceKey{k.st.Scope()}, &once{docs: map[string]Document{}})
}

// onceIn is what a context has read already in a scope, or nil when it reads each time.
func onceIn(ctx context.Context, sc scope.Scope) *once {
	o, _ := ctx.Value(onceKey{sc}).(*once)
	return o
}

// ontology returns the kept ontology, and reads it the first time.
func (o *once) ontology(ctx context.Context, read func(context.Context) (Ontology, error)) (Ontology, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.onto != nil {
		return o.onto, nil
	}
	got, err := read(ctx)
	if err == nil {
		o.onto = got
	}
	return got, err
}

// documents returns the kept documents and reads the others. One that is not there is asked for again.
func (o *once) documents(ctx context.Context, ids []string,
	read func(context.Context, []string) (map[string]Document, error)) (map[string]Document, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	out, rest := make(map[string]Document, len(ids)), []string{}
	for _, id := range ids {
		if d, ok := o.docs[id]; ok {
			out[id] = d
		} else {
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return out, nil
	}
	more, err := read(ctx, rest)
	if err != nil {
		return nil, err
	}
	maps.Copy(o.docs, more)
	maps.Copy(out, more)
	return out, nil
}

// What people and programs may write into the graph by hand: names and values of a sensible length, the ways of putting
// a statement that there are, and classes and properties that are in use.

const (
	maxName  = 300
	maxValue = 10_000
)

// ReaderSure is the feature of a fact that says how sure whoever read it was. Its confidence starts there, and moves
// when people review.
const ReaderSure = "backend_conf"

// Stances are the ways a source can put a statement, the values of an assertion status.
var Stances = []string{"asserted", "negated", "hypothetical", "requested"}

// StanceNote is what follows a fact in a line of text when its source does not state it as true, else empty.
func StanceNote(status string) string {
	switch status {
	case "", "asserted":
		return ""
	case "negated":
		return " (denied)"
	}
	return " (" + status + ", not stated as fact)"
}

// CheckNames refuses names of things that are too long or hold a character no database takes.
func CheckNames(names ...string) error {
	for _, n := range names {
		if err := checkText("name", n, maxName); err != nil {
			return err
		}
	}
	return nil
}

// checkText refuses a text that is too long or holds a zero byte.
func checkText(what, s string, most int) error {
	if utf8.RuneCountInString(s) > most {
		return fault.Invalid("a %s has at most %d characters", what, most)
	}
	if strings.ContainsRune(s, 0) {
		return fault.Invalid("a %s holds no zero byte", what)
	}
	return nil
}

// CheckValue refuses a value that is missing or too long.
func CheckValue(v any) error {
	if v == nil || strings.TrimSpace(basic.Show(v)) == "" {
		return fault.Invalid("a value is required")
	}
	return checkText("value", basic.Show(v), maxValue)
}

// valueWords say in plain words what the values of a datatype are.
var valueWords = map[string]string{"date": "a date, such as 2026-05-31", "integer": "a whole number, such as 12",
	"number": "a number, such as 1.5", "money": "an amount, such as 100 EUR", "boolean": "yes or no"}

// CheckValueOf refuses a value that a person gives a property and that cannot be one of its values. An amount may go
// without its currency.
func CheckValueOf(p Property, v any) error {
	if err := CheckValue(v); err != nil {
		return err
	}
	dtype, norm := normalized(p, v)
	if !registry.Allows(p.Range, p.EnumValues, norm) {
		return fault.Invalid("“%s” is one of %s, and not “%s”", p.Label, strings.Join(p.EnumValues, ", "),
			clipped(basic.Show(v)))
	}
	_, _, plain := normNumber(strings.TrimSpace(basic.Show(v)))
	plain = plain && p.Range == "money"
	if words := valueWords[p.Range]; words != "" && !plain && !Compatible(p.Range, dtype) {
		return fault.Invalid("“%s” is %s, and not “%s”", p.Label, words, clipped(basic.Show(v)))
	}
	return nil
}

// CheckDomain refuses a property that entities of a class cannot have.
func CheckDomain(o Ontology, class string, p Property) error {
	c, ok := o.Class(class)
	if d, there := o.Class(p.Domain); ok && there && !o.IsA(class, p.Domain) && !o.IsA(p.Domain, class) {
		return fault.Invalid("“%s” is a property of “%s”, and this is of the class “%s”", p.Label, d.Label, c.Label)
	}
	return nil
}

// clipped is a value short enough for a sentence.
func clipped(s string) string {
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "..."
	}
	return s
}

// Trimmed is a value without the spaces around it.
func Trimmed(v any) any {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return v
}

// CheckStance refuses an assertion status that does not exist.
func CheckStance(s string) error {
	if !slices.Contains(Stances, s) {
		return fault.Invalid("an assertion status is one of %s, not %q", strings.Join(Stances, ", "), s)
	}
	return nil
}

// checkInUse refuses a class or property that was retired.
func checkInUse(label, status string) error {
	if status == "deprecated" {
		return fault.Invalid("“%s” is retired, choose one that is in use", label)
	}
	return nil
}

// Stays refuses an agent that would put something new under a class or property that is being phased out, and says what
// to take instead. People may go on using it. It takes what the class or property has under Leaves.
func Stays(ctx context.Context, leaves string) error {
	if leaves == "" || !access.ByAgent(ctx) {
		return nil
	}
	return fault.Invalid("%s", leaves)
}

// CheckClass refuses a class that does not exist or was retired.
func CheckClass(o Ontology, id string) error {
	c, ok := o.Class(id)
	if !ok {
		return fault.Missing(id)
	}
	return checkInUse(c.Label, c.Status)
}

// CheckProperty refuses a property that does not exist or was retired.
func CheckProperty(o Ontology, id string) error {
	p, ok := o.Property(id)
	if !ok {
		return fault.Missing(id)
	}
	return checkInUse(p.Label, p.Status)
}

// A person's corrections of the graph: a corrected fact replaces the wrong one, which is rejected and kept for audit,
// and a re-typed entity is locked to its new class.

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
	e.Value = Trimmed(e.Value)
	p, err := checkEdit(o, a, e)
	if err != nil {
		return "", err
	}
	if p.ID != store.Str(a, "property_id") {
		s, err := k.Entity(ctx, store.Str(a, "subject_id"))
		if err := cmp.Or(err, Stays(ctx, p.Leaves), CheckDomain(o, store.Str(s, "class_id"), p)); err != nil {
			return "", err
		}
	}
	if e.ObjectID != "" {
		got, err := k.Entity(ctx, e.ObjectID)
		if err != nil || got == nil {
			return "", cmp.Or(err, fault.Missing(e.ObjectID))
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
	if p.Kind == "object" && e.ObjectID == "" && store.Str(a, "object_id") == "" {
		return p, fault.Invalid("choose the entity this fact points to")
	}
	if p.Kind == "data" {
		return p, checkEditedValue(p, pid, a, e)
	}
	return p, nil
}

// checkEditedValue refuses a correction whose value does not fit the property that the corrected fact has.
func checkEditedValue(p Property, pid string, a store.Row, e FactEdit) error {
	switch {
	case e.HasValue && pid == store.Str(a, "property_id") && basic.Show(e.Value) == basic.Show(a["value"]):
		return CheckValue(e.Value)
	case e.HasValue:
		return CheckValueOf(p, e.Value)
	case e.PropertyID != "":
		return CheckValueOf(p, a["value"])
	}
	return nil
}

// edit writes a correction once the checks passed.
func (k *Knowledge) edit(ctx context.Context, a store.Row, p Property, e FactEdit, reviewer, reason string) (string,
	error) {
	if e.PropertyID == "" && e.ObjectID == "" && !e.HasValue && e.AssertionStatus == "" {
		if err := OnlyPerson(ctx); err != nil {
			return "", err
		}
		return store.Str(a, "id"), k.commit(ctx, a, reviewer)
	}
	object := cmp.Or(e.ObjectID, store.Str(a, "object_id"))
	if err := k.settledEnds(ctx, store.Str(a, "subject_id"), object); err != nil {
		return "", err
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
		r["valid_to"], r["features"] = basic.NilIfBlank(vt), feats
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
	if err := k.settledEnds(ctx, store.Str(a, "subject_id"), store.Str(a, "object_id")); err != nil {
		return err
	}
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
		vals["status"], vals["valid_to"], vals["features"] = statusAt(vt), basic.NilIfBlank(vt), feats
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
	vals, err := retyped(ctx, o, e, classID)
	if err != nil {
		return nil, err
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

// retyped is what changes in an entity that gets another class. An agent cannot move it onto a fixed list.
func retyped(ctx context.Context, o Ontology, e store.Row, classID string) (store.Row, error) {
	byAgent := access.ByAgent(ctx)
	if list := Joins(o, store.Str(e, "class_id"), classID); list != "" && byAgent {
		c, _ := o.Class(list)
		return nil, fault.Invalid("%s is a fixed list, and only a person adds to it", c.Label)
	}
	if c, _ := o.Class(classID); classID != store.Str(e, "class_id") {
		if err := Stays(ctx, c.Leaves); err != nil {
			return nil, err
		}
	}
	vals := store.Row{"class_id": classID, "locked": !byAgent}
	if st := store.Str(e, "status"); st == "untyped" || st == Waiting && !byAgent {
		vals["status"] = "active"
	}
	return vals, nil
}

// What the records domain writes: a record is an entity, the things that its fields name are entities linked to it, and
// some fields are facts. The quote of each fact is the line of its field. Writing the same record again brings the
// graph in line with it: what the record no longer says, or what its kind no longer puts into the graph, goes, unless
// another source or a person stands behind it.

// RecordFeature is the feature of a fact that was written from a field of a record. It holds the kind of the record.
const RecordFeature = "record"

// Itself stands for the record where a fact names one of its things.
const Itself = -1

// RecordThing is something that a field names.
type RecordThing struct {
	ClassID string
	Name    string
	At      Span   // of the name
	Entity  string // when it is a record itself, the entity of that
	Self    bool   // it is this record
	// Item is set for an object of a list of the record, which is a thing of its own and no other record has. It tells
	// the item apart in the record, wherever it stands in its list. In is the place of the item around it, or Itself.
	Item string
	In   int
}

// RecordFact is what a field says about the record or about one of its things.
type RecordFact struct {
	PropertyID string
	Subject    int // the place of a thing, or Itself
	Object     int // the place of the thing that a link leads to, or Itself when Value is what it says
	Value      string
	At         Span // of the whole line
}

// Recorded is what was written for a record, to be compared with the next time.
type Recorded struct {
	Entity string   `json:"entity,omitempty"`
	Things []string `json:"things,omitempty"`
	Facts  []string `json:"facts,omitempty"`
	// Past are the facts that ended when a newer text of the record no longer said them.
	Past []string `json:"past,omitempty"`
	// Items are the entities of the items of its lists, by what tells them apart.
	Items map[string]string `json:"items,omitempty"`
	// Mentioned are those of the entities that nothing else mentioned in the document before. Rows that were written
	// before this was noted have null here, which stands for all.
	Mentioned []string `json:"mentioned"`
}

// RecordIn is a record to write. Without a class nothing of it is to be in the graph.
type RecordIn struct {
	DocID     string
	Older     string // the document that the record was written from before, when that is another one
	SourceRef string
	Source    *Document // when the document has a period of its own
	Kind      string
	ClassID   string
	Names     []string // what to call the record, the first one that no other of its class has
	At        Span     // where its name stands
	From      string   // since when it holds
	Changed   string   // for a newer text of the record: since when what is new in it holds
	Things    []RecordThing
	Facts     []RecordFact
	Before    Recorded
	// Claimed tells whether an entity is another record. One that is none, such as an entity that a text named before
	// the record came, becomes the entity of this record.
	Claimed func(ctx context.Context, entity string) (bool, error)
}

// said is what tells a fact of a record from its others: whom it is about, the property and the line it is read from.
type said struct{ subject, property, quote string }

// recording is the writing of one record.
type recording struct {
	k      *Knowledge
	in     RecordIn
	c      *cascade
	out    Recorded
	had    map[said][]string // the facts that were there, in the order they were written
	same   []string          // for each fact to write, the one that says the same already
	facts  map[string]store.Row
	shared map[string]bool // the facts that other documents say too
	own    []any           // the documents that hold a text of the record, this one and older ones
	ending []string
	items  map[string]bool // the entities that are items of lists, those of before too
}

// WriteRecord brings the graph in line with a record, in one transaction. A record that people rejected as an entity
// stays out.
func (k *Knowledge) WriteRecord(ctx context.Context, in RecordIn, author string) (Recorded, error) {
	ctx = k.readingOnce(k.acting(ctx, access.Agent, author, "fields of a record", true))
	w := &recording{k: k, in: in, had: map[said][]string{}, facts: map[string]store.Row{},
		shared: map[string]bool{}, items: map[string]bool{}}
	for _, id := range in.Before.Items {
		w.items[id] = true
	}
	err := k.st.InTx(ctx, func(ctx context.Context) error {
		o, err := k.onto(ctx)
		if err != nil {
			return err
		}
		w.c = newCascade(k, o, in.SourceRef, access.Agent, author, &Removal{})
		w.c.why = "the record no longer says it"
		wanted, err := w.entities(ctx, author)
		if err != nil {
			return err
		}
		if w.out.Past = in.Before.Past; !wanted {
			w.in.Things, w.in.Facts, w.out.Past = nil, nil, nil
			w.in.Before.Facts = slices.Concat(in.Before.Past, in.Before.Facts)
		}
		return w.write(ctx)
	})
	return w.out, err
}

// write does what is left once the entities are there.
func (w *recording) write(ctx context.Context) error {
	if err := w.prior(ctx); err != nil {
		return err
	}
	w.match()
	if err := w.leave(ctx); err != nil {
		return err
	}
	for i := range w.in.Facts {
		if err := w.fact(ctx, i); err != nil {
			return err
		}
	}
	for _, id := range w.ending {
		if err := w.end(ctx, id); err != nil {
			return err
		}
	}
	if err := w.mentions(ctx); err != nil {
		return err
	}
	return w.c.finish(ctx)
}

// entities finds or adds the entity of the record and those of its things. It is false when the record is not to be in
// the graph.
func (w *recording) entities(ctx context.Context, author string) (bool, error) {
	if w.in.ClassID == "" {
		return false, nil
	}
	id, err := w.itself(ctx, author)
	if err != nil || id == "" {
		return false, err
	}
	w.out.Entity = id
	for _, t := range w.in.Things {
		id, err := w.thing(ctx, t, author)
		if err != nil {
			return false, err
		}
		w.out.Things = append(w.out.Things, id)
	}
	return true, nil
}

// thing finds or adds the entity of a thing: that of the record that it is, else the one with its name.
func (w *recording) thing(ctx context.Context, t RecordThing, author string) (string, error) {
	if t.Self {
		return w.out.Entity, nil
	}
	if t.Item != "" {
		return w.item(ctx, t, author)
	}
	if t.Entity != "" {
		e, err := w.k.Entity(ctx, t.Entity)
		if err != nil || IsPresent(e) {
			return store.Str(e, "id"), err
		}
	}
	id, _, err := w.k.ResolveEntity(ctx, NewEntity{ClassID: t.ClassID, Name: t.Name, Origin: access.Agent,
		Author: author})
	return id, err
}

// item finds or adds the entity of an item of a list. It is called after the record and what tells the item apart, such
// as "CVE-2026-0101, libfoo". One that people rejected stays so, and what is said about it stays aside with it.
func (w *recording) item(ctx context.Context, t RecordThing, author string) (string, error) {
	around, err := w.k.get(ctx, Entities, w.entity(t.In))
	if err != nil {
		return "", err
	}
	name := store.Str(around, "name") + ", " + t.Name
	e, err := w.k.Entity(ctx, w.in.Before.Items[t.Item])
	if err != nil {
		return "", err
	}
	id := store.Str(e, "id")
	if e == nil {
		id, err = w.k.AddEntity(ctx, NewEntity{ClassID: t.ClassID, Name: name, Origin: access.Agent, Author: author})
	} else if id == w.in.Before.Items[t.Item] {
		_, err = w.renewed(ctx, e, t.ClassID, func(string) (string, error) { return name, nil })
	}
	if w.out.Items == nil {
		w.out.Items = map[string]string{}
	}
	w.out.Items[t.Item], w.items[id] = id, true
	return id, err
}

// itself is the entity of the record. One that is there gets the class and the name that the record has now, unless a
// person settled them. It is empty when people rejected the entity.
func (w *recording) itself(ctx context.Context, author string) (string, error) {
	if w.in.Before.Entity != "" {
		e, err := w.k.Entity(ctx, w.in.Before.Entity)
		if err != nil {
			return "", err
		}
		if e != nil {
			if store.Str(e, "id") != w.in.Before.Entity {
				return w.renewed(ctx, e, "", nil)
			}
			return w.renewed(ctx, e, w.in.ClassID, func(id string) (string, error) { return w.name(ctx, id) })
		}
	}
	if id, err := w.adopted(ctx); err != nil || id != "" {
		return id, err
	}
	name, err := w.name(ctx, "")
	if err != nil {
		return "", err
	}
	return w.k.AddEntity(ctx, NewEntity{ClassID: w.in.ClassID, Name: name, Origin: access.Agent, Author: author,
		Taken: w.in.Claimed})
}

// adopted is the entity with the best name of the record, when it is there and no other record is it.
func (w *recording) adopted(ctx context.Context) (string, error) {
	if len(w.in.Names) == 0 || w.in.Claimed == nil {
		return "", nil
	}
	same, err := w.sameName(ctx, w.in.Names[0])
	if err != nil || len(same) == 0 {
		return "", err
	}
	id := store.Str(same[0], "id")
	claimed, err := w.in.Claimed(ctx, id)
	if err != nil || claimed {
		return "", err
	}
	return id, nil
}

// sameName are the entities of the class with a name.
func (w *recording) sameName(ctx context.Context, name string) ([]store.Row, error) {
	rows, err := w.k.rows(ctx, Entities, expr.And(expr.Eq("norm", textutil.NormName(name)),
		expr.Eq("class_id", w.in.ClassID), Present))
	return named(rows, name), err
}

// renewed brings the entity of a record or of an item up to date with its class and its name. It is empty when people
// rejected the entity. One that it was merged into keeps its own class and name, which called being nil stands for.
func (w *recording) renewed(ctx context.Context, e store.Row, class string,
	called func(id string) (string, error)) (string, error) {
	id, status := store.Str(e, "id"), store.Str(e, "status")
	if !IsPresent(e) && status != Orphaned {
		return "", nil
	}
	o, err := w.k.onto(ctx)
	if err != nil {
		return "", err
	}
	vals, was := store.Row{}, store.Str(e, "class_id")
	if status == Orphaned {
		vals["status"], was = "active", ""
	}
	if !store.Bool(e, "locked") && called != nil {
		name, err := called(id)
		if err != nil {
			return "", err
		}
		if name != store.Str(e, "name") {
			vals["name"], vals["norm"] = name, textutil.NormName(name)
		}
		if class != store.Str(e, "class_id") {
			vals["class_id"] = class
		}
	}
	if status != Waiting && !store.Bool(e, "locked") &&
		Joins(o, was, cmp.Or(store.Str(vals, "class_id"), store.Str(e, "class_id"))) != "" {
		vals["status"] = Waiting
	}
	if len(vals) == 0 {
		return id, nil
	}
	_, err = w.k.update(ctx, Entities, expr.Eq("id", id), vals)
	return id, err
}

// name is the first name that no other entity of the class has.
func (w *recording) name(ctx context.Context, self string) (string, error) {
	for _, n := range w.in.Names {
		same, err := w.sameName(ctx, n)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(same, func(r store.Row) bool { return store.Str(r, "id") != self }) {
			return n, nil
		}
	}
	return w.in.DocID, nil
}

// prior reads the facts that were written for the record before, by what they say.
func (w *recording) prior(ctx context.Context) error {
	if len(w.in.Before.Facts) == 0 {
		return nil
	}
	rows, err := w.k.rows(ctx, Assertions, expr.In("id", w.in.Before.Facts...))
	if err != nil {
		return err
	}
	evs, err := w.k.rows(ctx, Evidence, expr.In("target_id", w.in.Before.Facts...))
	if err != nil {
		return err
	}
	for _, r := range rows {
		w.facts[store.Str(r, "id")] = r
	}
	own, err := w.texts(ctx, evs)
	if err != nil {
		return err
	}
	quotes := map[string][]string{}
	for _, e := range evs {
		id, doc := store.Str(e, "target_id"), store.Str(e, "doc_id")
		if !own[doc] {
			w.shared[id] = true
		}
		if quote := store.Str(e, "quote"); !slices.Contains(quotes[id], quote) {
			quotes[id] = append(quotes[id], quote)
		}
	}
	for _, id := range w.in.Before.Facts {
		a := w.facts[id]
		for _, quote := range quotes[id] {
			subject := store.Str(a, "subject_id")
			key := said{subject, store.Str(a, "property_id"), w.line(subject, quote)}
			w.had[key] = append(w.had[key], id)
		}
	}
	return nil
}

// texts are the documents among those of some evidence that hold a text of the record. Several older ones count when
// its text changed more than once before their evidence was moved to the newest.
func (w *recording) texts(ctx context.Context, evs []store.Row) (map[string]bool, error) {
	own := map[string]bool{w.in.DocID: true, w.in.Older: true}
	var ask []string
	for _, e := range evs {
		if doc := store.Str(e, "doc_id"); !own[doc] && !slices.Contains(ask, doc) {
			ask = append(ask, doc)
		}
	}
	if len(ask) > 0 && w.in.SourceRef != "" {
		docs, err := w.k.docs.Documents(ctx, ask)
		if err != nil {
			return nil, err
		}
		for id, d := range docs {
			if d.SourceRef == w.in.SourceRef {
				own[id] = true
			}
		}
	}
	w.own = nil
	for id := range own {
		w.own = append(w.own, id)
	}
	return own, nil
}

// match finds for each fact to write the one that says the same already. A line may say several of a kind, such as two
// addresses, which are told apart by their order. A thing in a list that moved to another place has another line, and
// is found by the entity it leads to.
func (w *recording) match() {
	w.same = make([]string, len(w.in.Facts))
	for i, f := range w.in.Facts {
		if ids := w.had[w.said(f)]; len(ids) > 0 {
			w.same[i], w.had[w.said(f)] = ids[0], ids[1:]
		}
	}
	w.rematch()
}

// rematch gives the links that no line matched the ones of before that lead to the same entity.
func (w *recording) rematch() {
	type link struct{ subject, property, object string }
	left := map[link]string{}
	for id, a := range w.facts {
		if object := store.Str(a, "object_id"); object != "" {
			left[link{store.Str(a, "subject_id"), store.Str(a, "property_id"), object}] = id
		}
	}
	for i, f := range w.in.Facts {
		if f.Object == Itself {
			continue
		}
		key := link{w.entity(f.Subject), f.PropertyID, w.entity(f.Object)}
		if id := left[key]; id != "" && (w.same[i] == "" || w.moved(i)) {
			w.same[i] = id
		}
	}
}

// entity is the entity at a place of the things, or that of the record.
func (w *recording) entity(at int) string {
	if at == Itself {
		return w.out.Entity
	}
	return w.out.Things[at]
}

// said is what a fact to write says.
func (w *recording) said(f RecordFact) said {
	subject := w.entity(f.Subject)
	return said{subject, f.PropertyID, w.line(subject, f.At.Quote)}
}

// line is what a line says about its subject. For an item of a list it is the line without the places in lists, because
// the item is the same one wherever it stands.
func (w *recording) line(subject, quote string) string {
	if path, value, ok := strings.Cut(quote, ": "); ok && w.items[subject] {
		return record.Key(path) + ": " + value
	}
	return quote
}

// moved tells whether the link at a place that was written before leads to another entity now, because the record that
// it names came or went. A link that a person settled stays where it is.
func (w *recording) moved(i int) bool {
	f := w.in.Facts[i]
	if f.Object == Itself {
		return false
	}
	a := w.facts[w.same[i]]
	return a != nil && !store.Bool(a, "locked") && store.Str(a, "origin") == access.Agent &&
		store.Str(a, "object_id") != w.entity(f.Object)
}

// leave takes away the facts that are no longer to be there. What a newer text of the record no longer says did hold
// until that text came, so it ends then, once the values that follow it are written. What other documents say too
// stays.
func (w *recording) leave(ctx context.Context) error {
	still, moved := map[string]bool{}, map[string]bool{}
	for i, id := range w.same {
		still[id], moved[id] = !w.moved(i), w.moved(i)
	}
	for _, id := range w.in.Before.Facts {
		a := w.facts[id]
		if a == nil || still[id] || store.Bool(a, "locked") || store.Str(a, "origin") != access.Agent {
			continue
		}
		if vf := store.Str(a, "valid_from"); w.in.Changed != "" && !w.shared[id] && !moved[id] && vf != "" &&
			vf < w.in.Changed {
			w.ending = append(w.ending, id)
			continue
		}
		if _, err := w.k.st.Delete(w.k.ctx(ctx), Evidence, expr.And(expr.Eq("target_id", id),
			expr.In("doc_id", w.own...))); err != nil {
			return err
		}
		if err := w.c.fact(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// fact writes the fact at a place. One that is there already only gets its evidence back when that is missing.
func (w *recording) fact(ctx context.Context, i int) error {
	f, same, from := w.in.Facts[i], w.same[i], cmp.Or(w.in.Changed, w.in.From)
	switch {
	case f.Object != Itself && w.entity(f.Object) == w.entity(f.Subject):
		return nil
	case w.moved(i):
		from = store.Str(w.facts[same], "valid_from")
	case same != "":
		w.out.Facts = append(w.out.Facts, same)
		return w.k.addMissing(ctx, same, []Span{f.At})
	}
	in := FactIn{SubjectID: w.entity(f.Subject), PropertyID: f.PropertyID, ValidFrom: from, Confidence: 1,
		Features: map[string]any{RecordFeature: w.in.Kind}, Evidence: []Span{f.At}, Source: w.in.Source}
	if f.Object == Itself {
		in.Value = f.Value
	} else {
		in.ObjectID = w.entity(f.Object)
	}
	id, err := w.k.WriteFact(ctx, in, WriteStats{})
	if err == nil && id != "" {
		w.out.Facts = append(w.out.Facts, id)
	}
	return err
}

// end ends a fact that the record said until its newer text, unless a later value ended it already or the newer text
// says it in another place.
func (w *recording) end(ctx context.Context, id string) error {
	if slices.Contains(w.out.Facts, id) {
		return nil
	}
	a, err := w.k.get(ctx, Assertions, id)
	if status := store.Str(a, "status"); err != nil || status != "committed" {
		if status == "superseded" {
			w.out.Past = append(w.out.Past, id)
		}
		return err
	}
	w.out.Past = append(w.out.Past, id)
	_, err = w.k.closeAt(ctx, id, w.in.Changed, "the record no longer says it", "", "")
	return err
}

// mentions brings the places where the document names entities in line.
func (w *recording) mentions(ctx context.Context) error {
	want := map[string]Span{}
	for i, id := range w.out.Things {
		if _, ok := want[id]; !ok {
			want[id] = w.in.Things[i].At
		}
	}
	if w.out.Entity != "" {
		want[w.out.Entity] = w.in.At
	}
	if err := w.forget(ctx, want); err != nil {
		return err
	}
	have, err := w.k.st.Distinct(ctx, Mentions, expr.Eq("doc_id", w.in.DocID), "entity_id")
	if err != nil {
		return err
	}
	var rows []store.Row
	w.out.Mentioned = []string{}
	for _, id := range slices.Sorted(maps.Keys(want)) {
		if have[id] && !w.mentioned(id) {
			continue
		}
		w.out.Mentioned = append(w.out.Mentioned, id)
		if sp := want[id]; !have[id] {
			rows = append(rows, store.Row{"doc_id": w.in.DocID, "start": sp.Start, "end": sp.End, "text": sp.Quote,
				"entity_id": id, "class_id": w.classOf(id)})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return w.k.st.InsertMany(w.k.ctx(ctx), Mentions, rows)
}

// forget takes the mentions away that the older text had and that are not wanted any more. A record that leaves the
// graph takes along what all of its texts mentioned.
func (w *recording) forget(ctx context.Context, want map[string]Span) error {
	var gone []string
	for _, id := range append(slices.Clone(w.in.Before.Things), w.in.Before.Entity) {
		if _, ok := want[id]; !ok && id != "" && w.mentioned(id) {
			gone = append(gone, id)
			w.c.ents[id] = true
		}
	}
	docs := []any{w.in.DocID}
	if w.out.Entity == "" && len(w.own) > 0 {
		docs, gone = w.own, slices.AppendSeq(gone, maps.Keys(w.c.ents))
	}
	if len(gone) == 0 {
		return nil
	}
	_, err := w.k.st.Delete(w.k.ctx(ctx), Mentions, expr.And(expr.In("doc_id", docs...),
		expr.In("entity_id", gone...)))
	return err
}

// mentioned tells whether the document mentions an entity because of the record, and not because something else, such
// as the reading of its text, found it there first.
func (w *recording) mentioned(id string) bool {
	b := w.in.Before
	was := id == b.Entity || slices.Contains(b.Things, id)
	return was && (b.Mentioned == nil || slices.Contains(b.Mentioned, id))
}

// classOf is the class that an entity of the record was written with.
func (w *recording) classOf(id string) string {
	if i := slices.Index(w.out.Things, id); i >= 0 && id != w.out.Entity {
		return w.in.Things[i].ClassID
	}
	return w.in.ClassID
}

// What the review domain asks of the graph (the knowledge halves of review.tag, review.decide_item,
// review.revalidate, resolution.decide_duplicate and the learner's re-scoring): accepting and rejecting facts,
// tagging entities, bringing facts in line with the schema, settling duplicate items and the reads the review
// queue and the learner need.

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
	if err := OnlyPerson(ctx); err != nil {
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
	if err := k.unreviewed(ctx, id); err != nil {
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

// unreviewed refuses an agent's rejection of a fact or an entity that a person looked at and let stand.
func (k *Knowledge) unreviewed(ctx context.Context, id string) error {
	if !access.ByAgent(ctx) {
		return nil
	}
	tags, err := k.review.Tags(ctx)
	if err != nil {
		return err
	}
	if tag := tags[id]; tag == "ACCEPTED" || tag == "REVIEWED" {
		return fault.Invalid("%s", access.Yields)
	}
	return nil
}

// mayReject refuses an agent's rejection of an entity that a person confirmed, or one with a fact that a person made or
// confirmed, which would go out of sight with it.
func (k *Knowledge) mayReject(ctx context.Context, id string) error {
	if !access.ByAgent(ctx) {
		return nil
	}
	facts, err := k.PartOf(ctx, Part{Entities: []string{id}})
	if err != nil {
		return err
	}
	if err := Yields(ctx, facts...); err != nil {
		return err
	}
	return k.unreviewed(ctx, id)
}

// ReviewEntity sets an entity's review tag. ACCEPTED locks it. REJECTED sets it aside and locked, forbids its
// names and revalidates the facts. ACCEPTED and REVIEWED put one that waits on its list, and bring a rejected one back.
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
	eid, may := store.Str(e, "id"), OnlyPerson
	if tag == "REJECTED" {
		may = func(ctx context.Context) error { return k.mayReject(ctx, eid) }
	}
	if err := may(ctx); err != nil {
		return err
	}
	ctx = k.acting(ctx, "human", reviewer, reason, false)
	if err := k.review.SetTag(ctx, "entity", eid, tag, reviewer); err != nil {
		return err
	}
	switch tag {
	case "ACCEPTED", "REVIEWED":
		return k.confirmEntity(ctx, e, tag == "ACCEPTED", reviewer)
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

// confirmEntity locks an entity that a person accepted. One that waited or was rejected counts from then on, with its
// facts, and agents may name it again.
func (k *Knowledge) confirmEntity(ctx context.Context, e store.Row, lock bool, reviewer string) error {
	id, status := store.Str(e, "id"), store.Str(e, "status")
	if lock {
		if _, err := k.update(ctx, Entities, expr.Eq("id", id), store.Row{"locked": true}); err != nil {
			return err
		}
	}
	if status != Waiting && status != "rejected" {
		return nil
	}
	if err := k.admit(ctx, e, reviewer, "let the entity count"); err != nil {
		return err
	}
	if status == "rejected" {
		if err := k.allowNames(ctx, namesOf(e)); err != nil {
			return err
		}
	}
	_, err := k.RevalidatePart(ctx, Part{Entities: []string{id}})
	return err
}

// allowNames turns off the rules that forbid names.
func (k *Knowledge) allowNames(ctx context.Context, names []string) error {
	rules, err := k.review.ActiveRules(ctx, "forbid_entity")
	if err != nil {
		return err
	}
	for _, r := range rules {
		if !slices.Contains(names, basic.String(r.Payload["name"])) {
			continue
		}
		if err := k.review.DeactivateRule(ctx, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// DecideDuplicate answers a duplicate item: accept merges the pair (the weaker into the stronger), reject keeps
// them apart for good.
func (k *Knowledge) DecideDuplicate(ctx context.Context, it Item, accept bool, reviewer string) (map[string]any,
	error) {
	pair := store.Strings(it.Payload, "pair")
	if len(pair) != 2 {
		return nil, fault.Invalid("not a duplicate item")
	}
	if err := OnlyPerson(ctx); err != nil {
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
	ents  map[string]store.Row
	asked map[string]bool
	out   map[string]int
}

// recheckOf reads the schema and the entities at the ends of the facts, with those that wait.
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
	where := Present
	if len(ends) <= fewEnds {
		where = expr.And(where, expr.In("id", basic.SortedKeys(ends)...))
	}
	ents, err := k.rows(ctx, Entities, where)
	if err != nil {
		return nil, err
	}
	r := &recheck{k: k, o: o, ents: map[string]store.Row{}, out: map[string]int{"held": 0, "released": 0,
		"renormalised": 0}}
	for _, e := range ents {
		r.ents[store.Str(e, "id")] = e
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

// RevalidatePart does what Revalidate does for a part of the facts. An entity whose class has no fixed list any more
// stops waiting first.
func (k *Knowledge) RevalidatePart(ctx context.Context, p Part) (map[string]int, error) {
	if err := k.admitFree(ctx); err != nil {
		return nil, err
	}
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
		if v, _ := schemaViolations(r.o, r.ents, prop, a); len(v) > 0 {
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
	v, upd := schemaViolations(r.o, r.ents, p, a)
	if len(v) == 0 && renormalised(a, upd) {
		r.out["renormalised"]++
	} else {
		delete(upd, "value_norm")
	}
	v = append(v, doubtsOf(a)...)
	id := store.Str(a, "id")
	switch {
	case len(v) > 0 && status == "committed":
		feats["violations"] = basic.Anys(v)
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
func schemaViolations(o Ontology, ents map[string]store.Row, p Property, a store.Row) ([]string, store.Row) {
	var v []string
	upd := store.Row{}
	label := func(id string) string {
		if c, ok := o.Class(id); ok {
			return c.Label
		}
		return id
	}
	end := func(col, kind, class string) {
		e := ents[store.Str(a, col)]
		if !o.IsA(store.Str(e, "class_id"), class) {
			v = append(v, kind+" is not a "+label(class))
		}
		if store.Str(e, "status") == Waiting {
			v = append(v, unlisted(o, store.Str(e, "name"), store.Str(e, "class_id")))
		}
	}
	end("subject_id", "domain: subject", p.Domain)
	if p.Kind == "object" {
		end("object_id", "range: object", p.Range)
		return v, upd
	}
	dtype, vn := normalized(p, a["value"])
	if p.Range != "string" && !Compatible(p.Range, dtype) {
		v = append(v, fmt.Sprintf("datatype: expected %s, got %s", p.Range, dtype))
	}
	if !registry.Allows(p.Range, p.EnumValues, vn) {
		v = append(v, fmt.Sprintf("enum: '%s' not in %s", vn, basic.QuoteList(p.EnumValues)))
	}
	upd["value_norm"] = vn
	return v, upd
}

// hold opens a violation item for a held fact, unless one is open for it or one asks the same question about the
// property already.
func (r *recheck) hold(ctx context.Context, a store.Row, v []string) error {
	if OnlyUnlisted(basic.Anys(v)) {
		return nil
	}
	if r.asked == nil {
		items, err := r.k.review.Items(ctx, "")
		if err != nil {
			return err
		}
		r.asked = map[string]bool{}
		for _, it := range items {
			if it.Status == "open" {
				r.asked[it.TargetID] = true
				r.asked[question(basic.String(it.Payload["property"]), store.List(it.Payload, "violations"))] = true
			}
		}
	}
	id, pid := store.Str(a, "id"), store.Str(a, "property_id")
	same := question(pid, basic.Anys(v))
	if r.asked[id] || r.asked[same] && OnlyKinds(basic.Anys(v)) {
		return nil
	}
	r.asked[id], r.asked[same] = true, true
	_, err := r.k.review.AddItem(ctx, Item{Kind: "violation", TargetID: id, Status: "open", Priority: 0.7,
		Confidence: store.Float(a, "confidence"), Payload: map[string]any{"violations": basic.Anys(v),
			"property": pid, "cause": "schema correction"}})
	return err
}

// doubtPrefix starts what speaks against a fact that is not about the schema, so no change of the schema settles it.
const doubtPrefix = "subject: "

// isDoubt tells whether an objection to a fact is such a doubt.
func isDoubt(v any) bool {
	return strings.HasPrefix(basic.String(v), doubtPrefix)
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
			out = append(out, basic.String(v))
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
		a, err := k.get(ctx, Assertions, id)
		if err != nil {
			return n, err
		}
		got, err := k.update(ctx, Assertions, expr.And(expr.Eq("id", id), expr.Eq("locked", false),
			expr.In("status", dedupeLive...)), rescored(a, conf[id]))
		if err != nil {
			return n, err
		}
		n += got
	}
	return n, nil
}

// rescored are the changes that give a fact a new confidence. A fact that does not say how sure its reader was gets
// the confidence it had until now as that, so that the next score starts from there and not from this one.
func rescored(a store.Row, conf float64) store.Row {
	vals := store.Row{"confidence": conf}
	if feats := store.MapCopy(a, "features"); a != nil && a["confidence"] != nil && feats[ReaderSure] == nil {
		feats[ReaderSure] = store.Float(a, "confidence")
		vals["features"] = feats
	}
	return vals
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

// LastSaid is when a source last said each of some facts: the latest day of the documents that state it. A fact without
// a document, or whose documents are not dated, has the time at which it was recorded.
func (k *Knowledge) LastSaid(ctx context.Context, ids []string) (map[string]string, error) {
	facts, err := k.rows(ctx, Assertions, expr.In("id", ids...))
	if err != nil {
		return nil, err
	}
	rows, err := k.rows(ctx, Evidence, expr.In("target_id", ids...))
	if err != nil {
		return nil, err
	}
	var need []string
	for _, e := range rows {
		need = append(need, store.Str(e, "doc_id"))
	}
	slices.Sort(need)
	docs, err := k.docs.Documents(ctx, slices.Compact(need))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range rows {
		id := store.Str(e, "target_id")
		if d, ok := docs[store.Str(e, "doc_id")]; ok {
			out[id] = max(out[id], cmp.Or(d.Start(), d.CreatedAt))
		}
	}
	for _, a := range facts {
		id := store.Str(a, "id")
		out[id] = cmp.Or(out[id], store.Str(a, "created_at"))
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

// What a person's yes to an agent's suggestion does to the graph. A suggested fact is written like any other fact, so
// it takes its place on the timeline, and is then settled on the person's word. A suggested correction replaces the
// wrong fact, and a suggested end closes it. A fact made this way has the origin "suggested" and names the agent and
// the suggestion in its features.

// originSuggested is the origin of a fact that an agent suggested and a person accepted.
const originSuggested = "suggested"

// Suggested names a suggestion and the agent that made it.
type Suggested struct {
	ID string
	By string
}

// reason is why the versions written for the suggestion exist.
func (s Suggested) reason() string {
	return "suggested by " + s.By
}

// mark adds the suggestion to a fact's features.
func (s Suggested) mark(features map[string]any) map[string]any {
	out := map[string]any{}
	maps.Copy(out, features)
	out["suggestion"], out["suggested_by"] = s.ID, s.By
	return out
}

// SuggestedFact is a fact to add on a person's word. Subject and Object describe an entity the graph may not have yet,
// and are nil when the fact names an entity by id.
type SuggestedFact struct {
	Fact    FactIn
	Subject *NewEntity
	Object  *NewEntity
}

// AddSuggested writes a suggested fact that the reviewer accepted, with the entities it needs, and returns its id.
func (k *Knowledge) AddSuggested(ctx context.Context, s Suggested, in SuggestedFact, reviewer string) (string, error) {
	ctx = k.acting(ctx, "human", reviewer, s.reason(), true)
	var id string
	err := k.st.InTx(ctx, func(ctx context.Context) error {
		f := in.Fact
		if err := k.needed(ctx, in, "human", reviewer, &f.SubjectID, &f.ObjectID); err != nil {
			return err
		}
		f.Origin, f.Locked, f.Confidence, f.Features = originSuggested, true, 1, s.mark(f.Features)
		var err error
		if id, err = k.WriteFact(ctx, f, WriteStats{}); err != nil {
			return err
		}
		return k.settle(ctx, id, f, reviewer)
	})
	return id, err
}

// Found is a fact that was written, with the entities it is about and what writing it did.
type Found struct {
	FactID, SubjectID, ObjectID string
	Stats                       WriteStats
}

// AddFound writes a fact that an agent read in a document, with the entities it needs, as the agent's own work: it
// counts at once, nobody has reviewed it, and it does not go against a locked fact.
func (k *Knowledge) AddFound(ctx context.Context, in SuggestedFact, author string) (Found, error) {
	ctx = k.acting(ctx, access.Agent, author, "add facts", true)
	var out Found
	err := k.st.InTx(ctx, func(ctx context.Context) error {
		f := in.Fact
		out = Found{SubjectID: f.SubjectID, ObjectID: f.ObjectID, Stats: WriteStats{}}
		if err := k.needed(ctx, in, access.Agent, author, &out.SubjectID, &out.ObjectID); err != nil {
			return err
		}
		f.SubjectID, f.ObjectID = out.SubjectID, out.ObjectID
		f.Origin, f.Author = access.Agent, author
		var err error
		out.FactID, err = k.WriteFact(ctx, f, out.Stats)
		return err
	})
	return out, err
}

// needed finds or adds the entities a fact describes and puts their ids where the fact names them.
func (k *Knowledge) needed(ctx context.Context, in SuggestedFact, origin, author string, subject,
	object *string) error {
	for _, e := range []struct {
		entity *NewEntity
		id     *string
	}{{in.Subject, subject}, {in.Object, object}} {
		if e.entity == nil {
			continue
		}
		n := *e.entity
		n.Origin, n.Author = origin, author
		var err error
		if *e.id, _, err = k.ResolveEntity(ctx, n); err != nil {
			return err
		}
	}
	return nil
}

// settle makes the fact a suggestion was written to live on the reviewer's word. The fact may be an older one that
// says the same: a rejected one is taken back, and one that had ended holds again. A fact whose period is over never
// replaces the value that holds now.
func (k *Knowledge) settle(ctx context.Context, id string, f FactIn, reviewer string) error {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	again := f.ValidTo == "" || f.ValidTo > bitemporal.Today()
	mine := store.Str(store.Map(a, "features"), "suggestion") == store.Str(f.Features, "suggestion")
	switch st := store.Str(a, "status"); {
	case st == "rejected":
		err = k.takeBack(ctx, a, f, reviewer)
	case st == "pending" && !again:
		_, err = k.update(ctx, Assertions, expr.Eq("id", id), store.Row{"status": "superseded"})
		err = cmp.Or(err, k.confirm(ctx, id, reviewer))
	case st == "pending":
		err = k.commit(ctx, a, reviewer)
	case st == "superseded" && !mine && again:
		return k.KeepHolding(ctx, id, f.ValidTo, reviewer, store.Str(f.Features, "suggested_by"))
	default:
		err = k.confirm(ctx, id, reviewer)
	}
	if err != nil {
		return err
	}
	return k.review.SupersedeOpen(ctx, id)
}

// takeBack commits a fact a person had rejected, with the period and evidence of the suggestion.
func (k *Knowledge) takeBack(ctx context.Context, a store.Row, f FactIn, reviewer string) error {
	id := store.Str(a, "id")
	if err := k.addMissing(ctx, id, f.Evidence); err != nil {
		return err
	}
	vals := store.Row{"origin": originSuggested, "features": f.Features, "valid_from": basic.NilIfBlank(f.ValidFrom),
		"valid_to": basic.NilIfBlank(f.ValidTo)}
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), vals); err != nil {
		return err
	}
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	return k.commit(ctx, a, reviewer)
}

// addMissing adds the evidence a fact does not have yet.
func (k *Knowledge) addMissing(ctx context.Context, id string, evidence []Span) error {
	have, err := k.EvidenceFor(ctx, id)
	if err != nil {
		return err
	}
	for _, sp := range evidence {
		if hasSpan(have, sp) {
			continue
		}
		if _, err := k.AddEvidence(ctx, "assertion", id, sp); err != nil {
			return err
		}
	}
	return nil
}

// confirm locks a fact as it stands and tags it ACCEPTED.
func (k *Knowledge) confirm(ctx context.Context, id, reviewer string) error {
	set := store.Row{"locked": true, "confidence": 1.0}
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), set); err != nil {
		return err
	}
	if err := k.review.SetTag(ctx, "fact", id, "ACCEPTED", reviewer); err != nil {
		return err
	}
	return k.logABox(ctx, map[string]any{"op": "approve", "id": id}, "human", reviewer)
}

// CorrectSuggested replaces a wrong fact by the correction an agent suggested, adds the evidence the agent gave and
// returns the new fact's id.
func (k *Knowledge) CorrectSuggested(ctx context.Context, s Suggested, id string, e FactEdit, evidence []Span,
	reviewer string) (string, error) {
	ctx = k.acting(ctx, "human", reviewer, s.reason(), true)
	var out string
	err := k.st.InTx(ctx, func(ctx context.Context) error {
		var err error
		if out, err = k.EditFact(ctx, id, e, reviewer, "wrong_value"); err != nil {
			return err
		}
		a, err := k.get(ctx, Assertions, out)
		if err != nil {
			return err
		}
		if err := k.addMissing(ctx, out, evidence); err != nil {
			return err
		}
		_, err = k.update(ctx, Assertions, expr.Eq("id", out), store.Row{"origin": originSuggested,
			"features": s.mark(store.Map(a, "features"))})
		return err
	})
	return out, err
}

// EndSuggested ends a fact on the day an agent says it stopped being true.
func (k *Knowledge) EndSuggested(ctx context.Context, s Suggested, id, endedOn, reviewer string) error {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	if a == nil {
		return fault.Missing(id)
	}
	if st := store.Str(a, "status"); st != "committed" && st != "pending" {
		return fault.Invalid("this fact is %s and no longer holds", st)
	}
	if vf := store.Str(a, "valid_from"); vf != "" && endedOn <= vf {
		return fault.Invalid("this fact starts on %s, so it cannot end on %s", vf, endedOn)
	}
	ctx = k.acting(ctx, "human", reviewer, s.reason(), true)
	return k.st.InTx(ctx, func(ctx context.Context) error {
		if store.Str(a, "status") == "pending" {
			if err := k.commit(ctx, a, reviewer); err != nil {
				return err
			}
			placed, err := k.get(ctx, Assertions, id)
			if err != nil {
				return err
			}
			if vt := store.Str(placed, "valid_to"); vt != "" && vt < endedOn {
				endedOn = vt
			}
		}
		if _, err := k.closeAt(ctx, id, endedOn, s.reason(), "", endPerson); err != nil {
			return err
		}
		if err := k.confirm(ctx, id, reviewer); err != nil {
			return err
		}
		return k.review.SupersedeOpen(ctx, id)
	})
}

// The derived-data side of deleting a source, which runs once a document is gone. Deleting is a statement on the
// transaction axis: from now on we no longer believe what only that document told us. Its mentions and evidence leave
// current belief, facts that lose their last evidence are retracted, facts that keep other evidence lose only that
// support, timelines a retracted fact had cut are joined again, and entities left with nothing are set aside as
// orphaned. What a person locked is never retracted: it gets a review item saying its source is gone. Purge also erases
// the words, see writing.go.

var explicitEnd = []string{"until", "from_to", "ended"}

// hasExplicitEnd tells whether a fact's own wording gave its end.
func hasExplicitEnd(a store.Row) bool {
	rule := store.Str(store.Map(store.Map(a, "features"), "temporal"), "rule")
	for _, e := range explicitEnd {
		if strings.Contains(rule, e) {
			return true
		}
	}
	return false
}

// Removal is what removing sources did to the derived data.
type Removal struct {
	Evidence          int `json:"evidence"`
	Mentions          int `json:"mentions"`
	FactsRetracted    int `json:"facts_retracted"`
	FactsKept         int `json:"facts_kept"`
	FactsFlagged      int `json:"facts_flagged"`
	EntitiesOrphaned  int `json:"entities_orphaned"`
	TimelinesRejoined int `json:"timelines_rejoined"`
	Reopened          int `json:"reopened"`
	PurgedVersions    int `json:"purged_versions,omitempty"`
}

// SourcesRemoved settles the deletion of documents (every revision of one source): it
// removes their mentions and evidence and settles the facts and entities that depended on them, in one transaction
// time. With purge, the words of the documents are also erased from everything that was made of them (PurgeText).
func (k *Knowledge) SourcesRemoved(ctx context.Context, docIDs []string, sourceRef, kind, author string, purge bool) (
	_ *Removal, err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "sources_removed")
	defer func() { done(err) }()
	out := &Removal{}
	if len(docIDs) == 0 {
		return out, nil
	}
	ctx = k.acting(ctx, kind, author, fmt.Sprintf("source %s deleted", sourceRef), true)
	err = k.st.InTx(ctx, func(ctx context.Context) error {
		return k.removeSources(ctx, docIDs, sourceRef, kind, author, out)
	})
	if err != nil || !purge {
		return out, err
	}
	out.PurgedVersions, err = k.PurgeText(ctx, docIDs)
	return out, err
}

// removeSources does the work of SourcesRemoved inside one database transaction.
func (k *Knowledge) removeSources(ctx context.Context, docIDs []string, sourceRef, kind, author string,
	out *Removal) error {
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	ev, err := k.rows(ctx, Evidence, expr.In("doc_id", docIDs...))
	if err != nil {
		return err
	}
	targets, ents := map[string]bool{}, map[string]bool{}
	for _, e := range ev {
		targets[store.Str(e, "target_id")] = true
	}
	men, err := k.rows(ctx, Mentions, expr.In("doc_id", docIDs...))
	if err != nil {
		return err
	}
	for _, m := range men {
		if id := store.Str(m, "entity_id"); id != "" {
			ents[id] = true
		}
	}
	if out.Evidence, err = k.st.Delete(k.ctx(ctx), Evidence, expr.In("doc_id", docIDs...)); err != nil {
		return err
	}
	if out.Mentions, err = k.st.Delete(k.ctx(ctx), Mentions, expr.In("doc_id", docIDs...)); err != nil {
		return err
	}
	c := newCascade(k, o, sourceRef, kind, author, out)
	c.ents = ents
	for _, aid := range basic.SortedKeys(targets) {
		if err := c.fact(ctx, aid); err != nil {
			return err
		}
	}
	return c.finish(ctx)
}

// cascade settles the facts of sources that went or no longer hold.
type cascade struct {
	k         *Knowledge
	o         Ontology
	sourceRef string
	why       string
	kind      string
	author    string
	out       *Removal
	ents      map[string]bool
	timelines map[[2]string][]store.Row
	dates     map[string]string
	removed   []string
}

// newCascade starts one for a source, on behalf of whoever changed it.
func newCascade(k *Knowledge, o Ontology, sourceRef, kind, author string, out *Removal) *cascade {
	return &cascade{k: k, o: o, sourceRef: sourceRef, why: "source deleted", kind: kind, author: author, out: out,
		ents: map[string]bool{}, timelines: map[[2]string][]store.Row{}, dates: map[string]string{}}
}

// functional tells whether a fact is an asserted value of a single-valued property.
func (c *cascade) functional(a store.Row) bool {
	p, ok := c.o.Property(store.Str(a, "property_id"))
	return ok && p.Cardinality == "one" && store.Str(a, "assertion_status") == "asserted"
}

// moved remembers a value of a single-valued property as it was before it left its place on the timeline.
func (c *cascade) moved(a store.Row) {
	if !c.functional(a) {
		return
	}
	key := [2]string{store.Str(a, "subject_id"), store.Str(a, "property_id")}
	c.timelines[key] = append(c.timelines[key], store.Copy(a))
}

// fact settles one fact that lost evidence.
func (c *cascade) fact(ctx context.Context, aid string) error {
	a, err := c.k.get(ctx, Assertions, aid)
	if err != nil || a == nil || slices.Contains([]string{"retracted", "rejected", "merged"}, store.Str(a, "status")) {
		return err
	}
	left, err := c.k.EvidenceFor(ctx, aid)
	if err != nil {
		return err
	}
	for _, x := range []string{store.Str(a, "subject_id"), store.Str(a, "object_id")} {
		if x != "" {
			c.ents[x] = true
		}
	}
	switch {
	case len(left) > 0:
		if err := c.keep(ctx, a, left); err != nil || !follows(a) {
			return err
		}
		return c.refit(ctx, aid)
	case store.Bool(a, "locked") || store.Str(a, "origin") == "human":
		return c.flag(ctx, aid, a, "the only source of this fact was deleted")
	}
	return c.retract(ctx, a)
}

// flag asks a person about a fact that a person stands behind and that has no source left.
func (c *cascade) flag(ctx context.Context, id string, a store.Row, note string) error {
	c.out.FactsFlagged++
	_, err := c.k.review.AddItem(ctx, Item{Kind: "orphaned", TargetID: id, Status: "open",
		Confidence: store.Float(a, "confidence"), Priority: 0.9, Payload: map[string]any{"note": note,
			"source_ref": c.sourceRef}})
	return err
}

// keep lowers a fact's support and, when its start was the day of the deleted source, moves it to the earliest
// source that is left.
func (c *cascade) keep(ctx context.Context, a store.Row, left []store.Row) error {
	feats := store.MapCopy(a, "features")
	feats["support"] = len(left)
	vals := store.Row{"features": feats}
	vf, vt := store.Str(a, "valid_from"), store.Str(a, "valid_to")
	if !store.Bool(a, "locked") && !basic.Present(store.Map(a, "features")["temporal"]) && vf != "" {
		first, all, err := c.earliest(ctx, left)
		if err != nil {
			return err
		}
		if all && first > vf && (vt == "" || first < vt) {
			vals["valid_from"] = first
			c.moved(a)
		}
	}
	c.out.FactsKept++
	_, err := c.k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")), vals)
	return err
}

// earliest is the earliest day of the documents of some evidence, and whether every one of them has a day.
func (c *cascade) earliest(ctx context.Context, evs []store.Row) (string, bool, error) {
	var need []string
	for _, e := range evs {
		if _, ok := c.dates[store.Str(e, "doc_id")]; !ok {
			need = append(need, store.Str(e, "doc_id"))
		}
	}
	if len(need) > 0 {
		docs, err := c.k.docs.Documents(ctx, need)
		if err != nil {
			return "", false, err
		}
		for _, id := range need {
			c.dates[id] = docs[id].Date
		}
	}
	first, all := "", true
	for _, e := range evs {
		d := c.dates[store.Str(e, "doc_id")]
		all = all && d != ""
		if first == "" || (d != "" && d < first) {
			first = d
		}
	}
	return first, all, nil
}

// retract takes an agent's fact out of current belief.
func (c *cascade) retract(ctx context.Context, a store.Row) error {
	aid := store.Str(a, "id")
	if _, err := c.k.update(ctx, Assertions, expr.Eq("id", aid), store.Row{"status": "retracted"}); err != nil {
		return err
	}
	if err := c.k.review.SupersedeOpen(ctx, aid); err != nil {
		return err
	}
	op := map[string]any{"op": "retract", "id": aid, "reason": c.why, "source_ref": c.sourceRef}
	if err := c.k.logABox(ctx, op, c.kind, c.author); err != nil {
		return err
	}
	c.removed = append(c.removed, aid)
	c.moved(a)
	return c.k.settleDenied(ctx, a)
}

// finish rejoins timelines, reopens what a removed fact had closed and sets orphaned entities aside.
func (c *cascade) finish(ctx context.Context) error {
	c.out.FactsRetracted = len(c.removed)
	keys := make([][2]string, 0, len(c.timelines))
	for t := range c.timelines {
		keys = append(keys, t)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i][0] < keys[j][0] || (keys[i][0] == keys[j][0] && keys[i][1] < keys[j][1])
	})
	for _, t := range keys {
		n, err := c.k.retime(ctx, t[0], t[1], c.timelines[t]...)
		if err != nil {
			return err
		}
		c.out.TimelinesRejoined += n
	}
	n, err := c.k.OnFactsRemoved(ctx, c.removed, "cascade")
	if err != nil {
		return err
	}
	c.out.Reopened = n
	for _, eid := range basic.SortedKeys(c.ents) {
		if err := c.orphan(ctx, eid); err != nil {
			return err
		}
	}
	return nil
}

// orphan sets aside an agent's entity that has no mention and no live fact left.
func (c *cascade) orphan(ctx context.Context, eid string) error {
	e, err := c.k.get(ctx, Entities, eid)
	if err != nil || e == nil || !IsPresent(e) || store.Bool(e, "locked") ||
		store.Str(e, "origin") != "agent" {
		return err
	}
	nm, err := c.k.st.Count(ctx, Mentions, expr.Eq("entity_id", eid))
	if err != nil || nm > 0 {
		return err
	}
	nf, err := c.k.st.Count(ctx, Assertions, expr.And(expr.Or(expr.Eq("subject_id", eid), expr.Eq("object_id", eid)),
		expr.In("status", "committed", "pending", "superseded")))
	if err != nil || nf > 0 {
		return err
	}
	c.out.EntitiesOrphaned++
	_, err = c.k.update(ctx, Entities, expr.Eq("id", eid), store.Row{"status": Orphaned})
	return err
}

// SetValidity is a person stating when a fact held. The fact is locked, so no later run moves the interval, and
// the timeline of a single-valued property is re-derived around it.
func (k *Knowledge) SetValidity(ctx context.Context, id, validFrom, validTo, reviewer, reason string) (store.Row,
	error) {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, fault.Missing(id)
	}
	if err := Yields(ctx, a); err != nil {
		return nil, err
	}
	vf, err := bitemporal.NormTime(validFrom)
	if err != nil {
		return nil, fault.Invalid("%v", err)
	}
	vt, err := bitemporal.NormTime(validTo)
	if err != nil {
		return nil, fault.Invalid("%v", err)
	}
	if vf != "" && vt != "" && vf >= vt {
		return nil, fault.Invalid("valid_from must be before valid_to")
	}
	why := reason
	if why == "" {
		why = "valid interval set by hand"
	}
	ctx = k.acting(ctx, "human", reviewer, why, true)
	if err := k.st.InTx(ctx, func(ctx context.Context) error {
		return k.setValidity(ctx, a, vf, vt, reviewer, reason)
	}); err != nil {
		return nil, err
	}
	return k.get(ctx, Assertions, id)
}

// setValidity writes a person's interval and re-derives the timeline around it.
func (k *Knowledge) setValidity(ctx context.Context, a store.Row, vf, vt, reviewer, reason string) error {
	id := store.Str(a, "id")
	source := ""
	if vt != "" {
		source = endPerson
	}
	vals := store.Row{"valid_from": basic.NilIfBlank(vf), "valid_to": basic.NilIfBlank(vt),
		"locked":   !access.ByAgent(ctx),
		"features": stampEnd(store.Map(a, "features"), source, "")}
	if st := store.Str(a, "status"); st == "committed" || st == "superseded" {
		vals["status"] = statusAt(vt)
	}
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), vals); err != nil {
		return err
	}
	if err := k.review.SetTag(ctx, "fact", id, "REVIEWED", reviewer); err != nil {
		return err
	}
	op := map[string]any{"op": "set_validity", "id": id, "valid_from": basic.NilIfBlank(vf),
		"valid_to": basic.NilIfBlank(vt),
		"reason":   reason}
	if err := k.logABox(ctx, op, "human", reviewer); err != nil {
		return err
	}
	return k.settleEnds(ctx, a)
}

// What a purge of deleted sources erases on top of deleting them: their words, wherever the graph repeats them, in the
// rows as they are and in every version of them. The rows and versions stay, so counts and periods still add up. Names
// of entities stay, and so does what a person wrote or confirmed. None of it can be undone.

// erased stands where words were.
const erased = "[purged]"

// quoting are the fields of evidence and mentions that hold words of the document.
var quoting = []string{"quote", "context", "text", "speaker"}

// PurgeText erases the words of deleted sources and returns how many versions lost some. It may be told twice.
func (k *Knowledge) PurgeText(ctx context.Context, docIDs []string) (_ int, err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "purge")
	defer func() { done(err) }()
	facts, quotes, err := k.readFrom(ctx, docIDs)
	if err != nil {
		return 0, err
	}
	if err := k.review.PurgeQuotes(ctx, docIDs, basic.SortedKeys(facts), basic.SortedKeys(quotes)); err != nil {
		return 0, err
	}
	bare, err := k.onlyFrom(ctx, facts, docIDs)
	if err != nil {
		return 0, err
	}
	if err := k.eraseLog(ctx, bare); err != nil {
		return 0, err
	}
	if err := k.purgeReports(ctx, facts); err != nil {
		return 0, err
	}
	summaries, err := k.summariesOf(ctx, docIDs)
	if err != nil {
		return 0, err
	}
	erase := func(kind string, data map[string]any) store.Row {
		switch kind {
		case Assertions.Name:
			return eraseFact(data, bare[store.Str(data, "id")])
		case FactLinks.Name:
			return eraseLink(data)
		case EntitySummaries.Name:
			return eraseSummary(data, docIDs)
		}
		return eraseQuote(data)
	}
	ids := basic.SortedKeys(facts)
	where := []expr.Expr{expr.And(expr.In("kind", Evidence.Name, Mentions.Name),
		expr.InField("data", "doc_id", docIDs...))}
	for _, x := range []struct {
		t   *store.Table
		col string
		ids []string
	}{{Assertions, "id", ids}, {FactLinks, "a_id", ids}, {EntitySummaries, "id", summaries}} {
		if len(x.ids) == 0 {
			continue
		}
		if err := k.eraseRows(ctx, x.t, expr.In(x.col, x.ids...), erase); err != nil {
			return 0, err
		}
		where = append(where, expr.And(expr.Eq("kind", x.t.Name), expr.InField("data", x.col, x.ids...)))
	}
	return k.st.Redact(ctx, expr.Or(where...), func(kind string, data map[string]any) (map[string]any, []string) {
		for col, v := range erase(kind, data) {
			data[col] = v
		}
		return data, nil
	})
}

// eraseRows sets what erase returns for each row as it is now.
func (k *Knowledge) eraseRows(ctx context.Context, t *store.Table, where expr.Expr,
	erase func(kind string, data map[string]any) store.Row) error {
	rows, err := k.rows(ctx, t, where)
	if err != nil {
		return err
	}
	for _, r := range rows {
		vals := erase(t.Name, r)
		if len(vals) == 0 {
			continue
		}
		if _, err := k.update(ctx, t, expr.Eq("id", store.Str(r, "id")), vals); err != nil {
			return err
		}
	}
	return nil
}

// readFrom lists the facts that were ever read from some documents, and the quotes they were read from.
func (k *Knowledge) readFrom(ctx context.Context, docIDs []string) (facts, quotes map[string]bool, err error) {
	vs, err := k.st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Eq("kind", Evidence.Name),
		expr.InField("data", "doc_id", docIDs...))})
	facts, quotes = map[string]bool{}, map[string]bool{}
	for _, v := range vs {
		d := store.Map(v, "data")
		if store.Str(d, "target_kind") == "assertion" {
			facts[store.Str(d, "target_id")] = true
		}
		if q := store.Str(d, "quote"); q != "" && q != erased {
			quotes[q] = true
		}
	}
	return facts, quotes, err
}

// onlyFrom are the facts with a value that never had another source than some documents and that no person stands
// behind.
func (k *Knowledge) onlyFrom(ctx context.Context, facts map[string]bool, docIDs []string) (map[string]bool,
	error) {
	if len(facts) == 0 {
		return nil, nil
	}
	ids := basic.SortedKeys(facts)
	rows, err := k.rows(ctx, Assertions, expr.In("id", ids...))
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, a := range rows {
		theirs := store.Str(a, "origin") == "human" || store.Bool(a, "locked") && store.Str(a, "status") != "rejected"
		if store.Str(a, "object_id") == "" && !theirs {
			out[store.Str(a, "id")] = true
		}
	}
	vs, err := k.st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Eq("kind", Evidence.Name),
		expr.InField("data", "target_id", ids...))})
	for _, v := range vs {
		if d := store.Map(v, "data"); !slices.Contains(docIDs, store.Str(d, "doc_id")) {
			delete(out, store.Str(d, "target_id"))
		}
	}
	return out, err
}

// summariesOf lists the summaries that ever quoted some documents.
func (k *Knowledge) summariesOf(ctx context.Context, docIDs []string) ([]string, error) {
	vs, err := k.st.RawRows(ctx, store.Versions, store.Query{Where: expr.Eq("kind", EntitySummaries.Name)})
	out := map[string]bool{}
	for _, v := range vs {
		if d := store.Map(v, "data"); eraseSummary(d, docIDs) != nil {
			out[store.Str(d, "id")] = true
		}
	}
	return basic.SortedKeys(out), err
}

// eraseLog takes the values of facts out of the log of what was asserted.
func (k *Knowledge) eraseLog(ctx context.Context, facts map[string]bool) error {
	if len(facts) == 0 {
		return nil
	}
	rows, err := k.rows(ctx, Oplog, expr.InField("op", "id", basic.SortedKeys(facts)...))
	if err != nil {
		return err
	}
	for _, r := range rows {
		op := store.MapCopy(r, "op")
		if !facts[store.Str(op, "id")] || !basic.Present(op["o"]) {
			continue
		}
		op["o"] = erased
		if _, err := k.update(ctx, Oplog, expr.Eq("seq", r["seq"]), store.Row{"op": op}); err != nil {
			return err
		}
	}
	return nil
}

// eraseQuote takes the words out of a piece of evidence or a mention.
func eraseQuote(data map[string]any) store.Row {
	out := store.Row{}
	for _, col := range quoting {
		if v := data[col]; v != nil && v != "" {
			out[col] = erased
		}
	}
	return out
}

// eraseFact takes the sentence and the words for the time out of a fact, which may be those of any of its sources, and
// its value too when no other source gives it.
func eraseFact(data map[string]any, bare bool) store.Row {
	out, feats := store.Row{}, store.MapCopy(data, "features")
	_, said := feats["sentence"]
	delete(feats, "sentence")
	if when := store.MapCopy(feats, "temporal"); basic.Present(when["phrase"]) {
		delete(when, "phrase")
		feats["temporal"], said = when, true
	}
	if said {
		out["features"] = feats
	}
	if bare && basic.Present(data["value"]) {
		out["value"], out["value_norm"] = erased, erased
	}
	return out
}

// eraseLink takes the wording out of a link that says why a fact ended.
func eraseLink(data map[string]any) store.Row {
	if store.Str(data, "reason") != "replacement" {
		return nil
	}
	return store.Row{"detail": erased}
}

// Unquoted is the payload of a review item without the words it repeats: its quote, and the wording that says a value
// was replaced.
func Unquoted(payload map[string]any) map[string]any {
	out := maps.Clone(payload)
	if store.Str(out, "quote") != "" {
		out["quote"] = erased
	}
	if store.Str(out, "reason") == "replacement" {
		out["detail"] = erased
	}
	return out
}

// RaisedBy tells whether the question of a review item is about two facts and one of some facts raised it.
func RaisedBy(payload map[string]any, facts []string) bool {
	pair := store.Strings(payload, "pair")
	return len(pair) == 2 && slices.Contains(facts, pair[0])
}

// eraseSummary takes the text out of a summary that quotes one of the documents, unless a person wrote it. It has no
// hash any more, so the next pass writes it again from the facts that are left.
func eraseSummary(data map[string]any, docIDs []string) store.Row {
	for _, x := range store.List(data, "sentences") {
		sentence, _ := x.(map[string]any)
		for _, y := range store.List(sentence, "quotes") {
			if quote, _ := y.(map[string]any); slices.Contains(docIDs, store.Str(quote, "doc_id")) {
				return store.Row{"text": erased, "sentences": []any{}, "source_hash": "", "stale": true}
			}
		}
	}
	return nil
}

// What a change that brings facts and entities back must leave out: those whose sources were deleted in the meantime.
// The deletion passed over them, because they were not live then.

// Sourceless are the facts among some that had sources, lost all of them, and that no person stands behind.
func (k *Knowledge) Sourceless(ctx context.Context, ids []string) (map[string]bool, error) {
	out, err := k.everNamed(ctx, Evidence, "target_id", ids)
	if err != nil || len(out) == 0 {
		return out, err
	}
	left, err := k.rows(ctx, Evidence, expr.In("target_id", ids...))
	if err != nil {
		return nil, err
	}
	for _, e := range left {
		delete(out, store.Str(e, "target_id"))
	}
	theirs, err := k.rows(ctx, Assertions, expr.And(expr.In("id", ids...),
		expr.Or(expr.Eq("locked", true), expr.Eq("origin", "human"))))
	for _, a := range theirs {
		delete(out, store.Str(a, "id"))
	}
	return out, err
}

// SetAside sets aside those of some entities that lost their mentions or facts with a deleted source and have none
// left, as the deletion does for the entities that are live then.
func (k *Knowledge) SetAside(ctx context.Context, ids []string) error {
	lost, err := k.everNamed(ctx, Mentions, "entity_id", ids)
	if err != nil {
		return err
	}
	facts, err := k.rows(ctx, Assertions, expr.And(expr.Eq("status", "retracted"),
		expr.Or(expr.In("subject_id", ids...), expr.In("object_id", ids...))))
	if err != nil {
		return err
	}
	of := make([]string, len(facts))
	for i, a := range facts {
		of[i] = store.Str(a, "id")
	}
	gone, err := k.Sourceless(ctx, of)
	if err != nil {
		return err
	}
	for _, a := range facts {
		if gone[store.Str(a, "id")] {
			lost[store.Str(a, "subject_id")], lost[store.Str(a, "object_id")] = true, true
		}
	}
	c := newCascade(k, nil, "", "", "", &Removal{})
	for _, id := range ids {
		if !lost[id] {
			continue
		}
		if err := c.orphan(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// everNamed are the ids among some that a row of a table ever had in a column.
func (k *Knowledge) everNamed(ctx context.Context, t *store.Table, col string, ids []string) (map[string]bool,
	error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	vs, err := k.st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Eq("kind", t.Name),
		expr.InField("data", col, ids...))})
	for _, v := range vs {
		out[store.Str(store.Map(v, "data"), col)] = true
	}
	return out, err
}

// What a source document means to the facts read from it: how many it gave, and what becomes of its quotes when the
// source gets a new revision. What becomes of them when it is deleted is in writing.go.

// Yield says how many facts and entities a document gave.
func (k *Knowledge) Yield(ctx context.Context, docID string) (facts, entities int, err error) {
	f, err := k.st.Distinct(ctx, Evidence, expr.And(expr.Eq("doc_id", docID), expr.Eq("target_kind", "assertion")),
		"target_id")
	if err != nil {
		return 0, 0, err
	}
	e, err := k.st.Distinct(ctx, Mentions, expr.Eq("doc_id", docID), "entity_id")
	return len(f), len(e), err
}

// Told tells which of some documents gave a fact or an entity.
func (k *Knowledge) Told(ctx context.Context, docIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, table := range []*store.Table{Evidence, Mentions} {
		got, err := k.st.Distinct(ctx, table, expr.In("doc_id", docIDs...), "doc_id")
		if err != nil {
			return nil, err
		}
		for v := range got {
			id, _ := v.(string)
			out[id] = true
		}
	}
	return out, nil
}

// SourceRevised moves the evidence of an older text to the new one where the quote survives. A fact that lost its
// quote goes to review and is never deleted.
func (k *Knowledge) SourceRevised(ctx context.Context, oldDoc string, d *Document) error {
	evs, err := k.rows(ctx, Evidence, expr.Eq("doc_id", oldDoc))
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if err := k.requote(ctx, ev, d); err != nil {
			return err
		}
	}
	return nil
}

// requote points one piece of evidence at the new text, or queues its fact for review. A fact from a field of a record
// is settled when the new text of the record is written (WriteRecord).
func (k *Knowledge) requote(ctx context.Context, ev store.Row, d *Document) error {
	q := store.Str(ev, "quote")
	if start := documents.Find(d.Body, q); start >= 0 {
		_, err := k.update(ctx, Evidence, expr.Eq("id", store.Str(ev, "id")), store.Row{"doc_id": d.ID,
			"revision": d.Revision, "start": start, "end": start + len([]rune(q))})
		return err
	}
	if store.Str(ev, "target_kind") != "assertion" {
		return nil
	}
	a, err := k.get(ctx, Assertions, store.Str(ev, "target_id"))
	if err != nil || store.Map(a, "features")[RecordFeature] != nil {
		return err
	}
	items, err := k.review.Items(ctx, "")
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.TargetID == store.Str(ev, "target_id") && it.Status == "open" {
			return nil
		}
	}
	_, err = k.review.AddItem(ctx, Item{Kind: "revalidate", TargetID: store.Str(ev, "target_id"), Status: "open",
		Priority: 0.6, Payload: map[string]any{"reason": "source revision no longer contains the quote", "quote": q,
			"doc_id": d.ID}})
	return err
}

// What the taxonomies domain writes: an entity stands for a subject, and follows it when it is called something else,
// moves in the tree or gets other documents. People's own changes stay.

// Call gives an entity another name and other names beside it, unless a person decided about it.
func (k *Knowledge) Call(ctx context.Context, id, name string, others []string, author string) error {
	e, err := k.get(ctx, Entities, id)
	if err != nil || e == nil || store.Bool(e, "locked") {
		return err
	}
	if store.Str(e, "name") == name && slices.Equal(store.Strings(e, "aliases"), others) {
		return nil
	}
	aliases := make([]any, len(others))
	for i, o := range others {
		aliases[i] = o
	}
	ctx = k.acting(ctx, access.Agent, author, "subject renamed", true)
	return k.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := k.update(ctx, Entities, expr.Eq("id", id), store.Row{"name": name,
			"norm": textutil.NormName(name), "aliases": aliases}); err != nil {
			return err
		}
		return k.logABox(ctx, map[string]any{"op": "rename_entity", "id": id, "from": e["name"], "to": name},
			access.Agent, author)
	})
}

// MentionOnly takes back the mentions of an entity in all but some documents.
func (k *Knowledge) MentionOnly(ctx context.Context, entity string, docs []string, author string) error {
	where := expr.Eq("entity_id", entity)
	if len(docs) > 0 {
		where = expr.And(where, expr.Not(expr.In("doc_id", docs...)))
	}
	n, err := k.st.Count(ctx, Mentions, where)
	if err != nil || n == 0 {
		return err
	}
	_, err = k.st.Delete(k.ctx(k.acting(ctx, access.Agent, author, "documents of a subject", true)), Mentions, where)
	return err
}

// LinkOnly takes back the links of an entity by a property to all but one other entity, those that argus wrote.
func (k *Knowledge) LinkOnly(ctx context.Context, entity, property, to, author string) error {
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	ctx = k.acting(ctx, access.Agent, author, "subject moved", true)
	return k.st.InTx(ctx, func(ctx context.Context) error {
		facts, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", entity), expr.Eq("property_id", property),
			expr.Ne("object_id", to), expr.In("status", "committed", "pending", "superseded")))
		if err != nil {
			return err
		}
		c := newCascade(k, o, "", access.Agent, author, &Removal{})
		c.why = "subject moved"
		for _, a := range facts {
			if store.Str(store.Map(a, "features"), ClusterFeature) == "" || store.Bool(a, "locked") ||
				store.Str(a, "origin") != access.Agent {
				continue
			}
			if err := c.retract(ctx, a); err != nil {
				return err
			}
		}
		c.ents = map[string]bool{}
		return c.finish(ctx)
	})
}
