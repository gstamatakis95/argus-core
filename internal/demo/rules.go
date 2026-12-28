// The rules of the demo: one that is live and has run for what the graph holds, and a draft to try.

package demo

import (
	"context"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
)

// rules writes two rules on the property that leads from most things to another, when the graph has one.
func (d seeder) rules(ctx context.Context) error {
	r, err := d.Rules.For(ctx, scope.Of(ctx))
	if err != nil {
		return err
	}
	c, err := r.Catalog(ctx)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(c.Properties, func(p flow.Property) bool {
		return p.Value == flow.ThingValue && !p.Many && p.Domain != ""
	})
	if at < 0 {
		return nil
	}
	p := c.Properties[at]
	note := flow.Form{Name: "note-changes", Title: "Note each new value of " + p.ID,
		Summary: "Writes a line to the log of the server.", Kinds: []string{flow.Added, flow.Replaced, flow.Corrected},
		Class: p.Domain, Property: p.ID, Steps: []flow.FormStep{{Name: "note", Tool: "log:1.0.0@default",
			With: map[string]any{"text": `${ "\(.subject.name) now has \(.after.value.name)" }`}}}}
	dig := flow.Form{Name: "look-into-conflicts", Title: "Let a model look at a conflict",
		Summary: "A source says something else than the graph.", Kinds: []string{flow.Disputed},
		Steps: []flow.FormStep{{Name: "look", Tool: "ask-model:1.0.0@default", Keep: "answer",
			With: map[string]any{"question": "Do these two values really conflict?", "data": "${ . }"}}}}
	for _, f := range []flow.Form{note, dig} {
		src, err := flow.WriteForm(f)
		if err != nil {
			return err
		}
		if _, err := r.Save(ctx, "demo", "", src, time.Time{}); err != nil {
			return err
		}
	}
	_, n, err := r.Publish(ctx, "demo", note.Name, rules.Publishing{Now: true})
	d.o.Log("rules: 2, one of them live, started %d times", n)
	return err
}
