// The routes of the rules on graph changes, which the workbench calls automations: the rules with their versions, the
// trial on past changes, the runs and the connections.

package rest

import (
	"errors"
	"net/http"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
)

// automationRoutes registers the routes.
func (g *API) automationRoutes() {
	const at = "/ui/automations"
	g.handle("GET "+at, access.OntologyRead, g.withRules(func(c *call, r *rules.Rules) (any, error) {
		all, err := r.List(c.ctx)
		return map[string]any{"items": all}, err
	}))
	g.handle("GET "+at+"/catalog", access.OntologyRead, g.withRules(func(c *call, r *rules.Rules) (any, error) {
		return r.Catalog(c.ctx)
	}))
	g.handle("GET "+at+"/why", access.OntologyRead, g.withRules(func(c *call, r *rules.Rules) (any, error) {
		out, err := r.Why(c.ctx, c.q("entity", ""))
		return map[string]any{"items": out}, err
	}))
	g.handle("POST "+at+"/check", access.RulesManage, g.withRules(checkRule))
	g.handle("POST "+at+"/try", access.RulesManage, g.withRules(tryRule))
	g.handle("POST "+at+"/rules", access.RulesManage, g.withRules(saveRule))
	g.handle("GET "+at+"/rules/{id}", access.OntologyRead, g.withRules(func(c *call, r *rules.Rules) (any, error) {
		return r.Get(c.ctx, c.path("id"))
	}))
	g.handle("PUT "+at+"/rules/{id}", access.RulesManage, g.withRules(saveRule))
	g.handle("DELETE "+at+"/rules/{id}", access.RulesManage, g.withRules(func(c *call, r *rules.Rules) (any, error) {
		return map[string]any{"removed": c.path("id")}, r.Delete(c.ctx, c.actor(), c.path("id"))
	}))
	g.handle("GET "+at+"/rules/{id}/history", access.OntologyRead, g.withRules(func(c *call, r *rules.Rules) (any,
		error) {
		vs, es, err := r.History(c.ctx, c.path("id"))
		return map[string]any{"versions": vs, "entries": es}, err
	}))
	g.handle("POST "+at+"/rules/{id}/publish", access.RulesManage, g.withRules(publishRule))
	g.handle("POST "+at+"/rules/{id}/pause", access.RulesManage, g.withRules(pauseRule))
	g.handle("POST "+at+"/rules/{id}/restore", access.RulesManage, g.withRules(restoreRule))
	g.handle("GET "+at+"/runs", access.OntologyRead, g.withRules(listRuns))
	g.handle("GET "+at+"/runs/{id}", access.OntologyRead, g.withRules(func(c *call, r *rules.Rules) (any, error) {
		run, steps, err := r.Run(c.ctx, c.path("id"))
		return map[string]any{"run": run, "steps": steps}, err
	}))
	g.handle("POST "+at+"/runs/{id}/answer", access.RulesManage, g.withRules(answerRun))
	g.handle("GET "+at+"/connections", access.OntologyRead, g.withRules(func(c *call, r *rules.Rules) (any, error) {
		all, err := r.Connections(c.ctx)
		return map[string]any{"items": all}, err
	}))
	g.handle("POST "+at+"/connections/tools", access.SettingsManage, g.withRules(offerTools))
	g.handle("PUT "+at+"/connections/{name}", access.SettingsManage, g.withRules(putConnection))
	g.handle("DELETE "+at+"/connections/{name}", access.SettingsManage, g.withRules(func(c *call, r *rules.Rules) (any,
		error) {
		return map[string]any{"removed": c.path("name")}, r.Disconnect(c.ctx, c.actor(), c.path("name"))
	}))
}

