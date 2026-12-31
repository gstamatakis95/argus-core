// Tests of what the rest of the program asks: who makes a request, what they may do, and who is on a team, and of the
// people the program makes up itself.

package people

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1/accessv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people/store/storetest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
)

// people are made up: a curator of one namespace, and somebody who may read all of them.
var people = []Invented{{Name: "Ann", Role: "curator"}, {Name: "Vera", Role: "viewer"}}

// local makes everybody without a token whoever runs the program, as on a laptop, and gives them a namespace.
func (h *harness) local() context.Context {
	h.svc.Namespaces = listed{"default": {{Name: "lab"}}}
	h.svc.Operator = func(r http.Header) bool { return r.Get("Authorization") == "" }
	return h.t.Context()
}

// lets tells whether the holder of some headers may take an action on a namespace.
func (h *harness) lets(head http.Header, ns, action string) bool {
	h.t.Helper()
	ok, why, err := h.svc.May(h.t.Context(), must(h.svc.Find(h.t.Context(), head)), ns, action)
	if err != nil || ok == (why != "") {
		h.t.Fatalf("%s on %q: %v %q %v", action, ns, ok, why, err)
	}
	return ok
}

// names are those of a team, each with the role.
func names(team []Teammate) []string {
	var out []string
	for _, m := range team {
		out = append(out, m.Name+" "+m.Role)
	}
	return out
}

// TestFindTheOperator acts as whoever runs the program: for themselves, for a member, and for somebody nobody knows.
func TestFindTheOperator(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		if err := h.svc.Invent(ctx, "default", "", people); err != nil {
			t.Fatal(err)
		}
		for actor, want := range map[string]struct {
			name        string
			all, member bool
		}{"": {"", true, false}, "Somebody%20New": {"Somebody New", true, false}, "ann": {"Ann", false, true}} {
			f := must(h.svc.Find(ctx, http.Header{ActorHeader: {actor}}))
			if f.Name != want.name || f.All != want.all || f.Member != want.member || f.Signed ||
				f.Tenant != "default" {
				t.Errorf("%q is found as %+v", actor, f)
			}
		}
		if !h.lets(http.Header{}, "any", access.MembersManage) || !h.lets(http.Header{ActorHeader: {"Ann"}}, "any",
			access.ReviewDecide) || h.lets(http.Header{ActorHeader: {"Ann"}}, "any", access.MembersManage) {
			t.Error("acting for a member does not give the member's rights")
		}
		if h.lets(http.Header{ActorHeader: {"Ann"}, TenantHeader: {"other"}}, "", access.WorkspaceRead) != true {
			t.Error("a member of one workspace has no name in another")
		}
	})
}

// TestFindByToken signs in with an access token. What the request says about the person changes nothing.
func TestFindByToken(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		made := must(h.svc.AddMember(ctx, connect.NewRequest(&accessv1.AddMemberRequest{Tenant: "default",
			Name: "Scout", Kind: "agent", Role: "member", Grants: []*accessv1.NamespaceGrant{{Namespace: "lab",
				Role: "reviewer"}}}))).Msg
		head := http.Header{"Authorization": {"Bearer " + made.GetToken()}, ActorHeader: {"Ada"}}
		f := must(h.svc.Find(ctx, head))
		if f.Name != "Scout" || !f.Signed || f.All || !f.Member || f.Kind != "agent" {
			t.Fatalf("found %+v", f)
		}
		if !h.lets(head, "lab", access.ReviewDecide) || h.lets(head, "other", access.OntologyRead) ||
			!h.lets(head, "other", access.WorkspaceRead) || !h.lets(head, "other", access.Anyone) {
			t.Error("a role on one namespace is one everywhere, or nowhere")
		}
		if got := must(h.svc.Rights(ctx, f, "other")); !slices.Equal(got, []string{access.WorkspaceRead}) {
			t.Errorf("rights elsewhere: %v", got)
		}
		away := http.Header{"Authorization": head["Authorization"], WebTenantHeader: {"acme"}}
		_, err := h.svc.Find(ctx, away)
		code(t, err, connect.CodePermissionDenied)
		_, err = h.svc.Find(ctx, http.Header{"Authorization": {"Bearer " + made.GetToken() + "0"}})
		code(t, err, connect.CodeUnauthenticated)
		h.svc.Operator = nil
		_, err = h.svc.Find(ctx, http.Header{})
		code(t, err, connect.CodeUnauthenticated)
	})
}

// TestTheTeamOfANamespace lists who can read each namespace, and follows clones and removals.
func TestTheTeamOfANamespace(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		if err := h.svc.Invent(ctx, "default", "lab", people); err != nil {
			t.Fatal(err)
		}
		team := func(ns string) string { return strings.Join(names(must(h.svc.Team(ctx, "default", ns))), ", ") }
		if got := team("lab") + "|" + team("default"); got != "Ann Curator, Vera Viewer|" {
			t.Errorf("the teams are %s", got)
		}
		if n := must(h.svc.CopyNamespace(ctx, "default", "lab", "copy")); n != 2 || team("copy") != team("lab") {
			t.Errorf("%d roles copied, the copy has %s", n, team("copy"))
		}
		if err := h.svc.Invent(ctx, "default", "board", []Invented{{Name: "Vera", Role: "admin"}}); err != nil {
			t.Fatal(err)
		}
		if n := must(h.svc.CopyNamespace(ctx, "default", "lab", "board")); n != 1 || !strings.Contains(team("board"),
			"Vera Admin") {
			t.Errorf("%d roles copied over the ones there, which are now %s", n, team("board"))
		}
		if err := h.svc.LeaveNamespace(ctx, "default", "lab"); err != nil || team("lab") != "" || team("copy") == "" {
			t.Errorf("after leaving: %s|%s %v", team("lab"), team("copy"), err)
		}
	})
}

// TestIntroduce names whoever runs the program, once, and never with a name somebody has.
func TestIntroduce(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		if err := h.svc.Invent(ctx, "default", "", people); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"", "  ", "ANN", strings.Repeat("x", 81), "Ada", "Eve"} {
			if err := h.svc.Introduce(ctx, name); err != nil {
				t.Fatal(err)
			}
		}
		if got := names(must(h.svc.Team(ctx, "default", "any"))); !slices.Equal(got, []string{"Ada Owner",
			"Ann Curator", "Vera Viewer"}) {
			t.Errorf("the team is %v", got)
		}
		f := must(h.svc.Find(ctx, http.Header{ActorHeader: {"Ada"}}))
		if !f.All {
			t.Errorf("whoever runs the program loses rights under their own name: %+v", f)
		}
	})
}

// TestInventedPeopleAreOnNoList has people of a sample and one of a demo team, and lists who belongs to the workspace.
func TestInventedPeopleAreOnNoList(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		if err := h.svc.Invent(ctx, "default", "", people); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.Enlist(ctx, "default", []Invented{{Name: "Maria", Role: "curator"}}); err != nil {
			t.Fatal(err)
		}
		got := must(h.client.ListMembers(ctx, connect.NewRequest(&accessv1.ListMembersRequest{Tenant: "default"})))
		ms := got.Msg.GetMembers()
		if len(ms) != 2 || ms[0].GetUser().GetName() != "Maria" || ms[1].GetUser().GetName() != "Owner" {
			t.Errorf("the members are %v", ms)
		}
		ws := must(h.client.Me(ctx, connect.NewRequest(&accessv1.MeRequest{})))
		if all := ws.Msg.GetWorkspaces(); len(all) != 1 || all[0].GetMemberCount() != 2 {
			t.Errorf("the workspaces are %v", all)
		}
		for _, m := range must(h.svc.Team(ctx, "default", "any")) {
			if m.Sample != slices.Contains([]string{"Ann", "Vera"}, m.Name) {
				t.Errorf("%s is marked %v", m.Name, m.Sample)
			}
		}
	})
}

// Tests for ways around the rules: rights through a team, the last owner, old invites, and unregistered namespaces.

// may asks whether somebody may act in acme.
func (h *harness) may(email, ns, action string) bool {
	return must(h.client.Check(context.Background(), as(h, email, &accessv1.CheckRequest{Tenant: "acme", Namespace: ns,
		Action: action}))).Msg.GetAllowed()
}

// TestATeamGivesNoMoreThanItsAdderHolds checks that whoever manages people but may not edit puts nobody in a team that
// may edit: not directly, not through an invite.
func TestATeamGivesNoMoreThanItsAdderHolds(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx, owner, hr := context.Background(), "owner@example.org", "hr@example.org"
		h.workspace()
		must(h.client.Grant(ctx, as(h, owner, &accessv1.GrantRequest{Tenant: "acme", Namespace: "calls", Role: "editor",
			Subject: &accessv1.Subject{Kind: "team", Id: "sales"}})))
		role := must(h.client.CreateRole(ctx, as(h, owner, &accessv1.CreateRoleRequest{Tenant: "acme", Name: "HR",
			Actions: []string{"workspace.read", "members.manage"}})))
		id := h.join(hr, role.Msg.GetId())
		_, err := h.client.SetTeamMembers(ctx, as(h, hr, &accessv1.SetTeamMembersRequest{Tenant: "acme", Id: "sales",
			Add: []string{id}}))
		code(t, err, connect.CodePermissionDenied)
		_, err = h.client.CreateInvite(ctx, as(h, hr, &accessv1.CreateInviteRequest{Tenant: "acme",
			Email: "friend@example.org", Role: role.Msg.GetId(), TeamIds: []string{"sales"}}))
		code(t, err, connect.CodePermissionDenied)
		if h.may(hr, "calls", "ontology.edit") {
			t.Error("HR may edit")
		}
		must(h.client.SetTeamMembers(ctx, as(h, owner, &accessv1.SetTeamMembersRequest{Tenant: "acme", Id: "sales",
			Add: []string{id}})))
		must(h.client.SetTeamMembers(ctx, as(h, hr, &accessv1.SetTeamMembersRequest{Tenant: "acme", Id: "sales",
			Remove: []string{id}})))
	})
}

