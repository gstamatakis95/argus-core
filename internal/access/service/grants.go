// Namespace grants, the effective-permissions matrix and Check.

package service

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"slices"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/policy"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// ListGrants lists a workspace's grants, optionally for one namespace or subject.
func (s *Service) ListGrants(ctx context.Context, req *connect.Request[accessv1.ListGrantsRequest]) (
	*connect.Response[accessv1.ListGrantsResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	out := &accessv1.ListGrantsResponse{}
	err = s.inTenant(ctx, c, m.GetTenant(), access.WorkspaceRead, func(tx store.Tx) error {
		gs, err := grantsOf(ctx, tx, m.GetTenant())
		for _, g := range gs {
			if m.GetNamespace() != "" && g.Namespace != m.GetNamespace() {
				continue
			}
			if sub := m.GetSubject(); sub != nil && (sub.GetKind() != g.SubjectKind || sub.GetId() != g.SubjectID) {
				continue
			}
			out.Grants = append(out.Grants, grantOut(g))
		}
		return err
	})
	return connect.NewResponse(out), err
}

// Grant gives a member or team a role on one namespace.
func (s *Service) Grant(ctx context.Context, req *connect.Request[accessv1.GrantRequest]) (
	*connect.Response[accessv1.GrantRecord], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	sub := m.GetSubject()
	if m.GetNamespace() == "" {
		return nil, invalid("name a namespace, workspace roles are changed on the member")
	}
	if sub.GetKind() != access.SubjectUser && sub.GetKind() != access.SubjectTeam {
		return nil, invalid("a grant is for a user or a team")
	}
	var out *accessv1.GrantRecord
	err = s.inTenant(ctx, c, m.GetTenant(), access.MembersManage, func(tx store.Tx) error {
		g, err := s.grant(ctx, tx, c, m.GetTenant(), sub.GetKind(), sub.GetId(), m.GetNamespace(), m.GetRole())
		if err != nil {
			return err
		}
		out = grantOut(g)
		return nil
	})
	return connect.NewResponse(out), err
}

// grant checks and stores one namespace grant with its audit event.
func (s *Service) grant(ctx context.Context, tx store.Tx, c caller, tenant, kind, subject, ns, role string) (
	store.Grant, error) {
	if err := s.subjectExists(ctx, tx, tenant, kind, subject, ns); err != nil {
		return store.Grant{}, err
	}
	actions, err := s.mayGive(ctx, tx, c, tenant, ns, role)
	if err != nil {
		return store.Grant{}, err
	}
	want := access.Grant{SubjectKind: kind, SubjectID: subject, Role: role, Namespace: ns}
	users := []string{subject}
	if kind == access.SubjectTeam {
		team, err := findTeam(ctx, tx, tenant, subject)
		if err != nil {
			return store.Grant{}, err
		}
		users = team.GetMemberIds()
	}
	got, err := s.gaining(ctx, tx, tenant, users, want)
	if err != nil {
		return store.Grant{}, err
	}
	g, err := put(ctx, tx, tenant, c.ID, want, actions)
	if err != nil {
		return g, err
	}
	if err := s.outgrown(ctx, tx, c, tenant, got); err != nil {
		return g, err
	}
	_, rn, _ := roleActions(ctx, tx, tenant, role)
	err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "grant.created",
		TargetKind: kind, TargetID: subject,
		Summary: "gave " + subjectName(ctx, tx, tenant, kind, subject) + " " + rn + " on " + ns,
		Details: details(map[string]any{"namespace": ns, "role": role, "grant": g.ID})})
	return g, err
}

// gaining gives a grant, before it is stored, to each of some people who gets a right from it that they do not have
// there yet. Nobody else can outgrow the maker of their token with it.
func (s *Service) gaining(ctx context.Context, tx store.Tx, tenant string, users []string, g access.Grant) (
	[]access.Grant, error) {
	actions, _, err := roleActions(ctx, tx, tenant, g.Role)
	if err != nil {
		return nil, err
	}
	actions = policy.ScopedActions(actions, g.Namespace != "")
	var out []access.Grant
	for _, user := range users {
		have, err := s.allowed(ctx, tx, caller{User: store.User{ID: user}}, tenant, g.Namespace, actions)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(actions, func(a string) bool { return !have[a] }) {
			out = append(out, access.Grant{SubjectKind: access.SubjectUser, SubjectID: user, Role: g.Role,
				Namespace: g.Namespace})
		}
	}
	return out, nil
}

// subjectName is how the audit log calls the person, the agent or the team of a grant.
func subjectName(ctx context.Context, tx store.Tx, tenant, kind, subject string) string {
	if kind == access.SubjectUser {
		return nameOf(ctx, tx, subject)
	}
	ts, _ := tx.Teams(ctx, tenant)
	for _, t := range ts {
		if t.ID == subject {
			return "the team " + t.Name
		}
	}
	return subject
}

