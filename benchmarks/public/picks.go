// What a prompt shows for a text, checked without a model. The shortlist is good when the relations of the right answer
// are among the ones that it describes in full, and solved examples are good when they use the relations that the text
// needs. Both are compared with choosing blindly. The texts are the sentences of Text2KGBench and the abstracts of
// Re-DocRED, and texts are compared by words, as argus does without an embedding model.

package public

import (
	"context"
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// shortlists are the lengths of the shortlist that are tried, and shownExamples how many examples are shown.
var shortlists = []int{5, 10, 20, 40}

const shownExamples = 6

// share is a running mean.
type share struct{ sum, n float64 }

// add counts one more value.
func (s *share) add(v float64) { s.sum, s.n = s.sum+v, s.n+1 }

// mean is the mean so far.
func (s *share) mean() float64 { return basic.Round(metrics.Div(s.sum, s.n), 4) }

// covered is the share of the wanted things that are there.
func covered(want, there map[string]bool) float64 {
	n := 0
	for w := range want {
		if there[w] {
			n++
		}
	}
	return metrics.Div(float64(n), float64(len(want)))
}

// listing measures the shortlist of one schema.
type listing struct {
	near  *extraction.Nearest
	ids   []string
	found []share
	blind []share
}

// newListing prepares the relations of a schema as the reader compares them.
func newListing(ctx context.Context, s *Schema) *listing {
	labels := map[string]string{}
	for _, c := range s.Classes {
		labels[c.ID] = c.Label
	}
	v, l := &extraction.SchemaView{}, &listing{found: make([]share, len(shortlists)),
		blind: make([]share, len(shortlists))}
	for _, r := range s.Relations {
		v.Properties = append(v.Properties, extraction.SchemaProperty{Label: r.Label, Definition: r.Definition,
			Aliases: r.Aliases, Domain: labels[orRoot(r.Domain, s.Root)], Range: labels[orRoot(r.Range, s.Root)]})
		l.ids = append(l.ids, r.ID)
	}
	l.near = extraction.NewNearest(ctx, nil, extraction.PropertyTexts(v))
	return l
}

// text measures one text with the relations of its right answer.
func (l *listing) text(ctx context.Context, text string, want map[string]bool) {
	if len(want) == 0 {
		return
	}
	order := l.near.Order(ctx, text)
	for i, n := range shortlists {
		top := map[string]bool{}
		for _, at := range order[:min(n, len(order))] {
			top[l.ids[at]] = true
		}
		l.found[i].add(covered(want, top))
		l.blind[i].add(min(1, metrics.Div(float64(n), float64(len(l.ids)))))
	}
}

// result is what was measured, by the length of the shortlist.
func (l *listing) result() M {
	out := M{"relations": len(l.ids), "texts": int(l.found[0].n)}
	for i, n := range shortlists {
		out[fmt.Sprintf("top_%d", n)] = M{"found": l.found[i].mean(), "blind": l.blind[i].mean()}
	}
	return out
}

// relationsIn are the relations of some examples.
func relationsIn(all []extraction.Solved) map[string]bool {
	out := map[string]bool{}
	for _, ex := range all {
		for _, f := range ex.Facts {
			out[textutil.NormLabel(f.Predicate)] = true
		}
	}
	return out
}

// runPicks measures the shortlist and the examples on both sets. It asks no backend.
func runPicks(ctx context.Context, _ *pipeline.Env, _ pipeline.BackendFactory, o Options) (M, error) {
	parts, err := LoadText2KG(ctx, o.Split, o.N, o.Seed)
	if err != nil {
		return nil, err
	}
	per, similar, blind, sentences := M{}, &share{}, &share{}, 0
	for _, part := range parts {
		s, b, err := pickedExamples(ctx, part, o.Seed)
		if err != nil {
			return nil, err
		}
		per[part.Ontology] = M{"similar": s, "blind": b}
		sentences += len(part.Gold)
		similar.add(s)
		blind.add(b)
	}
	sch, err := ReDocREDSchema(ctx)
	if err != nil {
		return nil, err
	}
	docs, gold, err := LoadReDocRED(ctx, o.Split, 4*o.N, o.Seed, false)
	if err != nil {
		return nil, err
	}
	l := newListing(ctx, sch)
	for i, d := range docs {
		want := map[string]bool{}
		for _, t := range gold[i].Triples {
			want[t.R] = true
		}
		l.text(ctx, d.Text, want)
	}
	list := l.result()
	head := M{"sentences": sentences, "examples_similar": similar.mean(), "examples_blind": blind.mean(),
		"shortlist": list}
	o.Log(fmt.Sprintf("    %d similar examples show %v of the relations, %d blind ones %v", shownExamples,
		head["examples_similar"], shownExamples, head["examples_blind"]))
	o.Log(fmt.Sprintf("    shortlist of %d relations: %v", len(l.ids), list))
	return M{"scores": M{"examples": per, "shortlist": list}, "headline": head}, nil
}

// pickedExamples is the share of a sentence's relations that its examples show, with similar ones and with blind ones.
func pickedExamples(ctx context.Context, part Text2KGPart, seed int) (float64, float64, error) {
	pool, err := Text2KGExamples(ctx, part)
	if err != nil {
		return 0, 0, err
	}
	texts := make([]string, len(pool))
	for i, ex := range pool {
		texts[i] = ex.Text
	}
	near := extraction.NewNearest(ctx, nil, texts)
	var similar, blind share
	for _, g := range part.Gold {
		want := map[string]bool{}
		for _, t := range g.Triples {
			want[textutil.NormLabel(t[1])] = true
		}
		if len(want) == 0 {
			continue
		}
		similar.add(covered(want, relationsIn(extraction.Similar(ctx, near, pool, g.ID, g.Sent, shownExamples))))
		blind.add(covered(want, relationsIn(StableSample(pool, shownExamples, seed, func(x extraction.Solved) string {
			return g.ID + x.Doc
		}))))
	}
	return similar.mean(), blind.mean(), nil
}
