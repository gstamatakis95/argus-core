// The routes of the changes agents made over MCP: the list, and taking one back. Also how a change that a person makes
// in the workbench is kept, so that the screen can offer to undo it.

package rest

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// changesPath is where the changes of agents are.
const changesPath = "/agent-changes"

// undoHeader asks a route to keep what it changes, with any value. The answer names the change under the same header.
const undoHeader = "x-argus-undo"

// agentChangeRoutes registers the routes.
func (g *API) agentChangeRoutes() {
	g.handle("GET "+changesPath, access.OntologyRead, g.agentChanges)
	g.handle("POST "+changesPath+"/{id}/undo", access.OntologyRead, g.undoChange)
}

// agentChanges answers GET /agent-changes.
func (g *API) agentChanges(c *call) (any, error) {
	limit, err := c.qint("limit", 20)
	if err != nil {
		return nil, err
	}
	items, err := g.d.AgentChanges(c.ctx, c.q("by", ""), min(max(limit, 1), 200))
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}

// undoRights is the right that undoing a change to a kind of thing needs. Any other kind needs review.decide.
var undoRights = map[string]string{"class": access.OntologyEdit, "property": access.OntologyEdit,
	"change_sets": access.OntologyEdit, "team_owners": access.OntologyEdit, "alignments": access.OntologyEdit,
	"rules": access.OntologyEdit, "team_comments": access.OntologyRead, "team_views": access.OntologyRead,
	"team_proposals": access.OntologyRead, "watches": access.OntologyRead}

// undoNeeds is every right that undoing a change takes: those of making it. What whoever may read may change, such as a
// comment, they may only take back when the change is their own. Anybody else needs review.decide.
func undoNeeds(ch *core.AgentChange, caller string) []string {
	var out []string
	for _, k := range ch.Kinds {
		need := cmp.Or(undoRights[k], access.ReviewDecide)
		if need == access.OntologyRead && ch.By != caller {
			need = access.ReviewDecide
		}
		if !slices.Contains(out, need) {
			out = append(out, need)
		}
	}
	return out
}

// undoChange answers POST /agent-changes/{id}/undo.
func (g *API) undoChange(c *call) (any, error) {
	body := struct {
		Force    bool   `json:"force"`
		Reviewer string `json:"reviewer"`
	}{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	ch, err := g.d.AgentChange(c.ctx, c.path("id"))
	if errors.Is(err, core.ErrNoChange) {
		return nil, status(http.StatusNotFound, "%s", err.Error())
	}
	if err != nil {
		return nil, err
	}
	for _, action := range undoNeeds(ch, body.Reviewer) {
		if err := c.need(action); err != nil {
			return nil, err
		}
	}
	if ch.UndoneBy != "" {
		return nil, status(http.StatusConflict, "%s was undone already, by %s", ch.ID, ch.UndoneBy)
	}
	if body.Force && access.ByAgent(c.ctx) {
		return nil, status(http.StatusForbidden, "%s", access.OnlyPerson)
	}
	err = g.d.Undo(c.ctx, ch, body.Reviewer, body.Force)
	if later, ok := errors.AsType[*store.MovedOn](err); ok {
		return nil, status(http.StatusConflict, "%s. Look at it first. With force the undo goes over that change too",
			later.Error())
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"undone": ch.ID, "summary": ch.Summary}, nil
}

// undoable is a route that keeps what a person changed when the request asks for it, so that they can undo it. A change
// that could not be kept was still made, so that is only noted.
func (g *API) undoable(fn route) route {
	return func(c *call) (any, error) {
		if c.r.Header.Get(undoHeader) == "" || access.ByAgent(c.ctx) {
			return fn(c)
		}
		var out any
		var failed error
		ctx := c.ctx
		id, err := g.d.KeepChange(ctx, scope.Of(ctx), core.ByPerson, c.actor(), func(kept context.Context) {
			c.ctx = kept
			out, failed = fn(c)
			c.ctx = ctx
		})
		if err != nil {
			slog.ErrorContext(ctx, "rest: a change was made and not kept for undoing", "route", c.r.Pattern, "err", err)
		}
		if id != "" {
			c.w.Header().Set(undoHeader, id)
		}
		return out, failed
	}
}
