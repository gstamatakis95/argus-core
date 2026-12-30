// Package alerts tells the right person when something they rely on stops being true. Three things raise an alert:
//
//   - contradiction: a fact was retired because a newer source denies or replaces it, or two sources disagree and
//     nobody can order them (an open contradiction review item that needs a decision).
//   - expiry: a fact's stated end has passed, or will pass within a person's notice period.
//   - change: something about an entity a person watches changed: a value was replaced, corrected, added or
//     withdrawn, or the entity was renamed, moved to another class or merged.
//
// Watchers (of the entity, its class, the property or the fact) are told, and so are whoever confirmed or edited a
// fact that ended, whoever has it assigned and, for contradictions and expiry, the owner of the entity's class.
// Nobody is told about their own change, and every alert says why the person got it.
//
// Nothing in the write path knows about alerts: Scan reads the knowledge domain's version log from where the last
// scan stopped and compares each new version of a fact or an entity with the one before it. Open contradictions
// and end dates are states, so they are checked on every scan. A scan is idempotent (one alert per person and
// event) and calls no model. What it found is delivered first. Only then are ended facts closed and the place in the
// log moved, so a scan that fails half way is done again by the next one.
package alerts

import (
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	alertsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/alerts/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/alerts/v1/alertsv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Kinds are the alert kinds.
var Kinds = []string{"contradiction", "expiry", "change"}

// kindOf is the kind of each event.
var kindOf = map[string]string{"retired": "contradiction", "conflict": "contradiction", "expired": "expiry",
	"expiring": "expiry", "replaced": "change", "ended": "change", "added": "change", "removed": "change",
	"corrected": "change", "restored": "change", "dated": "change", "renamed": "change", "retyped": "change",
	"merged": "change"}

// endsAFact are the events reviewers, assignees and owners hear about.
var endsAFact = map[string]bool{"retired": true, "conflict": true, "expired": true, "expiring": true,
	"replaced": true, "ended": true, "removed": true}

// entityEvents are the events about an entity rather than one of its facts.
var entityEvents = map[string]bool{"renamed": true, "retyped": true, "merged": true}

const (
	// maxSoon is the longest notice period in days.
	maxSoon = 60
	// expiredReason is the reason on the version that closes a fact whose end passed.
	expiredReason = "expired: its stated end date passed"
	// cursorKey is where the last scan stopped on the transaction axis.
	cursorKey = "alerts.cursor"
	// author is who the expiry sweep writes as.
	author = "alerts"
)

// Options are the seams of the alerts domain.
type Options struct {
	Knowledge *knowledge.Knowledge
	Team      Team
}

// Alerts is the alerts domain bound to one scope.
type Alerts struct {
	st   *store.Store
	k    *knowledge.Knowledge
	team Team
	sh   *sharedState
}

// sharedState is what the domain keeps for every scope of the process, and the clock.
type sharedState struct {
	mu     sync.Mutex
	scopes map[scope.Scope]*scanning
	clock  func() string
}

// newShared is the state of a domain that has scanned nothing yet.
func newShared() *sharedState {
	return &sharedState{scopes: map[scope.Scope]*scanning{}, clock: bitemporal.Today}
}

// scanning is what the scans of one scope share. mu is held during a scan, so a scan that waits for a slow write holds
// up its own scope only.
type scanning struct {
	mu   sync.Mutex
	last seen
	log  store.Patience
}

// of returns what the scans of a scope share.
func (s *sharedState) of(sc scope.Scope) *scanning {
	s.mu.Lock()
	defer s.mu.Unlock()
	x := s.scopes[sc]
	if x == nil {
		x = &scanning{}
		s.scopes[sc] = x
	}
	return x
}

// seen is what the last whole scan of a scope looked at: the stamp from before it and the next stated end, when the
// graph changes without a write.
type seen struct {
	stamp string
	due   string
}

// Open makes the alerts domain over its database for one scope. Knowledge is required. A nil Team gets memTeam.
func Open(ctx context.Context, d db.DB, s scope.Scope, o Options) (*Alerts, error) {
	st, err := store.Open(ctx, d, s, tables...)
	if err != nil {
		return nil, err
	}
	k := o.Knowledge
	if k != nil {
		if k, err = k.For(ctx, s); err != nil {
			return nil, err
		}
	}
	t := o.Team
	if t == nil {
		t = newMemTeam()
	}
	return &Alerts{st: st, k: k, team: t, sh: newShared()}, nil
}

// For returns the same domain bound to another scope.
func (a *Alerts) For(ctx context.Context, s scope.Scope) (*Alerts, error) {
	if s == a.st.Scope() {
		return a, nil
	}
	st, err := a.st.For(ctx, s)
	if err != nil {
		return nil, err
	}
	k, err := a.k.For(ctx, s)
	if err != nil {
		return nil, err
	}
	out := *a
	out.st, out.k = st, k
	return &out, nil
}

// Store is the alerts store.
func (a *Alerts) Store() *store.Store {
	return a.st
}

// Team is the team port in use.
func (a *Alerts) Team() Team {
	return a.team
}

// The access actions of AlertsService: reading and following one's own alerts is ontology.read. Keeping a fact
// that ended changes the knowledge graph, so it is review.decide. So does Scan ask for that right when a call moves its
// clock or replays the log (MayMove).

// init registers the actions of the service's procedures.
func init() {
	r := access.OntologyRead
	access.Register(map[string]string{
		alertsv1connect.AlertsServiceWatchProcedure:       r,
		alertsv1connect.AlertsServiceUnwatchProcedure:     r,
		alertsv1connect.AlertsServiceListWatchesProcedure: r,
		alertsv1connect.AlertsServiceListAlertsProcedure:  r,
		alertsv1connect.AlertsServiceSetStateProcedure:    r,
		alertsv1connect.AlertsServiceStreamProcedure:      r,
		alertsv1connect.AlertsServiceWatchingProcedure:    r,
		alertsv1connect.AlertsServiceScanProcedure:        r,
		alertsv1connect.AlertsServiceCountProcedure:       r,
		alertsv1connect.AlertsServiceMarkReadProcedure:    r,
		alertsv1connect.AlertsServiceDoneAllProcedure:     r,
		alertsv1connect.AlertsServiceGetPrefsProcedure:    r,
		alertsv1connect.AlertsServicePutPrefsProcedure:    r,
		alertsv1connect.AlertsServiceExtendProcedure:      access.ReviewDecide,
	})
}

// Whose alerts a call reaches. A person who signed in reaches their own and nobody else's: naming another member is
// refused. A machine says whom it acts for, and so does everybody where nobody signs in, as on one machine.

// ownOnly is the refusal of somebody else's alerts.
const ownOnly = "You can read and change only your own alerts, watches and preferences."

// signedIn is the person who signed in as the team has them, and false when the caller is a machine or nobody was
// checked.
func (a *Alerts) signedIn(ctx context.Context) (string, bool, error) {
	if p, ok := access.PrincipalOf(ctx); ok && p.IsPerson() {
		me, err := a.Person(ctx, strings.TrimSpace(p.Subject))
		return me, true, err
	}
	return "", false, nil
}

// OwnOnly refuses a person who signed in and names somebody else, and one whose own name is not known. A named that is
// empty names nobody.
func OwnOnly(own, named string) error {
	if strings.TrimSpace(own) == "" || strings.TrimSpace(named) != "" && !textutil.SameName(own, named) {
		return fault.Forbidden(ownOnly)
	}
	return nil
}

// nobody is the name of whoever did not say who they are.
const nobody = "reviewer"

// who is the person a call is for when nobody signed in: the one it names, else the caller, else "reviewer".
func who(ctx context.Context, named string) string {
	if named != "" {
		return named
	}
	if p, ok := access.PrincipalOf(ctx); ok && p.Subject != "" {
		return p.Subject
	}
	return nobody
}

// caller returns the domain for a call, and the name of the person it is for as the team has it.
func (h *Handler) caller(ctx context.Context, sc *commonv1.Scope, named string) (*Alerts, string, error) {
	a, err := h.bind(ctx, sc)
	if err != nil {
		return nil, "", err
	}
	me, ok, err := a.signedIn(ctx)
	if err != nil {
		return nil, "", err
	}
	if ok {
		err = OwnOnly(me, named)
	} else {
		me, err = a.Person(ctx, who(ctx, named))
	}
	return a, me, err
}

// Rows of the alerts schema as messages.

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
		CreatedAt: bitemporal.Stamp(store.Str(w, "created_at")), Label: store.Str(w, "label"),
		Link: store.Str(w, "link"),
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
		At: bitemporal.Stamp(store.Str(r, "created_at")), SnoozedUntil: bitemporal.Stamp(store.Str(r, "snoozed_until")),
		FactIds: facts,
		Event:   store.Str(r, "event"), MemberId: store.Str(r, "member"), FactId: store.Str(r, "fact_id"),
		OtherFactId: store.Str(r, "other_fact_id"), EntityId: store.Str(r, "entity_id"),
		PropertyId: store.Str(r, "property_id"), Payload: pb, Dedupe: store.Str(r, "dedupe"),
		NotificationId: store.Str(r, "notification_id"), Read: store.Bool(r, "read"),
		Snoozed: store.Bool(r, "snoozed"), EventAt: bitemporal.Stamp(store.Str(r, "event_at")),
		DoneAt: bitemporal.Stamp(store.Str(r, "done_at"))}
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

// An event: something that happened to a fact or an entity, with its title, its kind and the cards of the facts
// before and after, ready to tell the people concerned.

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
	Before *Card                 `json:"before"`
	After  *Card                 `json:"after"`
	Entity *knowledge.EntityView `json:"entity"`
	ItemID string                `json:"item_id,omitempty"`
	LinkID string                `json:"link_id,omitempty"`
	Reason any                   `json:"reason,omitempty"`
	Detail any                   `json:"detail,omitempty"`
	Note   any                   `json:"note,omitempty"`
	How    string                `json:"how,omitempty"`
	Was    string                `json:"was,omitempty"`
	Now    string                `json:"now,omitempty"`
	Days   *int                  `json:"days,omitempty"`
	By     basic.Text            `json:"by"`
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
	var object *knowledge.EntityView
	if c := cmp.Or(pl.Before, pl.After); c != nil {
		pl.Entity, object = c.Subject, c.Object
	}
	if pl.Entity == nil && in.entityID != "" {
		pl.Entity = l.Entity(l.Resolve(in.entityID))
	}
	ent := cmp.Or(pl.Entity, &knowledge.EntityView{ID: in.entityID, Name: "Something"})
	days := 0
	if pl.Days != nil {
		days = *pl.Days
	}
	ev := &event{Event: name, Kind: cmp.Or(in.kind, kindOf[name]), FactID: store.Str(in.fact, "id"),
		OtherFactID: store.Str(in.other, "id"), EntityID: ent.ID,
		PropertyID: store.Str(firstRow(in.fact, in.other), "property_id"), Dedupe: name + ":" + in.key,
		At: cmp.Or(in.at, store.Now()), By: in.by, Payload: pl, fact: in.fact}
	ev.Payload.By = basic.Text(in.by)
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

// The argus.alerts.v1.AlertsService handler: each call is bound to its scope (the request's, else the call's) and to
// its person. Listing and counting first look for changes when anything was written.

// streamPoll is how often Stream looks for new alerts.
var streamPoll = time.Second

// Handler serves AlertsService over an Alerts.
type Handler struct {
	A *Alerts
}

var _ alertsv1connect.AlertsServiceHandler = (*Handler)(nil)

// bind returns the domain for the scope of a request.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (*Alerts, error) {
	s, err := rpc.ScopeOf(ctx, sc)
	if err != nil {
		return nil, err
	}
	return h.A.For(ctx, s)
}

// MayMove refuses a scan from another moment to a caller who may not change the graph: it can raise alerts for
// everybody before their day.
func (a *Alerts) MayMove(ctx context.Context) error {
	s := a.st.Scope()
	ok, _, err := access.May(ctx, access.ReviewDecide, access.Resource{Tenant: s.Tenant, Namespace: s.Namespace})
	if err != nil {
		return fault.As(fault.ErrUnavailable, err)
	}
	if !ok {
		return fault.Forbidden(moveNeeds)
	}
	return nil
}

// moveNeeds is the refusal of a scan from another moment.
const moveNeeds = "Looking for changes as of another moment needs the right to review."

// Watch makes or replaces the caller's watch on a target, or changes one by id.
func (h *Handler) Watch(ctx context.Context, r *connect.Request[alertsv1.PutWatchRequest]) (
	*connect.Response[alertsv1.WatchDef], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetWatch().GetMemberId())
	if err != nil {
		return nil, err
	}
	w := r.Msg.GetWatch()
	var row store.Row
	if w.GetId() != "" {
		row, err = a.PatchWatch(ctx, actor, w.GetId(), patchOf(w, r.Msg.GetFields()))
	} else {
		row, err = a.Watch(ctx, actor, WatchIn{Kind: w.GetTargetKind(), ID: w.GetTargetId(), Scope: w.GetScope(),
			Properties: w.GetProperties(), Kinds: w.GetKinds()})
	}
	if err != nil {
		return nil, err
	}
	return rpc.Reply(watchOf(row), nil)
}

