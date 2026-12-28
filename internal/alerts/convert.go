// Rows of the alerts schema as messages.

package alerts

import (
	"strconv"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	alertsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/alerts/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// timeLayouts are the forms instants and days are written in.
var timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02"}

// tsOf reads an instant or a day as a timestamp, nil when empty or unreadable.
func tsOf(s string) *timestamppb.Timestamp {
	if s == "" {
		return nil
	}
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return timestamppb.New(t)
		}
	}
	return nil
}

// itoa formats an int.
func itoa(n int) string {
	return strconv.Itoa(n)
}

// pageOf reads a page request: its size (200 by default, at most 500) and the offset its cursor holds.
func pageOf(p *commonv1.PageRequest) (int, int) {
	size := int(p.GetSize())
	if size <= 0 {
		size = 200
	}
	off, _ := strconv.Atoi(p.GetCursor())
	return min(size, 500), max(off, 0)
}

// watchOf is a watch row as a message.
func watchOf(w store.Row) *alertsv1.WatchDef {
	return &alertsv1.WatchDef{Id: store.Str(w, "id"), MemberId: store.Str(w, "member"),
		TargetKind: store.Str(w, "target_kind"), TargetId: store.Str(w, "target_id"),
		Kinds: store.Strings(w, "kinds"), Scope: store.Str(w, "scope"), Properties: store.Strings(w, "properties"),
		CreatedAt: tsOf(store.Str(w, "created_at")), Label: store.Str(w, "label"), Link: store.Str(w, "link"),
		Hint: store.Str(w, "hint"), PropertyLabels: store.Strings(w, "property_labels"),
		Alerts: int32(store.Int(w, "alerts"))}
}

// alertOf is an alert row as a message.
func alertOf(r store.Row) *alertsv1.Alert {
	payload := store.Map(r, "payload")
	pb, _ := structpb.NewStruct(jsonSafe(payload))
	var facts []string
	for _, k := range []string{"fact_id", "other_fact_id"} {
		if v := store.Str(r, k); v != "" {
			facts = append(facts, v)
		}
	}
	out := &alertsv1.Alert{Id: store.Str(r, "id"), Kind: store.Str(r, "kind"), TargetId: store.Str(r, "entity_id"),
		Title: store.Str(r, "title"), Detail: strOf(payload, "detail"), State: store.Str(r, "state"),
		At: tsOf(store.Str(r, "created_at")), SnoozedUntil: tsOf(store.Str(r, "snoozed_until")), FactIds: facts,
		Event: store.Str(r, "event"), MemberId: store.Str(r, "member"), FactId: store.Str(r, "fact_id"),
		OtherFactId: store.Str(r, "other_fact_id"), EntityId: store.Str(r, "entity_id"),
		PropertyId: store.Str(r, "property_id"), Payload: pb, Dedupe: store.Str(r, "dedupe"),
		NotificationId: store.Str(r, "notification_id"), Read: store.Bool(r, "read"),
		Snoozed: store.Bool(r, "snoozed"), EventAt: tsOf(store.Str(r, "event_at")),
		DoneAt: tsOf(store.Str(r, "done_at"))}
	for _, w := range store.List(r, "why") {
		m, _ := w.(map[string]any)
		out.Why = append(out.Why, &alertsv1.Why{Type: strOf(m, "type"), Text: strOf(m, "text"),
			WatchId: strOf(m, "watch_id"), TargetKind: strOf(m, "target_kind"), TargetId: strOf(m, "target_id")})
	}
	return out
}

// jsonSafe rounds a map through JSON, so every number is a float and structpb takes it.
func jsonSafe(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	out, _ := store.Normalize(m).(map[string]any)
	return out
}

// prefsOf is a person's preferences as a message.
func prefsOf(p Preferences) *alertsv1.Prefs {
	return &alertsv1.Prefs{Reviewed: p.Reviewed, Assigned: p.Assigned, Owned: p.Owned, SoonDays: int32(p.SoonDays)}
}

// strOf reads a text of a map.
func strOf(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}
