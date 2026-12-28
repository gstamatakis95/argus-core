// What follows about one individual that no source says itself, each with the facts it rests on. Ask shows it as
// evidence of its own kind.

package reasoner

import (
	"cmp"
	"context"
	"slices"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

// Derived is something that follows about an individual and that nothing states.
type Derived struct {
	Subject  string
	Relation string
	Object   string
	Text     string
	Reason   string   // the last step of the proof in plain words
	FactIDs  []string // the facts of the graph it rests on
}

// ErrTooMuch is the error when more follows from the statements around an entity than the reasoner takes on.
var ErrTooMuch = engine.ErrTooMuch

// factPrefix marks the statements a view reads from the facts of the graph.
const factPrefix = "fact:"

// statedRule is the rule of a proof whose conclusion a statement says itself.
const statedRule = "stated"

// Derived lists up to limit things that follow about an entity of the graph at a point, relations before kinds. What
// rests on the ontology alone, and what is stated, is left out. It is empty for an entity nobody knows.
func (s *Service) Derived(ctx context.Context, sc scope.Scope, entity string, at *commonv1.TimePoint, limit int) (
	[]Derived, error) {
	v, err := s.open(ctx, sc, at)
	if err != nil {
		return nil, err
	}
	id, err := v.around(ctx, entity)
	if err != nil || id == "" {
		return nil, err
	}
	b, err := v.base()
	if err != nil {
		return nil, err
	}
	var facts []engine.Fact
	for f := range b.Model.Facts() {
		if !f.Every && f.Relation != engine.SameAs && (f.Subject == id || f.Object == id) {
			facts = append(facts, f)
		}
	}
	engine.Sort(facts)
	slices.SortStableFunc(facts, func(a, b engine.Fact) int {
		return cmp.Compare(kindRank(a), kindRank(b))
	})
	var out []Derived
	for _, f := range facts {
		if len(out) == limit {
			break
		}
		if d, ok := v.derived(b, f); ok {
			out = append(out, d)
		}
	}
	return out, nil
}

// kindRank puts relations before memberships of a class.
func kindRank(f engine.Fact) int {
	if f.Relation == engine.InstanceOf {
		return 1
	}
	return 0
}

// derived proves a fact again to learn what it rests on. It is not ok when something states the fact, or when no fact
// of the graph is behind it.
func (v *view) derived(b *engine.Base, f engine.Fact) (Derived, bool) {
	st := engine.Linked(f.Subject, f.Relation, f.Object)
	if f.Relation == engine.InstanceOf {
		st = engine.Typed(f.Subject, engine.Named(f.Object))
	}
	got, err := b.Ask(st)
	if err != nil || got.Truth != reasonerv1.Truth_TRUTH_YES || got.Proof == nil || got.Proof.Rule == statedRule {
		return Derived{}, false
	}
	d := Derived{Subject: f.Subject, Relation: f.Relation, Object: f.Object, Text: v.names.say(engine.FactWords(f)),
		Reason: engine.Reason(got.Proof.Rule)}
	for _, i := range got.Proof.Leaves() {
		if id, ok := strings.CutPrefix(v.sts[i].GetId(), factPrefix); ok {
			d.FactIDs = append(d.FactIDs, id)
		}
	}
	return d, len(d.FactIDs) > 0
}
