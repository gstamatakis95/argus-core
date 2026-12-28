// An event: something that happened to a fact or an entity, with its title, its kind and the cards of the facts
// before and after, ready to tell the people concerned.

package alerts

import (
	"cmp"
	"context"
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// event is one thing that happened.
type event struct {
	Event, Kind, Title                      string
	FactID, OtherFactID, EntityID, ObjectID string
	PropertyID, Dedupe, At, By              string
	Payload                                 Payload
	fact                                    store.Row
	watchIDs                                map[string]bool
}

// Payload is what an alert tells about its event: the facts before and after, the entity, and what is known about the
// change. Detail, Note and Reason are what the check that found a conflict said, How is how a fact went away, Was and
// Now are the old and new name or class, and Days is how soon a fact ends.
type Payload struct {
	Before *Card            `json:"before"`
	After  *Card            `json:"after"`
	Entity *factview.Entity `json:"entity"`
	ItemID string           `json:"item_id,omitempty"`
	LinkID string           `json:"link_id,omitempty"`
	Reason any              `json:"reason,omitempty"`
	Detail any              `json:"detail,omitempty"`
	Note   any              `json:"note,omitempty"`
	How    string           `json:"how,omitempty"`
	Was    string           `json:"was,omitempty"`
	Now    string           `json:"now,omitempty"`
	Days   *int             `json:"days,omitempty"`
	By     loose.Text       `json:"by"`
}

// evIn is what an event is made from. The kind, when set, overrides the event's own. The title is for events about
// an entity, the others are named after their facts. The payload carries what is known besides the facts.
type evIn struct {
	fact, other           store.Row
	entityID, key, at, by string
	kind, title           string
	more                  Payload
}

// say writes a card as a sentence about its subject.
func say(who string, c *Card) string {
	if c == nil {
		return ""
	}
	out := fmt.Sprintf("%s: %s %s", who, c.Property, c.Value)
	if c.Object != nil {
		out = fmt.Sprintf("%s %s %s", who, c.Property, c.Value)
	}
	if c.Negated {
		out += " (denied)"
	}
	return out
}

// val writes a card's value, "not ..." when denied.
func val(c *Card) string {
	if c == nil {
		return ""
	}
	if c.Negated {
		return "not " + c.Value
	}
	return c.Value
}

// title is the title of an event about a fact, empty for the others.
func title(name, who string, before, after *Card, end string, days int) string {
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

// mkEvent builds an event.
func (a *Alerts) mkEvent(ctx context.Context, name string, in evIn, l *look) (*event, error) {
	pl := in.more
	var err error
	if pl.Before, err = a.card(ctx, in.fact, l); err != nil {
		return nil, err
	}
	if pl.After, err = a.card(ctx, in.other, l); err != nil {
		return nil, err
	}
	var object *factview.Entity
	if c := cmp.Or(pl.Before, pl.After); c != nil {
		pl.Entity, object = c.Subject, c.Object
	}
	if pl.Entity == nil && in.entityID != "" {
		pl.Entity = l.Entity(l.Resolve(in.entityID))
	}
	ent := cmp.Or(pl.Entity, &factview.Entity{ID: in.entityID, Name: "Something"})
	days := 0
	if pl.Days != nil {
		days = *pl.Days
	}
	ev := &event{Event: name, Kind: cmp.Or(in.kind, kindOf[name]), FactID: store.Str(in.fact, "id"),
		OtherFactID: store.Str(in.other, "id"), EntityID: ent.ID,
		PropertyID: store.Str(firstRow(in.fact, in.other), "property_id"), Dedupe: name + ":" + in.key,
		At: cmp.Or(in.at, store.Now()), By: in.by, Payload: pl, fact: in.fact}
	ev.Payload.By = loose.Text(in.by)
	if object != nil {
		ev.ObjectID = object.ID
	}
	ev.Title = cmp.Or(in.title, title(name, ent.Name, pl.Before, pl.After, sayDay(store.Str(in.fact, "valid_to")),
		days))
	return ev, nil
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
