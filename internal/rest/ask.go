// The routes of the Ask screen (lab/http/ask.py): answers with cited facts on both time axes, and starter
// questions written from the graph with whether a model can word the answers.

package rest

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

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
	req, err := askRequest(c)
	if err != nil {
		return nil, askError(err)
	}
	req.Question = q[0]
	a, err := g.d.Asker(c.ctx)
	if err != nil {
		return nil, err
	}
	ctx, err := guideOf(c)
	if err != nil {
		return nil, err
	}
	out, err := a.Ask(store.Live(ctx), req)
	return out, askError(err)
}

// askError answers a question that cannot be asked as given with 400.
func askError(err error) error {
	if errors.Is(err, ask.ErrInvalid) || errors.Is(err, search.ErrInvalid) {
		return status(http.StatusBadRequest, "%s", strings.TrimPrefix(ask.Message(err), search.ErrInvalid.Error()+": "))
	}
	return err
}

// askRequest reads the options of a question from the query, and its point from the time that the request views.
func askRequest(c *call) (ask.Request, error) {
	req := ask.Request{World: c.q("world", ""),
		KnownAt: c.q("known", ""), CtxEntities: splitIDs(c.q("entities", "")),
		CtxProperties: splitIDs(c.q("properties", "")), Options: ask.Options{
			ReviewedOnly: c.qbool("reviewed_only", false), Recipe: c.q("recipe", ""), Reranker: c.q("reranker", "")}}
	if p := store.ViewOf(c.ctx); p != nil {
		req.ValidAt, req.TxAt = p.ValidAt, p.TxAt
	}
	err := cmp.Or(req.ReadMode(c.q("mode", "rules")), req.Choose(splitIDs(c.q("include", "")), true),
		req.Choose(splitIDs(c.q("exclude", "")), false))
	if err != nil {
		return req, err
	}
	for name, to := range map[string]*int{"max_facts": &req.MaxFacts, "max_passages": &req.MaxPassages,
		"max_tokens": &req.Tokens, "evidence_tokens": &req.EvidenceTokens, "rounds": &req.Rounds} {
		if *to, err = c.qint(name, 0); err != nil {
			return req, err
		}
	}
	for name, to := range map[string]*float64{"min_confidence": &req.MinConfidence, "budget_usd": &req.BudgetUSD} {
		if *to, err = c.qnum(name); err != nil {
			return req, err
		}
	}
	if v := c.q("today", ""); v != "" {
		if req.Today, err = time.Parse(time.DateOnly, v); err != nil {
			return req, status(http.StatusBadRequest, "today is not a day: '%s'", v)
		}
	}
	return req, nil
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
	out := starters{Suggestions: found}
	out.Recipes, out.Rerankers = search.Rankings()
	if why := kset.WhyOff(c.ctx, "answer"); why != "" {
		out.Writer.Why = why + " Answers are written by rules from the facts, at no cost."
	} else {
		out.Writer = writerState{Available: true, Model: port.Resolve(c.ctx, "answer", nil).GetModel()}
	}
	return out, nil
}

// starters are the starter questions, who would write their answers, and the rankings a question can pick by name.
type starters struct {
	*ask.Suggestions
	Writer    writerState `json:"writer"`
	Recipes   []string    `json:"recipes"`
	Rerankers []string    `json:"rerankers"`
}

// writerState tells whether a model can write answers, which one, and why not.
type writerState struct {
	Available bool   `json:"available"`
	Model     string `json:"model,omitempty"`
	Why       string `json:"why,omitempty"`
}
