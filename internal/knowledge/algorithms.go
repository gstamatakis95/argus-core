// The stages of knowledge upkeep whose algorithms can be swapped: which entities are one thing (resolution), which
// fact ended another (contradiction), which facts say the same (dedupe) and how a summary is written (summaries). An
// algorithm only decides. Writing the decision down, with its versions, review items and undo, is the same shared code
// for all of them, so a new one cannot break the history. Each is chosen by name (package algo).

package knowledge

import (
	"context"
	"errors"
	"slices"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Matcher finds entities that are one thing. Candidates scores the pairs worth a look, best first. Decision says what
// to do with one of them: merge, suggest or skip. Direction picks which of two entities is merged into the other.
type Matcher interface {
	Candidates(ctx context.Context) ([]*Candidate, error)
	Decision(c *Candidate) string
	Direction(ctx context.Context, a, b store.Row) (source, target store.Row, err error)
}

// matcherInput is what a matcher is built from. Without AutoMerge it may only suggest.
type matcherInput struct {
	Knowledge *Knowledge
	AutoMerge bool
}

// matchers are the algorithms of entity resolution.
var matchers = algo.NewStage[matcherInput, Matcher]("resolution", "weighted")

// verdict is what a contradiction judge says about two facts: whether the newer one ended the older, how sure it is,
// the wording that decided and how many model calls it took.
type verdict struct {
	Ended      bool
	Confidence float64
	Wording    string
	ModelCalls int
}

// contradictor judges whether a newer fact ended an older one of the same subject and property.
type contradictor interface {
	Judge(ctx context.Context, newer, older FactCard) (verdict, error)
}

// modelInput is what an algorithm that may ask a model is built from. Judge is nil when no model may be called.
type modelInput struct {
	Judge  Judge
	Models *commonv1.Models
}

// contradictors are the algorithms of the contradiction pass.
var contradictors = algo.NewStage[modelInput, contradictor]("contradiction", "rules")

// grouper finds the facts that say the same. It is given the live facts of one subject, property and status, and
// returns the groups to fold, the surviving fact first.
type grouper interface {
	Group(facts []store.Row) [][]store.Row
}

// groupers are the algorithms that find duplicate facts.
var groupers = algo.NewStage[struct{}, grouper]("dedupe", "near")

// Written is a drafted summary and how many model calls it took.
type Written struct {
	Sentences  []Drafted
	ModelCalls int
}

// Writer drafts the summary of an entity from its facts. Sentences that cite no fact are dropped afterwards. Name is
// recorded as the summary's author.
type Writer interface {
	Name() string
	Write(ctx context.Context, entity map[string]any, facts []*SumFact) (Written, error)
}

// writers are the algorithms that write summaries.
var writers = algo.NewStage[modelInput, Writer]("summaries", "template")

// modelContradictionParams are the parameters of the model contradiction judge.
type modelContradictionParams struct {
	MinConfidence float64 `json:"min_confidence"`
}

// nearParams are the parameters of the near-duplicate grouper: whether one typo is forgiven, and in values of at
// least how many letters.
type nearParams struct {
	Typos     bool `json:"typos"`
	MinLength int  `json:"min_length"`
}

// defaultNearParams forgives one typo in values of eight letters and more.
func defaultNearParams() nearParams { return nearParams{Typos: true, MinLength: 8} }

// init registers the algorithms of this package.
func init() {
	algo.Register(matchers, "weighted", "Scores pairs by their names, the facts and the company they share. Merges "+
		"the strong ones and suggests the rest.", defaultResParams(),
		func(in matcherInput, p ResParams) (Matcher, error) {
			p.AutoMerge = in.AutoMerge
			return in.Knowledge.NewResolver(p), nil
		})
	algo.Register(contradictors, "rules", "Looks for wording such as \"moved from\" or \"no longer uses\". Calls no "+
		"model.", struct{}{}, func(modelInput, struct{}) (contradictor, error) { return wordingJudge{}, nil })
	algo.Register(contradictors, "model", "Asks a language model when the wording hints at a change and the rules "+
		"cannot tell.", modelContradictionParams{MinConfidence: 0.7},
		func(in modelInput, p modelContradictionParams) (contradictor, error) {
			return modelJudge{in: in, p: p}, nil
		})
	algo.Register(groupers, "near", "Same entity, number or text, apart from case, punctuation and one typo.",
		defaultNearParams(), func(_ struct{}, p nearParams) (grouper, error) { return p, nil })
	algo.Register(writers, "template", "Puts the facts into fixed sentences. Calls no model.", struct{}{},
		func(modelInput, struct{}) (Writer, error) { return templateWriter{}, nil })
	algo.Register(writers, "model", "Has a language model write the sentences, each citing its facts.", struct{}{},
		func(in modelInput, _ struct{}) (Writer, error) { return modelWriter{in: in}, nil })
}

// choice is the algorithm of a pass that may ask a model: the one the settings name, else the one the pass's mode
// means. plain takes the place of the model one when no model may be called.
func (k *Knowledge) choice(ctx context.Context, stage, mode, step, plain string) algo.Spec {
	spec := kset.Algorithm(ctx, stage)
	off := k.judge == nil
	if spec.Name == "" && mode == "off" {
		return algo.Spec{Name: plain}
	}
	if spec.Name == "" {
		spec.Name = mode
	} else {
		off = off || !kset.LLMOn(ctx, step)
	}
	if spec.Name == "model" && off {
		return algo.Spec{Name: plain}
	}
	return spec
}

// Matcher is the entity matcher the settings choose.
func (k *Knowledge) Matcher(ctx context.Context) (Matcher, error) {
	return matchers.Build(matcherInput{Knowledge: k, AutoMerge: k.modesFor(ctx).Resolution == "auto"},
		kset.Algorithm(ctx, matchers.Name()), nil)
}

// Resolve runs entity resolution with the chosen matcher: it merges the strong pairs, suggests the rest and returns
// what it did.
func (k *Knowledge) Resolve(ctx context.Context) (_ map[string]int, err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "resolve")
	defer func() { done(err) }()
	m, err := k.Matcher(ctx)
	if err != nil {
		return nil, err
	}
	return k.resolve(ctx, m, "resolution")
}

