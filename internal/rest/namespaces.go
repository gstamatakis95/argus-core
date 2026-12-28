// The routes of the namespace list: naming a new one and cloning the one in use.

package rest

import (
	"context"
	"errors"
	"net/http"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
)

// namespaceRoutes registers the routes of the namespace list.
func (g *API) namespaceRoutes() {
	g.handle("GET /ui/namespaces", access.WorkspaceRead, g.namespaces)
	g.handle("POST /ui/namespaces", access.OntologyEdit, g.addNamespace)
	g.handle("POST /ui/namespaces/clone", access.OntologyEdit, g.cloneNamespace)
}

// nsAnswer is the picker's answer: the tenant, the current namespace and every namespace.
func (g *API) nsAnswer(ctx context.Context) (any, error) {
	s := scope.Of(ctx)
	list, err := g.d.Namespaces.List(ctx, s.Tenant)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(list))
	for i, n := range list {
		n.Attempt, n.Job = "", 0
		out[i] = toMap(n)
	}
	return map[string]any{"tenant": s.Tenant, "current": s.Namespace, "namespaces": out}, nil
}

// namespaces answers GET /ui/namespaces.
func (g *API) namespaces(c *call) (any, error) {
	return g.nsAnswer(c.ctx)
}

// addNamespace answers POST /ui/namespaces: it records a new namespace of the tenant.
func (g *API) addNamespace(c *call) (any, error) {
	var in struct {
		Name  any `json:"name"`
		Title any `json:"title"`
	}
	if err := c.decode(&in); err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	_, err := g.d.Namespaces.Create(c.ctx, scope.Of(c.ctx).Tenant, loose.String(in.Name), loose.String(in.Title),
		c.actor())
	if err != nil {
		return nil, nsError(err)
	}
	return g.nsAnswer(c.ctx)
}

// cloneNamespace answers POST /ui/namespaces/clone: it starts copying the request's own namespace, the one whose rights
// were checked, into every target.
func (g *API) cloneNamespace(c *call) (any, error) {
	var in struct {
		Targets []struct {
			Name  string `json:"name"`
			Title string `json:"title"`
			AsOf  string `json:"as_of"`
		} `json:"targets"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	targets := make([]namespaces.Target, len(in.Targets))
	for i, t := range in.Targets {
		targets[i] = namespaces.Target{Name: t.Name, Title: t.Title, AsOf: t.AsOf}
	}
	if _, err := g.d.Namespaces.Clone(c.ctx, scope.Of(c.ctx), targets, c.actor()); err != nil {
		return nil, nsError(err)
	}
	v, err := g.nsAnswer(c.ctx)
	return &Raw{Status: http.StatusAccepted, JSON: v}, err
}

// nsError gives a refusal its status.
func nsError(err error) error {
	switch {
	case errors.Is(err, namespaces.ErrInvalid):
		return status(http.StatusBadRequest, "%s", err.Error())
	case errors.Is(err, namespaces.ErrTaken):
		return status(http.StatusConflict, "%s", err.Error())
	}
	return err
}
