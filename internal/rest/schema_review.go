// A person's decisions on a change set of an agent: accept, edit or reject each op. The review domain carries them out.

package rest

import (
	"net/http"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// decisionsIn is the body of POST /changesets/{id}/decisions.
type decisionsIn struct {
	Decisions  []review.OpDecision `json:"decisions"`
	AcceptRest bool                `json:"accept_rest"`
	Reviewer   string              `json:"reviewer"`
}

// decide answers POST /changesets/{id}/decisions.
func (g *API) decide(c *call) (any, error) {
	body := decisionsIn{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	if access.ByAgent(c.ctx) {
		return nil, status(http.StatusForbidden, "%s", access.OnlyPerson)
	}
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	return r.DecideChangeset(c.ctx, reg, c.path("id"), body.Decisions, body.Reviewer, body.AcceptRest)
}
