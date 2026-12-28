// Package ask answers a question in plain words with an answer made only of facts on record, each with its source
// quotes. The steps are rules: understand the question (the entities, properties and classes it names, which anchor the
// read in Postgres, and the time it is about on each axis), read the facts at that point through the search domain's
// read models, select and rank them, number them as citations, and write sentences that each carry a citation number.
// When nothing anchors, the facts come from hybrid search with the ask recipe. A model may write the sentences from the
// same facts and from the passages that fit the question best (writer.go), and an answer that cites a number it was
// not given is thrown away in favour of the rules answer. Options say what an answer may rest on (options.go), and with
// Reflect a model searches several times before it answers (reflect.go).
package ask

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// ErrInvalid marks a question that cannot be asked as given.
var ErrInvalid = errors.New("invalid question")

// invalid wraps ErrInvalid with a message for the caller.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Message is the text of an error without the ErrInvalid prefix.
func Message(err error) string {
	return strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
}

// Asker answers questions over the scope of a bound search domain.
type Asker struct {
	B     *search.Bound
	Gen   llmgateway.Generator
	Loop  agentloop.Runner // runs Reflect, nil when no model can be asked
	Infer Inferrer         // nil when nothing is worked out by logic
	Docs  Documents        // the live documents, nil when there are none
}

// Request is one question and the point it is asked at.
type Request struct {
	Question      string
	ValidAt       string
	TxAt          string
	World         string
	KnownAt       string
	CtxEntities   []string
	CtxProperties []string
	Mode          string
	Today         time.Time
	Models        *commonv1.Models
	RunID         string  // what the spend of a model is booked on, empty for a single question
	BudgetUSD     float64 // the most that run may spend, 0 for the gateway's own cap
	Options
	Watch Watch
	Guide *guidance.Part // what people say about this text, which Reflect is told. Answers when nil
}

// Watch is told of an answer as it comes about. Either may be nil.
type Watch struct {
	Plan func(Interpretation) // how the question was read
	Read func(Read)           // one step of retrieval, as soon as it is done
}

// run is the state of one answer as it is written.
type run struct {
	a        *Asker
	ctx      context.Context
	req      Request
	q        string
	t0       time.Time
	today    time.Time
	tday     string
	intent   string
	valid    *TimeScope
	known    *TimeScope
	tx       string
	vAt      string
	vFrom    string
	vTo      string
	period   bool
	u        *understood
	o        *search.Schema
	rd       *reader
	cites    *cites
	notes    []string
	lines    []string
	status   string
	compare  *Comparison
	timeline *Timeline
	more     *More
	first    string
	interp   Interpretation
	scope    string
	past     bool
	kw       map[string]bool
	lead     *Citation
	raw      []Fact
	cand     []Fact
	pids     map[string]bool
	relaxed  bool
	shown    bool // passages are listed already
	lx       *lexicon
	unread   []string // notes on words that look like a time and could not be read
}

// Ask answers one question, with its outcome and latency reported to telemetry.
func (a *Asker) Ask(ctx context.Context, req Request) (*Answer, error) {
	t0 := time.Now()
	mode := req.Mode
	if mode == "" {
		mode = "rules"
	}
	ctx, end := telemetry.Span(ctx, "argus.ask", mode, map[string]string{"mode": mode})
	out, err := a.ask(ctx, req)
	end(err)
	outcome := "error"
	switch {
	case errors.Is(err, ErrInvalid):
		outcome = "rejected"
	case err == nil:
		outcome = out.Status
	}
	telemetry.Count("argus.ask.questions", 1, map[string]string{"outcome": outcome})
	telemetry.Timed("argus.ask.latency", t0, map[string]string{"outcome": outcome})
	return out, err
}

// maxQuestion is the longest question in characters.
const maxQuestion = 2000

// ask is Ask without the telemetry.
func (a *Asker) ask(ctx context.Context, req Request) (*Answer, error) {
	r, err := a.start(ctx, req)
	if err != nil {
		return nil, err
	}
	if req.Watch.Plan != nil {
		req.Watch.Plan(r.interp)
	}
	return r.answer()
}

