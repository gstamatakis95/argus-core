// Where the end of a fact came from. An end that follows from the timeline (timeline.go) moves when the timeline does.
// An end that was stated, denied or set by a person stays. The source is kept in features.end_source, and an end set on
// purpose that a later value cut short in features.kept_end, so it comes back when that value goes.

package knowledge

import (
	"cmp"
	"context"
	"maps"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	endNext   = "next"
	endStated = "stated"
	endDenied = "denied"
	endPerson = "person"
)

// stampEnd returns the features with the source of the fact's end, and the end set on purpose that it cut short.
func stampEnd(features map[string]any, source, kept string) map[string]any {
	out := map[string]any{}
	maps.Copy(out, features)
	delete(out, "end_source")
	delete(out, "kept_end")
	if source != "" {
		out["end_source"] = source
	}
	if kept != "" {
		out["kept_end"] = kept
	}
	return out
}

// endSource is where a fact's end came from, empty when it was not recorded.
func endSource(a store.Row) string {
	return store.Str(store.Map(a, "features"), "end_source")
}

// keptEnd is the end a fact has on purpose, whether or not a later value cut it short, empty when it has none.
func keptEnd(a store.Row) string {
	src := endSource(a)
	if src == endNext {
		return store.Str(store.Map(a, "features"), "kept_end")
	}
	if src != "" || hasExplicitEnd(a) {
		return store.Str(a, "valid_to")
	}
	return ""
}

// ownEnd is the end a fact has apart from the values after it, empty when it has none. Unlike keptEnd it also takes an
// end whose source was not recorded.
func ownEnd(a store.Row) string {
	if endSource(a) == endNext {
		return keptEnd(a)
	}
	return store.Str(a, "valid_to")
}

// derivedEnd tells whether a fact's end follows from its timeline. A fact written before sources were recorded has
// such an end when another value starts (or started) on that day.
func derivedEnd(a store.Row, starts map[string]bool) bool {
	vt := store.Str(a, "valid_to")
	switch src := endSource(a); {
	case vt == "" || src == endNext:
		return true
	case src == "":
		return !hasExplicitEnd(a) && starts[vt]
	}
	return false
}

// statusAt is the status of a believed fact with an end: superseded once the end has passed.
func statusAt(validTo string) string {
	if validTo != "" && validTo <= bitemporal.Today() {
		return "superseded"
	}
	return "committed"
}

// endAt ends a value on the day the next one starts, unless a person confirmed it and an agent is at work.
func (k *Knowledge) endAt(ctx context.Context, o store.Row, end string) error {
	if err := Yields(ctx, o); err != nil {
		return err
	}
	_, err := k.update(ctx, Assertions, expr.Eq("id", o["id"]), store.Row{"status": statusAt(end),
		"valid_to": end, "features": stampEnd(store.Map(o, "features"), endNext, keptEnd(o))})
	return err
}

// sooner is the first of two ends, of which the first may be open.
func sooner(end, other string) string {
	if end == "" {
		return other
	}
	return min(end, other)
}

// place finds where an asserted value of a single-valued property that a person decided on fits: it ends the values
// that held when it starts and returns the fact's own end, at the start of the next value, with its features. A value
// that starts later is left alone, and so is an end that a person set. An undated fact holds from today, as far as the
// others are concerned, and one that is over and has no known start leaves them all as they are.
func (k *Knowledge) place(ctx context.Context, a store.Row) (string, map[string]any, error) {
	from, vt := store.Str(a, "valid_from"), store.Str(a, "valid_to")
	if from == "" && statusAt(vt) == "superseded" {
		return vt, store.MapCopy(a, "features"), nil
	}
	others, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", a["subject_id"]),
		expr.Eq("property_id", a["property_id"]), expr.Eq("assertion_status", "asserted"),
		expr.In("status", "committed", "superseded"), expr.Ne("id", store.Str(a, "id"))))
	if err != nil {
		return "", nil, err
	}
	end, was := cmp.Or(from, store.Now()[:10]), vt
	for _, o := range others {
		of, ot := store.Str(o, "valid_from"), store.Str(o, "valid_to")
		switch {
		case of > end:
			if from != "" {
				vt = sooner(vt, of)
			}
		case ot == "" || from != "" && ot > end && (!store.Bool(o, "locked") || endSource(o) == endNext):
			if err := k.endAt(ctx, o, end); err != nil {
				return "", nil, err
			}
		}
	}
	feats := store.MapCopy(a, "features")
	if vt != was {
		feats = stampEnd(feats, endNext, keptEnd(a))
	}
	return vt, feats, nil
}
