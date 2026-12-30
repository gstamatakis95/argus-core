// Questions before facts: a model first writes down the questions that a text answers, with the answers, and then reads
// the facts with that list in hand. What is said in passing gets a line of its own before anything is left out.

package extraction

import (
	"cmp"
	"context"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// oneLine is a text without line breaks, so that it cannot read like a part of the prompt.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// questionsPart is the part of the message with the questions that a chunk answers. It is empty when the step is off or
// the model gave none, and the facts are then read as ever.
func (b *Model) questionsPart(ctx context.Context, ch Chunk, docCtx map[string]any) (string, error) {
	if !b.cfg.Questions || !settings.LLMOn(ctx, "questions") {
		return "", nil
	}
	data, err := b.call(ctx, "questions", stepPrompt(ctx, "questions").System,
		prompts.Fill("extraction/questions_message", "title", gstr(docCtx, "title"), "source", ch.SourceType,
			"date", cmp.Or(gstr(docCtx, "date"), "unknown"), "text", ch.Text), 0, objSchema(map[string]any{
			"questions": tArray(objSchema(map[string]any{"question": tString, "answer": tString}))}))
	if err != nil {
		return "", err
	}
	var lines []string
	for _, q := range glist(data, "questions") {
		ask, answer := oneLine(gstr(q, "question")), oneLine(gstr(q, "answer"))
		if ask != "" && answer != "" {
			lines = append(lines, "- "+ask+" "+answer)
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	return "\n" + prompts.Fill("extraction/answers", "answers", strings.Join(lines, "\n")), nil
}
