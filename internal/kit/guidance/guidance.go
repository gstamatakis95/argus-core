// Package guidance puts what people tell the models, in their own words, into the prompts. The words are settings
// (argus.settings.v1.Guidance), so they come from the deployment, the tenant, the namespace or one request. Each part
// of the work has a standard text, a file in prompts/guidance, that people add to or replace. The rules that keep
// answers true and readable for the code are not part of it and always hold.
package guidance

import (
	"context"
	"slices"
	"strings"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Part is one part of the work that people can guide.
type Part struct {
	Name     string // its field in Guidance
	Title    string
	Does     string
	Example  string
	Steps    []string // the model steps that read it. A part without any is not offered to people
	standard func() string
	in       func(*settingsv1.Guidance) **settingsv1.Guide
}

// The parts.
var (
	About = &Part{Name: "about", Title: "What this is about",
		Does:    "What the namespace is for, who you are, and words that only you use. Every step is told.",
		Example: "We sell booking software to hotels. A “property” is always a hotel, never a feature.",
		in:      func(g *settingsv1.Guidance) **settingsv1.Guide { return &g.About }}
	Facts = &Part{Name: "facts", Title: "Facts",
		Does:     "What to look for in documents, and what to leave out.",
		Example:  "Always note prices, discounts and deadlines. Leave out greetings and travel plans.",
		Steps:    []string{"extract", "questions", "repair"},
		standard: func() string { return prompts.Text("guidance/facts") },
		in:       func(g *settingsv1.Guidance) **settingsv1.Guide { return &g.Facts }}
	Entities = &Part{Name: "entities", Title: "Entities",
		Does:     "What counts as a thing of its own, how to name and type it, and which names mean the same.",
		Example:  "Name people by first and last name. “HQ” and “the main office” are the same place.",
		Steps:    []string{"extract", "cluster"},
		standard: func() string { return prompts.Text("guidance/entities") },
		in:       func(g *settingsv1.Guidance) **settingsv1.Guide { return &g.Entities }}
	Ontology = &Part{Name: "ontology", Title: "Ontology",
		Does:    "How fine the classes and properties should be, and how they are named.",
		Example: "Keep it small, about 20 classes. Use the words of our price list.",
		Steps: []string{"canon_types", "canon_preds", "define", "same_concept", "choose_parent", "taxonomy",
			"curate"},
		standard: func() string { return prompts.Text("guidance/ontology") },
		in:       func(g *settingsv1.Guidance) **settingsv1.Guide { return &g.Ontology }}
	Changes = &Part{Name: "changes", Title: "Changes",
		Does:     "When a newer fact ends an older one.",
		Example:  "An offer never ends the price in a contract. Only a signed change does.",
		Steps:    []string{"contradict"},
		standard: func() string { return prompts.Text("guidance/changes") },
		in:       func(g *settingsv1.Guidance) **settingsv1.Guide { return &g.Changes }}
	Summaries = &Part{Name: "summaries", Title: "Summaries",
		Does:     "How the summary of an entity reads.",
		Example:  "Start with the contract and its end date. Leave out contact details.",
		Steps:    []string{"summarize"},
		standard: func() string { return prompts.Text("guidance/summaries") },
		in:       func(g *settingsv1.Guidance) **settingsv1.Guide { return &g.Summaries }}
	Answers = &Part{Name: "answers", Title: "Answers",
		Does:     "How questions are answered. Whoever asks can also set it for one question.",
		Example:  "Answer in Greek. Always name the customer's plan.",
		Steps:    []string{"answer", "reflect"},
		standard: func() string { return prompts.Text("guidance/answers") },
		in:       func(g *settingsv1.Guidance) **settingsv1.Guide { return &g.Answers }}
	Documents = &Part{Name: "documents", Title: "Live Documents",
		Does:     "How documents that argus writes and keeps current should read.",
		Example:  "Write for the sales team. Open points come first.",
		Steps:    []string{"document"},
		standard: func() string { return prompts.Text("guidance/documents") },
		in:       func(g *settingsv1.Guidance) **settingsv1.Guide { return &g.Documents }}
)

// all are the parts in the order people see them.
var all = []*Part{About, Facts, Entities, Ontology, Changes, Summaries, Answers, Documents}

// Parts lists the parts that some step reads. About is read by all of these steps.
func Parts() []Part {
	var out []Part
	var steps []string
	for _, p := range all[1:] {
		if len(p.Steps) == 0 {
			continue
		}
		out = append(out, *p)
		for _, s := range p.Steps {
			if !slices.Contains(steps, s) {
				steps = append(steps, s)
			}
		}
	}
	about := *About
	about.Steps = steps
	return append([]Part{about}, out...)
}

// Of is the guide for the part in some guidance, nil when there is none.
func (p Part) Of(g *settingsv1.Guidance) *settingsv1.Guide {
	if g == nil {
		return nil
	}
	return *p.in(g)
}

// Put sets the guide for the part in some guidance, and removes it with nil.
func (p Part) Put(g *settingsv1.Guidance, to *settingsv1.Guide) { *p.in(g) = to }

// Standard is the standard text of the part for people to read, without the marks and line breaks it has in a prompt.
func (p Part) Standard() string {
	if p.standard == nil {
		return ""
	}
	return strings.NewReplacer("\n  ", " ", "\n- ", "\n").Replace(strings.TrimPrefix(p.standard(), "- "))
}

// Standard is the standard text of a part for the place it has in a prompt. It is empty where people replaced it.
func Standard(ctx context.Context, p *Part) string {
	if p.standard == nil || p.Of(kset.Effective(ctx).GetGuidance()).GetReplace() {
		return ""
	}
	return p.standard()
}

// Prompt is what a model is sent for one step.
type Prompt struct {
	System  string // the instructions with what people say, exactly as they are sent
	Message string // the prompt of the message, with its placeholders. A step fills in the data
}

// Said lists what people say about the namespace and then about the parts, without those they say nothing about.
func Said(ctx context.Context, parts ...*Part) []string {
	g := kset.Effective(ctx).GetGuidance()
	var own []string
	for _, p := range append([]*Part{About}, parts...) {
		if t := strings.TrimSpace(p.Of(g).GetText()); t != "" {
			own = append(own, t)
		}
	}
	return own
}

// Reading lists the parts that a step reads, without About, which every step reads.
func Reading(step string) []*Part {
	return slices.DeleteFunc(slices.Clone(all[1:]), func(p *Part) bool { return !slices.Contains(p.Steps, step) })
}

// Add puts what people say about the parts after a system prompt, with what they say about the namespace first. The
// prompt stays as it is when they say nothing.
func Add(ctx context.Context, system string, parts ...*Part) string {
	own := Said(ctx, parts...)
	if len(own) == 0 {
		return system
	}
	return system + "\n\n" + prompts.Fill("guidance/own", "guidance", strings.Join(own, "\n\n"))
}

// ForAnswer returns a context in which a question is answered with a guide of its own, on top of the namespace's.
func ForAnswer(ctx context.Context, g *settingsv1.Guide) context.Context {
	if g == nil {
		return ctx
	}
	return kset.WithOverrides(ctx, OfAnswer(g))
}

// OfAnswer is a guide for answers as settings, to check it or to layer it.
func OfAnswer(g *settingsv1.Guide) *settingsv1.Settings {
	return &settingsv1.Settings{Guidance: &settingsv1.Guidance{Answers: g}}
}