// patchOf reads the fields of a watch change.
func patchOf(w *alertsv1.WatchDef, fields []string) WatchPatch {
	set := map[string]bool{}
	for _, f := range fields {
		set[f] = true
	}
	all := len(fields) == 0
	var p WatchPatch
	if set["scope"] || (all && w.GetScope() != "") {
		s := w.GetScope()
		p.Scope = &s
	}
	if set["properties"] || (all && len(w.GetProperties()) > 0) {
		ps := w.GetProperties()
		p.Properties = &ps
	}
	if set["kinds"] || (all && len(w.GetKinds()) > 0) {
		ks := w.GetKinds()
		p.Kinds = &ks
	}
	return p
}

// Unwatch removes one of the caller's watches.
func (h *Handler) Unwatch(ctx context.Context, r *connect.Request[alertsv1.UnwatchRequest]) (
	*connect.Response[alertsv1.UnwatchResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	err = a.Unwatch(ctx, actor, r.Msg.GetId())
	return rpc.Reply(&alertsv1.UnwatchResponse{Removed: r.Msg.GetId()}, err)
}

// ListWatches lists the caller's watches, newest first.
func (h *Handler) ListWatches(ctx context.Context, r *connect.Request[alertsv1.ListWatchesRequest]) (
	*connect.Response[alertsv1.ListWatchesResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	rows, err := a.MyWatches(ctx, actor)
	out := &alertsv1.ListWatchesResponse{}
	for _, w := range rows {
		out.Watches = append(out.Watches, watchOf(w))
	}
	return rpc.Reply(out, err)
}

// Watching says who watches a target.
func (h *Handler) Watching(ctx context.Context, r *connect.Request[alertsv1.WatchingRequest]) (
	*connect.Response[alertsv1.WatchingResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	got, err := a.Watching(ctx, actor, r.Msg.GetKind(), r.Msg.GetId())
	if err != nil {
		return nil, err
	}
	out := &alertsv1.WatchingResponse{Others: got.Others, Member: got.Member}
	if got.Watch != nil {
		out.Watch = watchOf(got.Watch)
	}
	for _, p := range got.Properties {
		out.Properties = append(out.Properties, &alertsv1.KeyProperty{Id: p.ID, Label: p.Label, Key: p.Key,
			Facts: int32(p.Facts)})
	}
	return rpc.Reply(out, nil)
}

// ListAlerts looks for changes, then returns a page of the caller's alerts with the counts.
func (h *Handler) ListAlerts(ctx context.Context, r *connect.Request[alertsv1.ListAlertsRequest]) (
	*connect.Response[alertsv1.ListAlertsResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	if _, err := a.Scan(ctx, ScanOptions{IfChanged: true}); err != nil {
		return nil, err
	}
	size, off := pageOf(r.Msg.GetPage())
	got, err := a.List(ctx, actor, ListQuery{Kind: r.Msg.GetKind(), State: r.Msg.GetState(),
		EntityID: r.Msg.GetEntityId(), Limit: size, Offset: off})
	if err != nil {
		return nil, err
	}
	c := got.Counts
	out := &alertsv1.ListAlertsResponse{Unread: int32(c.Unread), Watches: int32(got.Watches), Member: got.Member,
		Counts: &alertsv1.Counts{All: int32(c.Open["all"]), Contradiction: int32(c.Open["contradiction"]),
			Expiry: int32(c.Open["expiry"]), Change: int32(c.Open["change"]), Done: int32(c.Done),
			Snoozed: int32(c.Snoozed)},
		Page: &commonv1.PageResponse{Total: int64(got.Total)}}
	if next := off + len(got.Items); next < got.Total {
		out.Page.Next = strconv.Itoa(next)
	}
	for _, row := range got.Items {
		out.Alerts = append(out.Alerts, alertOf(row))
	}
	return rpc.Reply(out, nil)
}

// SetState opens, closes, reads or snoozes one of the caller's alerts and returns it.
func (h *Handler) SetState(ctx context.Context, r *connect.Request[alertsv1.SetStateRequest]) (
	*connect.Response[alertsv1.Alert], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	m := r.Msg
	switch m.GetState() {
	case "read":
		if _, err = a.one(ctx, actor, m.GetId()); err == nil {
			_, err = a.MarkRead(ctx, actor, []string{m.GetId()})
		}
	case "snoozed":
		_, err = a.Snooze(ctx, actor, m.GetId(), snoozeDays(m))
	default:
		err = a.SetState(ctx, actor, m.GetId(), m.GetState())
	}
	if err != nil {
		return nil, err
	}
	row, err := a.Get(ctx, actor, m.GetId())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(alertOf(row), nil)
}

// snoozeDays is the days of a snooze: snooze_days, else the days until snooze_until rounded up, else one.
func snoozeDays(m *alertsv1.SetStateRequest) int {
	if m.SnoozeDays != nil {
		return int(m.GetSnoozeDays())
	}
	if m.GetSnoozeUntil() != nil {
		d := time.Until(m.GetSnoozeUntil().AsTime())
		if d <= 0 {
			return 0
		}
		return int((d + 24*time.Hour - time.Nanosecond) / (24 * time.Hour))
	}
	return 1
}

// Stream sends the caller's alerts as they are raised, looking for changes every streamPoll, until the call ends. The
// interceptor binds the scope of a message only for calls with one message, so the stream does it for the team.
func (h *Handler) Stream(ctx context.Context, r *connect.Request[alertsv1.StreamRequest],
	st *connect.ServerStream[alertsv1.Alert]) error {
	sc, err := rpc.ScopeOf(ctx, r.Msg.GetScope())
	if err != nil {
		return err
	}
	ctx = scope.With(ctx, sc)
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return err
	}
	since := store.Now()
	sent := map[string]bool{}
	for {
		if _, err := a.Scan(ctx, ScanOptions{IfChanged: true}); err != nil {
			return err
		}
		rows, err := a.mine(ctx, actor, expr.Ge("created_at", since))
		if err != nil {
			return err
		}
		for _, row := range slices.Backward(rows) {
			if id := store.Str(row, "id"); !sent[id] {
				sent[id] = true
				if err := st.Send(alertOf(row)); err != nil {
					return err
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(streamPoll):
		}
	}
}

// Scan looks for changes now. Looking from another moment needs the right to change the graph.
func (h *Handler) Scan(ctx context.Context, r *connect.Request[alertsv1.ScanRequest]) (
	*connect.Response[alertsv1.ScanResponse], error) {
	a, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	m := r.Msg
	o := ScanOptions{Today: m.GetToday(), Since: m.GetSince(), Skip: m.GetSkip(), IfChanged: m.GetIfChanged()}
	if o.moved() {
		err = a.MayMove(ctx)
	}
	if err != nil {
		return nil, err
	}
	got, err := a.Scan(ctx, o)
	out := &alertsv1.ScanResponse{Events: int32(got.Events), Alerts: int32(got.Alerts), Skipped: got.Skipped,
		ByKind: map[string]int32{}}
	for k, v := range got.ByKind {
		out.ByKind[k] = int32(v)
	}
	return rpc.Reply(out, err)
}

// Count looks for changes, then returns the caller's open and unread counts and the newest unread.
func (h *Handler) Count(ctx context.Context, r *connect.Request[alertsv1.CountRequest]) (
	*connect.Response[alertsv1.CountResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	if _, err := a.Scan(ctx, ScanOptions{IfChanged: true}); err != nil {
		return nil, err
	}
	open, unread, latest, err := a.Count(ctx, actor)
	out := &alertsv1.CountResponse{Open: int32(open), Unread: int32(unread)}
	for _, row := range latest {
		out.Latest = append(out.Latest, &alertsv1.Alert{Id: store.Str(row, "id"), Kind: store.Str(row, "kind"),
			Title: store.Str(row, "title"), At: bitemporal.Stamp(store.Str(row, "created_at"))})
	}
	return rpc.Reply(out, err)
}

// MarkRead reads the caller's alerts.
func (h *Handler) MarkRead(ctx context.Context, r *connect.Request[alertsv1.MarkReadRequest]) (
	*connect.Response[alertsv1.MarkReadResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	n, err := a.MarkRead(ctx, actor, r.Msg.GetIds())
	return rpc.Reply(&alertsv1.MarkReadResponse{Read: int32(n)}, err)
}

// DoneAll closes the caller's open alerts.
func (h *Handler) DoneAll(ctx context.Context, r *connect.Request[alertsv1.DoneAllRequest]) (
	*connect.Response[alertsv1.DoneAllResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	n, err := a.DoneAll(ctx, actor, r.Msg.GetIds())
	return rpc.Reply(&alertsv1.DoneAllResponse{Done: int32(n)}, err)
}

// Extend keeps a fact that ended or is about to.
func (h *Handler) Extend(ctx context.Context, r *connect.Request[alertsv1.ExtendRequest]) (
	*connect.Response[alertsv1.ExtendResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	fid, vt, err := a.Extend(ctx, actor, r.Msg.GetId(), r.Msg.GetValidTo())
	return rpc.Reply(&alertsv1.ExtendResponse{FactId: fid, ValidTo: vt}, err)
}

// GetPrefs returns the caller's preferences.
func (h *Handler) GetPrefs(ctx context.Context, r *connect.Request[alertsv1.GetPrefsRequest]) (
	*connect.Response[alertsv1.Prefs], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	p, err := a.GetPrefs(ctx, actor)
	return rpc.Reply(prefsOf(p), err)
}

// PutPrefs changes the caller's preferences.
func (h *Handler) PutPrefs(ctx context.Context, r *connect.Request[alertsv1.PutPrefsRequest]) (
	*connect.Response[alertsv1.Prefs], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	m := r.Msg
	in := PrefsIn{Reviewed: m.Reviewed, Assigned: m.Assigned, Owned: m.Owned}
	if m.SoonDays != nil {
		d := int(m.GetSoonDays())
		in.SoonDays = &d
	}
	p, err := a.SetPrefs(ctx, actor, in)
	return rpc.Reply(prefsOf(p), err)
}

// The lookups one scan shares (ontology, entities, watches, preferences, tags, assignments, owners) and the
// pieces every alert is built from: a fact as an alert shows it, with the most recent quote that says it, and the
// event with its title.

// look is what one scan or one call reads once.
type look struct {
	knowledge.GraphView
	o        knowledge.Ontology
	docs     map[string][2]string
	members  map[string]bool
	watches  []store.Row
	prefs    map[string]store.Row
	tagged   map[string]Tag
	assigned map[string][]string
	owners   map[string]string
	due      string
}

// base reads the ontology, the entities and the review tags.
func (a *Alerts) base(ctx context.Context) (*look, error) {
	o, err := a.k.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := a.k.Store().Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	tags, err := a.k.Review().Tags(ctx)
	if err != nil {
		return nil, err
	}
	l := &look{GraphView: knowledge.GraphView{Words: o, Entities: map[string]store.Row{}, Tags: tags}, o: o,
		docs: map[string][2]string{}}
	for _, e := range rows {
		l.Entities[store.Str(e, "id")] = e
	}
	return l, nil
}

// lookups reads everything a scan needs.
func (a *Alerts) lookups(ctx context.Context) (*look, error) {
	l, err := a.base(ctx)
	if err != nil {
		return nil, err
	}
	ms, err := a.team.Members(ctx)
	if err != nil {
		return nil, err
	}
	l.members = map[string]bool{nobody: true}
	for _, m := range ms {
		l.members[m.Name] = true
	}
	if l.watches, err = a.st.Rows(ctx, Watches, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}}); err != nil {
		return nil, err
	}
	prefs, err := a.st.Rows(ctx, Prefs, store.Query{})
	if err != nil {
		return nil, err
	}
	l.prefs = map[string]store.Row{}
	for _, p := range prefs {
		l.prefs[store.Str(p, "member")] = p
	}
	if l.tagged, err = a.team.Tagged(ctx); err != nil {
		return nil, err
	}
	if l.assigned, err = a.team.Assigned(ctx); err != nil {
		return nil, err
	}
	l.owners, err = a.team.Owners(ctx)
	return l, err
}

// label is the label of a class or property, and whether there is one.
func (l *look) label(id string) (string, bool) {
	if c, ok := l.o.Class(id); ok {
		return c.Label, true
	}
	if p, ok := l.o.Property(id); ok {
		return p.Label, true
	}
	return "", false
}

// classPath is a class followed by its parents, nearest first, among the classes that exist.
func (l *look) classPath(cid string) []string {
	var out []string
	for cid != "" && !slices.Contains(out, cid) {
		c, ok := l.o.Class(cid)
		if !ok {
			break
		}
		out = append(out, cid)
		cid = c.Parent
	}
	return out
}

// isKey tells whether a property is single-valued (a key detail).
func (l *look) isKey(pid string) bool {
	p, ok := l.o.Property(pid)
	return ok && p.Cardinality == "one"
}

// Card is one fact as an alert shows it, with the words of the most recent source that says it.
type Card struct {
	ID        string                `json:"id"`
	Subject   *knowledge.EntityView `json:"subject"`
	Object    *knowledge.EntityView `json:"object"`
	Property  string                `json:"property"`
	Value     string                `json:"value"`
	Negated   bool                  `json:"negated"`
	ValidFrom basic.Text            `json:"valid_from"`
	ValidTo   basic.Text            `json:"valid_to"`
	State     string                `json:"state"`
	Review    string                `json:"review"`
	Quote     *Quote                `json:"quote,omitempty"`
}

// Quote is the words of a source that say a fact, with where they stand.
type Quote struct {
	Text     string     `json:"text"`
	Speaker  basic.Text `json:"speaker"`
	DocID    string     `json:"doc_id"`
	Start    int        `json:"start"`
	End      int        `json:"end"`
	DocTitle string     `json:"doc_title"`
	DocDate  string     `json:"doc_date"`
}

// card shows one fact, nil for none.
func (a *Alerts) card(ctx context.Context, row store.Row, l *look) (*Card, error) {
	if row == nil {
		return nil, nil
	}
	f := l.Fact(row)
	c := &Card{ID: f.ID, Subject: f.Subject, Object: f.Object, Property: f.Property.Label,
		Negated: f.AssertionStatus == "negated", ValidFrom: f.ValidFrom, ValidTo: f.ValidTo, State: f.State,
		Review: f.Review}
	if says := f.Says(); says != nil {
		c.Value = basic.Show(says)
	}
	var err error
	c.Quote, err = a.quote(ctx, f.ID, l)
	return c, err
}

// quote is the most recent source's words that say a fact, nil when no source does.
func (a *Alerts) quote(ctx context.Context, id string, l *look) (*Quote, error) {
	rows, err := a.k.EvidenceFor(ctx, id)
	if err != nil {
		return nil, err
	}
	var out *Quote
	for _, row := range rows {
		e := knowledge.EvidenceViewOf(row)
		if _, ok := l.docs[e.DocID]; !ok {
			if err := a.loadDoc(ctx, e.DocID, l); err != nil {
				return nil, err
			}
		}
		d := l.docs[e.DocID]
		if out == nil || d[1] > out.DocDate {
			out = &Quote{Text: e.Quote, Speaker: e.Speaker, DocID: e.DocID, Start: e.Start, End: e.End,
				DocTitle: d[0], DocDate: d[1]}
		}
	}
	return out, nil
}

// loadDoc remembers a document's title and date.
func (a *Alerts) loadDoc(ctx context.Context, did string, l *look) error {
	l.docs[did] = [2]string{"a source", ""}
	if a.k.Docs() == nil {
		return nil
	}
	docs, err := a.k.Docs().Documents(ctx, []string{did})
	if err != nil {
		return err
	}
	if d, ok := docs[did]; ok {
		title := d.Title
		if title == "" {
			title = d.SourceRef
		}
		date := d.Date
		if date == "" {
			date = d.CreatedAt
		}
		l.docs[did] = [2]string{title, date}
	}
	return nil
}

// sayDay writes a day as "5 Jan 2027", empty for none.
func sayDay(v string) string {
	if len(v) < 10 {
		return ""
	}
	d, err := time.Parse("2006-01-02", v[:10])
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d %s", d.Day(), d.Format("Jan 2006"))
}

// dayOf reads the day of a date or instant.
func dayOf(v string) time.Time {
	if len(v) < 10 {
		return time.Time{}
	}
	d, _ := time.Parse("2006-01-02", v[:10])
	return d
}

// A person's alerts: the list with its counts, the bell's count, read, done, snooze, keeping an ended fact, and
// the person's preferences. An alert's read state is its notification's, so the inbox and the alerts screen agree.

// Counts are a person's open alerts by kind, unread, done and snoozed.
type Counts struct {
	Open    map[string]int
	Unread  int
	Done    int
	Snoozed int
}

// Listing is one page of a person's alerts.
type Listing struct {
	Items   []store.Row
	Total   int
	Counts  Counts
	Watches int
	Member  bool
}

// ListQuery selects alerts: by kind, state (open, done, snoozed or all, open by default) and entity.
type ListQuery struct {
	Kind     string
	State    string
	EntityID string
	Limit    int
	Offset   int
}

// readMap is the read state of the alerts' notifications.
func (a *Alerts) readMap(ctx context.Context, rows []store.Row) (map[string]bool, error) {
	var ids []string
	for _, r := range rows {
		if n := store.Str(r, "notification_id"); n != "" {
			ids = append(ids, n)
		}
	}
	if len(ids) == 0 {
		return map[string]bool{}, nil
	}
	return a.team.ReadState(ctx, ids)
}

// mine reads a person's alerts, newest first, with read and snoozed filled in.
func (a *Alerts) mine(ctx context.Context, actor string, where expr.Expr) ([]store.Row, error) {
	rows, err := a.st.Rows(ctx, alertRows, store.Query{Where: expr.And(expr.Eq("member", actor), where),
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	read, err := a.readMap(ctx, rows)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	for _, r := range rows {
		rd, ok := read[store.Str(r, "notification_id")]
		r["read"] = rd || !ok
		su := store.Str(r, "snoozed_until")
		r["snoozed"] = su != "" && su > now
	}
	return rows, nil
}

// keep tells whether an alert is in a state.
func keep(r store.Row, state string) bool {
	switch state {
	case "done":
		return store.Str(r, "state") == "done"
	case "snoozed":
		return store.Bool(r, "snoozed")
	case "all":
		return true
	}
	return store.Str(r, "state") == "open" && !store.Bool(r, "snoozed")
}

// countsOf counts alerts: open by kind (and unread), done and snoozed.
func countsOf(rows []store.Row) Counts {
	c := Counts{Open: map[string]int{"all": 0}}
	for _, k := range Kinds {
		c.Open[k] = 0
	}
	for _, r := range rows {
		switch {
		case store.Str(r, "state") == "done":
			c.Done++
		case store.Bool(r, "snoozed"):
			c.Snoozed++
		default:
			c.Open[store.Str(r, "kind")]++
			c.Open["all"]++
			if !store.Bool(r, "read") {
				c.Unread++
			}
		}
	}
	return c
}

// List returns a person's alerts, newest first, with counts per kind.
func (a *Alerts) List(ctx context.Context, actor string, q ListQuery) (Listing, error) {
	rows, err := a.mine(ctx, actor, nil)
	if err != nil {
		return Listing{}, err
	}
	c := countsOf(rows)
	var items []store.Row
	for _, r := range rows {
		if keep(r, q.State) && (q.Kind == "" || store.Str(r, "kind") == q.Kind) &&
			(q.EntityID == "" || store.Str(r, "entity_id") == q.EntityID) {
			items = append(items, r)
		}
	}
	out := Listing{Total: len(items), Counts: c}
	if q.Limit <= 0 {
		q.Limit = 200
	}
	lo := min(q.Offset, len(items))
	out.Items = items[lo:min(len(items), lo+q.Limit)]
	if out.Watches, err = a.st.Count(ctx, Watches, expr.Eq("member", actor)); err != nil {
		return Listing{}, err
	}
	m, err := memberOf(ctx, a.team, actor)
	out.Member = m != nil
	return out, err
}

// Count returns a person's open and unread alerts (snoozed ones left out) and the five newest unread.
func (a *Alerts) Count(ctx context.Context, actor string) (int, int, []store.Row, error) {
	rows, err := a.mine(ctx, actor, expr.Eq("state", "open"))
	if err != nil {
		return 0, 0, nil, err
	}
	open, unread := 0, []store.Row{}
	for _, r := range rows {
		if store.Bool(r, "snoozed") {
			continue
		}
		open++
		if !store.Bool(r, "read") {
			unread = append(unread, r)
		}
	}
	return open, len(unread), unread[:min(5, len(unread))], nil
}

// one reads one of the caller's alerts.
func (a *Alerts) one(ctx context.Context, actor, aid string) (store.Row, error) {
	r, err := a.st.Get(ctx, alertRows, aid)
	if err != nil {
		return nil, err
	}
	if r == nil || store.Str(r, "member") != actor {
		return nil, fault.Missing(aid)
	}
	return r, nil
}

// Get returns one of the caller's alerts with its read and snoozed state.
func (a *Alerts) Get(ctx context.Context, actor, aid string) (store.Row, error) {
	if _, err := a.one(ctx, actor, aid); err != nil {
		return nil, err
	}
	rows, err := a.mine(ctx, actor, expr.Eq("id", aid))
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// MarkRead marks the caller's alerts read (all of them when ids is empty) and returns how many were unread.
func (a *Alerts) MarkRead(ctx context.Context, actor string, ids []string) (int, error) {
	var where expr.Expr
	if len(ids) > 0 {
		where = expr.In("id", ids...)
	}
	rows, err := a.st.Rows(ctx, alertRows, store.Query{Where: expr.And(expr.Eq("member", actor), where),
		Cols: []string{"notification_id"}})
	if err != nil {
		return 0, err
	}
	var nids []string
	for _, r := range rows {
		if n := store.Str(r, "notification_id"); n != "" {
			nids = append(nids, n)
		}
	}
	if len(nids) == 0 {
		return 0, nil
	}
	return a.team.MarkRead(ctx, nids)
}

// SetState opens or closes one of the caller's alerts, done also reads it.
func (a *Alerts) SetState(ctx context.Context, actor, aid, state string) error {
	if state != "open" && state != "done" {
		return fault.Invalid("state is open or done")
	}
	if _, err := a.one(ctx, actor, aid); err != nil {
		return err
	}
	vals := store.Row{"state": state, "done_at": nil, "snoozed_until": nil}
	if state == "done" {
		vals["done_at"] = store.Now()
	}
	if _, err := a.st.Update(ctx, alertRows, expr.Eq("id", aid), "", vals); err != nil {
		return err
	}
	if state == "done" {
		_, err := a.MarkRead(ctx, actor, []string{aid})
		return err
	}
	return nil
}

// DoneAll closes the caller's open alerts (those of ids, or all) and reads them.
func (a *Alerts) DoneAll(ctx context.Context, actor string, ids []string) (int, error) {
	if _, err := a.MarkRead(ctx, actor, ids); err != nil {
		return 0, err
	}
	w := []expr.Expr{expr.Eq("member", actor), expr.Eq("state", "open")}
	if len(ids) > 0 {
		w = append(w, expr.In("id", ids...))
	}
	return a.st.Update(ctx, alertRows, expr.And(w...), "", store.Row{"state": "done", "done_at": store.Now()})
}

// Snooze hides one of the caller's alerts for days (0 wakes it up, at most 90) and returns until when.
func (a *Alerts) Snooze(ctx context.Context, actor, aid string, days int) (string, error) {
	if days < 0 || days > 90 {
		return "", fault.Invalid("days is 0 to 90")
	}
	if _, err := a.one(ctx, actor, aid); err != nil {
		return "", err
	}
	var until any
	if days > 0 {
		until = time.Now().UTC().Add(time.Duration(days)*24*time.Hour).Format("2006-01-02T15:04:05.000") + "+00:00"
	}
	if _, err := a.st.Update(ctx, alertRows, expr.Eq("id", aid), "", store.Row{"snoozed_until": until,
		"state": "open"}); err != nil {
		return "", err
	}
	if days > 0 {
		_, err := a.MarkRead(ctx, actor, []string{aid})
		return until.(string), err
	}
	return "", nil
}

// extendable returns the fact of an alert the caller may keep: their own expiry alert, about a fact still on
// record as it was.
func (a *Alerts) extendable(ctx context.Context, actor, aid string) (store.Row, error) {
	al, err := a.one(ctx, actor, aid)
	if err != nil {
		return nil, err
	}
	ev, fid := store.Str(al, "event"), store.Str(al, "fact_id")
	if (ev != "expired" && ev != "expiring" && ev != "ended") || fid == "" {
		return nil, fault.Invalid("only a fact that ended or is about to end can be extended")
	}
	f, err := a.fact(ctx, fid)
	if err != nil {
		return nil, err
	}
	if st := store.Str(f, "status"); f == nil || (st != "committed" && st != "superseded") {
		return nil, fault.Invalid("this fact is no longer on record as it was")
	}
	return f, nil
}

// Extend answers an expiry alert when the fact still holds: its end moves to a later day (validTo), or goes. It
// closes the alert.
func (a *Alerts) Extend(ctx context.Context, actor, aid, validTo string) (string, string, error) {
	f, err := a.extendable(ctx, actor, aid)
	if err != nil {
		return "", "", err
	}
	fid := store.Str(f, "id")
	vt, err := bitemporal.NormTime(validTo)
	if err != nil {
		return "", "", fault.Invalid("%v", err)
	}
	if vf := store.Str(f, "valid_from"); vt != "" && (vt <= bitemporal.Today() || (vf != "" && vt <= vf)) {
		return "", "", fault.Invalid("the new end must be a day in the future")
	}
	why := "still holds: end removed"
	if vt != "" {
		why = "still holds: end moved to " + vt
	}
	if err := a.k.KeepHolding(ctx, fid, vt, actor, why); err != nil {
		return "", "", err
	}
	return fid, vt, a.SetState(ctx, actor, aid, "done")
}

// PrefsIn changes preferences, nil fields stay.
type PrefsIn struct {
	Reviewed *bool
	Assigned *bool
	Owned    *bool
	SoonDays *int
}

// GetPrefs returns a person's preferences, the defaults where they set none.
func (a *Alerts) GetPrefs(ctx context.Context, actor string) (Preferences, error) {
	row, err := a.st.Get(ctx, Prefs, actor)
	if err != nil {
		return Preferences{}, err
	}
	return preferencesOf(row), nil
}

// SetPrefs changes a person's preferences and returns them.
func (a *Alerts) SetPrefs(ctx context.Context, actor string, in PrefsIn) (Preferences, error) {
	if in.SoonDays != nil && (*in.SoonDays < 0 || *in.SoonDays > maxSoon) {
		return Preferences{}, fault.Invalid("soon_days is 0 to %d", maxSoon)
	}
	vals := store.Row{"updated_at": store.Now()}
	for k, v := range map[string]*bool{"reviewed": in.Reviewed, "assigned": in.Assigned, "owned": in.Owned} {
		if v != nil {
			vals[k] = *v
		}
	}
	if in.SoonDays != nil {
		vals["soon_days"] = *in.SoonDays
	}
	n, err := a.st.Update(ctx, Prefs, expr.Eq("member", actor), "", vals)
	if err != nil {
		return Preferences{}, err
	}
	if n == 0 {
		vals["member"] = actor
		if _, err := a.st.Insert(ctx, Prefs, vals); err != nil {
			return Preferences{}, err
		}
	}
	return a.GetPrefs(ctx, actor)
}

// The seams to the team and review side (the review domain owns them): who is on the team, who confirmed or edited
// a fact, who has it assigned, who owns a class, the in-app notifications that carry an alert's read state and the
// team's event feed. memTeam serves tests and a process that runs without the review domain.

// Member is somebody on the team.
type Member struct{ Name string }

// Tag is a review tag with who set it.
type Tag struct {
	Tag string
	By  string
}

// Notification is one in-app notification.
type Notification struct {
	ID     string
	Member string
	Kind   string
	Text   string
	Link   string
	Actor  string
	Read   bool
}

// Team is what alerts needs of the team and review side. Notify stores the notification under its ID when it has one.
type Team interface {
	Members(ctx context.Context) ([]Member, error)
	Tagged(ctx context.Context) (map[string]Tag, error)
	Assigned(ctx context.Context) (map[string][]string, error)
	Owners(ctx context.Context) (map[string]string, error)
	Notify(ctx context.Context, n Notification) (string, error)
	ReadState(ctx context.Context, ids []string) (map[string]bool, error)
	MarkRead(ctx context.Context, ids []string) (int, error)
	Event(ctx context.Context, kind, actor, text, link, targetID string) error
}

// memberOf finds a member by name, case and surrounding space ignored, as team.member does.
func memberOf(ctx context.Context, t Team, name string) (*Member, error) {
	if strings.TrimSpace(name) == "" {
		return nil, nil
	}
	ms, err := t.Members(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		if textutil.SameName(m.Name, name) {
			return &m, nil
		}
	}
	return nil, nil
}

// memTeam keeps the team, tags, assignments, owners, notifications and events in memory.
type memTeam struct {
	mu       sync.Mutex
	members  []Member
	tags     map[string]Tag
	assigned map[string][]string
	owners   map[string]string
	notes    []Notification
	Events   []store.Row
}

// newMemTeam makes an empty team.
func newMemTeam() *memTeam {
	return &memTeam{tags: map[string]Tag{}, assigned: map[string][]string{}, owners: map[string]string{}}
}

// AddMember adds a person with a role.
func (m *memTeam) AddMember(name string) *memTeam {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.members = append(m.members, Member{Name: name})
	slices.SortFunc(m.members, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
	return m
}

// SetTag records a review tag of a target by a person.
func (m *memTeam) SetTag(targetID, tag, by string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tags[targetID] = Tag{Tag: tag, By: by}
}

// Assign gives a target to a person.
func (m *memTeam) Assign(targetID, who string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.assigned[targetID] = append(m.assigned[targetID], who)
}

// Own makes a person the owner of a class.
func (m *memTeam) Own(classID, who string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.owners[classID] = who
}

// Members lists the members by name.
func (m *memTeam) Members(context.Context) ([]Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.members), nil
}

// Tagged returns the ACCEPTED and REVIEWED tags by target.
func (m *memTeam) Tagged(context.Context) (map[string]Tag, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Tag{}
	for k, t := range m.tags {
		if t.Tag == "ACCEPTED" || t.Tag == "REVIEWED" {
			out[k] = t
		}
	}
	return out, nil
}

// Assigned returns the open assignments: target to assignees.
func (m *memTeam) Assigned(context.Context) (map[string][]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]string{}
	for k, v := range m.assigned {
		out[k] = slices.Clone(v)
	}
	return out, nil
}

// Owners returns the owner of each owned class.
func (m *memTeam) Owners(context.Context) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	maps.Copy(out, m.owners)
	return out, nil
}

// Notify stores an unread notification and returns its id.
func (m *memTeam) Notify(_ context.Context, n Notification) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n.ID == "" {
		n.ID = textutil.NewID("not")
	}
	m.notes = append(m.notes, n)
	return n.ID, nil
}

// Notifications lists a person's notifications, newest first.
func (m *memTeam) Notifications(member string) []Notification {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Notification
	for _, v := range slices.Backward(m.notes) {
		if v.Member == member {
			out = append(out, v)
		}
	}
	return out
}

// ReadState returns whether each known notification was read.
func (m *memTeam) ReadState(_ context.Context, ids []string) (map[string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]bool{}
	for _, n := range m.notes {
		if slices.Contains(ids, n.ID) {
			out[n.ID] = n.Read
		}
	}
	return out, nil
}

// MarkRead marks notifications read and returns how many were unread.
func (m *memTeam) MarkRead(_ context.Context, ids []string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for i := range m.notes {
		if slices.Contains(ids, m.notes[i].ID) && !m.notes[i].Read {
			m.notes[i].Read = true
			n++
		}
	}
	return n, nil
}

// Event appends to the team's event feed.
func (m *memTeam) Event(_ context.Context, kind, actor, text, link, targetID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Events = append(m.Events, store.Row{"kind": kind, "actor": actor, "text": text, "link": link,
		"target_id": targetID})
	return nil
}

// Who hears about an event, delivering the alerts, and the scan that finds the events.

// reasons are why each person hears about an event, in the order they were first named.
type reasons struct {
	order []string
	why   map[string][]Why
}

// add gives a person a reason.
func (r *reasons) add(member string, w Why) {
	if _, ok := r.why[member]; !ok {
		r.order = append(r.order, member)
	}
	r.why[member] = append(r.why[member], w)
}

// Why is one reason a person hears about an event: a watch, or what they did with the fact, its entity or its class.
type Why struct {
	Type       string `json:"type"`
	Text       string `json:"text"`
	WatchID    string `json:"watch_id,omitempty"`
	TargetKind string `json:"target_kind,omitempty"`
	TargetID   string `json:"target_id,omitempty"`
}

// hearer is one person who hears about an event, with why.
type hearer struct {
	member string
	why    []Why
}

// watchHit tells whether a watch covers an event.
func (l *look) watchHit(w store.Row, ev *event, path []string) bool {
	k, t := store.Str(w, "target_kind"), store.Str(w, "target_id")
	switch k {
	case "entity":
		return l.about(ev, t) || (t != "" && l.resolveEntity(k, t) == ev.ObjectID && store.Str(w, "scope") == "all" &&
			ev.Event != "added")
	case "class":
		return slices.Contains(path, t)
	case "property":
		return t == ev.PropertyID
	case "fact":
		return t != "" && (t == ev.FactID || t == ev.OtherFactID)
	}
	return false
}

// entIDs are the entities whose watchers hear about an event.
func (ev *event) entIDs() map[string]bool {
	if ev.watchIDs != nil {
		return ev.watchIDs
	}
	return map[string]bool{ev.EntityID: true}
}

// about tells whether an event is about a watched entity, or about the one it was merged into.
func (l *look) about(ev *event, t string) bool {
	ids := ev.entIDs()
	return ids[t] || ids[l.resolveEntity("entity", t)]
}

// isState tells whether an event is a state that every scan checks, rather than news from the log.
func isState(name string) bool {
	return name == "conflict" || name == "expiring" || name == "expired"
}

// covers tells whether a watch covers an event: its target, its kinds, its start and its scope.
func (l *look) covers(w store.Row, ev *event, path []string) bool {
	if !l.watchHit(w, ev, path) {
		return false
	}
	if kinds := store.Strings(w, "kinds"); len(kinds) > 0 && !slices.Contains(kinds, ev.Kind) {
		return false
	}
	if !isState(ev.Event) && store.Str(w, "created_at") > ev.At {
		return false
	}
	k := store.Str(w, "target_kind")
	if entityEvents[ev.Event] || (k != "entity" && k != "class") {
		return true
	}
	switch store.Str(w, "scope") {
	case "key":
		return l.isKey(ev.PropertyID)
	case "custom":
		return slices.Contains(store.Strings(w, "properties"), ev.PropertyID)
	}
	return true
}

// watchWhy is the reason a watch gives, false when the watch does not cover the event.
func (l *look) watchWhy(w store.Row, ev *event, path []string, ent store.Row) (Why, bool) {
	k, t := store.Str(w, "target_kind"), store.Str(w, "target_id")
	if !l.covers(w, ev, path) {
		return Why{}, false
	}
	label := "this fact"
	if lab, ok := l.label(t); ok && (k == "class" || k == "property") {
		label = lab
	} else if k == "entity" {
		label = nameOr(ent)
	}
	if k == "entity" && !l.about(ev, t) {
		label = nameOr(l.Resolve(t))
	}
	text := "You watch " + label
	if k == "class" {
		text = "You watch every " + label
	}
	return Why{Type: "watch", WatchID: store.Str(w, "id"), TargetKind: k, TargetID: t, Text: text}, true
}

// nameOr is an entity's name, "None" when there is no entity.
func nameOr(e store.Row) string {
	if e == nil {
		return "None"
	}
	return store.Str(e, "name")
}

// audience is who hears about an event and why.
func (a *Alerts) audience(ev *event, l *look) []hearer {
	r := &reasons{why: map[string][]Why{}}
	ent := l.Entities[ev.EntityID]
	path := l.classPath(store.Str(ent, "class_id"))
	for _, w := range l.watches {
		if why, ok := l.watchWhy(w, ev, path, ent); ok {
			r.add(store.Str(w, "member"), why)
		}
	}
	if endsAFact[ev.Event] {
		l.reviewers(ev, path, r)
	}
	var out []hearer
	for _, m := range r.order {
		if !l.members[m] || m == ev.By {
			continue
		}
		pf := preferencesOf(l.prefs[m])
		var why []Why
		for _, w := range r.why[m] {
			if w.Type == "watch" || pf.wants(w.Type) {
				why = append(why, w)
			}
		}
		if days := ev.Payload.Days; ev.Event == "expiring" && days != nil && *days > pf.SoonDays {
			continue
		}
		if len(why) > 0 {
			out = append(out, hearer{member: m, why: why})
		}
	}
	return out
}

// reviewers adds who confirmed or edited the fact, who has it or its entity assigned and the class owner.
func (l *look) reviewers(ev *event, path []string, r *reasons) {
	if tag, ok := l.tagged[ev.FactID]; ok && tag.By != "" {
		text := "You edited this fact"
		if tag.Tag == "ACCEPTED" {
			text = "You confirmed this fact"
		}
		r.add(tag.By, Why{Type: "reviewed", Text: text})
	}
	who := map[string]bool{}
	for _, x := range append(slices.Clone(l.assigned[ev.FactID]), l.assigned[ev.EntityID]...) {
		who[x] = true
	}
	names := make([]string, 0, len(who))
	for x := range who {
		names = append(names, x)
	}
	sort.Strings(names)
	for _, x := range names {
		r.add(x, Why{Type: "assigned", Text: "It is assigned to you"})
	}
	if ev.Kind != "contradiction" && ev.Kind != "expiry" {
		return
	}
	for _, cid := range path {
		if o, ok := l.owners[cid]; ok {
			c, _ := l.o.Class(cid)
			r.add(o, Why{Type: "owned", Text: "You own " + c.Label})
			return
		}
	}
}

// Preferences say which reasons besides their watches a person wants to hear about, and how many days ahead of its
// end a fact is news.
type Preferences struct {
	Reviewed bool `json:"reviewed"`
	Assigned bool `json:"assigned"`
	Owned    bool `json:"owned"`
	SoonDays int  `json:"soon_days"`
}

// wants tells whether a person hears about events for a reason.
func (p Preferences) wants(reason string) bool {
	switch reason {
	case "reviewed":
		return p.Reviewed
	case "assigned":
		return p.Assigned
	case "owned":
		return p.Owned
	}
	return false
}

// preferencesOf reads a stored preferences row. What a person did not set has its default.
func preferencesOf(row store.Row) Preferences {
	out := Preferences{Reviewed: true, Assigned: true, Owned: true, SoonDays: 14}
	for k, to := range map[string]*bool{"reviewed": &out.Reviewed, "assigned": &out.Assigned, "owned": &out.Owned} {
		if row[k] != nil {
			*to = store.Bool(row, k)
		}
	}
	if row["soon_days"] != nil {
		out.SoonDays = int(store.Int(row, "soon_days"))
	}
	return out
}

// deliver raises each event's alerts, once per person and event, with an in-app notification each.
func (a *Alerts) deliver(ctx context.Context, events []*event, l *look) (map[string]int, error) {
	made := map[string]int{}
	type todo struct {
		ev *event
		h  hearer
	}
	var work []todo
	for _, ev := range events {
		for _, h := range a.audience(ev, l) {
			work = append(work, todo{ev, h})
		}
	}
	if len(work) == 0 {
		return made, nil
	}
	have, err := a.raised(ctx, events)
	if err != nil {
		return nil, err
	}
	for _, w := range work {
		k := w.h.member + "\x00" + w.ev.Dedupe
		if have[k] {
			continue
		}
		have[k] = true
		fresh, err := a.raise(ctx, w.ev, w.h)
		if err != nil {
			return nil, err
		}
		if fresh {
			made[w.ev.Kind]++
			telemetry.Count("argus.alerts.raised", 1, map[string]string{"kind": w.ev.Kind})
		}
	}
	return made, nil
}

// raised returns the (member, dedupe) pairs already raised for these events.
func (a *Alerts) raised(ctx context.Context, events []*event) (map[string]bool, error) {
	keys := map[string]bool{}
	for _, ev := range events {
		keys[ev.Dedupe] = true
	}
	list := make([]any, 0, len(keys))
	for k := range keys {
		list = append(list, k)
	}
	have := map[string]bool{}
	for k := 0; k < len(list); k += 300 {
		rows, err := a.st.Rows(ctx, alertRows, store.Query{Where: expr.In("dedupe", list[k:min(len(list), k+300)]...),
			Cols: []string{"member", "dedupe"}})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			have[store.Str(r, "member")+"\x00"+store.Str(r, "dedupe")] = true
		}
	}
	return have, nil
}

// raise writes one alert and its notification, both or neither. It returns false when another process raised the same
// alert first, and then notifies nobody.
func (a *Alerts) raise(ctx context.Context, ev *event, h hearer) (bool, error) {
	aid, nid := textutil.NewID("alr"), textutil.NewID("not")
	err := a.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := a.st.Insert(ctx, alertRows, store.Row{"id": aid, "member": h.member, "kind": ev.Kind,
			"event": ev.Event, "title": ev.Title, "fact_id": basic.NilIfBlank(ev.FactID),
			"other_fact_id": basic.NilIfBlank(ev.OtherFactID), "entity_id": basic.NilIfBlank(ev.EntityID),
			"property_id": basic.NilIfBlank(ev.PropertyID), "payload": store.Normalize(ev.Payload),
			"why": store.Normalize(h.why), "dedupe": ev.Dedupe,
			"notification_id": nid, "state": "open", "event_at": ev.At}); err != nil {
			return err
		}
		_, err := a.team.Notify(ctx, Notification{ID: nid, Member: h.member, Kind: "alert", Text: ev.Title,
			Link: "#/alerts/" + aid, Actor: cmp.Or(ev.By, "Change alerts")})
		return err
	})
	if errors.Is(err, db.ErrDuplicate) {
		return false, nil
	}
	return err == nil, err
}

// ScanOptions say how a scan runs: Today moves the clock for end dates, Since replays the version log from a past
// transaction time (alerts already raised are not raised again), Skip leaves events out, IfChanged skips the scan
// when nothing was written since the last one. A scan with Today or Since raises alerts and closes no fact, and what
// Skip leaves out is still news for the next scan.
type ScanOptions struct {
	Today     string
	Since     string
	Skip      []string
	IfChanged bool
}

// moved tells whether the scan looks from another moment than now.
func (o ScanOptions) moved() bool {
	return o.Today != "" || o.Since != ""
}

// ScanResult is what a scan did.
type ScanResult struct {
	Events  int
	Alerts  int
	ByKind  map[string]int
	Skipped string
}

// stamp is the newest version, the day, the open contradictions, the watches and the preferences, which say whether
// a scan can find anything the last one did not. It is read on every look at the bell, so it stays a few small reads.
func (a *Alerts) stamp(ctx context.Context) (string, error) {
	n, err := a.newest(ctx)
	if err != nil {
		return "", err
	}
	open, err := a.openConflicts(ctx)
	if err != nil {
		return "", err
	}
	watches, err := a.st.Rows(ctx, Watches, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return "", err
	}
	prefs, err := a.st.Rows(ctx, Prefs, store.Query{Order: []expr.Order{expr.Asc("member")}})
	if err != nil {
		return "", err
	}
	h := sha256.New()
	err = json.NewEncoder(h).Encode([]any{n, a.sh.clock()[:10], open, watches, prefs})
	return hex.EncodeToString(h.Sum(nil)), err
}

// unscanned says why nothing is looked for in a context, empty when it is.
func unscanned(ctx context.Context) string {
	switch {
	case store.ViewOf(ctx) != nil:
		return "looking at the past"
	case scope.Visiting(ctx):
		return "nobody made this namespace"
	}
	return ""
}

// Scan finds what changed since the last scan and tells the people concerned. It remembers the state from before
// the scan, so a write that lands while it runs is looked at by the next one.
func (a *Alerts) Scan(ctx context.Context, o ScanOptions) (_ ScanResult, err error) {
	ctx, done := telemetry.Work(ctx, "alerts", "scan")
	defer func() { done(err) }()
	if why := unscanned(ctx); why != "" {
		return ScanResult{Skipped: why}, nil
	}
	for _, at := range []*string{&o.Today, &o.Since} {
		t, err := bitemporal.NormTime(*at)
		if err != nil {
			return ScanResult{}, fault.Invalid("%v", err)
		}
		*at = t
	}
	at := a.sh.of(a.st.Scope())
	at.mu.Lock()
	defer at.mu.Unlock()
	s, err := a.stamp(ctx)
	if err != nil {
		return ScanResult{}, err
	}
	if o.IfChanged && !o.moved() && at.last.stamp == s && (at.last.due == "" || a.sh.clock() < at.last.due) {
		return ScanResult{Skipped: "nothing new"}, nil
	}
	l, err := a.lookups(ctx)
	if err != nil {
		return ScanResult{}, err
	}
	res, whole, err := a.scan(ctx, l, o)
	if err == nil && whole && !o.moved() {
		at.last = seen{stamp: s, due: l.due}
	}
	return res, err
}

// scan runs one scan under the lock and tells whether it was whole, with no news left out or still to be read.
func (a *Alerts) scan(ctx context.Context, l *look, o ScanOptions) (ScanResult, bool, error) {
	events, read, err := a.found(ctx, l, o)
	if err != nil {
		return ScanResult{}, false, err
	}
	kept, whole := leaveOut(events, o.Skip)
	whole = whole && !read.behind
	made := map[string]int{}
	if len(l.members) > 0 {
		if made, err = a.deliver(ctx, kept, l); err != nil {
			return ScanResult{}, false, err
		}
	}
	if !o.moved() {
		if err := a.closeEnded(ctx, kept); err != nil {
			return ScanResult{}, false, err
		}
	}
	if read.cursor != nil && whole {
		if err := a.st.KVSet(ctx, cursorKey, *read.cursor); err != nil {
			return ScanResult{}, false, err
		}
	}
	n := 0
	for _, v := range made {
		n += v
	}
	return ScanResult{Events: len(kept), Alerts: n, ByKind: made}, whole, nil
}

// found collects the events of a scan, and how far it read the log.
func (a *Alerts) found(ctx context.Context, l *look, o ScanOptions) ([]*event, progress, error) {
	events, err := a.expiries(ctx, l, cmp.Or(o.Today, a.sh.clock()))
	if err != nil {
		return nil, progress{}, err
	}
	logged, read, err := a.fromLog(ctx, l, o.Since)
	if err != nil {
		return nil, progress{}, err
	}
	open, err := a.conflicts(ctx, l)
	if err != nil {
		return nil, progress{}, err
	}
	events, err = a.tidy(ctx, append(append(events, logged...), open...), l)
	return events, read, err
}

// leaveOut drops the events of some names and tells whether all news from the log stayed. States come back with the
// next scan by themselves.
func leaveOut(events []*event, skip []string) ([]*event, bool) {
	kept, whole := events[:0:0], true
	for _, e := range events {
		if !slices.Contains(skip, e.Event) {
			kept = append(kept, e)
			continue
		}
		whole = whole && isState(e.Event)
	}
	return kept, whole
}

// The demo seed: watches for the demo team, then a few new calls read through the normal pipeline, so the alerts
// screen opens with real alerts in it (a plan change, a denial of a fact someone had confirmed, a denial of one
// nobody had, a new seat count, a subscription that ends in a few days and a fact that ended). Reading a call is
// the ingest and extraction domains' work, so it comes in through the Pipeline seam.

// DemoCall is one call the demo reads: a transcript of one agent turn.
type DemoCall struct {
	Ref, Date, Title, Speaker, Role, Text string
}

// Pipeline reads a call into the knowledge graph (ingest, then population and the knowledge passes) and accepts a
// fact on a person's word (the review domain).
type Pipeline interface {
	Read(ctx context.Context, c DemoCall) error
	Accept(ctx context.Context, factID, by string) error
}

// demo is the state of one seeding.
type demo struct {
	a    *Alerts
	l    *look
	live []store.Row
	ents []store.Row
}

// prop is the first accepted property whose label or id holds one of the words.
func (d *demo) prop(words ...string) *knowledge.Property {
	for _, p := range d.l.o.Properties() {
		if p.Status != "accepted" {
			continue
		}
		for _, w := range words {
			if strings.Contains(strings.ToLower(p.Label), w) || strings.Contains(strings.ToLower(p.ID), w) {
				return &p
			}
		}
	}
	return nil
}

// cur lists an entity's current, open-ended statements of a property.
func (d *demo) cur(eid string, p *knowledge.Property) []store.Row {
	var out []store.Row
	if p == nil {
		return nil
	}
	for _, f := range d.live {
		if store.Str(f, "subject_id") == eid && store.Str(f, "property_id") == p.ID &&
			store.Str(f, "status") == "committed" && store.Str(f, "assertion_status") == "asserted" &&
			f["valid_to"] == nil {
			out = append(out, f)
		}
	}
	return out
}

// busiest lists the active entities by how many key details they have, most first.
func (d *demo) busiest() []string {
	n := map[string]int{}
	var order []string
	for _, f := range d.live {
		sid := store.Str(f, "subject_id")
		if !d.l.isKey(store.Str(f, "property_id")) || store.Str(d.l.Entities[sid], "status") != "active" {
			continue
		}
		if n[sid] == 0 {
			order = append(order, sid)
		}
		n[sid]++
	}
	sort.SliceStable(order, func(i, j int) bool { return n[order[i]] > n[order[j]] })
	return order
}

// name is an entity's name.
func (d *demo) name(eid string) string {
	return store.Str(d.l.Entities[eid], "name")
}

// SeedDemo seeds the demo watches and, when the graph has what it needs, reads the demo calls. It does nothing
// without a team, or when watches already exist.
func (a *Alerts) SeedDemo(ctx context.Context, p Pipeline) (map[string]any, error) {
	ms, err := a.team.Members(ctx)
	if err != nil {
		return nil, err
	}
	nw, err := a.st.Count(ctx, Watches, nil)
	if err != nil || len(ms) == 0 || nw > 0 {
		return map[string]any{}, err
	}
	d, err := a.newDemo(ctx)
	if err != nil {
		return nil, err
	}
	plan, uses := d.prop("subscribes"), d.prop("uses", "relies on")
	full, top := d.pick(plan, uses)
	if len(top) == 0 {
		return map[string]any{}, nil
	}
	if err := a.demoWatches(ctx, top); err != nil {
		return nil, err
	}
	nw, err = a.st.Count(ctx, Watches, nil)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"watches": nw}
	if plan == nil || uses == nil || len(full) == 0 {
		_, err = a.Scan(ctx, ScanOptions{})
		return out, err
	}
	calls, err := d.calls(ctx, p, full, top, plan, uses)
	if err != nil {
		return nil, err
	}
	if err := a.readCalls(ctx, p, calls); err != nil {
		return nil, err
	}
	n, err := a.st.Count(ctx, alertRows, nil)
	out["calls"], out["alerts"] = len(calls), n
	return out, err
}

// readCalls reads the demo calls one at a time, scanning after each.
func (a *Alerts) readCalls(ctx context.Context, p Pipeline, calls []DemoCall) error {
	for i, c := range calls {
		c.Ref, c.Speaker, c.Role = fmt.Sprintf("alerts-demo-%d", i+1), "Dana Agent", "agent"
		if err := p.Read(ctx, c); err != nil {
			return err
		}
		if _, err := a.Scan(ctx, ScanOptions{}); err != nil {
			return err
		}
	}
	return nil
}

// pick lists the busiest entities with a current plan and a current use, and the four busiest with those first.
func (d *demo) pick(plan, uses *knowledge.Property) ([]string, []string) {
	busy := d.busiest()
	var full, top []string
	for _, e := range busy {
		if plan != nil && len(d.cur(e, plan)) > 0 && len(d.cur(e, uses)) > 0 {
			full = append(full, e)
		}
	}
	top = append(top, full...)
	for _, e := range busy {
		if !slices.Contains(full, e) {
			top = append(top, e)
		}
	}
	return full, top[:min(4, len(top))]
}

// newDemo reads what the seed works from.
func (a *Alerts) newDemo(ctx context.Context) (*demo, error) {
	l, err := a.base(ctx)
	if err != nil {
		return nil, err
	}
	live, err := a.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.In("status", "committed",
		"superseded"), Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	ents, err := a.k.Store().Rows(ctx, knowledge.Entities, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	return &demo{a: a, l: l, live: live, ents: ents}, err
}

// demoWatches has the demo team watch the busiest entities.
func (a *Alerts) demoWatches(ctx context.Context, top []string) error {
	at := func(i int) string { return top[i%len(top)] }
	for _, w := range []struct{ who, eid, scope string }{{"George", at(0), "all"}, {"George", at(1), "all"},
		{"George", at(2), "key"}, {"Maria Keller", at(0), "all"}, {"Tomás Ortiz", at(1), "key"},
		{"Priya Nair", at(0), "key"}} {
		m, err := memberOf(ctx, a.team, w.who)
		if err != nil {
			return err
		}
		if m == nil {
			continue
		}
		n, err := a.st.Count(ctx, Watches, expr.And(expr.Eq("member", w.who), expr.Eq("target_id", w.eid)))
		if err != nil {
			return err
		}
		if n == 0 {
			if _, err := a.Watch(ctx, w.who, WatchIn{Kind: "entity", ID: w.eid, Scope: w.scope}); err != nil {
				return err
			}
		}
	}
	return nil
}

// day is today moved by n days.
func day(n int) string {
	return time.Now().AddDate(0, 0, n).Format("2006-01-02")
}

// calls accepts the fact the first call will deny (after the baseline scan) and writes the demo calls.
func (d *demo) calls(ctx context.Context, p Pipeline, full, top []string, plan, uses *knowledge.Property) (
	[]DemoCall, error) {
	pick := append(append(append([]string{}, full...), top...), top...)
	a1, a2, a3 := pick[0], pick[1], pick[2]
	used := d.cur(a1, uses)[0]
	if err := p.Accept(ctx, store.Str(used, "id"), "George"); err != nil {
		return nil, err
	}
	if _, err := d.a.Scan(ctx, ScanOptions{}); err != nil {
		return nil, err
	}
	curPlan := store.Str(d.cur(a1, plan)[0], "object_id")
	newPlan := d.otherPlan(curPlan)
	calls := []DemoCall{
		d.call(a1, day(-3), fmt.Sprintf("Thanks for the update. %s is on %s.", d.name(a1), newPlan)),
		d.call(a1, day(-2), fmt.Sprintf("We checked with their admin. %s does not use %s.", d.name(a1),
			d.name(store.Str(used, "object_id"))))}
	if seat := d.prop("seat"); seat != nil && len(d.cur(a2, seat)) > 0 {
		v, err := strconv.ParseFloat(cmp.Or(store.Str(d.cur(a2, seat)[0], "value_norm"), "100"), 64)
		if err != nil {
			v = 100
		}
		calls = append(calls, d.call(a2, day(-2), fmt.Sprintf("They are growing fast. %s has %d seats.",
			d.name(a2), int(v)+85)))
	}
	if cp := d.cur(a3, plan); len(cp) > 0 && a3 != a1 {
		calls = append(calls, d.call(a3, day(-1), fmt.Sprintf("%s is on %s until %s.", d.name(a3),
			d.name(store.Str(cp[0], "object_id")), day(6))))
	}
	return d.denials(calls, used, uses, a1, a2, a3), nil
}

// denials adds a fact that ends today and a denial of a fact nobody confirmed, which the later call ends.
func (d *demo) denials(calls []DemoCall, used store.Row, uses *knowledge.Property, a1, a2, a3 string) []DemoCall {
	verb := "uses"
	if uses.Label == "uses" || uses.Label == "relies on" {
		verb = uses.Label
	}
	skip := map[string]bool{store.Str(used, "id"): true}
	f2 := d.firstUse([]string{a2, a3}, uses, skip)
	if f2 != nil {
		skip[store.Str(f2, "id")] = true
		sid := store.Str(f2, "subject_id")
		calls = append(calls, d.call(sid, day(-1), fmt.Sprintf("%s %s %s until %s.", d.name(sid), verb,
			d.name(store.Str(f2, "object_id")), day(0))))
	}
	if f3 := d.firstUse([]string{a2, a1, a3}, uses, skip); f3 != nil {
		sid := store.Str(f3, "subject_id")
		c := d.call(sid, day(-2), fmt.Sprintf("I asked about that. %s does not use %s.", d.name(sid),
			d.name(store.Str(f3, "object_id"))))
		calls = append(calls[:2], append([]DemoCall{c}, calls[2:]...)...)
	}
	return calls
}

// call is a demo call about an entity on a day.
func (d *demo) call(eid, date, text string) DemoCall {
	return DemoCall{Date: date, Title: "Call with " + d.name(eid), Text: text}
}

// firstUse is the first current use of the entities, in order, not skipped.
func (d *demo) firstUse(eids []string, uses *knowledge.Property, skip map[string]bool) store.Row {
	for _, e := range eids {
		for _, f := range d.cur(e, uses) {
			if !skip[store.Str(f, "id")] {
				return f
			}
		}
	}
	return nil
}

// otherPlan is the name of another active plan of the same class, the last by name.
func (d *demo) otherPlan(curPlan string) string {
	cls := store.Str(d.l.Entities[curPlan], "class_id")
	var names []store.Row
	for _, e := range d.ents {
		if store.Str(e, "status") == "active" && store.Str(e, "class_id") == cls && store.Str(e, "id") != curPlan {
			names = append(names, e)
		}
	}
	sort.SliceStable(names, func(i, j int) bool { return store.Str(names[i], "name") > store.Str(names[j], "name") })
	if len(names) == 0 {
		return d.name(curPlan)
	}
	return store.Str(names[0], "name")
}

// States, checked on every scan: open contradictions that wait for a decision and stated end dates (passed or
// near). And the tidying that makes one alert of each thing that happened.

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
		ev, err := a.mkEvent(ctx, "conflict", evIn{fact: oldF, other: newF, key: it.ID, more: Payload{
			ItemID: it.ID, Reason: it.Payload["reason"], Detail: it.Payload["detail"], Note: it.Payload["note"]}}, l)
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
			ev, err := a.mkEvent(ctx, "expiring", evIn{fact: f, key: key, more: Payload{Days: &days}}, l)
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
		if e.Event == "removed" && e.By == nw.By && e.Payload.How == "rejected" &&
			e.EntityID == nw.EntityID && e.PropertyID == nw.PropertyID {
			return e
		}
	}
	return nil
}

// The tables of the alerts schema, as the store reads and versions them.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the alerts domain.
const Schema = "alerts"

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, tables...)
}

