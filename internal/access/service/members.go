// Members of a workspace: listing, changing a workspace role, removing someone or leaving.

package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/policy"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// details encodes audit details.
func details(v map[string]any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// owners counts a workspace's owners.
func owners(ctx context.Context, tx store.Tx, tenant string) (int, error) {
	return tx.CountMembers(ctx, tenant, policy.RoleOwner)
}

// nameOf is a person's name or address for audit summaries.
func nameOf(ctx context.Context, tx store.Tx, user string) string {
	users, err := tx.Users(ctx, []string{user})
	u, ok := users[user]
	switch {
	case err != nil || !ok:
		return user
	case u.Name != "":
		return u.Name
	}
	return u.Email
}

// ListMembers lists the people and agents of a workspace, without those a sample made up.
func (s *Service) ListMembers(ctx context.Context, req *connect.Request[accessv1.ListMembersRequest]) (
	*connect.Response[accessv1.ListMembersResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out := &accessv1.ListMembersResponse{}
	err = s.inTenant(ctx, c, req.Msg.GetTenant(), access.WorkspaceRead, func(tx store.Tx) error {
		ms, err := members(ctx, tx, req.Msg.GetTenant(), "")
		out.Members = slices.DeleteFunc(ms, func(m *accessv1.Member) bool { return isInvented(m.GetUser().GetId()) })
		return err
	})
	return connect.NewResponse(out), err
}

// guardOwner refuses to change or remove an owner unless the caller is one, and refuses to lose the last owner. The
// caller has locked the workspace, or two owners who demote each other at once would each count the other.
func guardOwner(ctx context.Context, tx store.Tx, c caller, tenant, current, next string) error {
	if current != policy.RoleOwner || next == policy.RoleOwner {
		return nil
	}
	mine, err := isOwner(ctx, tx, c, tenant)
	if err != nil {
		return err
	}
	if !mine {
		return denied("only an owner can change another owner")
	}
	n, err := owners(ctx, tx, tenant)
	if err != nil {
		return err
	}
	if n <= 1 {
		return precondition("a workspace needs an owner: make someone else an owner first")
	}
	return nil
}

// SetMemberRole changes a member's workspace role.
func (s *Service) SetMemberRole(ctx context.Context, req *connect.Request[accessv1.SetMemberRoleRequest]) (
	*connect.Response[accessv1.Member], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, user, role := req.Msg.GetTenant(), req.Msg.GetUserId(), req.Msg.GetRole()
	var out *accessv1.Member
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		if err := tx.LockWorkspace(ctx, tenant); err != nil {
			return err
		}
		current, _, err := tx.MembershipOf(ctx, tenant, user)
		if err != nil {
			return err
		}
		if err := guardOwner(ctx, tx, c, tenant, current, role); err != nil {
			return err
		}
		if err := agentsOwnNothing(ctx, tx, user, role); err != nil {
			return err
		}
		actions, err := s.mayGive(ctx, tx, c, tenant, "", role)
		if err != nil {
			return err
		}
		if err := setWorkspaceRole(ctx, tx, tenant, user, role, c.ID, actions); err != nil {
			return err
		}
		old, _, err := roleActions(ctx, tx, tenant, current)
		if err != nil {
			return err
		}
		if adds(old, actions) {
			err = s.outgrown(ctx, tx, c, tenant, []access.Grant{{SubjectKind: access.SubjectUser, SubjectID: user,
				Role: role}})
			if err != nil {
				return err
			}
		}
		_, rn, _ := roleActions(ctx, tx, tenant, role)
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "member.role_changed",
			TargetKind: "user", TargetID: user, Summary: "made " + nameOf(ctx, tx, user) + " " + rn,
			Details: details(map[string]any{"from": current, "to": role})})
		if err != nil {
			return err
		}
		out, err = findMember(ctx, tx, tenant, user)
		return err
	})
	return connect.NewResponse(out), err
}

// adds tells whether some actions hold one that others do not.
func adds(old, actions []string) bool {
	return slices.ContainsFunc(actions, func(a string) bool { return !slices.Contains(old, a) })
}

