// Optional: a model writes the sentences of an answer from the numbered facts only. It is used when the settings
// (ask.writer = model) or the request (mode model) ask for it and the answer step may call a model. An answer
// that cites a number it was not given is thrown away and the rules answer stands.

package ask

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/guidance"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
	"github.com/gstamatakis95/argus-core/prompts"
)

// longestAnswer is the most tokens the model may use, its thinking included.
const longestAnswer = 6000

// recipe is the search recipe ask retrieves with.
func (r *run) recipe() string {
	if v := kset.Effective(r.ctx).GetAsk().GetRecipe(); v != "" {
		return v
	}
	return "ask"
}

// wantsModel tells whether a model should write this answer: asked for by the request or the settings.
func (r *run) wantsModel() bool {
	switch r.req.Mode {
	case "model", "claude":
		return true
	case "rules":
		return false
	}
	return kset.Effective(r.ctx).GetAsk().GetWriter() == "model"
}

// answerSchema is the structured output of the model writer.
func answerSchema() *structpb.Struct {
	st, _ := structpb.NewStruct(map[string]any{"type": "object", "additionalProperties": false,
		"required": []any{"answer", "enough", "look_for"},
		"properties": map[string]any{"answer": map[string]any{"type": "string"},
			"enough":   map[string]any{"type": "boolean"},
			"look_for": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}})
	return st
}

// draft is what the model wrote.
type draft struct {
	text    string
	enough  bool
	lookFor []string
	model   string
}

// rounds is how often the model may write an answer: a second time when it asked for more and more was found.
const rounds = 2

// rewrite replaces the rules answer with one that a model wrote from the same facts and from what a search
// finds for the whole question, if it keeps to them. Passages can also answer what no fact does.
func (r *run) rewrite(out *Answer) {
	ctx, q := r.ctx, r.req
	if r.a.Gen == nil || !kset.LLMOn(ctx, "answer") {
		out.WriterNote = "No model is configured, so this answer was written by rules."
		return
	}
	src, reads := r.newSources(out.Citations), r.reads()
	if reads {
		if err := errors.Join(src.facts(r.q), src.find(r.q)); err != nil {
			slog.WarnContext(ctx, "the search for an answer failed, it is written from what there is", "error", err)
		}
	}
	if out.Status != statusAnswered && len(src.list) == src.ruled {
		out.WriterNote = "Nothing on record fits the question as asked, so this answer was written by rules."
		return
	}
	var d draft
	for i := 1; ; i++ {
		var err error
		if d, err = r.a.draft(ctx, out, q, writerInput(out, src.list)); err != nil {
			msg := []rune(err.Error())
			out.WriterNote = fmt.Sprintf("The model could not be used (%s), so this answer was written by rules.",
				string(msg[:min(140, len(msg))]))
			return
		}
		if d.enough || i == rounds || !reads || !src.more(d.lookFor) {
			break
		}
	}
	d, text, used, ok := r.keepToSources(out, src, d)
	if !ok {
		out.WriterNote = "The model's answer did not keep to the numbered facts, so the rules answer is shown " +
			"instead."
		return
	}
	out.Answer, out.Citations, out.Writer, out.Model = text, used, writerModel, d.model
	r.cites.list, out.Status, out.Notes = used, statusAnswered, []string{}
	if !d.enough {
		out.Status = statusPartial
	}
}

// keepToSources returns the wording of a draft with the sources it cites. A model whose draft names none, or some it
// was not given, is asked once more.
func (r *run) keepToSources(out *Answer, src *sources, d draft) (draft, string, []Citation, bool) {
	text, used, ok := src.cited(d.text)
	if ok || d.text == "" {
		return d, text, used, ok
	}
	again, err := r.a.draft(r.ctx, out, r.req, writerInput(out, src.list)+"\n\n"+prompts.Fill("ask/cite_again",
		"answer", d.text))
	if err != nil {
		return d, "", nil, false
	}
	text, used, ok = src.cited(again.text)
	return again, text, used, ok
}