// resolve acts on a matcher's decisions. It merges in rounds: a merge changes what is known about the survivor, so the
// other pairs of both entities wait until the matcher has looked at the merged graph again. Otherwise two entities
// that must stay apart could meet in a third one. What is left when nothing more merges is suggested. A pair a person
// took apart is not merged again, and a pair already asked about is not asked about twice.
func (k *Knowledge) resolve(ctx context.Context, m Matcher, author string) (map[string]int, error) {
	stats := map[string]int{}
	for {
		cands, err := m.Candidates(ctx)
		if err != nil {
			return nil, err
		}
		known, undone, err := k.settledPairs(ctx)
		if err != nil {
			return nil, err
		}
		rows, err := k.rows(ctx, Entities, expr.Eq("status", "active"))
		if err != nil {
			return nil, err
		}
		ents := map[string]store.Row{}
		for _, e := range rows {
			ents[store.Str(e, "id")] = e
		}
		cands = slices.DeleteFunc(cands, func(ev *Candidate) bool { return ents[ev.A] == nil || ents[ev.B] == nil })
		n, err := k.mergeRound(ctx, m, cands, ents, undone, author)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return stats, k.suggestRest(ctx, m, cands, ents, known, stats)
		}
		stats["merged"] += n
	}
}

// mergeRound merges the strong pairs whose entities no earlier merge of the round touched, and returns how many.
// A pair that somebody else merged or rejected in the meantime is passed over.
func (k *Knowledge) mergeRound(ctx context.Context, m Matcher, cands []*Candidate, ents map[string]store.Row,
	undone map[[2]string]bool, author string) (int, error) {
	n, touched := 0, map[string]bool{}
	for _, ev := range cands {
		if touched[ev.A] || touched[ev.B] || undone[pairKey(ev.A, ev.B)] || m.Decision(ev) != "merge" {
			continue
		}
		src, dst, err := m.Direction(ctx, ents[ev.A], ents[ev.B])
		if err != nil {
			return 0, err
		}
		id, err := k.merge(ctx, store.Str(src, "id"), store.Str(dst, "id"), "agent", author, ev)
		if errors.Is(err, fault.ErrInvalid) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if id != "" {
			touched[ev.A], touched[ev.B] = true, true
			n++
		}
	}
	return n, nil
}

