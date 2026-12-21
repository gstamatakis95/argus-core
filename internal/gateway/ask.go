// The routes of the Ask screen (lab/http/ask.py): answers with cited facts on both time axes, and starter
// questions written from the graph with whether a model can word the answers.

package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/ask"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/llm/hash"
	"github.com/gstamatakis95/argus-core/internal/search"
	port "github.com/gstamatakis95/argus-core/ports/llm"
)

// askRoutes registers /ask and /ask/suggest.
func (g *Gateway) askRoutes() {
	g.handle("GET /ask", g.askRoute)
	g.handle("GET /ask/suggest", g.askSuggest)
}

// writer is the model that words answers, nil when none is configured (only the built-in hash provider is).
func (g *Gateway) writer(ctx context.Context) port.Generator {
	if g.D.Gen == nil || g.D.LLM == nil || !kset.LLMOn(ctx, "answer") {
		return nil
	}
	for _, p := range g.D.LLM.Service.Providers().GetProviders() {
		if p.GetName() != hash.Name {
			return g.D.Gen
		}
	}
	return nil
}

// asker binds the asker to the request's scope.
func (g *Gateway) asker(ctx context.Context) (*ask.Asker, error) {
	b, err := g.D.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	return &ask.Asker{B: b, Gen: g.writer(ctx)}, nil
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
func (g *Gateway) askRoute(c *call) (any, error) {
	q, ok := c.r.URL.Query()["q"]
	if !ok {
		return nil, status(http.StatusUnprocessableEntity, "q is required")
	}
	mode := c.q("mode", "rules")
	if mode != "rules" && mode != "claude" {
		return nil, status(http.StatusBadRequest, "mode is rules or claude")
	}
	a, err := g.asker(c.ctx)
	if err != nil {
		return nil, err
	}
	req := ask.Request{Question: q[0], ValidAt: c.q("valid_at", ""), TxAt: c.q("tx_at", ""), World: c.q("world", ""),
		KnownAt: c.q("known", ""), CtxEntities: splitIDs(c.q("entities", "")),
		CtxProperties: splitIDs(c.q("properties", "")), Mode: "rules"}
	if mode == "claude" {
		req.Mode = "model"
	}
	out, err := a.Ask(live(c.ctx), req)
	if errors.Is(err, ask.ErrInvalid) || errors.Is(err, search.ErrInvalid) {
		return nil, status(http.StatusBadRequest, "%s", ask.Message(err))
	}
	return out, err
}

// askSuggest answers GET /ask/suggest: starter questions and the writer's status.
func (g *Gateway) askSuggest(c *call) (any, error) {
	a, err := g.asker(c.ctx)
	if err != nil {
		return nil, err
	}
	out, err := a.Suggestions(c.ctx)
	if err != nil {
		return nil, err
	}
	out["writer"] = map[string]any{"available": false,
		"why": "No model is configured. Answers are written by rules from the facts, at no cost."}
	if a.Gen != nil {
		out["writer"] = map[string]any{"available": true, "model": port.Resolve(c.ctx, "answer", nil).GetModel()}
	}
	return out, nil
}
