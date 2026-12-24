// The routes of the Ask screen (lab/http/ask.py): answers with cited facts on both time axes, and starter
// questions written from the graph with whether a model can word the answers.

package rest

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gstamatakis95/argus-core/ports/access"

	"github.com/gstamatakis95/argus-core/internal/ask"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/search"
	port "github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// askRoutes registers /ask and /ask/suggest.
func (g *API) askRoutes() {
	g.handle("GET /ask", access.AskQuery, g.askRoute)
	g.handle("GET /ask/suggest", access.AskQuery, g.askSuggest)
}

// splitIDs reads a comma-separated list.
func splitIDs(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

// askRoute answers GET /ask: a question answered from the graph, every sentence citing its facts.
func (g *API) askRoute(c *call) (any, error) {
	q, ok := c.r.URL.Query()["q"]
	if !ok {
		return nil, status(http.StatusUnprocessableEntity, "q is required")
	}
	mode := c.q("mode", "rules")
	if mode != "rules" && mode != "claude" {
		return nil, status(http.StatusBadRequest, "mode is rules or claude")
	}
	a, err := g.d.Asker(c.ctx)
	if err != nil {
		return nil, err
	}
	req := ask.Request{Question: q[0], ValidAt: c.q("valid_at", ""), TxAt: c.q("tx_at", ""), World: c.q("world", ""),
		KnownAt: c.q("known", ""), CtxEntities: splitIDs(c.q("entities", "")),
		CtxProperties: splitIDs(c.q("properties", "")), Mode: "rules"}
	if mode == "claude" {
		req.Mode = "model"
	}
	out, err := a.Ask(store.Live(c.ctx), req)
	if errors.Is(err, ask.ErrInvalid) || errors.Is(err, search.ErrInvalid) {
		return nil, status(http.StatusBadRequest, "%s", ask.Message(err))
	}
	return out, err
}

// askSuggest answers GET /ask/suggest: starter questions and the writer's status.
func (g *API) askSuggest(c *call) (any, error) {
	a, err := g.d.Asker(c.ctx)
	if err != nil {
		return nil, err
	}
	found, err := a.Suggestions(c.ctx)
	if err != nil {
		return nil, err
	}
	out := starters{Suggestions: found}
	if why := kset.WhyOff(c.ctx, "answer"); why != "" {
		out.Writer.Why = why + " Answers are written by rules from the facts, at no cost."
	} else {
		out.Writer = writerState{Available: true, Model: port.Resolve(c.ctx, "answer", nil).GetModel()}
	}
	return out, nil
}

// starters are the starter questions and who would write their answers.
type starters struct {
	*ask.Suggestions
	Writer writerState `json:"writer"`
}

// writerState tells whether a model can write answers, which one, and why not.
type writerState struct {
	Available bool   `json:"available"`
	Model     string `json:"model,omitempty"`
	Why       string `json:"why,omitempty"`
}