// TestTwoOwnersDemoteEachOther checks that one of them stays an owner when both do it at the same moment.
func TestTwoOwnersDemoteEachOther(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		ids := map[string]string{"owner@example.org": h.userID("owner@example.org"),
			"b@example.org": h.join("b@example.org", "owner")}
		for range 15 {
			var wg sync.WaitGroup
			for by, of := range map[string]string{"owner@example.org": "b@example.org",
				"b@example.org": "owner@example.org"} {
				req := as(h, by, &accessv1.SetMemberRoleRequest{Tenant: "acme", UserId: ids[of], Role: "viewer"})
				wg.Go(func() { _, _ = h.client.SetMemberRole(ctx, req) })
			}
			wg.Wait()
			owner, other := "owner@example.org", "b@example.org"
			if !h.may(owner, "", "workspace.delete") {
				owner, other = other, owner
			}
			if !h.may(owner, "", "workspace.delete") {
				t.Fatal("the workspace has no owner")
			}
			must(h.client.SetMemberRole(ctx, as(h, owner, &accessv1.SetMemberRoleRequest{Tenant: "acme",
				UserId: ids[other], Role: "owner"})))
		}
	})
}

// TestAnInviteEndsWithItsSender checks that an invite gives nothing its sender may no longer give.
func TestAnInviteEndsWithItsSender(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		adm := h.join("adm@example.org", "admin")
		in := must(h.client.CreateInvite(ctx, as(h, "adm@example.org", &accessv1.CreateInviteRequest{Tenant: "acme",
			Email: "friend@example.org", Role: "admin"})))
		must(h.client.RemoveMember(ctx, as(h, "owner@example.org", &accessv1.RemoveMemberRequest{Tenant: "acme",
			UserId: adm})))
		_, err := h.client.AcceptInvite(ctx, as(h, "friend@example.org", &accessv1.InviteRef{Tenant: "acme",
			Id: in.Msg.GetId()}))
		code(t, err, connect.CodeFailedPrecondition)
	})
}

// TestANamespaceNobodyRegistered checks that rights on the whole workspace cover a namespace made in the workbench, and
// that rights on another namespace do not.
func TestANamespaceNobodyRegistered(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		role := must(h.client.CreateRole(ctx, as(h, "owner@example.org", &accessv1.CreateRoleRequest{Tenant: "acme",
			Name: "Guest", Actions: []string{"workspace.read"}})))
		id := h.join("guest@example.org", role.Msg.GetId())
		must(h.client.Grant(ctx, as(h, "owner@example.org", &accessv1.GrantRequest{Tenant: "acme", Namespace: "calls",
			Role: "editor", Subject: &accessv1.Subject{Kind: "user", Id: id}})))
		if !h.may("owner@example.org", "copy-of-calls", "ontology.edit") {
			t.Error("the owner may not edit a copy made in the workbench")
		}
		if !h.may("guest@example.org", "calls", "ontology.edit") || h.may("guest@example.org", "copy-of-calls",
			"ontology.read") {
			t.Error("a grant on one namespace reaches another, or not its own")
		}
	})
}

// TestAnUncheckedAddressDecidesNothing has Eve hold a person whom one provider gave Ann's address, and enter that
// address at a trusted provider, which has not checked it. Ann's own first sign-in there must not make her Eve's
// person.
func TestAnUncheckedAddressDecidesNothing(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx, address := context.Background(), "ann@example.org"
		h.svc.Cfg.TrustEmail = []string{"company"}
		must(h.client.CreateWorkspace(ctx, as(h, address, &accessv1.CreateWorkspaceRequest{Name: "Trap"})))
		token := must(h.client.CreateToken(ctx, as(h, address, &accessv1.CreateTokenRequest{Tenant: "trap",
			Everywhere: true}))).Msg.GetSecret()
		k, eve, err := h.svc.readToken(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		second := must(h.svc.signIn(ctx, "company", identity.Login{Subject: "eve", Email: "eve@example.org"}))
		err = h.db.Tx(ctx, store.Bind{Tenant: k.Tenant, User: eve.ID}, func(tx store.Tx) error {
			return link(ctx, tx, second, k, eve)
		})
		if err != nil {
			t.Fatal(err)
		}
		must(h.svc.signIn(ctx, "company", identity.Login{Subject: "eve", Email: address}))
		ann := must(h.svc.signIn(ctx, "company", identity.Login{Subject: "ann", Email: address, EmailVerified: true}))
		if ann.ID == eve.ID {
			t.Error("Ann became Eve's person")
		}
	})
}

// TestLockWorkspaceNeedsTheWorkspace checks that a workspace nobody made cannot be locked.
func TestLockWorkspaceNeedsTheWorkspace(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		h.workspace()
		err := h.db.Tx(context.Background(), store.Bind{Tenant: "nowhere"}, func(tx store.Tx) error {
			return tx.LockWorkspace(context.Background(), "nowhere")
		})
		if err == nil {
			t.Error("locked a workspace that is not there")
		}
	})
}

// Tests of usernames and passwords: whom a username belongs to, the sessions a new password ends, and the queue in
// front of the slow hash.

// maria adds somebody to a workspace with the username maria and returns their id.
func (h *harness) maria(tenant, name string) (string, error) {
	r, err := h.client.AddMember(context.Background(), as(h, boss, &accessv1.AddMemberRequest{Tenant: tenant,
		Name: name, Role: "viewer", Username: "maria", Password: "x"}))
	if err != nil {
		return "", err
	}
	return r.Msg.GetMember().GetUser().GetId(), nil
}

// TestAUsernameIsFreeAgain checks a username can be given again once whoever had it is in no workspace, and that their
// session ends.
func TestAUsernameIsFreeAgain(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.svc.Passwords = true
		h.workspace()
		must(h.client.CreateWorkspace(ctx, as(h, boss, &accessv1.CreateWorkspaceRequest{Name: "Globex"})))
		first := must(h.maria("acme", "Maria"))
		session := must(h.svc.PasswordSession(ctx, "maria", "x", time.Hour))
		must(h.client.RemoveMember(ctx, as(h, boss, &accessv1.RemoveMemberRequest{Tenant: "acme", UserId: first})))
		if _, err := h.svc.bySession(ctx, session); err == nil {
			t.Error("the session of somebody who was removed goes on")
		}
		must(h.maria("globex", "Maria"))
		_, err := h.maria("acme", "Maria Two")
		code(t, err, connect.CodeAlreadyExists)
		must(h.client.DeleteWorkspace(ctx, as(h, boss, &accessv1.DeleteWorkspaceRequest{Tenant: "globex",
			Confirm: "globex"})))
		must(h.maria("acme", "Maria Two"))
	})
}

// TestAnAgentGetsNoPassword checks nobody gives an agent a password after it was added either.
func TestAnAgentGetsNoPassword(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		h.svc.Passwords = true
		h.workspace()
		bot, _ := h.add("agent", "Bot", "editor")
		_, err := h.client.SetPassword(context.Background(), as(h, boss, &accessv1.SetPasswordRequest{Tenant: "acme",
			UserId: bot, Username: "bot", Password: "x"}))
		code(t, err, connect.CodeInvalidArgument)
	})
}

// TestAFirstPasswordEndsSessions checks whoever came in with admin and admin is out once there is a real password.
func TestAFirstPasswordEndsSessions(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.svc.Passwords = true
		must(h.svc.FirstAdmin(ctx, ""))
		session := must(h.svc.PasswordSession(ctx, StandardName, StandardPassword, time.Hour))
		if _, err := h.svc.bySession(ctx, session); err != nil {
			t.Fatal(err)
		}
		must(h.svc.FirstAdmin(ctx, "a-real-secret"))
		if _, err := h.svc.bySession(ctx, session); err == nil {
			t.Error("the session made with admin and admin goes on")
		}
	})
}

// TestAdminHasANameInEveryWorkspace checks admin is on the team of a workspace that was made before they had a name.
func TestAdminHasANameInEveryWorkspace(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.svc.Passwords = true
		c := must(h.svc.theOperator(ctx))
		if err := h.svc.DB.Tx(ctx, store.Bind{Tenant: "old", User: c.ID}, func(tx store.Tx) error {
			return createWorkspace(ctx, tx, c, "old", "Old")
		}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			must(h.svc.FirstAdmin(ctx, ""))
		}
		if team := must(h.svc.Team(ctx, "old", "default")); len(team) != 1 || team[0].Name != StandardName {
			t.Errorf("the team is %v", team)
		}
	})
}

// TestTheQueueOfPasswordsEnds checks callers who left hold up nobody, and that a queue that is full sends people away.
func TestTheQueueOfPasswordsEnds(t *testing.T) {
	var d desk
	d.open()
	for range maxHashing {
		d.seats <- struct{}{}
	}
	ctx, leave := context.WithCancel(t.Context())
	done := make(chan error, maxWaiting)
	for i := range maxWaiting {
		go func() {
			_, err := d.compare(ctx, fmt.Sprint("stranger", i), "", "x")
			done <- err
		}()
	}
	for len(d.queue) < maxWaiting {
		time.Sleep(time.Millisecond)
	}
	for range maxHashing {
		d.queue <- struct{}{}
	}
	if _, err := d.compare(t.Context(), "maria", "", "x"); !errors.Is(err, errBusy) {
		t.Errorf("one more than may wait got %v", err)
	}
	leave()
	for range maxWaiting {
		if err := <-done; !errors.Is(err, errBusy) {
			t.Errorf("a caller who left got %v", err)
		}
	}
	for range maxHashing {
		<-d.seats
		<-d.queue
	}
	hash := must(hashPassword("x"))
	if right, err := d.compare(t.Context(), "maria", hash, "x"); !right || err != nil {
		t.Errorf("the right password after the crowd: %v %v", right, err)
	}
}

// TestTheWaitRefusesTheRightPassword checks nobody learns during the wait which password is right, though it was right
// before, and that it works again after the wait. A right one is not counted, so a program may send it with every call.
func TestTheWaitRefusesTheRightPassword(t *testing.T) {
	var d desk
	clock, before := now(), now
	now = func() time.Time { return clock }
	t.Cleanup(func() { now = before })
	hash := must(hashPassword("tulip"))
	for range 3 * maxWrong {
		if right, err := d.compare(t.Context(), "dana", hash, "tulip"); !right || err != nil {
			t.Fatalf("the right password: %v %v", right, err)
		}
	}
	for i := range maxWrong {
		if right, err := d.compare(t.Context(), "dana", hash, fmt.Sprint(i)); right || err != nil {
			t.Fatalf("wrong password %d: %v %v", i+1, right, err)
		}
	}
	if right, err := d.compare(t.Context(), "dana", hash, "tulip"); right || !errors.Is(err, errTries) {
		t.Errorf("the right password during the wait: %v %v", right, err)
	}
	clock = clock.Add(tryFor)
	if right, err := d.compare(t.Context(), "dana", hash, "tulip"); !right || err != nil {
		t.Errorf("the right password after the wait: %v %v", right, err)
	}
}