// Watches are what each person watches: an entity, a class, a property or a fact.
var Watches = &store.Table{Name: "alert_watches", IDPrefix: "ale",
	Unique: [][]string{{"member", "target_id"}}, Columns: store.Cols(
		"id", store.Text, "member", store.Text, "target_kind", store.Text, "target_id", store.Text, "scope", store.Text,
		"properties", store.JSON, "kinds", store.JSON, "created_at", store.Stamp)}

// alertRows are the alerts raised, one per person and event.
var alertRows = &store.Table{Name: "alerts", IDPrefix: "alr",
	Unique: [][]string{{"member", "dedupe"}}, Index: []string{"dedupe"}, Columns: store.Cols(
		"id", store.Text, "member", store.Text, "kind", store.Text, "event", store.Text, "title", store.Text,
		"fact_id", store.Text, "other_fact_id", store.Text, "entity_id", store.Text, "property_id", store.Text,
		"payload", store.JSON, "why", store.JSON, "dedupe", store.Text, "notification_id", store.Text,
		"state", store.Text, "snoozed_until", store.Moment, "event_at", store.Moment, "created_at", store.Stamp,
		"done_at", store.Stamp)}

// Prefs are each person's alert preferences.
var Prefs = &store.Table{Name: "alert_prefs", Key: "member", Columns: store.Cols(
	"member", store.Text, "reviewed", store.Boolean, "assigned", store.Boolean, "owned", store.Boolean,
	"soon_days", store.Integer, "updated_at", store.Stamp)}

