// Tests of logins: which person one belongs to, teams that follow a group, and the life of a workspace.

package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
)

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
