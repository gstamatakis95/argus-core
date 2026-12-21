// An event: something that happened to a fact or an entity, with its title, its kind and the cards of the facts
// before and after, ready to tell the people concerned.

package alerts

import (
	"context"
	"fmt"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// event is one thing that happened.
type event struct {
	Event, Kind, Title                      string
	FactID, OtherFactID, EntityID, ObjectID string
	PropertyID, Dedupe, At, By              string
	Payload                                 map[string]any
	fact                                    store.Row
	watchIDs                                map[string]bool
}

// evIn is what an event is made from. More is added to the payload; its kind and title, when set, override the
// event's own.
type evIn struct {
	fact, other           store.Row
	entityID, key, at, by string
	more                  map[string]any
}

// say writes a card as a sentence about its subject.
func say(who string, c map[string]any) string {
	if c == nil {
		return ""
	}
	out := fmt.Sprintf("%s: %s %s", who, c["property"], c["value"])
	if c["object"] != nil {
		out = fmt.Sprintf("%s %s %s", who, c["property"], c["value"])
	}
	if c["negated"] == true {
		out += " (denied)"
	}
	return out
}

// val writes a card's value, "not ..." when denied.
func val(c map[string]any) string {
	if c == nil {
		return ""
	}
	if c["negated"] == true {
		return fmt.Sprint("not ", c["value"])
	}
	return fmt.Sprint(c["value"])
}

// title is the title of an event about a fact, empty for the others.
func title(name, who string, before, after map[string]any, end string, days int) string {
	switch name {
	case "retired":
		return "No longer true: " + say(who, before)
	case "conflict":
		return "Sources disagree: " + say(who, before)
	case "expired", "ended":
		return fmt.Sprintf("Ended on %s: %s", end, say(who, before))
	case "expiring":
		when := fmt.Sprintf("in %d days", days)
		if days <= 0 {
			when = "today"
		} else if days == 1 {
			when = "tomorrow"
		}
		return fmt.Sprintf("Ends %s: %s", when, say(who, before))
	case "replaced":
		return fmt.Sprintf("Changed: %s (was %s)", say(who, after), val(before))
	case "added":
		return "New: " + say(who, before)
	case "removed":
		return "Withdrawn: " + say(who, before)
	case "corrected":
		return fmt.Sprintf("Corrected: %s (was %s)", say(who, after), val(before))
	case "restored":
		return "Current again: " + say(who, before)
	case "dated":
		return fmt.Sprintf("Now ends on %s: %s", end, say(who, before))
	}
	return ""
}

// strOf reads a string out of a map value.
func strOf(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	s, _ := m[k].(string)
	return s
}

// mapOf reads a map out of a map value.
func mapOf(m map[string]any, k string) map[string]any {
	if m == nil {
		return nil
	}
	v, _ := m[k].(map[string]any)
	return v
}

// firstMap returns the first non-nil map.
func firstMap(ms ...map[string]any) map[string]any {
	for _, m := range ms {
		if m != nil {
			return m
		}
	}
	return nil
}

// firstNonEmpty returns the first non-empty string.
func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// mkEvent builds an event.
func (a *Alerts) mkEvent(ctx context.Context, name string, in evIn, l *look) (*event, error) {
	before, err := a.card(ctx, in.fact, l)
	if err != nil {
		return nil, err
	}
	after, err := a.card(ctx, in.other, l)
	if err != nil {
		return nil, err
	}
	subj := mapOf(firstMap(before, after), "subject")
	var ent store.Row
	if in.entityID != "" {
		ent = l.resolve(in.entityID)
	}
	who := firstNonEmpty(strOf(subj, "name"), store.Str(ent, "name"), "Something")
	more := map[string]any{}
	for k, v := range in.more {
		more[k] = v
	}
	days, _ := more["days"].(int)
	t := title(name, who, before, after, sayDay(store.Str(in.fact, "valid_to")), days)
	if t == "" {
		t, _ = more["title"].(string)
		delete(more, "title")
	}
	kind, _ := more["kind"].(string)
	delete(more, "kind")
	ev := &event{Event: name, Kind: firstNonEmpty(kind, kindOf[name]), Title: t, FactID: store.Str(in.fact, "id"),
		OtherFactID: store.Str(in.other, "id"),
		EntityID:    firstNonEmpty(strOf(subj, "id"), store.Str(ent, "id"), in.entityID),
		ObjectID:    strOf(mapOf(firstMap(before, after), "object"), "id"),
		PropertyID:  store.Str(firstRow(in.fact, in.other), "property_id"), Dedupe: name + ":" + in.key,
		At: firstNonEmpty(in.at, store.Now()), By: in.by, fact: in.fact}
	var entity any
	if subj != nil {
		entity = subj
	} else if ent != nil {
		entity = map[string]any{"id": ent["id"], "name": ent["name"]}
	}
	payload := map[string]any{"before": anyMap(before), "after": anyMap(after), "entity": entity}
	for k, v := range more {
		payload[k] = v
	}
	ev.Payload = payload
	return ev, nil
}

// anyMap turns a nil map into a nil interface, so it reads as JSON null.
func anyMap(m map[string]any) any {
	if m == nil {
		return nil
	}
	return m
}

// firstRow returns the first non-nil row.
func firstRow(rs ...store.Row) store.Row {
	for _, r := range rs {
		if r != nil {
			return r
		}
	}
	return nil
}
