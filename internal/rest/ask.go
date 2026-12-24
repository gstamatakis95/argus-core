// The routes of the Ask screen (lab/http/ask.py): answers with cited facts on both time axes, and starter
// questions written from the graph with whether a model can word the answers.

package rest

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gstamatakis95/argus-core/ports/access"

	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/kit/guidance"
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
	ctx, err := guideOf(c)
	if err != nil {
		return nil, err
	}
	out, err := a.Ask(store.Live(ctx), req)
	if errors.Is(err, ask.ErrInvalid) || errors.Is(err, search.ErrInvalid) {
		return nil, status(http.StatusBadRequest, "%s", ask.Message(err))
	}
	return out, err
}

// guideOf returns the context of a question with the guidance it brings, in guidance and guidance_replace.
func guideOf(c *call) (context.Context, error) {
	text, replace := c.q("guidance", ""), c.q("guidance_replace", "") == "true"
	if text == "" && !replace {
		return c.ctx, nil
	}
	g := &settingsv1.Guide{Text: &text, Replace: &replace}
	if err := kset.Validate(guidance.OfAnswer(g)); err != nil {
		return nil, status(http.StatusBadRequest, "%v", err)
	}
	return guidance.ForAnswer(c.ctx, g), nil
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
	out := starters{Suggestions: found, Writer: writerState{
		Why: "No model is configured. Answers are written by rules from the facts, at no cost."}}
	if kset.LLMOn(c.ctx, "answer") {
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