// tables lists every table of the schema.
var tables = []*store.Table{Watches, alertRows, Prefs}

// Events from the knowledge domain's version log: each new version of a fact or an entity since the last scan,
// compared with the version before it.

// newest is the latest transaction time in the knowledge version log, empty when there is none.
func (a *Alerts) newest(ctx context.Context) (string, error) {
	got, err := a.k.Store().Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "max", Col: "tx_from"})
	if err != nil || len(got) == 0 || got[0] == nil {
		return "", err
	}
	s, _ := got[0].(string)
	return s, nil
}

// logPage is how many versions one read of the log returns.
var logPage = 2000

// progress is how far a scan read the log: the cursor to keep once its events are delivered, nil to leave it, and
// whether it left news for the next scan because a write under way took too long.
type progress struct {
	cursor *string
	behind bool
}

// fromLog reads the versions after the cursor (since, else where the last scan stopped) and turns them into events. A
// replay from since moves no cursor, so it reads what is there. The first scan ever only sets the cursor: what is
// already there is the baseline, not news.
func (a *Alerts) fromLog(ctx context.Context, l *look, since string) ([]*event, progress, error) {
	newest, err := a.newest(ctx)
	if err != nil {
		return nil, progress{}, err
	}
	if since != "" {
		out, err := a.between(ctx, l, since, newest)
		return out, progress{}, err
	}
	v, err := a.st.KVGet(ctx, cursorKey, nil)
	if err != nil {
		return nil, progress{}, err
	}
	log := &a.sh.of(a.st.Scope()).log
	bookmark := func(ctx context.Context) (err error) {
		newest, err = a.newest(ctx)
		return err
	}
	if v == nil {
		err := log.Wait(ctx, a.k.Store(), bookmark)
		return nil, progress{cursor: &newest}, err
	}
	cursor, _ := v.(string)
	if newest <= cursor {
		return nil, progress{}, nil
	}
	if ok, err := log.Settled(ctx, a.k.Store(), bookmark); err != nil || !ok {
		return nil, progress{behind: true}, err
	}
	out, err := a.between(ctx, l, cursor, newest)
	return out, progress{cursor: &newest}, err
}