// Tests of the access service on every store, through its Connect handler: the invite life cycle, the rules that stop
// escalation and orphaned workspaces, the tenancy wall, team and namespace grants, custom roles and Check.

// harness is a service on a fresh schema with a stub issuer to sign people in.
type harness struct {
	t      *testing.T
	stub   *stub
	svc    *Service
	client accessv1connect.AccessServiceClient
	db     store.Store
}

// onEach runs a test against the service on an empty store of every adapter.
func onEach(t *testing.T, fn func(t *testing.T, h *harness)) {
	t.Helper()
	storetest.Each(t, func(t *testing.T, db store.Store) { fn(t, newHarness(t, db)) })
}

// newHarness starts the service on a store.
func newHarness(t *testing.T, db store.Store) *harness {
	t.Helper()
	idp := &stub{}
	svc := &Service{DB: db, Engine: access.Grants{}, Namespaces: listed{}, Providers: []identity.Provider{idp},
		Cfg: Config{Creators: []string{"*"}, ServiceToken: "svc-token"}}
	mux := http.NewServeMux()
	mux.Handle(accessv1connect.NewAccessServiceHandler(svc))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &harness{t: t, stub: idp, svc: svc, db: db, client: accessv1connect.NewAccessServiceClient(srv.Client(),
		srv.URL)}
}

// as returns a request signed in as an address.
func as[T any](h *harness, email string, msg *T) *connect.Request[T] {
	h.t.Helper()
	tok, err := h.stub.Sign(email, "", "test", time.Hour)
	if err != nil {
		h.t.Fatal(err)
	}
	r := connect.NewRequest(msg)
	r.Header().Set("Authorization", "Bearer "+tok)
	return r
}

// must returns v, and panics (failing the test) on an error.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// code fails unless err carries the Connect code want.
func code(t *testing.T, err error, want connect.Code) {
	t.Helper()
	if connect.CodeOf(err) != want {
		t.Fatalf("got %v, want %v", err, want)
	}
}

// userID signs in an address and returns its subject.
func (h *harness) userID(email string) string {
	ctx := context.Background()
	me := must(h.client.Me(ctx, as(h, email, &accessv1.MeRequest{})))
	return me.Msg.GetUser().GetId()
}

// workspace creates acme owned by owner@example.org with a team and a second namespace.
func (h *harness) workspace() {
	ctx := context.Background()
	must(h.client.CreateWorkspace(ctx, as(h, "owner@example.org", &accessv1.CreateWorkspaceRequest{Name: "Acme"})))
	must(h.client.CreateTeam(ctx, as(h, "owner@example.org", &accessv1.CreateTeamRequest{Tenant: "acme",
		Name: "Sales"})))
	must(h.client.CreateNamespace(ctx, as(h, "owner@example.org", &accessv1.CreateNamespaceRequest{
		Tenant: "acme", Name: "calls"})))
}

// join invites an address with a role and accepts as them.
func (h *harness) join(email, role string, teams ...string) string {
	ctx := context.Background()
	in := must(h.client.CreateInvite(ctx, as(h, "owner@example.org", &accessv1.CreateInviteRequest{
		Tenant: "acme", Email: email, Role: role, TeamIds: teams})))
	must(h.client.AcceptInvite(ctx, as(h, email, &accessv1.InviteRef{Tenant: "acme", Id: in.Msg.GetId()})))
	return h.userID(email)
}

// TestInviteLifeCycle covers pending, accepted, rejected, revoked and expired.
func TestInviteLifeCycle(t *testing.T) {
	onEach(t, testInviteLifeCycle)
}

// testInviteLifeCycle is TestInviteLifeCycle on one store.
func testInviteLifeCycle(t *testing.T, h *harness) {
	ctx := context.Background()
	h.workspace()
	inv := must(h.client.CreateInvite(ctx, as(h, "owner@example.org", &accessv1.CreateInviteRequest{
		Tenant: "acme", Email: "Ann@Example.org", Role: "reviewer", TeamIds: []string{"sales"},
		Grants: []*accessv1.NamespaceGrant{{Namespace: "calls", Role: "editor"}}})))
	if inv.Msg.GetEmail() != "ann@example.org" || inv.Msg.GetTeamNames()[0] != "Sales" {
		t.Fatalf("invite not normalised: %v", inv.Msg)
	}
	_, err := h.client.CreateInvite(ctx, as(h, "owner@example.org", &accessv1.CreateInviteRequest{Tenant: "acme",
		Email: "ann@example.org", Role: "viewer"}))
	code(t, err, connect.CodeAlreadyExists)
	mine := must(h.client.ListMyInvites(ctx, as(h, "ann@example.org", &accessv1.ListMyInvitesRequest{})))
	if len(mine.Msg.GetInvites()) != 1 || mine.Msg.GetInvites()[0].GetWorkspaceName() != "Acme" {
		t.Fatalf("inbox: %v", mine.Msg)
	}
	_, err = h.client.AcceptInvite(ctx, as(h, "bob@example.org", &accessv1.InviteRef{Tenant: "acme",
		Id: inv.Msg.GetId()}))
	code(t, err, connect.CodeNotFound)
	must(h.client.AcceptInvite(ctx, as(h, "ann@example.org", &accessv1.InviteRef{Tenant: "acme",
		Id: inv.Msg.GetId()})))
	ann := h.userID("ann@example.org")
	check := func(ns, action string) bool {
		r := connect.NewRequest(&accessv1.CheckRequest{UserId: ann, Tenant: "acme", Namespace: ns, Action: action})
		r.Header().Set("Authorization", "Bearer svc-token")
		return must(h.client.Check(ctx, r)).Msg.GetAllowed()
	}
	if !check("calls", "ontology.edit") || check("default", "ontology.edit") || !check("default", "review.decide") {
		t.Fatal("accepted invite did not give its role and namespace grant")
	}
	_, err = h.client.AcceptInvite(ctx, as(h, "ann@example.org", &accessv1.InviteRef{Tenant: "acme",
		Id: inv.Msg.GetId()}))
	code(t, err, connect.CodeFailedPrecondition)

	rej := must(h.client.CreateInvite(ctx, as(h, "owner@example.org", &accessv1.CreateInviteRequest{
		Tenant: "acme", Email: "rae@example.org", Role: "viewer"})))
	got := must(h.client.RejectInvite(ctx, as(h, "rae@example.org", &accessv1.InviteRef{Tenant: "acme",
		Id: rej.Msg.GetId()})))
	if got.Msg.GetState() != accessv1.InviteState_INVITE_STATE_REJECTED {
		t.Fatalf("state %v", got.Msg.GetState())
	}
	rev := must(h.client.CreateInvite(ctx, as(h, "owner@example.org", &accessv1.CreateInviteRequest{
		Tenant: "acme", Email: "rex@example.org", Role: "viewer"})))
	must(h.client.RevokeInvite(ctx, as(h, "owner@example.org", &accessv1.InviteRef{Tenant: "acme",
		Id: rev.Msg.GetId()})))
	_, err = h.client.AcceptInvite(ctx, as(h, "rex@example.org", &accessv1.InviteRef{Tenant: "acme",
		Id: rev.Msg.GetId()}))
	code(t, err, connect.CodeFailedPrecondition)

	eve := store.Invite{Tenant: "acme", ID: "ran-out", Email: "eve@example.org", Role: "viewer",
		InvitedBy: h.userID("owner@example.org"), CreatedAt: time.Now(), ExpiresAt: time.Now().Add(-time.Minute)}
	storetest.In(t, h.db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
		return tx.InsertInvite(ctx, eve)
	})
	_, err = h.client.AcceptInvite(ctx, as(h, "eve@example.org", &accessv1.InviteRef{Tenant: "acme",
		Id: eve.ID}))
	code(t, err, connect.CodeFailedPrecondition)
	must(h.client.CreateInvite(ctx, as(h, "owner@example.org", &accessv1.CreateInviteRequest{
		Tenant: "acme", Email: "eve@example.org", Role: "viewer"})))
	audit := must(h.client.ListAudit(ctx, as(h, "owner@example.org", &accessv1.ListAuditRequest{Tenant: "acme",
		ActionPrefix: "invite."})))
	seen := map[string]bool{}
	for _, e := range audit.Msg.GetEvents() {
		seen[e.GetAction()] = true
	}
	for _, a := range []string{"invite.created", "invite.accepted", "invite.rejected", "invite.revoked"} {
		if !seen[a] {
			t.Errorf("audit lacks %s", a)
		}
	}
}

// TestNoEscalationAndOwnersStay covers giving more than you have and losing the last owner.
func TestNoEscalationAndOwnersStay(t *testing.T) {
	onEach(t, testNoEscalationAndOwnersStay)
}

// testNoEscalationAndOwnersStay is TestNoEscalationAndOwnersStay on one store.
func testNoEscalationAndOwnersStay(t *testing.T, h *harness) {
	ctx := context.Background()
	h.workspace()
	adminID := h.join("adm@example.org", "admin")
	viewerID := h.join("vic@example.org", "viewer")
	_, err := h.client.SetMemberRole(ctx, as(h, "adm@example.org", &accessv1.SetMemberRoleRequest{Tenant: "acme",
		UserId: viewerID, Role: "owner"}))
	code(t, err, connect.CodePermissionDenied)
	_, err = h.client.CreateInvite(ctx, as(h, "vic@example.org", &accessv1.CreateInviteRequest{Tenant: "acme",
		Email: "x@example.org", Role: "viewer"}))
	code(t, err, connect.CodePermissionDenied)
	owner := h.userID("owner@example.org")
	_, err = h.client.RemoveMember(ctx, as(h, "adm@example.org", &accessv1.RemoveMemberRequest{Tenant: "acme",
		UserId: owner}))
	code(t, err, connect.CodePermissionDenied)
	_, err = h.client.SetMemberRole(ctx, as(h, "owner@example.org", &accessv1.SetMemberRoleRequest{Tenant: "acme",
		UserId: owner, Role: "admin"}))
	code(t, err, connect.CodeFailedPrecondition)
	must(h.client.SetMemberRole(ctx, as(h, "adm@example.org", &accessv1.SetMemberRoleRequest{Tenant: "acme",
		UserId: viewerID, Role: "editor"})))
	must(h.client.RemoveMember(ctx, as(h, "vic@example.org", &accessv1.RemoveMemberRequest{Tenant: "acme",
		UserId: viewerID})))
	_, err = h.client.ListMembers(ctx, as(h, "vic@example.org", &accessv1.ListMembersRequest{Tenant: "acme"}))
	code(t, err, connect.CodePermissionDenied)
	_ = adminID
}

