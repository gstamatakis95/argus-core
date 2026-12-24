// The derived-data side of deleting a source, which runs once a document is gone. Deleting is a statement on the
// transaction axis: from now on we no longer believe what only that document told us. Its mentions and evidence leave
// current belief, facts that lose their last evidence are retracted, facts that keep other evidence lose only that
// support, timelines a retracted fact had cut are joined again, and entities left with nothing are set aside as
// orphaned. What a person locked is never retracted: it gets a review item saying its source is gone. Purge also erases
// the words from the version log.

package knowledge

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/access"
)

var explicitEnd = []string{"until", "from_to", "ended"}

// Retime re-derives where each value of a single-valued property ends after its timeline lost or gained a member:
// an agent's value ends where the next one starts. An end that was stated, denied or set by hand stays as it is. It
// returns how many moved.
func (k *Knowledge) Retime(ctx context.Context, subjectID, propertyID string) (int, error) {
	return k.retime(ctx, subjectID, propertyID, nil)
}

// retime does the work of Retime. former holds the starts that values had before they moved or were removed, which an
// end written before sources were recorded may still follow.
func (k *Knowledge) retime(ctx context.Context, subjectID, propertyID string, former map[string]bool) (int, error) {
	rows, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", subjectID), expr.Eq("property_id", propertyID),
		expr.In("status", "committed", "superseded")))
	if err != nil {
		return 0, err
	}
	var facts []store.Row
	starts := map[string]bool{}
	for s := range former {
		starts[s] = true
	}
	for _, a := range rows {
		if store.Str(a, "assertion_status") == "asserted" && store.Str(a, "valid_from") != "" {
			facts = append(facts, a)
			starts[store.Str(a, "valid_from")] = true
		}
	}
	sort.SliceStable(facts, func(i, j int) bool {
		return store.Str(facts[i], "valid_from") < store.Str(facts[j], "valid_from")
	})
	n := 0
	for i, a := range facts {
		if store.Bool(a, "locked") || !derivedEnd(a, starts) {
			continue
		}
		end, feats := timelineEnd(a, facts[i+1:])
		if end == store.Str(a, "valid_to") {
			continue
		}
		if _, err := k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")), store.Row{"valid_to": nullable(end),
			"status": statusAt(end), "features": feats}); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// timelineEnd is where a value ends given the values after it, with its features: at the start of the next one, or at
// the end it has on purpose when that comes first.
func timelineEnd(a store.Row, after []store.Row) (string, map[string]any) {
	nxt, kept := "", keptEnd(a)
	for _, b := range after {
		if store.Str(b, "valid_from") > store.Str(a, "valid_from") {
			nxt = store.Str(b, "valid_from")
			break
		}
	}
	switch {
	case kept != "" && (nxt == "" || kept <= nxt):
		return kept, stampEnd(store.Map(a, "features"), endStated, "")
	case nxt == "":
		return "", stampEnd(store.Map(a, "features"), "", "")
	}
	return nxt, stampEnd(store.Map(a, "features"), endNext, kept)
}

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
// time. With purge, the words of those rows are also erased from the version log.
func (k *Knowledge) SourcesRemoved(ctx context.Context, docIDs []string, sourceRef, kind, author string,
	purge bool) (*Removal, error) {
	out := &Removal{}
	if len(docIDs) == 0 {
		return out, nil
	}
	ctx = k.acting(ctx, kind, author, fmt.Sprintf("source %s deleted", sourceRef), true)
	err := k.st.InTx(ctx, func(ctx context.Context) error {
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
	for _, aid := range sortedStrings(targets) {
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
	timelines map[[2]string]map[string]bool
	dates     map[string]string
	removed   []string
}

// newCascade starts one for a source, on behalf of whoever changed it.
func newCascade(k *Knowledge, o Ontology, sourceRef, kind, author string, out *Removal) *cascade {
	return &cascade{k: k, o: o, sourceRef: sourceRef, why: "source deleted", kind: kind, author: author, out: out,
		ents: map[string]bool{}, timelines: map[[2]string]map[string]bool{}, dates: map[string]string{}}
}

// functional tells whether a fact is an asserted value of a single-valued property.
func (c *cascade) functional(a store.Row) bool {
	p, ok := c.o.Property(store.Str(a, "property_id"))
	return ok && p.Cardinality == "one" && store.Str(a, "assertion_status") == "asserted"
}

// moved remembers that a value of a single-valued property left its place on the timeline.
func (c *cascade) moved(a store.Row) {
	if !c.functional(a) {
		return
	}
	key := [2]string{store.Str(a, "subject_id"), store.Str(a, "property_id")}
	if c.timelines[key] == nil {
		c.timelines[key] = map[string]bool{}
	}
	c.timelines[key][store.Str(a, "valid_from")] = true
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
	if !store.Bool(a, "locked") && !loose.Present(store.Map(a, "features")["temporal"]) && vf != "" {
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
	return c.k.undeny(ctx, a)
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
		n, err := c.k.retime(ctx, t[0], t[1], c.timelines[t])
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
	for _, eid := range sortedStrings(c.ents) {
		if err := c.orphan(ctx, eid); err != nil {
			return err
		}
	}
	return nil
}

// orphan sets aside an agent's entity that has no mention and no live fact left.
func (c *cascade) orphan(ctx context.Context, eid string) error {
	e, err := c.k.get(ctx, Entities, eid)
	if err != nil || e == nil || store.Str(e, "status") != "active" || store.Bool(e, "locked") ||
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
	_, err = c.k.update(ctx, Entities, expr.Eq("id", eid), store.Row{"status": "orphaned"})
	return err
}

var purged = map[string]bool{"quote": true, "context": true, "text": true, "title": true, "token": true,
	"label": true, "speaker": true, "heading": true}

// PurgeText erases the stored words of deleted sources from the version log of mentions and evidence: the
// versions stay, with their text replaced by a marker. It cannot be undone.
func (k *Knowledge) PurgeText(ctx context.Context, docIDs []string) (int, error) {
	where := expr.And(expr.In("kind", "evidence", "mentions"), expr.InField("data", "doc_id", docIDs...))
	return k.st.Redact(ctx, where, func(_ string, data map[string]any) (map[string]any, []string) {
		for key, val := range data {
			if purged[key] && val != nil && val != "" {
				data[key] = "[purged]"
			}
		}
		return data, nil
	})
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
		return nil, notFound(id)
	}
	if err := Yields(ctx, a); err != nil {
		return nil, err
	}
	vf, err := bitemporal.NormTime(validFrom)
	if err != nil {
		return nil, invalid("%v", err)
	}
	vt, err := bitemporal.NormTime(validTo)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if vf != "" && vt != "" && vf >= vt {
		return nil, invalid("valid_from must be before valid_to")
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
	vals := store.Row{"valid_from": nullable(vf), "valid_to": nullable(vt), "locked": !access.ByAgent(ctx),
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
	op := map[string]any{"op": "set_validity", "id": id, "valid_from": nullable(vf), "valid_to": nullable(vt),
		"reason": reason}
	if err := k.logABox(ctx, op, "human", reviewer); err != nil {
		return err
	}
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	if p, ok := o.Property(store.Str(a, "property_id")); ok && p.Cardinality == "one" &&
		store.Str(a, "assertion_status") == "asserted" {
		_, err = k.retime(ctx, store.Str(a, "subject_id"), store.Str(a, "property_id"),
			map[string]bool{store.Str(a, "valid_from"): true})
	}
	return err
}
