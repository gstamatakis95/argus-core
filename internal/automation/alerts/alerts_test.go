// Tests of alerts: who is told what when a fact is contradicted, ends, or changes on something
// they watch. Dated calls are written one at a time and the knowledge passes run after each, no model call.

package alerts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	alertsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/alerts/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/alerts/v1/alertsv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// eq fails the test when two values differ.
func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v, want %#v", what, got, want)
	}
}

// whyTexts lists the reasons of an alert.
func whyTexts(a store.Row) []string {
	var out []string
	for _, w := range store.List(a, "why") {
		out = append(out, strOf(w.(map[string]any), "text"))
	}
	return out
}

// TestScopeNarrowsAWatch: key details only, picked properties only, and a later watch does not replay the past.
func TestScopeNarrowsAWatch(t *testing.T) {
	w := baseWorld(t)
	acme := store.Str(w.ent("Acme Corp"), "id")
	w.watch("George", "Acme Corp", "key")
	w.watch("Maria", "Acme Corp", "")
	info := must(w.al.Watching(w.ctx, "Tom", "entity", acme))
	seats := ""
	for _, p := range info.Properties {
		if p.Label == "seat count" {
			seats = p.ID
		}
	}
	w.watch("Tom", "Acme Corp", "custom", seats)
	w.scan(ScanOptions{})
	w.say(dayN(-3), stmt{s: "Acme Corp", p: "uses", o: "Bulk Export"})
	w.say(dayN(-2), stmt{s: "Acme Corp", p: "seatCount", v: "55"})
	eq(t, "George", w.eventNames("George"), []string{"replaced"})
	m := w.eventNames("Maria")
	slices.Sort(m)
	eq(t, "Maria", m, []string{"added", "replaced"})
	eq(t, "Tom", w.events("Tom"), []string{"replaced|Changed: Acme Corp: seat count 55 (was 40)"})
	w.watch("Lena", "Acme Corp", "")
	w.scan(ScanOptions{})
	eq(t, "Lena", len(w.events("Lena")), 0)
	info = must(w.al.Watching(w.ctx, "Lena", "entity", acme))
	eq(t, "scope", store.Str(info.Watch, "scope"), "all")
	eq(t, "others", info.Others, []string{"George", "Maria", "Tom"})
}

// TestNobodyIsToldAboutTheirOwnChange: an edit is one correction, told to the others, and a rename likewise.
func TestNobodyIsToldAboutTheirOwnChange(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.watch("Maria", "Acme Corp", "")
	w.scan(ScanOptions{})
	f := w.fact("Acme Corp", "seatCount", "")
	must(w.k.EditFact(w.ctx, store.Str(f, "id"), knowledge.FactEdit{Value: "48", HasValue: true}, "George", ""))
	eq(t, "George", len(w.events("George")), 0)
	eq(t, "Maria", w.eventNames("Maria"), []string{"corrected"})
	eq(t, "by", store.Map(w.mine("Maria", ListQuery{}).Items[0], "payload")["by"], "George")
	e := w.ent("Acme Corp")
	st := w.k.Store()
	must(st.Update(st.Acting(w.ctx, "human", "Maria", "rename", false), knowledge.Entities,
		expr.Eq("id", e["id"]), "", store.Row{"name": "Acme Corporation"}))
	eq(t, "renamed", w.events("George"), []string{"renamed|Acme Corp is now called Acme Corporation"})
	eq(t, "Maria", len(w.mine("Maria", ListQuery{}).Items), 1)
}

// TestEndDatesWarnAheadThenCloseTheFact: a stated end warns within each person's notice period, then closes the
// fact, which a curator can keep.
func TestEndDatesWarnAheadThenCloseTheFact(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Globex", "")
	w.watch("Maria", "Globex", "")
	three := 3
	eq(t, "soon", must(w.al.SetPrefs(w.ctx, "Maria", PrefsIn{SoonDays: &three})).SoonDays, 3)
	w.scan(ScanOptions{})
	w.say(dayN(-1), stmt{s: "Globex", p: "subscribesTo", o: "Scale", until: dayN(10)})
	f := w.fact("Globex", "subscribesTo", "")
	eq(t, "valid_to", store.Str(f, "valid_to"), dayN(10))
	eq(t, "George", w.events("George"), []string{"expiring|Ends in 10 days: Globex subscribes to Scale"})
	eq(t, "Maria", len(w.events("Maria")), 0)
	eq(t, "two days before", w.scan(ScanOptions{Today: dayN(8)}).Alerts, 1)
	eq(t, "Maria", w.events("Maria"), []string{"expiring|Ends in 2 days: Globex subscribes to Scale"})
	fid := store.Str(f, "id")
	w.al.sh.clock = func() string { return dayN(11) }
	w.scan(ScanOptions{IfChanged: true})
	w.al.sh.clock = bitemporal.Today
	eq(t, "closed", store.Str(must(w.al.fact(w.ctx, fid)), "status"), "superseded")
	got := w.mine("George", ListQuery{Kind: "expiry"}).Items
	eq(t, "expiry", []string{store.Str(got[0], "event"), store.Str(got[1], "event")}, []string{"expired", "expiring"})
	w.watch("Lena", "Globex", "")
	aid := store.Str(got[0], "id")
	if _, _, err := w.al.Extend(w.ctx, "Lena", aid, ""); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("Lena: %v", err)
	}
	if _, _, err := w.al.Extend(w.ctx, "George", aid, dayN(-5)); !errors.Is(err, fault.ErrInvalid) {
		t.Fatalf("past: %v", err)
	}
	if _, _, err := w.al.Extend(w.ctx, "George", aid, dayN(90)); err != nil {
		t.Fatal(err)
	}
	now := must(w.al.fact(w.ctx, fid))
	eq(t, "kept", []any{now["status"], now["valid_to"], now["locked"]}, []any{"committed", dayN(90), true})
	var done []string
	for _, a := range w.mine("George", ListQuery{State: "done"}).Items {
		done = append(done, store.Str(a, "state"))
	}
	eq(t, "done", done, []string{"done"})
	var reasons []string
	for _, v := range must(w.k.Store().VersionsOf(w.ctx, "assertions", fid)) {
		reasons = append(reasons, store.Str(v, "reason"))
	}
	if !slices.Contains(reasons, expiredReason) || !slices.ContainsFunc(reasons, func(r string) bool {
		return strings.HasPrefix(r, "still holds")
	}) {
		t.Fatalf("reasons %v", reasons)
	}
}

