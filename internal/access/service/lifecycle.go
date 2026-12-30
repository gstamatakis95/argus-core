// Pausing, resuming and deleting a workspace.

package service

import (
	"context"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// PauseWorkspace stops all work in a workspace.
func (s *Service) PauseWorkspace(ctx context.Context, req *connect.Request[accessv1.PauseWorkspaceRequest]) (
	*connect.Response[accessv1.Workspace], error) {
	return s.setState(ctx, req.Header(), req.Msg.GetTenant(), store.Active, store.Paused, "paused the workspace")
}

// ResumeWorkspace ends a pause.
func (s *Service) ResumeWorkspace(ctx context.Context, req *connect.Request[accessv1.ResumeWorkspaceRequest]) (
	*connect.Response[accessv1.Workspace], error) {
	return s.setState(ctx, req.Header(), req.Msg.GetTenant(), store.Paused, store.Active, "resumed the workspace")
}

// setState moves a workspace from one state to another.
func (s *Service) setState(ctx context.Context, h http.Header, tenant, from, to, summary string) (
	*connect.Response[accessv1.Workspace], error) {
	c, err := s.authenticate(ctx, h)
	if err != nil {
		return nil, err
	}
	var out *accessv1.Workspace
	err = s.inTenant(ctx, c, tenant, access.WorkspaceDelete, func(tx store.Tx) error {
		if err := tx.LockWorkspace(ctx, tenant); err != nil {
			return err
		}
		w, err := tx.WorkspaceByID(ctx, tenant)
		if err != nil {
			return err
		}
		if w.State != from {
			return precondition("the workspace is %s", w.State)
		}
		if err := s.moved(ctx, tx, c, tenant, to, summary); err != nil {
			return err
		}
		out, err = s.mine(ctx, tx, c, tenant)
		return err
	})
	return connect.NewResponse(out), err
}

// moved stores a workspace's new state with its audit event.
func (s *Service) moved(ctx context.Context, tx store.Tx, c caller, tenant, state, summary string) error {
	if err := tx.SetWorkspaceState(ctx, tenant, state); err != nil {
		return err
	}
	return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "workspace." + state, TargetKind: "workspace",
		TargetID: tenant, Summary: summary})
}

// DeleteWorkspace closes a workspace at once and has everything in it erased. Asked again, it starts over, in case the
// erasing was given up.
func (s *Service) DeleteWorkspace(ctx context.Context, req *connect.Request[accessv1.DeleteWorkspaceRequest]) (
	*connect.Response[accessv1.DeleteWorkspaceResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant := req.Msg.GetTenant()
	switch tenant {
	case scope.DefaultTenant:
		return nil, precondition("the default workspace cannot be deleted")
	case req.Msg.GetConfirm():
	default:
		return nil, invalid("write the key of the workspace in confirm to delete it")
	}
	err = s.inTenant(ctx, c, tenant, access.WorkspaceDelete, func(tx store.Tx) error {
		return s.moved(ctx, tx, c, tenant, store.Deleting, "deleted the workspace")
	})
	if err != nil {
		return nil, err
	}
	erase := s.Erase
	if erase == nil {
		erase = s.Forget
	}
	return connect.NewResponse(&accessv1.DeleteWorkspaceResponse{}), s.internal(erase(ctx, tenant))
}

// Leaving tells whether a workspace is being deleted.
func (s *Service) Leaving(ctx context.Context, tenant string) (bool, error) {
	leaving := false
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		w, err := tx.WorkspaceByID(ctx, tenant)
		leaving = w.State == store.Deleting
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return leaving, err
}

// Closed says why nothing may come into a workspace on its own: there is none of the name, or it is paused or being
// deleted. It is empty for one that is open, and for the default one, which is there from the start.
func (s *Service) Closed(ctx context.Context, tenant string) (string, error) {
	var w store.Workspace
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		var err error
		w, err = tx.WorkspaceByID(ctx, tenant)
		return err
	})
	switch {
	case errors.Is(err, store.ErrNotFound) && tenant == scope.DefaultTenant:
		return "", nil
	case errors.Is(err, store.ErrNotFound):
		return "there is no such workspace", nil
	case err != nil || w.State == store.Active:
		return "", err
	}
	return "the workspace is " + w.State, nil
}

// Forget deletes what this domain keeps of a workspace that is being deleted, the last step of it.
func (s *Service) Forget(ctx context.Context, tenant string) error {
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		w, err := tx.WorkspaceByID(ctx, tenant)
		if err != nil {
			return err
		}
		if w.State != store.Deleting {
			return precondition("the workspace is %s", w.State)
		}
		members, err := tx.Members(ctx, tenant)
		if err != nil {
			return err
		}
		if err := tx.DeleteWorkspace(ctx, tenant); err != nil {
			return err
		}
		for _, m := range members {
			if err := freeName(ctx, tx, m.User.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}
