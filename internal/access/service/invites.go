// Invites: an admin invites an address. Nothing is sent. After signing in with that address the person sees the invite
// under Invites and accepts or rejects it. Admins see what they sent and can revoke what is still pending. A pending
// invite past its expiry reads as expired and can no longer be accepted.

package service

import (
	"context"
	"net/mail"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-core/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-core/internal/access/store"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// stateNames maps the enum to stored states.
var stateNames = map[accessv1.InviteState]string{
	accessv1.InviteState_INVITE_STATE_PENDING: "pending", accessv1.InviteState_INVITE_STATE_ACCEPTED: "accepted",
	accessv1.InviteState_INVITE_STATE_REJECTED: "rejected", accessv1.InviteState_INVITE_STATE_REVOKED: "revoked",
	accessv1.InviteState_INVITE_STATE_EXPIRED: "expired",
}

// address normalises and checks an invitee address.
func address(raw string) (string, error) {
	a, err := mail.ParseAddress(strings.TrimSpace(raw))
	if err != nil || a.Name != "" || !strings.Contains(a.Address, ".") {
		return "", invalid("%q is not an e-mail address", raw)
	}
	return strings.ToLower(a.Address), nil
}

// CreateInvite invites an address with a workspace role, teams and namespace roles.
func (s *Service) CreateInvite(ctx context.Context, req *connect.Request[accessv1.CreateInviteRequest]) (
	*connect.Response[accessv1.Invite], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	email, err := address(m.GetEmail())
	if err != nil {
		return nil, err
	}
	days := m.GetExpiresInDays()
	if days == 0 {
		days = 14
	}
	if days < 1 || days > 30 || len(m.GetMessage()) > 500 {
		return nil, invalid("an invite lasts 1 to 30 days and its message is at most 500 characters")
	}
	in := store.Invite{Tenant: m.GetTenant(), ID: store.NewID(), Email: email, Role: m.GetRole(),
		Teams: m.GetTeamIds(), Message: strings.TrimSpace(m.GetMessage()), InvitedBy: c.ID,
		CreatedAt: now(), ExpiresAt: now().Add(time.Duration(days) * 24 * time.Hour)}
	for _, g := range m.GetGrants() {
		in.Grants = append(in.Grants, store.NamespaceGrant{Namespace: g.GetNamespace(), Role: g.GetRole()})
	}
	var out *accessv1.Invite
	err = s.inTenant(ctx, c, in.Tenant, access.MembersManage, func(tx store.Tx) error {
		if err := s.checkInvite(ctx, tx, c, &in); err != nil {
			return err
		}
		if err := tx.InsertInvite(ctx, in); err != nil {
			return err
		}
		err := tx.Audit(ctx, in.Tenant, store.AuditEvent{ActorID: c.ID, Action: "invite.created",
			TargetKind: "invite", TargetID: in.ID, Summary: "invited " + email + " as " + in.RoleName,
			Details: details(map[string]any{"email": email, "role": in.Role, "teams": in.Teams,
				"grants": in.Grants, "expires_at": in.ExpiresAt})})
		if err != nil {
			return err
		}
		saved, err := tx.InviteByID(ctx, in.Tenant, in.ID)
		if err == nil {
			out, err = inviteOut(ctx, tx, saved)
		}
		return err
	})
	return connect.NewResponse(out), err
}

// checkInvite refuses members, duplicates and roles the caller cannot give, and fills role and team names.
func (s *Service) checkInvite(ctx context.Context, tx store.Tx, c caller, in *store.Invite) error {
	if id, err := tx.MemberByEmail(ctx, in.Tenant, in.Email); err != nil || id != "" {
		return orErr(err, connect.NewError(connect.CodeAlreadyExists, errString(in.Email+" is already a member")))
	}
	if err := tx.ExpirePending(ctx, in.Tenant, in.Email); err != nil {
		return err
	}
	if _, err := s.mayGive(ctx, tx, c, in.Tenant, "", in.Role); err != nil {
		return err
	}
	_, in.RoleName, _ = roleActions(ctx, tx, in.Tenant, in.Role)
	for _, g := range in.Grants {
		if err := s.namespaceExists(ctx, in.Tenant, g.Namespace); err != nil {
			return err
		}
		if _, err := s.mayGive(ctx, tx, c, in.Tenant, g.Namespace, g.Role); err != nil {
			return err
		}
	}
	teams, err := tx.Teams(ctx, in.Tenant)
	if err != nil {
		return err
	}
	names := map[string]string{}
	for _, t := range teams {
		names[t.ID] = t.Name
		if t.Group != "" && slices.Contains(in.Teams, t.ID) {
			return invalid("%s follows a group of the identity provider, which decides who is in it", t.Name)
		}
	}
	in.TeamNames = make([]string, 0, len(in.Teams))
	for _, id := range in.Teams {
		if names[id] == "" {
			return invalid("there is no team %q", id)
		}
		in.TeamNames = append(in.TeamNames, names[id])
	}
	return s.mayJoin(ctx, tx, c, in.Tenant, in.Teams)
}

// namespaceExists checks a workspace has a namespace.
func (s *Service) namespaceExists(ctx context.Context, tenant, ns string) error {
	nss, err := s.Namespaces.List(ctx, tenant)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(nss, func(n store.Namespace) bool { return n.Name == ns }) {
		return invalid("there is no namespace %q", ns)
	}
	return nil
}

// errString is a plain error.
type errString string

// Error returns the message.
func (e errString) Error() string { return string(e) }

// orErr is err when set, else alt.
func orErr(err, alt error) error {
	if err != nil {
		return err
	}
	return alt
}

// ListSentInvites lists a workspace's invites.
func (s *Service) ListSentInvites(ctx context.Context, req *connect.Request[accessv1.ListSentInvitesRequest]) (
	*connect.Response[accessv1.ListInvitesResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	want := stateNames[req.Msg.GetState()]
	out := &accessv1.ListInvitesResponse{}
	err = s.inTenant(ctx, c, req.Msg.GetTenant(), access.MembersManage, func(tx store.Tx) error {
		ins, err := tx.SentInvites(ctx, req.Msg.GetTenant())
		if err != nil {
			return err
		}
		return appendInvites(ctx, tx, out, ins, func(in store.Invite) bool { return want == "" || in.State == want })
	})
	return connect.NewResponse(out), err
}

// appendInvites converts the invites keep picks.
func appendInvites(ctx context.Context, tx store.Tx, out *accessv1.ListInvitesResponse, ins []store.Invite,
	keep func(store.Invite) bool) error {
	for _, in := range ins {
		if !keep(in) {
			continue
		}
		pi, err := inviteOut(ctx, tx, in)
		if err != nil {
			return err
		}
		out.Invites = append(out.Invites, pi)
	}
	return nil
}

// RevokeInvite withdraws a pending invite.
func (s *Service) RevokeInvite(ctx context.Context, req *connect.Request[accessv1.InviteRef]) (
	*connect.Response[accessv1.Invite], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	var out *accessv1.Invite
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		in, err := tx.InviteByID(ctx, tenant, id)
		if err != nil {
			return err
		}
		if in.State != "pending" {
			return precondition("the invite is already %s", in.State)
		}
		if err := tx.DecideInvite(ctx, tenant, id, "revoked", c.ID); err != nil {
			return err
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "invite.revoked",
			TargetKind: "invite", TargetID: id, Summary: "revoked the invite to " + in.Email})
		if err != nil {
			return err
		}
		out, err = reread(ctx, tx, tenant, id)
		return err
	})
	return connect.NewResponse(out), err
}