// TestTenancyWall checks that a member of one workspace sees nothing of another, even in the store.
func TestTenancyWall(t *testing.T) {
	onEach(t, testTenancyWall)
}

// testTenancyWall is TestTenancyWall on one store.
func testTenancyWall(t *testing.T, h *harness) {
	ctx := context.Background()
	h.workspace()
	must(h.client.CreateWorkspace(ctx, as(h, "other@example.org", &accessv1.CreateWorkspaceRequest{
		Name: "Globex"})))
	_, err := h.client.ListMembers(ctx, as(h, "other@example.org", &accessv1.ListMembersRequest{Tenant: "acme"}))
	code(t, err, connect.CodePermissionDenied)
	other := h.userID("other@example.org")
	storetest.In(t, h.db, store.Bind{Tenant: "globex", User: other}, func(ctx context.Context, tx store.Tx) error {
		ts, err := tx.Teams(ctx, "acme")
		gs, err2 := tx.Grants(ctx, "acme")
		ok, err3 := tx.WorkspaceExists(ctx, "acme")
		if len(ts)+len(gs) != 0 || ok {
			t.Errorf("rows of acme came through: %v %v, workspace %v", ts, gs, ok)
		}
		return errors.Join(err, err2, err3)
	})
	me := must(h.client.Me(ctx, as(h, "other@example.org", &accessv1.MeRequest{})))
	if len(me.Msg.GetWorkspaces()) != 1 || me.Msg.GetWorkspaces()[0].GetId() != "globex" {
		t.Fatalf("workspaces: %v", me.Msg.GetWorkspaces())
	}
}

// TestTeamGrantsAndCustomRoles covers a team's namespace grant, a custom role, its recompile and Effective.
func TestTeamGrantsAndCustomRoles(t *testing.T) {
	onEach(t, testTeamGrantsAndCustomRoles)
}

// testTeamGrantsAndCustomRoles is TestTeamGrantsAndCustomRoles on one store.
func testTeamGrantsAndCustomRoles(t *testing.T, h *harness) {
	ctx := context.Background()
	h.workspace()
	sam := h.join("sam@example.org", "viewer", "sales")
	must(h.client.Grant(ctx, as(h, "owner@example.org", &accessv1.GrantRequest{Tenant: "acme",
		Subject: &accessv1.Subject{Kind: "team", Id: "sales"}, Role: "editor", Namespace: "calls"})))
	role := must(h.client.CreateRole(ctx, as(h, "owner@example.org", &accessv1.CreateRoleRequest{Tenant: "acme",
		Name: "Uploader", Actions: []string{"workspace.read", "sources.upload"}})))
	must(h.client.Grant(ctx, as(h, "owner@example.org", &accessv1.GrantRequest{Tenant: "acme",
		Subject: &accessv1.Subject{Kind: "user", Id: sam}, Role: role.Msg.GetId(), Namespace: "default"})))
	allowed := func() map[string]bool {
		eff := must(h.client.Effective(ctx, as(h, "owner@example.org", &accessv1.EffectiveRequest{
			Tenant: "acme", UserId: sam})))
		out := map[string]bool{}
		for _, c := range eff.Msg.GetCells() {
			out[c.GetNamespace()+"|"+c.GetAction()] = c.GetAllowed()
		}
		return out
	}
	a := allowed()
	if !a["calls|ontology.edit"] || a["default|ontology.edit"] || !a["default|sources.upload"] {
		t.Fatalf("effective: %v", a)
	}
	must(h.client.UpdateRole(ctx, as(h, "owner@example.org", &accessv1.UpdateRoleRequest{Tenant: "acme",
		Id: role.Msg.GetId(), Name: "Uploader", Actions: []string{"workspace.read", "sources.delete"}})))
	a = allowed()
	if a["default|sources.upload"] || !a["default|sources.delete"] {
		t.Fatalf("role change not recompiled: %v", a)
	}
	_, err := h.client.DeleteRole(ctx, as(h, "owner@example.org", &accessv1.DeleteRoleRequest{Tenant: "acme",
		Id: role.Msg.GetId()}))
	code(t, err, connect.CodeFailedPrecondition)
	must(h.client.DeleteTeam(ctx, as(h, "owner@example.org", &accessv1.DeleteTeamRequest{Tenant: "acme",
		Id: "sales"})))
	if allowed()["calls|ontology.edit"] {
		t.Fatal("deleting the team kept its grant")
	}
}

// TestWhoAmI names a person by their verified address in lower case, never by the name they chose, and nobody else.
func TestWhoAmI(t *testing.T) {
	onEach(t, testWhoAmI)
}

// testWhoAmI is TestWhoAmI on one store.
func testWhoAmI(t *testing.T, h *harness) {
	ctx := context.Background()
	for email, name := range map[string]string{"Ann@Example.com": "Same Name", "bob@example.com": "Same Name"} {
		r := connect.NewRequest(&accessv1.WhoAmIRequest{})
		r.Header().Set("Authorization", "Bearer "+must(h.stub.Sign(email, name, "test", time.Hour)))
		if got := must(h.client.WhoAmI(ctx, r)).Msg.GetName(); got != strings.ToLower(email) {
			t.Errorf("%s is named %q", email, got)
		}
	}
	_, err := h.client.WhoAmI(ctx, connect.NewRequest(&accessv1.WhoAmIRequest{}))
	code(t, err, connect.CodeUnauthenticated)
	h.stub.Unverified = true
	_, err = h.client.WhoAmI(ctx, as(h, "ann@example.com", &accessv1.WhoAmIRequest{}))
	code(t, err, connect.CodePermissionDenied)
}

// TestCheckNeedsServiceToken refuses a person checking for someone else.
func TestCheckNeedsServiceToken(t *testing.T) {
	onEach(t, testCheckNeedsServiceToken)
}

// testCheckNeedsServiceToken is TestCheckNeedsServiceToken on one store.
func testCheckNeedsServiceToken(t *testing.T, h *harness) {
	h.workspace()
	owner := h.userID("owner@example.org")
	_, err := h.client.Check(context.Background(), as(h, "nobody@example.org", &accessv1.CheckRequest{
		UserId: owner, Tenant: "acme", Action: "ontology.read"}))
	code(t, err, connect.CodePermissionDenied)
	_, err = h.client.Me(context.Background(), connect.NewRequest(&accessv1.MeRequest{}))
	if !errors.Is(err, err) || connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("anonymous Me: %v", err)
	}
}

// Tests of logins: which person one belongs to, teams that follow a group, and the life of a workspace.

// addWithAddress adds a person by hand under an address and returns their id and token.
func (h *harness) addWithAddress(name, email string) (string, string) {
	got := must(h.client.AddMember(context.Background(), as(h, boss, &accessv1.AddMemberRequest{Tenant: "acme",
		Name: name, Email: email, Role: "editor"}))).Msg
	return got.GetMember().GetUser().GetId(), got.GetToken()
}

// TestALoginJoinsByAddressOnlyWhenTrusted checks an address joins a login to a person only when the provider checked it
// and is trusted with it.
func TestALoginJoinsByAddressOnlyWhenTrusted(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		h.workspace()
		ann, _ := h.addWithAddress("Ann", "ann@example.org")
		bob, _ := h.addWithAddress("Bob", "bob@example.org")
		if h.userID("ann@example.org") == ann {
			t.Error("a provider nobody trusts took over a person")
		}
		h.svc.Cfg.TrustEmail = []string{"stub"}
		h.stub.Unverified = true
		if h.userID("Bob@example.org") == bob {
			t.Error("an address nobody checked took over a person")
		}
		h.stub.Unverified = false
		cat, _ := h.addWithAddress("Cat", "cat@example.org")
		if h.userID("Cat@example.org") != cat || h.userID("cat@example.org") != cat {
			t.Error("a trusted provider's login made a second person")
		}
	})
}

// TestLinkALogin checks somebody added by hand can sign in once they show their token, and nobody else as them.
func TestLinkALogin(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		ann, token := h.addWithAddress("Ann", "")
		_, err := h.client.LinkLogin(ctx, with(token, &accessv1.LinkLoginRequest{Token: token}))
		code(t, err, connect.CodeFailedPrecondition)
		_, err = h.client.LinkLogin(ctx, as(h, boss, &accessv1.LinkLoginRequest{Token: token}))
		code(t, err, connect.CodeFailedPrecondition)
		must(h.client.LinkLogin(ctx, as(h, "ann@example.org", &accessv1.LinkLoginRequest{Token: token})))
		if h.userID("ann@example.org") != ann || !h.may("ann@example.org", "calls", "ontology.edit") {
			t.Error("Ann signs in as somebody else")
		}
		_, err = h.client.LinkLogin(ctx, as(h, "eve@example.org", &accessv1.LinkLoginRequest{Token: token}))
		code(t, err, connect.CodeUnauthenticated)
		ls := must(h.client.ListLogins(ctx, as(h, boss, &accessv1.ListLoginsRequest{Tenant: "acme", UserId: ann}))).Msg
		if len(ls.GetLogins()) != 1 || ls.GetLogins()[0].GetProvider() != "stub" {
			t.Errorf("logins %v", ls)
		}
	})
}

// TestASessionFollowsItsLogin checks somebody who links their login stays signed in, as the person they are now.
func TestASessionFollowsItsLogin(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		ann, token := h.addWithAddress("Ann", "")
		raw, err := h.svc.OpenSession(ctx, "stub", identity.Login{Subject: "ann", Email: "ann@example.org",
			EmailVerified: true}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		cookie := SessionCookie + "=" + raw
		link := connect.NewRequest(&accessv1.LinkLoginRequest{Token: token})
		link.Header().Set("Cookie", cookie)
		must(h.client.LinkLogin(ctx, link))
		me := connect.NewRequest(&accessv1.MeRequest{})
		me.Header().Set("Cookie", cookie)
		if got := must(h.client.Me(ctx, me)).Msg.GetUser().GetId(); got != ann {
			t.Errorf("the session belongs to %s, not to %s", got, ann)
		}
	})
}

// TestAnEndingTokenLinksNoLogin checks a token that ends cannot give somebody a sign-in that does not.
func TestAnEndingTokenLinksNoLogin(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		bob, _ := h.add("person", "Bob", "editor")
		k := must(h.client.CreateToken(ctx, as(h, boss, &accessv1.CreateTokenRequest{Tenant: "acme", UserId: bob,
			ExpiresInDays: 1}))).Msg.GetSecret()
		_, err := h.client.LinkLogin(ctx, as(h, "eve@example.org", &accessv1.LinkLoginRequest{Token: k}))
		code(t, err, connect.CodePermissionDenied)
		if h.may("eve@example.org", "calls", "ontology.edit") {
			t.Error("the holder of a token for one day signs in as Bob for ever")
		}
	})
}

