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

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// longestAnswer is the most tokens the model may use, its thinking included.
const longestAnswer = 6000

// recipe is the search recipe ask retrieves with.
func (r *run) recipe() string {
	if r.req.Recipe != "" {
		return r.req.Recipe
	}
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

// writes tells whether a model words this answer in one go: it is asked for, and there is one.
func (r *run) writes() bool {
	return !r.req.Reflect && r.wantsModel() && r.a.Gen != nil && kset.LLMOn(r.ctx, "answer")
}

// answerSchema is the structured output of the model writer.
func answerSchema() *structpb.Struct {
	st, _ := structpb.NewStruct(map[string]any{"type": "object", "additionalProperties": false,
		"required": []any{"statements", "enough", "look_for"},
		"properties": map[string]any{"statements": map[string]any{"type": "array", "items": map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"text", "sources", "absent"},
			"properties": map[string]any{"text": map[string]any{"type": "string"},
				"absent":  map[string]any{"type": "boolean"},
				"sources": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}}}},
			"enough":   map[string]any{"type": "boolean"},
			"look_for": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}})
	return st
}

// told puts the statements a model gave into the draft, each with the numbers of its sources behind it. One that names
// no source and does not say that something is absent is left out. When no statement is left, the draft keeps all of
// them, so that the model can be shown what it wrote.
func (d *draft) told(statements []*structpb.Value) {
	var kept, all []Statement
	for _, v := range statements {
		f := v.GetStructValue().GetFields()
		text, nums := takeMarks(f["text"].GetStringValue())
		if text == "" {
			continue
		}
		for _, n := range f["sources"].GetListValue().GetValues() {
			nums = append(nums, int(n.GetNumberValue()))
		}
		x, absent := Statement{Text: text, Sources: unique(nums)}, f["absent"].GetBoolValue()
		all = append(all, x)
		if absent || len(nums) > 0 {
			kept = append(kept, x)
			d.absent = d.absent || absent
		}
	}
	d.partly = len(kept) < len(all)
	if len(kept) == 0 {
		kept = all
	}
	var out strings.Builder
	for i, x := range kept {
		out.WriteString(x.inText(i > 0))
	}
	d.text = out.String()
}

// draft is what the model wrote.
type draft struct {
	text    string
	enough  bool
	absent  bool // a statement says that nothing in the sources speaks for something, which needs no source
	partly  bool // a statement without a source was left out
	lookFor []string
	model   string
}

// rounds is how often the model may write an answer: a second time when it asked for more and more was found.
const rounds = 2

// whyRules says why no model writes: none is set up, or the settings turn it off.
func (r *run) whyRules() string {
	if why := kset.WhyOff(r.ctx, "answer"); why != "" && r.a.Gen != nil {
		return why
	}
	return "No model is configured."
}

// rewrite replaces the rules answer with one that a model wrote from the same facts and from what a search
// finds for the whole question, if it keeps to them. Passages can also answer what no fact does.
func (r *run) rewrite(out *Answer) {
	if !r.writes() {
		out.WriterNote = r.whyRules() + " This answer was written by rules."
		return
	}
	before, reads := r.cites, r.reads()
	r.cites = before.withoutPassages()
	ruled := len(r.cites.list)
	e := r.newEvidence(r.writerEvidence())
	if reads {
		if err := r.widen(e, r.q); err != nil {
			slog.WarnContext(r.ctx, "the search for an answer failed, it is written from what there is", "error", err)
		}
	}
	d, note := draft{}, "Nothing on record fits the question as asked, so this answer was written by rules."
	if out.Status == statusAnswered || len(r.cites.list) > ruled {
		d, note = r.drafts(out, e)
	}
	d, text, used, ok := r.keepToSources(out, e, d, ruled)
	if !ok {
		out.WriterNote, r.cites = note, before
		if d.model != "" && d.text == "" && !d.enough && len(r.u.Properties) == 0 {
			r.unanswered(out, d.model)
		}
		return
	}
	out.Answer, out.Citations, out.Writer, out.Model = text, used, writerModel, d.model
	r.cites.list, out.Status, out.Notes = used, statusAnswered, basic.OrEmpty(r.unread)
	if !d.enough || d.partly || len(used) == 0 {
		out.Status = statusPartial
	}
}

