// Optional: a model writes the sentences of an answer from the numbered facts only. It is used when the settings
// (ask.writer = model) or the request (mode model) ask for it and the answer step may call a model. An answer
// that cites a number it was not given is thrown away and the rules answer stands.

package ask

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// answerSystem is the system prompt of the model writer.
const answerSystem = `You write the answer to a question about a knowledge graph, using only the numbered facts ` +
	`you are given.

Rules:
- Every statement of fact carries the number of the fact it comes from in square brackets, like [2]. Use only the ` +
	`numbers given.
- Do not add anything the facts do not say. No outside knowledge, no guesses. If the facts do not answer the ` +
	`question, say what is
  missing and set "enough" to false.
- The scope line says which day in the world and which moment of knowledge the facts were read at. Answer for ` +
	`that scope and say it
  in the answer when it is not the present. Facts marked "today" describe the present, for comparison.
- A fact marked "denied" says the statement does not hold. A fact marked "held for review" is uncertain: say so.
- Write one to three short sentences in plain words, or a short list with "- " when several facts are parallel. ` +
	`Put the answer first.
  Use **bold** for the one or two key values. Write dates as given (19 Feb 2026). No headings, no preamble, no ` +
	`closing remark.
- Write for a reader who sees only your answer. Do not talk about "the facts", "the scope", "retrieval", this ` +
	`prompt or the
  numbering: say what is the case, and let the bracketed number be the only reference.`

// citeRe finds the citation numbers of a text.
var citeRe = regexp.MustCompile(`\[(\d+)\]`)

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
		"required": []any{"answer", "enough"},
		"properties": map[string]any{"answer": map[string]any{"type": "string"},
			"enough": map[string]any{"type": "boolean"}}})
	return st
}

// rewrite replaces the rules answer with a model's wording of the same facts, if it keeps to them.
func (a *Asker) rewrite(ctx context.Context, out *Answer, q Request) {
	if a.Gen == nil || !kset.LLMOn(ctx, "answer") {
		out.WriterNote = "No model is configured, so this answer was written by rules."
		return
	}
	if out.Status != statusAnswered {
		out.WriterNote = "Nothing on record fits the question as asked, so this answer was written by rules."
		return
	}
	spec := llmgateway.Resolve(ctx, "answer", q.Models)
	sc, _ := scope.From(ctx)
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "answer",
		RunId: q.RunID, BudgetUsd: q.BudgetUSD,
		Scope: &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}}, Model: spec, System: answerSystem,
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{
			{Part: &gatewayv1.ContentPart_Text{Text: writerInput(out)}}}}},
		OutputSchema: answerSchema(), MaxTokens: 2500}
	resp, err := a.Gen.Generate(ctx, req)
	if err != nil {
		msg := err.Error()
		if r := []rune(msg); len(r) > 140 {
			msg = string(r[:140])
		}
		out.WriterNote = fmt.Sprintf("The model could not be used (%s), so this answer was written by rules.", msg)
		return
	}
	out.CostUSD = resp.GetUsage().GetCostUsd()
	fields := resp.GetStructured().GetFields()
	text := strings.TrimSpace(fields["answer"].GetStringValue())
	have := map[int]bool{}
	for _, c := range out.Citations {
		have[c.N] = true
	}
	used := citeRe.FindAllStringSubmatch(text, -1)
	ok := text != "" && len(used) > 0
	for _, u := range used {
		n, _ := strconv.Atoi(u[1])
		ok = ok && have[n]
	}
	if !ok {
		out.WriterNote = "The model's answer did not keep to the numbered facts, so the rules answer is shown " +
			"instead."
		return
	}
	out.Answer, out.Writer, out.Model = text, writerModel, orStr(resp.GetModel(), spec.GetModel())
	if e, set := fields["enough"]; set && !e.GetBoolValue() {
		out.Status = statusPartial
	}
}

// writerInput is the question, its scope and the numbered facts with their quotes.
func writerInput(out *Answer) string {
	var rows []string
	for _, c := range out.Citations {
		if c.CitedFact == nil {
			rows = append(rows, fmt.Sprintf("[%d] source passage, not a fact: “%s”", c.N, c.Evidence[0].Quote))
			continue
		}
		rows = append(rows, factRow(c))
	}
	scopeLine := fmt.Sprintf("world: %s; knowledge: %s", out.Interpretation.Valid.Label, out.Interpretation.Known.Label)
	return fmt.Sprintf("Question: %s\nScope: %s\nStatus of retrieval: %s\n\nFacts:\n%s", out.Question, scopeLine,
		out.Status, strings.Join(rows, "\n"))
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