// TestTheFirstLoginEndsPreparedWaysIn checks whoever added somebody by hand has no way in as them once they sign in.
func TestTheFirstLoginEndsPreparedWaysIn(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		h.svc.Passwords, h.svc.Cfg.TrustEmail = true, []string{"stub"}
		added := must(h.client.AddMember(ctx, as(h, boss, &accessv1.AddMemberRequest{Tenant: "acme", Name: "Ceo",
			Email: "ceo@example.org", Role: "viewer", Username: "trap", Password: "x"})))
		id := added.Msg.GetMember().GetUser().GetId()
		k := must(h.client.CreateToken(ctx, as(h, boss, &accessv1.CreateTokenRequest{Tenant: "acme",
			UserId: id}))).Msg.GetSecret()
		all := connect.NewRequest(&accessv1.CreateTokenRequest{Tenant: "acme", Everywhere: true})
		all.Header().Set("Authorization", trapped)
		everywhere := must(h.client.CreateToken(ctx, all)).Msg.GetSecret()
		if h.userID("ceo@example.org") != id {
			t.Fatal("the login did not find the person")
		}
		for _, token := range []string{k, everywhere} {
			_, err := h.client.Me(ctx, with(token, &accessv1.MeRequest{}))
			code(t, err, connect.CodeUnauthenticated)
		}
		r := connect.NewRequest(&accessv1.MeRequest{})
		r.Header().Set("Authorization", trapped)
		_, err := h.client.Me(ctx, r)
		code(t, err, connect.CodeUnauthenticated)
		mine := must(h.client.CreateToken(ctx, as(h, "ceo@example.org", &accessv1.CreateTokenRequest{
			Tenant: "acme"}))).Msg.GetSecret()
		h.userID("ceo@example.org")
		if !h.can(mine, "", "ontology.read") {
			t.Error("a later sign-in ended a token they made themselves")
		}
	})
}

// trapped is how curl sends the username trap with the password x.
const trapped = "Basic dHJhcDp4"

// TestAnUntrustedProviderDecidesNobody checks an address that only a provider nobody trusts vouches for does not decide
// whom the login of a trusted one becomes.
func TestAnUntrustedProviderDecidesNobody(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.svc.Cfg.TrustEmail = []string{"stub", "third"}
		as := func(provider, subject string) string {
			return must(h.svc.signIn(ctx, provider, identity.Login{Subject: subject, Email: "ann@example.org",
				EmailVerified: true})).ID
		}
		eve := as("second", "eve")
		ann := as("stub", "ann")
		if ann == eve {
			t.Error("Ann's first sign-in made her the person whom Eve signs in as")
		}
		if as("third", "ann") != ann {
			t.Error("two trusted providers made two people of one address")
		}
	})
}

// TestATeamFollowsAGroup checks the provider's groups decide who is in a team that follows one, and nobody else does.
func TestATeamFollowsAGroup(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		h.stub.Groups = map[string][]string{"ann@example.org": {"ops", "all"}}
		h.join("ann@example.org", "viewer")
		bob := h.join("bob@example.org", "viewer")
		team := must(h.client.CreateTeam(ctx, as(h, boss, &accessv1.CreateTeamRequest{Tenant: "acme", Name: "Ops",
			Group: "stub:ops"}))).Msg
		must(h.client.Grant(ctx, as(h, boss, &accessv1.GrantRequest{Tenant: "acme", Namespace: "calls", Role: "editor",
			Subject: &accessv1.Subject{Kind: "team", Id: "ops"}})))
		if len(team.GetMemberIds()) != 1 || !h.may("ann@example.org", "calls", "ontology.edit") {
			t.Errorf("the team starts with %v", team.GetMemberIds())
		}
		_, err := h.client.SetTeamMembers(ctx, as(h, boss, &accessv1.SetTeamMembersRequest{Tenant: "acme", Id: "ops",
			Add: []string{bob}}))
		code(t, err, connect.CodeFailedPrecondition)
		h.stub.Groups = map[string][]string{"bob@example.org": {"ops"}, "ann@example.org": {}}
		if !h.may("bob@example.org", "calls", "ontology.edit") || h.may("ann@example.org", "calls", "ontology.edit") {
			t.Error("the team did not follow the group")
		}
		h.stub.Groups["cat@example.org"] = []string{"ops"}
		h.join("cat@example.org", "viewer")
		if !h.may("cat@example.org", "calls", "ontology.edit") {
			t.Error("somebody who joins later is not in the team")
		}
		_, err = h.client.CreateTeam(ctx, as(h, boss, &accessv1.CreateTeamRequest{Tenant: "acme", Name: "X",
			Group: "ops"}))
		code(t, err, connect.CodeInvalidArgument)
	})
}

// TestFollowingAGroupGivesNoMore checks nobody makes a team follow a group who may not give what the team has.
func TestFollowingAGroupGivesNoMore(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		must(h.client.Grant(ctx, as(h, boss, &accessv1.GrantRequest{Tenant: "acme", Namespace: "calls", Role: "editor",
			Subject: &accessv1.Subject{Kind: "team", Id: "sales"}})))
		role := must(h.client.CreateRole(ctx, as(h, boss, &accessv1.CreateRoleRequest{Tenant: "acme", Name: "HR",
			Actions: []string{"workspace.read", "members.manage"}})))
		h.join("hr@example.org", role.Msg.GetId())
		_, err := h.client.UpdateTeam(ctx, as(h, "hr@example.org", &accessv1.UpdateTeamRequest{Tenant: "acme",
			Id: "sales", Name: "Sales", Group: "stub:hr"}))
		code(t, err, connect.CodePermissionDenied)
	})
}

// TestPauseAndDelete checks a pause stops work but not the owner, and that a deleted workspace is gone with its key
// free.
func TestPauseAndDelete(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		h.join("adm@example.org", "admin")
		_, err := h.client.PauseWorkspace(ctx, as(h, "adm@example.org",
			&accessv1.PauseWorkspaceRequest{Tenant: "acme"}))
		code(t, err, connect.CodePermissionDenied)
		w := must(h.client.PauseWorkspace(ctx, as(h, boss, &accessv1.PauseWorkspaceRequest{Tenant: "acme"}))).Msg
		if w.GetState() != store.Paused || h.may(boss, "calls", "ontology.read") || !slices.Contains(w.GetMyActions(),
			"workspace.delete") {
			t.Errorf("paused: %v", w)
		}
		_, err = h.client.CreateTeam(ctx, as(h, boss, &accessv1.CreateTeamRequest{Tenant: "acme", Name: "Late"}))
		code(t, err, connect.CodePermissionDenied)
		must(h.client.ResumeWorkspace(ctx, as(h, boss, &accessv1.ResumeWorkspaceRequest{Tenant: "acme"})))
		if !h.may(boss, "calls", "ontology.read") {
			t.Error("still paused")
		}
		_, err = h.client.DeleteWorkspace(ctx, as(h, boss, &accessv1.DeleteWorkspaceRequest{Tenant: "acme"}))
		code(t, err, connect.CodeInvalidArgument)
		must(h.client.DeleteWorkspace(ctx, as(h, boss, &accessv1.DeleteWorkspaceRequest{Tenant: "acme",
			Confirm: "acme"})))
		if me := must(h.client.Me(ctx, as(h, boss, &accessv1.MeRequest{}))).Msg; len(me.GetWorkspaces()) != 0 {
			t.Errorf("left: %v", me.GetWorkspaces())
		}
		must(h.client.CreateWorkspace(ctx, as(h, "new@example.org", &accessv1.CreateWorkspaceRequest{Name: "Acme"})))
		if ms := must(h.client.ListMembers(ctx, as(h, "new@example.org", &accessv1.ListMembersRequest{
			Tenant: "acme"}))).Msg; len(ms.GetMembers()) != 1 {
			t.Errorf("the next workspace of that key has %v", ms.GetMembers())
		}
	})
}

// TestANewWorkspaceIsAnnounced checks that the first owner of the default workspace is announced once, by the name they
// go by, and so is whoever makes a workspace.
func TestANewWorkspaceIsAnnounced(t *testing.T) { onEach(t, testANewWorkspaceIsAnnounced) }

// testANewWorkspaceIsAnnounced is TestANewWorkspaceIsAnnounced on one store.
func testANewWorkspaceIsAnnounced(t *testing.T, h *harness) {
	ctx, told := context.Background(), []string{}
	h.svc.Cfg.BootstrapOwners = []string{"ann@example.org"}
	h.svc.Opened = func(_ context.Context, tenant, by string) { told = append(told, tenant+" "+by) }
	for _, who := range []string{"bob@example.org", "ann@example.org", "ann@example.org"} {
		must(h.client.Me(ctx, as(h, who, &accessv1.MeRequest{})))
	}
	must(h.client.CreateWorkspace(ctx, as(h, "bob@example.org", &accessv1.CreateWorkspaceRequest{Name: "Acme"})))
	if len(told) != 2 || !strings.HasPrefix(told[0], "default ann") || !strings.HasPrefix(told[1], "acme bob") {
		t.Errorf("announced %q", told)
	}
}

// What the tests plug in: an identity provider whose tokens say who somebody is, and a list of namespaces in memory.

// stub is an identity provider that believes whatever a token says.
type stub struct {
	Unverified bool
	Groups     map[string][]string
}

// Name names the provider.
func (s *stub) Name() string { return "stub" }

// Sign makes the token of somebody.
func (s *stub) Sign(email, name, _ string, _ time.Duration) (string, error) {
	b, err := json.Marshal(identity.Login{Subject: "sub-" + strings.ToLower(email), Email: email, Name: name,
		EmailVerified: !s.Unverified, Groups: s.Groups[email]})
	return "stub." + base64.RawURLEncoding.EncodeToString(b), err
}

// Identify reads a token.
func (s *stub) Identify(_ context.Context, h http.Header) (identity.Login, error) {
	raw, ok := strings.CutPrefix(bearer(h), "stub.")
	if !ok {
		return identity.Login{}, identity.ErrNotMine
	}
	var l identity.Login
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(b, &l) != nil {
		return l, identity.ErrRefused
	}
	return l, nil
}

// listed is a list of namespaces by tenant.
type listed map[string][]store.Namespace