// suggestRest asks a person about the pairs that were not merged and not skipped.
func (k *Knowledge) suggestRest(ctx context.Context, m Matcher, cands []*Candidate, ents map[string]store.Row,
	known map[[2]string]bool, stats map[string]int) error {
	for _, ev := range cands {
		if known[pairKey(ev.A, ev.B)] || m.Decision(ev) == "skip" {
			continue
		}
		if err := k.suggestPair(ctx, ev, ents); err != nil {
			return err
		}
		stats["suggested"]++
	}
	return nil
}

// wordingJudge is the rules algorithm of the contradiction pass.
type wordingJudge struct{}

// Judge looks for wording that says the older value ended.
func (wordingJudge) Judge(_ context.Context, newer, older FactCard) (verdict, error) {
	v, conf, wording := ruleContradicts(newer, older)
	return verdict{Ended: v == "contradicts", Confidence: conf, Wording: wording}, nil
}

// modelJudge is the model algorithm of the contradiction pass.
type modelJudge struct {
	in modelInput
	p  modelContradictionParams
}

// Judge asks the rules first, and the model about pairs whose wording signals a change.
func (j modelJudge) Judge(ctx context.Context, newer, older FactCard) (verdict, error) {
	v, err := wordingJudge{}.Judge(ctx, newer, older)
	if err != nil || v.Ended || j.in.Judge == nil {
		return v, err
	}
	cue := false
	for _, q := range newer.Quotes {
		cue = cue || anyCue.MatchString(q)
	}
	if !cue {
		return v, nil
	}
	answer, conf, err := j.in.Judge.Contradicts(ctx, j.in.Models, newer, older)
	if err != nil {
		return verdict{ModelCalls: 1}, err
	}
	v = verdict{Confidence: conf, ModelCalls: 1}
	if answer == "contradicts" && conf >= j.p.MinConfidence {
		v.Ended, v.Wording = true, "model"
	}
	return v, nil
}

// templateWriter is the template algorithm of the summaries.
type templateWriter struct{}

// Name is the author recorded on template summaries.
func (templateWriter) Name() string { return "template" }

// Write puts the facts into fixed sentences.
func (templateWriter) Write(_ context.Context, entity map[string]any, facts []*SumFact) (Written, error) {
	return Written{Sentences: compose(loose.Show(entity["name"]), facts)}, nil
}

// modelWriter is the model algorithm of the summaries.
type modelWriter struct{ in modelInput }

// Name is the model that wrote the summary, or the template when no model may be called.
func (w modelWriter) Name() string {
	if w.in.Judge == nil {
		return templateWriter{}.Name()
	}
	return w.in.Judge.Name()
}

// Write asks the model for the sentences, and falls back to the template when it returns none.
func (w modelWriter) Write(ctx context.Context, entity map[string]any, facts []*SumFact) (Written, error) {
	if w.in.Judge == nil {
		return templateWriter{}.Write(ctx, entity, facts)
	}
	out, err := w.in.Judge.Summarize(ctx, w.in.Models, entity, slim(facts))
	if err != nil {
		return Written{}, err
	}
	if len(out) == 0 {
		out = compose(loose.Show(entity["name"]), facts)
	}
	return Written{Sentences: out, ModelCalls: 1}, nil
}