// members reads the members of a workspace, or the one of an id.
func members(ctx context.Context, tx store.Tx, tenant, user string) ([]*accessv1.Member, error) {
	ms, err := tx.Members(ctx, tenant)
	if err != nil {
		return nil, err
	}
	if user != "" {
		ms = slices.DeleteFunc(ms, func(m store.Member) bool { return m.User.ID != user })
	}
	ids := make([]string, len(ms))
	for i, m := range ms {
		ids[i] = m.User.ID
	}
	logins, err := tx.Logins(ctx, ids)
	if err != nil {
		return nil, err
	}
	passwords, err := tx.Passwords(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*accessv1.Member, len(ms))
	for i, m := range ms {
		out[i] = memberOut(m)
		out[i].SignsIn = slices.ContainsFunc(logins, func(l store.Login) bool { return l.User == m.User.ID })
		if j := slices.IndexFunc(passwords, func(p store.Password) bool { return p.User == m.User.ID }); j >= 0 {
			out[i].Username = passwords[j].Username
		}
	}
	return out, nil
}

// findMember reads one member.
func findMember(ctx context.Context, tx store.Tx, tenant, user string) (*accessv1.Member, error) {
	ms, err := members(ctx, tx, tenant, user)
	if err != nil || len(ms) == 0 {
		return nil, orNotFound(err)
	}
	return ms[0], nil
}

// agentsOwnNothing refuses to make an agent an owner: a workspace is owned by people.
func agentsOwnNothing(ctx context.Context, tx store.Tx, user, role string) error {
	if role != policy.RoleOwner {
		return nil
	}
	users, err := tx.Users(ctx, []string{user})
	if err == nil && users[user].Kind == store.Agent {
		return invalid("an agent cannot own a workspace")
	}
	return err
}

// RemoveMember removes somebody (or lets them leave) with their grants, team memberships and tokens. The tokens they
// made for others go on, since agents work with those, and the audit log names them.
func (s *Service) RemoveMember(ctx context.Context, req *connect.Request[accessv1.RemoveMemberRequest]) (
	*connect.Response[accessv1.RemoveMemberResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, user := req.Msg.GetTenant(), req.Msg.GetUserId()
	action, verb := access.MembersManage, "member.removed"
	if user == c.ID {
		action, verb = access.WorkspaceRead, "member.left"
	}
	err = s.inTenant(ctx, c, tenant, action, func(tx store.Tx) error {
		if err := tx.LockWorkspace(ctx, tenant); err != nil {
			return err
		}
		current, _, err := tx.MembershipOf(ctx, tenant, user)
		if err != nil {
			return err
		}
		if err := guardOwner(ctx, tx, c, tenant, current, ""); err != nil {
			return err
		}
		who := nameOf(ctx, tx, user)
		made, err := tx.TokensMadeFor(ctx, tenant, user)
		if err != nil {
			return err
		}
		if err := tx.DeleteGrantsOf(ctx, tenant, access.SubjectUser, user); err != nil {
			return err
		}
		if err := errors.Join(tx.DeleteTokensOf(ctx, tenant, user), tx.RemoveMember(ctx, tenant, user)); err != nil {
			return err
		}
		summary := "removed " + who
		if verb == "member.left" {
			summary = "left the workspace"
		}
		if len(made) > 0 {
			summary += ", who made access tokens for others that still work"
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: verb, TargetKind: "user", TargetID: user,
			Summary: summary, Details: details(map[string]any{"role": current, "tokens_for_others": tokenIDs(made)})})
		if err != nil {
			return err
		}
		return freeName(ctx, tx, user)
	})
	return connect.NewResponse(&accessv1.RemoveMemberResponse{}), err
}

// tokenIDs are the ids of tokens and whose they are, for the audit log.
func tokenIDs(ks []store.Token) []map[string]string {
	out := make([]map[string]string, len(ks))
	for i, k := range ks {
		out[i] = map[string]string{"token": k.ID, "user": k.User}
	}
	return out
}