// start checks a question and reads what it is about and at which time.
func (a *Asker) start(ctx context.Context, req Request) (*run, error) {
	r := &run{a: a, ctx: ctx, req: req, t0: time.Now(), rd: &reader{x: a.B.Explorer().Once(), keeps: req.keeps,
		watch: req.Watch.Read}, cites: &cites{},
		status: statusAnswered}
	r.q = strings.TrimSpace(req.Question)
	if r.q == "" {
		return nil, invalid("ask a question")
	}
	if utf8.RuneCountInString(r.q) > maxQuestion {
		return nil, invalid("the question is too long (%d characters at most)", maxQuestion)
	}
	if err := req.Check(); err != nil {
		return nil, err
	}
	r.today = startOf(req.Today)
	r.tday = isoDay(r.today)
	tm := ReadTime(r.q, r.today)
	if err := r.scopeOf(tm); err != nil {
		return nil, err
	}
	return r, r.understand(tm)
}

// scopeOf settles the point to read from the person's choice, the question and the time bar, strongest first.
func (r *run) scopeOf(tm QuestionTime) error {
	r.valid, r.known, r.intent = tm.Valid, tm.Known, tm.Intent
	if err := r.worldOf(); err != nil {
		return err
	}
	if err := r.knownOf(); err != nil {
		return err
	}
	if r.known != nil && r.known.At != "" {
		at := string(r.known.At)
		if isoDate(at) >= isoDay(r.today.AddDate(0, 0, 1)) {
			known := *r.known
			known.At = ""
			r.known = &known
		} else if r.valid == nil && r.intent != "changes" {
			r.valid = &TimeScope{At: loose.Text(isoDate(at)), Label: nice(at), Source: sourceSameDay}
		}
	}
	if r.known != nil {
		r.tx = string(r.known.At)
	}
	if v := r.valid; v != nil {
		r.vAt, r.vFrom, r.vTo = string(v.At), string(v.From), string(v.To)
	}
	r.period = r.vFrom != "" || r.vTo != ""
	return nil
}

// worldOf applies the day in the world set by hand or by the time bar.
func (r *run) worldOf() error {
	switch {
	case r.req.World != "":
		w := ""
		if r.req.World != "now" {
			n, err := bitemporal.NormTime(r.req.World)
			if err != nil {
				return invalid("%s", err.Error())
			}
			w = isoDate(n)
		}
		label := "now"
		if w != "" {
			label = nice(w)
		}
		r.valid = &TimeScope{At: loose.Text(w), Label: label, Source: sourcePerson}
	case r.valid == nil && r.req.ValidAt != "":
		n, err := bitemporal.NormTime(r.req.ValidAt)
		if err != nil {
			return invalid("%s", err.Error())
		}
		r.valid = &TimeScope{At: loose.Text(isoDate(n)), Label: nice(n), Source: sourceTimeBar}
	}
	return nil
}

// knownOf applies the moment of knowledge set by hand or by the time bar.
func (r *run) knownOf() error {
	switch {
	case r.req.KnownAt != "":
		k := ""
		if r.req.KnownAt != "now" {
			v := r.req.KnownAt
			if len(v) <= 10 {
				v += "T23:59:59.999999+00:00"
			}
			n, err := bitemporal.NormTime(v)
			if err != nil {
				return invalid("%s", err.Error())
			}
			k = n
		}
		label := "now"
		if k != "" {
			label = "on " + moment(k)
		}
		r.known = &TimeScope{At: loose.Text(k), Label: label, Source: sourcePerson}
		if r.intent == "changes" {
			r.intent = "lookup"
		}
	case r.known == nil && r.req.TxAt != "":
		n, err := bitemporal.NormTime(r.req.TxAt)
		if err != nil {
			return invalid("%s", err.Error())
		}
		r.known = &TimeScope{At: loose.Text(n), Label: "on " + moment(n), Source: sourceTimeBar}
	}
	return nil
}

