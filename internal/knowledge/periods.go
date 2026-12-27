// Facts whose sources hold for a limited time. A document can state from when and until when it holds, and another one
// can end it or take it back (ports/documents, Period). A fact holds as long as one of its sources says so: each piece
// of evidence gives a stretch, from the start its quote states or else that of the document, until the document's
// period ends, and the fact covers those stretches together. Where they leave a gap there is one fact for each side of
// it. A fact none of whose sources holds is retracted, and it comes back when one of them does again.
//
// Facts from documents without a period never come through here and keep their times as they were written. What a
// person locked is never moved.

package knowledge

import (
	"cmp"
	"context"
	"slices"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/documents"
)

// The features of a fact that follows the periods of its sources.
const (
	featPeriod = "follows_period" // its times are worked out from its evidence
	featLapsed = "lapsed"         // the status it had when the last source that says so stopped holding
)

// stretch is the time one piece of evidence gives a fact.
type stretch struct {
	from, to string // until the document's period ends
	stated   string // the end that the quote itself states
	ev       store.Row
}

// stretchOf is the stretch that a statement of a document gives, false when the document never held or was ended
// before the statement would have begun. A statement about a time after the document's own end is not cut by it.
func stretchOf(d documents.Document, from, to string) (stretch, bool) {
	from = cmp.Or(from, d.Start())
	if d.Never() || (d.Period.Ended != "" && from >= d.Period.Ended) {
		return stretch{}, false
	}
	own := d.Period.To
	if own != "" && from >= own {
		own = ""
	}
	return stretch{from: from, to: documents.Earlier(own, d.Period.Ended), stated: to}, true
}

// touches tells whether two stretches of time overlap or meet, where an unknown start reaches back without limit.
func touches(aFrom, aTo, bFrom, bTo string) bool {
	return (bTo == "" || aFrom <= bTo) && (aTo == "" || bFrom <= aTo)
}

// covered joins stretches, given in any order, into the periods they cover, earliest first, with the evidence of each.
// An end that a quote states holds for the whole period, unless something in it was said to begin after that end.
func covered(all []stretch) []stretch {
	slices.SortStableFunc(all, func(a, b stretch) int { return cmp.Compare(a.from, b.from) })
	var out []stretch
	for i := 0; i < len(all); {
		p, last := all[i], i+1
		for last < len(all) && touches(p.from, p.to, all[last].from, all[last].to) {
			if p.from == "" {
				p.from = all[last].from
			}
			p.to = later(p.to, all[last].to)
			last++
		}
		newest := all[last-1].from
		for _, s := range all[i:last] {
			if s.stated != "" && s.stated > newest {
				p.to = documents.Earlier(p.to, s.stated)
			}
		}
		out, i = append(out, p), last
	}
	return out
}

// later is the later of two ends, where an empty one is open.
func later(a, b string) string {
	if a == "" || b == "" {
		return ""
	}
	return max(a, b)
}

// follows tells whether a fact's times are worked out from the periods of its sources.
func follows(a store.Row) bool {
	return store.Bool(store.Map(a, "features"), featPeriod)
}

// SourceTimed settles the facts read from documents whose period changed.
func (k *Knowledge) SourceTimed(ctx context.Context, docIDs []string, sourceRef, kind, author string) (*Removal,
	error) {
	out := &Removal{}
	if len(docIDs) == 0 {
		return out, nil
	}
	ctx = k.acting(ctx, kind, author, "the period of source "+sourceRef+" changed", true)
	return out, k.st.InTx(ctx, func(ctx context.Context) error {
		o, err := k.onto(ctx)
		if err != nil {
			return err
		}
		evs, err := k.rows(ctx, Evidence, expr.And(expr.In("doc_id", docIDs...), expr.Eq("target_kind", "assertion")))
		if err != nil {
			return err
		}
		targets := map[string]bool{}
		for _, e := range evs {
			targets[store.Str(e, "target_id")] = true
		}
		c := newCascade(k, o, sourceRef, kind, author, out)
		c.why = "source no longer holds"
		for _, id := range sortedStrings(targets) {
			if err := c.refit(ctx, id); err != nil {
				return err
			}
		}
		return c.finish(ctx)
	})
}

