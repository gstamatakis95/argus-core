// Teams of a workspace.

package service

import (
	"context"
	"errors"
	"strings"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// ListTeams lists a workspace's teams.
func (s *Service) ListTeams(ctx context.Context, req *connect.Request[accessv1.ListTeamsRequest]) (
	*connect.Response[accessv1.ListTeamsResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out := &accessv1.ListTeamsResponse{}
	err = s.inTenant(ctx, c, req.Msg.GetTenant(), access.WorkspaceRead, func(tx store.Tx) error {
		ts, err := tx.Teams(ctx, req.Msg.GetTenant())
		for _, t := range ts {
			out.Teams = append(out.Teams, teamOut(t))
		}
		return err
	})
	return connect.NewResponse(out), err
}

// findTeam reads one team.
func findTeam(ctx context.Context, tx store.Tx, tenant, id string) (*accessv1.Team, error) {
	ts, err := tx.Teams(ctx, tenant)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if t.ID == id {
			return teamOut(t), nil
		}
	}
	return nil, store.ErrNotFound
}

// teamName checks a team name.
func teamName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 60 {
		return "", invalid("a team needs a name of 1 to 60 characters")
	}
	return name, nil
}

// CreateTeam makes a team, optionally with members.
func (s *Service) CreateTeam(ctx context.Context, req *connect.Request[accessv1.CreateTeamRequest]) (
	*connect.Response[accessv1.Team], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name, err := teamName(req.Msg.GetName())
	if err == nil {
		err = groupName(req.Msg.GetGroup())
	}
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), slug(name)
	if id == "" {
		id = store.NewID()
	}
	if req.Msg.GetGroup() != "" && len(req.Msg.GetMemberIds()) > 0 {
		return nil, invalid("a team has the members of a group or those it is given, not both")
	}
	var out *accessv1.Team
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		team := store.Team{ID: id, Name: name, Description: strings.TrimSpace(req.Msg.GetDescription()),
			Group: req.Msg.GetGroup()}
		if err := tx.CreateTeam(ctx, tenant, team); err != nil {
			return err
		}
		if err := tx.AddToTeam(ctx, tenant, id, req.Msg.GetMemberIds()); err != nil {
			return err
		}
		if err := fill(ctx, tx, tenant, team); err != nil {
			return err
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "team.created",
			TargetKind: "team", TargetID: id, Summary: "created the team " + name,
			Details: details(map[string]any{"members": req.Msg.GetMemberIds()})})
		if err != nil {
			return err
		}
		out, err = findTeam(ctx, tx, tenant, id)
		return err
	})
	return connect.NewResponse(out), err
}

// UpdateTeam changes a team's name, its description and the group it follows.
func (s *Service) UpdateTeam(ctx context.Context, req *connect.Request[accessv1.UpdateTeamRequest]) (
	*connect.Response[accessv1.Team], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name, err := teamName(req.Msg.GetName())
	if err == nil {
		err = groupName(req.Msg.GetGroup())
	}
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	var out *accessv1.Team
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		old, err := findTeam(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		team := store.Team{ID: id, Name: name, Description: strings.TrimSpace(req.Msg.GetDescription()),
			Group: req.Msg.GetGroup(), Members: old.GetMemberIds()}
		if team.Group != old.GetGroup() && team.Group != "" {
			if err := s.mayJoin(ctx, tx, c, tenant, []string{id}); err != nil {
				return err
			}
		}
		if err := errors.Join(tx.UpdateTeam(ctx, tenant, team), fill(ctx, tx, tenant, team)); err != nil {
			return err
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "team.updated",
			TargetKind: "team", TargetID: id, Summary: "updated the team " + name,
			Details: details(map[string]any{"group": team.Group})})
		if err != nil {
			return err
		}
		out, err = findTeam(ctx, tx, tenant, id)
		return err
	})
	return connect.NewResponse(out), err
}

// orNotFound is err, or ErrNotFound when nothing failed but nothing matched.
func orNotFound(err error) error {
	if err != nil {
		return err
	}
	return store.ErrNotFound
}

// DeleteTeam deletes a team and its grants.
func (s *Service) DeleteTeam(ctx context.Context, req *connect.Request[accessv1.DeleteTeamRequest]) (
	*connect.Response[accessv1.DeleteTeamResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		t, err := findTeam(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if err := tx.DeleteGrantsOf(ctx, tenant, access.SubjectTeam, id); err != nil {
			return err
		}
		if err := tx.DeleteTeam(ctx, tenant, id); err != nil {
			return err
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "team.deleted",
			TargetKind: "team", TargetID: id, Summary: "deleted the team " + t.Name})
	})
	return connect.NewResponse(&accessv1.DeleteTeamResponse{}), err
}

// mayJoin fails unless the caller holds everything the teams do, since whoever is put in a team gets its rights.
func (s *Service) mayJoin(ctx context.Context, tx store.Tx, c caller, tenant string, teams []string) error {
	if len(teams) == 0 {
		return nil
	}
	grants, err := tx.GrantsOf(ctx, tenant, teams)
	if err != nil {
		return err
	}
	for _, g := range grants {
		if g.SubjectKind != access.SubjectTeam {
			continue
		}
		if _, err := s.mayGive(ctx, tx, c, tenant, g.Namespace, g.Role); err != nil {
			return err
		}
	}
	return nil
}

// joining is what some people gain when they are put in a team, before they are.
func (s *Service) joining(ctx context.Context, tx store.Tx, tenant, team string, add []string) ([]access.Grant,
	error) {
	grants, err := tx.GrantsOf(ctx, tenant, []string{team})
	if err != nil {
		return nil, err
	}
	var got []access.Grant
	for _, g := range grants {
		more, err := s.gaining(ctx, tx, tenant, add, g.Grant)
		if err != nil {
			return nil, err
		}
		got = append(got, more...)
	}
	return got, nil
}

// SetTeamMembers adds and removes members of a team.
func (s *Service) SetTeamMembers(ctx context.Context, req *connect.Request[accessv1.SetTeamMembersRequest]) (
	*connect.Response[accessv1.Team], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	var out *accessv1.Team
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		t, err := findTeam(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if t.GetGroup() != "" {
			return precondition("%s follows a group of the identity provider, which decides who is in it", t.GetName())
		}
		if len(req.Msg.GetAdd()) > 0 {
			if err := s.mayJoin(ctx, tx, c, tenant, []string{id}); err != nil {
				return err
			}
		}
		got, err := s.joining(ctx, tx, tenant, id, req.Msg.GetAdd())
		if err != nil {
			return err
		}
		if err := tx.AddToTeam(ctx, tenant, id, req.Msg.GetAdd()); err != nil {
			return err
		}
		if err := s.outgrown(ctx, tx, c, tenant, got); err != nil {
			return err
		}
		if err := tx.RemoveFromTeam(ctx, tenant, id, req.Msg.GetRemove()); err != nil {
			return err
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "team.members_changed",
			TargetKind: "team", TargetID: id, Summary: "changed the members of " + t.Name,
			Details: details(map[string]any{"added": req.Msg.GetAdd(), "removed": req.Msg.GetRemove()})})
		if err != nil {
			return err
		}
		out, err = findTeam(ctx, tx, tenant, id)
		return err
	})
	return connect.NewResponse(out), err
}