// StepPrompt is the prompt of a model step of this package, with what people say about it.
func StepPrompt(ctx context.Context, step string) guidance.Prompt {
	if step != "answer" {
		return guidance.Prompt{}
	}
	return guidance.Prompt{System: guidance.Add(ctx, prompts.Fill("ask/answer", "answers",
		guidance.Standard(ctx, guidance.Answers)), guidance.Answers), Message: prompts.Form("ask/answer_message")}
}

// draft asks the model for an answer once, with what writerInput wrote.
func (a *Asker) draft(ctx context.Context, out *Answer, q Request, input string) (draft, error) {
	spec := llmgateway.Resolve(ctx, "answer", q.Models)
	sc, _ := scope.From(ctx)
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "answer",
		RunId: q.RunID, BudgetUsd: q.BudgetUSD,
		Scope: &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}}, Model: spec,
		System: StepPrompt(ctx, "answer").System,
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{
			{Part: &gatewayv1.ContentPart_Text{Text: input}}}}},
		OutputSchema: answerSchema(), MaxTokens: longestAnswer}
	resp, err := a.Gen.Generate(ctx, req)
	if err != nil {
		return draft{}, err
	}
	out.CostUSD += resp.GetUsage().GetCostUsd()
	fields := resp.GetStructured().GetFields()
	d := draft{text: strings.TrimSpace(fields["answer"].GetStringValue()), enough: true,
		model: orStr(resp.GetModel(), spec.GetModel())}
	if e, set := fields["enough"]; set {
		d.enough = e.GetBoolValue()
	}
	for _, x := range fields["look_for"].GetListValue().GetValues() {
		d.lookFor = append(d.lookFor, x.GetStringValue())
	}
	return d, nil
}

// writerInput is the question, its scope and the numbered sources.
func writerInput(out *Answer, from []Citation) string {
	rows := make([]string, len(from))
	for i, c := range from {
		if c.CitedFact == nil {
			rows[i] = passageRow(c)
		} else {
			rows[i] = factRow(c)
		}
	}
	it := out.Interpretation
	scopeLine := fmt.Sprintf("world: %s; knowledge: %s", it.Valid.Label, it.Known.Label)
	return prompts.Fill("ask/answer_message", "question", out.Question, "today", nice(out.today), "scope", scopeLine,
		"status", out.Status, "sources", strings.Join(rows, "\n"))
}

// factRow is one numbered fact for the model writer.
func factRow(c Citation) string {
	end := "and still holds"
	if c.ValidTo != "" {
		end = "until " + nice(string(c.ValidTo))
	}
	span := fmt.Sprintf("held from %s %s", orStr(nice(string(c.ValidFrom)), "an unknown start"), end)
	var quotes []string
	for _, q := range c.Evidence[:min(2, len(c.Evidence))] {
		quotes = append(quotes, fmt.Sprintf("“%s” (%s)", q.Quote, string(q.DocTitle)))
	}
	subject := "?"
	if c.Subject != nil {
		subject = c.Subject.Name
	}
	tag := ""
	if tags := factTags(c); len(tags) > 0 {
		tag = " | " + strings.Join(tags, ", ")
	}
	return fmt.Sprintf("[%d] %s | %s | %s | %s%s\n    quotes: %s", c.N, subject, c.Property.Label, c.Value, span, tag,
		orStr(strings.Join(quotes, " / "), "none"))
}

// factTags says what the writer must know about a fact beyond its words.
func factTags(c Citation) []string {
	var tags []string
	if c.Role == "today" {
		tags = append(tags, "today")
	}
	if c.Role == "context" {
		tags = append(tags, "nearest on record, outside the scope asked")
	}
	if c.Stance == "negated" {
		tags = append(tags, "denied")
	}
	if c.State == "pending" {
		tags = append(tags, "held for review")
	}
	if reviewed(c.Review) {
		tags = append(tags, "reviewed by a person: "+strings.ToLower(c.Review))
	}
	return tags
}
