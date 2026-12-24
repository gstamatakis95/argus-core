// Optional: a model writes the answer from numbered sources only. It is used when the settings (ask.writer = model)
// or the request (mode model) ask for it and the answer step may call a model. An answer that cites a number it was
// not given is thrown away and the rules answer stands.

package ask

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// answerSystem is the system prompt of the model writer.
const answerSystem = `You answer a question from numbered sources and nothing else. A source is a fact from a ` +
	`knowledge graph, with the time it held and the quotes behind it, or a passage of a document, with its date.

Rules:
- Every statement carries the number of the source it comes from in square brackets, like [2]. Use only the ` +
	`numbers given.
- Read all sources before you answer. The answer may have to be put together from several of them, and sources that ` +
	`do not help are to be ignored.
- You may conclude what the sources clearly imply. Do not add outside knowledge that changes the answer, and do not ` +
	`guess. If the sources do not answer the question, say what is missing and set "enough" to false.
- A passage speaks from its own date. Work out words such as "yesterday", "last week" or "next month" from that ` +
	`date, and give the resulting day, month or year.
- When sources disagree, the later one counts, unless the question is about an earlier time.
- The scope line says which day in the world and which moment of knowledge the facts were read at. Answer for ` +
	`that scope, and say it when it is not the present. Facts marked "today" describe the present, for comparison.
- A fact marked "denied" says the statement does not hold. A fact marked "held for review" is uncertain: say so.
- Put the answer first, as specific as the sources allow: names, numbers, dates, and every item when a list is ` +
	`asked for. Then stop. One to three short sentences in plain words, or a short list with "- ". Use **bold** for ` +
	`the one or two key values. No headings, no preamble, no closing remark.
- Write for a reader who sees only your answer. Do not talk about sources, facts, passages, the scope or this ` +
	`prompt: say what is the case, and let the bracketed number be the only reference.`

// longestAnswer is the most tokens the model may use, its thinking included.
const longestAnswer = 6000

// citeRe finds the citation numbers of a text.
var citeRe = regexp.MustCompile(`\[(\d+)\]`)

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
		"required": []any{"answer", "enough"},
		"properties": map[string]any{"answer": map[string]any{"type": "string"},
			"enough": map[string]any{"type": "boolean"}}})
	return st
}

// write has a model answer from the facts the rules picked and from what a search finds for the whole question. The
// rules answer stands when the model has nothing to go by, fails, or cites what it was not given.
func (r *run) write(out *Answer) error {
	reads := r.reads()
	if !reads && len(r.cites.list) == 0 {
		return nil
	}
	if !r.writes() {
		out.WriterNote = "No model is configured, so this answer was written by rules."
		return nil
	}
	if r.status == statusNone && r.shown {
		r.cites = &cites{}
	}
	ruled := len(r.cites.list)
	e := r.newEvidence(r.writerEvidence())
	if reads {
		if err := r.widen(e); err != nil {
			return err
		}
	}
	if len(r.cites.list) == 0 || !reads && out.Status != statusAnswered {
		out.WriterNote = "Nothing on record fits the question as asked, so this answer was written by rules."
		return nil
	}
	used := r.a.rewrite(r.ctx, out, r.req, writerInput(out, e), len(r.cites.list))
	if used == nil {
		out.Stats.TookMS = r.took()
		return nil
	}
	r.cites.list = slices.DeleteFunc(r.cites.list, func(c Citation) bool { return c.N > ruled && !used[c.N] })
	stats, err := r.stats()
	out.Citations, out.Stats = r.cites.list, stats
	return err
}

// writerEvidence is how many tokens of sources the model is given, 0 for no limit. A token budget has to hold the
// prompt and the answer too.
func (r *run) writerEvidence() int {
	if r.req.Tokens == 0 {
		return r.req.EvidenceTokens
	}
	left := max(1, r.req.Tokens-agentloop.Tokens(answerSystem+r.q)-agentloop.AnswerRoom)
	return min(left, atMost(r.req.EvidenceTokens, left))
}

// rewrite replaces the rules answer with the one a model writes from the numbered sources, and returns the numbers it
// cites. It returns nil, and leaves the answer, when the model does not keep to them.
func (a *Asker) rewrite(ctx context.Context, out *Answer, q Request, input string, sources int) map[int]bool {
	spec := llmgateway.Resolve(ctx, "answer", q.Models)
	sc, _ := scope.From(ctx)
	room, ok := agentloop.Room(q.Tokens, agentloop.Tokens(answerSystem+input), longestAnswer)
	if !ok {
		out.WriterNote = "The token budget is too small for a model, so this answer was written by rules."
		return nil
	}
	budget := q.BudgetUSD
	if q.RunID == "" {
		budget = 0
	}
	req := &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: "answer",
		RunId: q.RunID, BudgetUsd: budget,
		Scope: &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}}, Model: spec, System: answerSystem,
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{
			{Part: &gatewayv1.ContentPart_Text{Text: input}}}}},
		OutputSchema: answerSchema(), MaxTokens: room}
	resp, err := a.Gen.Generate(ctx, req)
	if err != nil {
		msg := err.Error()
		if r := []rune(msg); len(r) > 140 {
			msg = string(r[:140])
		}
		out.WriterNote = fmt.Sprintf("The model could not be used (%s), so this answer was written by rules.", msg)
		return nil
	}
	u := resp.GetUsage()
	out.CostUSD, out.Rounds, out.OutputTokens = u.GetCostUsd(), 1, int(u.GetOutputTokens())
	out.InputTokens = int(u.GetInputTokens() + u.GetCacheReadTokens() + u.GetCacheWriteTokens())
	fields := resp.GetStructured().GetFields()
	text := strings.TrimSpace(fields["answer"].GetStringValue())
	used := map[int]bool{}
	for _, u := range citeRe.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.Atoi(u[1])
		used[n] = true
		if n < 1 || n > sources {
			text = ""
			break
		}
	}
	if text == "" || len(used) == 0 {
		out.WriterNote = "The model's answer did not keep to the numbered sources, so the rules answer is shown " +
			"instead."
		return nil
	}
	out.Answer, out.Writer, out.Model = text, writerModel, orStr(resp.GetModel(), spec.GetModel())
	if e, set := fields["enough"]; !set || e.GetBoolValue() {
		out.Status = statusAnswered
	} else if out.Status == statusAnswered {
		out.Status = statusPartial
	}
	return used
}

// writerInput is the question, its scope and the numbered sources: facts with their quotes, and passages.
func writerInput(out *Answer, e *evidence) string {
	scopeLine := fmt.Sprintf("world: %s; knowledge: %s", out.Interpretation.Valid.Label, out.Interpretation.Known.Label)
	return fmt.Sprintf("Question: %s\nScope: %s\n\nSources:\n%s", out.Question, scopeLine, e.rows())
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