// TestWatchesOnAClassAPropertyAndAFact: the other watch targets, refusals, the watch list and unwatching.
func TestWatchesOnAClassAPropertyAndAFact(t *testing.T) {
	w := baseWorld(t)
	seat := w.fact("Globex", "subscribesTo", "")
	must(w.al.Watch(w.ctx, "George", WatchIn{Kind: "class", ID: "Organization", Scope: "key"}))
	must(w.al.Watch(w.ctx, "Maria", WatchIn{Kind: "property", ID: "uses"}))
	must(w.al.Watch(w.ctx, "Tom", WatchIn{Kind: "fact", ID: store.Str(seat, "id")}))
	if _, err := w.al.Watch(w.ctx, "Tom", WatchIn{Kind: "entity", ID: "ent_nope"}); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("nope: %v", err)
	}
	if _, err := w.al.Watch(w.ctx, "Somebody Else", WatchIn{Kind: "entity",
		ID: store.Str(w.ent("Globex"), "id")}); !errors.Is(err, fault.ErrForbidden) {
		t.Fatalf("stranger: %v", err)
	}
	w.scan(ScanOptions{})
	w.say(dayN(-1), stmt{s: "Globex", p: "subscribesTo", o: "Summit"}, stmt{s: "Globex", p: "uses",
		o: "Bulk Export"})
	eq(t, "George", w.eventNames("George"), []string{"replaced"})
	eq(t, "why", whyTexts(w.mine("George", ListQuery{}).Items[0])[0], "You watch every organization")
	eq(t, "Maria", w.events("Maria"), []string{"added|New: Globex uses Bulk Export"})
	eq(t, "Tom", w.eventNames("Tom"), []string{"replaced"})
	mine := must(w.al.MyWatches(w.ctx, "George"))
	eq(t, "mine", len(mine), 1)
	eq(t, "listed", []any{mine[0]["label"], mine[0]["scope"], mine[0]["alerts"]}, []any{"organization", "key", 1})
	if err := w.al.Unwatch(w.ctx, "Maria", store.Str(mine[0], "id")); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("Maria: %v", err)
	}
	if err := w.al.Unwatch(w.ctx, "George", store.Str(mine[0], "id")); err != nil {
		t.Fatal(err)
	}
	w.say(dayN(0), stmt{s: "Globex", p: "subscribesTo", o: "Apex"})
	eq(t, "still one", len(w.mine("George", ListQuery{}).Items), 1)
}

// Tests of whose alerts a call reaches: a person who signed in their own only, by every call and the stream, a machine
// those of whom it names, and a member of one namespace nothing in another.

// always is an authenticator that takes every caller for the same one.
type always access.Principal

// Authenticate returns the caller.
func (a always) Authenticate(context.Context, http.Header) (access.Principal, error) {
	return access.Principal(a), nil
}

// everyCall makes each call that is for a person, about a watch and an alert, and returns the code of each.
func everyCall(c alertsv1connect.AlertsServiceClient, member, target, watch, alert string) map[string]connect.Code {
	no := false
	return map[string]connect.Code{
		"Watch": codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Member: member,
			Watch: &alertsv1.WatchDef{TargetKind: "entity", TargetId: target}}),
		"Watch by id": codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Member: member,
			Watch: &alertsv1.WatchDef{Id: watch, Kinds: []string{"expiry"}}}),
		"ListWatches": codeOfCall(c.ListWatches, &alertsv1.ListWatchesRequest{Member: member}),
		"Watching": codeOfCall(c.Watching, &alertsv1.WatchingRequest{Member: member, Kind: "entity",
			Id: target}),
		"ListAlerts": codeOfCall(c.ListAlerts, &alertsv1.ListAlertsRequest{Member: member}),
		"Count":      codeOfCall(c.Count, &alertsv1.CountRequest{Member: member}),
		"SetState":   codeOfCall(c.SetState, &alertsv1.SetStateRequest{Member: member, Id: alert, State: "read"}),
		"MarkRead":   codeOfCall(c.MarkRead, &alertsv1.MarkReadRequest{Member: member}),
		"DoneAll":    codeOfCall(c.DoneAll, &alertsv1.DoneAllRequest{Member: member}),
		"GetPrefs":   codeOfCall(c.GetPrefs, &alertsv1.GetPrefsRequest{Member: member}),
		"PutPrefs":   codeOfCall(c.PutPrefs, &alertsv1.PutPrefsRequest{Member: member, Owned: &no}),
		"Unwatch":    codeOfCall(c.Unwatch, &alertsv1.UnwatchRequest{Member: member, Id: watch}),
	}
}