// List lists a tenant's namespaces.
func (l listed) List(_ context.Context, tenant string) ([]store.Namespace, error) {
	return append([]store.Namespace{{Name: "default"}}, l[tenant]...), nil
}

// Create adds a namespace.
func (l listed) Create(_ context.Context, tenant, name, title, _ string) (store.Namespace, error) {
	n := store.Namespace{Name: name, Description: title}
	l[tenant] = append(l[tenant], n)
	return n, nil
}

// Tests of people and agents added by hand, their access tokens, and what a token does not reach.

const boss = "owner@example.org"

// with returns a request with an access token.
func with[T any](token string, msg *T) *connect.Request[T] {
	r := connect.NewRequest(msg)
	r.Header().Set("Authorization", "Bearer "+token)
	return r
}

// add puts somebody in acme and returns their id and token.
func (h *harness) add(kind, name, role string) (string, string) {
	h.t.Helper()
	got := must(h.client.AddMember(context.Background(), as(h, boss, &accessv1.AddMemberRequest{Tenant: "acme",
		Kind: kind, Name: name, Role: role})))
	return got.Msg.GetMember().GetUser().GetId(), got.Msg.GetToken()
}

// can asks whether the holder of a token may act in acme.
func (h *harness) can(token, ns, action string) bool {
	return must(h.client.Check(context.Background(), with(token, &accessv1.CheckRequest{Tenant: "acme", Namespace: ns,
		Action: action}))).Msg.GetAllowed()
}

// TestAnAgentHasItsRole checks an agent acts with its token and role, is told apart from people, and ends when removed.
func TestAnAgentHasItsRole(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		got := must(h.client.AddMember(ctx, as(h, boss, &accessv1.AddMemberRequest{Tenant: "acme", Kind: "agent",
			Name: "Nightly", Role: "viewer", TeamIds: []string{"sales"},
			Grants: []*accessv1.NamespaceGrant{{Namespace: "calls", Role: "editor"}}}))).Msg
		id, token := got.GetMember().GetUser().GetId(), got.GetToken()
		if m := got.GetMember(); m.GetUser().GetKind() != "agent" || m.GetHandle() != "Nightly" || m.GetSignsIn() ||
			len(m.GetTeamIds()) != 1 || !strings.HasPrefix(token, "argus_") {
			t.Fatalf("added %v", got)
		}
		if !h.can(token, "calls", "ontology.edit") || h.can(token, "default", "ontology.edit") {
			t.Error("the agent does not have the rights it was given")
		}
		_, err := h.client.AddMember(ctx, with(token, &accessv1.AddMemberRequest{Tenant: "acme", Name: "x",
			Role: "viewer"}))
		code(t, err, connect.CodePermissionDenied)
		_, err = h.client.CreateToken(ctx, with(token, &accessv1.CreateTokenRequest{Tenant: "acme"}))
		code(t, err, connect.CodePermissionDenied)
		_, err = h.client.SetMemberRole(ctx, as(h, boss, &accessv1.SetMemberRoleRequest{Tenant: "acme", UserId: id,
			Role: "owner"}))
		code(t, err, connect.CodeInvalidArgument)
		if who := must(h.client.WhoAmI(ctx, with(token, &accessv1.WhoAmIRequest{}))).Msg.GetName(); who != "Nightly" {
			t.Errorf("the agent is recorded as %q", who)
		}
		must(h.client.RemoveMember(ctx, as(h, boss, &accessv1.RemoveMemberRequest{Tenant: "acme", UserId: id})))
		_, err = h.client.Me(ctx, with(token, &accessv1.MeRequest{}))
		code(t, err, connect.CodeUnauthenticated)
	})
}

// TestAnAgentManagesPeopleLikeAPerson checks an agent with the right to can do what the screens do, and no more than it
// holds.
func TestAnAgentManagesPeopleLikeAPerson(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		_, token := h.add("agent", "Admin bot", "admin")
		in := must(h.client.CreateInvite(ctx, with(token, &accessv1.CreateInviteRequest{Tenant: "acme",
			Email: "ann@example.org", Role: "editor"})))
		must(h.client.AcceptInvite(ctx, as(h, "ann@example.org", &accessv1.InviteRef{Tenant: "acme",
			Id: in.Msg.GetId()})))
		must(h.client.CreateRole(ctx, with(token, &accessv1.CreateRoleRequest{Tenant: "acme", Name: "Asker",
			Actions: []string{"workspace.read", "ask.query"}})))
		must(h.client.CreateTeam(ctx, with(token, &accessv1.CreateTeamRequest{Tenant: "acme", Name: "Ops"})))
		must(h.client.Grant(ctx, with(token, &accessv1.GrantRequest{Tenant: "acme", Namespace: "calls", Role: "editor",
			Subject: &accessv1.Subject{Kind: "team", Id: "ops"}})))
		log := must(h.client.ListAudit(ctx, with(token, &accessv1.ListAuditRequest{Tenant: "acme", Limit: 3}))).Msg
		for _, e := range log.GetEvents() {
			if e.GetActor().GetName() != "Admin bot" || e.GetActor().GetKind() != "agent" {
				t.Errorf("%s is recorded as %v", e.GetAction(), e.GetActor())
			}
		}
		_, err := h.client.CreateInvite(ctx, with(token, &accessv1.CreateInviteRequest{Tenant: "acme",
			Email: "eve@example.org", Role: "owner"}))
		code(t, err, connect.CodePermissionDenied)
		_, err = h.client.DeleteWorkspace(ctx, with(token, &accessv1.DeleteWorkspaceRequest{Tenant: "acme",
			Confirm: "acme"}))
		code(t, err, connect.CodePermissionDenied)
	})
}

// TestTokensGiveNoMoreThanTheirMakerHas checks nobody gets another's rights by making a token for them.
func TestTokensGiveNoMoreThanTheirMakerHas(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		adm := h.join("adm@example.org", "admin")
		second, _ := h.add("person", "Second owner", "owner")
		agent, _ := h.add("agent", "Reader", "viewer")
		role := must(h.client.CreateRole(ctx, as(h, boss, &accessv1.CreateRoleRequest{Tenant: "acme", Name: "HR",
			Actions: []string{"workspace.read", "members.manage"}})))
		h.join("hr@example.org", role.Msg.GetId())
		for name, c := range map[string]struct {
			by, of string
			want   connect.Code
		}{
			"an admin for an owner":                {"adm@example.org", second, connect.CodePermissionDenied},
			"an owner for somebody who signs in":   {boss, adm, connect.CodePermissionDenied},
			"HR for an agent that reads the graph": {"hr@example.org", agent, connect.CodePermissionDenied},
			"a stranger":                           {"eve@example.org", agent, connect.CodePermissionDenied},
			"for nobody":                           {boss, "p-nobody", connect.CodeNotFound},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := h.client.CreateToken(ctx, as(h, c.by, &accessv1.CreateTokenRequest{Tenant: "acme",
					UserId: c.of}))
				code(t, err, c.want)
			})
		}
		k := must(h.client.CreateToken(ctx, as(h, "adm@example.org", &accessv1.CreateTokenRequest{Tenant: "acme",
			UserId: agent, Name: "Laptop", ExpiresInDays: 7}))).Msg
		if !h.can(k.GetSecret(), "calls", "ontology.read") || k.GetToken().GetExpiresAt() == nil {
			t.Errorf("the token of an agent %v", k)
		}
		ls := must(h.client.ListTokens(ctx, as(h, boss, &accessv1.ListTokensRequest{Tenant: "acme",
			UserId: agent}))).Msg
		if len(ls.GetTokens()) != 2 || strings.Contains(ls.String(), k.GetSecret()) {
			t.Errorf("tokens %v", ls)
		}
		_, err := h.client.RevokeToken(ctx, as(h, "eve@example.org", &accessv1.RevokeTokenRequest{Tenant: "acme",
			Id: k.GetToken().GetId()}))
		code(t, err, connect.CodePermissionDenied)
		must(h.client.RevokeToken(ctx, as(h, boss, &accessv1.RevokeTokenRequest{Tenant: "acme",
			Id: k.GetToken().GetId()})))
		_, err = h.client.Me(ctx, with(k.GetSecret(), &accessv1.MeRequest{}))
		code(t, err, connect.CodeUnauthenticated)
	})
}

// TestATokenStaysInItsWorkspace checks a token for one workspace opens no other of the same person and answers no
// invite, and that one for everywhere is only made by the person.
func TestATokenStaysInItsWorkspace(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		must(h.client.CreateWorkspace(ctx, as(h, boss, &accessv1.CreateWorkspaceRequest{Name: "Globex"})))
		one := must(h.client.CreateToken(ctx, as(h, boss, &accessv1.CreateTokenRequest{Tenant: "acme"}))).Msg
		all := must(h.client.CreateToken(ctx, as(h, boss, &accessv1.CreateTokenRequest{Tenant: "acme",
			Everywhere: true}))).Msg
		if ws := must(h.client.Me(ctx, with(one.GetSecret(),
			&accessv1.MeRequest{}))).Msg; len(ws.GetWorkspaces()) != 1 ||
			ws.GetCanCreateWorkspace() {
			t.Errorf("a token for acme shows %v", ws)
		}
		if ws := must(h.client.Me(ctx, with(all.GetSecret(),
			&accessv1.MeRequest{}))).Msg; len(ws.GetWorkspaces()) != 2 {
			t.Errorf("a token for everywhere shows %v", ws)
		}
		_, err := h.client.ListMembers(ctx, with(one.GetSecret(), &accessv1.ListMembersRequest{Tenant: "globex"}))
		code(t, err, connect.CodePermissionDenied)
		_, err = h.client.Check(ctx, with(one.GetSecret(), &accessv1.CheckRequest{Tenant: "globex",
			Action: "ontology.read"}))
		code(t, err, connect.CodePermissionDenied)
		_, err = h.client.CreateToken(ctx, with(one.GetSecret(), &accessv1.CreateTokenRequest{Tenant: "acme",
			Everywhere: true}))
		code(t, err, connect.CodePermissionDenied)
		_, err = h.client.RevokeToken(ctx, with(one.GetSecret(), &accessv1.RevokeTokenRequest{Tenant: "acme",
			Id: all.GetToken().GetId()}))
		code(t, err, connect.CodeNotFound)
		mine := must(h.client.ListTokens(ctx, with(one.GetSecret(), &accessv1.ListTokensRequest{Tenant: "acme"}))).Msg
		if len(mine.GetTokens()) != 1 {
			t.Errorf("a token for acme lists %v", mine.GetTokens())
		}
		_, err = h.client.WhoAmI(ctx, with("argus_nothing", &accessv1.WhoAmIRequest{}))
		code(t, err, connect.CodeUnauthenticated)
		id := one.GetToken().GetId()
		_, err = h.client.WhoAmI(ctx, with("argus_"+id+"_wrong", &accessv1.WhoAmIRequest{}))
		code(t, err, connect.CodeUnauthenticated)
	})
}

