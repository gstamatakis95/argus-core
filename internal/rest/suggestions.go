// The routes of the suggestions agents make: the list a person reads, and the person's yes or no. Agents make them with
// the agent tools suggest_fact and report_wrong_answer.

package rest

import "github.com/gstamatakis95/argus-core/internal/kit/loose"

// suggestionRoutes registers the routes.
func (g *API) suggestionRoutes() {
	g.handle("GET /review/suggestions", g.suggestions)
	g.handle("POST /review/suggestions/{id}/decision", g.decideSuggestion)
}

// suggestions answers GET /review/suggestions.
func (g *API) suggestions(c *call) (any, error) {
	offset, err := c.qint("offset", 0)
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 20)
	if err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	l, err := r.SuggestionsList(c.ctx, c.q("state", "open"), offset, limit)
	if err != nil {
		return nil, err
	}
	for _, it := range l.Items {
		it["status"] = stateOf(it)
	}
	if n := l.Counts[stateDeciding]; n > 0 {
		l.Counts[stateOpen] += n
		delete(l.Counts, stateDeciding)
	}
	return map[string]any{"items": l.Items, "total": l.Total, "counts": l.Counts}, nil
}

// decideSuggestion answers POST /review/suggestions/{id}/decision.
func (g *API) decideSuggestion(c *call) (any, error) {
	body := struct {
		Action   string `json:"action"`
		Note     string `json:"note"`
		Reviewer string `json:"reviewer"`
	}{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	status, fact, err := r.DecideSuggestion(c.ctx, c.path("id"), body.Action, body.Note, body.Reviewer)
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": status, "fact_id": loose.OrNil(fact)}, nil
}
