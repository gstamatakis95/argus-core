// Writing a part of a live document. It works like Reflect, with other prompts: one look at every kind of source, then
// a model that searches on and ends with statements that name their sources. Without a model, rules list what the look
// found. What was read is returned with a mark of each source, so that it can be told later, without a model, whether
// anything the text rests on has changed.

package ask

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	documentStep = "document"
	listedFacts  = 15 // how many facts rules list in one section
	listedQuotes = 3  // how many passages they quote when there is no fact
)

// Part is the section of a document that is to be written.
type Part struct {
	Document string   // its name
	About    string   // what the document is about
	Title    string   // of the section
	Asks     string   // what belongs in the section, empty when the document has one part
	Others   []string // the titles of the other sections
	Before   string   // the text of the last time
}

// question is what the sources are searched with.
func (p Part) question() string {
	return strings.TrimSpace(p.Asks + "\n" + p.About)
}

// Mark is one source as it was read. Two marks of a source with the same Sum say the same.
type Mark struct {
	Kind string   `json:"kind"`
	ID   string   `json:"id"`
	Sum  string   `json:"sum"`
	Text string   `json:"-"`
	Docs []string `json:"-"` // the documents it was read from
}

// Written is a section as it was written.
type Written struct {
	Statements []Statement
	Citations  []Citation
	Read       []Mark // every source that was looked at
	Writer     string
	Model      string
	Notes      []string
	CostUSD    float64
	Failed     error // why rules wrote it although a model was asked for
}

// Write writes a section. Of the request it takes the times, the options, the models and the budget.
func (a *Asker) Write(ctx context.Context, req Request, p Part) (*Written, error) {
	r, e, err := a.study(ctx, req, p)
	if err != nil {
		return nil, err
	}
	out := &Written{Writer: writerRules, Notes: r.documentNotes()}
	if req.Mode == "model" && a.Loop != nil && kset.LLMOn(ctx, documentStep) && !r.tooEarly() {
		failed, err := r.author(p, e, out)
		if err != nil || failed == nil {
			return out, err
		}
		out.Failed = failed
	}
	out.Read = r.marks()
	return out, r.listOut(p, out)
}

// Look reads the sources of a section as Write first does, and returns their marks. It asks no model to write or rank.
func (a *Asker) Look(ctx context.Context, req Request, p Part) ([]Mark, error) {
	r, _, err := a.study(ctx, req, p)
	if err != nil {
		return nil, err
	}
	return r.marks(), nil
}

// Standing returns, of the sources that a section cites, those that still stand, with the marks they have now. A fact
// stands while it is on record, a passage while its document is and has no newer revision. Others are left out.
func (a *Asker) Standing(ctx context.Context, req Request, cited []Mark) ([]Mark, error) {
	r := &run{a: a, ctx: ctx, req: req, cites: &cites{}, today: startOf(req.Today),
		rd: &reader{x: a.B.Explorer(), keeps: req.keeps}}
	r.tday = isoDay(r.today)
	if err := r.scopeOf(QuestionTime{}); err != nil {
		return nil, err
	}
	var facts, docs []string
	for _, m := range cited {
		switch m.Kind {
		case kindFact:
			facts = append(facts, m.ID)
		case kindPassage:
			docs = append(docs, m.Docs...)
		}
	}
	fs, err := r.rd.byIDs(ctx, facts, r.tx)
	if err != nil {
		return nil, err
	}
	for _, f := range uniq(fs, usable) {
		r.cites.n(f, "found")
	}
	out := r.marks()
	have, err := r.rd.x.Docs.Documents(ctx, docs)
	if err != nil {
		return nil, err
	}
	for _, m := range cited {
		if m.Kind != kindPassage {
			continue
		}
		if !slices.ContainsFunc(m.Docs, func(id string) bool {
			d, ok := have[id]
			return !ok || d.Superseded
		}) {
			out = append(out, m)
		}
	}
	return out, nil
}