// streamCode opens the stream of a member and returns the code it is refused with, zero when it stays open.
func streamCode(c alertsv1connect.AlertsServiceClient, member string) connect.Code {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	st, err := c.Stream(ctx, connect.NewRequest(&alertsv1.StreamRequest{Member: member}))
	if err == nil {
		defer func() { _ = st.Close() }()
		st.Receive()
		err = st.Err()
	}
	if err == nil || ctx.Err() != nil {
		return 0
	}
	return rpc.CodeOf(err)
}

// watched is a world where George and Maria watch Acme Corp and each have an unread alert about it.
func watched(t *testing.T) (*world, string) {
	t.Helper()
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.watch("Maria", "Acme Corp", "")
	must(w.al.Scan(w.ctx, ScanOptions{}))
	w.say(dayN(-2), stmt{s: "Acme Corp", p: "subscribesTo", o: "Scale"})
	must(w.al.Scan(w.ctx, ScanOptions{}))
	return w, store.Str(w.ent("Acme Corp"), "id")
}

// TestAPersonReachesTheirOwnAlerts calls as George, for Maria and for himself.
func TestAPersonReachesTheirOwnAlerts(t *testing.T) {
	w, acme := watched(t)
	c := clientOf(t, w, always{Subject: "george", Kind: "user"})
	idsOf := func(member string) (string, string) {
		return store.Str(must(w.al.MyWatches(w.ctx, member))[0], "id"),
			store.Str(must(w.al.List(w.ctx, member, ListQuery{})).Items[0], "id")
	}
	watch, alert := idsOf("Maria")
	before := must(w.al.GetPrefs(w.ctx, "Maria"))
	for _, name := range []string{"Maria", " maria ", "Nobody"} {
		for call, code := range everyCall(c, name, acme, watch, alert) {
			eq(t, call+" for "+name, code, connect.CodePermissionDenied)
		}
		eq(t, "Extend for "+name, codeOfCall(c.Extend, &alertsv1.ExtendRequest{Member: name, Id: alert}),
			connect.CodePermissionDenied)
		eq(t, "Stream for "+name, streamCode(c, name), connect.CodePermissionDenied)
	}
	eq(t, "Maria's alert by its id", codeOfCall(c.SetState, &alertsv1.SetStateRequest{Id: alert, State: "done"}),
		connect.CodeNotFound)
	hers := must(w.al.List(w.ctx, "Maria", ListQuery{}))
	eq(t, "Maria's alerts stay unread", hers.Counts.Unread, hers.Total)
	eq(t, "Maria's watches", hers.Watches, 1)
	eq(t, "Maria's preferences", must(w.al.GetPrefs(w.ctx, "Maria")), before)
	for _, name := range []string{"", "George", " GEORGE "} {
		watch, _ = idsOf("George")
		eq(t, "George streams as "+name, streamCode(c, name), connect.Code(0))
		l := call(t, c.ListAlerts, &alertsv1.ListAlertsRequest{Member: name})
		eq(t, "George lists as "+name, len(l.GetAlerts()) > 0 && l.GetAlerts()[0].GetMember() == "George", true)
		call(t, c.MarkRead, &alertsv1.MarkReadRequest{Member: name})
		no := false
		eq(t, "his preferences", call(t, c.PutPrefs, &alertsv1.PutPrefsRequest{Member: name,
			Owned: &no}).GetOwned(), false)
		call(t, c.Unwatch, &alertsv1.UnwatchRequest{Member: name, Id: watch})
		call(t, c.Watch, &alertsv1.PutWatchRequest{Member: name, Watch: &alertsv1.WatchDef{TargetKind: "entity",
			TargetId: acme}})
	}
}

// placedTeam is a team that notes in which scopes it is asked who is on it.
type placedTeam struct {
	*memTeam
	asked sync.Map
}

// Members notes the scope of the context.
func (p *placedTeam) Members(ctx context.Context) ([]Member, error) {
	s, _ := scope.From(ctx)
	p.asked.Store(s, true)
	return p.memTeam.Members(ctx)
}

// TestAStreamAsksTheTeamOfItsScope streams a namespace that only the message names.
func TestAStreamAsksTheTeamOfItsScope(t *testing.T) {
	w := baseWorld(t)
	team := &placedTeam{memTeam: w.team}
	w.al.team = team
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	st, err := client(t, w).Stream(ctx, connect.NewRequest(&alertsv1.StreamRequest{Member: "George",
		Scope: &commonv1.Scope{Namespace: "other"}}))
	if err == nil {
		st.Receive()
		_ = st.Close()
	}
	n := 0
	team.asked.Range(func(s, _ any) bool {
		n++
		eq(t, "asked in", s, any(scope.Scope{Tenant: scope.DefaultTenant, Namespace: "other"}))
		return true
	})
	if n == 0 {
		t.Fatal("the team was not asked")
	}
}

// AlertsService end to end over Connect, in process: watch, list (which scans first), state, count, prefs, scan
// and the errors' codes.

// client serves the domain where nobody signs in and returns a client of it.
func client(t *testing.T, w *world) alertsv1connect.AlertsServiceClient {
	return clientOf(t, w, nil)
}

// clientOf serves the domain to the callers an authenticator names and returns a client of it.
func clientOf(t *testing.T, w *world, auth access.Authenticator) alertsv1connect.AlertsServiceClient {
	srv := rpc.NewServer(auth)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return alertsv1connect.NewAlertsServiceHandler(&Handler{A: w.al}, opts...)
	})
	ts := httptest.NewServer(srv.Mux)
	t.Cleanup(ts.Close)
	return alertsv1connect.NewAlertsServiceClient(ts.Client(), ts.URL)
}