// refit works out one fact's period again from its evidence.
func (c *cascade) refit(ctx context.Context, id string) error {
	a, err := c.k.get(ctx, Assertions, id)
	if err != nil || a == nil {
		return err
	}
	st, was := store.Str(a, "status"), store.Str(store.Map(a, "features"), featLapsed)
	if st == "rejected" || st == "merged" || (st == "retracted" && was == "") {
		return nil
	}
	parts, err := c.stretches(ctx, a)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return c.lapse(ctx, a, was)
	}
	if store.Bool(a, "locked") || store.Str(a, "origin") == "human" {
		return nil
	}
	if was != "" {
		a["status"] = was
	}
	return c.fitAll(ctx, a, parts)
}

// fitAll gives a fact the first period that its evidence covers, and each further one to a fact of its own.
func (c *cascade) fitAll(ctx context.Context, a store.Row, parts []stretch) error {
	periods := covered(parts)
	if err := c.fit(ctx, a, periods[0]); err != nil {
		return err
	}
	for i, p := range periods[1:] {
		if err := c.split(ctx, a, p, partOf(parts, periods, i+1)); err != nil {
			return err
		}
	}
	return nil
}

// partOf is the evidence of one of the periods.
func partOf(parts, periods []stretch, i int) []store.Row {
	var out []store.Row
	for _, s := range parts {
		if s.from >= periods[i].from && (i+1 == len(periods) || s.from < periods[i+1].from) {
			out = append(out, s.ev)
		}
	}
	return out
}

// stretches are what the evidence of a fact gives it.
func (c *cascade) stretches(ctx context.Context, a store.Row) ([]stretch, error) {
	evs, err := c.k.EvidenceFor(ctx, store.Str(a, "id"))
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(evs))
	for i, e := range evs {
		ids[i] = store.Str(e, "doc_id")
	}
	docs, err := c.k.docs.Documents(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []stretch
	for _, e := range evs {
		d := docs[store.Str(e, "doc_id")]
		from, to := store.Str(e, "says_from"), store.Str(e, "says_to")
		if e["dated"] == nil {
			if from, to, err = c.adopt(ctx, a, e, d); err != nil {
				return nil, err
			}
		}
		if s, ok := stretchOf(d, from, to); ok {
			s.ev = e
			out = append(out, s)
		}
	}
	return out, nil
}

// adopt keeps what evidence from before its times were kept must have said: the times the fact has now, unless they are
// the document's own.
func (c *cascade) adopt(ctx context.Context, a, e store.Row, d documents.Document) (string, string, error) {
	from, to := store.Str(a, "valid_from"), ""
	if from == d.Date {
		from = ""
	}
	if src := endSource(a); src == endStated || (src == "" && hasExplicitEnd(a)) {
		to = store.Str(a, "valid_to")
	}
	_, err := c.k.update(ctx, Evidence, expr.Eq("id", store.Str(e, "id")), store.Row{"says_from": nullable(from),
		"says_to": nullable(to), "dated": true})
	return from, to, err
}

// lapse retracts a fact that no source holds any more and remembers the status it had. One that a person stands behind
// goes to review.
func (c *cascade) lapse(ctx context.Context, a store.Row, was string) error {
	if was != "" {
		return nil
	}
	if store.Bool(a, "locked") || store.Str(a, "origin") == "human" {
		return c.flag(ctx, store.Str(a, "id"), a, "the only source of this fact no longer holds")
	}
	feats := store.MapCopy(a, "features")
	feats[featPeriod], feats[featLapsed] = true, store.Str(a, "status")
	if _, err := c.k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")),
		store.Row{"features": feats}); err != nil {
		return err
	}
	return c.retract(ctx, a)
}

// fit gives a fact the period p. The end that the next value of a single-valued property puts to it is found by the
// timeline afterwards, and one that a denial put to it stays when it is the earlier one.
func (c *cascade) fit(ctx context.Context, a store.Row, p stretch) error {
	feats := store.MapCopy(a, "features")
	feats[featPeriod] = true
	delete(feats, featLapsed)
	end, at := p.to, store.Str(a, "valid_to")
	switch {
	case c.functional(a):
		feats = stampEnd(feats, endNext, end)
	case endSource(a) == endDenied && at > p.from && documents.Earlier(end, at) == at:
		feats, end = stampEnd(feats, endDenied, end), at
	case end != "":
		feats = stampEnd(feats, endStated, "")
	default:
		feats = stampEnd(feats, "", "")
	}
	vals := store.Row{"valid_from": nullable(p.from), "valid_to": nullable(end), "features": feats,
		"status": a["status"]}
	if st := store.Str(a, "status"); st == "committed" || st == "superseded" {
		vals["status"] = statusAt(end)
	}
	c.moved(a)
	a["valid_from"], a["valid_to"] = vals["valid_from"], vals["valid_to"]
	c.moved(a)
	_, err := c.k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")), vals)
	return err
}