// subjectExists checks that a grant's user is a member or its team exists, and that the namespace exists.
func (s *Service) subjectExists(ctx context.Context, tx store.Tx, tenant, kind, subject, ns string) error {
	var ok bool
	var err error
	if kind == access.SubjectTeam {
		var ts []store.Team
		ts, err = tx.Teams(ctx, tenant)
		ok = slices.ContainsFunc(ts, func(t store.Team) bool { return t.ID == subject })
	} else {
		_, _, err = tx.MembershipOf(ctx, tenant, subject)
		ok = err == nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if !ok {
		return invalid("there is no %s %q in this workspace", kind, subject)
	}
	return s.namespaceExists(ctx, tenant, ns)
}

// Revoke removes a namespace grant.
func (s *Service) Revoke(ctx context.Context, req *connect.Request[accessv1.RevokeRequest]) (
	*connect.Response[accessv1.RevokeResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		gs, err := tx.Grants(ctx, tenant)
		if err != nil {
			return err
		}
		if err := tx.DeleteNamespaceGrant(ctx, tenant, id); err != nil {
			return err
		}
		g := gs[slices.IndexFunc(gs, func(g store.Grant) bool { return g.ID == id })]
		_, role, _ := roleActions(ctx, tx, tenant, g.Role)
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "grant.revoked", TargetKind: "grant",
			TargetID: id, Summary: "took " + role + " on " + g.Namespace + " from " +
				subjectName(ctx, tx, tenant, g.SubjectKind, g.SubjectID)})
	})
	return connect.NewResponse(&accessv1.RevokeResponse{}), err
}

// Effective answers every action on the workspace and each namespace for one member.
func (s *Service) Effective(ctx context.Context, req *connect.Request[accessv1.EffectiveRequest]) (
	*connect.Response[accessv1.EffectiveResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, user := req.Msg.GetTenant(), req.Msg.GetUserId()
	action := access.MembersManage
	if user == c.ID || user == "" {
		action, user = access.WorkspaceRead, c.ID
	}
	out := &accessv1.EffectiveResponse{}
	err = s.inTenant(ctx, c, tenant, action, func(tx store.Tx) error {
		users, err := tx.Users(ctx, []string{user})
		if err != nil {
			return err
		}
		r, member, err := s.rightsOf(ctx, tx, user, users[user].Email, tenant)
		if err != nil || !member {
			return orNotFound(err)
		}
		nss, err := s.Namespaces.List(ctx, tenant)
		if err != nil {
			return err
		}
		out.Cells, err = s.matrix(ctx, r, nss)
		return err
	})
	return connect.NewResponse(out), err
}

// matrix decides every action on the workspace and on each namespace.
func (s *Service) matrix(ctx context.Context, r rights, nss []store.Namespace) ([]*accessv1.EffectiveCell, error) {
	var cells []*accessv1.EffectiveCell
	for _, ns := range append([]store.Namespace{{}}, nss...) {
		for _, a := range access.Catalogue() {
			if a.WorkspaceOnly && ns.Name != "" {
				continue
			}
			d, err := s.decide(ctx, r, ns.Name, a.ID)
			if err != nil {
				return nil, err
			}
			cells = append(cells, &accessv1.EffectiveCell{Namespace: ns.Name, Action: a.ID, Allowed: d.Allowed,
				GrantIds: d.Grants})
		}
	}
	return cells, nil
}

// Check decides one request, for the caller about themselves, or for anybody when a program with the service token or
// the operator asks.
func (s *Service) Check(ctx context.Context, req *connect.Request[accessv1.CheckRequest]) (
	*connect.Response[accessv1.CheckResponse], error) {
	m := req.Msg
	if _, ok := access.ActionByID(m.GetAction()); !ok {
		return nil, invalid("there is no action %q", m.GetAction())
	}
	c := caller{operator: true}
	if tok := bearer(req.Header()); s.Cfg.ServiceToken == "" ||
		subtle.ConstantTimeCompare([]byte(tok), []byte(s.Cfg.ServiceToken)) != 1 {
		var err error
		if c, err = s.authenticate(ctx, req.Header()); err != nil {
			return nil, err
		}
	}
	subject := cmp.Or(m.GetUserId(), c.ID)
	if subject != c.ID && !c.operator {
		return nil, denied("only services may check for someone else")
	}
	d, err := s.answer(ctx, c, subject, m)
	return connect.NewResponse(&accessv1.CheckResponse{Allowed: d.Allowed, GrantIds: d.Grants, Engine: d.Engine}),
		s.internal(err)
}

// answer decides a Check about somebody. The operator is no member of most workspaces and may do everything.
func (s *Service) answer(ctx context.Context, c caller, subject string, m *accessv1.CheckRequest) (
	d access.Decision, err error) {
	if c.operator && subject == c.ID && subject != "" {
		return access.Decision{Allowed: true, Engine: "operator"}, nil
	}
	err = s.tx(ctx, c, m.GetTenant(), func(tx store.Tx) error {
		users, err := tx.Users(ctx, []string{subject})
		if err != nil {
			return err
		}
		r, member, err := s.rightsOf(ctx, tx, subject, users[subject].Email, m.GetTenant())
		if err != nil || !member {
			return err
		}
		d, err = s.decide(ctx, r, m.GetNamespace(), m.GetAction())
		return err
	})
	return d, err
}