// TestTokensRunOut checks an expired token stops, and that none made with it lasts longer.
func TestTokensRunOut(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		k := must(h.client.CreateToken(ctx, as(h, boss, &accessv1.CreateTokenRequest{Tenant: "acme",
			ExpiresInDays: 1}))).Msg
		next := must(h.client.CreateToken(ctx, with(k.GetSecret(), &accessv1.CreateTokenRequest{Tenant: "acme"}))).Msg
		if next.GetToken().GetExpiresAt().AsTime().After(k.GetToken().GetExpiresAt().AsTime()) ||
			next.GetToken().GetExpiresAt() == nil {
			t.Errorf("made with a token until %v: until %v", k.GetToken().GetExpiresAt(),
				next.GetToken().GetExpiresAt())
		}
		now = func() time.Time { return time.Now().Add(25 * time.Hour) }
		defer func() { now = time.Now }()
		_, err := h.client.Me(ctx, with(k.GetSecret(), &accessv1.MeRequest{}))
		code(t, err, connect.CodeUnauthenticated)
	})
}

// TestATokenDoesNotOutgrowItsMaker checks nobody gets more through a token they made for somebody who is given more
// later, whichever way that happens.
func TestATokenDoesNotOutgrowItsMaker(t *testing.T) {
	grant := func(kind, id string) *accessv1.GrantRequest {
		return &accessv1.GrantRequest{Tenant: "acme", Namespace: "calls", Role: "admin",
			Subject: &accessv1.Subject{Kind: kind, Id: id}}
	}
	join := func(h *harness, id string) {
		must(h.client.SetTeamMembers(context.Background(), as(h, boss, &accessv1.SetTeamMembersRequest{Tenant: "acme",
			Id: "sales", Add: []string{id}})))
	}
	for name, more := range map[string]func(h *harness, id, role string){
		"a role": func(h *harness, id, _ string) {
			must(h.client.SetMemberRole(context.Background(), as(h, boss, &accessv1.SetMemberRoleRequest{
				Tenant: "acme", UserId: id, Role: "owner"})))
		},
		"a role on a namespace": func(h *harness, id, _ string) {
			must(h.client.Grant(context.Background(), as(h, boss, grant("user", id))))
		},
		"a team": func(h *harness, id, _ string) {
			must(h.client.Grant(context.Background(), as(h, boss, grant("team", "sales"))))
			join(h, id)
		},
		"a role of their team": func(h *harness, id, _ string) {
			join(h, id)
			must(h.client.Grant(context.Background(), as(h, boss, grant("team", "sales"))))
		},
		"more in their own role": func(h *harness, _, role string) {
			must(h.client.UpdateRole(context.Background(), as(h, boss, &accessv1.UpdateRoleRequest{Tenant: "acme",
				Id: role, Name: "Guest", Actions: []string{"ontology.read", "settings.manage"}})))
		},
	} {
		t.Run(name, func(t *testing.T) {
			onEach(t, func(t *testing.T, h *harness) { outgrows(t, h, more) })
		})
	}
}

// outgrows has somebody who manages people make a token for a guest, gives the guest more, and checks who still gets
// in.
func outgrows(t *testing.T, h *harness, more func(h *harness, id, role string)) {
	ctx := context.Background()
	h.workspace()
	role := func(name string, actions ...string) string {
		return must(h.client.CreateRole(ctx, as(h, boss, &accessv1.CreateRoleRequest{Tenant: "acme", Name: name,
			Actions: actions}))).Msg.GetId()
	}
	guest := role("Guest", "ontology.read")
	h.join("hr@example.org", role("HR", "ontology.read", "members.manage"))
	bob, first := h.add("person", "Bob", guest)
	made := must(h.client.CreateToken(ctx, as(h, "hr@example.org", &accessv1.CreateTokenRequest{Tenant: "acme",
		UserId: bob}))).Msg.GetSecret()
	next := must(h.client.CreateToken(ctx, with(made, &accessv1.CreateTokenRequest{Tenant: "acme"}))).Msg.GetSecret()
	more(h, bob, guest)
	for _, token := range []string{made, next} {
		_, err := h.client.Me(ctx, with(token, &accessv1.MeRequest{}))
		code(t, err, connect.CodeUnauthenticated)
	}
	if !h.can(first, "calls", "settings.manage") {
		t.Error("the token that an owner made does not have the new right")
	}
}

// TestLessEndsNoToken checks somebody whose role becomes smaller keeps the tokens others made, also when the maker is
// gone, and that the audit log names those.
func TestLessEndsNoToken(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		adm := h.join("adm@example.org", "admin")
		bot, _ := h.add("agent", "Bot", "editor")
		k := must(h.client.CreateToken(ctx, as(h, "adm@example.org", &accessv1.CreateTokenRequest{Tenant: "acme",
			UserId: bot}))).Msg
		must(h.client.RemoveMember(ctx, as(h, boss, &accessv1.RemoveMemberRequest{Tenant: "acme", UserId: adm})))
		must(h.client.SetMemberRole(ctx, as(h, boss, &accessv1.SetMemberRoleRequest{Tenant: "acme", UserId: bot,
			Role: "viewer"})))
		if !h.can(k.GetSecret(), "calls", "ontology.read") {
			t.Error("the agent lost its token")
		}
		log := must(h.client.ListAudit(ctx, as(h, boss, &accessv1.ListAuditRequest{Tenant: "acme",
			ActionPrefix: "member.removed"}))).Msg.GetEvents()
		if len(log) != 1 || !strings.Contains(log[0].String(), k.GetToken().GetId()) {
			t.Errorf("the removal does not name the token: %v", log)
		}
	})
}

// TestATokenOutlivesItsMaker has an owner make an agent, an editor, and leave. A role and a team that add nothing leave
// the token of the agent alone, and the first right that it gains ends it, since its maker can give none any more.
func TestATokenOutlivesItsMaker(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx, owner := context.Background(), "owner@example.org"
		h.workspace()
		ada := h.join("ada@example.org", "owner")
		made := must(h.client.AddMember(ctx, as(h, "ada@example.org", &accessv1.AddMemberRequest{Tenant: "acme",
			Kind: "agent", Name: "Nightly", Role: "editor"}))).Msg
		id := made.GetMember().GetUser().GetId()
		must(h.client.RemoveMember(ctx, as(h, owner, &accessv1.RemoveMemberRequest{Tenant: "acme", UserId: ada})))
		give := func(kind, id, role string) {
			must(h.client.Grant(ctx, as(h, owner, &accessv1.GrantRequest{Tenant: "acme", Namespace: "calls",
				Role: role, Subject: &accessv1.Subject{Kind: kind, Id: id}})))
		}
		works := func() bool {
			_, err := h.client.Me(ctx, with(made.GetToken(), &accessv1.MeRequest{}))
			return err == nil
		}
		give("user", id, "viewer")
		give("team", "sales", "viewer")
		must(h.client.SetTeamMembers(ctx, as(h, owner, &accessv1.SetTeamMembersRequest{Tenant: "acme", Id: "sales",
			Add: []string{id}})))
		give("team", "sales", "editor")
		if !works() {
			t.Fatal("roles that add nothing ended the token")
		}
		give("team", "sales", "admin")
		if works() {
			t.Error("the agent gained rights, and the token of somebody who left still works")
		}
	})
}

// TestNamesStay checks what somebody did is never recorded under the name of another.
func TestNamesStay(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := context.Background()
		h.workspace()
		id, token := h.add("person", "Maria", "editor")
		must(h.client.RemoveMember(ctx, as(h, boss, &accessv1.RemoveMemberRequest{Tenant: "acme", UserId: id})))
		_, err := h.client.AddMember(ctx, as(h, boss, &accessv1.AddMemberRequest{Tenant: "acme", Name: "MARIA",
			Role: "viewer"}))
		code(t, err, connect.CodeAlreadyExists)
		_, err = h.client.Me(ctx, with(token, &accessv1.MeRequest{}))
		code(t, err, connect.CodeUnauthenticated)
		who := must(h.client.WhoAmI(ctx, as(h, boss, &accessv1.WhoAmIRequest{Tenant: "acme"}))).Msg.GetName()
		if who != boss {
			t.Errorf("the owner is recorded as %q", who)
		}
	})
}

// TestTheOperator checks whoever runs the program owns the default workspace, and gets a token to sign in with.
func TestTheOperator(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		h, ctx := newHarness(t, db), context.Background()
		h.svc.Operator = func(hd http.Header) bool { return hd.Get("Authorization") == "" }
		me := must(h.client.Me(ctx, connect.NewRequest(&accessv1.MeRequest{}))).Msg
		if !me.GetOpen() || len(me.GetWorkspaces()) != 1 || me.GetWorkspaces()[0].GetMyRole() != "owner" ||
			!me.GetCanCreateWorkspace() {
			t.Fatalf("the operator is %v", me)
		}
		must(h.client.AddMember(ctx, connect.NewRequest(&accessv1.AddMemberRequest{Tenant: "default", Name: "Ann",
			Role: "owner"})))
		if _, err := h.svc.FirstOwner(ctx, "ann"); err == nil {
			t.Error("the operator took the name of somebody else")
		}
		token := must(h.svc.FirstOwner(ctx, "Maria"))
		again := must(h.svc.FirstOwner(ctx, ""))
		h.svc.Operator = nil
		for _, k := range []string{token, again} {
			me = must(h.client.Me(ctx, with(k, &accessv1.MeRequest{}))).Msg
			if me.GetOpen() || me.GetUser().GetName() != "Maria" || !me.GetCanCreateWorkspace() {
				t.Errorf("the first owner is %v", me)
			}
		}
		_, err := h.client.Me(ctx, connect.NewRequest(&accessv1.MeRequest{}))
		code(t, err, connect.CodeUnauthenticated)
	})
}

// Tests of what the built-in roles hold.