// call runs a unary call and fails the test on an error.
func call[Req, Res any](t *testing.T, fn func(context.Context, *connect.Request[Req]) (*connect.Response[Res], error),
	req *Req) *Res {
	t.Helper()
	r, err := fn(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	return r.Msg
}

// codeOfCall is the Connect code of a failed call.
func codeOfCall[Req, Res any](fn func(context.Context, *connect.Request[Req]) (*connect.Response[Res], error),
	req *Req) connect.Code {
	_, err := fn(context.Background(), connect.NewRequest(req))
	return rpc.CodeOf(err)
}

// TestHandler watches, lists, reads, snoozes and closes alerts over the service.
func TestHandler(t *testing.T) {
	w := baseWorld(t)
	c := client(t, w)
	acme := store.Str(w.ent("Acme Corp"), "id")
	wd := call(t, c.Watch, &alertsv1.PutWatchRequest{Member: "George",
		Watch: &alertsv1.WatchDef{TargetKind: "entity", TargetId: acme}})
	eq(t, "watch", []string{wd.GetLabel(), wd.GetScope()}, []string{"Acme Corp", "all"})
	eq(t, "stranger", codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Member: "X",
		Watch: &alertsv1.WatchDef{TargetKind: "entity", TargetId: acme}}), connect.CodePermissionDenied)
	eq(t, "missing", codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Member: "George",
		Watch: &alertsv1.WatchDef{TargetKind: "entity", TargetId: "ent_nope"}}), connect.CodeNotFound)
	eq(t, "bad kind", codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Member: "George",
		Watch: &alertsv1.WatchDef{TargetKind: "nope", TargetId: acme}}), connect.CodeInvalidArgument)
	call(t, c.Scan, &alertsv1.ScanRequest{})
	w.say(dayN(-3), stmt{s: "Acme Corp", p: "subscribesTo", o: "Scale"})
	w.say(dayN(-2), stmt{s: "Acme Corp", p: "seatCount", v: "61"})
	l := call(t, c.ListAlerts, &alertsv1.ListAlertsRequest{Member: "George"})
	eq(t, "listed", []int32{int32(len(l.GetAlerts())), l.GetCounts().GetUnread(), l.GetCounts().GetOpen()["change"],
		l.GetWatches()},
		[]int32{2, 2, 2, 1})
	a := l.GetAlerts()[0]
	eq(t, "why", a.GetWhy()[0].GetText(), "You watch Acme Corp")
	if a.GetPayload().GetFields()["after"] == nil || a.GetEvent() != "replaced" {
		t.Fatalf("alert %v", a)
	}
	got := call(t, c.SetState, &alertsv1.SetStateRequest{Member: "George", Id: a.GetId(), State: "read"})
	eq(t, "read", got.GetRead(), true)
	days := int32(2)
	got = call(t, c.SetState, &alertsv1.SetStateRequest{Member: "George", Id: l.GetAlerts()[1].GetId(),
		State: "snoozed", SnoozeDays: &days})
	if !got.GetSnoozed() || got.GetSnoozedUntil().AsTime().Before(time.Now().Add(47*time.Hour)) {
		t.Fatalf("snooze %v", got)
	}
	cnt := call(t, c.Count, &alertsv1.CountRequest{Member: "George"})
	eq(t, "count", []int32{cnt.GetOpen(), cnt.GetUnread()}, []int32{1, 0})
	eq(t, "bad state", codeOfCall(c.SetState, &alertsv1.SetStateRequest{Member: "George", Id: a.GetId(),
		State: "gone"}), connect.CodeInvalidArgument)
	eq(t, "not hers", codeOfCall(c.SetState, &alertsv1.SetStateRequest{Member: "Maria", Id: a.GetId(),
		State: "done"}), connect.CodeNotFound)
	done := call(t, c.DoneAll, &alertsv1.DoneAllRequest{Member: "George"})
	eq(t, "done", done.GetDone(), int32(2))
	soon := int32(5)
	p := call(t, c.PutPrefs, &alertsv1.PutPrefsRequest{Member: "George", SoonDays: &soon})
	eq(t, "prefs", []any{p.GetSoonDays(), p.GetReviewed()}, []any{int32(5), true})
	far := int32(61)
	eq(t, "too far", codeOfCall(c.PutPrefs, &alertsv1.PutPrefsRequest{Member: "George", SoonDays: &far}),
		connect.CodeInvalidArgument)
	ws := call(t, c.ListWatches, &alertsv1.ListWatchesRequest{Member: "George"})
	eq(t, "watches", ws.GetWatches()[0].GetAlerts(), int32(2))
	kinds := call(t, c.Watch, &alertsv1.PutWatchRequest{Member: "George", Watch: &alertsv1.WatchDef{Id: wd.GetId(),
		Kinds: []string{"expiry", "nope"}}})
	eq(t, "patched", kinds.GetKinds(), []string{"expiry"})
	call(t, c.Unwatch, &alertsv1.UnwatchRequest{Member: "George", Id: wd.GetId()})
	eq(t, "gone", len(call(t, c.ListWatches, &alertsv1.ListWatchesRequest{Member: "George"}).GetWatches()), 0)
}

// Test helpers: a knowledge domain and an alerts domain over fresh schemas, the team of the first version's tests,
// and dated calls written straight to the knowledge domain (so a test does not depend on extraction), followed by
// the knowledge passes, as the pipeline runs them.

