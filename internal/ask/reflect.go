// Reflect: a model that searches several times before it answers. It runs only when a question asks for it. The rules
// answer first, and what they found, with one look at every kind of source, is what the model starts from. Then it
// searches with the tools of reflect_tools.go, round by round, and ends with statements that are each marked as stated,
// concluded or missing and name their sources. An answer that names a source it was not given is sent back, and when no
// valid answer comes the rules answer stands.

package ask

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	reflectStep     = "reflect"
	reflectFacts    = 20
	reflectPassages = 8
	reflectTokens   = 24000
	reflectRounds   = 6
	evidenceShare   = 3 // the part of a token budget that is spent on sources, since every round reads them again
)

// reflects tells whether a model searches for this answer: the question asks for it, there is one, and the rules have
// not found that there is nothing to search or that the question has to be asked again.
func (r *run) reflects() bool {
	return r.req.Reflect && r.a.Loop != nil && kset.LLMOn(r.ctx, reflectStep) && r.status != statusAmbiguous &&
		!r.tooEarly()
}

// reflect has a model search and answer, and puts its answer in the place of the rules answer.
func (r *run) reflect(out *Answer) error {
	if r.status == statusNone && r.shown {
		r.cites = &cites{}
	}
	tokens := basic.LimitOr(r.req.EvidenceTokens, reflectTokens)
	if r.req.Tokens > 0 {
		tokens = min(tokens, max(r.req.Tokens/evidenceShare, 2))
	}
	e := r.newEvidence(tokens / 2)
	if err := r.firstLook(e); err != nil {
		return err
	}
	e.room += tokens - tokens/2
	e.left = 0
	t := toolbox{r: r, e: e}
	limits := agentloop.Limits{Rounds: basic.LimitOr(r.req.Rounds, reflectRounds), ContextTokens: max(e.room, 1),
		Tokens: r.req.Tokens, BudgetUSD: r.req.BudgetUSD}
	got, err := r.a.Loop.Run(r.ctx, agentloop.Task{Step: reflectStep, RunID: r.req.RunID,
		System: reflectSystem(r.ctx, cmp.Or(r.req.Guide, guidance.Answers)),
		Prompt: r.reflectInput(out, e), Tools: t.tools(), Finish: t.finish(), Limits: limits, Models: r.req.Models,
		OnRound: r.sawRound, OnCall: r.sawCall})
	if got != nil {
		out.CostUSD, out.Rounds = got.CostUSD(), len(got.Rounds)
		out.InputTokens, out.OutputTokens = got.InputTokens(), got.OutputTokens()
	}
	switch {
	case r.ctx.Err() != nil:
		return r.ctx.Err()
	case err != nil:
		out.WriterNote = fmt.Sprintf("The model gave no answer (%s), so this one was written by rules.",
			clip(err.Error(), 140))
		out.Stats.Reads, out.Stats.TookMS = basic.OrEmpty(r.rd.reads), r.took()
		return nil
	}
	out.Model = got.Model()
	return r.settle(out, t.said)
}

// reflectSystem is what the model that reflects is told, with what people say about the text it writes.
func reflectSystem(ctx context.Context, about *guidance.Part) string {
	return guidance.Add(ctx, prompts.Text("ask/reflect"), about)
}

// firstLook gathers one round of every kind of source the options allow, each up to its limit: live documents that
// fit, summaries and logic for the entities the question names, then facts and passages for the whole question.
func (r *run) firstLook(e *evidence) error {
	if yes(r.req.Documents, true) {
		cs, err := r.written()
		if err != nil {
			return err
		}
		e.others(cs)
	}
	if yes(r.req.Summaries, true) {
		cs, err := r.summaries(r.about())
		if err != nil {
			return err
		}
		e.others(cs)
	}
	if yes(r.req.Inferred, true) {
		cs, err := r.inferred(r.about())
		if err != nil {
			return err
		}
		e.others(cs)
	}
	if yes(r.req.Passages, true) {
		if err := r.addPassages(e, r.q, basic.LimitOr(r.req.MaxPassages, reflectPassages), r.within()); err != nil {
			return err
		}
	}
	if yes(r.req.Facts, true) {
		fs, err := r.foundFacts(r.q, basic.LimitOr(r.req.MaxFacts, reflectFacts), nil, r.within())
		if err != nil {
			return err
		}
		e.facts(fs, "found")
	}
	r.rd.note(Read{"step": reflectStep, "round": 0, "tool": "first_look", "found": len(r.cites.list),
		"sources": e.shown(numbers(len(r.cites.list)))})
	return nil
}