// split makes a fact of its own for a later period that a gap keeps apart, and gives it the evidence of that period.
func (c *cascade) split(ctx context.Context, a store.Row, p stretch, evs []store.Row) error {
	r := store.Row{}
	for _, col := range Assertions.Columns {
		if v := a[col.Name]; v != nil && col.Name != "id" && col.Name != "created_at" {
			r[col.Name] = v
		}
	}
	feats := stampEnd(store.Map(a, "features"), "", "")
	feats["support"] = len(evs)
	r["features"] = feats
	id, err := c.k.insert(ctx, Assertions, r)
	if err != nil {
		return err
	}
	ids := make([]string, len(evs))
	for i, e := range evs {
		ids[i] = store.Str(e, "id")
	}
	if _, err := c.k.update(ctx, Evidence, expr.In("id", ids...), store.Row{"target_id": id}); err != nil {
		return err
	}
	r["id"] = id
	return c.fit(ctx, r, p)
}

// undeny opens again what a denial that is no longer believed had ended.
func (k *Knowledge) undeny(ctx context.Context, d store.Row) error {
	if store.Str(d, "assertion_status") != "negated" || store.Str(d, "valid_from") == "" {
		return nil
	}
	rows, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", d["subject_id"]),
		expr.Eq("property_id", d["property_id"]), expr.Eq("assertion_status", "asserted"),
		expr.Eq("valid_to", d["valid_from"]), expr.In("status", "committed", "superseded")))
	if err != nil {
		return err
	}
	for _, a := range rows {
		if endSource(a) != endDenied || store.Bool(a, "locked") || saysOf(a) != saysOf(d) {
			continue
		}
		end, src := store.Str(store.Map(a, "features"), "kept_end"), ""
		if end != "" {
			src = endStated
		}
		if _, err := k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")), store.Row{"valid_to": nullable(end),
			"status": statusAt(end), "features": stampEnd(store.Map(a, "features"), src, "")}); err != nil {
			return err
		}
	}
	return nil
}

// cut gives the fact being written the period its document leaves it. It returns false when the document does not hold
// at any time the statement is about.
func (w *writer) cut() bool {
	s, ok := stretchOf(*w.f.Source, w.f.ValidFrom, w.f.ValidTo)
	if w.f.Features = store.MapCopy(store.Row{"f": w.f.Features}, "f"); ok {
		w.f.ValidTo = covered([]stretch{s})[0].to
	}
	w.f.Features[featPeriod] = true
	return ok
}

// apart tells whether an existing fact and the new statement of it are kept apart by a gap that follows from the
// periods of their sources.
func (w *writer) apart(a store.Row) bool {
	if !w.follows && !follows(a) {
		return false
	}
	to := store.Str(a, "valid_to")
	if src := endSource(a); src == endNext || src == endDenied {
		to = store.Str(store.Map(a, "features"), "kept_end")
	}
	return !touches(store.Str(a, "valid_from"), to, w.f.ValidFrom, w.f.ValidTo)
}

// refit works out the period of a fact that got new evidence, when it or the new source follows a period.
func (w *writer) refit(ctx context.Context, a store.Row) error {
	if !w.follows && !follows(a) {
		return nil
	}
	c := newCascade(w.k, w.o, "", "agent", "population", &Removal{})
	if err := c.refit(ctx, store.Str(a, "id")); err != nil {
		return err
	}
	return c.finish(ctx)
}

// never writes a statement whose document does not hold: it is kept as retracted, beside the timeline, so that it can
// come back with its document.
func (w *writer) never(ctx context.Context) (string, error) {
	was := "committed"
	if len(w.violations) > 0 || w.f.Status == "pending" {
		was = "pending"
	}
	w.f.Features[featLapsed] = was
	w.stats["lapsed"]++
	return w.store(ctx, "retracted", w.f.ValidTo)
}