// between turns the versions that began after one transaction time and not after another into events.
func (a *Alerts) between(ctx context.Context, l *look, after, upto string) ([]*event, error) {
	news, err := a.news(ctx, after, upto)
	if err != nil {
		return nil, err
	}
	return a.versionEvents(ctx, l, news)
}

// news reads the versions of facts and entities that began after one transaction time and not after another, in the
// order of the log. It goes on from the mark of each page, since many versions can share a time.
func (a *Alerts) news(ctx context.Context, after, upto string) ([]store.Row, error) {
	if upto == "" {
		return nil, nil
	}
	from, err := following(after)
	if err != nil {
		return nil, err
	}
	to, err := following(upto)
	if err != nil {
		return nil, err
	}
	var out []store.Row
	for _, kind := range []string{"assertions", "entities"} {
		var place store.Mark
		for {
			page, err := a.k.Store().LearnedAfter(ctx, place, kind, from, to, logPage)
			if err != nil {
				return nil, err
			}
			out = append(out, page...)
			if len(page) < logPage {
				break
			}
			place = store.MarkOf(page[len(page)-1])
		}
	}
	slices.SortStableFunc(out, func(x, y store.Row) int {
		return cmp.Or(strings.Compare(store.Str(x, "tx_from"), store.Str(y, "tx_from")),
			strings.Compare(store.Str(x, "vid"), store.Str(y, "vid")))
	})
	return out, nil
}

