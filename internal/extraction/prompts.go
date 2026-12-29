// The instructions of the steps that a model does here, with what people say put in. The calls and the preview for
// people use the same functions, so people see what a model is sent.

package extraction

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// stepPrompt is the prompt of a step that people guide, but for extract, which also shows the ontology.
func stepPrompt(ctx context.Context, step string) guidance.Prompt {
	var p guidance.Prompt
	part := guidance.Ontology
	switch step {
	case "canon_types":
		p.System = prompts.Fill("extraction/canon_types", "ontology", guidance.Standard(ctx, guidance.Ontology))
		p.Message = prompts.Form("extraction/canon_types_message")
	case "canon_preds":
		p.System, p.Message = prompts.Text("extraction/canon_preds"), prompts.Form("extraction/canon_preds_message")
	case "define":
		p.System, p.Message = prompts.Text("extraction/define"), prompts.Form("extraction/define_message")
	case "same_concept":
		p.System, p.Message = prompts.Text("extraction/same_concept"), prompts.Form("extraction/same_concept_message")
	case "choose_parent":
		p.System, p.Message = prompts.Text("extraction/choose_parent"), prompts.Form("extraction/choose_parent_message")
	case "taxonomy":
		p.System, p.Message = prompts.Text("extraction/taxonomy"), prompts.Form("extraction/taxonomy_message")
	case "graft":
		p.System, p.Message = prompts.Text("extraction/graft"), prompts.Form("extraction/graft_message")
	case "questions":
		p.System, p.Message = prompts.Text("extraction/questions"), prompts.Form("extraction/questions_message")
		part = guidance.Facts
	case "repair":
		p.System, p.Message = prompts.Text("extraction/repair"), prompts.Form("extraction/repair_message")
		part = guidance.Facts
	case "curate":
		p.System, p.Message = prompts.Text("extraction/curate"), prompts.Form("extraction/curate_message")
	case "cluster":
		p.System, p.Message = prompts.Text("extraction/cluster"), prompts.Form("extraction/cluster_message")
		part = guidance.Entities
	default:
		return p
	}
	p.System = guidance.Add(ctx, p.System, part)
	return p
}

// standardLines is the standard text of a part as lines of the extraction prompt, none where people replaced it.
func standardLines(ctx context.Context, p *guidance.Part) string {
	if t := guidance.Standard(ctx, p); t != "" {
		return t + "\n"
	}
	return ""
}

// extractSystem is the instructions for reading a text against an ontology. With timed it also reads when a fact held,
// and with brief the properties are only named.
func extractSystem(ctx context.Context, s *SchemaView, timed, brief bool) string {
	mode, tr := prompts.Text("extraction/open"), ""
	if s.Closed {
		mode = prompts.Text("extraction/closed")
	}
	if timed {
		tr = prompts.Text("extraction/time") + "\n"
	}
	system := prompts.Fill("extraction/extract", "facts", standardLines(ctx, guidance.Facts), "entities",
		standardLines(ctx, guidance.Entities), "time", tr, "mode", mode, "schema", schemaText(s, brief))
	return guidance.Add(ctx, system, guidance.Facts, guidance.Entities)
}

// Prompt shows the prompt of a step in the context's scope. That of extract holds the ontology as it is now, the way
// a text is read once there is one.
func (s *Service) Prompt(ctx context.Context, step string) (guidance.Prompt, error) {
	if step != "extract" {
		return stepPrompt(ctx, step), nil
	}
	b, err := s.bind(ctx, nil)
	if err != nil {
		return guidance.Prompt{}, err
	}
	o, err := b.reg.Ontology(ctx, "")
	if err != nil {
		return guidance.Prompt{}, err
	}
	view, err := SchemaViewOf(ctx, o, b.k.Review(), len(o.ActiveClasses()) > 0, nil)
	if err != nil {
		return guidance.Prompt{}, err
	}
	timed := kset.Effective(ctx).GetExtraction().GetReadValidTime()
	be, err := s.Backend(ctx, nil, "")
	if err != nil {
		return guidance.Prompt{}, err
	}
	brief := false
	if m, ok := be.(*Model); ok {
		timed, brief = m.cfg.ValidTime, m.short(view)
	}
	return guidance.Prompt{System: extractSystem(ctx, view, timed, brief),
		Message: prompts.Form("extraction/extract_message")}, nil
}