// withRules binds the rules service to the scope of a call, and gives its refusals their status.
func (g *API) withRules(fn func(c *call, r *rules.Rules) (any, error)) route {
	return func(c *call) (any, error) {
		r, err := g.d.Rules.For(c.ctx, scope.Of(c.ctx))
		if err != nil {
			return nil, err
		}
		v, err := fn(c, r)
		for kind, code := range map[error]int{rules.ErrNotFound: http.StatusNotFound,
			rules.ErrInvalid: http.StatusBadRequest, rules.ErrConflict: http.StatusConflict} {
			if errors.Is(err, kind) {
				return nil, status(code, "%s", err.Error())
			}
		}
		if err != nil {
			return nil, err
		}
		return v, nil
	}
}

// sourceIn is a body with the text of a rule.
type sourceIn struct {
	Source string `json:"source"`
	Entity string `json:"entity"`
	// Seen is updated_at of the rule as the person knows it.
	Seen time.Time `json:"seen"`
}

// checkRule answers POST /ui/automations/check, for a text or for a form, which it writes as a text.
func checkRule(c *call, r *rules.Rules) (any, error) {
	var in struct {
		Source string     `json:"source"`
		Form   *flow.Form `json:"form"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.Form != nil {
		return r.CheckForm(c.ctx, *in.Form)
	}
	return r.Check(c.ctx, in.Source)
}

// tryRule answers POST /ui/automations/try.
func tryRule(c *call, r *rules.Rules) (any, error) {
	var in sourceIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	return r.Try(c.ctx, in.Source, in.Entity)
}

// saveRule answers POST /ui/automations/rules (201) and PUT /ui/automations/rules/{id}.
func saveRule(c *call, r *rules.Rules) (any, error) {
	var in sourceIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	rule, err := r.Save(c.ctx, c.actor(), c.path("id"), in.Source, in.Seen)
	if err != nil || c.path("id") != "" {
		return rule, err
	}
	return &Raw{Status: http.StatusCreated, JSON: rule}, nil
}

// publishRule answers POST /ui/automations/rules/{id}/publish.
func publishRule(c *call, r *rules.Rules) (any, error) {
	var in struct {
		Now  bool      `json:"now"`
		Drop bool      `json:"drop"`
		Seen time.Time `json:"seen"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	rule, n, err := r.Publish(c.ctx, c.actor(), c.path("id"),
		rules.Publishing{Now: in.Now, Drop: in.Drop, Seen: in.Seen})
	return map[string]any{"rule": rule, "started": n}, err
}

// pauseRule answers POST /ui/automations/rules/{id}/pause.
func pauseRule(c *call, r *rules.Rules) (any, error) {
	var in struct {
		Why string `json:"why"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	return r.Pause(c.ctx, c.actor(), c.path("id"), in.Why)
}

// restoreRule answers POST /ui/automations/rules/{id}/restore.
func restoreRule(c *call, r *rules.Rules) (any, error) {
	var in struct {
		Version int `json:"version"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	return r.Restore(c.ctx, c.actor(), c.path("id"), in.Version)
}

// listRuns answers GET /ui/automations/runs.
func listRuns(c *call, r *rules.Rules) (any, error) {
	limit, err := c.qint("limit", 50)
	if err != nil {
		return nil, err
	}
	runs, err := r.Runs(c.ctx, rules.RunFilter{Rule: c.q("rule", ""), State: c.q("state", ""),
		Before: c.q("before", ""), Limit: limit})
	return map[string]any{"items": runs}, err
}

// answerRun answers POST /ui/automations/runs/{id}/answer.
func answerRun(c *call, r *rules.Rules) (any, error) {
	var in struct {
		Answer string `json:"answer"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	run, steps, err := r.Answer(c.ctx, c.actor(), c.path("id"), in.Answer)
	return map[string]any{"run": run, "steps": steps}, err
}

// offerTools answers POST /ui/automations/connections/tools.
func offerTools(c *call, r *rules.Rules) (any, error) {
	var in rules.ConnectionIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	tools, err := r.Offer(c.ctx, in)
	return map[string]any{"items": tools}, err
}

// putConnection answers PUT /ui/automations/connections/{name}.
func putConnection(c *call, r *rules.Rules) (any, error) {
	var in rules.ConnectionIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	in.Name = c.path("name")
	return r.Connect(c.ctx, c.actor(), in)
}
