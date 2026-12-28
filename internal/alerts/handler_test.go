// AlertsService end to end over Connect, in process: watch, list (which scans first), state, count, prefs, scan
// and the errors' codes.

package alerts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"

	alertsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/alerts/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/alerts/v1/alertsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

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
	return connect.CodeOf(err)
}

// TestHandler watches, lists, reads, snoozes and closes alerts over the service.
func TestHandler(t *testing.T) {
	w := baseWorld(t)
	c := client(t, w)
	acme := store.Str(w.ent("Acme Corp"), "id")
	wd := call(t, c.Watch, &alertsv1.PutWatchRequest{Watch: &alertsv1.WatchDef{MemberId: "George",
		TargetKind: "entity", TargetId: acme}})
	eq(t, "watch", []string{wd.GetLabel(), wd.GetScope()}, []string{"Acme Corp", "all"})
	eq(t, "stranger", codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Watch: &alertsv1.WatchDef{MemberId: "X",
		TargetKind: "entity", TargetId: acme}}), connect.CodePermissionDenied)
	eq(t, "missing", codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Watch: &alertsv1.WatchDef{MemberId: "George",
		TargetKind: "entity", TargetId: "ent_nope"}}), connect.CodeNotFound)
	eq(t, "bad kind", codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Watch: &alertsv1.WatchDef{MemberId: "George",
		TargetKind: "nope", TargetId: acme}}), connect.CodeInvalidArgument)
	call(t, c.Scan, &alertsv1.ScanRequest{})
	w.say(dayN(-3), stmt{s: "Acme Corp", p: "subscribesTo", o: "Scale"})
	w.say(dayN(-2), stmt{s: "Acme Corp", p: "seatCount", v: "61"})
	l := call(t, c.ListAlerts, &alertsv1.ListAlertsRequest{MemberId: "George"})
	eq(t, "listed", []int32{int32(len(l.GetAlerts())), l.GetUnread(), l.GetCounts().GetChange(), l.GetWatches()},
		[]int32{2, 2, 2, 1})
	a := l.GetAlerts()[0]
	eq(t, "why", a.GetWhy()[0].GetText(), "You watch Acme Corp")
	if a.GetPayload().GetFields()["after"] == nil || a.GetEvent() != "replaced" {
		t.Fatalf("alert %v", a)
	}
	got := call(t, c.SetState, &alertsv1.SetStateRequest{MemberId: "George", Id: a.GetId(), State: "read"})
	eq(t, "read", got.GetRead(), true)
	days := int32(2)
	got = call(t, c.SetState, &alertsv1.SetStateRequest{MemberId: "George", Id: l.GetAlerts()[1].GetId(),
		State: "snoozed", SnoozeDays: &days})
	if !got.GetSnoozed() || got.GetSnoozedUntil().AsTime().Before(time.Now().Add(47*time.Hour)) {
		t.Fatalf("snooze %v", got)
	}
	cnt := call(t, c.Count, &alertsv1.CountRequest{MemberId: "George"})
	eq(t, "count", []int32{cnt.GetOpen(), cnt.GetUnread()}, []int32{1, 0})
	eq(t, "bad state", codeOfCall(c.SetState, &alertsv1.SetStateRequest{MemberId: "George", Id: a.GetId(),
		State: "gone"}), connect.CodeInvalidArgument)
	eq(t, "not hers", codeOfCall(c.SetState, &alertsv1.SetStateRequest{MemberId: "Maria", Id: a.GetId(),
		State: "done"}), connect.CodeNotFound)
	done := call(t, c.DoneAll, &alertsv1.DoneAllRequest{MemberId: "George"})
	eq(t, "done", done.GetDone(), int32(2))
	soon := int32(5)
	p := call(t, c.PutPrefs, &alertsv1.PutPrefsRequest{MemberId: "George", SoonDays: &soon})
	eq(t, "prefs", []any{p.GetSoonDays(), p.GetReviewed()}, []any{int32(5), true})
	far := int32(61)
	eq(t, "too far", codeOfCall(c.PutPrefs, &alertsv1.PutPrefsRequest{MemberId: "George", SoonDays: &far}),
		connect.CodeInvalidArgument)
	ws := call(t, c.ListWatches, &alertsv1.ListWatchesRequest{MemberId: "George"})
	eq(t, "watches", ws.GetWatches()[0].GetAlerts(), int32(2))
	kinds := call(t, c.Watch, &alertsv1.PutWatchRequest{Watch: &alertsv1.WatchDef{Id: wd.GetId(),
		MemberId: "George", Kinds: []string{"expiry", "nope"}}})
	eq(t, "patched", kinds.GetKinds(), []string{"expiry"})
	call(t, c.Unwatch, &alertsv1.UnwatchRequest{MemberId: "George", Id: wd.GetId()})
	eq(t, "gone", len(call(t, c.ListWatches, &alertsv1.ListWatchesRequest{MemberId: "George"}).GetWatches()), 0)
}

// TestStream sends an alert raised after the stream began.
func TestStream(t *testing.T) {
	streamPoll = 20 * time.Millisecond
	w := baseWorld(t)
	c := client(t, w)
	w.watch("George", "Acme Corp", "")
	call(t, c.Scan, &alertsv1.ScanRequest{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		time.Sleep(100 * time.Millisecond)
		w.say(dayN(-2), stmt{s: "Acme Corp", p: "subscribesTo", o: "Scale"})
	}()
	st, err := c.Stream(ctx, connect.NewRequest(&alertsv1.StreamRequest{MemberId: "George"}))
	if err != nil {
		t.Fatal(err)
	}
	if !st.Receive() {
		t.Fatal(st.Err())
	}
	eq(t, "streamed", st.Msg().GetTitle(), "Changed: Acme Corp subscribes to Scale (was Launch)")
}
