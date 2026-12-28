// A summary to read at any point in time: the kept one while it is up to date, else one put together on the spot from
// the facts of that point, without a model and without keeping it.

package knowledge

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Said is a summary of an entity, sentence by sentence.
type Said struct {
	EntityID  string
	Name      string
	Kept      bool // it is the kept summary, written by the algorithm of the namespace or by a person
	Sentences []Sentence
}

// Sentence is one sentence of a summary and the facts it rests on.
type Sentence struct {
	Text    string
	FactIDs []string
}

// Say gives the summaries of entities at the context's point, without those that nothing is known about.
func (s *Summaries) Say(ctx context.Context, ids []string) ([]Said, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	c, err := s.context(ctx)
	if err != nil {
		return nil, err
	}
	kept, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	var out []Said
	for _, id := range ids {
		x, err := s.WithMode("template").say(ctx, c, kept[id], id)
		if err != nil {
			return nil, err
		}
		if len(x.Sentences) > 0 {
			out = append(out, x)
		}
	}
	return out, nil
}

// say gives the summary of one entity.
func (s *Summaries) say(ctx context.Context, c *sumContext, kept store.Row, id string) (Said, error) {
	e := c.ents[id]
	if e == nil {
		return Said{}, nil
	}
	name, facts := store.Str(e, "name"), s.facts(id, c)
	out := Said{EntityID: id, Name: name}
	if len(facts) == 0 {
		return out, nil
	}
	if kept != nil && !store.Bool(kept, "stale") && upToDate(store.Str(kept, "source_hash"), facts, name) {
		out.Kept = true
		out.Sentences = sentencesOf(store.List(kept, "sentences"))
		return out, nil
	}
	ent := map[string]any{"name": name, "class": nil}
	if cl, ok := c.o.Class(store.Str(e, "class_id")); ok {
		ent["class"] = cl.Label
	}
	b, err := s.Build(ctx, ent, facts)
	if err != nil {
		return out, err
	}
	for _, x := range b.Sentences {
		out.Sentences = append(out.Sentences, sentencesOf([]any{x})...)
	}
	return out, nil
}

// sentencesOf reads the sentences of a stored or a built summary.
func sentencesOf(list []any) []Sentence {
	var out []Sentence
	for _, x := range list {
		m, _ := x.(map[string]any)
		s := Sentence{Text: loose.String(m["text"])}
		ids, _ := m["fact_ids"].([]any)
		for _, id := range ids {
			s.FactIDs = append(s.FactIDs, loose.String(id))
		}
		if s.Text != "" {
			out = append(out, s)
		}
	}
	return out
}