// world is one test's domains and in-memory ports.
type world struct {
	t      *testing.T
	ctx    context.Context
	k      *knowledge.Knowledge
	al     *Alerts
	onto   *knowledge.MemOntology
	review *knowledge.MemReview
	docs   *knowledge.MemDocs
	team   *memTeam
	n      int
}

// ontology is the part of the SaaS support ontology the tests use.
func ontology() *knowledge.MemOntology {
	o := knowledge.NewMemOntology()
	o.AddClass(knowledge.Class{ID: "Organization", Label: "organization"})
	o.AddClass(knowledge.Class{ID: "Account", Label: "account", Parent: "Organization"})
	o.AddClass(knowledge.Class{ID: "Plan", Label: "plan"})
	o.AddClass(knowledge.Class{ID: "Feature", Label: "feature"})
	o.AddProperty(knowledge.Property{ID: "subscribesTo", Kind: "object", Label: "subscribes to", Domain: "Account",
		Range: "Plan", Cardinality: "one"})
	o.AddProperty(knowledge.Property{ID: "uses", Kind: "object", Label: "uses", Domain: "Account",
		Range: "Feature"})
	o.AddProperty(knowledge.Property{ID: "seatCount", Kind: "data", Label: "seat count", Domain: "Account",
		Range: "integer", Cardinality: "one"})
	return o
}

// dayN is today moved by n days.
func dayN(n int) string {
	return time.Now().AddDate(0, 0, n).Format("2006-01-02")
}

// newWorld opens both domains and adds the team of the first version's tests.
func newWorld(t *testing.T) *world {
	t.Helper()
	kd := dbtest.Schema(t, knowledge.Migrations()...)
	ad := dbtest.Schema(t, Migrations()...)
	w := &world{t: t, ctx: context.Background(), onto: ontology(), review: knowledge.NewMemReview(),
		docs: knowledge.NewMemDocs(), team: newMemTeam()}
	modes := knowledge.Modes{Resolution: "off", Contradiction: "rules", Summaries: "off"}
	k, err := knowledge.Open(w.ctx, kd, scope.Default, knowledge.Options{Registry: w.onto, Review: w.review,
		Docs: w.docs, Modes: &modes})
	if err != nil {
		t.Fatal(err)
	}
	w.k = k
	if w.al, err = Open(w.ctx, ad, scope.Default, Options{Knowledge: k, Team: w.team}); err != nil {
		t.Fatal(err)
	}
	w.team.AddMember("George").AddMember("Maria").AddMember("Tom").
		AddMember("Lena")
	return w
}

// must panics on an error, which fails the test with its stack.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// stmt is one statement of a call: subject, property, object (an entity name) or value, denied, until.
type stmt struct {
	s, p, o, v string
	neg        bool
	until      string
}

// classOf is the class an object of a property is.
var classOf = map[string]string{"subscribesTo": "Plan", "uses": "Feature"}

// say reads a call of a day: each statement is written as the pipeline would, then the knowledge passes run.
func (w *world) say(date string, ss ...stmt) {
	w.t.Helper()
	w.n++
	did := "doc_" + strconv.Itoa(w.n)
	w.docs.Put(knowledge.Document{ID: did, Title: "t-" + strconv.Itoa(w.n), SourceRef: "t-" + strconv.Itoa(w.n),
		Date: date})
	pos := 0
	for _, s := range ss {
		w.write(did, date, s, &pos)
	}
	must(w.k.AfterPopulation(w.ctx, nil))
}

// quoteOf is the sentence a statement was read from.
func quoteOf(s stmt) string {
	switch {
	case s.p == "seatCount":
		return s.s + " has " + s.v + " seats."
	case s.p == "subscribesTo" && s.until != "":
		return s.s + " is on " + s.o + " until " + s.until + "."
	case s.p == "subscribesTo":
		return s.s + " is on " + s.o + "."
	case s.neg:
		return s.s + " does not use " + s.o + "."
	}
	return s.s + " uses " + s.o + "."
}

// write writes one statement.
func (w *world) write(did, date string, s stmt, pos *int) {
	w.t.Helper()
	sid, _ := must2(w.t)(w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: "Account", Name: s.s}))
	q := quoteOf(s)
	f := knowledge.FactIn{SubjectID: sid, PropertyID: s.p, ValidFrom: date, ValidTo: s.until, Confidence: 0.9,
		Evidence: []knowledge.Span{{DocID: did, Start: *pos, End: *pos + len(q), Quote: q}}}
	*pos += len(q) + 1
	if s.until != "" {
		f.Features = map[string]any{"temporal": map[string]any{"rule": "until"}}
	}
	if s.neg {
		f.AssertionStatus = "negated"
	}
	if s.o != "" {
		oid, _ := must2(w.t)(w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: classOf[s.p], Name: s.o}))
		f.ObjectID = oid
	} else {
		f.Value = s.v
	}
	must(w.k.WriteFact(w.ctx, f, knowledge.WriteStats{}))
}

// must2 fails the test on the error of a call returning two values.
func must2(t *testing.T) func(string, bool, error) (string, bool) {
	return func(a string, b bool, err error) (string, bool) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return a, b
	}
}

// ent is the active entity of a name.
func (w *world) ent(name string) store.Row {
	w.t.Helper()
	rows := must(w.k.Store().Rows(w.ctx, knowledge.Entities, store.Query{Where: expr.And(
		expr.Eq("name", name), expr.Eq("status", "active"))}))
	if len(rows) == 0 {
		w.t.Fatalf("no entity %s", name)
	}
	return rows[0]
}

