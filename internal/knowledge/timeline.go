// The timeline of a property. One rule gives every end that was not set on purpose: a value ends where the next one
// starts, and a denied value ends where the first denial after it starts. A value without a date starts on the day it
// ended another one. These ends are worked out from the facts that are believed once a change is complete, never
// halfway through it.

package knowledge

import (
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Retime works out again where each value of a single-valued property ends after its timeline lost or gained a member.
// It leaves alone an end that was stated, denied or set by hand. It returns how many moved.
func (k *Knowledge) Retime(ctx context.Context, subjectID, propertyID string) (int, error) {
	return k.retime(ctx, subjectID, propertyID)
}

// retime does the work of Retime. gone are the values that moved or were removed, as they were before.
func (k *Knowledge) retime(ctx context.Context, subjectID, propertyID string, gone ...store.Row) (int, error) {
	facts, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", subjectID), expr.Eq("property_id", propertyID),
		expr.Eq("assertion_status", "asserted"), expr.In("status", "committed", "superseded")))
	if err != nil {
		return 0, err
	}
	starts := startsOf(facts, gone)
	known := map[string]bool{}
	for _, day := range starts {
		known[day] = true
	}
	for _, a := range gone {
		known[store.Str(a, "valid_from")] = true
	}
	slices.SortStableFunc(facts, func(a, b store.Row) int {
		return strings.Compare(starts[store.Str(a, "id")], starts[store.Str(b, "id")])
	})
	n := 0
	for _, a := range facts {
		open := store.Str(a, "valid_from") == "" && store.Str(a, "valid_to") == ""
		if open || store.Bool(a, "locked") && endSource(a) != endNext || !derivedEnd(a, known) {
			continue
		}
		end, feats := timelineEnd(a, nextStart(a, starts))
		if end == store.Str(a, "valid_to") {
			continue
		}
		if _, err := k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")),
			store.Row{"valid_to": loose.NilIfBlank(end),
				"status": statusAt(end), "features": feats}); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// startsOf gives the day on which each value starts, empty where nothing tells it.
func startsOf(facts, gone []store.Row) map[string]string {
	out, dated := map[string]string{}, map[string]bool{}
	for _, a := range facts {
		out[store.Str(a, "id")] = store.Str(a, "valid_from")
		dated[store.Str(a, "valid_from")] = true
	}
	for _, a := range facts {
		if store.Str(a, "valid_from") == "" {
			out[store.Str(a, "id")] = tookOver(a, slices.Concat(facts, gone), dated)
		}
	}
	return out
}

// tookOver is the day on which a value without a date ended another one: the last one before its own end where the
// timeline ended a value and none with a date starts. A value that is over by itself never ended one.
func tookOver(a store.Row, others []store.Row, dated map[string]bool) string {
	if statusAt(ownEnd(a)) == "superseded" {
		return ""
	}
	day, end := "", store.Str(a, "valid_to")
	for _, b := range others {
		at := store.Str(b, "valid_to")
		if endSource(b) == endNext && b["id"] != a["id"] && !dated[at] && (end == "" || at <= end) {
			day = max(day, at)
		}
	}
	return day
}

// nextStart is the first day on which another value starts after a value did, empty when none does. Where the start is
// not known, it is looked for from the value's end on. A value that another one of the same day ended keeps that end.
func nextStart(a store.Row, starts map[string]string) string {
	id, to := store.Str(a, "id"), store.Str(a, "valid_to")
	from, next := starts[id], ""
	for other, day := range starts {
		if other != id && day == from && day == to && day != "" {
			return day
		}
		if day > from && (from != "" || day >= to) {
			next = sooner(next, day)
		}
	}
	return next
}

// timelineEnd is where a value ends when the next one starts on a day, with its features: there, or at the end it has
// on purpose when that comes first.
func timelineEnd(a store.Row, next string) (string, map[string]any) {
	kept := keptEnd(a)
	switch {
	case kept != "" && (next == "" || kept <= next):
		return kept, stampEnd(store.Map(a, "features"), endStated, "")
	case next == "":
		return "", stampEnd(store.Map(a, "features"), "", "")
	}
	return next, stampEnd(store.Map(a, "features"), endNext, kept)
}

// settleEnds works out the ends that follow from some facts which were changed or removed. The facts are given as they
// were before, or as they are when they are new.
func (k *Knowledge) settleEnds(ctx context.Context, changed ...store.Row) error {
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	for _, a := range changed {
		if err := k.settleDenied(ctx, a); err != nil {
			return err
		}
		if p, ok := o.Property(store.Str(a, "property_id")); !ok || p.Cardinality != "one" {
			continue
		}
		var gone []store.Row
		if store.Str(a, "assertion_status") == "asserted" {
			gone = append(gone, a)
		}
		if _, err := k.retime(ctx, store.Str(a, "subject_id"), store.Str(a, "property_id"), gone...); err != nil {
			return err
		}
	}
	return nil
}

// settleDenied works out again where the facts end that a denial is or was about. One that a person locked keeps its
// end.
func (k *Knowledge) settleDenied(ctx context.Context, d store.Row) error {
	if store.Str(d, "assertion_status") != "negated" {
		return nil
	}
	rows, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", d["subject_id"]),
		expr.Eq("property_id", d["property_id"]), expr.In("status", "committed", "superseded")))
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(a store.Row) bool { return saysOf(a) != saysOf(d) })
	for _, a := range rows {
		if store.Str(a, "assertion_status") != "asserted" || store.Bool(a, "locked") {
			continue
		}
		end := firstDenial(rows, store.Str(a, "valid_from"))
		at := store.Str(a, "valid_to")
		was := endSource(a) == endDenied && at == store.Str(d, "valid_from")
		if at == end || !was && (end == "" || store.Str(a, "status") != "committed" || at != "" && at < end) {
			continue
		}
		vt, feats := deniedEnd(a, end)
		if _, err := k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")),
			store.Row{"valid_to": loose.NilIfBlank(vt),
				"status": statusAt(vt), "features": feats}); err != nil {
			return err
		}
	}
	return nil
}

// firstDenial is the day of the first denial among some facts that starts after a day, empty when there is none.
func firstDenial(rows []store.Row, after string) string {
	day := ""
	for _, d := range rows {
		if from := store.Str(d, "valid_from"); store.Str(d, "assertion_status") == "negated" && from > after {
			day = sooner(day, from)
		}
	}
	return day
}

// deniedEnd is where a value ends that is denied from a day on (empty for never), with its features: there, or at the
// end it has on purpose when that comes first.
func deniedEnd(a store.Row, denied string) (string, map[string]any) {
	kept := keptEnd(a)
	if endSource(a) == endDenied {
		kept = store.Str(store.Map(a, "features"), "kept_end")
	}
	switch {
	case kept != "" && (denied == "" || kept <= denied):
		return kept, stampEnd(store.Map(a, "features"), endStated, "")
	case denied == "":
		return "", stampEnd(store.Map(a, "features"), "", "")
	}
	return denied, stampEnd(store.Map(a, "features"), endDenied, kept)
}