// unanswered says that no source answers the question. A model read them all and found none that does, and the rules
// did not understand what was asked, so the facts they listed are only about the same thing.
func (r *run) unanswered(out *Answer, model string) {
	out.Answer, out.Status, out.Writer, out.Model = "Nothing on record answers this question.", statusNone,
		writerModel, model
	out.WriterNote, out.Citations, out.Notes = "", []Citation{}, basic.OrEmpty(r.unread)
	out.Compare, out.More = nil, nil
	r.cites.list = nil
}

// drafts asks the model for an answer, and again when it asked for more, more was found, and the token budget allows
// it. The note says why there is no answer, should the draft not do.
func (r *run) drafts(out *Answer, e *evidence) (draft, string) {
	var last draft
	for i := 1; ; i++ {
		d, err := r.a.draft(r.ctx, out, r.req, writerInput(out, e.told()))
		switch {
		case errors.Is(err, errSmallBudget) && i > 1:
			return last, unfit
		case errors.Is(err, errSmallBudget):
			return d, "The token budget is too small for a model, so this answer was written by rules."
		case err != nil:
			return d, fmt.Sprintf("The model could not be used (%s), so this answer was written by rules.",
				clip(err.Error(), 140))
		}
		if d.text == "" && last.text != "" {
			return last, unfit
		}
		if d.enough || i == rounds || !r.reads() || !r.searchMore(e, d.lookFor) {
			return d, unfit
		}
		last = d
	}
}

// unfit says why the text of a model is not shown.
const unfit = "The model's answer did not keep to the numbered facts, so the rules answer is shown instead."

// errSmallBudget is returned when too few tokens are left for an answer.
var errSmallBudget = errors.New("the token budget is used up")

// writerEvidence is how many tokens of sources the model is given, 0 for no limit. A token budget has to hold the
// prompt and the answer too.
func (r *run) writerEvidence() int {
	if r.req.Tokens == 0 {
		return r.req.EvidenceTokens
	}
	left := max(1, r.req.Tokens-agentloop.Tokens(StepPrompt(r.ctx, "answer").System+r.q)-agentloop.AnswerRoom)
	return min(left, basic.LimitOr(r.req.EvidenceTokens, left))
}

// keepToSources returns the wording of a draft with the sources it cites. A model whose draft names none, or some it
// was not given, is asked once more.
func (r *run) keepToSources(out *Answer, e *evidence, d draft, ruled int) (draft, string, []Citation, bool) {
	text, used, ok := e.cited(d.text, ruled, d.absent)
	if ok || d.text == "" {
		return d, text, used, ok
	}
	again, err := r.a.draft(r.ctx, out, r.req, writerInput(out, e.told())+"\n\n"+prompts.Fill("ask/cite_again",
		"answer", d.text))
	if err != nil {
		return d, "", nil, false
	}
	text, used, ok = e.cited(again.text, ruled, again.absent)
	return again, text, used, ok
}

// StepPrompt is the prompt of a model step of this package, with what people say about it.
func StepPrompt(ctx context.Context, step string) guidance.Prompt {
	switch step {
	case "answer":
		return guidance.Prompt{System: guidance.Add(ctx, prompts.Fill("ask/answer", "answers",
			guidance.Standard(ctx, guidance.Answers)), guidance.Answers), Message: prompts.Form("ask/answer_message")}
	case reflectStep:
		return guidance.Prompt{System: reflectSystem(ctx, guidance.Answers),
			Message: prompts.Form("ask/reflect_message")}
	case documentStep:
		return guidance.Prompt{System: documentSystem(ctx), Message: prompts.Form("ask/document_message")}
	}
	return guidance.Prompt{}
}

// draft asks the model for an answer once, with what writerInput wrote.
func (a *Asker) draft(ctx context.Context, out *Answer, q Request, input string) (draft, error) {
	spec := llmgateway.Resolve(ctx, "answer", q.Models)
	sc, _ := scope.From(ctx)
	system, budget := StepPrompt(ctx, "answer").System, q.BudgetUSD
	if q.RunID == "" {
		budget = 0
	}
	room, ok := agentloop.Room(q.Tokens, out.InputTokens+out.OutputTokens+agentloop.Tokens(system+input),
		longestAnswer)
	if !ok {
		return draft{}, errSmallBudget
	}
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "answer",
		RunId: q.RunID, BudgetUsd: budget,
		Scope: &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}}, Model: spec, System: system,
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{
			{Part: &gatewayv1.ContentPart_Text{Text: input}}}}},
		OutputSchema: answerSchema(), MaxTokens: room}
	resp, err := a.Gen.Generate(ctx, req)
	if err != nil {
		return draft{}, err
	}
	u := resp.GetUsage()
	out.CostUSD += u.GetCostUsd()
	out.Rounds++
	out.InputTokens += int(u.GetInputTokens() + u.GetCacheReadTokens() + u.GetCacheWriteTokens())
	out.OutputTokens += int(u.GetOutputTokens())
	fields := resp.GetStructured().GetFields()
	statements := fields["statements"].GetListValue().GetValues()
	d := draft{enough: true, model: orStr(resp.GetModel(), spec.GetModel())}
	d.told(statements)
	if e, set := fields["enough"]; set {
		d.enough = e.GetBoolValue()
	}
	for _, x := range fields["look_for"].GetListValue().GetValues() {
		d.lookFor = append(d.lookFor, x.GetStringValue())
	}
	return d, nil
}