// fact is the last fact of a subject and property (with the object or value when given), live ones only.
func (w *world) fact(subject, prop, value string) store.Row {
	w.t.Helper()
	rows := must(w.k.Store().Rows(w.ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("subject_id", w.ent(subject)["id"]), expr.Eq("property_id", prop), expr.Eq("status", "committed")),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}}))
	var out store.Row
	for _, r := range rows {
		if value == "" || store.Str(r, "value_norm") == value ||
			(store.Str(r, "object_id") != "" && store.Str(w.entByID(store.Str(r, "object_id")), "name") == value) {
			out = r
		}
	}
	if out == nil {
		w.t.Fatalf("no fact %s %s %s", subject, prop, value)
	}
	return out
}

// entByID reads an entity.
func (w *world) entByID(id string) store.Row {
	return must(w.k.Store().Get(w.ctx, knowledge.Entities, id))
}

// watch has a person watch an entity by name.
func (w *world) watch(who, name, scope string, props ...string) store.Row {
	w.t.Helper()
	return must(w.al.Watch(w.ctx, who, WatchIn{Kind: "entity", ID: store.Str(w.ent(name), "id"), Scope: scope,
		Properties: props}))
}

// scan runs a scan.
func (w *world) scan(o ScanOptions) ScanResult {
	w.t.Helper()
	return must(w.al.Scan(w.ctx, o))
}

// mine lists a person's alerts after looking for changes, as the route does.
func (w *world) mine(who string, q ListQuery) Listing {
	w.t.Helper()
	w.scan(ScanOptions{IfChanged: true})
	return must(w.al.List(w.ctx, who, q))
}

// events lists the (event, title) pairs of a person's open alerts.
func (w *world) events(who string) []string {
	w.t.Helper()
	var out []string
	for _, a := range w.mine(who, ListQuery{}).Items {
		out = append(out, store.Str(a, "event")+"|"+store.Str(a, "title"))
	}
	return out
}

// eventNames lists the events of a person's open alerts.
func (w *world) eventNames(who string) []string {
	var out []string
	for _, e := range w.events(who) {
		name, _, _ := strings.Cut(e, "|")
		out = append(out, name)
	}
	return out
}

// baseWorld is the fixture of the first version's tests: two accounts read long ago.
func baseWorld(t *testing.T) *world {
	w := newWorld(t)
	w.say(dayN(-60), stmt{s: "Acme Corp", p: "subscribesTo", o: "Launch"}, stmt{s: "Acme Corp", p: "seatCount",
		v: "40"}, stmt{s: "Acme Corp", p: "uses", o: "Audit Log"})
	w.say(dayN(-50), stmt{s: "Globex", p: "subscribesTo", o: "Scale"}, stmt{s: "Globex", p: "uses",
		o: "Smart Routing"})
	return w
}

// What a scan must never do: lose a change, tell it twice, change the graph from another moment, or run when nothing
// changed.

// link writes that an account uses a feature, as one call to the knowledge domain in the context given.
func (w *world) link(ctx context.Context, account, feature string) {
	w.t.Helper()
	sid, _ := must2(w.t)(w.k.ResolveEntity(ctx, knowledge.NewEntity{ClassID: "Account", Name: account}))
	oid, _ := must2(w.t)(w.k.ResolveEntity(ctx, knowledge.NewEntity{ClassID: "Feature", Name: feature}))
	w.docs.Put(knowledge.Document{ID: "doc_link", Title: "link", SourceRef: "link", Date: dayN(-1)})
	must(w.k.WriteFact(ctx, knowledge.FactIn{SubjectID: sid, PropertyID: "uses",
		ObjectID: oid, ValidFrom: dayN(-1), Confidence: 0.9, Evidence: []knowledge.Span{{DocID: "doc_link", Start: 0,
			End: 5, Quote: feature}}}, knowledge.WriteStats{}))
}

// merge merges an entity into a new one of a class and returns the id of the new one.
func (w *world) merge(from, class, into string) string {
	w.t.Helper()
	dst, _ := must2(w.t)(w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: class, Name: into}))
	if err := w.k.MergeEntities(w.ctx, store.Str(w.ent(from), "id"), dst, "human", "Maria"); err != nil {
		w.t.Fatal(err)
	}
	return dst
}

// TestAnActionThatWritesLateIsNotPassed: an action that began before another write and a scan, and writes after them,
// is heard about.
func TestAnActionThatWritesLateIsNotPassed(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	late := w.k.Store().Acting(w.ctx, "human", "Maria", "add", true)
	w.say(dayN(-3), stmt{s: "Globex", p: "uses", o: "Audit Log"})
	w.scan(ScanOptions{})
	w.link(late, "Acme Corp", "Smart Routing")
	eq(t, "George", w.events("George"), []string{"added|New: Acme Corp uses Smart Routing"})
}

// TestAWriteUnderWayIsNotPassed: a scan waits for an action that has its transaction time and is not committed, though
// a later write is there already. In memory a write keeps every reader out, so there is no later write.
func TestAWriteUnderWayIsNotPassed(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	wrote, other, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	st, id := w.k.Store(), w.fact("Acme Corp", "seatCount", "")["id"]
	go func() {
		done <- st.InTx(st.Acting(w.ctx, "human", "Maria", "edit", true), func(ctx context.Context) error {
			_, err := st.Update(ctx, knowledge.Assertions, expr.Eq("id", id), "", store.Row{"value_norm": "41",
				"value": "41"})
			close(wrote)
			<-other
			time.Sleep(50 * time.Millisecond)
			return err
		})
	}()
	<-wrote
	if st.DB().Engine() != "memory" {
		if err := st.KVSet(w.ctx, "something", "else"); err != nil {
			t.Error(err)
		}
	}
	close(other)
	w.scan(ScanOptions{})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	eq(t, "George", w.events("George"), []string{"corrected|Corrected: Acme Corp: seat count 41 (was 40)"})
}

