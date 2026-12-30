// The shortlist of properties: an ontology with many properties is shown by name only, and each passage gets the full
// descriptions of the few that are closest to it. The model still picks, and may use any of the others.

package extraction

import (
	"context"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// once holds a ranking that is made when it is first needed.
type once struct {
	mu   sync.Mutex
	near *Nearest
}

// get makes the ranking the first time.
func (o *once) get(mk func() *Nearest) *Nearest {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.near == nil {
		o.near = mk()
	}
	return o.near
}

// nearView holds the rankings that belong to a view of the ontology.
type nearView struct{ solved, properties once }

// short tells whether a view has more properties than are shown in full.
func (b *Model) short(s *SchemaView) bool {
	return b.cfg.Relations > 0 && len(s.Properties) > b.cfg.Relations
}

// nearest ranks texts with the embedding model of the scope. Without one, or when it is not there, words decide.
func (b *Model) nearest(ctx context.Context, texts []string) *Nearest {
	if b.cfg.Meaning == nil {
		return NewNearest(ctx, nil, texts)
	}
	emb, err := b.cfg.Meaning(ctx, b.cfg.RunID, b.cfg.BudgetUSD)
	if err != nil {
		emb = nil
	}
	near := NewNearest(ctx, emb, texts)
	if err != nil || emb != nil {
		near.missed = b.rankedByWords
	}
	return near
}

// rankedByWords counts a text for which words stood in for the embedding model.
func (b *Model) rankedByWords() {
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	b.st.byWords++
}

// PropertyTexts are the properties of a view as they are compared with a passage: every name and what they mean.
func PropertyTexts(s *SchemaView) []string {
	out := make([]string, len(s.Properties))
	for i, p := range s.Properties {
		out[i] = strings.Join(append([]string{p.Label, p.Definition, p.Domain, p.Range}, p.Aliases...), " ")
	}
	return out
}

// shortlistPart is the part of the message with the properties closest to a chunk, empty when all are shown in full.
func (b *Model) shortlistPart(ctx context.Context, ch Chunk, s *SchemaView) string {
	if !b.short(s) {
		return ""
	}
	near := s.near.properties.get(func() *Nearest { return b.nearest(ctx, PropertyTexts(s)) })
	order := near.Order(ctx, ch.Text)
	var lines []string
	for _, i := range order[:min(b.cfg.Relations, len(order))] {
		lines = append(lines, propLine(s.Properties[i]))
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n" + prompts.Fill("extraction/shortlist", "properties", strings.Join(lines, "\n"))
}

// briefLine is a property by its name and its ends.
func briefLine(p SchemaProperty) string {
	return "- " + p.Label + " (" + p.Domain + " -> " + p.Range + ")"
}
