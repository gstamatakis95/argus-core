// States, checked on every scan: open contradictions that wait for a decision and stated end dates (passed or
// near). And the tidying that makes one alert of each thing that happened.

package alerts

import (
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// conflicts turns each open contradiction review item into an event about the older fact.
func (a *Alerts) conflicts(ctx context.Context, l *look) ([]*event, error) {
	items, err := a.k.Review().Items(ctx, "contradiction")
	if err != nil {
		return nil, err
	}
	var out []*event
	for _, it := range items {
		if it.Status != "open" {
			continue
		}
		pair := store.Strings(it.Payload, "pair")
		pair = append(pair, "", "")
		newF, err := a.fact(ctx, pair[0])
		if err != nil {
			return nil, err
		}
		oldF, err := a.fact(ctx, pair[1])
		if err != nil || oldF == nil {
			if err != nil {
				return nil, err
			}
			continue
		}
		ev, err := a.mkEvent(ctx, "conflict", evIn{fact: oldF, other: newF, key: it.ID, more: map[string]any{
			"item_id": it.ID, "reason": it.Payload["reason"], "detail": it.Payload["detail"],
			"note": it.Payload["note"]}}, l)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}

// openConflicts lists the ids of the open contradiction items, part of what tells whether anything changed.
func (a *Alerts) openConflicts(ctx context.Context) ([]string, error) {
	items, err := a.k.Review().Items(ctx, "contradiction")
	ids := []string{}
	for _, it := range items {
		if it.Status == "open" {
			ids = append(ids, it.ID)
		}
	}
	slices.Sort(ids)
	return ids, err
}

// fact reads a fact by id, nil when there is none.
func (a *Alerts) fact(ctx context.Context, id string) (store.Row, error) {
	if id == "" {
		return nil, nil
	}
	return a.k.Store().Get(ctx, knowledge.Assertions, id)
}

// expiries finds the committed facts whose end passed, which closeEnded closes once the alerts are out, and warns
// about the ones that end within maxSoon days. It notes the next end in l.
func (a *Alerts) expiries(ctx context.Context, l *look, today string) ([]*event, error) {
	rows, err := a.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("status", "committed"), expr.NotNull("valid_to")), Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	var out []*event
	for _, f := range rows {
		if _, ok := l.o.Property(store.Str(f, "property_id")); !ok {
			continue
		}
		id, vt := store.Str(f, "id"), store.Str(f, "valid_to")
		key := id + ":" + vt
		if vt <= today {
			closed := store.Copy(f)
			closed["status"] = "superseded"
			ev, err := a.mkEvent(ctx, "expired", evIn{fact: closed, key: key}, l)
			if err != nil {
				return nil, err
			}
			out = append(out, ev)
			continue
		}
		if l.due == "" || vt < l.due {
			l.due = vt
		}
		days := int(dayOf(vt).Sub(dayOf(today)).Hours() / 24)
		if days <= maxSoon {
			ev, err := a.mkEvent(ctx, "expiring", evIn{fact: f, key: key, more: map[string]any{"days": days}}, l)
			if err != nil {
				return nil, err
			}
			out = append(out, ev)
		}
	}
	return out, nil
}

// closeEnded closes the facts whose end passed, which the graph still showed as current. One that was changed since it
// was read is left to the next scan.
func (a *Alerts) closeEnded(ctx context.Context, events []*event) error {
	for _, ev := range events {
		if ev.Event != "expired" {
			continue
		}
		f, err := a.fact(ctx, ev.FactID)
		if err != nil {
			return err
		}
		vt := store.Str(ev.fact, "valid_to")
		if store.Str(f, "status") != "committed" || store.Str(f, "valid_to") != vt {
			continue
		}
		if err := a.k.Expire(ctx, ev.FactID, vt, author, expiredReason); err != nil {
			return err
		}
	}
	return nil
}

// tidy makes one alert of each thing that happened. A fact that arrives as the other half of a change, a denial
// or an open contradiction is not also new. A person's edit (the old fact rejected, a new one written) is one
// correction.
func (a *Alerts) tidy(ctx context.Context, events []*event, l *look) ([]*event, error) {
	events = dropFollowers(events)
	var added []*event
	for _, e := range events {
		if e.Event == "added" && e.By != "" {
			added = append(added, e)
		}
	}
	for _, nw := range added {
		old := rejectedBefore(events, nw)
		if old == nil {
			continue
		}
		_, key, _ := strings.Cut(old.Dedupe, ":")
		fixed, err := a.mkEvent(ctx, "corrected", evIn{fact: old.fact, other: nw.fact, key: key, at: nw.At,
			by: nw.By}, l)
		if err != nil {
			return nil, err
		}
		next := make([]*event, 0, len(events))
		for _, e := range events {
			switch e {
			case nw:
			case old:
				next = append(next, fixed)
			default:
				next = append(next, e)
			}
		}
		events = next
	}
	return events, nil
}

// dropFollowers leaves out the "added" of a fact that arrived as the other half of a change, a denial or an open
// contradiction.
func dropFollowers(events []*event) []*event {
	follow := map[string]bool{}
	for _, e := range events {
		if (e.Event == "replaced" || e.Event == "retired" || e.Event == "conflict") && e.OtherFactID != "" {
			follow[e.OtherFactID] = true
		}
	}
	kept := events[:0:0]
	for _, e := range events {
		if e.Event != "added" || !follow[e.FactID] {
			kept = append(kept, e)
		}
	}
	return kept
}

// rejectedBefore finds the removal by the same person of a fact of the same entity and property that a new fact
// replaces.
func rejectedBefore(events []*event, nw *event) *event {
	for _, e := range events {
		if e.Event == "removed" && e.By == nw.By && strOf(e.Payload, "how") == "rejected" &&
			e.EntityID == nw.EntityID && e.PropertyID == nw.PropertyID {
			return e
		}
	}
	return nil
}