// TestASlowWriteHoldsUpNoOtherScope: while a write of one scope is under way, a scan of that scope gives up waiting and
// remembers that it has news to read, and a scan of another scope is not held up at all.
func TestASlowWriteHoldsUpNoOtherScope(t *testing.T) {
	w := baseWorld(t)
	st := w.k.Store()
	if st.DB().Engine() == "memory" {
		t.Skip("writers take turns in memory")
	}
	other := must(w.al.For(w.ctx, scope.Scope{Tenant: "other", Namespace: "one"}))
	must(other.Scan(w.ctx, ScanOptions{}))
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	wrote, finish, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- st.InTx(w.ctx, func(ctx context.Context) error {
			err := st.KVSet(ctx, "slow", "write")
			close(wrote)
			<-finish
			return err
		})
	}()
	<-wrote
	w.link(w.ctx, "Acme Corp", "Smart Routing")
	began, looked := time.Now(), make(chan ScanResult, 1)
	go func() { looked <- must(w.al.Scan(w.ctx, ScanOptions{IfChanged: true})) }()
	time.Sleep(50 * time.Millisecond)
	must(other.Scan(w.ctx, ScanOptions{}))
	if took := time.Since(began); took > 200*time.Millisecond {
		t.Errorf("the other scope waited for %v", took)
	}
	eq(t, "alerts while the write is under way", (<-looked).Alerts, 0)
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if len(w.events("George")) > 0 {
			break
		}
	}
	eq(t, "George", w.events("George"), []string{"added|New: Acme Corp uses Smart Routing"})
}

