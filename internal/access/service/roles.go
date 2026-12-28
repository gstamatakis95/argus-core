// Roles: the built-in ones, custom roles made from the catalogue, and what a change of one does.

package service

import (
	"context"
	"slices"
	"strings"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/policy"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// ListRoles lists the roles of a workspace and the catalogue.
func (s *Service) ListRoles(ctx context.Context, req *connect.Request[accessv1.ListRolesRequest]) (
	*connect.Response[accessv1.ListRolesResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant := req.Msg.GetTenant()
	out := &accessv1.ListRolesResponse{}
	for _, a := range access.Catalogue() {
		out.Actions = append(out.Actions, &accessv1.Action{Id: a.ID, Label: a.Label, Description: a.Description,
			Group: a.Group, WorkspaceOnly: a.WorkspaceOnly})
	}
	err = s.inTenant(ctx, c, tenant, access.WorkspaceRead, func(tx store.Tx) error {
		usage, err := tx.RoleUsage(ctx, tenant)
		if err != nil {
			return err
		}
		for _, r := range policy.Builtins() {
			out.Roles = append(out.Roles, &accessv1.Role{Id: r.ID, Name: r.Name, Description: r.Description,
				Actions: r.Actions, Builtin: true, Rank: int32(r.Rank), Usage: int32(usage[r.ID])})
		}
		custom, err := tx.Roles(ctx, tenant)
		for _, r := range custom {
			out.Roles = append(out.Roles, &accessv1.Role{Id: r.ID, Name: r.Name, Description: r.Description,
				Actions: r.Actions, Usage: int32(usage[r.ID])})
		}
		return err
	})
	return connect.NewResponse(out), err
}

// roleInput checks a custom role's name and actions. Every role opens the workspace, or its holders could not use the
// rest of it.
func roleInput(name string, actions []string) (string, []string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 40 {
		return "", nil, invalid("a role needs a name of 1 to 40 characters")
	}
	if _, ok := policy.Builtin(slug(name)); ok {
		return "", nil, invalid("%q is a built-in role", name)
	}
	if bad := policy.ValidActions(actions); bad != "" {
		return "", nil, invalid("there is no action %q", bad)
	}
	if len(actions) == 0 {
		return "", nil, invalid("a role needs at least one action")
	}
	out := append(slices.Clone(actions), access.WorkspaceRead)
	slices.Sort(out)
	return name, slices.Compact(out), nil
}

// holdsAll fails unless the caller holds every action on the whole workspace.
func (s *Service) holdsAll(ctx context.Context, tx store.Tx, c caller, tenant string, actions []string) error {
	have, err := s.allowed(ctx, tx, c, tenant, "", actions)
	if err != nil {
		return err
	}
	for _, a := range actions {
		if !have[a] {
			act, _ := access.ActionByID(a)
			return denied("you cannot put %q in a role: you do not have it yourself", act.Label)
		}
	}
	return nil
}

// CreateRole makes a custom role.
func (s *Service) CreateRole(ctx context.Context, req *connect.Request[accessv1.CreateRoleRequest]) (
	*connect.Response[accessv1.Role], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name, actions, err := roleInput(req.Msg.GetName(), req.Msg.GetActions())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), "custom-"+store.NewID()[:8]
	out := &accessv1.Role{Id: id, Name: name, Description: strings.TrimSpace(req.Msg.GetDescription()),
		Actions: actions}
	err = s.inTenant(ctx, c, tenant, access.RolesManage, func(tx store.Tx) error {
		if err := s.holdsAll(ctx, tx, c, tenant, actions); err != nil {
			return err
		}
		err := tx.CreateRole(ctx, tenant, store.Role{ID: id, Name: name, Description: out.Description,
			Actions: actions})
		if err != nil {
			return err
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "role.created",
			TargetKind: "role", TargetID: id, Summary: "created the role " + name,
			Details: details(map[string]any{"actions": actions})})
	})
	return connect.NewResponse(out), err
}

// UpdateRole changes a custom role, and with it what every grant of it allows.
func (s *Service) UpdateRole(ctx context.Context, req *connect.Request[accessv1.UpdateRoleRequest]) (
	*connect.Response[accessv1.Role], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name, actions, err := roleInput(req.Msg.GetName(), req.Msg.GetActions())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	out := &accessv1.Role{Id: id, Name: name, Description: strings.TrimSpace(req.Msg.GetDescription()),
		Actions: actions}
	err = s.inTenant(ctx, c, tenant, access.RolesManage, func(tx store.Tx) error {
		if err := s.holdsAll(ctx, tx, c, tenant, actions); err != nil {
			return err
		}
		old, _, _ := roleActions(ctx, tx, tenant, id)
		err := tx.UpdateRole(ctx, tenant, store.Role{ID: id, Name: name, Description: out.Description,
			Actions: actions})
		if err != nil {
			return err
		}
		held, err := regrant(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if adds(old, actions) {
			if err := s.outgrown(ctx, tx, c, tenant, held); err != nil {
				return err
			}
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "role.updated",
			TargetKind: "role", TargetID: id, Summary: "changed the role " + name,
			Details: details(map[string]any{"actions": actions})})
	})
	return connect.NewResponse(out), err
}

// regrant stores every grant of a role again, for whoever follows the grants, and returns them.
func regrant(ctx context.Context, tx store.Tx, tenant, role string) ([]access.Grant, error) {
	grants, err := grantsOf(ctx, tx, tenant)
	if err != nil {
		return nil, err
	}
	var out []access.Grant
	for _, g := range grants {
		if g.Role != role {
			continue
		}
		if _, err := tx.PutGrant(ctx, tenant, g); err != nil {
			return nil, err
		}
		out = append(out, g.Grant)
	}
	return out, nil
}

// DeleteRole deletes a custom role nobody uses.
func (s *Service) DeleteRole(ctx context.Context, req *connect.Request[accessv1.DeleteRoleRequest]) (
	*connect.Response[accessv1.DeleteRoleResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	err = s.inTenant(ctx, c, tenant, access.RolesManage, func(tx store.Tx) error {
		usage, err := tx.RoleUsage(ctx, tenant)
		if err != nil {
			return err
		}
		if usage[id] > 0 {
			return precondition("the role is still used by %d grants or invites", usage[id])
		}
		if err := tx.DeleteRole(ctx, tenant, id); err != nil {
			return err
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "role.deleted",
			TargetKind: "role", TargetID: id, Summary: "deleted a custom role"})
	})
	return connect.NewResponse(&accessv1.DeleteRoleResponse{}), err
}