// TestEachRoleHoldsTheOneBelow checks that a higher built-in role can do all that a lower one can.
func TestEachRoleHoldsTheOneBelow(t *testing.T) {
	all := Builtins()
	for i, r := range all[1:] {
		above := all[i]
		if above.Rank != r.Rank+1 {
			t.Errorf("%s has rank %d and %s has %d", above.ID, above.Rank, r.ID, r.Rank)
		}
		for _, a := range r.Actions {
			if !slices.Contains(above.Actions, a) {
				t.Errorf("%s lacks %s, which %s has", above.ID, a, r.ID)
			}
		}
	}
}

// TestContributorChangesNothing checks that the role an agent starts with suggests and cannot decide or edit.
func TestContributorChangesNothing(t *testing.T) {
	r, ok := Builtin(RoleContributor)
	if !ok || !slices.Contains(ScopedActions(r.Actions, true), access.FactsSuggest) {
		t.Fatalf("a contributor suggests facts on a namespace: %v", r)
	}
	for _, a := range []string{access.ReviewDecide, access.OntologyEdit, access.SourcesUpload, access.MembersManage} {
		if slices.Contains(r.Actions, a) {
			t.Errorf("a contributor has %s", a)
		}
	}
}

// Tests of the guard: a request without it gets nowhere, the scope and the caller it lets in with, one question per
// right, and a request that stays open and loses its rights.

// asked is an engine that counts what it is asked.
type asked struct {
	access.Grants
	n int
}

// Decide counts and answers as core does.
func (a *asked) Decide(ctx context.Context, q access.Question) (access.Decision, error) {
	a.n++
	return a.Grants.Decide(ctx, q)
}

// spaces is a workspace with any namespace.
type spaces struct{}

// List is the default namespace.
func (spaces) List(context.Context, string) ([]store.Namespace, error) {
	return []store.Namespace{{Name: "default"}, {Name: "lab"}}, nil
}

// Create makes nothing.
func (spaces) Create(context.Context, string, string, string, string) (store.Namespace, error) {
	return store.Namespace{}, nil
}

// lab is a guard, what its engine was asked, and the token and the id of an agent who reads one namespace.
func lab(t *testing.T, db store.Store) (*Guard, *asked, string, string) {
	t.Helper()
	e := &asked{}
	s := &Service{DB: db, Engine: e, Namespaces: spaces{},
		Operator: func(h http.Header) bool { return h.Get("Authorization") == "" }}
	out, err := s.AddMember(t.Context(), connect.NewRequest(&accessv1.AddMemberRequest{Tenant: "default",
		Name: "Scout", Kind: "agent", Role: "member", Grants: []*accessv1.NamespaceGrant{{Namespace: "lab",
			Role: "viewer"}}}))
	if err != nil {
		t.Fatal(err)
	}
	return &Guard{Access: s, Again: 20 * time.Millisecond}, e, out.Msg.GetToken(), out.Msg.GetMember().GetUser().GetId()
}

// through runs fn inside a request that comes with a token.
func through(g *Guard, token string, fn func(ctx context.Context)) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	g.Wrap(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { fn(r.Context()) })).
		ServeHTTP(httptest.NewRecorder(), r)
}

// TestEnter lets a caller into the namespace they have a role on, tells the rest of the program who and where, and asks
// about a right once.
func TestEnter(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		g, e, token, _ := lab(t, db)
		g.Again = time.Hour
		through(g, token, func(ctx context.Context) {
			in, who, err := g.Enter(ctx, "lab", access.OntologyRead)
			p, _ := access.PrincipalOf(in)
			if err != nil || who.Name != "Scout" || p.Subject != "Scout" || p.Unverified ||
				scope.Of(in) != (scope.Scope{Tenant: "default", Namespace: "lab"}) {
				t.Fatalf("%+v %+v %v %v", who, p, scope.Of(in), err)
			}
			n := e.n
			ok, _, err := access.May(in, access.OntologyRead, access.Resource{Tenant: "default", Namespace: "lab"})
			if err != nil || !ok || e.n != n {
				t.Errorf("one right was asked about %d more times: %v %v", e.n-n, ok, err)
			}
			for _, r := range []access.Resource{{Tenant: "default", Namespace: "other"}, {Tenant: "acme",
				Namespace: "lab"}} {
				if ok, why, err := access.May(in, access.OntologyRead, r); err != nil || ok || why == "" {
					t.Errorf("%v: %v %q %v", r, ok, why, err)
				}
			}
		})
	})
}

// TestWhoeverRunsIt names somebody who did not say who they are.
func TestWhoeverRunsIt(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		g, _, _, _ := lab(t, db)
		through(g, "", func(ctx context.Context) {
			if p, err := g.Authenticate(ctx, nil); err != nil || p.Subject != "local" || !p.Unverified {
				t.Errorf("whoever runs the program is %+v, %v", p, err)
			}
		})
	})
}

// TestRefused gives each reason to keep somebody out its own code.
func TestRefused(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		g, _, token, _ := lab(t, db)
		refused := func(ctx context.Context, namespace, action string, want connect.Code) {
			t.Helper()
			if _, _, err := g.Enter(ctx, namespace, action); connect.CodeOf(err) != want {
				t.Errorf("%s on %q: %v, not %v", action, namespace, err, want)
			}
		}
		refused(t.Context(), "lab", access.OntologyRead, connect.CodeUnauthenticated)
		through(g, "argus_0_0", func(ctx context.Context) {
			refused(ctx, "lab", access.Anyone, connect.CodeUnauthenticated)
		})
		through(g, token, func(ctx context.Context) {
			refused(ctx, "No Name", access.OntologyRead, connect.CodeInvalidArgument)
			refused(ctx, "lab", access.ReviewDecide, connect.CodePermissionDenied)
		})
	})
}

// TestAnOpenRequestEnds removes somebody while a request of theirs goes on, which ends it. Without that it goes on.
func TestAnOpenRequestEnds(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		g, _, token, id := lab(t, db)
		through(g, token, func(ctx context.Context) {
			if _, _, err := g.Enter(ctx, "lab", access.OntologyRead); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ctx.Done():
				t.Fatalf("it ended by itself: %v", context.Cause(ctx))
			case <-time.After(5 * g.Again):
			}
			if _, err := g.Access.RemoveMember(t.Context(), connect.NewRequest(&accessv1.RemoveMemberRequest{
				Tenant: "default", UserId: id})); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
				t.Error("it goes on")
			}
		})
	})
}

// Tests of the relay on every store: only the newest change of a grant arrives, a failed one waits.

// copied records what arrives.
type copied struct {
	puts, deletes []string
	broken        bool
	failed        int
}

// Put records the first action of a grant.
func (f *copied) Put(_ context.Context, tenant string, g access.Grant, _ string) (string, error) {
	if f.broken {
		f.failed++
		return "", errors.New("throttled")
	}
	f.puts = append(f.puts, g.Actions[0])
	return "copy-" + tenant + "-" + g.ID, nil
}

// Delete records the id.
func (f *copied) Delete(_ context.Context, id string) error {
	f.deletes = append(f.deletes, id)
	return nil
}

// left checks how many changes wait.
func left(t *testing.T, r Relay, want int) {
	t.Helper()
	if n, age, err := r.DB.Waiting(t.Context()); err != nil || n != want || age < 0 {
		t.Fatalf("%d wait for %f s, want %d, err %v", n, age, want, err)
	}
	if err := r.Gauges(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// relayPut gives ann a role with one action on a namespace.
func relayPut(t *testing.T, db store.Store, ns, action string) {
	t.Helper()
	storetest.In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
		_, err := tx.PutGrant(ctx, "acme", store.Grant{Grant: access.Grant{ID: "g-" + ns, SubjectKind: "user",
			SubjectID: "ann", Role: "editor", Namespace: ns, Actions: []string{action}}})
		return err
	})
}

// TestRelay sends the newest change of each grant, and waits after a failure.
func TestRelay(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		db.Follow()
		storetest.Workspace(t, db, "acme")
		relayPut(t, db, "one", "old")
		relayPut(t, db, "one", "new")
		relayPut(t, db, "two", "other")
		f := &copied{}
		r := Relay{DB: db, To: f}
		left(t, r, 3)
		if n, err := r.Once(t.Context()); err != nil || n != 2 || slices.Contains(f.puts, "old") {
			t.Fatalf("%d arrived, %v, err %v", n, f.puts, err)
		}
		left(t, r, 0)
		storetest.In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
			return tx.DeleteNamespaceGrant(ctx, "acme", "g-one")
		})
		if _, err := r.Once(t.Context()); err != nil || !slices.Equal(f.deletes, []string{"copy-acme-g-one"}) {
			t.Fatalf("deleted %v, err %v", f.deletes, err)
		}
		relayPut(t, db, "three", "more")
		f.broken = true
		for range 2 {
			if n, err := r.Once(t.Context()); err != nil || n != 0 || f.failed != 1 {
				t.Fatalf("%d arrived, %d failed, err %v", n, f.failed, err)
			}
		}
		left(t, r, 1)
	})
}

// held keeps the copies there are, and lets something else happen while the first one is made.
type held struct {
	mu        sync.Mutex
	copies    map[string]bool
	meanwhile func()
}

// Put makes a copy under the id of the grant, which takes a while the first time.
func (f *held) Put(_ context.Context, _ string, g access.Grant, _ string) (string, error) {
	f.mu.Lock()
	first := f.meanwhile
	f.meanwhile = nil
	f.mu.Unlock()
	if first != nil {
		first()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.copies[g.ID] = true
	return g.ID, nil
}

// Delete deletes a copy.
func (f *held) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.copies, id)
	return nil
}

// TestTwoProcessesLeaveNoCopy takes a role back while one process still sends it, and has a second one send that.
func TestTwoProcessesLeaveNoCopy(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		db.Follow()
		storetest.Workspace(t, db, "acme")
		relayPut(t, db, "one", "read")
		second := make(chan struct{})
		f := &held{copies: map[string]bool{}}
		r := Relay{DB: db, To: f}
		f.meanwhile = func() {
			go func() {
				defer close(second)
				storetest.In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
					return tx.DeleteNamespaceGrant(ctx, "acme", "g-one")
				})
				if _, err := r.Once(t.Context()); err != nil {
					t.Error(err)
				}
			}()
			select {
			case <-second:
			case <-time.After(300 * time.Millisecond):
			}
		}
		if _, err := r.Once(t.Context()); err != nil {
			t.Fatal(err)
		}
		<-second
		if _, err := r.Once(t.Context()); err != nil {
			t.Fatal(err)
		}
		left(t, r, 0)
		if len(f.copies) != 0 {
			t.Errorf("a role that was taken back is still copied: %v", f.copies)
		}
	})
}