// study understands what a section asks for and takes the first look: the facts of the things it names, then every
// kind of source. The order of sources never comes from a model, so that a later look can be compared with this one.
// Live documents are no source for each other.
func (a *Asker) study(ctx context.Context, req Request, p Part) (*run, *evidence, error) {
	off := false
	req.Question, req.Reflect, req.Documents = p.question(), true, &off
	if req.Reranker == "" {
		req.Reranker = "words"
	}
	r, err := a.start(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	e := r.newEvidence(basic.LimitOr(req.EvidenceTokens, reflectTokens) / 2)
	if r.tooEarly() {
		return r, e, nil
	}
	if yes(req.Facts, true) {
		for _, id := range r.about() {
			fs, err := r.factsOf(id, basic.LimitOr(req.MaxFacts, reflectFacts))
			if err != nil {
				return nil, nil, err
			}
			e.facts(fs, "found")
		}
	}
	return r, e, r.firstLook(e)
}

// factsOf are the facts about an entity that fit the question best.
func (r *run) factsOf(id string, most int) ([]Fact, error) {
	state := "all"
	if r.wall() != "" {
		state = "live"
	}
	fs, err := r.rd.facts(r.ctx, r.wall(), r.tx, state, 0, search.FactQuery{EntityID: id})
	if err != nil {
		return nil, err
	}
	fs = uniq(fs, usable)
	r.rank(fs)
	return r.quotedThen(withOthers(fs, min(most, len(fs))))
}

// claim is what a fact is about, whether a source says so or denies it.
func claim(f Fact) string {
	return f.SubjectID() + "\x00" + f.Property.ID + "\x00" + value(f)
}

// withOthers are the first facts, and behind them those of the rest that say something else about the same: that it is
// not so, that it was only considered, or that it is so after all.
func withOthers(fs []Fact, most int) []Fact {
	said := map[string]bool{}
	for _, f := range fs[:most] {
		said[claim(f)] = true
	}
	out := slices.Clone(fs[:most])
	for _, f := range fs[most:] {
		if said[claim(f)] {
			out = append(out, f)
		}
	}
	return out
}

// pairs tells the model which of its sources speak of the same thing in different ways, since one of them alone would
// mislead: one denies what the other says, or one only considers what the other says is so.
func (r *run) pairs() string {
	stated, out := map[string]Citation{}, ""
	key := func(c Citation) string { return c.Subject.ID + "\x00" + c.Property.ID + "\x00" + c.Value }
	var facts []Citation
	for _, c := range r.cites.list {
		if c.CitedFact == nil || c.Subject == nil {
			continue
		}
		facts = append(facts, c)
		if c.Stance == "asserted" {
			stated[key(c)] = c
		}
	}
	for _, c := range facts {
		with, ok := stated[key(c)]
		if !ok || c.Stance == "asserted" {
			continue
		}
		n, m := strconv.Itoa(with.N), strconv.Itoa(c.N)
		switch {
		case c.Stance != "negated" && with.ValidFrom >= c.ValidFrom:
			out += "\n" + prompts.Fill("ask/document_happened", "stated", n, "considered", m)
		case c.Stance == "negated" && !r.over(with) && !r.over(c):
			out += "\n" + prompts.Fill("ask/document_dispute", "said", n, "denied", m)
		}
	}
	return out
}

// rank orders facts by how well they fit the question.
func (r *run) rank(fs []Fact) {
	sortFacts(fs, func(a, b Fact) bool {
		if x, y := score(a, r.u, r.kw), score(b, r.u, r.kw); x != y {
			return x > y
		}
		return a.ID < b.ID
	})
}

// documentNotes tells of names in the description that could mean several things.
func (r *run) documentNotes() []string {
	var out []string
	for _, a := range r.u.Ambiguous {
		names := make([]string, len(a.Options))
		for i, o := range a.Options {
			names[i] = fmt.Sprintf("%s (%s)", o.Name, o.Class)
		}
		out = append(out, fmt.Sprintf("“%s” could be several things: %s. Give the full name.", a.Text,
			strings.Join(names, ", ")))
	}
	return out
}

// author has a model write the section. failed says why it did not.
func (r *run) author(p Part, e *evidence, out *Written) (failed, err error) {
	tokens := basic.LimitOr(r.req.EvidenceTokens, reflectTokens)
	e.room += tokens - tokens/2
	e.left = 0
	t := toolbox{r: r, e: e, thorough: true}
	got, err := r.a.Loop.Run(r.ctx, agentloop.Task{Step: documentStep, System: StepPrompt(r.ctx, documentStep).System,
		Prompt: r.documentInput(p, e), Tools: t.tools(), Finish: t.finish(), Models: r.req.Models,
		OnRound: r.sawRound, OnCall: r.sawCall,
		Limits: agentloop.Limits{Rounds: basic.LimitOr(r.req.Rounds, reflectRounds), ContextTokens: max(e.room, 1),
			Tokens: r.req.Tokens, BudgetUSD: r.req.BudgetUSD}})
	if got != nil {
		out.CostUSD, out.Model = got.CostUSD(), got.Model()
	}
	if r.ctx.Err() != nil {
		return nil, r.ctx.Err()
	}
	if err != nil {
		out.Model = ""
		return err, nil
	}
	out.Read = r.marks()
	a := &Answer{}
	if err := r.settle(a, t.said); err != nil {
		return nil, err
	}
	out.Statements, out.Citations, out.Writer = a.Statements, a.Citations, writerModel
	return nil, nil
}

// documentSystem is what a model that writes documents is told first, with what people say about such texts.
func documentSystem(ctx context.Context) string {
	return guidance.Add(ctx, prompts.Fill("ask/document", "documents", guidance.Standard(ctx, guidance.Documents)),
		guidance.Documents)
}

// documentInput is what the model starts from.
func (r *run) documentInput(p Part, e *evidence) string {
	known := "until now"
	if r.tx != "" {
		known = "at " + moment(r.tx)
	}
	day := "today"
	if w := r.wall(); w != "" {
		day = nice(w) + ", and only what held on that day can be found"
	}
	sources := "none yet"
	if len(r.cites.list) > 0 {
		sources = e.rows() + r.pairs()
	}
	return prompts.Fill("ask/document_message", "document", p.Document, "about", p.About,
		"title", cmp.Or(p.Title, "the whole document"), "section", cmp.Or(p.Asks, "everything the document is about"),
		"others", cmp.Or(strings.Join(p.Others, ", "), "none"), "today", nice(r.tday), "day", day, "known", known,
		"before", cmp.Or(p.Before, "none, this is the first time"), "sources", sources)
}

// marks are the marks of the sources looked at so far.
func (r *run) marks() []Mark {
	out := make([]Mark, len(r.cites.list))
	for i, c := range r.cites.list {
		out[i] = r.mark(c)
	}
	return out
}

// mark is the mark of a source. That of a fact holds what it says, when, how sure that is and whether it is over.
func (r *run) mark(c Citation) Mark {
	says := []string{c.Text}
	switch {
	case c.CitedFact != nil:
		says = append(says, c.Stance, string(c.ValidFrom), string(c.ValidTo), fmt.Sprint(c.State == "pending"),
			fmt.Sprint(r.over(c)))
	case c.Kind == kindPassage:
		says = []string{c.Evidence[0].Quote, c.from, c.to}
	}
	sum := sha256.Sum256([]byte(strings.Join(says, "\x00")))
	m := Mark{Kind: c.Kind, ID: c.ID, Text: c.Text, Sum: hex.EncodeToString(sum[:8])}
	for _, q := range c.Evidence {
		if q.DocID != "" && !slices.Contains(m.Docs, q.DocID) {
			m.Docs = append(m.Docs, q.DocID)
		}
	}
	return m
}

// over tells whether a cited fact no longer holds on the day the text is about.
func (r *run) over(c Citation) bool {
	return c.State == "superseded" || c.ValidTo != "" && isoDate(string(c.ValidTo)) <= cmp.Or(r.wall(), r.tday)
}

// listOut writes the section by rules: the facts that fit it best, those that hold first, or the passages that fit
// when there is no fact.
func (r *run) listOut(p Part, out *Written) error {
	var ids []string
	passages := []Citation{}
	for _, c := range r.cites.list {
		switch c.Kind {
		case kindFact:
			ids = append(ids, c.ID)
		case kindPassage:
			passages = append(passages, c)
		}
	}
	fs, err := r.rd.byIDs(r.ctx, ids, r.tx)
	if err != nil {
		return err
	}
	r.cand = r.ofNamed(fs)
	r.narrowTo(p)
	r.narrow()
	if n := len(r.cand) - listedFacts; n > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%d more facts fit this section.", n))
		r.cand = r.cand[:listedFacts]
	}
	r.cites = &cites{}
	for _, f := range r.cand {
		r.cites.n(f, "answer")
	}
	slices.SortStableFunc(r.cites.list, func(a, b Citation) int { return r.place(a) - r.place(b) })
	if len(r.cites.list) == 0 {
		for _, c := range passages[:min(listedQuotes, len(passages))] {
			c.Evidence = []Quote{shorter(c.Evidence[0])}
			r.cites.list = append(r.cites.list, c)
		}
	}
	for i := range r.cites.list {
		c := &r.cites.list[i]
		c.N = i + 1
		out.Statements = append(out.Statements, Statement{Text: "- " + r.line(*c), Kind: kindStated,
			Sources: []int{c.N}})
	}
	if len(out.Statements) == 0 {
		out.Statements = []Statement{{Text: "Nothing on record fits this section yet.", Kind: kindMissing,
			Sources: []int{}}}
	}
	_, err = r.stats()
	out.Citations = basic.OrEmpty(r.cites.list)
	return err
}