// following is the first transaction time after another, empty for none.
func following(at string) (string, error) {
	if at == "" {
		return "", nil
	}
	c, err := bitemporal.Canon(at)
	if err != nil {
		return "", fault.Invalid("%v", err)
	}
	t, err := time.Parse(time.RFC3339Nano, c)
	if err != nil {
		return "", fault.Invalid("%v", err)
	}
	return bitemporal.Micros(t.Add(time.Microsecond)), nil
}

// versionEvents turns new versions into events.
func (a *Alerts) versionEvents(ctx context.Context, l *look, news []store.Row) ([]*event, error) {
	if len(news) == 0 {
		return nil, nil
	}
	prev, err := a.previous(ctx, news)
	if err != nil {
		return nil, err
	}
	lg, err := a.loadFactLog(ctx)
	if err != nil {
		return nil, err
	}
	var out []*event
	for _, v := range news {
		if store.Map(v, "data") == nil {
			continue
		}
		p := prev[store.Str(v, "prev_vid")]
		var evs []*event
		if store.Str(v, "kind") == "entities" {
			evs, err = a.entityEvents(ctx, v, p, l)
		} else {
			evs, err = a.factEvents(ctx, v, p, l, lg)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, evs...)
	}
	return out, nil
}

// previous reads the versions the new ones replaced, by vid.
func (a *Alerts) previous(ctx context.Context, news []store.Row) (map[string]store.Row, error) {
	var ids []any
	for _, v := range news {
		if p := store.Str(v, "prev_vid"); p != "" {
			ids = append(ids, p)
		}
	}
	out := map[string]store.Row{}
	for k := 0; k < len(ids); k += 400 {
		rows, err := a.k.Store().RawRows(ctx, store.Versions, store.Query{Where: expr.In("vid",
			ids[k:min(len(ids), k+400)]...)})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[store.Str(r, "vid")] = r
		}
	}
	return out, nil
}