// reread reads an invite again after a change.
func reread(ctx context.Context, tx store.Tx, tenant, id string) (*accessv1.Invite, error) {
	in, err := tx.InviteByID(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	return inviteOut(ctx, tx, in)
}

// ListMyInvites lists the invites addressed to the caller's verified address.
func (s *Service) ListMyInvites(ctx context.Context, req *connect.Request[accessv1.ListMyInvitesRequest]) (
	*connect.Response[accessv1.ListInvitesResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out := &accessv1.ListInvitesResponse{}
	if !c.Verified {
		return connect.NewResponse(out), nil
	}
	all := req.Msg.GetIncludeDecided()
	err = s.tx(ctx, c, "", func(tx store.Tx) error {
		ins, err := tx.InboxInvites(ctx, c.Email)
		if err != nil {
			return err
		}
		return appendInvites(ctx, tx, out, ins, func(in store.Invite) bool { return all || in.State == "pending" })
	})
	return connect.NewResponse(out), s.internal(err)
}

// decideMine accepts or rejects an invite addressed to the caller.
func (s *Service) decideMine(ctx context.Context, c caller, ref *accessv1.InviteRef, accept bool) (
	*accessv1.Invite, error) {
	if !c.Verified {
		return nil, denied("your sign-in has no verified address")
	}
	tenant, id := ref.GetTenant(), ref.GetId()
	var out *accessv1.Invite
	err := s.tx(ctx, c, tenant, func(tx store.Tx) error {
		in, err := tx.InviteByID(ctx, tenant, id)
		if err != nil || in.Email != c.Email {
			return orErr(err, store.ErrNotFound)
		}
		if in.State != "pending" {
			return precondition("the invite is %s", in.State)
		}
		if accept {
			err = s.join(ctx, tx, c, in)
		} else {
			err = s.reject(ctx, tx, c, in)
		}
		if err == nil {
			out, err = reread(ctx, tx, tenant, id)
		}
		return err
	})
	return out, s.internal(err)
}

// join makes the invitee a member on the invite's terms.
func (s *Service) join(ctx context.Context, tx store.Tx, c caller, in store.Invite) error {
	if id, err := tx.MemberByEmail(ctx, in.Tenant, in.Email); err != nil || id != "" {
		return orErr(err, precondition("you are already a member"))
	}
	if err := s.stillGood(ctx, tx, in); err != nil {
		return err
	}
	if err := s.enroll(ctx, tx, in, c.User); err != nil {
		return err
	}
	if err := tx.DecideInvite(ctx, in.Tenant, in.ID, "accepted", c.ID); err != nil {
		return err
	}
	return tx.Audit(ctx, in.Tenant, store.AuditEvent{ActorID: c.ID, Action: "invite.accepted",
		TargetKind: "invite", TargetID: in.ID, Summary: "accepted the invite and joined as " + in.RoleName,
		Details: details(map[string]any{"invited_by": in.InvitedBy, "teams": in.Teams, "grants": in.Grants})})
}

// enroll makes somebody a member on the terms of an invite: role, teams that still exist, namespace roles.
func (s *Service) enroll(ctx context.Context, tx store.Tx, in store.Invite, u store.User) error {
	actions, _, err := roleActions(ctx, tx, in.Tenant, in.Role)
	if err != nil {
		return err
	}
	if err := addMember(ctx, tx, in.Tenant, u, in.Role, in.InvitedBy, actions); err != nil {
		return err
	}
	if err := joinTeams(ctx, tx, in, u.ID); err != nil {
		return err
	}
	if err := s.follow(ctx, tx, in.Tenant, u.ID); err != nil {
		return err
	}
	for _, g := range in.Grants {
		if err := s.grantOnJoin(ctx, tx, in, u.ID, g); err != nil {
			return err
		}
	}
	return nil
}

// stillGood fails unless whoever sent an invite may still give all that it gives. Somebody who was removed or given a
// lesser role would otherwise come back through an invite to another address of theirs.
func (s *Service) stillGood(ctx context.Context, tx store.Tx, in store.Invite) error {
	by := caller{User: store.User{ID: in.InvitedBy}, operator: s.Operator != nil && in.InvitedBy == operatorID}
	err := s.require(ctx, tx, by, in.Tenant, "", access.MembersManage)
	if err == nil {
		_, err = s.mayGive(ctx, tx, by, in.Tenant, "", in.Role)
	}
	for _, g := range in.Grants {
		if err != nil {
			break
		}
		if _, _, gone := roleActions(ctx, tx, in.Tenant, g.Role); gone != nil {
			continue
		}
		_, err = s.mayGive(ctx, tx, by, in.Tenant, g.Namespace, g.Role)
	}
	if err == nil {
		err = s.mayJoin(ctx, tx, by, in.Tenant, in.Teams)
	}
	if connect.CodeOf(err) == connect.CodePermissionDenied {
		return precondition("whoever invited you may no longer give this access: ask for a new invite")
	}
	return err
}

// joinTeams puts a new member in the invite's teams, skipping one deleted since or that follows a group by now.
func joinTeams(ctx context.Context, tx store.Tx, in store.Invite, user string) error {
	teams, err := tx.Teams(ctx, in.Tenant)
	if err != nil {
		return err
	}
	for _, t := range teams {
		if !slices.Contains(in.Teams, t.ID) || t.Group != "" {
			continue
		}
		if err := tx.AddToTeam(ctx, in.Tenant, t.ID, []string{user}); err != nil {
			return err
		}
	}
	return nil
}

// grantOnJoin stores one namespace role of an accepted invite, skipping a role or namespace deleted since.
func (s *Service) grantOnJoin(ctx context.Context, tx store.Tx, in store.Invite, user string,
	g store.NamespaceGrant) error {
	actions, _, err := roleActions(ctx, tx, in.Tenant, g.Role)
	if err != nil || s.namespaceExists(ctx, in.Tenant, g.Namespace) != nil {
		return nil
	}
	_, err = put(ctx, tx, in.Tenant, in.InvitedBy, access.Grant{SubjectKind: access.SubjectUser, SubjectID: user,
		Role: g.Role, Namespace: g.Namespace}, actions)
	return err
}

// reject records a declined invite.
func (s *Service) reject(ctx context.Context, tx store.Tx, c caller, in store.Invite) error {
	if err := tx.DecideInvite(ctx, in.Tenant, in.ID, "rejected", c.ID); err != nil {
		return err
	}
	return tx.Audit(ctx, in.Tenant, store.AuditEvent{ActorID: c.ID, Action: "invite.rejected",
		TargetKind: "invite", TargetID: in.ID, Summary: in.Email + " declined the invite"})
}

// AcceptInvite joins the workspace.
func (s *Service) AcceptInvite(ctx context.Context, req *connect.Request[accessv1.InviteRef]) (
	*connect.Response[accessv1.Invite], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out, err := s.decideMine(ctx, c, req.Msg, true)
	return connect.NewResponse(out), err
}

// RejectInvite declines an invite.
func (s *Service) RejectInvite(ctx context.Context, req *connect.Request[accessv1.InviteRef]) (
	*connect.Response[accessv1.Invite], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out, err := s.decideMine(ctx, c, req.Msg, false)
	return connect.NewResponse(out), err
}

// ListAudit pages through a workspace's audit log.
func (s *Service) ListAudit(ctx context.Context, req *connect.Request[accessv1.ListAuditRequest]) (
	*connect.Response[accessv1.ListAuditResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	limit := int(m.GetLimit())
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := &accessv1.ListAuditResponse{}
	err = s.inTenant(ctx, c, m.GetTenant(), access.AuditRead, func(tx store.Tx) error {
		evs, err := tx.AuditPage(ctx, m.GetTenant(), m.GetBeforeId(), limit+1, m.GetActionPrefix(),
			m.GetActorId())
		if err != nil {
			return err
		}
		if len(evs) > limit {
			evs = evs[:limit]
			out.NextBeforeId = evs[limit-1].ID
		}
		out.Events, err = auditOut(ctx, tx, evs)
		return err
	})
	return connect.NewResponse(out), err
}
