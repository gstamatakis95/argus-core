// The rules service in one process with the knowledge domain: the graph as rules.Graph, the actions with what they
// need from the other domains, and the call after a save that started rules.

package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/flow"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/tool"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/rules"
	"github.com/gstamatakis95/argus-core/internal/rules/action"
	"github.com/gstamatakis95/argus-core/internal/rules/builtin"
)

// followFor is how long the call after a save may take. What it leaves is taken a little later.
const followFor = 10 * time.Second

// rulesGraph is the knowledge domain of one scope as the rules service sees it.
type rulesGraph struct {
	k *knowledge.Knowledge
}

var _ rules.Graph = rulesGraph{}

// Vocabulary gives the classes and properties.
func (g rulesGraph) Vocabulary(ctx context.Context) (flow.Vocabulary, error) {
	return g.k.Vocabulary(ctx)
}

// Publish hands the rules to the saves.
func (g rulesGraph) Publish(ctx context.Context, defs []flow.Def) error {
	return g.k.PublishRules(ctx, defs)
}

// Matches lists the matches that were not taken yet.
func (g rulesGraph) Matches(ctx context.Context, limit int) ([]rules.Match, error) {
	ms, err := g.k.Matches(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]rules.Match, len(ms))
	for i, m := range ms {
		b, err := json.Marshal(m.Change)
		if err != nil {
			return nil, err
		}
		out[i] = rules.Match{ID: m.ID, Rule: m.Rule, Version: m.Version, Change: b, Data: m.Data, Fault: m.Fault,
			Due: m.Due}
	}
	return out, nil
}

// Take forgets a match.
func (g rulesGraph) Take(ctx context.Context, id string) error {
	return g.k.TakeMatch(ctx, id)
}

// Stands tells whether a change is still how things are.
func (g rulesGraph) Stands(ctx context.Context, change json.RawMessage) (bool, error) {
	var c knowledge.Change
	if err := json.Unmarshal(change, &c); err != nil {
		return false, err
	}
	return g.k.Stands(ctx, c)
}

// Past lists the last changes.
func (g rulesGraph) Past(ctx context.Context, entity string, limit int) ([]rules.Event, error) {
	ps, err := g.k.Past(ctx, entity, limit)
	if err != nil {
		return nil, err
	}
	out := make([]rules.Event, len(ps))
	for i, p := range ps {
		out[i] = rules.Event{At: p.Change.Due, Data: p.Data}
	}
	return out, nil
}

// StartNow matches what already holds.
func (g rulesGraph) StartNow(ctx context.Context, defs []flow.Def, limit int) (int, error) {
	return g.k.StartNow(ctx, defs, limit)
}

// Facts are the facts of a thing.
func (g rulesGraph) Facts(ctx context.Context, entity string) (map[string]any, error) {
	return g.k.Known(ctx, entity)
}

// Incoming lists what points to a thing.
func (g rulesGraph) Incoming(ctx context.Context, entity, property string) ([]any, error) {
	return g.k.Pointing(ctx, entity, property)
}

// agentTools are the agent tools of every domain as one set.
type agentTools struct {
	d *Domains
}

// Tools lists the tools.
func (a agentTools) Tools() []tool.Tool {
	return a.d.Tools()
}

// Call runs a tool.
func (a agentTools) Call(ctx context.Context, name string, args []byte) (any, error) {
	return a.d.Tool(ctx, name, args)
}

// ruleActions are the actions that come with Argus.
func (d *Domains) ruleActions(cs action.Connections) action.Source {
	budget, err := strconv.ParseFloat(config.Get("RULES_BUDGET_USD", "0.5"), 64)
	if err != nil {
		slog.Warn("ARGUS_RULES_BUDGET_USD is not a number, 0.5 is used", "error", err)
		budget = 0.5
	}
	m := builtin.Models{Gen: d.Gen, Budget: budget}
	client := rules.Client()
	reads := builtin.Reads(func(ctx context.Context) (action.Graph, error) {
		k, err := d.K(ctx)
		return rulesGraph{k}, err
	})
	return action.Join(builtin.Log(slog.Default()), builtin.Webhook(cs, client),
		builtin.Slack(cs, client, builtin.SlackURL), builtin.AskModel(m), builtin.Investigate(m, agentTools{d}), reads,
		builtin.MCP(cs, client))
}

// openRules opens the rules service.
func (d *Domains) openRules(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, rules.Schema, rules.Migrations())
	if err != nil {
		return err
	}
	d.Rules, err = rules.Open(ctx, x, scope.Default, rules.Options{Jobs: d.Jobs, Actions: d.ruleActions,
		Secrets: o.Secrets, Graphs: func(ctx context.Context, s scope.Scope) (rules.Graph, error) {
			k, err := d.Knowledge.For(ctx, s)
			return rulesGraph{k}, err
		}})
	return err
}

// rulesMatched is called after a save that started rules, and makes the runs.
func (d *Domains) rulesMatched(ctx context.Context, s scope.Scope) {
	d.followRules(context.WithoutCancel(ctx), s, firstRetry)
}

// followRules takes the matches of a scope. They are saved, so after a failure it only has to be asked again later.
func (d *Domains) followRules(ctx context.Context, s scope.Scope, next time.Duration) {
	if d.Rules == nil {
		return
	}
	ctx, stop := context.WithTimeout(ctx, followFor)
	defer stop()
	r, err := d.Rules.For(ctx, s)
	if err == nil {
		_, err = r.Follow(ctx)
	}
	if err != nil {
		slog.WarnContext(ctx, "starting rules, trying again later", "tenant", s.Tenant, "namespace", s.Namespace,
			"in", next, "error", err)
		d.retry.later(s, next, func(n time.Duration) { d.followRules(context.Background(), s, n) })
	}
}

// ResumeRules takes the matches that a process left behind when it stopped, in every scope that has rules. A
// scope that fails does not hold up the others.
func (d *Domains) ResumeRules(ctx context.Context) error {
	scopes, err := d.Search.Scopes(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, s := range scopes {
		r, err := d.Rules.For(ctx, s)
		if err == nil {
			err = r.Resume(ctx)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s/%s: %w", s.Tenant, s.Namespace, err))
		}
	}
	return errors.Join(failed...)
}