// factLog is what the fact events read: the applied contradiction links by the fact they ended, and every fact.
type factLog struct {
	links map[string]store.Row
	facts map[string]store.Row
	order []store.Row
}

// loadFactLog reads the links and the facts.
func (a *Alerts) loadFactLog(ctx context.Context) (*factLog, error) {
	links, err := a.k.Links(ctx, "", "applied")
	if err != nil {
		return nil, err
	}
	rows, err := a.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Order: []expr.Order{
		expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	lg := &factLog{links: map[string]store.Row{}, facts: map[string]store.Row{}, order: rows}
	for _, l := range links {
		lg.links[store.Str(l, "b_id")] = l
	}
	for _, r := range rows {
		lg.facts[store.Str(r, "id")] = r
	}
	return lg, nil
}

// fv is one new version of a fact being read: its data, the data before, who wrote it (a person, else empty).
type fv struct {
	v, d, pd store.Row
	by       string
	l        *look
}

// mk makes the one event of a version, keyed by the fact and the version.
func (a *Alerts) mk(ctx context.Context, f *fv, name string, in evIn) ([]*event, error) {
	in.key = store.Str(f.d, "id") + ":" + store.Str(f.v, "vid")
	in.at, in.by = store.Str(f.v, "tx_from"), f.by
	ev, err := a.mkEvent(ctx, name, in, f.l)
	if err != nil {
		return nil, err
	}
	return []*event{ev}, nil
}

// factEvents reads what one new version of a fact says happened.
func (a *Alerts) factEvents(ctx context.Context, v, p store.Row, l *look, lg *factLog) ([]*event, error) {
	d := store.Map(v, "data")
	var pd store.Row
	if p != nil {
		pd = store.Map(p, "data")
	}
	if _, ok := l.o.Property(store.Str(d, "property_id")); !ok {
		return nil, nil
	}
	if as := store.Str(d, "assertion_status"); as != "asserted" && as != "negated" {
		return nil, nil
	}
	f := &fv{v: v, d: d, pd: pd, l: l}
	if store.Str(v, "author_kind") == "human" {
		f.by = store.Str(v, "author")
	}
	return a.transition(ctx, f, lg)
}

// transition reads a fact's change of status between two versions.
func (a *Alerts) transition(ctx context.Context, f *fv, lg *factLog) ([]*event, error) {
	now, was := store.Str(f.d, "status"), store.Str(f.pd, "status")
	switch {
	case was == "committed":
		return a.fromCommitted(ctx, f, now, lg)
	case now != "committed":
		return nil, nil
	case was == "superseded":
		return a.mk(ctx, f, "restored", evIn{fact: f.d})
	case was == "" || was == "pending":
		return a.mk(ctx, f, "added", evIn{fact: f.d})
	}
	return nil, nil
}

// fromCommitted reads what happened to a fact that was current: it ended, was withdrawn or was edited.
func (a *Alerts) fromCommitted(ctx context.Context, f *fv, now string, lg *factLog) ([]*event, error) {
	switch now {
	case "superseded":
		return a.ended(ctx, f, lg)
	case "retracted":
		return a.mk(ctx, f, "removed", evIn{fact: f.d, more: Payload{How: "source deleted"}})
	case "rejected":
		return a.mk(ctx, f, "removed", evIn{fact: f.d, more: Payload{How: "rejected"}})
	case "committed":
		return a.edited(ctx, f)
	}
	return nil, nil
}

// edited reads a committed fact that stays committed: a corrected value, or a new end set by a person.
func (a *Alerts) edited(ctx context.Context, f *fv) ([]*event, error) {
	changed := f.otherObject()
	for _, k := range []string{"value_norm", "property_id", "assertion_status"} {
		changed = changed || !reflect.DeepEqual(f.d[k], f.pd[k])
	}
	if changed {
		return a.mk(ctx, f, "corrected", evIn{fact: f.pd, other: f.d})
	}
	vt := store.Str(f.d, "valid_to")
	if vt != "" && vt != store.Str(f.pd, "valid_to") && f.by != "" {
		return a.mk(ctx, f, "dated", evIn{fact: f.d})
	}
	return nil, nil
}

// otherObject tells whether a fact points at another thing than before. Merging two entities, or taking that back,
// moves the facts of one to the other and says nothing new about them.
func (f *fv) otherObject() bool {
	now, was := store.Str(f.d, "object_id"), store.Str(f.pd, "object_id")
	if now == was || strings.HasPrefix(store.Str(f.v, "reason"), "undo the merge of ") {
		return false
	}
	return f.l.resolveEntity("entity", now) != f.l.resolveEntity("entity", was)
}

// sameValue tells whether two facts point at the same object or value.
func sameValue(x, y store.Row) bool {
	return reflect.DeepEqual(x["object_id"], y["object_id"]) && reflect.DeepEqual(x["value_norm"], y["value_norm"])
}

// ended reads a fact that stopped being current: retired by a newer source, denied, replaced or simply over.
func (a *Alerts) ended(ctx context.Context, f *fv, lg *factLog) ([]*event, error) {
	d, reason := f.d, store.Str(f.v, "reason")
	if reason == expiredReason {
		return nil, nil
	}
	if l := lg.links[store.Str(d, "id")]; l != nil {
		return a.mk(ctx, f, "retired", evIn{fact: d, other: lg.facts[store.Str(l, "a_id")], more: Payload{
			Reason: l["reason"], Detail: l["detail"], LinkID: store.Str(l, "id")}})
	}
	same := lg.sameOf(d)
	if strings.Contains(reason, "denied") {
		return a.mk(ctx, f, "retired", evIn{fact: d, other: latestDenial(same, d), more: Payload{
			Reason: "denial", Detail: "denied later"}})
	}
	if nxt := nextValue(same, d); nxt != nil && f.l.isKey(store.Str(d, "property_id")) {
		return a.mk(ctx, f, "replaced", evIn{fact: d, other: nxt})
	}
	vt := store.Str(d, "valid_to")
	kind := "change"
	if vt != "" && !dayOf(vt).Before(dayOf(store.Str(f.v, "tx_from")).Add(-7*24*time.Hour)) {
		kind = "expiry"
	}
	return a.mk(ctx, f, "ended", evIn{fact: d, kind: kind})
}

// sameOf lists the other facts of the same subject and property.
func (lg *factLog) sameOf(d store.Row) []store.Row {
	var same []store.Row
	for _, x := range lg.order {
		if store.Str(x, "id") != store.Str(d, "id") && store.Str(x, "subject_id") == store.Str(d, "subject_id") &&
			store.Str(x, "property_id") == store.Str(d, "property_id") {
			same = append(same, x)
		}
	}
	return same
}

// latestDenial is the newest denial of the same value, nil when there is none.
func latestDenial(same []store.Row, d store.Row) store.Row {
	var neg store.Row
	for _, x := range same {
		if store.Str(x, "assertion_status") == "negated" && sameValue(x, d) &&
			(neg == nil || store.Str(x, "created_at") > store.Str(neg, "created_at")) {
			neg = x
		}
	}
	return neg
}

// nextValue is the earliest other value of the same property that starts where the ended fact stops.
func nextValue(same []store.Row, d store.Row) store.Row {
	var best store.Row
	for _, x := range same {
		vf, vt := store.Str(x, "valid_from"), store.Str(d, "valid_to")
		st := store.Str(x, "status")
		if store.Str(x, "assertion_status") != "asserted" || (st != "committed" && st != "superseded") ||
			vf == "" || vt == "" || vf < vt || sameValue(x, d) {
			continue
		}
		if best == nil || vf < store.Str(best, "valid_from") {
			best = x
		}
	}
	return best
}

// entityEvents reads what one new version of an entity says happened: a merge, a new name or a new class.
func (a *Alerts) entityEvents(ctx context.Context, v, p store.Row, l *look) ([]*event, error) {
	d := store.Map(v, "data")
	if p == nil || store.Map(p, "data") == nil {
		return nil, nil
	}
	pd := store.Map(p, "data")
	by := ""
	if store.Str(v, "author_kind") == "human" {
		by = store.Str(v, "author")
	}
	in := evIn{entityID: store.Str(d, "id"), key: store.Str(d, "id") + ":" + store.Str(v, "vid"),
		at: store.Str(v, "tx_from"), by: by}
	name, was := store.Str(d, "name"), store.Str(pd, "name")
	switch {
	case store.Str(d, "status") == "merged" && store.Str(pd, "status") != "merged":
		into := "another entity"
		if e := l.Resolve(store.Str(d, "merged_into")); e != nil {
			into = store.Str(e, "name")
		}
		in.title, in.more.Was = was+" was merged into "+into, was
		ev, err := a.mkEvent(ctx, "merged", in, l)
		if err != nil {
			return nil, err
		}
		ev.watchIDs = map[string]bool{store.Str(d, "id"): true}
		return []*event{ev}, nil
	case name != was:
		in.title, in.more = was+" is now called "+name, Payload{Was: was, Now: name}
		return a.single(ctx, "renamed", in, l)
	case store.Str(d, "class_id") != store.Str(pd, "class_id"):
		from, to := l.classLabel(store.Str(pd, "class_id")), l.classLabel(store.Str(d, "class_id"))
		in.title, in.more = name+" moved from "+from+" to "+to, Payload{Was: from, Now: to}
		return a.single(ctx, "retyped", in, l)
	}
	return nil, nil
}

// single makes one event.
func (a *Alerts) single(ctx context.Context, name string, in evIn, l *look) ([]*event, error) {
	ev, err := a.mkEvent(ctx, name, in, l)
	if err != nil {
		return nil, err
	}
	return []*event{ev}, nil
}

// classLabel is a class's label, else its id, "None" when there is none.
func (l *look) classLabel(id string) string {
	if c, ok := l.o.Class(id); ok {
		return c.Label
	}
	if id == "" {
		return "None"
	}
	return id
}

// Watches: what a person follows (an entity, a class, a property or a fact), narrowed to key details or picked
// properties and to some kinds of alert.

// WatchIn is a watch to make or replace.
type WatchIn struct {
	Kind       string
	ID         string
	Scope      string
	Properties []string
	Kinds      []string
}

// WatchPatch changes a watch, nil fields stay.
type WatchPatch struct {
	Scope      *string
	Properties *[]string
	Kinds      *[]string
}

// validScope tells whether a watch scope is known.
func validScope(s string) bool {
	return s == "all" || s == "key" || s == "custom"
}

// knownKinds keeps the alert kinds that exist.
func knownKinds(ks []string) []any {
	out := []any{}
	for _, k := range ks {
		if slices.Contains(Kinds, k) {
			out = append(out, k)
		}
	}
	return out
}

// describe is the label and link of a watch target.
func (a *Alerts) describe(ctx context.Context, kind, tid string, l *look) (string, string, error) {
	switch kind {
	case "class", "property":
		lab, ok := l.label(tid)
		if !ok {
			lab = tid
		}
		return lab, "#/ontology/" + tid, nil
	case "entity":
		if e := l.Resolve(tid); e != nil {
			return store.Str(e, "name"), "#/entities/" + store.Str(e, "id"), nil
		}
		return tid, "#/entities/" + tid, nil
	case "fact":
		f, err := a.fact(ctx, tid)
		if err != nil || f == nil {
			return "a fact", "#/item/fact/" + tid, err
		}
		shown := l.Fact(f)
		return fmt.Sprintf("%s, %s, %s", cmp.Or(shown.SubjectName(), "?"), shown.Property.Label,
			basic.Show(shown.Says())), "#/item/fact/" + tid, nil
	}
	return tid, "", nil
}

// target checks that a watch target exists and returns its label and link.
func (a *Alerts) target(ctx context.Context, kind, tid string, l *look) (string, string, error) {
	ok := false
	switch kind {
	case "class", "property":
		_, ok = l.label(tid)
	case "entity":
		_, ok = l.Entities[tid]
	case "fact":
		f, err := a.fact(ctx, tid)
		if err != nil {
			return "", "", err
		}
		ok = f != nil
	}
	if !ok {
		return "", "", fault.Missing(tid)
	}
	return a.describe(ctx, kind, tid, l)
}

// resolveEntity follows merges from an entity id, keeping the id when there is no entity.
func (l *look) resolveEntity(kind, tid string) string {
	if kind != "entity" {
		return tid
	}
	if e := l.Resolve(tid); e != nil {
		return store.Str(e, "id")
	}
	return tid
}

// watchedAs lists the ids a watch on a target may be kept under: its own and those of the entities merged into it.
func (l *look) watchedAs(kind, tid string) []string {
	ids := []string{tid}
	if kind != "entity" {
		return ids
	}
	for id := range l.Entities {
		if id != tid && l.resolveEntity(kind, id) == tid {
			ids = append(ids, id)
		}
	}
	return ids
}

// requireMember returns the name of the caller as the team has it, and refuses one who is not on the team.
func (a *Alerts) requireMember(ctx context.Context, actor string) (string, error) {
	m, err := memberOf(ctx, a.team, actor)
	if err != nil {
		return "", err
	}
	if m == nil {
		return "", fault.Forbidden("Choose who you are first: alerts are sent to a person on the team.")
	}
	return m.Name, nil
}

// Person is the name of a caller as the team has it, whatever case and spaces they wrote it with. Somebody who is not
// on the team keeps their own.
func (a *Alerts) Person(ctx context.Context, actor string) (string, error) {
	m, err := memberOf(ctx, a.team, actor)
	if err != nil || m == nil {
		return actor, err
	}
	return m.Name, nil
}

// watchOn is a person's watch on a target, nil when there is none. One on the target itself comes before one on an
// entity that was merged into it.
func (a *Alerts) watchOn(ctx context.Context, member, kind, tid string, l *look) (store.Row, error) {
	rows, err := a.st.Rows(ctx, Watches, store.Query{Where: expr.And(expr.Eq("member", member),
		expr.In("target_id", l.watchedAs(kind, tid)...)), Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	for _, w := range rows {
		if store.Str(w, "target_id") == tid {
			return w, nil
		}
	}
	return rows[0], nil
}

// Watch makes or replaces the caller's watch on a target and returns it with its label.
func (a *Alerts) Watch(ctx context.Context, actor string, in WatchIn) (store.Row, error) {
	name, err := a.requireMember(ctx, actor)
	if err != nil {
		return nil, err
	}
	return a.WatchFor(ctx, name, in)
}

// WatchFor is Watch for somebody who need not be on the team: whoever loads a sample may not have said yet who they
// are.
func (a *Alerts) WatchFor(ctx context.Context, actor string, in WatchIn) (store.Row, error) {
	if in.Scope == "" {
		in.Scope = "all"
	}
	if !slices.Contains([]string{"entity", "class", "property", "fact"}, in.Kind) || !validScope(in.Scope) {
		return nil, fault.Invalid("kind is entity, class, property or fact. scope is all, key or custom")
	}
	l, err := a.base(ctx)
	if err != nil {
		return nil, err
	}
	tid := l.resolveEntity(in.Kind, in.ID)
	label, link, err := a.target(ctx, in.Kind, tid, l)
	if err != nil {
		return nil, err
	}
	vals := store.Row{"scope": "all", "properties": []any{}, "kinds": knownKinds(in.Kinds)}
	if in.Kind == "entity" || in.Kind == "class" {
		vals["scope"] = in.Scope
	}
	if in.Scope == "custom" {
		vals["properties"] = basic.Anys(in.Properties)
	}
	old, err := a.watchOn(ctx, actor, in.Kind, tid, l)
	if err != nil {
		return nil, err
	}
	vals["target_id"] = tid
	var wid string
	if old != nil {
		wid = store.Str(old, "id")
		_, err = a.st.Update(ctx, Watches, expr.Eq("id", wid), "", vals)
	} else {
		vals["member"], vals["target_kind"] = actor, in.Kind
		if wid, err = a.st.Insert(ctx, Watches, vals); err == nil {
			err = a.team.Event(ctx, "watch", actor, "started watching \u201c"+label+"\u201d", link, tid)
		}
	}
	if err != nil {
		return nil, err
	}
	w, err := a.st.Get(ctx, Watches, wid)
	if err != nil {
		return nil, err
	}
	w["label"] = label
	return w, nil
}

// mineWatch reads one of the caller's watches.
func (a *Alerts) mineWatch(ctx context.Context, actor, wid string) (store.Row, error) {
	w, err := a.st.Get(ctx, Watches, wid)
	if err != nil {
		return nil, err
	}
	if w == nil || store.Str(w, "member") != actor {
		return nil, fault.Missing(wid)
	}
	return w, nil
}

// PatchWatch changes the scope, properties or kinds of one of the caller's watches.
func (a *Alerts) PatchWatch(ctx context.Context, actor, wid string, p WatchPatch) (store.Row, error) {
	w, err := a.mineWatch(ctx, actor, wid)
	if err != nil {
		return nil, err
	}
	vals := store.Row{}
	scope := store.Str(w, "scope")
	if p.Scope != nil {
		if !validScope(*p.Scope) {
			return nil, fault.Invalid("scope is all, key or custom")
		}
		scope = *p.Scope
		vals["scope"] = scope
	}
	if p.Properties != nil {
		vals["properties"] = basic.Anys(*p.Properties)
	}
	if scope != "custom" {
		vals["properties"] = []any{}
	}
	if p.Kinds != nil {
		vals["kinds"] = knownKinds(*p.Kinds)
	}
	if _, err := a.st.Update(ctx, Watches, expr.Eq("id", wid), "", vals); err != nil {
		return nil, err
	}
	return a.st.Get(ctx, Watches, wid)
}

// Unwatch removes one of the caller's watches.
func (a *Alerts) Unwatch(ctx context.Context, actor, wid string) error {
	if _, err := a.mineWatch(ctx, actor, wid); err != nil {
		return err
	}
	_, err := a.st.Delete(ctx, Watches, expr.Eq("id", wid))
	return err
}

// MyWatches lists the caller's watches, newest first, each with its label, link, the entity's class, the picked
// properties' labels and how many alerts it raised.
func (a *Alerts) MyWatches(ctx context.Context, actor string) ([]store.Row, error) {
	l, err := a.base(ctx)
	if err != nil {
		return nil, err
	}
	n, err := a.watchCounts(ctx, actor)
	if err != nil {
		return nil, err
	}
	rows, err := a.st.Rows(ctx, Watches, store.Query{Where: expr.Eq("member", actor),
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	for _, w := range rows {
		kind, tid := store.Str(w, "target_kind"), store.Str(w, "target_id")
		label, link, err := a.target(ctx, kind, tid, l)
		if err != nil {
			label, link = "(no longer exists)", "#/alerts"
		}
		hint := ""
		if kind == "entity" {
			if e := l.Entities[tid]; e != nil {
				if c, ok := l.o.Class(store.Str(e, "class_id")); ok {
					hint = c.Label
				}
			}
		}
		props := []any{}
		for _, p := range store.Strings(w, "properties") {
			if pr, ok := l.o.Property(p); ok {
				props = append(props, pr.Label)
			}
		}
		w["label"], w["link"], w["hint"], w["property_labels"] = label, link, hint, props
		w["alerts"] = n[store.Str(w, "id")]
	}
	return rows, nil
}

// watchCounts counts the caller's alerts per watch that raised them.
func (a *Alerts) watchCounts(ctx context.Context, actor string) (map[string]int, error) {
	rows, err := a.st.Rows(ctx, alertRows, store.Query{Where: expr.Eq("member", actor), Cols: []string{"why"}})
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, r := range rows {
		for _, w := range store.List(r, "why") {
			if m, ok := w.(map[string]any); ok && strOf(m, "watch_id") != "" {
				n[strOf(m, "watch_id")]++
			}
		}
	}
	return n, nil
}

// KeyProperty is a property a watch on an entity or class can be narrowed to.
type KeyProperty struct {
	ID    string
	Label string
	Key   bool
	Facts int
}

// Watching is who watches a target.
type Watching struct {
	Watch      store.Row
	Others     []string
	Properties []KeyProperty
	Member     bool
}

// Watching says whether the caller watches a target, who else does and which properties a watch on it can be
// narrowed to.
func (a *Alerts) Watching(ctx context.Context, actor, kind, tid string) (Watching, error) {
	l, err := a.base(ctx)
	if err != nil {
		return Watching{}, err
	}
	tid = l.resolveEntity(kind, tid)
	rows, err := a.st.Rows(ctx, Watches, store.Query{Where: expr.In("target_id", l.watchedAs(kind, tid)...),
		Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return Watching{}, err
	}
	out := Watching{Others: []string{}}
	for _, w := range rows {
		if m := store.Str(w, "member"); m != actor && !slices.Contains(out.Others, m) {
			out.Others = append(out.Others, m)
		}
	}
	if out.Watch, err = a.watchOn(ctx, actor, kind, tid, l); err != nil {
		return Watching{}, err
	}
	sort.Strings(out.Others)
	if kind == "entity" || kind == "class" {
		if out.Properties, err = a.keyProps(ctx, kind, tid, l); err != nil {
			return Watching{}, err
		}
	}
	m, err := memberOf(ctx, a.team, actor)
	out.Member = m != nil
	return out, err
}

// keyProps lists the accepted properties of the target's classes and the ones its facts use, key details first,
// then the most used, then by label.
func (a *Alerts) keyProps(ctx context.Context, kind, tid string, l *look) ([]KeyProperty, error) {
	cid := ""
	if e := l.Entities[tid]; kind == "entity" && e != nil {
		cid = store.Str(e, "class_id")
	} else if kind == "class" {
		cid = tid
	}
	path := l.classPath(cid)
	used := map[string]int{}
	if kind == "entity" {
		facts, err := a.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
			expr.Eq("subject_id", tid), expr.In("status", "committed", "superseded")), Cols: []string{"property_id"}})
		if err != nil {
			return nil, err
		}
		for _, f := range facts {
			used[store.Str(f, "property_id")]++
		}
	}
	out := []KeyProperty{}
	for _, p := range l.o.Properties() {
		if p.Status == "accepted" && (slices.Contains(path, p.Domain) || used[p.ID] > 0) {
			out = append(out, KeyProperty{ID: p.ID, Label: p.Label, Key: p.Cardinality == "one", Facts: used[p.ID]})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.Key != y.Key {
			return x.Key
		}
		if x.Facts != y.Facts {
			return x.Facts > y.Facts
		}
		return x.Label < y.Label
	})
	return out, nil
}
