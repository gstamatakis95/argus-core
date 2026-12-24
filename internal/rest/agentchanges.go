// The routes of the changes agents made over MCP: the list, and taking one back.

package rest

import (
	"errors"
	"net/http"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// changesPath is where the changes of agents are.
const changesPath = "/agent-changes"

// agentChangeRoutes registers the routes.
func (g *API) agentChangeRoutes() {
	g.handle("GET "+changesPath, g.agentChanges)
	g.handle("POST "+changesPath+"/{id}/undo", g.undoChange)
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

// undoRoles is the least role that may undo a change to a kind of thing. A viewer may undo what a viewer may do, when
// the change is their own.
var undoRoles = map[string]string{"class": "steward", "property": "steward", "change_sets": "steward",
	"team_owners": "steward", "alignments": "steward", "rules": "steward", "team_members": "admin",
	"team_comments": "viewer", "team_views": "viewer", "team_proposals": "viewer", "watches": "viewer",
	"fact_suggestions": "curator"}

// mayUndo says why the caller may not undo a change, nil when they may. The role is empty when it does not count.
func mayUndo(ch *core.AgentChange, role, caller string) error {
	if role == "" {
		return nil
	}
	need := "viewer"
	for _, k := range ch.Kinds {
		r := undoRoles[k]
		if r == "" {
			r = "curator"
		}
		if review.Rank(r) > review.Rank(need) {
			need = r
		}
	}
	if need == "viewer" && ch.By != caller {
		need = "curator"
	}
	if review.Rank(role) >= review.Rank(need) {
		return nil
	}
	return status(http.StatusForbidden, "Undoing this needs the %s role. You are a %s: ask somebody with that role.",
		need, role)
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
	role, _ := c.ctx.Value(roleKey{}).(string)
	if err := mayUndo(ch, role, body.Reviewer); err != nil {
		return nil, err
	}
	if ch.UndoneBy != "" {
		return nil, status(http.StatusConflict, "%s was undone already, by %s", ch.ID, ch.UndoneBy)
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