// understand reads the question against the names in the graph and lays out the interpretation.
func (r *run) understand(tm QuestionTime) error {
	ctx := store.Live(r.ctx)
	lx, err := newLexicon(ctx, r.rd.x)
	if err != nil {
		return err
	}
	r.o, r.lx, r.u = lx.O, lx, lx.understand(r.q, tm.Spans, r.req.CtxEntities, r.req.CtxProperties)
	if r.first, err = firstTx(ctx, r.a.B.K.Store()); err != nil {
		return err
	}
	for _, t := range tm.Unread {
		r.unread = append(r.unread, fmt.Sprintf("The words “%s” were not read as a time.", t))
	}
	r.u.Notes = append(r.u.Notes, r.unread...)
	r.notes = append([]string{}, r.u.Notes...)
	r.pids = map[string]bool{}
	r.interp = Interpretation{Intent: r.intent, Entities: list(r.u.Entities), Properties: []PropertyName{},
		Classes: []Name{}, Filter: r.u.Filter, Carried: r.u.Carried, Valid: shown(r.valid), Known: shown(r.known)}
	for _, p := range r.u.Properties {
		r.pids[p.ID] = true
		r.interp.Properties = append(r.interp.Properties,
			PropertyName{ID: p.ID, Label: p.Label, Kind: loose.Text(p.Kind)})
	}
	for _, c := range r.u.Classes {
		r.interp.Classes = append(r.interp.Classes, Name{ID: c.ID, Label: c.Label})
	}
	r.scope = scopeWords(r.valid, r.known)
	r.past = (r.vAt != "" && r.vAt < r.tday) || (r.vTo != "" && r.vTo <= r.tday)
	r.kw = map[string]bool{}
	for _, k := range r.u.Keywords {
		r.kw[stem(k)] = true
	}
	return nil
}

// firstTx is when the knowledge base first learned anything: the earliest start of belief in the version log.
func firstTx(ctx context.Context, st *store.Store) (string, error) {
	got, err := st.Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "min", Col: "tx_from"})
	if err != nil || len(got) == 0 {
		return "", err
	}
	switch v := got[0].(type) {
	case string:
		return v, nil
	case time.Time:
		return bitemporal.Micros(v), nil
	}
	return "", nil
}

// list is a list that is never nil, so it is written as [].
func list[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

// shown is a time scope as the answer shows it, now when the question set none.
func shown(t *TimeScope) TimeScope {
	if t == nil {
		return TimeScope{Label: "now", Source: sourceDefault}
	}
	return *t
}

// orStr is v, or def when v is empty.
func orStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// answer writes the answer for the intent.
func (r *run) answer() (*Answer, error) {
	if out, done, err := r.special(); done {
		return out, err
	}
	if !yes(r.req.Facts, true) {
		return r.withoutFacts()
	}
	if err := r.candidates(); err != nil {
		return nil, err
	}
	r.narrow()
	u := r.u
	if len(r.cand) == 0 || (r.relaxed && r.intent != "history") {
		return r.nothing()
	}
	oneData := len(u.Properties) == 1 && u.Properties[0].Kind == "data"
	if u.Count && !oneData {
		return r.count()
	}
	if r.intent == "history" {
		return r.history()
	}
	return r.lookup()
}

// special answers the questions that need no candidate facts: before anything was known, an ambiguous name,
// what changed, and a list of the entities of a class.
func (r *run) special() (*Answer, bool, error) {
	u := r.u
	switch {
	case r.tooEarly():
		r.status = statusNone
		r.lines = append(r.lines, fmt.Sprintf("Nothing was on record yet on %s. The first thing this knowledge base "+
			"learned dates from **%s**.", moment(r.tx), moment(r.first)))
	case len(u.Ambiguous) > 0 && len(u.Entities) == 0:
		r.status = statusAmbiguous
		a := u.Ambiguous[0]
		r.lines = append(r.lines, fmt.Sprintf("“%s” could be %d things on record. Which one do you mean?", a.Text,
			len(a.Options)))
	case !yes(r.req.Facts, true):
		return nil, false, nil
	case r.intent == "changes":
		out, err := r.changes()
		return out, true, err
	case len(u.Entities) == 0 && len(u.Classes) > 0 && u.Filter == nil &&
		(len(u.Properties) == 0 || u.Listing && !u.Count):
		out, err := r.entityList()
		return out, true, err
	default:
		return nil, false, nil
	}
	out, err := r.finish()
	return out, true, err
}

// tooEarly tells whether the question is about knowledge from before anything was known.
func (r *run) tooEarly() bool {
	return r.tx != "" && r.first != "" && r.tx < r.first
}

// maxListed is the most entities an answer lists.
const maxListed = 40

// entityList answers with the entities of a class, or how many there are, when nothing else is asked.
func (r *run) entityList() (*Answer, error) {
	c := r.u.Classes[0]
	items, total, undated, err := r.rd.x.Entities(r.ctx, c.ID, r.when(), maxListed)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(items))
	for i, e := range items {
		names[i] = e.Name
		r.interp.EntityList = append(r.interp.EntityList, Name{ID: e.ID, Name: e.Name})
	}
	label := c.Label
	if len(names) == 0 {
		r.status = statusNone
		r.lines = append(r.lines, fmt.Sprintf("There is no %s on record%s.", label, r.scope))
		return r.finish()
	}
	if undated == total {
		r.scope = scopeWords(nil, r.known)
	}
	is, pl := "are", "s"
	if total == 1 {
		is, pl = "is", ""
	}
	more := ""
	if total > len(names) {
		more = " and more"
	}
	r.lines = append(r.lines, fmt.Sprintf("There %s **%d** %s%s on record%s: %s%s.", is, total, label, pl, r.scope,
		strings.Join(names, ", "), more))
	if undated > 0 && (r.vAt != "" || r.period) {
		r.notes = append(r.notes, fmt.Sprintf("Listed for any time, because nothing on record dates them: %d.",
			undated))
	}
	r.notes = append(r.notes, "A list of entities is read straight from the graph, open one to see its facts and "+
		"their sources.")
	return r.finish()
}