// narrowTo has the kinds of things and facts to keep come from what the section asks for. The description names what
// the whole document is about, which is too narrow for some sections.
func (r *run) narrowTo(p Part) {
	if p.Asks == "" {
		return
	}
	own := r.lx.understand(p.Title+". "+p.Asks, nil, nil, nil)
	r.u.Classes, r.u.Properties, r.pids = own.Classes, own.Properties, map[string]bool{}
	for _, x := range own.Properties {
		r.pids[x.ID] = true
	}
}

// ofNamed keeps the facts about the things that the description names, or all when it names none that has any.
func (r *run) ofNamed(fs []Fact) []Fact {
	about := map[string]bool{}
	for _, e := range r.u.Entities {
		about[e.ID] = true
	}
	var out []Fact
	for _, f := range fs {
		for id := range endIDs(f) {
			if about[id] {
				out = append(out, f)
				break
			}
		}
	}
	if len(out) == 0 {
		return fs
	}
	return out
}

// place puts what holds before what was only considered, and what is over last.
func (r *run) place(c Citation) int {
	switch {
	case r.over(c):
		return 2
	case c.CitedFact != nil && (c.Stance == "hypothetical" || c.Stance == "requested"):
		return 1
	}
	return 0
}

// line is a source as a line of the text.
func (r *run) line(c Citation) string {
	if c.CitedFact == nil {
		return fmt.Sprintf("“%s” (%s)", c.Evidence[0].Quote, c.Text)
	}
	text := c.Text
	switch {
	case r.over(c) && c.ValidTo != "":
		text = "Earlier: " + text + " (until " + nice(string(c.ValidTo)) + ")"
	case r.over(c):
		text = "Earlier: " + text
	case c.ValidFrom != "":
		text += " (since " + nice(string(c.ValidFrom)) + ")"
	}
	if c.State == "pending" {
		text += ", not confirmed yet"
	}
	return text + "."
}

// Passing tells whether a model failed for a reason that goes away by itself, so that it is worth trying again.
func Passing(err error) bool {
	var t *llmgateway.Transient
	return errors.As(err, &t)
}

// startOf is the day a run takes for today.
func startOf(today time.Time) time.Time {
	if today.IsZero() {
		today = time.Now().UTC()
	}
	return date(today.Year(), int(today.Month()), today.Day())
}
