// What reads the documents of an evaluation: the rules, which cost nothing, or a model.

package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// ErrNoDatabase is returned when an evaluation needs Postgres and no URL was given.
var ErrNoDatabase = errors.New("this evaluation needs a database")

// ErrModelOff is returned when a model run was asked for and the settings turn model calls off.
var ErrModelOff = errors.New("the settings turn model calls for extraction off (llm.off)")

// Rules makes the rules backend.
func Rules() extraction.Backend { return extraction.NewHeuristic() }

// Model is the model backend with every sample it draws named in the context of the request, as replay wants it. The
// backend itself keeps fresh runs, readings and votes apart only in its own cache, and sends the same request for each.
type Model struct {
	*extraction.Model
	salt string
	view int
}

// Again is the backend with counters of its own, and with fresh answers for a new salt.
func (m *Model) Again(salt string) extraction.Backend {
	return m.over(m.Model.Again(salt), m.salt+salt, m.view)
}

// ForView is the backend for one reading of the corpus.
func (m *Model) ForView(i int) extraction.Backend {
	return m.over(m.Model.ForView(i), m.salt, i)
}

// over is a variant of the backend with its samples named.
func (m *Model) over(be extraction.Backend, salt string, view int) extraction.Backend {
	x, ok := be.(*extraction.Model)
	if !ok {
		return be
	}
	return &Model{Model: x, salt: salt, view: view}
}

// vote names the sample of one of several votes. The first is the run's own.
func (m *Model) vote(ctx context.Context, i int) context.Context {
	if i == 0 {
		return replay.WithSample(ctx, m.salt)
	}
	return replay.WithSample(ctx, fmt.Sprintf("%s#s%d", m.salt, i))
}

// Extract reads a chunk, for the reading this backend is for.
func (m *Model) Extract(ctx context.Context, ch extraction.Chunk, s *extraction.SchemaView, doc map[string]any) (
	*extraction.Extraction, error) {
	name := m.salt
	if m.view > 0 {
		name = fmt.Sprintf("%s#v%d", name, m.view)
	}
	return m.Model.Extract(replay.WithSample(ctx, name), ch, s, doc)
}

// Define writes a definition.
func (m *Model) Define(ctx context.Context, c extraction.ConceptCard, usages []string) (string, error) {
	return m.Model.Define(m.vote(ctx, 0), c, usages)
}

// SameConcept compares two concepts.
func (m *Model) SameConcept(ctx context.Context, a, b extraction.ConceptCard) (string, float64, error) {
	return m.Model.SameConcept(m.vote(ctx, 0), a, b)
}

// ChooseParent picks a parent class.
func (m *Model) ChooseParent(ctx context.Context, c extraction.ConceptCard, among []extraction.ConceptCard) (int,
	float64, error) {
	return m.Model.ChooseParent(m.vote(ctx, 0), c, among)
}

// Repair picks the property that says what a fact's sentence says.
func (m *Model) Repair(ctx context.Context, f *extraction.RawFact, options []string) (int, error) {
	return m.Model.Repair(m.vote(ctx, 0), f, options)
}

// Verify checks a fact against its span.
func (m *Model) Verify(ctx context.Context, f *extraction.RawFact, span string) (bool, float64, error) {
	return m.Model.Verify(m.vote(ctx, 0), f, span)
}

// ClusterEntities groups names of one entity.
func (m *Model) ClusterEntities(ctx context.Context, names []string) ([][]int, error) {
	return m.Model.ClusterEntities(m.vote(ctx, 0), names)
}

// JudgeEntailment grades a fact against its evidence.
func (m *Model) JudgeEntailment(ctx context.Context, f *extraction.RawFact, evidence string) (bool, string, error) {
	return m.Model.JudgeEntailment(m.vote(ctx, 0), f, evidence)
}

// CanonTypes consolidates the type words, one vote of several.
func (m *Model) CanonTypes(ctx context.Context, ws []extraction.TypeWord, sample int) (map[string]extraction.TypeCanon,
	error) {
	return m.Model.CanonTypes(m.vote(ctx, sample), ws, sample)
}

// CanonPredicates consolidates the predicate wordings, one vote of several.
func (m *Model) CanonPredicates(ctx context.Context, ps []extraction.PredWording, sample int) (
	map[string]extraction.PredCanon, error) {
	return m.Model.CanonPredicates(m.vote(ctx, sample), ps, sample)
}

// ProposeParents proposes a hierarchy, one vote of several.
func (m *Model) ProposeParents(ctx context.Context, types []string, sample int) (map[string][]string, error) {
	return m.Model.ProposeParents(m.vote(ctx, sample), types, sample)
}

// ModelBackend is the model backend as the service configures it, over a generator, with a spend cap.
func ModelBackend(ctx context.Context, gen port.Generator, budget float64) (*Model, error) {
	s := &extraction.Service{Gen: gen}
	be, err := s.Backend(ctx, &extraction.RunParams{Backend: "model", BudgetUSD: budget}, "evals")
	if err != nil {
		return nil, err
	}
	m, ok := be.(*extraction.Model)
	if !ok {
		return nil, ErrModelOff
	}
	return &Model{Model: m}, nil
}

// Plain re-reads a result through JSON, so that it has the shapes of a decoded file.
func Plain(res any) (M, error) {
	b, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	var out M
	return out, json.Unmarshal(b, &out)
}