// finish dates each cited fact from its first version and lays out the result.
func (r *run) finish() (*Answer, error) {
	reflects := r.reflects()
	if !reflects {
		if err := r.extras(); err != nil {
			return nil, err
		}
	}
	stats, err := r.stats()
	if err != nil {
		return nil, err
	}
	if len(r.cites.list) > 0 && r.cites.list[0].CitedFact != nil {
		r.lead = &r.cites.list[0]
	}
	next := AnswerContext{EntityIDs: []string{}, PropertyIDs: []string{}}
	for _, e := range r.u.Entities {
		next.EntityIDs = append(next.EntityIDs, e.ID)
	}
	for _, p := range r.u.Properties {
		next.PropertyIDs = append(next.PropertyIDs, p.ID)
	}
	out := &Answer{Question: r.q, Answer: strings.TrimSpace(strings.Join(r.lines, "\n")), Writer: writerRules,
		Status: r.status, Interpretation: r.interp, Citations: list(r.cites.list), Compare: r.compare,
		Timeline: r.timeline, Ambiguous: list(r.u.Ambiguous), Notes: list(r.notes), More: r.more,
		Followups: list(followups(r.u, r.interp, r.status, r.first, r.tday, r.lead)), Context: next, Stats: stats,
		today: r.tday}
	switch {
	case reflects:
		return out, r.reflect(out)
	case r.req.Reflect:
		out.WriterNote = r.whyRules() + " This is what one look at every kind of source gives."
	case r.wantsModel():
		r.rewrite(out)
		out.Stats, err = r.stats()
	}
	return out, err
}

// took is how long the answer has taken so far, in milliseconds.
func (r *run) took() float64 {
	return float64(time.Since(r.t0).Microseconds()) / 1000
}

// stats counts the cited facts, quotes, sources and reviewed facts, dating each fact from its first version.
func (r *run) stats() (Stats, error) {
	out := Stats{Engine: "postgres", Reads: list(r.rd.reads)}
	docs := map[string]bool{}
	for _, c := range r.cites.list {
		if c.CitedFact != nil {
			out.Facts++
			if err := r.learnedAt(c); err != nil {
				return out, err
			}
			if reviewed(c.Review) {
				out.Reviewed++
			}
		}
		out.Quotes += len(c.Evidence)
		for _, q := range c.Evidence {
			docs[q.DocID] = true
		}
	}
	out.Sources, out.TookMS = len(docs), r.took()
	return out, nil
}

// reviewed tells whether a review tag says that a person stands behind a fact.
func reviewed(tag string) bool {
	return tag == "ACCEPTED" || tag == "REVIEWED"
}

// learnedAt dates a cited fact from the start of its first version, not the row's timestamp.
func (r *run) learnedAt(c Citation) error {
	vs, err := r.a.B.K.Store().VersionsOf(store.Live(r.ctx), "assertions", c.ID)
	if err != nil {
		return err
	}
	least := ""
	for _, v := range vs {
		if t := store.Str(v, "tx_from"); least == "" || t < least {
			least = t
		}
	}
	if least != "" {
		c.LearnedAt = loose.Text(least)
	}
	return nil
}

// sortFacts sorts facts by a key, keeping the order of equal ones.
func sortFacts(fs []Fact, less func(a, b Fact) bool) {
	sort.SliceStable(fs, func(i, j int) bool { return less(fs[i], fs[j]) })
}

// endIDs are the ids of a fact's subject and object.
func endIDs(f Fact) map[string]bool {
	out := map[string]bool{}
	for _, e := range []*factview.Entity{f.Subject, f.Object} {
		if e != nil {
			out[e.ID] = true
		}
	}
	return out
}
