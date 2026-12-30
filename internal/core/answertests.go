// The answer tests over the other domains: questions are asked the way the Ask screen asks them, queries run over the
// same graph as POST /temporal/sparql, and answers are graded through the LLM Gateway.

package core

import (
	"context"
	"errors"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf/sparql"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// openAnswerTests opens the answer tests over Ask, the graph and the LLM Gateway.
func (d *Domains) openAnswerTests(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, answertests.Schema, answertests.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, answertests.Tables...)
	if err != nil {
		return err
	}
	d.Tests = &answertests.Service{Home: st, Jobs: d.Jobs, Answerer: testAnswerer{d}, Querier: testQuerier{d},
		Grader: answertests.ModelGrader{Gen: d.Gen, Ready: func(ctx context.Context) bool {
			return kset.LLMOn(ctx, answertests.Step)
		}}}
	d.Extraction.Gone, d.Extraction.Returned = d.sourcesGone, d.sourcesReturned
	return nil
}

// sourcesGone has the answers of tests, the live documents, the pinned clusters, the records and, after a purge, the
// proposals of discovery let go of the words of deleted sources.
func (d *Domains) sourcesGone(ctx context.Context, ids []string, purged bool) error {
	if purged {
		reg, err := d.RegistryIn(ctx)
		if err != nil {
			return err
		}
		if err := reg.PurgeQuotes(ctx, ids); err != nil {
			return err
		}
	}
	return errors.Join(d.Tests.Erase(ctx, scope.Of(ctx), ids), d.LiveDocs.Gone(ctx, scope.Of(ctx), ids, purged),
		d.Clusters.Gone(ctx, scope.Of(ctx), ids), d.Records.Gone(ctx, scope.Of(ctx), ids),
		d.Taxonomies.Gone(ctx, scope.Of(ctx), ids, purged))
}

// sourcesReturned tells them that deleted sources are there again.
func (d *Domains) sourcesReturned(ctx context.Context, ids []string) error {
	return errors.Join(d.Tests.Returned(ctx, scope.Of(ctx), ids), d.LiveDocs.Returned(ctx, scope.Of(ctx), ids))
}

// testAnswerer asks through the domain of the Ask screen.
type testAnswerer struct{ d *Domains }

// Answer asks a question at its point in time.
func (t testAnswerer) Answer(ctx context.Context, q answertests.Asked) (*answertests.Reply, error) {
	a, err := t.d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	today, err := ask.DayOf(q.Options.GetToday())
	if err != nil {
		return nil, unaskable(ask.Message(err))
	}
	req := ask.Request{Options: optionsOf(q.Options), Today: today,
		Question: q.Text, World: q.AsOf, KnownAt: q.KnownAt, Mode: "rules", Models: q.Models,
		RunID: q.Run, BudgetUSD: q.Budget}
	if q.UseModel {
		req.Mode = "model"
	}
	out, err := a.Ask(store.Live(ctx), req)
	if errors.Is(err, ask.ErrInvalid) || errors.Is(err, search.ErrInvalid) {
		return nil, unaskable(ask.Message(err))
	}
	if err != nil {
		return nil, err
	}
	return replyOf(out), nil
}

// Check refuses options that no question can be asked with.
func (testAnswerer) Check(o *pb.AskOptions) error {
	if o.GetLimits().GetBudgetUsd() != 0 {
		return unaskable("a run has one budget for all its questions, budget_usd beside the options")
	}
	_, err := ask.DayOf(o.GetToday())
	if err := errors.Join(err, optionsOf(o).Check()); err != nil {
		return unaskable(ask.Message(err))
	}
	return nil
}

// optionsOf reads the options of a run as Ask reads those of a question.
func optionsOf(o *pb.AskOptions) ask.Options {
	return ask.OptionsOf(&askv1.AskRequest{Mode: o.GetMode(), Include: o.GetInclude(), Limits: o.GetLimits(),
		Ranking: o.GetRanking()})
}

// unaskable is a refusal of the answer tests.
func unaskable(msg string) error {
	return &invalidQuestion{msg}
}

// invalidQuestion is a question or query that can never be asked as it stands.
type invalidQuestion struct{ msg string }

// Error is the message.
func (e *invalidQuestion) Error() string { return e.msg }

// Unwrap is the kind the answer tests know.
func (e *invalidQuestion) Unwrap() error { return answertests.ErrInvalid }

// replyOf is the part of an answer a test keeps, with every document its citations rest on.
func replyOf(a *ask.Answer) *answertests.Reply {
	r := &answertests.Reply{Answer: &pb.Answer{Text: a.Answer, Status: a.Status, Writer: a.Writer,
		WriterNote: a.WriterNote}, SpendUSD: a.CostUSD}
	for _, c := range a.Citations {
		x := &pb.Citation{Kind: c.Kind, Id: c.ID, Text: c.Text}
		if f := c.CitedFact; f != nil {
			x.Property, x.PropertyId, x.Value = f.Property.Label, f.Property.ID, f.Value
			x.Denied = f.Stance != "" && f.Stance != "asserted"
			if f.Subject != nil {
				x.Subject = f.Subject.Name
			}
		}
		if len(c.Evidence) > 0 {
			x.Quote = c.Evidence[0].Quote
		}
		for _, q := range c.Evidence {
			if q.DocID != "" && !slices.Contains(r.Docs, q.DocID) {
				r.Docs = append(r.Docs, q.DocID)
			}
		}
		r.Answer.Citations = append(r.Answer.Citations, x)
	}
	return r
}

// testQuerier runs queries over the graph at a point in time.
type testQuerier struct{ d *Domains }

// Rows runs a query and returns its distinct rows as text, sorted.
func (t testQuerier) Rows(ctx context.Context, query, asOf, knownAt string) ([]string, error) {
	at, err := bitemporal.PointOf(asOf, knownAt)
	if err != nil {
		return nil, unaskable(err.Error())
	}
	a, err := t.d.SPARQL(store.WithView(ctx, at), query, false)
	if errors.Is(err, sparql.ErrInvalid) {
		return nil, unaskable(sparql.Message(err, 300))
	}
	if err != nil {
		return nil, err
	}
	return answers(a), nil
}

// answers writes the distinct rows of an answer as text, sorted: the values joined by " | ", None for a missing one.
func answers(a *sparql.Answer) []string {
	if a.Ask {
		return []string{map[bool]string{true: "true", false: "false"}[a.Yes]}
	}
	out := make([]string, 0, len(a.Rows))
	for _, row := range a.Rows {
		cells := make([]string, len(row))
		for i, v := range row {
			cells[i] = "None"
			if v != nil {
				cells[i] = *v
			}
		}
		out = append(out, strings.Join(cells, " | "))
	}
	slices.Sort(out)
	return slices.Compact(out)
}