// numbers are 1 to n.
func numbers(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

// reflectInput is what the model starts from.
func (r *run) reflectInput(out *Answer, e *evidence) string {
	it, more := out.Interpretation, ""
	if w := r.wall(); w != "" {
		more += "\n" + prompts.Fill("ask/reflect_day", "day", w)
	}
	if r.tx != "" {
		more += "\n" + prompts.Fill("ask/reflect_known", "moment", moment(r.tx))
	}
	if r.intent == "changes" || len(r.interp.EntityList) > 0 {
		more += "\n" + prompts.Fill("ask/reflect_draft", "answer", out.Answer)
	}
	return prompts.Fill("ask/reflect_message", "question", r.q, "today", r.tday, "valid", it.Valid.Label, "known",
		it.Known.Label, "more", more, "sources", orStr(e.rows(), "none yet"))
}

// sawRound records that the model was asked.
func (r *run) sawRound(x agentloop.Round) {
	r.rd.note(Read{"step": "model", "round": x.N, "model": x.Model, "input_tokens": x.InputTokens,
		"output_tokens": x.OutputTokens, "cost_usd": x.CostUSD, "ms": x.MS})
}

// sawCall records a call of the model with the sources it brought.
func (r *run) sawCall(c agentloop.Call) {
	rd := Read{"step": reflectStep, "round": c.Round, "tool": c.Tool, "args": c.Args, "ms": c.MS}
	if c.Failed {
		rd["failed"] = c.Text
	}
	if xs, ok := c.Detail.([]shownSource); ok {
		rd["found"], rd["sources"] = len(xs), xs
	}
	r.rd.note(rd)
}

// spacedCiteRe finds the citation numbers of a text with the space before them.
var spacedCiteRe = regexp.MustCompile(`\s*\[\d+(?:\s*,\s*\d+)*\]`)

// shownSource is a source in the record of a step.
type shownSource struct {
	N     int    `json:"n"`
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	DocID string `json:"doc_id,omitempty"`
	Quote string `json:"quote,omitempty"`
}

// shown are sources by number, for the record.
func (e *evidence) shown(ns []int) []shownSource {
	out := make([]shownSource, len(ns))
	for i, n := range ns {
		c := e.r.cites.list[n-1]
		out[i] = shownSource{N: n, Kind: c.Kind, ID: c.ID}
		if len(c.Evidence) > 0 {
			out[i].DocID, out[i].Quote = c.Evidence[0].DocID, shorter(c.Evidence[0]).Quote
		}
	}
	return out
}

// verdict is the answer of the model as it gives it.
type verdict struct {
	Statements []Statement `json:"statements"`
	Enough     bool        `json:"enough"`
}

// finish is the tool that ends the loop. It refuses an answer that does not keep to the sources, and says why.
func (t *toolbox) finish() agentloop.Tool {
	return t.tool("answer", func(_ context.Context, raw json.RawMessage) (agentloop.Result, error) {
		var v verdict
		err := json.Unmarshal(raw, &v)
		if err == nil {
			err = v.check(len(t.r.cites.list))
		}
		if err == nil {
			err = t.unsearched(v)
		}
		if err != nil {
			return agentloop.Result{Text: err.Error(), Failed: true}, nil
		}
		t.said = v
		return agentloop.Result{Text: "Thank you."}, nil
	})
}

// unsearched refuses, once, to call something missing that nobody searched for.
func (t *toolbox) unsearched(v verdict) error {
	if !t.thorough || t.searched || !slices.ContainsFunc(v.Statements, func(s Statement) bool {
		return s.Kind == kindMissing
	}) {
		return nil
	}
	t.thorough = false
	return errors.New(prompts.Text("ask/document_missing"))
}

// check tidies an answer and says what is wrong with it. known is how many sources there are.
func (v *verdict) check(known int) error {
	if len(v.Statements) == 0 {
		return errors.New("the answer has no statements")
	}
	for i := range v.Statements {
		x := &v.Statements[i]
		x.Text = strings.TrimSpace(spacedCiteRe.ReplaceAllString(x.Text, ""))
		x.Sources = unique(x.Sources)
		switch {
		case x.Text == "":
			return fmt.Errorf("statement %d is empty", i+1)
		case x.Kind == kindMissing:
			x.Sources = []int{}
		case x.Kind != kindStated && x.Kind != kindConcluded:
			return fmt.Errorf("the kind of statement %d is stated, concluded or missing", i+1)
		case len(x.Sources) == 0:
			return fmt.Errorf("statement %d names no source. Name the numbers it rests on, or mark it as missing", i+1)
		}
		for _, n := range x.Sources {
			if n < 1 || n > known {
				return fmt.Errorf("statement %d names source %d, which you were not given. The numbers go up to %d",
					i+1, n, known)
			}
		}
	}
	return nil
}

// unique are numbers without repeats, in their order.
func unique(ns []int) []int {
	out := []int{}
	for _, n := range ns {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// settle puts the model's answer in the place of the rules answer. The sources it names are numbered anew, in the order
// they come up, and the rest is dropped.
func (r *run) settle(out *Answer, v verdict) error {
	var kept []Citation
	to := map[int]int{}
	var text strings.Builder
	found := false
	for i := range v.Statements {
		x := &v.Statements[i]
		found = found || x.Kind != kindMissing
		for j, n := range x.Sources {
			if to[n] == 0 {
				c := r.cites.list[n-1]
				c.N, c.Role = len(kept)+1, "answer"
				if c.Kind == kindPassage {
					c.Evidence = []Quote{shorter(c.Evidence[0])}
				}
				kept, to[n] = append(kept, c), c.N
			}
			x.Sources[j] = to[n]
		}
		text.WriteString(x.inText(i > 0))
	}
	r.cites = &cites{list: kept}
	out.Answer, out.Statements, out.Writer, out.WriterNote = text.String(), v.Statements, writerModel, ""
	out.Compare, out.More, out.Notes = nil, nil, basic.OrEmpty(r.u.Notes)
	switch {
	case !found:
		out.Status = statusNone
	case v.Enough:
		out.Status = statusAnswered
	default:
		out.Status = statusPartial
	}
	if slices.ContainsFunc(kept, func(c Citation) bool { return c.CitedFact != nil && c.State == "pending" }) {
		out.Notes = append(out.Notes, "At least one of these facts is held for review because the agents were not "+
			"sure of it.")
	}
	stats, err := r.stats()
	out.Citations, out.Stats = basic.OrEmpty(kept), stats
	return err
}

// inText is a statement in the text of the answer, with the numbers before its full stop.
func (x Statement) inText(follows bool) string {
	text, end := x.Text, ""
	if len(x.Sources) > 0 {
		if cut, ok := strings.CutSuffix(text, "."); ok {
			text, end = cut, "."
		}
		for _, n := range x.Sources {
			text += fmt.Sprintf(" [%d]", n)
		}
	}
	switch {
	case !follows:
		return text + end
	case strings.HasPrefix(text, "- "):
		return "\n" + text + end
	}
	return " " + text + end
}

// clip cuts a text to a number of characters.
func clip(text string, most int) string {
	if r := []rune(text); len(r) > most {
		return string(r[:most])
	}
	return text
}