// TestVersionsOfOneMomentAreReadOnce: an action whose versions share a transaction time and fill several pages of the
// log is read whole, and once.
func TestVersionsOfOneMomentAreReadOnce(t *testing.T) {
	was := logPage
	logPage = 2
	t.Cleanup(func() { logPage = was })
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	st := w.k.Store()
	before := must(w.al.newest(w.ctx))
	if err := st.InTx(st.Acting(w.ctx, "agent", "x", "add", true), func(ctx context.Context) error {
		for _, f := range []string{"One", "Two", "Three", "Four", "Five"} {
			w.link(ctx, "Acme Corp", f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, v := range must(w.al.news(w.ctx, before, must(w.al.newest(w.ctx)))) {
		seen[store.Str(v, "vid")]++
	}
	eq(t, "versions", len(seen), 10)
	for vid, n := range seen {
		eq(t, vid, n, 1)
	}
	eq(t, "alerts", len(w.events("George")), 5)
	eq(t, "nothing after", len(must(w.al.news(w.ctx, must(w.al.newest(w.ctx)), must(w.al.newest(w.ctx))))), 0)
}

// TestTwoProcessesNotifyOnce: two processes that scan one scope at once raise each alert once, with one notification.
func TestTwoProcessesNotifyOnce(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	twin := *w.al
	twin.sh = newShared()
	for i, f := range []string{"One", "Two", "Three"} {
		w.say(dayN(-3+i), stmt{s: "Acme Corp", p: "uses", o: f})
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, a := range []*Alerts{w.al, &twin} {
		wg.Go(func() {
			_, errs[i] = a.Scan(w.ctx, ScanOptions{})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	eq(t, "notifications", len(w.team.Notifications("George")), 3)
	eq(t, "alerts", len(w.events("George")), 3)
	l := must(w.al.lookups(w.ctx))
	ev, err := w.al.mkEvent(w.ctx, "added", evIn{fact: w.fact("Acme Corp", "uses", "One"), key: "same"}, l)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "first", must(w.al.raise(w.ctx, ev, hearer{member: "George"})), true)
	eq(t, "second", must(twin.raise(w.ctx, ev, hearer{member: "George"})), false)
	eq(t, "one more", len(w.team.Notifications("George")), 4)
}

// TestAMergeIsNoCorrection: merging what a fact points at, and taking that back, says nothing new about the fact.
func TestAMergeIsNoCorrection(t *testing.T) {
	w := baseWorld(t)
	w.watch("George", "Acme Corp", "")
	w.scan(ScanOptions{})
	w.merge("Audit Log", "Feature", "Audit Trail")
	eq(t, "merged", len(w.events("George")), 0)
	dst, _ := must2(t)(w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: "Feature", Name: "Audit Book"}))
	done, err := w.k.MergeByPerson(w.ctx, dst, []string{store.Str(w.ent("Audit Trail"), "id")}, "Maria")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "merged again", len(w.events("George")), 0)
	if _, _, err := w.k.UndoMerge(w.ctx, done.MergeIDs[0], "Maria"); err != nil {
		t.Fatal(err)
	}
	eq(t, "taken back", len(w.events("George")), 0)
}

// only allows the actions it lists.
type only []string

// Check looks the action up.
func (o only) Check(_ context.Context, _ access.Principal, action string, _ access.Resource) (bool, string, error) {
	return slices.Contains(o, action), "you need " + action, nil
}

// TestWhoMayScanFromAnotherMoment: reading alerts is not enough to move the clock or to replay the log.
func TestWhoMayScanFromAnotherMoment(t *testing.T) {
	w := baseWorld(t)
	h := &Handler{A: w.al}
	reads := access.WithAuthorizer(w.ctx, only{access.WorkspaceRead})
	edits := access.WithAuthorizer(w.ctx, only{access.WorkspaceRead, access.ReviewDecide})
	for name, c := range map[string]struct {
		ctx context.Context
		req *alertsv1.ScanRequest
		ok  bool
	}{
		"a plain scan":    {reads, &alertsv1.ScanRequest{}, true},
		"a reader ahead":  {reads, &alertsv1.ScanRequest{Today: "2099-01-01"}, false},
		"a reader back":   {reads, &alertsv1.ScanRequest{Since: "2000-01-01"}, false},
		"an editor ahead": {edits, &alertsv1.ScanRequest{Today: dayN(1)}, true},
		"nobody named":    {w.ctx, &alertsv1.ScanRequest{Since: "2000-01-01"}, true},
	} {
		_, err := h.Scan(c.ctx, connect.NewRequest(c.req))
		if (err == nil) != c.ok || (err != nil && rpc.CodeOf(err) != connect.CodePermissionDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The demo raises one alert of each kind, with a pipeline that reads the demo's sentences by pattern
// in place of the extraction domain.

// fakePipeline reads the demo's sentences by pattern and accepts facts as a person.
type fakePipeline struct {
	w *world
}

// sentences are the demo's wordings.
var sentences = []struct {
	re   *regexp.Regexp
	stmt func(m []string) stmt
}{
	{regexp.MustCompile(`^(.+) is on (.+) until (\d{4}-\d\d-\d\d)$`), func(m []string) stmt {
		return stmt{s: m[1], p: "subscribesTo", o: m[2], until: m[3]}
	}},
	{regexp.MustCompile(`^(.+) is on (.+)$`), func(m []string) stmt {
		return stmt{s: m[1], p: "subscribesTo", o: m[2]}
	}},
	{regexp.MustCompile(`^(.+) does not use (.+)$`), func(m []string) stmt {
		return stmt{s: m[1], p: "uses", o: m[2], neg: true}
	}},
	{regexp.MustCompile(`^(.+) uses (.+) until (\d{4}-\d\d-\d\d)$`), func(m []string) stmt {
		return stmt{s: m[1], p: "uses", o: m[2], until: m[3]}
	}},
	{regexp.MustCompile(`^(.+) has (\d+) seats$`), func(m []string) stmt {
		return stmt{s: m[1], p: "seatCount", v: m[2]}
	}},
}

// Read writes the statements of a call.
func (p fakePipeline) Read(_ context.Context, c DemoCall) error {
	var ss []stmt
	for s := range strings.SplitSeq(strings.TrimSuffix(c.Text, "."), ". ") {
		for _, x := range sentences {
			if m := x.re.FindStringSubmatch(s); m != nil {
				ss = append(ss, x.stmt(m))
				break
			}
		}
	}
	p.w.say(c.Date, ss...)
	return nil
}

// Accept confirms a fact as a person.
func (p fakePipeline) Accept(ctx context.Context, factID, by string) error {
	if _, err := p.w.k.EditFact(ctx, factID, knowledge.FactEdit{}, by, ""); err != nil {
		return err
	}
	p.w.team.SetTag(factID, "ACCEPTED", by)
	return nil
}

// TestDemoSeedRaisesOneOfEachKind: the demo seeds six watches and six calls, and George sees every kind.
func TestDemoSeedRaisesOneOfEachKind(t *testing.T) {
	w := newWorld(t)
	w.team = newMemTeam().AddMember("George").AddMember("Maria Keller").
		AddMember("Tomás Ortiz").AddMember("Priya Nair")
	w.al.team = w.team
	w.say(dayN(-90), stmt{s: "Acme Corp", p: "subscribesTo", o: "Launch"}, stmt{s: "Acme Corp", p: "seatCount",
		v: "40"}, stmt{s: "Acme Corp", p: "uses", o: "Audit Log"}, stmt{s: "Acme Corp", p: "uses", o: "Smart Routing"})
	w.say(dayN(-80), stmt{s: "Globex", p: "subscribesTo", o: "Scale"}, stmt{s: "Globex", p: "seatCount", v: "30"},
		stmt{s: "Globex", p: "uses", o: "Smart Routing"}, stmt{s: "Globex", p: "uses", o: "Bulk Export"})
	w.say(dayN(-70), stmt{s: "Initech", p: "subscribesTo", o: "Scale"}, stmt{s: "Initech", p: "seatCount", v: "20"},
		stmt{s: "Initech", p: "uses", o: "Audit Log"})
	must(w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: "Plan", Name: "Summit"}))
	out := must(w.al.SeedDemo(w.ctx, fakePipeline{w}))
	eq(t, "watches", out["watches"], 6)
	eq(t, "calls", out["calls"], 6)
	items := must(w.al.List(w.ctx, "George", ListQuery{})).Items
	kinds, events := map[string]bool{}, map[string]bool{}
	for _, a := range items {
		kinds[store.Str(a, "kind")] = true
		events[store.Str(a, "event")] = true
	}
	eq(t, "kinds", kinds, map[string]bool{"contradiction": true, "expiry": true, "change": true})
	for _, e := range []string{"conflict", "retired", "replaced", "expiring", "ended"} {
		if !events[e] {
			t.Fatalf("no %s in %v", e, events)
		}
	}
	eq(t, "once", must(w.al.SeedDemo(w.ctx, fakePipeline{w})), map[string]any{})
}
