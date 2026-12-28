// The namespaces of a workspace, which the namespaces domain lists.

package service

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// ListNamespaces lists a workspace's namespaces.
func (s *Service) ListNamespaces(ctx context.Context, req *connect.Request[accessv1.ListNamespacesRequest]) (
	*connect.Response[accessv1.ListNamespacesResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, out := req.Msg.GetTenant(), &accessv1.ListNamespacesResponse{}
	err = s.inTenant(ctx, c, tenant, access.WorkspaceRead, func(store.Tx) error {
		nss, err := s.Namespaces.List(ctx, tenant)
		for _, n := range nss {
			out.Namespaces = append(out.Namespaces, namespaceOut(n))
		}
		return err
	})
	return connect.NewResponse(out), err
}

// CreateNamespace adds a namespace to the list of a workspace.
func (s *Service) CreateNamespace(ctx context.Context, req *connect.Request[accessv1.CreateNamespaceRequest]) (
	*connect.Response[accessv1.Namespace], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, name := req.Msg.GetTenant(), req.Msg.GetName()
	if !keyRe.MatchString(name) {
		return nil, invalid("a namespace name is lower-case letters, digits, - or _")
	}
	var out *accessv1.Namespace
	err = s.inTenant(ctx, c, tenant, access.SettingsManage, func(tx store.Tx) error {
		nss, err := s.Namespaces.List(ctx, tenant)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(nss, func(n store.Namespace) bool { return n.Name == name }) {
			return store.ErrExists
		}
		by, err := tx.Handle(ctx, tenant, c.ID)
		if err != nil {
			return err
		}
		n, err := s.Namespaces.Create(ctx, tenant, name, strings.TrimSpace(req.Msg.GetDescription()), cmp.Or(by,
			c.Name))
		if err != nil {
			return err
		}
		out = namespaceOut(n)
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "namespace.created",
			TargetKind: "namespace", TargetID: name, Summary: "created the namespace " + name})
	})
	return connect.NewResponse(out), err
}
