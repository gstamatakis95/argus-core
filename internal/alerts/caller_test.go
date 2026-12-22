// Tests of whose alerts a call reaches: a person who signed in their own only, by every call and the stream, a machine
// those of whom it names, and a member of one namespace nothing in another.

package alerts

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	alertsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/alerts/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/alerts/v1/alertsv1connect"
	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/access"
)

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
		"Watch": codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Watch: &alertsv1.WatchDef{MemberId: member,
			TargetKind: "entity", TargetId: target}}),
		"Watch by id": codeOfCall(c.Watch, &alertsv1.PutWatchRequest{Watch: &alertsv1.WatchDef{MemberId: member,
			Id: watch, Kinds: []string{"expiry"}}}),
		"ListWatches": codeOfCall(c.ListWatches, &alertsv1.ListWatchesRequest{MemberId: member}),
		"Watching": codeOfCall(c.Watching, &alertsv1.WatchingRequest{MemberId: member, Kind: "entity",
			Id: target}),
		"ListAlerts": codeOfCall(c.ListAlerts, &alertsv1.ListAlertsRequest{MemberId: member}),
		"Count":      codeOfCall(c.Count, &alertsv1.CountRequest{MemberId: member}),
		"SetState":   codeOfCall(c.SetState, &alertsv1.SetStateRequest{MemberId: member, Id: alert, State: "read"}),
		"MarkRead":   codeOfCall(c.MarkRead, &alertsv1.MarkReadRequest{MemberId: member}),
		"DoneAll":    codeOfCall(c.DoneAll, &alertsv1.DoneAllRequest{MemberId: member}),
		"GetPrefs":   codeOfCall(c.GetPrefs, &alertsv1.GetPrefsRequest{MemberId: member}),
		"PutPrefs":   codeOfCall(c.PutPrefs, &alertsv1.PutPrefsRequest{MemberId: member, Owned: &no}),
		"Unwatch":    codeOfCall(c.Unwatch, &alertsv1.UnwatchRequest{MemberId: member, Id: watch}),
	}
}

// streamCode opens the stream of a member and returns the code it is refused with, zero when it stays open.
func streamCode(c alertsv1connect.AlertsServiceClient, member string) connect.Code {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	st, err := c.Stream(ctx, connect.NewRequest(&alertsv1.StreamRequest{MemberId: member}))
	if err == nil {
		defer func() { _ = st.Close() }()
		st.Receive()
		err = st.Err()
	}
	if err == nil || ctx.Err() != nil {
		return 0
	}
	return connect.CodeOf(err)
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
		eq(t, "Extend for "+name, codeOfCall(c.Extend, &alertsv1.ExtendRequest{MemberId: name, Id: alert}),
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
		l := call(t, c.ListAlerts, &alertsv1.ListAlertsRequest{MemberId: name})
		eq(t, "George lists as "+name, len(l.GetAlerts()) > 0 && l.GetAlerts()[0].GetMemberId() == "George", true)
		call(t, c.MarkRead, &alertsv1.MarkReadRequest{MemberId: name})
		no := false
		eq(t, "his preferences", call(t, c.PutPrefs, &alertsv1.PutPrefsRequest{MemberId: name,
			Owned: &no}).GetOwned(), false)
		call(t, c.Unwatch, &alertsv1.UnwatchRequest{MemberId: name, Id: watch})
		call(t, c.Watch, &alertsv1.PutWatchRequest{Watch: &alertsv1.WatchDef{MemberId: name, TargetKind: "entity",
			TargetId: acme}})
	}
}

// TestWhoSaysWhomTheyActFor lists Maria's alerts as callers who are no person that signed in, and as a person whose
// name the host does not give.
func TestWhoSaysWhomTheyActFor(t *testing.T) {
	w, _ := watched(t)
	req := &alertsv1.ListAlertsRequest{MemberId: "Maria"}
	for name, auth := range map[string]access.Authenticator{"one machine": nil, "a local host": access.Local{},
		"a service": always{Subject: "machine", Kind: access.Service}} {
		eq(t, name, len(call(t, clientOf(t, w, auth).ListAlerts, req).GetAlerts()) > 0, true)
	}
	c := clientOf(t, w, always{Kind: "user"})
	eq(t, "no name", codeOfCall(c.ListAlerts, req), connect.CodePermissionDenied)
	eq(t, "no name at all", codeOfCall(c.ListAlerts, &alertsv1.ListAlertsRequest{}), connect.CodePermissionDenied)
}

// TestAMemberOfAnotherNamespace names a namespace whose team the caller did not sign in to.
func TestAMemberOfAnotherNamespace(t *testing.T) {
	w, _ := watched(t)
	h := &Handler{A: w.al}
	ctx := WithMember(w.ctx, "George", scope.Default)
	list := func(ns string) error {
		_, err := h.ListAlerts(ctx, connect.NewRequest(&alertsv1.ListAlertsRequest{
			Scope: &commonv1.Scope{Tenant: scope.Default.Tenant, Namespace: ns}}))
		return err
	}
	if err := list(scope.Default.Namespace); err != nil {
		t.Fatal(err)
	}
	eq(t, "another namespace", connect.CodeOf(list("other")), connect.CodePermissionDenied)
}

// TestWhoIsWhoWithoutASpaceOrADot tells people apart whose names differ by a dot, and refuses a name of spaces.
func TestWhoIsWhoWithoutASpaceOrADot(t *testing.T) {
	w, _ := watched(t)
	w.team.AddMember("\u0130lker", "viewer").AddMember("Ilker", "viewer")
	eq(t, "one name", must(w.al.Person(w.ctx, "ILKER")), "Ilker")
	eq(t, "the other", must(w.al.Person(w.ctx, " \u0130LKER")), "\u0130lker")
	c := clientOf(t, w, always{Subject: "ilker", Kind: "user"})
	eq(t, "another letter", codeOfCall(c.GetPrefs, &alertsv1.GetPrefsRequest{MemberId: "\u0130lker"}),
		connect.CodePermissionDenied)
	blank := clientOf(t, w, always{Subject: " \t", Kind: "user"})
	eq(t, "spaces", codeOfCall(blank.GetPrefs, &alertsv1.GetPrefsRequest{}), connect.CodePermissionDenied)
}

// placedTeam is a team that notes in which scopes it is asked who is on it.
type placedTeam struct {
	*MemTeam
	asked sync.Map
}

// Members notes the scope of the context.
func (p *placedTeam) Members(ctx context.Context) ([]Member, error) {
	s, _ := scope.From(ctx)
	p.asked.Store(s, true)
	return p.MemTeam.Members(ctx)
}

// TestAStreamAsksTheTeamOfItsScope streams a namespace that only the message names.
func TestAStreamAsksTheTeamOfItsScope(t *testing.T) {
	w := baseWorld(t)
	team := &placedTeam{MemTeam: w.team}
	w.al.team = team
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	st, err := client(t, w).Stream(ctx, connect.NewRequest(&alertsv1.StreamRequest{MemberId: "George",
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
