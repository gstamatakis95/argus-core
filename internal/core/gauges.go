// The gauges of what the knowledge base holds, counted over every scope the database has served.

package core

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// factStatuses are the statuses argus.kb.assertions is counted in.
var factStatuses = []string{"committed", "pending", "rejected", "retracted", "superseded"}

// Gauges counts the documents, entities, facts, review items, change sets and rules of every scope and reports the
// sums, and the jobs of the queue. A scope is counted in SQL, without loading its rows.
func (d *Domains) Gauges(ctx context.Context) error {
	scopes, err := d.Search.Scopes(ctx)
	if err != nil {
		return err
	}
	sums := map[string]int{}
	for _, s := range scopes {
		if err := d.countScope(scope.With(ctx, s), sums); err != nil {
			return err
		}
	}
	for metric, sum := range map[string]int{"argus.kb.documents": sums["documents"],
		"argus.kb.entities": sums["entities"], "argus.kb.review_open": sums["review_open"],
		"argus.kb.changesets_proposed":   sums["changesets_proposed"],
		"argus.kb.changesets_unreviewed": sums["changesets_unreviewed"], "argus.kb.rules": sums["rules"]} {
		telemetry.Gauge(metric, float64(sum), nil)
	}
	for _, st := range factStatuses {
		telemetry.Gauge("argus.kb.assertions", float64(sums["fact:"+st]), map[string]string{"status": st})
	}
	return d.countJobs(ctx)
}

// countJobs reports how many jobs are in each state, and how old the oldest is.
func (d *Domains) countJobs(ctx context.Context) error {
	of, err := d.Jobs.Stats(ctx)
	if err != nil {
		return err
	}
	for _, state := range jobs.States {
		tags := map[string]string{"state": string(state)}
		telemetry.Gauge("argus.jobs.depth", float64(of[state].Depth), tags)
		telemetry.Gauge("argus.jobs.oldest_age_seconds", of[state].OldestAgeSeconds, tags)
	}
	return nil
}

// countScope adds the counts of the context's scope to sums.
func (d *Domains) countScope(ctx context.Context, sums map[string]int) error {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	n, err := d.Docs.Count(ctx, documents.Query{})
	if err != nil {
		return err
	}
	sums["documents"] += n
	rv, err := d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	type count struct {
		name  string
		st    *store.Store
		table *store.Table
		where expr.Expr
	}
	todo := []count{{"entities", k.Store(), knowledge.Entities, expr.Eq("status", "active")},
		{"review_open", rv.Store(), review.Items, review.InState(review.StateOpen)},
		{"changesets_proposed", reg.St, registry.ChangeSets, expr.Eq("status", "proposed")},
		{"changesets_unreviewed", reg.St, registry.ChangeSets, expr.In("status", "applied", "partially_reviewed")}}
	for _, s := range factStatuses {
		todo = append(todo, count{"fact:" + s, k.Store(), knowledge.Assertions, expr.Eq("status", s)})
	}
	for _, c := range todo {
		n, err := c.st.Count(ctx, c.table, c.where)
		if err != nil {
			return err
		}
		sums[c.name] += n
	}
	rules, err := rv.ActiveRules(ctx, "")
	sums["rules"] += len(rules)
	return err
}