// writerInput is the question, its scope and the numbered sources.
func writerInput(out *Answer, rows string) string {
	it := out.Interpretation
	scopeLine := fmt.Sprintf("world: %s; knowledge: %s", it.Valid.Label, it.Known.Label)
	return prompts.Fill("ask/answer_message", "question", out.Question, "today", nice(out.today), "scope", scopeLine,
		"status", out.Status, "sources", rows)
}

// factRow is one numbered fact for the model writer. A denied fact that has a sentence is told by it alone: it
// holds the "not" already, and a mark beside it would read as a denial of the denial.
func factRow(c Citation) string {
	end := "and still holds"
	if c.ValidTo != "" {
		end = "until " + nice(string(c.ValidTo))
	}
	span := fmt.Sprintf("held from %s %s", orStr(begun(c), "an unknown start"), end)
	if c.sourceDay {
		span = fmt.Sprintf("said on %s, no source says since when, %s", nice(string(c.ValidFrom)), end)
	}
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
	told := ""
	if c.sentence != "" {
		told = "\n    " + c.sentence
	}
	if c.sentence != "" && c.Stance == "negated" {
		return fmt.Sprintf("[%d] %s | %s%s%s\n    quotes: %s", c.N, subject, span, tag, told,
			orStr(strings.Join(quotes, " / "), "none"))
	}
	return fmt.Sprintf("[%d] %s | %s | %s | %s%s%s\n    quotes: %s", c.N, subject, c.Property.Label, c.Value, span, tag,
		told, orStr(strings.Join(quotes, " / "), "none"))
}

// begun is the day a fact began, with the words of its source when they were counted from the day it speaks from. A
// week or a month stands for its first day, and the words tell that it was not that very day.
func begun(c Citation) string {
	from := nice(string(c.ValidFrom))
	if from != "" && knowledge.SpokenStart(c.timeSaid, string(c.ValidFrom)) != "" {
		from += fmt.Sprintf(" (told as “%s”)", c.timeSaid)
	}
	return from
}

// noteRow is a fact as a note under the passage it was read from: the sentence first, then how it was read. The day is
// only given when the source states one, since the day of the passage stands above.
func noteRow(c Citation) string {
	subject, when := "?", ""
	if c.Subject != nil {
		subject = c.Subject.Name
	}
	if !c.sourceDay && c.ValidFrom != "" {
		when = " | from " + begun(c)
	}
	tag := ""
	if tags := factTags(c); len(tags) > 0 {
		tag = " | " + strings.Join(tags, ", ")
	}
	if c.sentence != "" {
		return fmt.Sprintf("    [%d] read from it: %s “%s”%s%s", c.N, c.sentence, c.Evidence[0].Quote, when, tag)
	}
	return fmt.Sprintf("    [%d] read from it: “%s” as %s | %s | %s%s%s", c.N, c.Evidence[0].Quote, subject,
		c.Property.Label, c.Value, when, tag)
}

// stanceTags tell a model that a source does not state the fact.
var stanceTags = map[string]string{
	"negated":      "denied, the source says that this is not so",
	"hypothetical": "a plan or a possibility when it was said, its quote tells how firm",
	"requested":    "asked for, no source says that it was done",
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
	if t := stanceTags[c.Stance]; t != "" && (c.Stance != "negated" || c.sentence == "") {
		tags = append(tags, t)
	}
	if c.State == "pending" && !c.unusual {
		tags = append(tags, "held for review")
	}
	if reviewed(c.Review) {
		tags = append(tags, "reviewed by a person: "+strings.ToLower(c.Review))
	}
	return tags
}
