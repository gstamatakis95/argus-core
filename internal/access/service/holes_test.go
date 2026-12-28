// Tests for ways around the rules: rights through a team, the last owner, old invites, and unregistered namespaces.

package service

import (
	"context"
	"sync"
	"testing"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
)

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
