// The answer tests over the other domains: questions are asked the way the Ask screen asks them, queries run over the
// same graph as POST /temporal/sparql, and answers are graded through the LLM Gateway.

package rest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-core/gen/go/argus/answertests/v1"
	"github.com/gstamatakis95/argus-core/internal/answertests"
	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry/sparql"
	"github.com/gstamatakis95/argus-core/internal/search"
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
	g := &API{D: d}
	d.Tests = &answertests.Service{Home: st, Jobs: d.Jobs, Answerer: testAnswerer{g}, Querier: testQuerier{g},
		Grader: answertests.ModelGrader{Gen: d.Gen, Ready: func(ctx context.Context) bool {
			return kset.LLMOn(ctx, answertests.Step)
		}}}
	d.Extraction.Gone = here(d.Tests.Erase)
	d.Extraction.Returned = here(d.Tests.Returned)
	return nil
}

// here calls something with the scope of the context, or with the default one.
func here(do func(context.Context, scope.Scope, []string) error) func(context.Context, []string) error {
	return func(ctx context.Context, ids []string) error {
		sc, ok := scope.From(ctx)
		if !ok {
			sc = scope.Default
		}
		return do(ctx, sc, ids)
	}
}

// testQuestion is the handler of answertests.question jobs.
func (d *Domains) testQuestion(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	if err := d.Search.Touch(ctx, j.Scope); err != nil {
		return nil, err
	}
	return d.Tests.Handle(ctx, j)
}

// testAnswerer asks through the domain of the Ask screen.
type testAnswerer struct{ g *API }

// Answer asks a question at its point in time.
func (t testAnswerer) Answer(ctx context.Context, q answertests.Asked) (*answertests.Reply, error) {
	a, err := t.g.asker(ctx)
	if err != nil {
		return nil, err
	}
	req := ask.Request{Question: q.Text, World: q.AsOf, KnownAt: q.KnownAt, Mode: "rules", Models: q.Models,
		RunID: q.Run, BudgetUSD: q.Budget}
	if q.UseModel {
		req.Mode = "model"
	}
	out, err := a.Ask(live(ctx), req)
	if errors.Is(err, ask.ErrInvalid) || errors.Is(err, search.ErrInvalid) {
		return nil, unaskable(ask.Message(err))
	}
	if err != nil {
		return nil, err
	}
	return replyOf(out)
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

// asked is the part of an Ask answer that a test keeps.
type asked struct {
	Answer string `json:"answer"`
	Status string `json:"status"`
	Writer any    `json:"writer"`
	Cost   any    `json:"cost_usd"`
	Cites  []struct {
		Kind    string `json:"kind"`
		ID      string `json:"id"`
		Text    string `json:"text"`
		Stance  string `json:"stance"`
		Value   any    `json:"value"`
		Subject struct {
			Name string `json:"name"`
		} `json:"subject"`
		Property struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"property"`
		Object struct {
			Name string `json:"name"`
		} `json:"object"`
		Evidence []struct {
			Quote string `json:"quote"`
			DocID string `json:"doc_id"`
		} `json:"evidence"`
	} `json:"citations"`
}

// replyOf reads an answer of Ask, and collects every document its citations rest on.
func replyOf(out map[string]any) (*answertests.Reply, error) {
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	var a asked
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, err
	}
	r := &answertests.Reply{Answer: &pb.Answer{Text: a.Answer, Status: a.Status}}
	r.Answer.Writer, _ = a.Writer.(string)
	r.SpendUSD, _ = a.Cost.(float64)
	for _, c := range a.Cites {
		x := &pb.Citation{Kind: c.Kind, Id: c.ID, Text: c.Text, Subject: c.Subject.Name, Property: c.Property.Label,
			PropertyId: c.Property.ID, Value: c.Object.Name, Denied: c.Stance != "" && c.Stance != "asserted"}
		if x.Value == "" && c.Value != nil {
			x.Value = str(c.Value)
		}
		for i, e := range c.Evidence {
			if i == 0 {
				x.Quote = e.Quote
			}
			if e.DocID != "" && !slices.Contains(r.Docs, e.DocID) {
				r.Docs = append(r.Docs, e.DocID)
			}
		}
		r.Answer.Citations = append(r.Answer.Citations, x)
	}
	return r, nil
}

// testQuerier runs queries over the graph at a point in time.
type testQuerier struct{ g *API }

// Rows runs a query and returns its distinct rows as text, sorted.
func (t testQuerier) Rows(ctx context.Context, query, asOf, knownAt string) ([]string, error) {
	at, err := bitemporal.PointOf(asOf, knownAt)
	if err != nil {
		return nil, unaskable(err.Error())
	}
	a, err := t.g.ask(store.WithView(ctx, at), query, false)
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
