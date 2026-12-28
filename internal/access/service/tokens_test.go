// Tests of people and agents added by hand, their access tokens, and what a token does not reach.

package service

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store/storetest"
)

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
