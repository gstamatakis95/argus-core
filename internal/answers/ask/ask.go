// Package ask answers a question in plain words with an answer made only of facts on record, each with its source
// quotes. The steps are rules: understand the question (the entities, properties and classes it names, which anchor the
// read in Postgres, and the time it is about on each axis), read the facts at that point through the search domain's
// read models, select and rank them, number them as citations, and write sentences that each carry a citation number.
// When nothing anchors, the facts come from hybrid search with the ask recipe. A model may write the sentences from the
// same facts and from the passages that fit the question best, and an answer that cites a number it was
// not given is thrown away in favour of the rules answer. Options say what an answer may rest on, and with
// Reflect a model searches several times before it answers.
package ask

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1/askv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Asker answers questions over the scope of a bound search domain.
type Asker struct {
	B     *search.Bound
	Gen   llmgateway.Generator
	Loop  agentloop.Runner // runs Reflect, nil when no model can be asked
	Infer Inferrer         // nil when nothing is worked out by logic
	Docs  Documents        // the live documents, nil when there are none
	Reads Reads            // how far the reading of the sources got, nil when that is not known

	Groups Grouper // groups what an overview read, nil to leave it in one
	Themes Themer  // the themes of the graph, nil when there are none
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

	// Waiting says that somebody waits for the answer. While the search does not answer they get one without it, which
	// says so. Any other answer fails, so that the job that wanted it is tried again.
	Waiting bool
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
	overview *Overview
	hits     []finding // the facts found to score the themes
	unjudged string    // the note that no model judged an overview
	standing *Standing
	vectors  map[string][]float32 // of what was found for an overview, by id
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
	sampled  bool // the facts to count are only those that a search found
	shown    bool // passages are listed already
	lx       *lexicon
	unsure   []string // sentences on parts of the question that may have been meant in another way
	due      *dates   // the time that dates have to fall in, nil when the question does not ask for dates by time
	unread   []string // notes on words that look like a time and could not be read
}

// Ask answers one question, with its outcome and latency reported to telemetry.
func (a *Asker) Ask(ctx context.Context, req Request) (*Answer, error) {
	t0 := time.Now()
	mode := req.Mode
	if mode == "" {
		mode = "rules"
	}
	ctx, stop := fault.Within(ctx, req.Timeout, "The question")
	defer stop()
	ctx, end := telemetry.Span(ctx, "argus.ask", mode, map[string]string{"mode": mode})
	out, err := a.ask(ctx, req)
	err = fault.InTime(ctx, err)
	end(err)
	outcome := "error"
	switch {
	case errors.Is(err, fault.ErrInvalid):
		outcome = "rejected"
	case errors.Is(err, fault.ErrTimeout):
		outcome = "timeout"
	case err == nil:
		outcome = out.Status
	}
	telemetry.Count("argus.ask.questions", 1, map[string]string{"outcome": outcome})
	telemetry.Timed(ctx, "argus.ask.latency", t0, map[string]string{"outcome": outcome})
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
	answer := r.answer
	switch {
	case r.tooEarly():
	case req.Mode == overviewMode:
		answer = r.overviewOf
	case req.Mode == themesMode:
		answer = r.themesOf
	}
	out, err := answer()
	if err == nil && r.lacks(out) {
		out.Notes = append(r.unreadNotes(), out.Notes...)
	}
	return out, err
}

// lacks tells whether an answer leaves the question open for want of facts. One about past knowledge or without facts
// is left alone, because what is unread today says nothing about it.
func (r *run) lacks(out *Answer) bool {
	return r.a.Reads != nil && r.tx == "" && yes(r.req.Facts, true) &&
		(out.Status == statusNone || out.Status == statusPartial)
}

// unreadNotes say which sources no fact could come from yet, so that "nothing on record" is not taken for "it is not
// so". An answer does not fail over them.
func (r *run) unreadNotes() []string {
	n, err := r.a.Reads.Unread(r.ctx)
	if err != nil {
		slog.WarnContext(r.ctx, "how far the reading of the documents got is not known", "error", err)
		return nil
	}
	var out []string
	for _, x := range []struct {
		n    int
		few  bool
		tail string
	}{{n.Waiting, false, "still waiting to be read, so what is in there is not in this answer yet."},
		{n.Never, n.More, "in the sources but never read into facts, because nobody asked for it."},
		{n.Failed, false, "not read into facts, because reading failed. The Sources screen says why."}} {
		if x.n > 0 {
			out = append(out, counted(x.n, x.few, "document")+" "+x.tail)
		}
	}
	if n.Lost > 0 {
		out = append(out, counted(n.Lost, false, "uploaded file")+" not in the sources at all, because the upload "+
			"failed. The Sources screen says why.")
	}
	return out
}

// counted is a number of things with its verb, such as "2 documents are".
func counted(n int, atLeast bool, thing string) string {
	text := fmt.Sprintf("%d %ss are", n, thing)
	if n == 1 {
		text = "1 " + thing + " is"
	}
	if atLeast {
		return "At least " + text
	}
	return text
}

// Reads tells how far the reading of the sources of the context's scope got.
type Reads interface {
	Unread(ctx context.Context) (Unread, error)
}

// Unread counts the sources that no fact could come from yet.
type Unread struct {
	Waiting int  // documents to be read, and files on their way in
	Never   int  // documents that are only read when somebody asks
	More    bool // there may be more than Never says
	Failed  int  // documents that could not be read
	Lost    int  // files whose last upload failed
}

// start checks a question and reads what it is about and at which time.
func (a *Asker) start(ctx context.Context, req Request) (*run, error) {
	r := &run{a: a, ctx: ctx, req: req, t0: time.Now(), rd: &reader{x: a.B.Explorer().Once(), keeps: req.keeps,
		watch: req.Watch.Read}, cites: &cites{},
		status: statusAnswered}
	r.q = strings.TrimSpace(req.Question)
	if r.q == "" {
		return nil, fault.Invalid("ask a question")
	}
	if utf8.RuneCountInString(r.q) > maxQuestion {
		return nil, fault.Invalid("the question is too long (%d characters at most)", maxQuestion)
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
	if err := r.understand(tm); err != nil {
		return nil, err
	}
	for _, t := range tm.rest {
		r.unsure = append(r.unsure, "It left out “"+r.q[t.Span[0]:t.Span[1]]+"”.")
	}
	if len(tm.Unread) > 0 {
		r.unsure = append(r.unsure, "It left out “"+strings.Join(tm.Unread, "” and “")+"”.")
	}
	return r, r.readDates(tm.about)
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
			r.valid = &TimeScope{At: basic.Text(isoDate(at)), Label: nice(at), Source: sourceSameDay}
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
				return fault.Invalid("%s", err.Error())
			}
			w = isoDate(n)
		}
		label := "now"
		if w != "" {
			label = nice(w)
		}
		r.valid = &TimeScope{At: basic.Text(w), Label: label, Source: sourcePerson}
	case r.valid == nil && r.req.ValidAt != "":
		n, err := bitemporal.NormTime(r.req.ValidAt)
		if err != nil {
			return fault.Invalid("%s", err.Error())
		}
		r.valid = &TimeScope{At: basic.Text(isoDate(n)), Label: nice(n), Source: sourceTimeBar}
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
				return fault.Invalid("%s", err.Error())
			}
			k = n
		}
		label := "now"
		if k != "" {
			label = "on " + moment(k)
		}
		r.known = &TimeScope{At: basic.Text(k), Label: label, Source: sourcePerson}
		if r.intent == "changes" {
			r.intent = "lookup"
		}
	case r.known == nil && r.req.TxAt != "":
		n, err := bitemporal.NormTime(r.req.TxAt)
		if err != nil {
			return fault.Invalid("%s", err.Error())
		}
		r.known = &TimeScope{At: basic.Text(n), Label: "on " + moment(n), Source: sourceTimeBar}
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
	r.u.missing = slices.DeleteFunc(r.u.missing, func(n string) bool {
		return slices.ContainsFunc(tm.Unread, func(t string) bool { return strings.Contains(t, n) })
	})
	r.notes = append([]string{}, r.u.Notes...)
	r.pids = map[string]bool{}
	r.interp = Interpretation{Intent: r.intent, Entities: basic.OrEmpty(r.u.Entities), Properties: []PropertyName{},
		Classes: []Name{}, Filter: r.u.Filter, Carried: r.u.Carried, Valid: shown(r.valid), Known: shown(r.known)}
	for _, p := range r.u.Properties {
		r.pids[p.ID] = true
		r.interp.Properties = append(r.interp.Properties,
			PropertyName{ID: p.ID, Label: p.Label, Kind: basic.Text(p.Kind)})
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

// Dates as values: "which missions launch in 2028" asks for launch dates that fall in 2028, not for the ones that were
// on record as true in 2028.

// dates is the time that the values of a date property have to fall in, open where from or to is zero.
type dates struct {
	from, to day
	all      []Fact // what was looked through
	wider    int    // facts that only give a wider time, such as a year when a month was asked for
}

// whereRe finds a question about a place, which a time in it does not turn into one about dates.
var whereRe = regexp.MustCompile(`(?i)^\s*where\b`)

// asksDates tells whether the time in a question may be what dates have to fall in. An entity that something is
// compared with is not what the question is about.
func (r *run) asksDates() bool {
	about := slices.ContainsFunc(r.u.Entities, func(e knowledge.EntityView) bool { return !r.u.against[e.ID] })
	if (about && !r.u.YesNo) || whereRe.MatchString(r.q) {
		return false
	}
	return r.intent == "lookup" || (r.intent == "history" && !historyRe.MatchString(r.q))
}

// readDates has the time of a question pick values when the question names a property that holds dates and no single
// thing, or asks whether the date of one falls in that time. What is on record today is then looked through, or on the
// day that a person set.
func (r *run) readDates(t *timeRef) error {
	onDay := t == nil && todayRe.MatchString(r.q) && !dateWordRe.MatchString(r.q)
	if (t == nil && !onDay) || !r.asksDates() {
		return nil
	}
	keep, err := r.dateProperties()
	if err != nil || len(keep) == 0 {
		return err
	}
	if onDay {
		r.unsure = append(r.unsure, "It read “today” as what is on record now, not as a date to look for.")
		return nil
	}
	if !r.u.YesNo {
		r.compareless(keep[0].Label)
	}
	r.u.Properties, r.pids, r.interp.Properties = keep, map[string]bool{}, nil
	for _, p := range keep {
		r.pids[p.ID] = true
		r.interp.Properties = append(r.interp.Properties,
			PropertyName{ID: p.ID, Label: p.Label, Kind: basic.Text(p.Kind)})
	}
	if r.valid != nil && r.valid.Source == sourceQuestion {
		r.valid, r.vAt, r.vFrom, r.vTo, r.period, r.past = nil, "", "", "", false, false
	}
	r.intent, r.interp.Intent, r.interp.Valid = "lookup", "lookup", shown(r.valid)
	var label string
	r.due, label = datesOf(*t)
	r.scope = " " + label + scopeWords(r.valid, r.known)
	r.notes = append(r.notes, fmt.Sprintf("The time in the question was read as the “%s” to look for.",
		keep[0].Label))
	return nil
}

// dateProperties are the properties that the question names and that hold dates.
func (r *run) dateProperties() ([]knowledge.Property, error) {
	var keep []knowledge.Property
	for _, p := range r.u.Properties {
		ok, err := r.holdsDates(p)
		if err != nil {
			return nil, err
		}
		if ok {
			keep = append(keep, p)
		}
	}
	return keep, nil
}

// compareless takes the entities that something is compared with out of what a question about dates is read to be
// about, and says so, since rules do not look up the date of one thing to compare that of others with it.
func (r *run) compareless(what string) {
	for _, e := range r.u.Entities {
		r.unsure = append(r.unsure, fmt.Sprintf("It did not compare with the %s of %s.", what, e.Name))
	}
	r.u.Entities, r.interp.Entities = nil, []knowledge.EntityView{}
}

// holdsDates tells whether a property holds dates, by its type, or by most of its values when they are text.
func (r *run) holdsDates(p knowledge.Property) (bool, error) {
	if p.Kind != "data" || p.Range == "date" {
		return p.Kind == "data", nil
	}
	fs, err := r.rd.facts(r.ctx, "", r.tx, "all", 200, search.FactQuery{PropertyID: p.ID})
	if err != nil {
		return false, err
	}
	n := 0
	for _, f := range fs {
		if dateIn(value(f), r.today) != nil {
			n++
		}
	}
	return n > 0 && 2*n >= len(fs), nil
}

// lastYearRe finds a year that stands anywhere in a value.
var lastYearRe = regexp.MustCompile(`\b(?:19|20)\d{2}\b`)

// dateIn reads a value that is a date, a month or a year, with at most a few words around it, and is nil for any other.
// Without a year, it is some day of any year.
func dateIn(text string, today day) *timeRef {
	if at, err := time.Parse(time.RFC3339, text); err == nil {
		text = isoDay(at)
	}
	var found *timeRef
	for _, t := range findTimes(text, today) {
		if !t.Now && found == nil {
			found = &t
		}
	}
	if at := lastYearRe.FindStringIndex(text); found == nil && at != nil {
		y, _ := strconv.Atoi(text[at[0]:at[1]])
		found = &timeRef{Start: date(y, 1, 1), End: date(y+1, 1, 1), Span: [2]int{at[0], at[1]}}
	}
	if found == nil || len(text)-(found.Span[1]-found.Span[0]) > 25 {
		return nil
	}
	t := found.cut()
	if t.in != nil {
		t.Start, t.End = date(1, 1, 1), date(9999, 1, 1)
	}
	return &t
}

// datesOf is the time an expression asks dates to fall in, and how an answer says so.
func datesOf(t timeRef) (*dates, string) {
	t = t.cut()
	switch t.Lead {
	case "since", "from":
		return &dates{from: t.Start}, "since " + t.Label
	case "after":
		return &dates{from: t.End}, "after " + t.Label
	case "before":
		return &dates{to: t.Start}, "before " + t.Label
	case "until", "till", "up to", "by":
		return &dates{to: t.End}, "up to " + t.Label
	}
	if t.point() {
		return &dates{from: t.Start, to: t.End}, "on " + t.Label
	}
	return &dates{from: t.Start, to: t.End}, "in " + t.Label
}

// fallIn keeps the facts whose date falls in the time asked for, the earliest first.
func (r *run) fallIn(fs []Fact) []Fact {
	at := map[string]day{}
	from, to := r.due.from, r.due.to
	if to.IsZero() {
		to = date(9999, 1, 1)
	}
	var out []Fact
	for _, f := range fs {
		t := dateIn(value(f), r.today)
		switch {
		case t == nil, !t.End.After(from), !t.Start.Before(to):
		case t.Start.Before(from), t.End.After(to):
			r.due.wider++
		default:
			at[f.ID] = t.Start
			out = append(out, f)
		}
	}
	r.due.all = fs
	sortFacts(out, func(a, b Fact) bool { return at[a.ID].Before(at[b.ID]) })
	if n := r.due.wider; n > 0 {
		r.notes = append(r.notes, fmt.Sprintf("%s left out, because the date on record is not exact enough to tell.",
			counted(n, false, "more fact")))
	}
	return out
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
	if r.lost() {
		r.cand, r.raw = r.mentioning(r.cand), r.mentioning(r.raw)
	}
	r.narrow()
	u := r.u
	if len(r.cand) == 0 || (r.relaxed && r.intent != "history") {
		return r.nothing()
	}
	oneData := len(u.Properties) == 1 && u.Properties[0].Kind == "data"
	if u.Count && (!oneData || r.due != nil) {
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
	case r.lost():
		return nil, false, nil
	case r.intent == "changes":
		out, err := r.changes()
		return out, true, err
	case r.orders():
		out, err := r.stands()
		return out, true, err
	case r.lists():
		out, err := r.entityList()
		return out, true, err
	default:
		return nil, false, nil
	}
	out, err := r.finish()
	return out, true, err
}

// orders tells whether the question wants things put in order.
func (r *run) orders() bool {
	return r.u.standing != nil && r.due == nil && r.u.Filter == nil && r.intent == "lookup"
}

// lists tells whether the question asks for the things of a kind and nothing else.
func (r *run) lists() bool {
	u := r.u
	return r.due == nil && len(u.Entities) == 0 && len(u.Classes) > 0 && u.Filter == nil &&
		(len(u.Properties) == 0 || u.Listing && !u.Count)
}

// lost tells whether the question is only about names that nothing on record goes by.
func (r *run) lost() bool {
	return len(r.u.missing) > 0 && len(r.u.Entities) == 0
}

// unknown says which names of the question nothing on record goes by.
func (r *run) unknown() string {
	return "Nothing on record is called “" + strings.Join(r.u.missing, "” or “") + "”"
}

// mentioning keeps the facts in which a name stands that is no entity, such as one inside a text.
func (r *run) mentioning(fs []Fact) []Fact {
	return slices.DeleteFunc(fs, func(f Fact) bool {
		text := " " + strings.Join(key(f.Subject.Name), " ") + " | " + strings.Join(key(value(f)), " ") + " "
		return !slices.ContainsFunc(r.u.missing, func(name string) bool {
			return strings.Contains(text, " "+strings.Join(key(name), " ")+" ")
		})
	})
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
	is := "are"
	if total == 1 {
		is = "is"
	}
	more := ""
	if total > len(names) {
		more = " and more"
	}
	r.lines = append(r.lines, fmt.Sprintf("There %s **%d** %s on record%s: %s%s.", is, total,
		severalOf(label, total), r.scope, strings.Join(names, ", "), more))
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
		Status: r.status, Interpretation: r.interp, Citations: basic.OrEmpty(r.cites.list), Compare: r.compare,
		Overview: r.overview, Standing: r.standing, Broad: r.broad(),
		Timeline: r.timeline, Ambiguous: basic.OrEmpty(r.u.Ambiguous),
		Notes: basic.OrEmpty(r.notes), More: r.more,
		Followups: basic.OrEmpty(followups(r.u, r.interp, r.status, r.first, r.tday, r.lead)), Context: next,
		Stats: stats,
		today: r.tday}
	switch {
	case reflects:
		return out, r.reflect(out)
	case r.req.Reflect:
		out.WriterNote = r.whyRules() + " This is what one look at every kind of source gives."
	case r.req.Judge:
		r.judge(out)
		err = r.recount(out)
	case r.wantsModel():
		r.rewrite(out)
		err = r.recount(out)
	}
	if !r.surveys() {
		r.doubt(out)
	}
	return out, err
}

// recount counts again after a model has worked. When the time is over, only how long it took is new.
func (r *run) recount(out *Answer) (err error) {
	if fault.Late(r.ctx) {
		out.Stats.TookMS = r.took()
		return nil
	}
	out.Stats, err = r.stats()
	return err
}

// Being unsure. An answer by rules counts as answered only when every part of the question was used. What was not used,
// or may have been meant in another way, is told in a note in front of the others, and the answer is then partial.

var (
	whoRe = regexp.MustCompile(`(?i)\bwho(?:m|se)?\b`)
	// eventRe finds what happens at one time, which a fact that held at that time says nothing about.
	eventRe = regexp.MustCompile(`(?i)\b(?:opened|closed|created|signed|started|began|launched|joined|left|raised|` +
		`reported|hired|bought|founded|added|filed|renewed|cancell?ed|moved|switched|subscribed|appointed|awarded|` +
		`built|released|published|arrived|ended)\b`)
	dateWordRe = regexp.MustCompile(`(?i)\bdates?\b`)
	todayRe    = regexp.MustCompile(`(?i)\btoday\b`)
	// whoWords are the words by which a class is one of people or of those who act like them.
	whoWords = wordSet(`person people human individual employee staff member agent user customer client contact company
organization organisation agency team vendor supplier partner account group firm institution department`)
)

// doubt marks an answer by rules as partial when a part of the question was not used, and says which.
func (r *run) doubt(out *Answer) {
	if out.Status != statusAnswered || out.Writer != writerRules || r.lost() {
		return
	}
	var why []string
	if len(r.u.missing) > 0 {
		why = append(why, r.unknown()+", so this answer leaves that out.")
	}
	fs := r.cites.said
	if over := r.spare(fs); len(over) > 0 {
		why = append(why, "It could do nothing with “"+strings.Join(over, "” and “")+"”.")
	}
	why = append(why, r.unsure...)
	if len(r.pids) > 0 && whoRe.MatchString(r.q) && slices.ContainsFunc(fs, r.nobody) {
		why = append(why, "The question asks who, and not every fact here names somebody.")
	}
	dated := func(f Fact) bool { return dateIn(value(f), r.today) != nil }
	if whereRe.MatchString(r.q) && slices.ContainsFunc(fs, dated) {
		why = append(why, "The question asks where, and not every fact here names a place.")
	}
	if e := eventRe.FindString(r.q); e != "" && r.heldOnly(fs) {
		why = append(why, fmt.Sprintf("It looked for what held%s, not for what was %s then.", r.scope,
			strings.ToLower(e)))
	}
	if len(why) > 0 {
		out.Status = statusPartial
		out.Notes = append([]string{"Ask is not sure that it read the whole question. " + strings.Join(why, " ")},
			out.Notes...)
	}
}

// spare are the words of the question that made no difference to the facts of an answer. A word that all of them have
// is answered, and one that only some of them have was not used to pick them.
func (r *run) spare(fs []Fact) []string {
	in := map[string]int{}
	for _, f := range fs {
		for w := range factWords(f) {
			in[w]++
		}
	}
	named := len(r.u.Entities) > 0 || len(r.pids) > 0 || len(r.u.Classes) > 0
	var out []string
	for _, w := range append(slices.Clone(r.u.strange), r.u.loose...) {
		n := in[w.s]
		used := n > 0 && (n == len(fs) || !named)
		if slices.Contains(r.u.loose, w) {
			used = n == 0 || n == len(fs)
		}
		if !used && !r.partOfName(w) && !slices.Contains(out, w.raw) {
			out = append(out, w.raw)
		}
	}
	return out
}

// partOfName tells whether a word belongs to the name of something the question was read to be about, as 2 does in
// Artemis 2 for Artemis II.
func (r *run) partOfName(w *word) bool {
	return slices.ContainsFunc(r.u.Entities, func(e knowledge.EntityView) bool {
		return r.lx.byAlias[w.n][e.ID] || r.lx.like(w.n, key(e.Name))
	})
}

// nobody tells whether no end of a fact that the question does not name is somebody.
func (r *run) nobody(f Fact) bool {
	var some []string
	for _, c := range r.lx.classes {
		if slices.ContainsFunc(c.forms, func(f []string) bool {
			return slices.ContainsFunc(f, func(w string) bool { return whoStems[w] })
		}) {
			some = append(some, c.c.ID)
		}
	}
	if f.Object == nil && !strings.ContainsFunc(value(f), unicode.IsDigit) {
		return false
	}
	for _, e := range []*knowledge.EntityView{f.Subject, f.Object} {
		if e == nil || slices.ContainsFunc(r.u.Entities, func(x knowledge.EntityView) bool { return x.ID == e.ID }) {
			continue
		}
		if slices.ContainsFunc(some, func(c string) bool { return r.lx.O.IsA(e.ClassID, c) }) {
			return false
		}
	}
	return len(some) > 0
}

// heldOnly tells whether one of the facts held at the time the question gives and did not begin then.
func (r *run) heldOnly(fs []Fact) bool {
	if r.due != nil || r.valid == nil || r.valid.Source != sourceQuestion || r.interp.Intent == "changes" {
		return false
	}
	from, to := r.vFrom, r.vTo
	if r.vAt != "" {
		from, to = r.vAt, r.vAt+"T"
	}
	return slices.ContainsFunc(fs, func(f Fact) bool {
		at := isoDate(string(f.ValidFrom))
		return at < from || (to != "" && at >= to)
	})
}

// took is how long the answer has taken so far, in milliseconds.
func (r *run) took() float64 {
	return float64(time.Since(r.t0).Microseconds()) / 1000
}

// stats counts the cited facts, quotes, sources and reviewed facts, dating each fact from its first version.
func (r *run) stats() (Stats, error) {
	out := Stats{Engine: "postgres", Reads: basic.OrEmpty(r.rd.reads)}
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
		c.LearnedAt = basic.Text(least)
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
	for _, e := range []*knowledge.EntityView{f.Subject, f.Object} {
		if e != nil {
			out[e.ID] = true
		}
	}
	return out
}

// Reading the time a question is about. A question can name a time on either axis: "which plan was Acme on in March" is
// about the world (valid time), "what did we believe in March" about our own knowledge (transaction time), and both can
// appear in one question. The expressions are found, turned into dates relative to today and given an axis by rules
// only, the same answer every time.

var monthNames = []string{"january", "february", "march", "april", "may", "june", "july", "august", "september",
	"october", "november", "december"}

// months maps month names and abbreviations to their number.
var months = func() map[string]int {
	m := map[string]int{}
	for i, n := range monthNames {
		m[n] = i + 1
		m[n[:3]] = i + 1
	}
	m["sept"] = 9
	return m
}()

// monthAlt is the alternation of month words, longest first.
var monthAlt = func() string {
	ks := make([]string, 0, len(months))
	for k := range months {
		ks = append(ks, k)
	}
	sort.SliceStable(ks, func(i, j int) bool {
		if len(ks[i]) != len(ks[j]) {
			return len(ks[i]) > len(ks[j])
		}
		return ks[i] < ks[j]
	})
	return strings.Join(ks, "|")
}()

var numWords = map[string]int{"a": 1, "an": 1, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6,
	"seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12}

var ordWords = map[string]int{"first": 1, "1st": 1, "second": 2, "2nd": 2, "third": 3, "3rd": 3, "fourth": 4,
	"4th": 4}

var (
	beliefRe = regexp.MustCompile(`(?i)\b(?:we|you|the (?:system|graph|knowledge base|record|records|agents?))\s+` +
		`(?:\w+\s+)?(?:believe[ds]?|know|knew|known|think|thought|understand|understood|record(?:ed)?|` +
		`say|said|show(?:ed)?|assumed?)\b|` +
		`\bthe (?:system|graph|knowledge base|record|records|agents?)\s+(?:\w+\s+)?(?:ha[ds]|have|held|hold)\b|` +
		`\b(?:we|you)\s+(?:\w+\s+)?(?:ha[ds]|have|held|hold)\b[^.?!]*?\b(?:down as|` +
		`in (?:the|our) (?:graph|system|knowledge base|records?))\b|` +
		`\b(?:believed|on record|recorded|as (?:we )?(?:knew|known|understood|recorded)|as known)\b|` +
		`\b(?:our|the system'?s?) (?:knowledge|records?|understanding|beliefs?|view)\b`)
	changesRe = regexp.MustCompile(`(?i)\bwhat(?:'s| is| was| has| have)?\s+(?:been\s+)?(?:changed|corrected|` +
		`updated|learned|learnt|added)\b|\bwhat(?:'s| is| was| has been| have been)\s+new\b|` +
		`\bwhat\s+new\s+(?:facts?|knowledge|entit(?:y|ies))\b|` +
		`\bwhat (?:did|have) we (?:learn(?:ed|t)?|correct(?:ed)?|add(?:ed)?|chang(?:e|ed))\b|\bwhat changed\b`)
	historyRe = regexp.MustCompile(`(?i)\b(?:history|over time|timeline|evolv\w+|chang(?:e|ed|es|ing) over|` +
		`how (?:did|has|have) .{1,60} chang(?:e|ed)|every (?:value|plan|change)|all the (?:values|changes)|` +
		`ever (?:been|had|on|use[ds]?))\b`)
	// leadRe takes the words before a time apart: how the question looks at it, and which end of it is meant.
	leadRe = regexp.MustCompile(`(?i)(?:\b(since|after|before|until|till|up to|by|as of|from)\s+)?(?:the\s+)?` +
		`(?:\b(end of|start of|beginning of|early|late)\s+)?(?:the\s+)?$`)
	isoDayRe   = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	isoMonthRe = regexp.MustCompile(`\b((?:19|20)\d{2})-(0[1-9]|1[0-2])\b`)
	dayMonRe   = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)?\s+(?:of\s+)?(` + monthAlt +
		`)\b\.?(?:\s*,?\s*(\d{4}))?`)
	monDayRe  = regexp.MustCompile(`(?i)\b(` + monthAlt + `)\b\.?\s+(\d{1,2})(?:st|nd|rd|th)?(?:\s*,?\s*(\d{4}))?`)
	monthRe   = regexp.MustCompile(`(?i)\b(?:(last|this|next)\s+)?(` + monthAlt + `)\b\.?(?:\s+(?:of\s+)?(\d{4}))?`)
	quarterRe = regexp.MustCompile(`(?i)\b(?:Q([1-4])|(first|second|third|fourth|1st|2nd|3rd|4th)\s+quarter)` +
		`(?:\s+(?:of\s+)?(\d{4}))?\b`)
	relUnitRe = regexp.MustCompile(`(?i)\b(last|this|previous|past|next)\s+(week|month|quarter|year)\b`)
	relManyRe = regexp.MustCompile(`(?i)\b(last|previous|past|next)\s+(` + countAlt +
		`)\s+(day|week|month|quarter|year)s?\b`)
	agoRe     = regexp.MustCompile(`(?i)\b(` + countAlt + `)\s+(day|week|month|quarter|year)s?\s+ago\b`)
	nextDayRe = regexp.MustCompile(`(?i)\b(yesterday|tomorrow)\b`)
	yearRe    = regexp.MustCompile(`(?i)\b(?:in|during|of|for|since|before|after|by|until|from|between|early|late)\s+` +
		`((?:19|20)\d{2})\b`)
	toYearRe = regexp.MustCompile(`(?i)(?:\b(?:and|to|through|until|till)\s+|[-–]\s*)((?:19|20)\d{2})\b`)
	tailRe   = regexp.MustCompile(`^-\d`)
	nowRe    = regexp.MustCompile(`(?i)\b(?:today|right now|now|currently|at present|presently|` +
		`at the moment|these days)\b`)
	abbrCtxRe  = regexp.MustCompile(`(?i)\b(?:in|of|since|during|until|by|before|after|from|to|between)\s+$`)
	mayDayRe   = regexp.MustCompile(`(?i)\b(?:on|since|until|till|by|before|after|from|to|between|and)\s+(?:the\s+)?$`)
	abbrevWord = map[string]bool{"mar": true, "jan": true, "dec": true, "sep": true, "oct": true, "nov": true,
		"aug": true, "jul": true, "jun": true, "apr": true, "feb": true, "sept": true}
)

// countAlt is the alternation of the numbers that a stretch of time is given in.
const countAlt = `\d{1,3}|a|an|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve`

// day is a calendar day.
type day = time.Time

// date makes a day.
func date(y, m, d int) day {
	return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
}

// validDate makes a day only when it exists.
func validDate(y, m, d int) (day, bool) {
	t := date(y, m, d)
	return t, t.Day() == d && int(t.Month()) == m && t.Year() == y
}

// timeRef is one time expression: the half-open range of days [start, end) it names and where it is.
type timeRef struct {
	Start, End day
	Label      string
	Span       [2]int
	Now        bool
	Lead       string // how the question looks at it, such as since or before
	Edge       string // which part of it is meant, such as end of or early
	First      string // the labels of both ends, for a range of two expressions
	Last       string
	in         naming // the same expression in another year, nil when its words give the year
}

// naming is what an expression without a year names in a year: the range of days and its label.
type naming func(year int) (day, day, string)

// inYear is the expression in another year.
func (r timeRef) inYear(y int) timeRef {
	r.Start, r.End, r.Label = r.in(y)
	return r
}

// cut narrows the expression to its first or last day when only that end is meant, and to its first or last third when
// the question says early or late.
func (r timeRef) cut() timeRef {
	switch r.Edge {
	case "end of":
		r.Start, r.Label = r.End.AddDate(0, 0, -1), "the end of "+r.Label
	case "start of", "beginning of":
		r.End, r.Label = r.Start.AddDate(0, 0, 1), "the start of "+r.Label
	case "early":
		r.End, r.Label = r.third(r.Start, 1), "early "+r.Label
	case "late":
		r.Start, r.Label = r.third(r.End, -1), "late "+r.Label
	}
	return r
}

// third moves a day by a third of the expression, ahead or back: four months for a year, one month for a quarter, ten
// days for a month.
func (r timeRef) third(d day, sign int) day {
	months := (r.End.Year()-r.Start.Year())*12 + int(r.End.Month()) - int(r.Start.Month())
	if months >= 3 {
		return shiftMonths(d, sign*months/3)
	}
	days := int(r.End.Sub(r.Start).Hours()) / 24
	return d.AddDate(0, 0, sign*max(1, days/3))
}

// point tells whether the range is one day.
func (r timeRef) point() bool {
	return r.End.Sub(r.Start) == 24*time.Hour
}

// fmtDay writes a day as 1 Mar 2026.
func fmtDay(d day) string {
	return fmt.Sprintf("%d %s %d", d.Day(), d.Month().String()[:3], d.Year())
}

// monthRange is the month of a day as [first, first of next).
func monthRange(y, m int) (day, day) {
	return date(y, m, 1), date(y, m, 1).AddDate(0, 1, 0)
}

// shiftMonths moves a day by n months, keeping the day within the month.
func shiftMonths(d day, n int) day {
	k := d.Year()*12 + int(d.Month()) - 1 + n
	y, m := k/12, k%12
	if m < 0 {
		y, m = y-1, m+12
	}
	last := date(y, m+1, 1).AddDate(0, 1, -1).Day()
	return date(y, m+1, min(d.Day(), last))
}

// quarterRange is a quarter as [first day, first day of the next).
func quarterRange(y, q int) (day, day) {
	a := date(y, 3*q-2, 1)
	return a, shiftMonths(a, 3)
}

// finder collects the expressions of one text without overlaps.
type finder struct {
	text  string
	today day
	out   []timeRef
	taken [][2]int
}

// free tells whether a span overlaps nothing taken.
func (f *finder) free(a, b int) bool {
	for _, t := range f.taken {
		if b > t[0] && a < t[1] {
			return false
		}
	}
	return true
}

// add records an expression with the lead words in front of it.
func (f *finder) add(a, b int, r timeRef) {
	m := leadRe.FindStringSubmatch(f.text[max(0, a-40):a])
	r.Span, r.Edge = [2]int{a, b}, strings.ToLower(m[2])
	r.Lead = cmp.Or(strings.ToLower(m[1]), r.Lead)
	f.taken = append(f.taken, r.Span)
	f.out = append(f.out, r)
}

// addNamed records an expression that can have a year in its text. Without one it is of the year y.
func (f *finder) addNamed(a, b int, year string, y int, in naming) {
	r := timeRef{in: in}
	if year != "" {
		y, _ = strconv.Atoi(year)
	}
	if r = r.inYear(y); year != "" {
		r.in = nil
	}
	f.add(a, b, r)
}

// addDay records a day.
func (f *finder) addDay(a, b int, d day) {
	f.add(a, b, timeRef{Start: d, End: d.AddDate(0, 0, 1), Label: fmtDay(d)})
}

// yearFor is the year meant by a month without one: the latest that is not in the future ("last": strictly
// before this month, "next": the next one).
func (f *finder) yearFor(month, dd int, word string) int {
	y := f.today.Year()
	tm, td := int(f.today.Month()), f.today.Day()
	switch strings.ToLower(word) {
	case "next":
		if month > tm || (month == tm && dd > td) {
			return y
		}
		return y + 1
	case "last":
		if month < tm {
			return y
		}
		return y - 1
	case "this":
		return y
	}
	if month < tm || (month == tm && dd <= td) {
		return y
	}
	return y - 1
}

// group returns a submatch, empty when it did not take part.
func group(text string, m []int, i int) string {
	if m[2*i] < 0 {
		return ""
	}
	return text[m[2*i]:m[2*i+1]]
}

// findTimes finds every time expression in the text, left to right, without overlaps. Two that are the ends of one
// range are one expression.
func findTimes(text string, today day) []timeRef {
	f := &finder{text: text, today: today}
	f.isoDays()
	f.isoMonths()
	f.dayMonths()
	f.quarters()
	f.monthsOf()
	f.relMany()
	f.relUnits()
	f.agos()
	f.nextDays()
	f.years()
	for _, m := range nowRe.FindAllStringIndex(text, -1) {
		if f.free(m[0], m[1]) {
			f.add(m[0], m[1], timeRef{Start: today, End: today.AddDate(0, 0, 1), Label: "now", Now: true})
		}
	}
	return f.ranges()
}

// isoDays finds 2026-03-01.
func (f *finder) isoDays() {
	for _, m := range isoDayRe.FindAllStringSubmatchIndex(f.text, -1) {
		y, _ := strconv.Atoi(group(f.text, m, 1))
		mo, _ := strconv.Atoi(group(f.text, m, 2))
		dd, _ := strconv.Atoi(group(f.text, m, 3))
		if d, ok := validDate(y, mo, dd); ok {
			f.addDay(m[0], m[1], d)
		}
	}
}

// isoMonths finds 2026-03.
func (f *finder) isoMonths() {
	for _, m := range isoMonthRe.FindAllStringSubmatchIndex(f.text, -1) {
		if f.free(m[0], m[1]) && !tailRe.MatchString(f.text[m[1]:]) && !strings.HasSuffix(f.text[:m[0]], "-") {
			mo, _ := strconv.Atoi(group(f.text, m, 2))
			f.addNamed(m[0], m[1], group(f.text, m, 1), 0, monthIn(mo))
		}
	}
}

// monthIn names a month in a year.
func monthIn(month int) naming {
	return func(y int) (day, day, string) {
		a, b := monthRange(y, month)
		return a, b, fmt.Sprintf("%s %d", time.Month(month), y)
	}
}

// dayMonths finds 1 March 2026 and March 1st, 2026.
func (f *finder) dayMonths() {
	for _, p := range []struct {
		re              *regexp.Regexp
		dayG, monG, yrG int
		guard           bool
	}{{dayMonRe, 1, 2, 3, false}, {monDayRe, 2, 1, 3, true}} {
		for _, m := range p.re.FindAllStringSubmatchIndex(f.text, -1) {
			dayEnd := m[2*p.dayG+1]
			if p.guard && group(f.text, m, p.yrG) == "" && m[1] < len(f.text) && isDigit(f.text[m[1]]) {
				continue
			}
			if p.guard && dayEnd < len(f.text) && isDigit(f.text[dayEnd]) {
				continue
			}
			if !f.free(m[0], m[1]) || f.isVerb(m, p.dayG, p.monG, p.yrG) {
				continue
			}
			mon, yr := months[strings.ToLower(group(f.text, m, p.monG))], group(f.text, m, p.yrG)
			dd, _ := strconv.Atoi(group(f.text, m, p.dayG))
			y := f.yearFor(mon, dd, "")
			if yr != "" {
				y, _ = strconv.Atoi(yr)
			}
			if _, ok := validDate(y, mon, dd); ok {
				f.addNamed(m[0], m[1], yr, y, func(y int) (day, day, string) {
					d := date(y, mon, dd)
					return d, d.AddDate(0, 0, 1), fmtDay(d)
				})
			}
		}
	}
}

// isVerb tells whether the month of a day is the verb: "which of the 2 may have changed" names no day. A small "may"
// is the month after a word such as "on", in an ordinal such as "2nd may", or with a year.
func (f *finder) isVerb(m []int, dayG, monG, yrG int) bool {
	after := f.text[m[2*dayG+1]:m[1]]
	ordinal := after != "" && unicode.IsLetter(rune(after[0]))
	return group(f.text, m, monG) == "may" && group(f.text, m, yrG) == "" && !ordinal &&
		!mayDayRe.MatchString(f.text[:m[0]])
}

// isDigit tells whether a byte is an ASCII digit.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// monthsOf finds March, last March and March 2026, "may" the verb and lone lower-case abbreviations are skipped.
func (f *finder) monthsOf() {
	for _, m := range monthRe.FindAllStringSubmatchIndex(f.text, -1) {
		raw, mod, yr := group(f.text, m, 2), group(f.text, m, 1), group(f.text, m, 3)
		word := strings.ToLower(raw)
		if !f.free(m[0], m[1]) || (mod == "" && yr == "" && f.doubtful(raw, m[0])) {
			continue
		}
		y := f.yearFor(months[word], 1, mod)
		if mod != "" && yr == "" {
			yr = strconv.Itoa(y)
		}
		f.addNamed(m[0], m[1], yr, y, monthIn(months[word]))
	}
}

// doubtful tells whether a word is more likely no month: "may", and small abbreviations such as "mar", unless the words
// before it lead to a time.
func (f *finder) doubtful(raw string, at int) bool {
	word := strings.ToLower(raw)
	if word != "may" && (!abbrevWord[word] || raw != word) {
		return false
	}
	return !abbrCtxRe.MatchString(f.text[:at]) && (word != "may" || !strings.HasSuffix(f.text[:at], "for ")) &&
		!f.closesRange(at)
}

// quarters finds Q2, the second quarter and Q2 2026.
func (f *finder) quarters() {
	for _, m := range quarterRe.FindAllStringSubmatchIndex(f.text, -1) {
		if !f.free(m[0], m[1]) {
			continue
		}
		q := ordWords[strings.ToLower(group(f.text, m, 2))]
		if g := group(f.text, m, 1); g != "" {
			q, _ = strconv.Atoi(g)
		}
		y := f.today.Year()
		if a, _ := quarterRange(y, q); a.After(f.today) {
			y--
		}
		f.addNamed(m[0], m[1], group(f.text, m, 3), y, func(y int) (day, day, string) {
			a, b := quarterRange(y, q)
			return a, b, fmt.Sprintf("Q%d %d", q, y)
		})
	}
}

// relUnits finds last week, this month, next quarter and last year.
func (f *finder) relUnits() {
	t := f.today
	for _, m := range relUnitRe.FindAllStringSubmatchIndex(f.text, -1) {
		if !f.free(m[0], m[1]) {
			continue
		}
		word, n := strings.ToLower(group(f.text, m, 1)), -1
		switch word {
		case "this":
			n = 0
		case "next":
			n = 1
		default:
			word = "last"
		}
		r := timeRef{}
		switch strings.ToLower(group(f.text, m, 2)) {
		case "week":
			r.Start = t.AddDate(0, 0, 7*n-(int(t.Weekday())+6)%7)
			r.End, r.Label = r.Start.AddDate(0, 0, 7), word+" week (from "+fmtDay(r.Start)+")"
		case "month":
			a := shiftMonths(date(t.Year(), int(t.Month()), 1), n)
			r.Start, r.End, r.Label = monthIn(int(a.Month()))(a.Year())
		case "quarter":
			a := shiftMonths(date(t.Year(), int(t.Month()), 1), 3*n)
			q := (int(a.Month())-1)/3 + 1
			r.Start, r.End = quarterRange(a.Year(), q)
			r.Label = fmt.Sprintf("Q%d %d", q, a.Year())
		default:
			r = yearRef(t.Year() + n)
		}
		f.add(m[0], m[1], r)
	}
}

// yearRef is a whole year.
func yearRef(y int) timeRef {
	return timeRef{Start: date(y, 1, 1), End: date(y+1, 1, 1), Label: strconv.Itoa(y)}
}

// count reads a number in digits or as a word.
func count(w string) int {
	if n, err := strconv.Atoi(w); err == nil {
		return n
	}
	return numWords[strings.ToLower(w)]
}

// shift moves a day by n units.
func shift(d day, n int, unit string) day {
	switch strings.ToLower(unit) {
	case "day":
		return d.AddDate(0, 0, n)
	case "week":
		return d.AddDate(0, 0, 7*n)
	case "quarter":
		return shiftMonths(d, 3*n)
	case "year":
		return shiftMonths(d, 12*n)
	}
	return shiftMonths(d, n)
}

// relMany finds the last 3 months, which reach until now, and the next two weeks. "The last 3 months of 2025" are not
// read.
func (f *finder) relMany() {
	for _, m := range relManyRe.FindAllStringSubmatchIndex(f.text, -1) {
		if !f.free(m[0], m[1]) || strings.HasPrefix(f.text[m[1]:], " of ") {
			continue
		}
		n, unit := count(group(f.text, m, 2)), group(f.text, m, 3)
		r := timeRef{Start: f.today, End: shift(f.today, n, unit).AddDate(0, 0, 1),
			Label: "the " + strings.ToLower(f.text[m[0]:m[1]])}
		if !strings.EqualFold(group(f.text, m, 1), "next") {
			r.Start, r.End, r.Lead = shift(f.today, -n, unit), f.today.AddDate(0, 0, 1), "since"
			r.Label = fmtDay(r.Start)
		}
		f.add(m[0], m[1], r)
	}
}

// agos finds two weeks ago and three months ago.
func (f *finder) agos() {
	for _, m := range agoRe.FindAllStringSubmatchIndex(f.text, -1) {
		if f.free(m[0], m[1]) {
			f.addDay(m[0], m[1], shift(f.today, -count(group(f.text, m, 1)), group(f.text, m, 2)))
		}
	}
}

// nextDays finds yesterday and tomorrow.
func (f *finder) nextDays() {
	for _, m := range nextDayRe.FindAllStringIndex(f.text, -1) {
		if f.free(m[0], m[1]) {
			n := 1
			if strings.EqualFold(f.text[m[0]:m[1]], "yesterday") {
				n = -1
			}
			f.addDay(m[0], m[1], f.today.AddDate(0, 0, n))
		}
	}
}

// years finds "in 2025" and the like, and the year that ends a range. The year alone is the expression.
func (f *finder) years() {
	for _, re := range []*regexp.Regexp{yearRe, toYearRe} {
		for _, m := range re.FindAllStringSubmatchIndex(f.text, -1) {
			rest := f.text[m[1]:min(len(f.text), m[1]+5)]
			part := tailRe.MatchString(rest) && !toYearRe.MatchString(rest)
			if part || !f.free(m[2], m[3]) || (re == toYearRe && !f.closesRange(m[2])) {
				continue
			}
			y, _ := strconv.Atoi(group(f.text, m, 1))
			f.add(m[2], m[3], yearRef(y))
		}
	}
}

// endInstant is the last microsecond before a day begins, as the store writes instants.
func endInstant(d day) string {
	return d.Add(-time.Microsecond).Format("2006-01-02T15:04:05.000000") + "+00:00"
}

// startInstant is the first instant of a day.
func startInstant(d day) string {
	return d.Format("2006-01-02T15:04:05.000000") + "+00:00"
}

// isoDay writes a day as 2026-03-01.
func isoDay(d day) string {
	return d.Format("2006-01-02")
}

// TimeScope is a day or a period on one time axis. At is the day or instant, From and To are the ends of a period.
type TimeScope struct {
	At     basic.Text `json:"at"`
	From   basic.Text `json:"from"`
	To     basic.Text `json:"to"`
	Label  string     `json:"label"`
	Source string     `json:"source"`
}

// QuestionTime is what a question says about time: when in the world, as known when, what kind of answer it wants, the
// parts of the text that say so and the words that look like a time and could not be read. Valid and Known are nil when
// the question does not say.
type QuestionTime struct {
	Valid  *TimeScope
	Known  *TimeScope
	Intent string
	Spans  [][2]int
	Unread []string
	about  *timeRef  // the expression behind Valid
	rest   []timeRef // those that nothing was read by
}

// Where a time scope comes from: the words of the question, the person's own choice, the time bar of the screen, the
// day knowledge is read at when the question names no day in the world, or nowhere.
const (
	sourceQuestion = "question"
	sourcePerson   = "you"
	sourceTimeBar  = "time bar"
	sourceSameDay  = "same day as the knowledge"
	sourceDefault  = "default"
)

// ReadTime is the time scope of a question: valid (a day "at", or a period "from"/"to"), known (an instant
// "at", and "from" for a question about changes), the intent (lookup, history or changes) and the spans read.
func ReadTime(question string, today day) QuestionTime {
	refs := findTimes(question, today)
	belief, changes := beliefRe.FindStringIndex(question), changesRe.FindStringIndex(question)
	intent := "lookup"
	if changes != nil {
		intent = "changes"
	} else if historyRe.MatchString(question) {
		intent = "history"
	}
	txIdx := txRef(refs, belief, changes)
	out := QuestionTime{Intent: intent, Unread: unreadTimes(question, refs)}
	for _, r := range refs {
		out.Spans = append(out.Spans, r.Span)
	}
	tomorrow := today.AddDate(0, 0, 1)
	if txIdx >= 0 {
		out.Known = knownOf(refs[txIdx], changes != nil, intent, tomorrow)
	}
	var valid []timeRef
	explicitNow := false
	for i, r := range refs {
		if i == txIdx {
			continue
		}
		if r.Now {
			explicitNow = true
			continue
		}
		valid = append(valid, r)
	}
	switch {
	case len(valid) > 0:
		v, hist := validOf(valid[0])
		out.Valid, out.about, out.rest = v, &valid[0], valid[1:]
		if hist && intent == "lookup" {
			out.Intent = "history"
		}
	case explicitNow:
		out.Valid = &TimeScope{Label: "now", Source: sourceQuestion}
	}
	return out
}

// txRef picks the expression about our knowledge: with belief or change words, the dated one nearest them.
func txRef(refs []timeRef, belief, changes []int) int {
	cue := belief
	if cue == nil {
		cue = changes
	}
	if cue == nil {
		return -1
	}
	best, bestD := -1, 0
	for i, r := range refs {
		if r.Now {
			continue
		}
		d := min(basic.Abs(r.Span[0]-cue[0]), basic.Abs(r.Span[1]-cue[0]))
		if best < 0 || d < bestD || (d == bestD && r.Span[0] < refs[best].Span[0]) {
			best, bestD = i, d
		}
	}
	return best
}

// knownOf is the moment of knowledge an expression names.
func knownOf(r timeRef, changes bool, intent string, tomorrow day) *TimeScope {
	since := r.Lead == "since" || r.Lead == "after" || r.Lead == "from"
	if (changes || since) && intent == "changes" {
		return changeWindow(r, since, tomorrow)
	}
	r = r.cut()
	switch {
	case changes || since:
		var at string
		if r.End.Before(tomorrow) {
			at = endInstant(r.End)
		}
		return &TimeScope{At: basic.Text(at), Label: "after " + r.Label, Source: sourceQuestion}
	case r.Lead == "before":
		return &TimeScope{At: basic.Text(endInstant(r.Start)), Label: "just before " + r.Label, Source: sourceQuestion}
	case !r.End.Before(tomorrow):
		return &TimeScope{Label: "now", Source: sourceQuestion}
	}
	label := "at the end of " + cmp.Or(r.Last, r.Label)
	switch {
	case r.point() && r.Edge != "":
		label = "at " + r.Label
	case r.point():
		label = "on " + r.Label
	}
	return &TimeScope{At: basic.Text(endInstant(r.End)), Label: label, Source: sourceQuestion}
}

// changeWindow is the window of knowledge a question about changes names.
func changeWindow(r timeRef, since bool, tomorrow day) *TimeScope {
	if r.Lead != "" || r.Edge == "early" || r.Edge == "late" {
		r = r.cut()
	}
	switch r.Lead {
	case "after":
		return &TimeScope{From: basic.Text(startInstant(r.End)), Label: "after " + r.Label, Source: sourceQuestion}
	case "before":
		return &TimeScope{At: basic.Text(endInstant(r.Start)), Label: "before " + r.Label,
			Source: sourceQuestion}
	}
	var at string
	label := "during " + r.Label
	if !r.End.Before(tomorrow) || since {
		label = "since " + cmp.Or(r.First, r.Label)
	}
	if r.End.Before(tomorrow) && !since {
		at = endInstant(r.End)
	}
	return &TimeScope{From: basic.Text(startInstant(r.Start)), At: basic.Text(at), Label: label, Source: sourceQuestion}
}

// validOf is the day or period in the world an expression names, and whether it opens a history ("since").
func validOf(r timeRef) (*TimeScope, bool) {
	r = r.cut()
	switch r.Lead {
	case "since", "after", "from":
		from := r.Start
		if r.Lead == "after" {
			from = r.End
		}
		return &TimeScope{From: basic.Text(isoDay(from)), Label: "since " + r.Label, Source: sourceQuestion}, true
	case "before", "until", "till", "up to", "by":
		d := r.End.AddDate(0, 0, -1)
		if r.Lead == "before" {
			d = r.Start.AddDate(0, 0, -1)
		}
		label := r.Label
		if !r.point() || r.Lead == "before" {
			label = "at the end of " + r.Label
			if r.Lead == "before" {
				label = "just before " + r.Label
			}
		}
		return &TimeScope{At: basic.Text(isoDay(d)), Label: label, Source: sourceQuestion}, false
	}
	if r.point() {
		return &TimeScope{At: basic.Text(isoDay(r.Start)), Label: r.Label, Source: sourceQuestion}, false
	}
	return &TimeScope{From: basic.Text(isoDay(r.Start)), To: basic.Text(isoDay(r.End)), Label: r.Label,
		Source: sourceQuestion}, false
}

// What our knowledge gained, changed or dropped in a window of transaction time, and the timeline of the
// (subject, property) pairs an answer sits inside, both read from the version log with names from current belief.

// labels names ids from current belief, so an old version still reads well (temporal_views.Labels).
type labels struct {
	ents map[string]store.Row
	o    *search.Schema
}

// newLabels reads the entities and the ontology as currently believed.
func newLabels(ctx context.Context, x *search.Explorer) (*labels, error) {
	g, err := x.Load(store.Live(ctx))
	if err != nil {
		return nil, err
	}
	return &labels{ents: g.Entities, o: g.Schema}, nil
}

// Labeller makes a function that names a thing of a kind by its state, on one line. extra are entities that are on
// record nowhere, such as those of a change that was only tried.
func (a *Asker) Labeller(ctx context.Context, extra []store.Row) (func(kind string, data map[string]any) string,
	error) {
	_, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	for _, e := range extra {
		lab.ents[store.Str(e, "id")] = e
	}
	return func(kind string, data map[string]any) string {
		if kind == "assertions" {
			return lab.fact(data).String()
		}
		return describe(data)
	}, nil
}

// told leaves out the versions of entities that wait for a fixed list or were rejected, and of facts about them.
func (l *labels) told(vs []store.Row) []store.Row {
	g := knowledge.GraphView{Entities: l.ents}
	return slices.DeleteFunc(vs, func(v store.Row) bool {
		return knowledge.IsAside(l.ents[store.Str(v, "id")]) || g.Aside(store.Map(v, "data"))
	})
}

// ent is the name of an entity, following merges, empty when there is none.
func (l *labels) ent(id string) string {
	return store.Str(knowledge.Survivor(l.ents, id), "name")
}

// prop is the label of a property, or its id.
func (l *labels) prop(id string) string {
	r := l.o.Resolve(id)
	if r == "" {
		r = id
	}
	if p, ok := l.o.Property(r); ok {
		return p.Label
	}
	return id
}

// namedFact is one version of a fact with names in place of ids.
type namedFact struct {
	ID              string     `json:"id"`
	Subject         basic.Text `json:"subject"`
	Property        string     `json:"property"`
	Value           any        `json:"value"`
	AssertionStatus string     `json:"assertion_status"`
	State           string     `json:"state"`
}

// String is the fact on one line, with how it was put when that is not as a fact.
func (f namedFact) String() string {
	return fmt.Sprintf("%s · %s · %s%s", basic.Show(basic.OrNil(string(f.Subject))), f.Property, basic.Show(f.Value),
		knowledge.StanceNote(f.AssertionStatus))
}

// fact names the ends, property and value of a version's data.
func (l *labels) fact(d map[string]any) namedFact {
	value := knowledge.FactValue(d)
	if id := basic.String(d["object_id"]); id != "" {
		value = basic.NilIfBlank(l.ent(id))
	}
	return namedFact{ID: basic.String(d["id"]), Subject: basic.Text(l.ent(basic.String(d["subject_id"]))),
		Property: l.prop(basic.String(d["property_id"])),
		Value:    value, AssertionStatus: basic.String(d["assertion_status"]), State: basic.String(d["status"])}
}

// changes answers what changed in our knowledge in the window of transaction time asked about.
func (r *run) changes() (*Answer, error) {
	known := shown(r.known)
	frm, to := string(known.From), string(known.At)
	ctx := store.Live(r.ctx)
	nf, _ := bitemporal.NormTime(frm)
	nt, _ := bitemporal.NormTime(to)
	most := 0
	if frm == "" {
		most = recentChanges
	}
	lab, err := newLabels(ctx, r.rd.x)
	if err != nil {
		return nil, err
	}
	vs, all, err := r.wanted(ctx, lab, nf, nt, most)
	if err != nil {
		return nil, err
	}
	if frm == "" {
		r.notes = append(r.notes, "No start was named, so this covers the most recent changes on record.")
	}
	if !all {
		r.notes = append(r.notes, "More changed in this window than one answer can read, so the oldest changes are "+
			"left out of it.")
	}
	r.rd.note(Read{"step": "versions learned", "tx_from": basic.NilIfBlank(frm),
		"tx_to": basic.NilIfBlank(to), "found": len(vs)})
	label := known.Label
	if r.known == nil {
		label = "recently"
	}
	if len(vs) == 0 {
		r.lines = append(r.lines, fmt.Sprintf("Nothing on record changed %s.", label))
		out, err := r.finish()
		if out != nil {
			out.Status = statusNone
		}
		return out, err
	}
	r.lines = append(r.lines, changeHead(label, vs))
	if err := r.changeLines(ctx, lab, vs); err != nil {
		return nil, err
	}
	r.interp.Intent = "changes"
	return r.finish()
}

// recentChanges is how many changes an answer covers when the question names no start.
const recentChanges = 40

// changePage and maxChanges are how many versions one read of the log returns and one answer looks at.
var changePage, maxChanges = 2000, 20000

// learned reads the versions of facts about what the question names that began in [from, to), oldest first. It reads
// the log from its end, so the newest are there whatever the log holds: at most most of them (0 for all). It returns
// false when it stopped before the start of the window for having read too many.
func (r *run) learned(ctx context.Context, lab *labels, from, to string, most int) ([]store.Row, bool, error) {
	st := r.a.B.K.Store()
	w := []expr.Expr{expr.Eq("kind", "assertions"), r.named()}
	if from != "" {
		w = append(w, expr.Ge("tx_from", from))
	}
	if to != "" {
		w = append(w, expr.Lt("tx_from", to))
	}
	var out []store.Row
	var before expr.Expr
	all := false
	for read := 0; !all && read < maxChanges && (most == 0 || len(out) < most); read += changePage {
		page, err := st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(append(w, before)...),
			Order: []expr.Order{expr.Desc("tx_from"), expr.Desc("vid")}, Limit: changePage})
		if err != nil {
			return nil, false, err
		}
		if all = len(page) < changePage; !all {
			last := store.MarkOf(page[len(page)-1])
			before = expr.And(expr.Le("tx_from", last.TxFrom), expr.Or(expr.Lt("tx_from", last.TxFrom),
				expr.Lt("vid", last.VID)))
		}
		out = append(out, lab.told(page)...)
	}
	if most > 0 && len(out) >= most {
		out, all = out[:most], true
	}
	slices.Reverse(out)
	return out, all, nil
}

// wanted is learned without the changes of facts that are on record and that the options rule out. Those are taken out
// before the newest are picked.
func (r *run) wanted(ctx context.Context, lab *labels, from, to string, most int) ([]store.Row, bool, error) {
	if !r.req.narrows() {
		return r.learned(ctx, lab, from, to, most)
	}
	vs, all, err := r.learned(ctx, lab, from, to, 0)
	if err != nil {
		return nil, false, err
	}
	ids := map[string]bool{}
	for _, v := range vs {
		ids[store.Str(v, "id")] = true
	}
	facts, err := r.rd.x.FactsNamed(ctx, slices.Sorted(maps.Keys(ids)))
	if err != nil {
		return nil, false, err
	}
	for _, f := range facts {
		ids[f.ID] = r.req.keeps(f)
	}
	vs = slices.DeleteFunc(vs, func(v store.Row) bool { return !ids[store.Str(v, "id")] })
	if most > 0 && len(vs) >= most {
		vs, all = vs[len(vs)-most:], true
	}
	return vs, all, nil
}

// named selects the versions about the entities and properties the question names, nil when it names none. The database
// does it, so that a question about one name does not read the changes of all others.
func (r *run) named() expr.Expr {
	var about, props expr.Expr
	if len(r.u.Entities) > 0 {
		ids := make([]string, len(r.u.Entities))
		for i, e := range r.u.Entities {
			ids[i] = e.ID
		}
		about = expr.Or(expr.InField("data", "subject_id", ids...), expr.InField("data", "object_id", ids...))
	}
	if len(r.pids) > 0 {
		props = expr.InField("data", "property_id", slices.Sorted(maps.Keys(r.pids))...)
	}
	return expr.And(about, props)
}

// changeHead counts the new and the changed facts.
func changeHead(label string, vs []store.Row) string {
	newIDs, changedIDs, nNew := map[string]bool{}, map[string]bool{}, 0
	for _, v := range vs {
		if store.Str(v, "prev_vid") == "" && !basic.Present(v["prev_vid"]) {
			newIDs[store.Str(v, "id")] = true
			nNew++
		} else {
			changedIDs[store.Str(v, "id")] = true
		}
	}
	were, was := "s were", " was"
	a, b := were, were
	if nNew == 1 {
		a = was
	}
	if len(changedIDs) == 1 {
		b = was
	}
	return fmt.Sprintf("%s%s, **%d** new fact%s learned and **%d** existing one%s changed.", strings.ToUpper(label[:1]),
		label[1:], len(newIDs), a, len(changedIDs), b)
}

// isNew tells whether a version is the first of its fact.
func isNew(v store.Row) bool {
	return !basic.Present(v["prev_vid"])
}

// changeLines lists the latest version of each fact that changed, new facts first, most recent first.
func (r *run) changeLines(ctx context.Context, lab *labels, vs []store.Row) error {
	sorted := append([]store.Row{}, vs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return store.Str(sorted[i], "tx_from") < store.Str(sorted[j], "tx_from")
	})
	var order []string
	latest := map[string]store.Row{}
	for _, v := range sorted {
		id := store.Str(v, "id")
		if _, ok := latest[id]; !ok {
			order = append(order, id)
		}
		latest[id] = v
	}
	picks := make([]store.Row, 0, len(order))
	for _, id := range order {
		picks = append(picks, latest[id])
	}
	sort.SliceStable(picks, func(i, j int) bool {
		a, b := picks[i], picks[j]
		if isNew(a) != isNew(b) {
			return isNew(a)
		}
		return store.Str(a, "tx_from") > store.Str(b, "tx_from")
	})
	picks = picks[:min(maxCited, len(picks))]
	ids := make([]string, len(picks))
	for i, v := range picks {
		ids[i] = store.Str(v, "id")
	}
	got, err := r.rd.byIDs(ctx, ids, "")
	if err != nil {
		return err
	}
	facts := map[string]*Fact{}
	for i, f := range got {
		facts[f.ID] = &got[i]
	}
	for _, v := range picks {
		r.lines = append(r.lines, r.changeLine(lab, v, facts[store.Str(v, "id")]))
	}
	if len(latest) > len(picks) {
		k := len(latest) - len(picks)
		pl := "s"
		if k == 1 {
			pl = ""
		}
		r.notes = append(r.notes, fmt.Sprintf("%d more fact%s changed in this window. The Time screen compares two "+
			"points in full.", k, pl))
	}
	return nil
}

// changeLine is one change: what happened, when, and the fact as it stands.
func (r *run) changeLine(lab *labels, v store.Row, f *Fact) string {
	d := lab.fact(store.Map(v, "data"))
	what := "Learned"
	if !isNew(v) {
		what = map[string]string{"superseded": "Ended", "retracted": "Withdrawn", "rejected": "Rejected",
			"merged": "Merged"}[d.State]
		if what == "" {
			what = "Changed"
		}
	}
	on := nice(store.Str(v, "tx_from"))
	if f != nil {
		return fmt.Sprintf("- %s on %s: %s [%d]%s.", what, on, sentence(*f, false), r.cites.n(*f, "answer"),
			tailOf(textOf(v, "valid_from"), textOf(v, "valid_to")))
	}
	return fmt.Sprintf("- %s on %s: %s %s %s (no longer on record).", what, on, d.Subject, d.Property,
		basic.Show(d.Value))
}

// textOf reads a text of a row that may be missing.
func textOf(r store.Row, k string) basic.Text {
	return basic.Text(store.Str(r, k))
}

// pair is a (subject, property) pair of an answer.
type pair struct{ s, p string }

// timelineOf draws bars along valid time for the (subject, property) pairs of the answer, when they are about one
// subject and at most three properties.
func (r *run) timelineOf(facts []Fact) (*Timeline, error) {
	pairs, in, cited := pairsOf(facts)
	subjects := map[string]bool{}
	for _, p := range pairs {
		subjects[p.s] = true
	}
	if len(pairs) == 0 || len(subjects) > 1 || len(pairs) > 3 {
		return nil, nil
	}
	sid := pairs[0].s
	ctx := store.Live(r.ctx)
	lab, err := newLabels(ctx, r.rd.x)
	if err != nil {
		return nil, err
	}
	lanes, err := r.lanes(ctx, lab, sid)
	if err != nil {
		return nil, err
	}
	var out []TimelineLane
	total := 0
	for _, ln := range lanes {
		if ln.inverse || !in[pair{sid, ln.pid}] {
			continue
		}
		if bars := barsOf(ln, cited); len(bars) > 0 {
			total += len(bars)
			out = append(out, TimelineLane{Subject: basic.Text(lab.ent(sid)), Property: ln.label, Bars: bars})
		}
	}
	if len(out) == 0 || total < 2 {
		return nil, nil
	}
	return &Timeline{Lanes: out[:min(4, len(out))], At: basic.Text(r.vAt), Today: r.tday, KnownAt: basic.Text(r.tx)},
		nil
}

// pairsOf are the (subject, property) pairs of the facts in order, as a list and a set, and the facts' ids.
func pairsOf(facts []Fact) ([]pair, map[pair]bool, map[string]bool) {
	var pairs []pair
	in := map[pair]bool{}
	cited := map[string]bool{}
	for _, f := range facts {
		cited[f.ID] = true
		k := pair{f.SubjectID(), f.Property.ID}
		if k.s != "" && !in[k] {
			in[k] = true
			pairs = append(pairs, k)
		}
	}
	return pairs, in, cited
}

// barsOf are the dated bars of a lane in usable states, marked when cited.
func barsOf(ln *lane, cited map[string]bool) []TimelineBar {
	var bars []TimelineBar
	for _, b := range ln.bars {
		if usable[b.State] && (b.ValidFrom != "" || b.ValidTo != "") {
			bars = append(bars, TimelineBar{ID: b.ID, Value: docs.Text(b.Value), ValidFrom: b.ValidFrom,
				ValidTo: b.ValidTo, Stance: b.AssertionStatus, State: b.State, Cited: cited[b.ID]})
		}
	}
	return bars
}

// laneBar is one version of a fact on a lane.
type laneBar struct {
	ID              string     `json:"id"`
	ValidFrom       basic.Text `json:"valid_from"`
	ValidTo         basic.Text `json:"valid_to"`
	TxFrom          string     `json:"tx_from"`
	Value           any        `json:"value"`
	State           string     `json:"state"`
	AssertionStatus string     `json:"assertion_status"`
}

// lane is one property of an entity along valid time.
type lane struct {
	pid     string
	label   string
	inverse bool
	bars    []laneBar
}

// lanes is the timeline of an entity as believed at tx: one lane per property, one bar per fact version.
func (r *run) lanes(ctx context.Context, lab *labels, sid string) ([]*lane, error) {
	st := r.a.B.K.Store()
	hist, err := st.VersionsOf(ctx, "entities", sid)
	if err != nil || len(hist) == 0 {
		return nil, err
	}
	vs, err := st.Range(ctx, store.Window{Kind: "assertions", Limit: 200000,
		Where: expr.Or(expr.InField("data", "subject_id", sid), expr.InField("data", "object_id", sid))})
	if err != nil {
		return nil, err
	}
	byKey := map[string]*lane{}
	var lanes []*lane
	for _, v := range lab.told(vs) {
		d := store.Map(v, "data")
		if !r.onLane(v, d, sid) {
			continue
		}
		inverse := basic.String(d["object_id"]) == sid && basic.String(d["subject_id"]) != sid
		k := basic.String(d["property_id"])
		if inverse {
			k += "~"
		}
		ln := byKey[k]
		if ln == nil {
			ln = &lane{pid: basic.String(d["property_id"]), label: lab.prop(basic.String(d["property_id"])),
				inverse: inverse}
			byKey[k] = ln
			lanes = append(lanes, ln)
		}
		ln.add(v, lab.fact(d))
	}
	for _, ln := range lanes {
		slices.SortStableFunc(ln.bars, func(a, b laneBar) int {
			return cmp.Or(cmp.Compare(bitemporal.Lo(string(a.ValidFrom)), bitemporal.Lo(string(b.ValidFrom))),
				cmp.Compare(a.TxFrom, b.TxFrom))
		})
	}
	sort.SliceStable(lanes, func(i, j int) bool {
		if lanes[i].inverse != lanes[j].inverse {
			return !lanes[i].inverse
		}
		return lanes[i].label < lanes[j].label
	})
	return lanes, nil
}

// onLane tells whether a fact version is about the entity, believed at tx and not merged away.
func (r *run) onLane(v store.Row, d map[string]any, sid string) bool {
	if basic.String(d["subject_id"]) != sid && basic.String(d["object_id"]) != sid ||
		basic.String(d["status"]) == "merged" {
		return false
	}
	txTo := store.Str(v, "tx_to")
	if r.tx == "" {
		return txTo == ""
	}
	return bitemporal.Contains(store.Str(v, "tx_from"), txTo, r.tx)
}

// add puts a version on the lane as a bar.
func (ln *lane) add(v store.Row, f namedFact) {
	value := f.Value
	if ln.inverse {
		value = basic.NilIfBlank(string(f.Subject))
	}
	ln.bars = append(ln.bars, laneBar{ID: store.Str(v, "id"), ValidFrom: textOf(v, "valid_from"),
		ValidTo: textOf(v, "valid_to"), TxFrom: store.Str(v, "tx_from"), Value: value, State: f.State,
		AssertionStatus: f.AssertionStatus})
}

// Writing a part of a live document. It works like Reflect, with other prompts: one look at every kind of source, then
// a model that searches on and ends with statements that name their sources. Without a model, rules list what the look
// found. What was read is returned with a mark of each source, so that it can be told later, without a model, whether
// anything the text rests on has changed.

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
	if req.Ranking == nil {
		req.Ranking = &settingsv1.Ranking{Reranker: new("words")}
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

// The numbered sources of an answer: facts, passages, summaries and what follows by logic. Rules list them, and a model
// reads them and cites their numbers.

const (
	moreFacts    = 15 // facts that a search for the whole question brings
	moreSearches = 3  // searches that a model may ask for
	factPlaces   = 5  // of how many facts found the passage they were read from is shown
	askedAbout   = 3  // of how many named entities the summary and what follows are read
	mostInferred = 10
)

// The kinds of a citation.
const (
	kindFact     = "fact"
	kindPassage  = "passage"
	kindSummary  = "summary"
	kindInferred = "inferred"
	kindDocument = "document"
)

// evidence hands out sources to a model: each gets a number once, and only while there is room for its text.
type evidence struct {
	r       *run
	byChunk map[string]int
	limited bool
	room    int
	left    int // how many sources were found and had no room
}

// newEvidence starts with the sources the rules cited. tokens is the room for text, 0 for no limit.
func (r *run) newEvidence(tokens int) *evidence {
	e := &evidence{r: r, byChunk: map[string]int{}, limited: tokens > 0, room: tokens}
	for _, c := range r.cites.list {
		e.room -= agentloop.Tokens(e.row(c))
	}
	return e
}

// fits takes the room of a text, and tells whether there was any.
func (e *evidence) fits(text string) bool {
	n := agentloop.Tokens(text)
	if e.limited && n > e.room {
		e.left++
		return false
	}
	e.room -= n
	return true
}

// facts numbers facts and returns the numbers.
func (e *evidence) facts(fs []Fact, role string) []int {
	var out []int
	for _, f := range fs {
		if n, ok := e.r.cites.byID[f.ID]; ok {
			out = append(out, n)
		} else if e.fits(factRow(cite(f, len(e.r.cites.list)+1, role))) {
			out = append(out, e.r.cites.n(f, role))
		}
	}
	return out
}

// hits numbers the passages of a search, in the order of their dates, and returns the numbers.
func (e *evidence) hits(rows []map[string]any, dates map[string]string) []int {
	slices.SortStableFunc(rows, func(a, b map[string]any) int {
		x, y := basic.String(a["doc_id"]), basic.String(b["doc_id"])
		return cmp.Or(cmp.Compare(dates[x], dates[y]), cmp.Compare(x, y),
			cmp.Compare(intOf(a["start"]), intOf(b["start"])))
	})
	var out []int
	for _, x := range rows {
		if n, ok := e.byChunk[basic.String(x["id"])]; ok {
			out = append(out, n)
			continue
		}
		c := passageOf(x)
		c.N, c.dated = len(e.r.cites.list)+1, dates[basic.String(x["doc_id"])]
		if !e.fits(passageRow(c)) {
			continue
		}
		e.r.cites.list = append(e.r.cites.list, c)
		e.byChunk[c.ID] = c.N
		out = append(out, c.N)
	}
	return out
}

// others numbers summaries and what follows by logic.
func (e *evidence) others(cs []Citation) []int {
	var out []int
	for _, c := range cs {
		if n, ok := e.r.cites.byID[c.key()]; ok {
			out = append(out, n)
		} else if e.fits(e.row(c)) {
			out = append(out, e.r.cites.other(c))
		}
	}
	return out
}

// row is one numbered source as a model reads it.
func (e *evidence) row(c Citation) string {
	switch c.Kind {
	case kindFact:
		if w := e.r.wall(); w != "" && isoDate(string(c.ValidTo)) > w {
			held := *c.CitedFact
			held.ValidTo, c.CitedFact = "", &held
		}
		return factRow(c)
	case kindSummary:
		return fmt.Sprintf("[%d] summary of what is on record: %s", c.N, c.Text)
	case kindInferred:
		return fmt.Sprintf("[%d] follows by logic from the facts, no source says it: %s", c.N, c.Text)
	case kindDocument:
		return fmt.Sprintf("[%d] from the document %q, which was written from facts and passages: %s", c.N, c.Reason,
			c.Text)
	}
	return passageRow(c)
}

// rows are the sources cited so far.
func (e *evidence) rows() string {
	out := make([]string, len(e.r.cites.list))
	for i, c := range e.r.cites.list {
		out[i] = e.row(c)
	}
	return strings.Join(out, "\n")
}

// told are the sources with the passages first, since the facts were read from them and can be loose or incomplete. A
// fact that was read from a passage shown and has no other source stands right under it: there it points to the
// sentence that matters and gives the day that "last week" stands for, and does not weigh as a second source.
func (e *evidence) told() string {
	shown, under := map[string][]string{}, map[int][]string{}
	for _, c := range e.r.cites.list {
		if c.Kind == kindPassage {
			q := c.Evidence[0]
			shown[q.DocID] = append(shown[q.DocID], q.Quote)
		}
	}
	var others []string
	for _, c := range e.r.cites.list {
		switch {
		case c.Kind == kindPassage:
		case c.repeats(shown):
			n := e.passageWith(c.Evidence[0])
			under[n] = append(under[n], noteRow(c))
		default:
			others = append(others, e.row(c))
		}
	}
	var out []string
	for _, c := range e.r.cites.list {
		if c.Kind == kindPassage {
			out = append(append(out, e.row(c)), under[c.N]...)
		}
	}
	return strings.Join(append(out, others...), "\n")
}

// passageWith is the number of the first passage shown that a quote stands in, 0 for none.
func (e *evidence) passageWith(q Quote) int {
	for _, c := range e.r.cites.list {
		if c.Kind == kindPassage && c.Evidence[0].DocID == q.DocID && strings.Contains(c.Evidence[0].Quote, q.Quote) {
			return c.N
		}
	}
	return 0
}

// repeats tells whether a fact has no other source than the passages shown, by document. One that a person looked at,
// that ended, or that is given for comparison with today says more than they do.
func (c Citation) repeats(shown map[string][]string) bool {
	if c.Kind != kindFact || c.CitedFact == nil || c.Role == "today" || reviewed(c.Review) || c.Locked ||
		c.ValidTo != "" || c.EvidenceCount > len(c.Evidence) {
		return false
	}
	return len(c.Evidence) > 0 && !slices.ContainsFunc(c.Evidence, func(q Quote) bool {
		return !slices.ContainsFunc(shown[q.DocID], func(text string) bool { return strings.Contains(text, q.Quote) })
	})
}

// key names a summary or an inference among the citations, whose ids are those of other things.
func (c Citation) key() string {
	return c.Kind + ":" + c.ID
}

// other cites a summary or an inference on first use.
func (c *cites) other(x Citation) int {
	if n, ok := c.byID[x.key()]; ok {
		return n
	}
	if c.byID == nil {
		c.byID = map[string]int{}
	}
	x.N = len(c.list) + 1
	c.byID[x.key()] = x.N
	c.list = append(c.list, x)
	return x.N
}

// Gives is how many facts and passages a search for a question brings to a model that writes, under the settings of the
// context.
func Gives(ctx context.Context) (facts, passages int) {
	return moreFacts, int(kset.Effective(ctx).GetAsk().GetPassages())
}

// pastPassages tells whether passages are looked up as they were at the moment of knowledge asked about. Without being
// asked for them, a question about past knowledge gets none.
func (r *run) pastPassages() bool {
	return yes(r.req.Passages, r.req.Reflect || !yes(r.req.Facts, true))
}

// reads tells whether a model may read further than the rules did. A name that could mean several things is asked back,
// and changes and lists are complete as they are.
func (r *run) reads() bool {
	return r.status != statusAmbiguous && r.intent != "changes" && len(r.interp.EntityList) == 0
}

// widen adds the facts and passages found for a text, the whole question or a search a model asked for, at the time the
// question is about.
func (r *run) widen(e *evidence, text string) error {
	var fs []Fact
	if yes(r.req.Facts, true) {
		var err error
		if fs, err = r.foundFacts(text, basic.LimitOr(r.req.MaxFacts, moreFacts), nil, r.when()); err != nil {
			return err
		}
		e.facts(fs, "found")
	}
	return r.find(e, text, fs)
}

// find adds the best passages for a text, as many as the question or the settings allow. A day in the question does not
// bound them: what happened on the 4th may be told on the 5th, and every passage says from when it is. The passages
// that the best facts were read from come with them, since a fact can point to a passage that its words do not, unless
// the question limits the passages.
func (r *run) find(e *evidence, text string, facts []Fact) error {
	n := basic.LimitOr(r.req.MaxPassages, int(kset.Effective(r.ctx).GetAsk().GetPassages()))
	if n == 0 || !yes(r.req.Passages, true) {
		return nil
	}
	hits, dates, err := r.foundPassages(text, n, r.within())
	if err != nil {
		return err
	}
	if r.req.MaxPassages > 0 {
		facts = nil
	}
	more, days, err := r.readFrom(facts[:min(factPlaces, len(facts))], hits)
	if err != nil {
		return err
	}
	maps.Copy(dates, days)
	e.hits(append(hits, more...), dates)
	return nil
}

// readFrom are the passages that facts were read from, without those that are there already, and the dates of their
// documents.
func (r *run) readFrom(facts []Fact, there []map[string]any) ([]map[string]any, map[string]string, error) {
	var places []search.Place
	for _, f := range facts {
		if len(f.Evidence) > 0 {
			places = append(places, search.Place{DocID: f.Evidence[0].DocID, Start: f.Evidence[0].Start})
		}
	}
	ctx := store.WithView(r.ctx, bitemporal.Point{ValidAt: r.wall(), TxAt: r.tx})
	got, err := r.rd.x.PassagesAt(ctx, places)
	if err != nil {
		return nil, nil, err
	}
	got = slices.DeleteFunc(got, func(x map[string]any) bool {
		return slices.ContainsFunc(there, func(y map[string]any) bool { return y["id"] == x["id"] })
	})
	r.rd.note(Read{"step": "passages of facts", "found": len(got)})
	if len(got) == 0 {
		return nil, nil, nil
	}
	var ids []string
	for _, x := range got {
		ids = append(ids, basic.String(x["doc_id"]))
	}
	dates, err := r.rd.x.Dates(store.WithView(r.ctx, bitemporal.Point{TxAt: r.tx}), ids)
	return got, dates, err
}

// searchMore runs the searches a model asked for and tells whether they brought anything new.
func (r *run) searchMore(e *evidence, queries []string) bool {
	had := len(r.cites.list)
	for _, q := range queries[:min(moreSearches, len(queries))] {
		if q = strings.TrimSpace(q); q == "" {
			continue
		}
		if err := r.widen(e, q); err != nil {
			return false
		}
	}
	return len(r.cites.list) > had
}

// addPassages adds the passages found for a text at a time.
func (r *run) addPassages(e *evidence, text string, limit int, at search.When) error {
	hits, dates, err := r.foundPassages(text, limit, at)
	if err == nil {
		e.hits(hits, dates)
	}
	return err
}

// foundFacts searches facts at a time, narrowed by filters, and reads those an answer may use.
func (r *run) foundFacts(q string, limit int, filters map[string]any, at search.When) ([]Fact, error) {
	rows, err := r.search(search.Request{Q: q, Kinds: []string{"facts"}, Limit: limit,
		Filters: map[string]map[string]any{"facts": filters}, When: at}, "facts")
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, x := range rows {
		ids = append(ids, basic.String(x["id"]))
	}
	got, err := r.rd.byIDs(r.ctx, ids, r.tx)
	if err != nil {
		return nil, err
	}
	return r.quotedThen(slices.DeleteFunc(got, func(f Fact) bool { return !usable[f.State] }))
}

// quotedThen leaves out the quotes of documents from after the day that was set, as long as an earlier one is left.
func (r *run) quotedThen(fs []Fact) ([]Fact, error) {
	w := r.wall()
	if w == "" {
		return fs, nil
	}
	var ids []string
	for _, f := range fs {
		for _, q := range f.Evidence {
			ids = append(ids, q.DocID)
		}
	}
	dates, err := r.rd.x.Dates(store.WithView(r.ctx, bitemporal.Point{TxAt: r.tx}), ids)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(fs)
	for i, f := range out {
		then := slices.DeleteFunc(slices.Clone(f.Evidence), func(q knowledge.EvidenceView) bool {
			return isoDate(dates[q.DocID]) > w
		})
		if n := len(f.Evidence) - len(then); n > 0 && len(then) > 0 {
			out[i].Evidence, out[i].EvidenceCount = then, f.EvidenceCount-n
		}
	}
	return out, nil
}

// foundPassages searches passages at a time, and reads the dates of their documents.
func (r *run) foundPassages(q string, limit int, at search.When) ([]map[string]any, map[string]string, error) {
	hits, err := r.search(search.Request{Q: q, Kinds: []string{"chunks"}, Limit: limit, When: at}, "chunks")
	if err != nil {
		return nil, nil, err
	}
	var ids []string
	for _, x := range hits {
		ids = append(ids, basic.String(x["doc_id"]))
	}
	dates, err := r.rd.x.Dates(store.WithView(r.ctx, bitemporal.Point{TxAt: r.tx}), ids)
	return hits, dates, err
}

// withoutSearch is the note on an answer that had to do without the search.
const withoutSearch = "Search does not answer right now, so the texts of the sources were not looked at. Ask again " +
	"in a moment."

// search runs one hybrid search with the ranking of the question, and records it under a name.
func (r *run) search(q search.Request, name string) ([]map[string]any, error) {
	q.Mode, q.Trace, q.ForAsk, q.Models = "hybrid", true, true, r.req.Models
	q.Ranking, q.RunID, q.Vectors = r.req.Ranking, r.req.RunID, r.vectors != nil
	if q.RunID != "" {
		q.BudgetUSD = r.req.BudgetUSD
	}
	res, err := r.a.B.Search(r.ctx, q)
	if r.req.Waiting && errors.Is(err, fault.ErrUnavailable) {
		slog.WarnContext(r.ctx, "a question is answered without the search", "err", err)
		if !slices.Contains(r.notes, withoutSearch) {
			r.notes = append(r.notes, withoutSearch)
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rs, _ := res["results"].([]map[string]any)
	if r.vectors != nil {
		for _, x := range rs {
			r.vectors[basic.String(x["id"])], _ = x["vector"].([]float32)
		}
	}
	r.rd.note(Read{"step": "hybrid search", "kind": name, "found": len(rs), "from": res["anchors"],
		"ranking":    m(res["trace"])["ranking"],
		"retrievers": m(res["trace"])["retrievers"], "query": q.Q})
	return rs, nil
}

// wall is the day in the world that a person or the time bar set. A day read from the question is no wall, since what
// came before or after may explain the answer.
func (r *run) wall() string {
	if r.valid != nil && (r.valid.Source == sourcePerson || r.valid.Source == sourceTimeBar) {
		return r.vAt
	}
	return ""
}

// within is the time that every search of Reflect keeps to: the moment of knowledge, and a day set by hand.
func (r *run) within() search.When {
	return search.When{ValidAt: r.wall(), TxAt: r.tx}
}

// point is where summaries and logic look: the day the question is about, else the fixed day given for today.
func (r *run) point() bitemporal.Point {
	day := r.vAt
	if day == "" && !r.req.Today.IsZero() && r.tday != bitemporal.Today() {
		day = r.tday
	}
	return bitemporal.Point{ValidAt: day, TxAt: r.tx}
}

// about are the ids of the first entities the question names.
func (r *run) about() []string {
	var ids []string
	for _, x := range r.u.Entities[:min(askedAbout, len(r.u.Entities))] {
		ids = append(ids, x.ID)
	}
	return ids
}

// summaries are what is known about entities, in sentences that rest only on facts the answer may use.
func (r *run) summaries(ids []string) ([]Citation, error) {
	said, err := r.a.B.K.NewSummaries(r.ctx, nil).Say(store.WithView(r.ctx, r.point()), ids)
	if err != nil {
		return nil, err
	}
	r.rd.note(Read{"step": "summaries", "found": len(said)})
	var out []Citation
	for _, x := range said {
		var all []string
		for _, l := range x.Sentences {
			all = append(all, l.FactIDs...)
		}
		facts, may, err := r.allowed(all)
		if err != nil {
			return nil, err
		}
		var text []string
		for _, l := range x.Sentences {
			if !slices.ContainsFunc(l.FactIDs, func(id string) bool { return !may[id] }) {
				text = append(text, l.Text)
			}
		}
		if len(text) > 0 {
			quotes, n := quotesOf(facts)
			out = append(out, Citation{Kind: kindSummary, Role: "context", ID: x.EntityID,
				Text: strings.Join(text, " "), Evidence: quotes, EvidenceCount: n})
		}
	}
	return out, nil
}

// inferred is what follows about entities from facts the answer may use.
func (r *run) inferred(ids []string) ([]Citation, error) {
	if r.a.Infer == nil {
		return nil, nil
	}
	var out []Citation
	for _, id := range ids {
		got, err := r.a.Infer.Inferred(r.ctx, id, r.point(), mostInferred)
		if err != nil {
			return nil, err
		}
		for _, x := range got {
			facts, may, err := r.allowed(x.FactIDs)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(x.FactIDs, func(id string) bool { return !may[id] }) {
				continue
			}
			quotes, n := quotesOf(facts)
			out = append(out, Citation{Kind: kindInferred, Role: "context", ID: x.ID, Text: x.Text, Reason: x.Reason,
				Evidence: quotes, EvidenceCount: n})
		}
	}
	r.rd.note(Read{"step": "logic", "found": len(out)})
	return out, nil
}

// allowed reads facts and says which of them the answer may use.
func (r *run) allowed(ids []string) ([]Fact, map[string]bool, error) {
	facts, err := r.rd.byIDs(r.ctx, ids, r.tx)
	may := map[string]bool{}
	for _, f := range facts {
		may[f.ID] = true
	}
	return facts, may, err
}

// quotesOf is the first quote of each of the first facts, and how many quotes there are in all.
func quotesOf(facts []Fact) ([]Quote, int) {
	out, n := []Quote{}, 0
	for _, f := range facts {
		n += f.EvidenceCount
		if len(f.Evidence) > 0 && len(out) < maxQuotes {
			e := f.Evidence[0]
			out = append(out, Quote{Quote: e.Quote, DocID: e.DocID, DocTitle: basic.Text(e.DocTitle), Start: e.Start,
				End: e.End, Speaker: e.Speaker, Context: e.Context})
		}
	}
	return out, n
}

// extras adds what the options ask for on top of the facts of the rules: summaries, what follows by logic, and
// passages.
func (r *run) extras() error {
	if r.status == statusAmbiguous || r.tooEarly() {
		return nil
	}
	more, err := r.fromDocuments()
	if err != nil {
		return err
	}
	if yes(r.req.Summaries, r.req.Reflect) {
		cs, err := r.summaries(r.about())
		if err != nil {
			return err
		}
		for _, c := range cs {
			r.lines = append(r.lines, fmt.Sprintf("In short: %s [%d].", strings.TrimSuffix(c.Text, "."),
				r.cites.other(c)))
		}
		more = more || len(cs) > 0
	}
	if yes(r.req.Inferred, r.req.Reflect) {
		cs, err := r.inferred(r.about())
		if err != nil {
			return err
		}
		if len(cs) > 0 {
			r.lines = append(r.lines, "This follows from the facts by logic, no source says it:")
			more = true
		}
		for _, c := range cs {
			r.lines = append(r.lines, fmt.Sprintf("- %s [%d].", c.Text, r.cites.other(c)))
		}
	}
	if more && r.status == statusNone {
		r.status = statusPartial
	}
	return r.extraPassages()
}

// fromDocuments adds the section of a live document that fits best, and tells whether there is one.
func (r *run) fromDocuments() (bool, error) {
	if !yes(r.req.Documents, r.req.Reflect) {
		return false, nil
	}
	cs, err := r.written()
	if err != nil || len(cs) == 0 {
		return false, err
	}
	r.lines = append(r.lines, fmt.Sprintf("The document “%s” says: %s [%d].", cs[0].Reason,
		strings.TrimSuffix(cs[0].Text, "."), r.cites.other(cs[0])))
	return true, nil
}

// extraPassages lists passages next to an answer from facts, when the options ask for them and no model is about to
// read them anyway.
func (r *run) extraPassages() error {
	if !yes(r.req.Passages, r.req.Reflect) || r.shown || r.writes() && r.reads() {
		return nil
	}
	hits, _, err := r.foundPassages(r.q, basic.LimitOr(r.req.MaxPassages, fewPassages), r.when())
	r.fitting(hits)
	return err
}

// fitting lists the passages found for the whole question.
func (r *run) fitting(hits []map[string]any) {
	if len(hits) > 0 {
		r.lines = append(r.lines, "These source passages fit the question:")
		r.listPassages(hits)
	}
}

// listPassages cites passages by the titles of their documents.
func (r *run) listPassages(hits []map[string]any) {
	for _, x := range hits {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]", orStr(basic.String(x["label"]), "A source"),
			r.cites.passage(x, r.u.Keywords)))
	}
}

// The words around an answer: the scope it was read at, the next questions that have an answer, and the
// starter questions written from what is in the graph.

// scopeWords says the point an answer was read at, for the end of its first sentence.
func scopeWords(valid, known *TimeScope) string {
	belief := ""
	if known != nil && known.At != "" {
		belief = ", as known on " + moment(string(known.At))
	}
	switch {
	case valid == nil || (valid.Source == sourceSameDay && belief != ""):
		return belief
	case valid.At != "":
		return " on " + nice(string(valid.At)) + belief
	case valid.To != "":
		return " in " + valid.Label + belief
	case valid.From != "":
		return " " + valid.Label + belief
	}
	return belief
}

// questionFor is the question about one subject and property, optionally at a time.
func questionFor(subject string, p PropertyName, when string) string {
	base, rest, ok := "", "", false
	if p.Kind != "data" {
		base, rest, ok = verb(p.Label)
	}
	if when != "" {
		if ok {
			return strings.ReplaceAll(fmt.Sprintf("What did %s %s %s %s?", subject, base, rest, when), "  ", " ")
		}
		return fmt.Sprintf("What was %s's %s %s?", subject, p.Label, when)
	}
	if ok {
		q := fmt.Sprintf("What does %s %s %s?", subject, base, rest)
		return strings.ReplaceAll(strings.ReplaceAll(q, " ?", "?"), "  ", " ")
	}
	return fmt.Sprintf("What is %s's %s?", subject, p.Label)
}

// longDay writes a day as 20 May 2026.
func longDay(d time.Time) string {
	return fmt.Sprintf("%d %s %d", d.Day(), d.Month().String(), d.Year())
}

// followups are next questions that have an answer, written out in full so each one stands on its own.
func followups(u *understood, interp Interpretation, status, firstTx, today string, lead *Citation) []string {
	if len(u.Ambiguous) > 0 && len(u.Entities) == 0 {
		return []string{}
	}
	subject, p := leadOf(u, lead)
	intent := interp.Intent
	early := firstTx != "" && isoDate(firstTx) < today
	var out []string
	if subject != "" && p != nil && status != statusNone {
		out = propertyFollowups(subject, *p, interp, firstTx, today)
	}
	if subject != "" {
		if len(u.Properties) > 0 || intent != "lookup" {
			out = append(out, fmt.Sprintf("What do we know about %s?", subject))
		}
		if early && intent != "changes" {
			mo, _ := strconv.Atoi(firstTx[5:7])
			out = append(out, fmt.Sprintf("What changed about %s since %s %s?", subject, time.Month(mo).String(),
				firstTx[:4]))
		}
	}
	return out[:min(4, len(out))]
}

// leadOf is the subject and property the follow-ups are about: the lead fact's, else the first named entity.
func leadOf(u *understood, lead *Citation) (string, *PropertyName) {
	subject := ""
	if lead != nil && lead.Subject != nil {
		subject = lead.Subject.Name
	}
	if subject == "" && len(u.Entities) > 0 {
		subject = u.Entities[0].Name
	}
	if lead != nil && len(u.Properties) > 0 {
		return subject, &lead.Property
	}
	return subject, nil
}

// propertyFollowups are the next questions about the lead fact's subject and property: today, its history, and
// what we believed half-way through the first months of knowledge.
func propertyFollowups(subject string, p PropertyName, interp Interpretation, firstTx, today string) []string {
	var out []string
	intent := interp.Intent
	vb := p.Kind != "data"
	about := subject + "'s " + p.Label + "?"
	if vb {
		about = "what " + subject + " " + p.Label + "?"
	}
	if interp.Valid.At != "" || interp.Known.At != "" {
		out = append(out, strings.Replace(questionFor(subject, p, ""), "?", " today?", 1))
	}
	switch {
	case intent == "history":
	case vb:
		out = append(out, fmt.Sprintf("What is the history of what %s %s?", subject, p.Label))
	default:
		out = append(out, fmt.Sprintf("How did %s's %s change over time?", subject, p.Label))
	}
	if firstTx != "" && isoDate(firstTx) < today && interp.Known.At == "" && intent != "changes" {
		f, t := dayOf(firstTx), dayOf(today)
		end := f.AddDate(0, 0, 240)
		if t.Before(end) {
			end = t
		}
		d := f.AddDate(0, 0, int(end.Sub(f).Hours()/24)/2)
		out = append(out, fmt.Sprintf("What did we believe on %s about %s", longDay(d), about))
	}
	return out
}

// Suggestions are starter questions written from what is in the graph, so each one has an answer, and the
// extent of both time axes.
func (a *Asker) Suggestions(ctx context.Context) (*Suggestions, error) {
	ctx = store.Live(ctx)
	rd := &reader{x: a.B.Explorer()}
	all, err := rd.facts(ctx, "", "", "all", 1500, search.FactQuery{})
	if err != nil {
		return nil, err
	}
	var facts []Fact
	for _, f := range all {
		if usable[f.State] && f.Subject != nil {
			facts = append(facts, f)
		}
	}
	st := a.B.K.Store()
	axes, err := axesOf(ctx, st)
	if err != nil {
		return nil, err
	}
	vs, err := st.Learned(ctx, "assertions", "", "", 20000)
	if err != nil {
		return nil, err
	}
	first := map[string]string{}
	for _, v := range vs {
		id, t := store.Str(v, "id"), store.Str(v, "tx_from")
		if f, ok := first[id]; !ok || t < f {
			first[id] = t
		}
	}
	out := moving(facts, first)
	out = append(out, whoAndWhich(facts, out)...)
	return &Suggestions{Questions: basic.OrEmpty(out), Axes: *axes}, nil
}

// group is facts that share a key, in the order the key was first seen.
type grouped struct {
	keys []string
	by   map[string][]Fact
}

// add puts a fact in its group.
func (g *grouped) add(k string, f Fact) {
	if g.by == nil {
		g.by = map[string][]Fact{}
	}
	if _, ok := g.by[k]; !ok {
		g.keys = append(g.keys, k)
	}
	g.by[k] = append(g.by[k], f)
}

// moving writes the questions about the (subject, property) pair whose value changed most.
func moving(facts []Fact, first map[string]string) []Suggestion {
	var g grouped
	for _, f := range facts {
		g.add(f.SubjectID()+"\x00"+f.Property.ID, f)
	}
	var cands [][]Fact
	for _, k := range g.keys {
		fs := g.by[k]
		vals := map[string]bool{}
		dated := true
		for _, f := range fs {
			vals[value(f)] = true
			dated = dated && string(f.ValidFrom) != ""
		}
		if len(vals) > 1 && fs[0].Property.Cardinality == "one" && dated {
			cands = append(cands, fs)
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if len(cands[i]) != len(cands[j]) {
			return len(cands[i]) > len(cands[j])
		}
		return cands[i][0].SubjectName() < cands[j][0].SubjectName()
	})
	if len(cands) == 0 {
		return nil
	}
	grp := append([]Fact{}, cands[0]...)
	sortFacts(grp, func(a, b Fact) bool { return string(a.ValidFrom) < string(b.ValidFrom) })
	subject, p := grp[0].SubjectName(), nameOf(grp[0].Property)
	mid := dayOf(string(grp[0].ValidFrom)).AddDate(0, 0, 3)
	out := []Suggestion{{Group: "Right now", Q: questionFor(subject, p, "")},
		{Group: "A day in the world", Q: questionFor(subject, p, "on "+longDay(mid))}}
	if p.Kind == "data" {
		out = append(out, Suggestion{Group: "How it changed", Q: fmt.Sprintf("How did %s's %s change over time?",
			subject, p.Label)})
	} else {
		out = append(out, Suggestion{Group: "How it changed", Q: fmt.Sprintf("What is the history of what %s %s?",
			subject, p.Label)})
	}
	learned := daysOf(grp, first)
	if len(learned) > 1 {
		day := dayOf(learned[len(learned)-1]).AddDate(0, 0, -1)
		about := fmt.Sprintf("what %s %s?", subject, p.Label)
		if p.Kind == "data" {
			about = fmt.Sprintf("%s's %s?", subject, p.Label)
		}
		out = append(out, Suggestion{Group: "What we believed then",
			Q: fmt.Sprintf("What did we believe on %s about %s", longDay(day), about)})
	}
	if every := daysOf(facts, first); len(every) > 2 {
		since := dayOf(every[len(every)-1]).AddDate(0, 0, -21)
		out = append(out, Suggestion{Group: "What we learned",
			Q: fmt.Sprintf("What did we learn since %s?", longDay(since))})
	}
	return out
}

// daysOf are the sorted distinct days the facts were first on record.
func daysOf(fs []Fact, first map[string]string) []string {
	set := map[string]bool{}
	for _, f := range fs {
		if t, ok := first[f.ID]; ok {
			set[isoDate(t)] = true
		}
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// whoAndWhich writes the question about the object most facts point to, and the one about everything known of a
// subject.
func whoAndWhich(facts []Fact, before []Suggestion) []Suggestion {
	var g grouped
	for _, f := range facts {
		if f.Object != nil && f.State != "superseded" && stance(f) == "asserted" {
			g.add(f.ObjectID()+"\x00"+f.Property.ID, f)
		}
	}
	var many [][]Fact
	for _, k := range g.keys {
		if len(g.by[k]) > 1 {
			many = append(many, g.by[k])
		}
	}
	sort.SliceStable(many, func(i, j int) bool {
		if len(many[i]) != len(many[j]) {
			return len(many[i]) > len(many[j])
		}
		return many[i][0].ObjectName() < many[j][0].ObjectName()
	})
	var out []Suggestion
	if len(many) > 0 {
		f := many[0][0]
		out = append(out, Suggestion{Group: "Who and which",
			Q: fmt.Sprintf("Who %s %s?", f.Property.Label, f.ObjectName())})
	}
	switch {
	case len(before)+len(out) == 0 && len(facts) > 0:
		out = append(out, Suggestion{Group: "Right now",
			Q: fmt.Sprintf("What do we know about %s?", facts[0].SubjectName())})
	case len(facts) > 0:
		f := facts[0]
		if len(many) > 1 {
			f = many[1][0]
		}
		out = append(out, Suggestion{Group: "Everything about one thing",
			Q: fmt.Sprintf("What do we know about %s?", f.SubjectName())})
	}
	return out
}

// axesOf is the extent of transaction time over every version and of valid time over the facts.
func axesOf(ctx context.Context, st *store.Store) (*Axes, error) {
	tx, err := st.Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "min", Col: "tx_from"},
		store.Agg{Fn: "max", Col: "tx_from"})
	if err != nil {
		return nil, err
	}
	facts := expr.Eq("kind", "assertions")
	valid, err := st.Aggregate(ctx, store.Versions, facts, store.Agg{Fn: "min", Col: "valid_from"},
		store.Agg{Fn: "max", Col: "valid_to"})
	if err != nil {
		return nil, err
	}
	last, err := st.Aggregate(ctx, store.Versions, expr.And(facts, expr.IsNull("valid_to")),
		store.Agg{Fn: "max", Col: "valid_from"})
	if err != nil {
		return nil, err
	}
	until, _ := valid[1].(string)
	since, _ := last[0].(string)
	return &Axes{Tx: Extent{Min: tx[0], Max: tx[1]}, Valid: Extent{Min: valid[0],
			Max: basic.NilIfBlank(max(until, since))}},
		nil
}

// The argus.ask.v1.AskService handler: each call is bound to its scope (the request's, else the call's). Follow
// streams how the question was read, one event per read, and the answer. The tools are the agent tools of the MCP
// server.

// Handler serves AskService over the search domain. Gen, when set, is the model writer, Loop runs Reflect, Infer
// adds what follows by logic, Docs are the live documents and Reads tells what was not read yet, Groups
// groups what an overview read and Themes are the groups of linked entities.
type Handler struct {
	S      *search.Service
	Gen    llmgateway.Generator
	Loop   agentloop.Runner
	Infer  Inferrer
	Docs   Documents
	Reads  Reads
	Groups Grouper
	Themes Themer
	Extra  []tool.Set
}

// The access actions of AskService: asking and the starter questions are ask.query, the tool list is
// workspace.read. CallTool also needs the right of the tool it runs, which it asks for by itself.

// Calls are the procedures that the domain serves, each with the right it takes.
func (h *Handler) Calls() []rpc.Mount {
	ask, see := access.AskQuery, access.WorkspaceRead
	return []rpc.Mount{
		rpc.Call(askv1connect.AskServiceAskProcedure, ask, h.Ask),
		rpc.Stream(askv1connect.AskServiceFollowProcedure, ask, h.Follow),
		rpc.Call(askv1connect.AskServiceCallToolProcedure, see, h.CallTool),
		rpc.Call(askv1connect.AskServiceSuggestProcedure, ask, h.Suggest),
		rpc.Call(askv1connect.AskServiceListToolsProcedure, see, h.ListTools),
	}
}

// bind returns an asker for the request's scope, else the call's.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (context.Context, *Asker, error) {
	s, err := rpc.ScopeOf(ctx, sc)
	if err != nil {
		return ctx, nil, err
	}
	ctx = scope.With(ctx, s)
	b, err := h.S.For(ctx)
	if err != nil {
		return ctx, nil, err
	}
	return ctx, &Asker{B: b, Gen: h.Gen, Loop: h.Loop, Infer: h.Infer, Docs: h.Docs, Reads: h.Reads,
		Groups: h.Groups, Themes: h.Themes}, nil
}

// requestOf reads an AskRequest, at the point in time that the call views.
func requestOf(ctx context.Context, m *askv1.AskRequest) (Request, error) {
	r := Request{Question: m.GetQuestion(), World: m.GetWorld(), KnownAt: m.GetKnownAt(),
		CtxEntities: m.GetCtxEntities(), CtxProperties: m.GetCtxProperties(), Models: m.GetModels(),
		Options: OptionsOf(m.GetInclude(), m.GetLimits(), m.GetRanking()), BudgetUSD: m.GetLimits().GetBudgetUsd()}
	if p := store.ViewOf(ctx); p != nil {
		r.ValidAt, r.TxAt = p.ValidAt, p.TxAt
	}
	if err := r.ReadMode(m.GetMode()); err != nil {
		return r, err
	}
	if r.Judge = m.GetJudge(); r.Judge && m.GetMode() != overviewMode && m.GetMode() != themesMode {
		return r, fault.Invalid("a model judges an overview or themes, so judge needs one of these modes")
	}
	if m.Level != nil {
		level := int(m.GetLevel())
		r.Level = &level
	}
	var err error
	r.Today, err = DayOf(m.GetToday())
	return r, err
}

// DayOf reads the day that counts as today, the zero time when none is given.
func DayOf(today string) (time.Time, error) {
	if today == "" {
		return time.Time{}, nil
	}
	d, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return d, fault.Invalid("today is not a day: '%s'", today)
	}
	return d, nil
}

// OptionsOf reads the options of a question.
func OptionsOf(in *askv1.Include, l *askv1.Limits, k *settingsv1.Ranking) Options {
	o := Included(in)
	o.MaxFacts, o.MaxPassages, o.Rounds = int(l.GetFacts()), int(l.GetPassages()), int(l.GetRounds())
	o.EvidenceTokens, o.Tokens, o.Groups = int(l.GetEvidenceTokens()), int(l.GetTokens()), int(l.GetGroups())
	o.Ranking, o.Timeout = k, time.Duration(l.GetTimeoutMs())*time.Millisecond
	return o
}

// Included are the options that say what an answer may rest on.
func Included(in *askv1.Include) Options {
	if in == nil {
		return Options{}
	}
	return Options{Facts: in.Facts, Passages: in.Passages, Summaries: in.Summaries, Inferred: in.Inferred,
		Documents: in.Documents, Pending: in.Pending, ReviewedOnly: in.ReviewedOnly, MinConfidence: in.MinConfidence}
}

// Ask answers a question.
func (h *Handler) Ask(ctx context.Context, m *askv1.AskRequest) (*askv1.Answer,
	error) {
	return rpc.As[askv1.Answer](h.answer(ctx, m, Watch{}))
}

// answer answers a question, watched.
func (h *Handler) answer(ctx context.Context, m *askv1.AskRequest, w Watch) (*Answer, error) {
	ctx, a, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	req, err := requestOf(ctx, m)
	if err != nil {
		return nil, err
	}
	if err := kset.Validate(guidance.OfAnswer(m.GetGuidance())); err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	if req.Timeout, err = kset.AskTimeout(ctx, m.GetLimits().GetTimeoutMs()); err != nil {
		return nil, err
	}
	req.Watch, req.Waiting = w, true
	return a.Ask(guidance.ForAnswer(store.Live(ctx), m.GetGuidance()), req)
}

// Follow answers a question and streams how, each step as soon as it is done.
func (h *Handler) Follow(ctx context.Context, m *askv1.AskRequest,
	st *connect.ServerStream[askv1.AskEvent]) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	send := func(e *askv1.AskEvent, err error) {
		if err == nil {
			err = st.Send(e)
		}
		if err != nil {
			stop(err)
		}
	}
	out, err := h.answer(ctx, m, Watch{
		Plan: func(it Interpretation) {
			x, err := rpc.Message[askv1.Interpretation](it)
			send(&askv1.AskEvent{E: &askv1.AskEvent_Reading{Reading: x}}, err)
		},
		Read: func(rd Read) {
			x, err := rpc.Message[structpb.Struct](rd)
			send(&askv1.AskEvent{E: &askv1.AskEvent_Read{Read: x}}, err)
		}})
	if err != nil {
		return err
	}
	x, err := rpc.Message[askv1.Answer](out)
	if err = cmp.Or(err, context.Cause(ctx)); err != nil {
		return err
	}
	return st.Send(&askv1.AskEvent{E: &askv1.AskEvent_Answer{Answer: x}})
}

// StatementsOf are statements as messages carry them.
func StatementsOf(in []Statement) []*askv1.Statement {
	kinds := map[string]askv1.StatementKind{kindStated: askv1.StatementKind_STATEMENT_KIND_STATED,
		kindConcluded: askv1.StatementKind_STATEMENT_KIND_CONCLUDED,
		kindMissing:   askv1.StatementKind_STATEMENT_KIND_MISSING}
	var list []*askv1.Statement
	for _, x := range in {
		p := &askv1.Statement{Text: x.Text, Kind: kinds[x.Kind]}
		for _, n := range x.Sources {
			p.Citations = append(p.Citations, int32(n))
		}
		list = append(list, p)
	}
	return list
}

// Suggest writes starter questions that have an answer, and says who can word it.
func (h *Handler) Suggest(ctx context.Context, m *askv1.SuggestRequest) (*askv1.SuggestResponse, error) {
	ctx, a, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	res, err := rpc.As[askv1.SuggestResponse](a.Suggestions(ctx))
	if err != nil {
		return nil, err
	}
	if why := kset.WhyOff(ctx, "answer"); why != "" {
		res.Writer = &askv1.Writer{Why: why + " Answers are written by rules from the facts, at no cost."}
	} else {
		res.Writer = &askv1.Writer{Available: true, Model: llmgateway.Settled(ctx, "answer", nil).GetModel()}
	}
	return res, nil
}

// ListTools lists the agent tools with their input schemas.
func (h *Handler) ListTools(_ context.Context, _ *askv1.ListToolsRequest) (*askv1.ListToolsResponse, error) {
	out := &askv1.ListToolsResponse{}
	for _, t := range tool.All(Tools(), h.Extra) {
		b, err := json.Marshal(t.InputSchema)
		if err != nil {
			return nil, err
		}
		out.Tools = append(out.Tools, &askv1.Tool{Name: t.Name, Description: t.Description,
			InputSchemaJson: string(b)})
	}
	return out, nil
}

// allowed refuses a tool that the caller has no right to.
func allowed(ctx context.Context, extra []tool.Set, name string) error {
	return fault.As(fault.ErrUnavailable, tool.Allow(ctx, tool.All(Tools(), extra), name))
}

// CallTool runs one agent tool. A tool that cannot answer as asked says so in its result.
func (h *Handler) CallTool(ctx context.Context, m *askv1.CallToolRequest) (*askv1.CallToolResponse, error) {
	ctx, a, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	name, args := m.GetName(), []byte(m.GetArgumentsJson())
	if err := allowed(ctx, h.Extra, name); err != nil {
		return nil, err
	}
	out, err := a.Call(ctx, name, args, m.GetModels())
	if errors.Is(err, ErrNoTool) {
		out, err = tool.CallIn(ctx, h.Extra, name, args)
	}
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	isErr := false
	if mm, ok := out.(map[string]any); ok {
		_, isErr = mm["error"]
	}
	return &askv1.CallToolResponse{ResultJson: string(b), IsError: isErr}, nil
}

// The facts an answer is made of: the candidates read for what the question names, narrowed by its property,
// class and number filter and ranked, and the answers written from them (nothing in scope, how many, history,
// lookup) with the comparison against today.

// inScope keeps the facts that hold in the scope asked for.
func (r *run) inScope(fs []Fact) []Fact {
	var out []Fact
	for _, f := range fs {
		var ok bool
		switch {
		case r.intent == "history" && !r.period:
			ok = usable[f.State]
		case r.period:
			ok = overlapsWindow(f, r.vFrom, r.vTo)
		default:
			ok = holdsNow(f, r.tday)
		}
		if ok {
			out = append(out, f)
		}
	}
	return out
}

// candidates reads the facts about what the question names: raw is everything known at tx, any valid time, cand
// what holds in the scope asked for.
func (r *run) candidates() error {
	u := r.u
	point := r.vAt != "" && r.intent != "history"
	switch {
	case len(u.Entities) > 0:
		return r.entityFacts(point)
	case len(u.Properties) > 0 || len(u.Classes) > 0:
		var keys []search.FactQuery
		for _, p := range u.Properties[:min(2, len(u.Properties))] {
			keys = append(keys, search.FactQuery{PropertyID: p.ID})
		}
		if len(keys) == 0 {
			keys = []search.FactQuery{{ClassID: u.Classes[0].ID}}
		}
		for _, k := range keys {
			if point {
				got, err := r.rd.facts(r.ctx, r.vAt, r.tx, "live", r.upTo(600), k)
				if err != nil {
					return err
				}
				r.cand = append(r.cand, got...)
				continue
			}
			got, err := r.rd.facts(r.ctx, "", r.tx, "all", r.upTo(600), k)
			if err != nil {
				return err
			}
			r.raw = append(r.raw, got...)
			r.cand = append(r.cand, r.inScope(got)...)
		}
	default:
		return r.unanchored(point)
	}
	return nil
}

// upTo is how many facts are read for an answer: all of them when it counts.
func (r *run) upTo(most int) int {
	if r.u.Count || r.due != nil {
		return 0
	}
	return most
}

// entityFacts reads the facts of the named entities.
func (r *run) entityFacts(point bool) error {
	ents := r.u.Entities
	for _, e := range ents {
		q := search.FactQuery{EntityID: e.ID}
		got, err := r.rd.facts(r.ctx, "", r.tx, "all", r.upTo(400), q)
		if err != nil {
			return err
		}
		r.raw = append(r.raw, got...)
		if point {
			got, err := r.rd.facts(r.ctx, r.vAt, r.tx, "live", r.upTo(400), q)
			if err != nil {
				return err
			}
			r.cand = append(r.cand, got...)
		}
	}
	if !point {
		r.cand = r.inScope(r.raw)
	}
	if len(ents) > 1 {
		ids := map[string]bool{}
		for _, e := range ents {
			ids[e.ID] = true
		}
		var both []Fact
		for _, f := range r.cand {
			if len(ids) == 2 && superset(endIDs(f), ids) {
				both = append(both, f)
			}
		}
		if len(both) > 0 {
			r.cand = both
		}
	}
	return nil
}

// superset tells whether a holds every key of b.
func superset(a, b map[string]bool) bool {
	for k := range b {
		if !a[k] {
			return false
		}
	}
	return true
}

// mostRead is how many facts are looked through for words when nothing is named. Beyond it the search picks them.
const mostRead = 1500

// unanchored reads facts when nothing the graph knows is named: hybrid search now, or every fact at the point.
func (r *run) unanchored(point bool) error {
	var pool []Fact
	var err error
	switch {
	case r.tx == "" && r.vAt == "" && !r.period:
		r.sampled = true
		pool, err = r.foundFacts(r.q, basic.LimitOr(r.req.MaxFacts, maxCited), nil, r.when())
	case point:
		pool, err = r.rd.facts(r.ctx, r.vAt, r.tx, "live", mostRead, search.FactQuery{})
	default:
		pool, err = r.rd.facts(r.ctx, "", r.tx, "all", mostRead, search.FactQuery{})
	}
	if err == nil && len(pool) == mostRead {
		r.sampled = true
		pool, err = r.foundFacts(r.q, 50, nil, r.when())
	}
	if err != nil {
		return err
	}
	if r.period || (!point && r.tx != "") {
		pool = r.inScope(pool)
	}
	r.cand = slices.DeleteFunc(pool, func(f Fact) bool { return !basic.Overlap(r.kw, factWords(f)) })
	return nil
}

// narrow drops repeats, keeps the facts of the named properties, classes and number filter, and ranks them.
func (r *run) narrow() {
	r.cand = uniq(r.cand, nil)
	r.raw = uniq(r.raw, usable)
	u := r.u
	if len(r.pids) > 0 {
		hit := r.ofProps(r.cand)
		if len(hit) > 0 || len(u.Entities) == 0 {
			r.cand = hit
		} else {
			r.relaxed = true
		}
	}
	if len(u.Classes) > 0 && len(u.Entities) > 0 && len(r.cand) > 0 {
		r.cand = r.otherEnd()
	}
	if u.Filter != nil && len(r.cand) > 0 {
		r.cand = r.byNumber()
	}
	sortFacts(r.cand, func(a, b Fact) bool {
		sa, sb := score(a, u, r.kw), score(b, u, r.kw)
		if sa != sb {
			return sa > sb
		}
		if va, vb := string(a.ValidFrom), string(b.ValidFrom); va != vb {
			return va < vb
		}
		return a.ID < b.ID
	})
	if r.due != nil {
		r.cand = r.fallIn(r.cand)
	}
}

// ofProps keeps the facts of the named properties.
func (r *run) ofProps(fs []Fact) []Fact {
	var out []Fact
	for _, f := range fs {
		if r.pids[f.Property.ID] {
			out = append(out, f)
		}
	}
	return out
}

// byNumber keeps the facts whose value passes the number filter.
func (r *run) byNumber() []Fact {
	var keep []Fact
	for _, f := range r.cand {
		if x, ok := num(value(f)); ok && r.u.Filter.passes(x) {
			keep = append(keep, f)
		}
	}
	return keep
}

// otherTime tells whether the answer is about another time than now.
func (r *run) otherTime() bool {
	return (r.vAt != "" && r.vAt != r.tday) || r.tx != ""
}

// otherEnd keeps the facts whose other end is of a named class (all of them when none is).
func (r *run) otherEnd() []Fact {
	eids := map[string]bool{}
	for _, e := range r.u.Entities {
		eids[e.ID] = true
	}
	var out []Fact
	for _, f := range r.cand {
		if r.otherIs(f, eids) {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return r.cand
	}
	return out
}

// otherIs tells whether an end of a fact that is not a named entity is of a named class.
func (r *run) otherIs(f Fact, eids map[string]bool) bool {
	for _, end := range []*knowledge.EntityView{f.Subject, f.Object} {
		if end == nil || eids[end.ID] {
			continue
		}
		for _, c := range r.u.Classes {
			if r.o.IsA(end.ClassID, c.ID) {
				return true
			}
		}
	}
	return false
}

// passes applies the condition to a number.
func (c *Filter) passes(x float64) bool {
	n := c.N
	switch c.Op {
	case ">":
		return x > n
	case ">=":
		return x >= n
	case "<":
		return x < n
	case "<=":
		return x <= n
	}
	return x == n
}

// uniq drops repeated facts (and, with states, the facts in other states).
func uniq(fs []Fact, states map[string]bool) []Fact {
	seen := map[string]bool{}
	var out []Fact
	for _, f := range fs {
		if states != nil && !states[f.State] {
			continue
		}
		if id := f.ID; !seen[id] {
			seen[id] = true
			out = append(out, f)
		}
	}
	return out
}

// score ranks a fact for the question: named ends and properties, shared words, confidence and review.
func score(f Fact, u *understood, kw map[string]bool) float64 {
	sc := 0.0
	ends := endIDs(f)
	for _, e := range u.Entities {
		if ends[e.ID] {
			sc += 3.0
		}
	}
	for _, p := range u.Properties {
		if p.ID == f.Property.ID {
			sc += 2.0
			break
		}
	}
	words := factWords(f)
	n := 0
	for k := range kw {
		if words[k] {
			n++
		}
	}
	sc += float64(n) / float64(max(len(kw), 1))
	sc += 0.3 * f.Confidence
	switch f.Review {
	case "ACCEPTED":
		sc += 0.3
	case "REVIEWED":
		sc += 0.2
	}
	if f.State == "pending" {
		sc -= 0.4
	}
	if stance(f) != "asserted" {
		sc -= 0.2
	}
	return sc
}

// signature is what a fact says, for comparing two answers.
func signature(fs []Fact) map[string]bool {
	out := map[string]bool{}
	for _, f := range fs {
		out[sigOf(f)] = true
	}
	return out
}

// sigOf is the signature of one fact.
func sigOf(f Fact) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s", f.SubjectID(), f.Property.ID, value(f), f.AssertionStatus)
}

// sameSet tells whether two sets are equal.
func sameSet(a, b map[string]bool) bool {
	return len(a) == len(b) && superset(a, b)
}

// todayCompare is the same question asked of today, when the answer is about another time.
func (r *run) todayCompare(then []Fact) (*Comparison, error) {
	if !r.otherTime() || (len(r.u.Entities) == 0 && len(r.u.Properties) == 0) {
		return nil, nil
	}
	now, err := r.nowFacts()
	if err != nil {
		return nil, err
	}
	sortFacts(now, func(a, b Fact) bool {
		sa, sb := score(a, r.u, r.kw), score(b, r.u, r.kw)
		if sa != sb {
			return sa > sb
		}
		return a.ID < b.ID
	})
	st := signature(then)
	if sameSet(signature(now), st) {
		if len(then) > 0 {
			return &Comparison{Same: true, Text: "Nothing about this is different today."}, nil
		}
		return nil, nil
	}
	if len(now) == 0 {
		return &Comparison{Same: false, Text: "Today nothing on record holds for this."}, nil
	}
	var diff []Fact
	for _, f := range now {
		if !st[sigOf(f)] {
			diff = append(diff, f)
		}
	}
	if len(diff) == 0 {
		diff = now
	}
	var parts []string
	for _, f := range diff[:min(4, len(diff))] {
		parts = append(parts, fmt.Sprintf("%s [%d]%s.", sentence(f, false), r.cites.n(f, "today"), periodTail(f)))
	}
	text := strings.Join(parts, " ")
	if len(diff) > 4 {
		text += fmt.Sprintf(" And %d more.", len(diff)-4)
	}
	return &Comparison{Same: false, Text: text}, nil
}

// nowFacts are the facts that hold today for what the question names.
func (r *run) nowFacts() ([]Fact, error) {
	u := r.u
	var now []Fact
	if len(u.Entities) > 0 {
		for _, e := range u.Entities {
			got, err := r.holding(search.FactQuery{EntityID: e.ID}, 400)
			if err != nil {
				return nil, err
			}
			now = append(now, got...)
		}
		if len(u.Entities) > 1 {
			now = r.linkingAll(now)
		}
	} else {
		got, err := r.holding(search.FactQuery{PropertyID: u.Properties[0].ID}, 600)
		if err != nil {
			return nil, err
		}
		now = got
	}
	if len(r.pids) > 0 {
		now = r.ofProps(now)
	}
	return now, nil
}

// holding reads the live facts of a query that hold today.
func (r *run) holding(q search.FactQuery, limit int) ([]Fact, error) {
	got, err := r.rd.facts(r.ctx, "", "", "live", limit, q)
	if err != nil {
		return nil, err
	}
	var out []Fact
	for _, f := range got {
		if holdsNow(f, r.tday) {
			out = append(out, f)
		}
	}
	return out, nil
}

// linkingAll keeps the facts that link every named entity (all of them when none does).
func (r *run) linkingAll(fs []Fact) []Fact {
	ids := map[string]bool{}
	for _, e := range r.u.Entities {
		ids[e.ID] = true
	}
	var both []Fact
	for _, f := range fs {
		if superset(endIDs(f), ids) {
			both = append(both, f)
		}
	}
	if len(both) > 0 {
		return both
	}
	return fs
}

// subjName is the name of the first named entity.
func (r *run) subjName() string {
	if len(r.u.Entities) > 0 {
		return r.u.Entities[0].Name
	}
	return ""
}

// ptxt names the asked properties in quotes.
func (r *run) ptxt() string {
	var parts []string
	for _, p := range r.u.Properties[:min(2, len(r.u.Properties))] {
		parts = append(parts, "“"+p.Label+"”")
	}
	return strings.Join(parts, " or ")
}

// dayOf reads the day of a date or instant.
func dayOf(v string) time.Time {
	t, err := time.Parse("2006-01-02", isoDate(v))
	if err != nil {
		return time.Time{}
	}
	return t
}

// away is how many days a fact's valid interval lies from the pivot day (0 when it holds then).
func away(f Fact, pivot time.Time) int {
	a, b := string(f.ValidFrom), string(f.ValidTo)
	lo, hi := time.Time{}, time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	if a != "" {
		lo = dayOf(a)
	}
	if b != "" {
		hi = dayOf(b)
	}
	if !lo.After(pivot) && pivot.Before(hi) {
		return 0
	}
	da, db := int(math.Pow10(6)), int(math.Pow10(6))
	if a != "" {
		da = basic.Abs(int(pivot.Sub(lo).Hours() / 24))
	}
	if b != "" {
		db = basic.Abs(int(pivot.Sub(hi).Hours() / 24))
	}
	return min(da, db)
}

// byAway sorts facts by their distance from the pivot day, then id.
func byAway(fs []Fact, pivot time.Time) []Fact {
	out := append([]Fact{}, fs...)
	sortFacts(out, func(a, b Fact) bool {
		if x, y := away(a, pivot), away(b, pivot); x != y {
			return x < y
		}
		return a.ID < b.ID
	})
	return out
}

// nothing answers when no fact holds in the scope: the nearest in time, what else is known, or source passages.
func (r *run) nothing() (*Answer, error) {
	near := r.raw
	if len(r.pids) > 0 {
		near = r.ofProps(r.raw)
	}
	pivot := dayOf(orStr(r.vAt, orStr(r.vFrom, r.tday)))
	ents := r.u.Entities
	switch {
	case r.due != nil && len(ents) > 0 && len(r.due.all) > 0:
		r.otherDates()
	case len(ents) > 0 && len(near) > 0:
		r.nearest(near, pivot)
	case len(ents) > 0 && (len(r.cand) > 0 || len(r.raw) > 0):
		r.otherFacts(pivot)
	default:
		r.status = statusNone
		why := "No fact on record answers this" + r.scope + "."
		if r.lost() && len(r.raw) == 0 {
			why = r.unknown() + ", and no fact mentions it" + r.scope + "."
		}
		if err := r.passages(why); err != nil {
			return nil, err
		}
	}
	return r.besideToday()
}

// besideToday ends an answer that found only a part, with what holds today beside it.
func (r *run) besideToday() (*Answer, error) {
	if r.status == statusPartial && len(r.pids) > 0 {
		c, err := r.todayCompare(nil)
		if err != nil {
			return nil, err
		}
		r.compare = c
	}
	return r.finish()
}

// otherDates says that the date of a named thing does not fall in the time asked about, and which it is.
func (r *run) otherDates() {
	r.lines = append(r.lines, fmt.Sprintf("Nothing on record says that %s of **%s** falls%s. What is on record:",
		r.ptxt(), r.subjName(), r.scope))
	r.bullets(r.due.all[:min(5, len(r.due.all))])
	if r.due.wider > 0 {
		r.status = statusPartial
	}
}

// nearest lists the facts nearest in time to the point asked about.
func (r *run) nearest(near []Fact, pivot time.Time) {
	r.status = statusPartial
	subjName := r.subjName()
	what := "anything about **" + subjName + "**"
	if len(r.pids) > 0 {
		what = "what " + r.ptxt() + " was for **" + subjName + "**"
	}
	r.lines = append(r.lines, fmt.Sprintf("Nothing on record says %s%s. The nearest in time that is on record:", what,
		orStr(r.scope, " today")))
	top := byAway(near, pivot)
	top = top[:min(3, len(top))]
	sortFacts(top, func(a, b Fact) bool { return string(a.ValidFrom) < string(b.ValidFrom) })
	for _, f := range top {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, true), r.cites.n(f, "context"),
			periodTail(f)))
	}
}

// otherFacts says nothing links the entity to the property, and lists what is on record about it.
func (r *run) otherFacts(pivot time.Time) {
	r.status = statusPartial
	subjName := r.subjName()
	rest := r.cand
	if len(rest) == 0 {
		rest = byAway(r.raw, pivot)
	}
	known, is := "", "is"
	if r.tx != "" {
		known, is = ", as known on "+moment(r.tx)+",", "was"
	}
	r.lines = append(r.lines, fmt.Sprintf("Nothing on record%s links **%s** to %s at any time. What %s on record "+
		"about %s:", known, subjName, r.ptxt(), is, subjName))
	for _, f := range rest[:min(5, len(rest))] {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, r.past), r.cites.n(f, "context"),
			periodTail(f)))
	}
}

// withoutFacts answers from the other sources, when the options leave facts out.
func (r *run) withoutFacts() (*Answer, error) {
	r.status, r.shown = statusNone, true
	r.lines = append(r.lines, "Facts were left out of this answer, as asked.")
	if yes(r.req.Passages, true) {
		hits, _, err := r.foundPassages(r.q, basic.LimitOr(r.req.MaxPassages, fewPassages), r.when())
		if err != nil {
			return nil, err
		}
		r.fitting(hits)
	}
	return r.finish()
}

// passages says why no fact answers, and shows the source passages that mention the words of the question.
func (r *run) passages(why string) error {
	r.shown = true
	r.lines = append(r.lines, why)
	switch {
	case !yes(r.req.Passages, true):
		return nil
	case r.tx != "" && !r.pastPassages():
		r.notes = append(r.notes, "Source passages are only searched as they are today, so none are shown for a "+
			"question about past knowledge.")
		return nil
	}
	rs, err := r.search(search.Request{Q: r.q, Kinds: []string{"chunks"},
		Limit: basic.LimitOr(r.req.MaxPassages, fewPassages), When: r.when()}, "passages")
	if err != nil {
		return err
	}
	var hits []map[string]any
	for _, x := range rs {
		low := strings.ToLower(basic.String(x["text"]))
		if slices.ContainsFunc(r.u.Keywords, func(k string) bool { return strings.Contains(low, k) }) {
			hits = append(hits, x)
		}
	}
	if len(hits) == 0 {
		r.notes = append(r.notes, "Try naming an entity as it appears in the graph, or a property from the schema.")
		return nil
	}
	r.lines = append(r.lines, "These source passages mention the words of the question. They are text nobody has "+
		"turned into facts, not an answer:")
	r.listPassages(hits)
	return nil
}

// moreOf says how many more facts there are than were shown.
func (r *run) moreOf(n int) *More {
	out := &More{Count: n}
	if len(r.u.Entities) > 0 {
		out.EntityID = basic.Text(r.u.Entities[0].ID)
	}
	if len(r.u.Properties) > 0 {
		out.PropertyID = basic.Text(r.u.Properties[0].ID)
	}
	return out
}

// asserted are the candidates stated as fact.
func (r *run) asserted() []Fact {
	var out []Fact
	for _, f := range r.cand {
		if stance(f) == "asserted" {
			out = append(out, f)
		}
	}
	return out
}

// counted are the things that the question asks the number of, in the order of the facts, each with its first fact: the
// ends of the class that is named, or without a class the first end of each fact that the question does not name.
func (r *run) counted() ([]string, map[string]Fact) {
	named, family := map[string]bool{}, map[string]bool(nil)
	for _, e := range r.u.Entities {
		named[e.ID] = true
	}
	if len(r.u.Classes) > 0 {
		family = r.o.Family(r.u.Classes[0].ID)
	}
	var order []string
	first := map[string]Fact{}
	for _, f := range r.asserted() {
		for _, end := range []*knowledge.EntityView{f.Subject, f.Object} {
			if end == nil || named[end.ID] || (family != nil && !family[end.ClassID]) {
				continue
			}
			if _, ok := first[end.ID]; !ok {
				first[end.ID] = f
				order = append(order, end.ID)
			}
			if family == nil {
				break
			}
		}
	}
	return order, first
}

// count answers how many things match.
func (r *run) count() (*Answer, error) {
	order, first := r.counted()
	what := "thing"
	if len(r.u.Classes) > 0 {
		what = r.u.Classes[0].Label
	}
	pl, es, end := "s", "", ":"
	if len(order) == 1 {
		pl, es = "", "es"
	}
	if len(order) == 0 {
		end = "."
	}
	said := fmt.Sprintf("**%d** %s%s match%s%s%s", len(order), what, pl, es, r.scope, end)
	if len(order) == 0 && (len(r.u.missing) > 0 || len(r.unsure) > 0 || len(r.spare(nil)) > 0) {
		said = "Nothing was counted, because a part of the question could not be read."
	}
	r.lines = append(r.lines, said)
	most := basic.LimitOr(r.req.MaxFacts, maxCited)
	for _, id := range order[:min(most, len(order))] {
		f := first[id]
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, r.past), r.cites.n(f, "answer"),
			periodTail(f)))
	}
	if r.sampled {
		r.unsure = append(r.unsure, "The question names no kind of thing and no property, so this counts only what "+
			"the search found.")
	}
	if len(order) > most {
		r.more = r.moreOf(len(order) - most)
	}
	return r.finish()
}

// history answers with every value along the days of the world.
func (r *run) history() (*Answer, error) {
	hist := append([]Fact{}, r.cand...)
	sortFacts(hist, func(a, b Fact) bool {
		ka := []string{a.Property.Label, a.SubjectName(), string(a.ValidFrom), a.ID}
		kb := []string{b.Property.Label, b.SubjectName(), string(b.ValidFrom), b.ID}
		for i := range ka {
			if ka[i] != kb[i] {
				return ka[i] < kb[i]
			}
		}
		return false
	})
	subjName := r.subjName()
	if len(r.pids) == 0 && len(r.u.Entities) > 0 {
		r.lines = append(r.lines, fmt.Sprintf("Everything on record about **%s** over time%s:", subjName,
			scopeWords(nil, r.known)))
	} else {
		what, forName := "Every value", ""
		if len(r.u.Entities) > 0 {
			what = "The history"
		}
		if subjName != "" {
			forName = " for **" + subjName + "**"
		}
		var v *TimeScope
		if r.period {
			v = r.valid
		}
		r.lines = append(r.lines, fmt.Sprintf("%s on record%s%s:", what, forName, scopeWords(v, r.known)))
	}
	most := basic.LimitOr(r.req.MaxFacts, maxHistory)
	for _, f := range hist[:min(most, len(hist))] {
		vt := string(f.ValidTo)
		tail := periodTail(f)
		if tail == "" {
			tail = ", no dates known"
		}
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, vt != "" && isoDate(vt) <= r.tday),
			r.cites.n(f, "answer"), tail))
	}
	if len(hist) > most {
		r.more = r.moreOf(len(hist) - most)
	}
	tl, err := r.timelineOf(hist)
	if err != nil {
		return nil, err
	}
	r.timeline = tl
	return r.finish()
}

// lookup answers with what holds at the point.
func (r *run) lookup() (*Answer, error) {
	shown := r.cand[:min(basic.LimitOr(r.req.MaxFacts, maxCited), len(r.cand))]
	switch {
	case len(r.pids) == 0 && len(r.u.Entities) == 1 && len(r.u.Classes) == 0:
		r.lines = append(r.lines, fmt.Sprintf("This is what is on record about **%s**%s:", r.subjName(),
			orStr(r.scope, " today")))
		sorted := append([]Fact{}, shown...)
		sortFacts(sorted, func(a, b Fact) bool {
			if la, lb := a.Property.Label, b.Property.Label; la != lb {
				return la < lb
			}
			return string(a.ValidFrom) < string(b.ValidFrom)
		})
		r.bullets(sorted)
	case len(shown) == 1:
		r.single(shown[0])
	default:
		r.lines = append(r.lines, fmt.Sprintf("**%d** facts on record match%s:", len(r.cand), r.scope))
		r.bullets(shown)
	}
	if len(r.cand) > len(shown) {
		r.more = r.moreOf(len(r.cand) - len(shown))
	}
	r.lookupNotes(shown)
	c, err := r.todayCompare(r.cand)
	if err != nil {
		return nil, err
	}
	r.compare = c
	if len(r.u.Entities) > 0 && (len(r.pids) > 0 || len(shown) <= 3) {
		tl, err := r.timelineOf(shown)
		if err != nil {
			return nil, err
		}
		r.timeline = tl
	}
	return r.finish()
}

// bullets lists facts, each with its number among the citations and its period.
func (r *run) bullets(facts []Fact) {
	for _, f := range facts {
		r.lines = append(r.lines, fmt.Sprintf("- %s [%d]%s.", sentence(f, r.past), r.cites.n(f, "answer"),
			periodTail(f)))
	}
}

// settles tells whether a fact is about everything the question asks: each name, property, class and other word of the
// question is found in it. Only then does it say yes or no.
func (r *run) settles(f Fact) bool {
	words, ends := factWords(f), endIDs(f)
	if r.relaxed || (len(r.pids) > 0 && !r.pids[f.Property.ID]) {
		return false
	}
	for _, w := range r.u.unread {
		if !words[w] {
			return false
		}
	}
	for _, e := range r.u.Entities {
		if !ends[e.ID] {
			return false
		}
	}
	for _, c := range r.u.Classes {
		if !f.TouchesClass(r.o.Family(c.ID)) {
			return false
		}
	}
	return len(r.u.Ambiguous) == 0
}

// met tells whether an entity of the question, or another one with its name, is among the ends of facts.
func (r *run) met(e knowledge.EntityView, ends map[string]bool) bool {
	return slices.ContainsFunc(r.u.Entities, func(x knowledge.EntityView) bool {
		return x.Name == e.Name &&
			ends[x.ID]
	})
}

// single answers with one fact, and how long it held.
func (r *run) single(f Fact) {
	lead := strings.TrimLeft(r.scope, ", ")
	if r.due != nil {
		lead = strings.TrimLeft(scopeWords(r.valid, r.known), ", ")
	}
	if lead != "" {
		lead = strings.ToUpper(lead[:1]) + lead[1:] + ", "
	}
	sn := sentence(f, r.past)
	yn := ""
	if r.u.YesNo && r.settles(f) && (stance(f) == "asserted" || stance(f) == "negated") {
		yn = "Yes. "
		if stance(f) == "negated" {
			yn = "No. "
		}
	}
	if lead == "" && !strings.HasPrefix(sn, "**") && sn != "" {
		sn = strings.ToUpper(sn[:1]) + sn[1:]
	}
	r.lines = append(r.lines, fmt.Sprintf("%s%s%s [%d].", yn, lead, sn, r.cites.n(f, "answer")))
	if p := period(f); p != "" {
		verb := "holds"
		if vt := string(f.ValidTo); vt != "" && isoDate(vt) <= r.tday {
			verb = "held"
		}
		r.lines = append(r.lines, fmt.Sprintf("That %s %s.", verb, p))
	}
}

// lookupNotes notes disagreeing sources, named entities left out, facts held for review and no review at all.
func (r *run) lookupNotes(shown []Fact) {
	var keys []string
	vals := map[string]map[string]bool{}
	for _, f := range r.asserted() {
		if f.Property.Cardinality == "one" && f.Subject != nil && !r.period {
			k := f.SubjectID() + "\x00" + f.Property.Label
			if vals[k] == nil {
				vals[k] = map[string]bool{}
				keys = append(keys, k)
			}
			vals[k][value(f)] = true
		}
	}
	for _, k := range keys {
		if len(vals[k]) > 1 {
			_, pl, _ := strings.Cut(k, "\x00")
			r.notes = append(r.notes,
				fmt.Sprintf("The sources disagree: “%s” takes one value at a time, and %d are on "+
					"record for the same moment. Worth a review.", pl, len(vals[k])))
		}
	}
	r.coverageNotes(shown)
}

// coverageNotes notes named entities left out, facts held for review and facts nobody reviewed.
func (r *run) coverageNotes(shown []Fact) {
	ends := map[string]bool{}
	for _, f := range r.cand {
		for k := range endIDs(f) {
			ends[k] = true
		}
	}
	for _, e := range r.u.Entities {
		if !r.met(e, ends) {
			r.unsure = append(r.unsure, e.Name+" was recognised in the question but is not part of these facts. "+
				"Questions that combine two conditions are not supported yet.")
		}
	}
	for _, f := range shown {
		if f.State == "pending" {
			r.notes = append(r.notes, "At least one of these facts is held for review because the agents were not "+
				"sure of it.")
			break
		}
	}
	all := true
	for _, c := range r.cites.list {
		if c.CitedFact == nil || c.Review != "UNREVIEWED" {
			all = false
		}
	}
	if all {
		r.notes = append(r.notes, "No person has reviewed these facts yet.")
	}
}

// The ids agents pass to the tools. An agent that gives a name in the place of an id is understood when only one thing
// has that name, and is told what there is when none has.

// maxCompared is the most names that are compared letter by letter. In a larger graph only those
// that hold the word are.
const maxCompared = 5000

// idArgs are the arguments that hold an id, and the kind of thing each names.
var idArgs = []struct{ arg, kind string }{{"class_id", "class"}, {"property_id", "property"},
	{"subject_id", "entity"}, {"object_id", "entity"}, {"entity_id", "entity"}, {"from_id", "entity"},
	{"to_id", "entity"}, {"property_ids", "property"}}

// Mean puts ids in the place of names in the arguments of a tool. The second result says what is wrong when a name is
// nobody's or that of several things.
func (a *Asker) Mean(ctx context.Context, raw []byte) ([]byte, string, error) {
	in := map[string]any{}
	if len(raw) == 0 || json.Unmarshal(raw, &in) != nil {
		return raw, "", nil
	}
	var lab *labels
	changed := false
	for _, x := range idArgs {
		names, list := namesIn(in[x.arg])
		if len(names) == 0 {
			continue
		}
		if lab == nil {
			var err error
			if _, lab, err = a.labelsNow(ctx); err != nil {
				return nil, "", err
			}
		}
		for i, said := range names {
			id, why, err := a.meant(ctx, lab, x.kind, said)
			if why != "" || err != nil {
				return nil, why, err
			}
			changed, names[i] = changed || id != said, id
		}
		if in[x.arg] = names; !list {
			in[x.arg] = names[0]
		}
	}
	if !changed {
		return raw, "", nil
	}
	out, err := json.Marshal(in)
	return out, "", err
}

// namesIn are the texts of an argument, which is one or a list, and whether it is a list.
func namesIn(v any) ([]string, bool) {
	if one, ok := v.(string); ok && one != "" {
		return []string{one}, false
	}
	return args{"v": v}.strs("v"), true
}

// meant is labels.meant, for entities also of the past: an id that only old versions have is one.
func (a *Asker) meant(ctx context.Context, lab *labels, kind, said string) (string, string, error) {
	id, why := lab.meant(kind, said)
	if why == "" || kind != "entity" {
		return id, why, nil
	}
	vs, err := a.B.K.Store().VersionsOf(ctx, "entities", said)
	if len(vs) > 0 {
		return said, "", err
	}
	return "", why, err
}

// meant is the id of the thing of a kind that a text names, or why there is none.
func (l *labels) meant(kind, said string) (string, string) {
	if l.has(kind, said) {
		return said, ""
	}
	options := l.options(kind)
	n := textutil.NormName(said)
	var same []textutil.Option
	for _, o := range options {
		for _, name := range append([]string{o.Name}, o.Aliases...) {
			if textutil.NormName(name) == n {
				same = append(same, o)
				break
			}
		}
	}
	switch {
	case len(same) == 1:
		return same[0].ID, ""
	case len(same) > 1:
		names := make([]string, 0, 3)
		for _, o := range same[:min(len(same), 3)] {
			names = append(names, o.String())
		}
		return "", fmt.Sprintf("Several things are called %q. Use an id: %s.", said, strings.Join(names, ", "))
	}
	if kind == "entity" && len(options) > maxCompared {
		options = holding(options, n)
	}
	where := map[string]string{"entity": "search_entities finds entities by a part of their name.",
		"class": "get_ontology lists the classes.", "property": "get_ontology lists the properties."}[kind]
	offer := textutil.Offer
	if kind == "entity" {
		offer = textutil.Meant
	}
	where = cmp.Or(offer(said, options), where)
	return "", fmt.Sprintf("Unknown %s %q. %s", kind, said, where)
}

// holding are the options whose name holds a word.
func holding(options []textutil.Option, word string) []textutil.Option {
	var out []textutil.Option
	for _, o := range options {
		if strings.Contains(textutil.NormName(o.Name), word) {
			out = append(out, o)
		}
	}
	return out
}

// has tells whether an id is that of a thing of a kind, one that was merged or withdrawn included.
func (l *labels) has(kind, id string) bool {
	switch kind {
	case "class":
		_, ok := l.o.Class(id)
		return ok
	case "property":
		_, ok := l.o.Property(id)
		return ok
	}
	return l.ents[id] != nil
}

// options are the things of a kind that can be meant.
func (l *labels) options(kind string) []textutil.Option {
	var out []textutil.Option
	switch kind {
	case "class":
		for _, c := range l.o.ActiveClasses() {
			out = append(out, textutil.Option{Name: c.Label, ID: c.ID, Aliases: c.Aliases})
		}
	case "property":
		for _, p := range l.o.ActiveProperties("") {
			out = append(out, textutil.Option{Name: p.Label, ID: p.ID, Aliases: p.Aliases})
		}
	default:
		for _, id := range basic.SortedKeys(l.ents) {
			if e := l.ents[id]; store.Str(e, "status") == "active" {
				out = append(out, textutil.Option{Name: store.Str(e, "name"), ID: id,
					Aliases: store.Strings(e, "aliases")})
			}
		}
	}
	return out
}

// The options of a question: how much work goes into it, what the answer may rest on, how much of it, and how searches
// rank. Nobody has to set any. A question without options is answered as the mode and the settings say.

const (
	mostFacts    = 500
	mostPassages = 500
	mostRounds   = 20
)

// Options are the choices of one question. What is nil, zero or empty keeps the standard.
type Options struct {
	Reflect        bool    // a model searches several times before it answers
	Facts          *bool   // facts stated in a source
	Passages       *bool   // passages of the sources
	Summaries      *bool   // what is known about each entity, in sentences
	Inferred       *bool   // what follows from the facts by logic
	Documents      *bool   // sections of live documents
	Pending        *bool   // facts held for review
	ReviewedOnly   bool    // only facts a person stands behind
	MinConfidence  float64 // only facts with at least this confidence
	MaxFacts       int
	MaxPassages    int
	Tokens         int                 // the most tokens the model may use for the question, read and written
	EvidenceTokens int                 // the most text a model is given as evidence
	Rounds         int                 // how often a model may search before it has to answer
	Groups         int                 // the groups of an overview
	Judge          bool                // a model judges the groups of an overview or the themes, and writes the answer
	Level          *int                // the level of the themes to read, nil to choose one
	Ranking        *settingsv1.Ranking // how its searches find and order things
	Timeout        time.Duration       // the most the answer may take
}

// Check refuses options that make no sense.
func (o Options) Check() error {
	for _, x := range []struct {
		name    string
		n, most int
	}{{"facts", o.MaxFacts, mostFacts}, {"passages", o.MaxPassages, mostPassages}, {"rounds", o.Rounds, mostRounds},
		{"groups", o.Groups, mostGroups}} {
		if x.n < 0 || x.n > x.most {
			return fault.Invalid("the limit of %s goes up to %d", x.name, x.most)
		}
	}
	if o.Level != nil && *o.Level < 0 {
		return fault.Invalid("the level of the themes cannot be below 0, which is the broadest")
	}
	if most := kset.MostTimeoutMS * time.Millisecond; o.Timeout < 0 || o.Timeout > most {
		return fault.Invalid("an answer may take up to %s", basic.Spell(most))
	}
	if o.EvidenceTokens < 0 || o.Tokens < 0 {
		return fault.Invalid("a limit of tokens cannot be below 0")
	}
	if !(o.MinConfidence >= 0 && o.MinConfidence <= 1) {
		return fault.Invalid("the lowest confidence is between 0 and 1")
	}
	if !o.rests() {
		return fault.Invalid("an answer needs something to rest on: facts, passages, summaries, inferred facts or " +
			"documents")
	}
	return search.CheckRanking(o.Ranking)
}

// rests tells whether the options leave an answer anything to rest on.
func (o Options) rests() bool {
	return yes(o.Facts, true) || yes(o.Passages, true) || yes(o.Summaries, o.Reflect) || yes(o.Inferred, o.Reflect) ||
		yes(o.Documents, o.Reflect)
}

// yes is a choice, or the standard when it was not made.
func yes(v *bool, standard bool) bool {
	if v == nil {
		return standard
	}
	return *v
}

// keeps tells whether an answer may rest on a fact.
func (o Options) keeps(f Fact) bool {
	return (f.State != "pending" || yes(o.Pending, true)) && (!o.ReviewedOnly || reviewed(f.Review)) &&
		f.Confidence >= o.MinConfidence
}

// narrows tells whether the options rule out any fact.
func (o Options) narrows() bool {
	return o.ReviewedOnly || o.MinConfidence > 0 || !yes(o.Pending, true)
}

// Inferrer says what follows about an entity by logic, without what is stated. The reasoner is behind it.
type Inferrer interface {
	Inferred(ctx context.Context, entityID string, at bitemporal.Point, limit int) ([]Inference, error)
}

// Inference is something that follows from facts.
type Inference struct {
	ID      string
	Text    string
	Reason  string
	FactIDs []string
}

// Choose sets kinds of sources by name: what the answer may rest on, or what it has to do without.
func (o *Options) Choose(kinds []string, on bool) error {
	for _, k := range kinds {
		switch k {
		case "facts":
			o.Facts = &on
		case "passages":
			o.Passages = &on
		case "summaries":
			o.Summaries = &on
		case "inferred":
			o.Inferred = &on
		case "documents":
			o.Documents = &on
		case "pending":
			o.Pending = &on
		default:
			return fault.Invalid("unknown source '%s' (facts, passages, summaries, inferred, documents, pending)", k)
		}
	}
	return nil
}

// ReadMode sets who answers: rules, which is the standard, model, reflect, overview or themes.
func (r *Request) ReadMode(mode string) error {
	switch mode {
	case "", "rules", "reflect":
		r.Mode, r.Reflect = "rules", mode == "reflect"
	case "model", overviewMode, themesMode:
		r.Mode = mode
	default:
		return fault.Invalid("mode is rules, model, reflect, overview or themes")
	}
	return nil
}

// Reading facts at a point of the plane through the search domain's read models, with a record of every read, and
// the numbered citations of an answer.

// usable are the fact states an answer may use.
var usable = map[string]bool{"committed": true, "superseded": true, "pending": true}

// maxCited, maxHistory and fewPassages are how many facts and passages an answer lists when its limits are not set.
const (
	maxCited    = 8
	maxHistory  = 12
	fewPassages = 3
)

// reader reads fact views at a point and records each read.
type reader struct {
	x     *search.Explorer
	keeps func(Fact) bool // nil keeps every fact
	watch func(Read)
	reads []Read
}

// note records a step of retrieval and tells who watches.
func (r *reader) note(rd Read) {
	r.reads = append(r.reads, rd)
	if r.watch != nil {
		r.watch(rd)
	}
}

// kept leaves out the facts that the options rule out, and those about something that waits for a fixed list or was
// rejected.
func (r *reader) kept(fs []Fact) []Fact {
	return slices.DeleteFunc(fs, func(f Fact) bool { return f.Aside || r.keeps != nil && !r.keeps(f) })
}

// facts reads the fact views of a query at (validAt, txAt) in a state (live, all or one status).
func (r *reader) facts(ctx context.Context, validAt, txAt, state string, limit int, q search.FactQuery) ([]Fact,
	error) {
	t0 := time.Now()
	q.State, q.Limit = state, limit
	items, total, err := r.x.Facts(store.WithView(ctx, bitemporal.Point{ValidAt: validAt, TxAt: txAt}), q)
	if err != nil {
		return nil, err
	}
	rd := Read{"step": "facts", "valid_at": basic.NilIfBlank(validAt), "tx_at": basic.NilIfBlank(txAt), "state": state,
		"found": total, "ms": float64(time.Since(t0).Microseconds()) / 1000}
	if q.EntityID != "" {
		rd["entity_id"] = q.EntityID
	}
	if q.PropertyID != "" {
		rd["property_id"] = q.PropertyID
	}
	if q.ClassID != "" {
		rd["class_id"] = q.ClassID
	}
	r.note(rd)
	return r.kept(items), nil
}

// byIDs reads fact views by id as believed at txAt, leaving out those that do not exist or are ruled out.
func (r *reader) byIDs(ctx context.Context, ids []string, txAt string) ([]Fact, error) {
	got, err := r.x.FactsNamed(store.WithView(ctx, bitemporal.Point{TxAt: txAt}), ids)
	return r.kept(got), err
}

// holdsNow tells whether a fact is live and still true on the day.
func holdsNow(f Fact, today string) bool {
	return f.Live() && (f.ValidTo == "" || isoDate(string(f.ValidTo)) > today)
}

// overlapsWindow tells whether a usable fact held at some time in [from, to).
func overlapsWindow(f Fact, from, to string) bool {
	return usable[f.State] && bitemporal.Overlaps(string(f.ValidFrom), string(f.ValidTo), from, to)
}

// isoDate is the date of a date or an instant.
func isoDate(at string) string {
	return at[:min(len(at), len(time.DateOnly))]
}

// boldRe finds the bold marks of a sentence.
var boldRe = regexp.MustCompile(`\*\*`)

// nameOf names a property.
func nameOf(p knowledge.PropertyView) PropertyName {
	return PropertyName{ID: p.ID, Label: p.Label, Kind: p.Kind}
}

// endOf names an end of a fact, nil for none.
func endOf(e *knowledge.EntityView) *EntityName {
	if e == nil {
		return nil
	}
	return &EntityName{ID: e.ID, Name: e.Name, Class: e.Class}
}

// maxQuotes is the most passages a citation carries.
const maxQuotes = 3

// cite is the citation of a fact.
func cite(f Fact, n int, role string) Citation {
	quotes := []Quote{}
	for _, e := range f.Evidence[:min(maxQuotes, len(f.Evidence))] {
		quotes = append(quotes, Quote{Quote: e.Quote, DocID: e.DocID, DocTitle: basic.Text(e.DocTitle), Start: e.Start,
			End: e.End, Speaker: e.Speaker, Context: e.Context})
	}
	return Citation{N: n, Kind: "fact", Role: role, ID: f.ID, Text: boldRe.ReplaceAllString(sentence(f, false), ""),
		CitedFact: &CitedFact{Subject: endOf(f.Subject), Property: nameOf(f.Property), Object: endOf(f.Object),
			Value: value(f), Stance: f.AssertionStatus, State: f.State, Review: f.Review, Confidence: f.Confidence,
			Locked: f.Locked, ValidFrom: f.ValidFrom, ValidTo: f.ValidTo, LearnedAt: f.CreatedAt,
			sentence: f.Sentence, unusual: knowledge.OnlyKinds(f.Violations),
			timeSaid:  f.TimeSaid,
			sourceDay: f.SourceDay && f.EvidenceCount < 2},
		Evidence: quotes, EvidenceCount: f.EvidenceCount}
}

// cites numbers citations in order of first use.
type cites struct {
	said []Fact // the facts that the answer itself lists
	list []Citation
	byID map[string]int
}

// n is the number of a fact, citing it on first use. A fact that was changed in place since the moment asked about is
// cited again as it is today, since the card of the first citation shows what it was.
func (c *cites) n(f Fact, role string) int {
	if c.byID == nil {
		c.byID = map[string]int{}
	}
	id := f.ID
	x := cite(f, len(c.list)+1, role)
	if n, ok := c.byID[id]; ok && (role != "today" || sameCard(c.list[n-1], x)) {
		return n
	}
	c.byID[id] = len(c.list) + 1
	c.list = append(c.list, x)
	if role == "answer" {
		c.said = append(c.said, f)
	}
	return c.byID[id]
}

// sameCard tells whether two citations of one fact say the same about it.
func sameCard(a, b Citation) bool {
	return a.Text == b.Text && a.ValidFrom == b.ValidFrom && a.ValidTo == b.ValidTo
}

// passage cites a source passage around the first of the words it contains, with the header row of the table that the
// words lie in.
func (c *cites) passage(r map[string]any, words []string) int {
	text := basic.String(r["text"])
	runes := []rune(text)
	low := strings.ToLower(text)
	at := -1
	for _, w := range words {
		if before, _, ok := strings.Cut(low, w); ok {
			p := len([]rune(before))
			if at < 0 || p < at {
				at = p
			}
		}
	}
	at = max(at, 0)
	a := max(0, at-80)
	snip := strings.TrimSpace(string(runes[a:min(len(runes), a+300)]))
	if a > 0 {
		snip = "…" + snip
	}
	if a+300 < len(runes) {
		snip += "…"
	}
	start, title := intOf(r["start"]), basic.String(r["label"])
	c.list = append(c.list, Citation{N: len(c.list) + 1, Kind: "passage", Role: "context", ID: basic.String(r["id"]),
		Text: orStr(title, "source"), Evidence: []Quote{{Quote: snip, DocID: basic.String(r["doc_id"]),
			DocTitle: basic.Text(title),
			Start:    start + a, End: start + min(len(runes), a+300), Context: basic.Text(columnsAt(r, a))}},
		EvidenceCount: 1})
	return len(c.list)
}

// columnsAt is the header row of the table that a place in a passage lies in, also when the table began before the
// passage did.
func columnsAt(r map[string]any, at int) string {
	above := basic.String(r["table_header"])
	if above != "" {
		above += "\n"
	}
	return docs.HeaderAbove(above+basic.String(r["text"]), len([]rune(above))+at)
}

// intOf reads a number as an int.
func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int32:
		return int(x)
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

// withoutPassages is a copy without the passages the rules show, numbered anew. A model looks for passages again and
// gets them in full.
func (c *cites) withoutPassages() *cites {
	out := &cites{byID: map[string]int{}}
	for _, x := range c.list {
		if x.Kind == kindPassage {
			continue
		}
		x.N = len(out.list) + 1
		id := x.ID
		if x.Kind != kindFact {
			id = x.key()
		}
		out.byID[id] = x.N
		out.list = append(out.list, x)
	}
	return out
}

// Overview: an answer to a question about everything, such as what people complain about. Ask reads the best facts and
// passages for the words and the meaning of the question, many more than another answer lists, and shows them in groups
// that it makes on the spot. Nothing is stored, no model is called, and every part cites its source. The rules cannot
// judge whether a source helps, so the order of the search stands, and the answer says how much was read.

const (
	overviewMode     = "overview"
	overviewFacts    = 100
	overviewPassages = 100
	mostGroups       = 24
	standardGroups   = 10 // the most groups when the question does not say how many
	groupWords       = 3  // words in the name of a group without entities
	groupNames       = 2  // entities in the name of a group
	groupLines       = 3  // sources of a group that the text shows, the others are in the citations
	groupSnippet     = 200
)

// plainWords ask for an overview and say nothing of what it is about. A search for them finds the wrong sources, such
// as museums for "what does the collection say about each kind of politician".
var plainWords = wordSet(`different various main major common often general overall whole kind kinds type types sort
sorts say says said saying tell tells told talk talks talking mention mentions mentioned describe explain
summarise summarize summary overview topic topics theme themes collection corpus source sources document documents
not does did been were have had will would can could its his her hers their them they he she we our you your who which
this that these those than then also such other others into only after before when where while`)

// subject are the words of the question that say what an overview is about, or all of it when it has none. What the
// ontology calls the same is added, so "contracts" also finds the facts of the property "contract award".
func (r *run) subject() string { return orStr(r.topic(), r.q) }

// topic is subject for a question that may have none, such as "what are the main themes".
func (r *run) topic() string {
	var out []string
	for _, w := range strings.Fields(r.q) {
		k := key(w)
		if len(k) > 1 || len(k) == 1 && !stopWords[k[0]] && !fillers[k[0]] && !plainWords[k[0]] {
			out = append(out, strings.Trim(w, "?!.,:;"))
		}
	}
	for _, p := range r.u.Properties {
		out = append(out, p.Label)
	}
	for _, c := range r.u.Classes {
		out = append(out, c.Label)
	}
	return strings.Join(out, " ")
}

// Grouper puts what was read for one question into groups. Groups of an index that is kept can take its place.
type Grouper interface {
	// Group gives every hit a group, and words that tell each group from the others, the best first. Groups count from
	// 0 and none is empty. There may be fewer than asked for.
	Group(ctx context.Context, hits []Hit, groups int) (of []int, words [][]string, err error)
}

// Hit is a fact or a passage that a question found, as a grouper reads it.
type Hit struct {
	Text   string
	Vector []float32 // what it means, nil when no embedding model is set up
}

// Overview counts what an overview read, and holds its groups.
type Overview struct {
	Facts     int             `json:"facts"`
	Passages  int             `json:"passages"`
	Documents int             `json:"documents"`
	More      bool            `json:"more"` // the limits kept it from reading further
	Groups    []OverviewGroup `json:"groups"`
	Levels    []int           `json:"levels,omitempty"`  // how many themes each level has, when themes were read
	Level     int             `json:"level,omitempty"`   // the level of the themes that were read
	Weighed   int             `json:"weighed,omitempty"` // how many groups or themes a model judged
}

// OverviewGroup is a part of an overview. Citations are the numbers of its sources, the best first.
type OverviewGroup struct {
	Name      string `json:"name"`
	Entities  []Name `json:"entities"`
	Facts     int    `json:"facts"`
	Passages  int    `json:"passages"`
	Documents int    `json:"documents"`
	Citations []int  `json:"citations"`

	ThemeID string  `json:"theme_id,omitempty"` // the theme that the group is
	Score   float64 `json:"score,omitempty"`    // how much the theme says about the question, 0 to 100
	Size    int     `json:"size,omitempty"`     // how many entities are in the theme
	Points  []Point `json:"points,omitempty"`   // what a model read in it, the best first
}

// finding is a hit with what it is cited from: a fact or a passage.
type finding struct {
	Hit
	fact *Fact
	row  map[string]any
}

// docs are the documents that a finding stands in.
func (f finding) docs() []string {
	if f.fact == nil {
		return []string{basic.String(f.row["doc_id"])}
	}
	var out []string
	for _, e := range f.fact.Evidence {
		out = append(out, e.DocID)
	}
	return out
}

// ends are the entities of a fact.
func (f finding) ends() []Name {
	if f.fact == nil {
		return nil
	}
	var out []Name
	for _, e := range []*knowledge.EntityView{f.fact.Subject, f.fact.Object} {
		if e != nil && e.Name != "" {
			out = append(out, Name{ID: e.ID, Name: e.Name})
		}
	}
	return out
}

// overviewOf answers with an overview.
func (r *run) overviewOf() (*Answer, error) {
	r.shown, r.vectors = true, map[string][]float32{}
	found, more, err := r.survey()
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		r.status = statusNone
		r.lines = append(r.lines, "The sources say nothing about this"+r.scope+".")
		return r.finish()
	}
	of, words, err := r.grouped(found)
	if err != nil {
		return nil, err
	}
	o := &Overview{More: more}
	o.Facts, o.Passages, o.Documents = tally(found)
	r.overview = o
	r.readWords(o, len(words), found)
	parts, place := make([][]finding, len(words)), make([]float64, len(words))
	for i, f := range found {
		parts[of[i]] = append(parts[of[i]], f)
		place[of[i]] += float64(i)
	}
	names := namesOf(parts, r.u.Entities)
	order := make([]int, len(parts))
	for g := range parts {
		order[g] = g
		place[g] /= float64(max(1, len(parts[g])))
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(place[a], place[b]) })
	for _, g := range order {
		r.overviewGroup(parts[g], names[g], words[g])
	}
	r.byRules("No model judged these sources. They are the closest to the words and the meaning of " +
		"the question, in the order of the search.")
	return r.finish()
}

// survey reads the facts and passages for an overview, best first with both kinds in turns, and tells whether there may
// be more.
func (r *run) survey() ([]finding, bool, error) {
	var facts, passages []finding
	more, about := false, r.subject()
	if yes(r.req.Facts, true) {
		n := basic.LimitOr(r.req.MaxFacts, overviewFacts)
		fs, err := r.foundFacts(about, n, nil, r.when())
		if err != nil {
			return nil, false, err
		}
		for i := range fs {
			facts = append(facts, finding{fact: &fs[i], Hit: Hit{Text: boldRe.ReplaceAllString(sentence(fs[i], false),
				""), Vector: r.vectors[fs[i].ID]}})
		}
		more = len(fs) >= n
	}
	if yes(r.req.Passages, true) {
		n := basic.LimitOr(r.req.MaxPassages, overviewPassages)
		rows, _, err := r.foundPassages(about, n, r.when())
		if err != nil {
			return nil, false, err
		}
		for _, x := range rows {
			passages = append(passages, finding{row: x, Hit: Hit{Text: basic.String(x["text"]),
				Vector: r.vectors[basic.String(x["id"])]}})
		}
		more = more || len(rows) >= n
	}
	var out []finding
	for i := range max(len(facts), len(passages)) {
		out = append(out, facts[min(i, len(facts)):min(i+1, len(facts))]...)
		out = append(out, passages[min(i, len(passages)):min(i+1, len(passages))]...)
	}
	return out, more, nil
}

// grouped puts findings into groups. Without a grouper all of them are one.
func (r *run) grouped(found []finding) ([]int, [][]string, error) {
	n := r.req.Groups
	if n == 0 {
		n = min(standardGroups, int(math.Ceil(math.Sqrt(float64(len(found))))))
	}
	if r.a.Groups == nil || n == 1 {
		return make([]int, len(found)), [][]string{nil}, nil
	}
	hits := make([]Hit, len(found))
	for i, f := range found {
		hits[i] = f.Hit
	}
	return r.a.Groups.Group(r.ctx, hits, n)
}

// readWords begins the answer with how much was read. When no source has a word of the question, it says so and counts
// as partial, because what is closest by meaning may be about something else.
func (r *run) readWords(o *Overview, groups int, found []finding) {
	line := fmt.Sprintf("Read %s from %s%s, in %s.", kinds(o.Facts, o.Passages, "**"),
		several(o.Documents, "document"), r.scope, several(groups, "group"))
	about := basic.SetOf(stems(r.subject(), nil))
	if !slices.ContainsFunc(found, func(f finding) bool {
		return basic.Overlap(about, basic.SetOf(stems(f.Text, nil)))
	}) {
		r.status = statusPartial
		line = "No source has the words of the question, so it may not be covered. These are the closest. " + line
	}
	r.lines = append(r.lines, line)
	if o.More {
		r.notes = append(r.notes, "There may be more. A higher limit for facts and passages reads further.")
	}
}

// several is a number of things, such as "2 documents".
func several(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

// kinds says how many facts and passages there are, each between marks, and leaves out a kind without any.
func kinds(facts, passages int, mark string) string {
	var out []string
	if facts > 0 {
		out = append(out, mark+several(facts, "fact")+mark)
	}
	if passages > 0 {
		out = append(out, mark+several(passages, "passage")+mark)
	}
	return strings.Join(out, " and ")
}

// tally counts the facts, passages and documents of findings.
func tally(fs []finding) (facts, passages, documents int) {
	seen := map[string]bool{}
	for _, f := range fs {
		if f.fact != nil {
			facts++
		} else {
			passages++
		}
		for _, d := range f.docs() {
			seen[d] = true
		}
	}
	return facts, passages, len(seen)
}

// namesOf are the entities that tell each group from the others: those that many of its facts and passages name and few
// of the other groups do. What the question names itself tells nothing.
func namesOf(parts [][]finding, asked []knowledge.EntityView) [][]Name {
	names := map[string]Name{}
	for _, part := range parts {
		for _, f := range part {
			for _, e := range f.ends() {
				names[e.ID] = e
			}
		}
	}
	for _, e := range asked {
		delete(names, e.ID)
	}
	in, all := make([]map[string]float64, len(parts)), map[string]float64{}
	for g, part := range parts {
		in[g] = map[string]float64{}
		for _, f := range part {
			text := " " + strings.Join(key(f.Text), " ") + " "
			for id, e := range names {
				if strings.Contains(text, " "+strings.Join(key(e.Name), " ")+" ") {
					in[g][id]++
					all[id]++
				}
			}
		}
	}
	out := make([][]Name, len(parts))
	for g := range parts {
		ids := slices.SortedFunc(maps.Keys(in[g]), func(a, b string) int {
			return cmp.Or(cmp.Compare(in[g][b]*in[g][b]/all[b], in[g][a]*in[g][a]/all[a]),
				strings.Compare(names[a].Name, names[b].Name))
		})
		for _, id := range ids {
			if len(out[g]) < groupNames && in[g][id] > 1 && in[g][id]*2 > all[id] {
				out[g] = append(out[g], names[id])
			}
		}
	}
	return out
}

// sameProperty is the name of the property that every finding is a fact of, if there is one.
func sameProperty(part []finding) string {
	if part[0].fact == nil || slices.ContainsFunc(part, func(f finding) bool {
		return f.fact == nil || f.fact.Property.ID != part[0].fact.Property.ID
	}) {
		return ""
	}
	return part[0].fact.Property.Label
}

// overviewGroup writes one group and cites all of its sources.
func (r *run) overviewGroup(part []finding, names []Name, words []string) {
	if len(names) == 0 && len(part) == 1 {
		names = part[0].ends()
	}
	g := OverviewGroup{Entities: basic.OrEmpty(names)}
	g.Facts, g.Passages, g.Documents = tally(part)
	var title []string
	for _, e := range names {
		title = append(title, e.Name)
	}
	if p := sameProperty(part); len(title) == 0 && p != "" {
		title = []string{p}
	}
	if len(title) == 0 {
		words = slices.DeleteFunc(slices.Clone(words), func(w string) bool { return stopWords[w] || plainWords[w] })
		title = words[:min(groupWords, len(words))]
	}
	g.Name = orStr(strings.Join(title, ", "), "What was found")
	lines := []string{"", fmt.Sprintf("**%s** (%s from %s)", g.Name, kinds(g.Facts, g.Passages, ""),
		several(g.Documents, "document"))}
	shown, cited := r.listed(part)
	r.lines = append(append(r.lines, lines...), shown...)
	g.Citations = cited
	r.overview.Groups = append(r.overview.Groups, g)
}

// listed writes the first sources of a group and cites all of them. Of sources with the same words it shows one.
func (r *run) listed(part []finding) (lines []string, cited []int) {
	shown := map[string]bool{}
	for _, f := range part {
		n, text := 0, ""
		if f.fact != nil {
			n, text = r.cites.n(*f.fact, "context"), sentence(*f.fact, r.past)
		} else {
			n = r.cites.passage(f.row, r.u.Keywords)
			text = "“" + textutil.Short(strings.Join(strings.Fields(r.cites.list[n-1].Evidence[0].Quote), " "),
				groupSnippet) + "”"
		}
		cited = append(cited, n)
		if len(shown) < groupLines && !shown[text] {
			shown[text] = true
			lines = append(lines, fmt.Sprintf("- %s [%d].", text, n))
		}
	}
	if rest := len(part) - len(shown); rest > 0 {
		lines = append(lines, fmt.Sprintf("- And %d more.", rest))
	}
	return lines, cited
}

// broad tells whether a question asks about everything: it names nothing on record, no number or date to look up and
// no order to put things in, so an overview may serve it better than the few facts that are closest to its words.
func (r *run) broad() bool {
	u := r.u
	return !r.surveys() && !r.req.Reflect && r.intent == "lookup" && r.due == nil && !u.Count &&
		u.standing == nil && u.Filter == nil && len(u.Entities) == 0 && len(u.Ambiguous) == 0 && len(u.missing) == 0 &&
		!r.tooEarly() && (r.status == statusNone || !r.lists())
}

// surveys tells whether the question asks for an overview, by what is alike or by themes.
func (r *run) surveys() bool { return r.req.Mode == overviewMode || r.req.Mode == themesMode }

// Themes: an answer from the groups of linked entities, in the two stages of the global search of GraphRAG. First every
// theme of one level gives a partial answer and a score from 0 to 100 for how much it helps. Then the best partial
// answers are joined. Without a model the score follows from the search: a theme scores by how many of the facts found
// for the question lie in it, the first ones counting most. A question without a subject, such as "what is this all
// about", has every theme tell its main findings, and the scores are the ratings of the themes.

const (
	themesMode = "themes"
	// themeFacts is how many facts are read to score the themes.
	themeFacts = 300
	// rankHalf is how far down the list a fact counts half of the first one.
	rankHalf = 20
	// leastScore is the score below which a theme is left out.
	leastScore = 5
)

// Themer reads the themes of the graph at a point.
type Themer interface {
	Themes(ctx context.Context, at bitemporal.Point, q knowledge.ThemeQuery) (*knowledge.ThemeList, error)
	Theme(ctx context.Context, at bitemporal.Point, id string) (*knowledge.ThemeReport, error)
	// Within gives the theme that each entity is in at a level, without those that are in none.
	Within(ctx context.Context, at bitemporal.Point, level int, entities []string) (map[string]string, error)
}

// partial is what one theme gives to an answer.
type partial struct {
	id    string
	score float64
	found []finding
}

// themesOf answers from the themes.
func (r *run) themesOf() (*Answer, error) {
	r.shown = true
	if r.a.Themes == nil || !yes(r.req.Facts, true) {
		return nil, fault.Invalid("an answer by themes needs facts to rest on")
	}
	n := basic.LimitOr(r.req.Groups, standardGroups)
	list, err := r.a.Themes.Themes(r.ctx, r.point(), knowledge.ThemeQuery{Limit: n})
	if err != nil {
		return nil, err
	}
	if len(list.Levels) == 0 {
		r.status = statusNone
		r.lines = append(r.lines, "There are no themes yet"+r.scope+", because no fact links two entities.")
		return r.finish()
	}
	o := &Overview{Levels: list.Levels, Level: levelFor(list.Levels, n, r.req.Level)}
	r.overview = o
	parts, err := r.partials(o, n)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		r.status, r.overview = statusNone, nil
		r.lines = append(r.lines, "No theme says anything about this"+r.scope+".")
		return r.finish()
	}
	if err := r.joined(parts); err != nil {
		return nil, err
	}
	if !list.Current {
		r.notes = append(r.notes, "New facts have come in since the themes were last found. They join them shortly.")
	}
	return r.finish()
}

// levelFor is the level to read: the one that was asked for, else the broadest with enough themes to fill the answer.
func levelFor(levels []int, n int, asked *int) int {
	if asked != nil {
		return min(*asked, len(levels)-1)
	}
	for level, have := range levels {
		if have >= n {
			return level
		}
	}
	return len(levels) - 1
}

// partials is the first stage: what each theme of the level gives, and how much it helps, the best first.
func (r *run) partials(o *Overview, n int) ([]partial, error) {
	if r.topic() == "" {
		list, err := r.a.Themes.Themes(r.ctx, r.point(), knowledge.ThemeQuery{Level: o.Level, Limit: n})
		if err != nil {
			return nil, err
		}
		out := make([]partial, len(list.Items))
		for i, t := range list.Items {
			out[i] = partial{id: t.ID, score: 10 * t.Rating}
		}
		r.byRules("The question names no subject, so these are the largest themes and what they say. " +
			"No model judged them.")
		return out, nil
	}
	facts, err := r.foundFacts(r.subject(), basic.LimitOr(r.req.MaxFacts, themeFacts), nil, r.when())
	if err != nil {
		return nil, err
	}
	for i := range facts {
		r.hits = append(r.hits, finding{fact: &facts[i]})
	}
	o.More = len(facts) >= basic.LimitOr(r.req.MaxFacts, themeFacts)
	out, loose, err := r.scored(o.Level)
	if err != nil {
		return nil, err
	}
	if loose > 0 {
		r.notes = append(r.notes, fmt.Sprintf("%s found for the question %s in no theme, because no other entity is "+
			"linked there.", several(loose, "fact"), isAre(loose)))
	}
	r.byRules("No model judged these themes. Each scores by how many of the facts found for the " +
		"question lie in it, the first ones counting most.")
	return out[:min(n, len(out))], nil
}

// scored are the themes of a level that hold facts found for the question. It counts the facts in none.
func (r *run) scored(level int) ([]partial, int, error) {
	ends := map[string]bool{}
	for _, f := range r.hits {
		for _, e := range f.ends() {
			ends[e.ID] = true
		}
	}
	if len(ends) == 0 {
		return nil, len(r.hits), nil
	}
	in, err := r.a.Themes.Within(r.ctx, r.point(), level, basic.SortedKeys(ends))
	out, loose := shareOut(r.hits, in)
	return out, loose, err
}

// isAre is the verb for a number of things.
func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// shareOut shares findings out to the themes of their entities and scores each theme. It counts the findings that are
// left over.
func shareOut(found []finding, in map[string]string) (out []partial, loose int) {
	at := map[string]int{}
	for rank, f := range found {
		theme := ""
		for _, e := range f.ends() {
			theme = orStr(theme, in[e.ID])
		}
		if theme == "" {
			loose++
			continue
		}
		i, ok := at[theme]
		if !ok {
			i = len(out)
			at[theme], out = i, append(out, partial{id: theme})
		}
		out[i].found = append(out[i].found, f)
		out[i].score += rankHalf / float64(rankHalf+rank)
	}
	most := 0.0
	for _, p := range out {
		most = max(most, p.score)
	}
	for i := range out {
		out[i].score = math.Round(100 * out[i].score / most)
	}
	slices.SortStableFunc(out, func(a, b partial) int { return cmp.Compare(b.score, a.score) })
	return slices.DeleteFunc(out, func(p partial) bool { return p.score < leastScore }), loose
}

// joined is the second stage: it writes the partial answers under each other, the best first.
func (r *run) joined(parts []partial) error {
	head := len(r.lines)
	var all []finding
	for _, p := range parts {
		t, err := r.a.Themes.Theme(r.ctx, r.point(), p.id)
		if err != nil {
			return err
		}
		found, lines, cited := p.found, []string(nil), []int(nil)
		if found == nil {
			found, lines, cited, err = r.told(t)
		} else {
			lines, cited = r.listed(found)
		}
		if err != nil {
			return err
		}
		all = append(all, found...)
		r.themeGroup(t, p.score, found, lines, cited)
	}
	o := r.overview
	o.Facts, _, o.Documents = tally(all)
	line := fmt.Sprintf("Read **%s** from %s%s, in %s of %s.", several(o.Facts, "fact"),
		several(o.Documents, "document"), r.scope, several(len(parts), "theme"), levelName(o.Level, len(o.Levels)))
	r.lines = slices.Insert(r.lines, head, line)
	if o.More {
		r.notes = append(r.notes, "There may be more. A higher limit for facts reads further.")
	}
	return nil
}

// levelName says which of so many levels this is, as the screen Themes does.
func levelName(level, of int) string {
	switch {
	case of == 1:
		return "the only level"
	case level == 0:
		return "the broadest level"
	case level == of-1:
		return "the finest level"
	}
	return fmt.Sprintf("level %d", level)
}

// told are the main findings of a theme, each with the numbers of its facts.
func (r *run) told(t *knowledge.ThemeReport) (found []finding, lines []string, cited []int, err error) {
	for i, f := range t.Findings {
		facts, err := r.rd.byIDs(r.ctx, f.FactIDs, r.tx)
		if err != nil {
			return nil, nil, nil, err
		}
		marks := ""
		for j := range facts {
			n := r.cites.n(facts[j], "context")
			if !slices.Contains(cited, n) {
				found, cited = append(found, finding{fact: &facts[j]}), append(cited, n)
			}
			if j < groupLines {
				marks += fmt.Sprintf(" [%d]", n)
			}
		}
		if i < groupLines && marks != "" {
			lines = append(lines, fmt.Sprintf("- %s%s.", strings.TrimSuffix(f.Text, "."), marks))
		}
	}
	if rest := len(t.Findings) - len(lines); rest > 0 && len(lines) == groupLines {
		lines = append(lines, fmt.Sprintf("- And %d more.", rest))
	}
	return found, lines, cited, nil
}

// themeGroup writes what one theme gives.
func (r *run) themeGroup(t *knowledge.ThemeReport, score float64, found []finding, lines []string, cited []int) {
	g := OverviewGroup{Name: t.Title, Entities: []Name{}, ThemeID: t.ID, Score: score, Size: t.Size, Citations: cited}
	g.Facts, _, g.Documents = tally(found)
	r.lines = append(r.lines, "", fmt.Sprintf("**%s** (score %.0f, %s from %s)", g.Name, score,
		several(g.Facts, "fact"), several(g.Documents, "document")))
	r.lines = append(r.lines, lines...)
	r.overview.Groups = append(r.overview.Groups, g)
}

// Judge: a model reads the groups of an overview or the themes, in the two stages of the global search of GraphRAG. The
// rules answer first, and theirs stands when the model fails. Then the model reads the groups in batches and gives
// points, each with a score from 0 to 100 and the sources it rests on. A group without a point is dropped. Themes are
// read from the broadest level down: only a theme that helps is opened, and when a finer one inside it helps too, that
// one takes its place. Last, the best points go to the model once more, which writes one answer from them.

const (
	weighStep, joinPrompt = "weigh", "join"
	// weighTokens is how many tokens of sources the model reads in the first stage, all batches together.
	weighTokens = 60000
	// batchTokens and batchGroups are the most that one batch holds. A large group is read in several.
	batchTokens, batchGroups = 6000, 10
	// pointTokens is how many tokens of points the second stage reads.
	pointTokens = 8000
	// atOnce is how many batches are read at the same time.
	atOnce = 4
	// mostThemes is how many themes are read for one question, of all levels together.
	mostThemes = 60
	// themeSources is how many facts of a theme are read.
	themeSources = 12
	// topPoints is how many points stand in for an answer that could not be written.
	topPoints = 10
	// longestWeighed is the most tokens the model may write about one batch, its thinking included.
	longestWeighed = 6000
)

// Point is one thing that a group says about the question, as a model read it. Score is how much it helps, 0 to 100.
type Point struct {
	Text      string  `json:"text"`
	Score     float64 `json:"score"`
	Citations []int   `json:"citations"`
}

// weighed is a group as the model reads it. Inside are the finer themes of a theme, and whole the theme it was opened
// from.
type weighed struct {
	OverviewGroup
	about  string
	inside []string
	whole  *weighed
	opened bool // a finer theme took its place
}

// judge is the state of one answer that a model judges.
type judge struct {
	r      *run
	out    *Answer
	e      *evidence
	room   int // tokens of sources that may still be read
	read   int // groups the model has judged
	missed int // groups it has not, because of a limit or an error
}

// judges tells whether a model reads the groups: it is asked for, and there is one.
func (r *run) judges() bool {
	return r.a.Gen != nil && kset.LLMOn(r.ctx, weighStep) && kset.LLMOn(r.ctx, "answer")
}

// byRules adds the note that no model judged what was found, which goes when one has.
func (r *run) byRules(note string) {
	r.notes, r.unjudged = append(r.notes, note), note
}

// judge has a model judge the groups and write the answer. When it cannot, the answer by rules stands.
func (r *run) judge(out *Answer) {
	if !r.judges() {
		why := orStr(kset.WhyOff(r.ctx, weighStep), kset.WhyOff(r.ctx, "answer"))
		out.WriterNote = orStr(why, "No model is configured.") + " These groups were put in order by rules."
		return
	}
	if r.overview == nil {
		return
	}
	before := slices.Clone(r.cites.list)
	j := &judge{r: r, out: out, e: r.newEvidence(0), room: basic.LimitOr(r.req.EvidenceTokens, weighTokens)}
	groups, err := j.groups()
	if err == nil {
		err = j.write(groups)
	}
	if err != nil {
		slog.WarnContext(r.ctx, "a language model did not judge an overview", "error", err)
		r.cites.list = before
		out.WriterNote = fmt.Sprintf("The model could not be used (%s), so rules put these groups in order.",
			r.whyNot(err))
		if errors.Is(err, errSmallBudget) {
			out.WriterNote = "The token budget is too small for a model, so rules put these groups in order."
		}
	}
}

// groups is the first stage: the groups that help, the best first.
func (j *judge) groups() ([]*weighed, error) {
	var all []*weighed
	var err error
	if j.r.req.Mode == themesMode {
		all, err = j.themes()
	} else {
		for _, g := range j.r.overview.Groups {
			g.Score, g.Citations = 0, slices.Clone(g.Citations)
			all = append(all, &weighed{OverviewGroup: g})
		}
		err = j.weigh(all)
	}
	all = slices.DeleteFunc(all, func(w *weighed) bool { return w.Score == 0 || w.opened })
	slices.SortStableFunc(all, func(a, b *weighed) int { return cmp.Compare(b.Score, a.Score) })
	return all[:min(len(all), basic.LimitOr(j.r.req.Groups, mostGroups))], err
}

// themes reads the themes from the broadest level down. With a level that was asked for, it reads that one alone.
func (j *judge) themes() ([]*weighed, error) {
	o, only := j.r.overview, j.r.req.Level != nil
	if !only {
		o.Level = 0
	}
	ids, err := j.first(o.Level)
	if err != nil {
		return nil, err
	}
	var all []*weighed
	whole := map[string]*weighed{}
	for {
		room := mostThemes - len(all)
		j.missed += max(0, len(ids)-room)
		next, err := j.level(o.Level, ids[:min(len(ids), room)], whole)
		if err != nil && len(all) > 0 {
			slog.WarnContext(j.r.ctx, "the finer themes were not judged", "error", err)
			return all, nil
		}
		all = append(all, next...)
		if ids = finer(next, whole); err != nil || only || len(ids) == 0 {
			return all, err
		}
		o.Level++
	}
}

// first are the themes of a level: those with facts found for the question, then those with the most behind them.
func (j *judge) first(level int) ([]string, error) {
	in, _, err := j.r.scored(level)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, p := range in {
		ids = append(ids, p.id)
	}
	list, err := j.r.a.Themes.Themes(j.r.ctx, j.r.point(), knowledge.ThemeQuery{Level: level, Limit: mostThemes})
	if err != nil {
		return nil, err
	}
	for _, t := range list.Items {
		ids = append(ids, t.ID)
	}
	ids = unique(ids)
	j.missed += max(0, list.Total-len(ids))
	return ids, nil
}

// finer are the themes inside those that help, the best first. Whole remembers what each lies in.
func finer(in []*weighed, whole map[string]*weighed) []string {
	var out []string
	in = slices.Clone(in)
	slices.SortStableFunc(in, func(a, b *weighed) int { return cmp.Compare(b.Score, a.Score) })
	for _, w := range in {
		if w.Score == 0 {
			break
		}
		for _, id := range w.inside {
			whole[id], out = w, append(out, id)
		}
	}
	return out
}

// level has the model judge the themes of one level. A theme that helps takes the place of the one it lies in.
func (j *judge) level(level int, ids []string, whole map[string]*weighed) ([]*weighed, error) {
	in, _, err := j.r.scored(level)
	if err != nil {
		return nil, err
	}
	found := map[string][]finding{}
	for _, p := range in {
		found[p.id] = p.found
	}
	var out []*weighed
	for _, id := range ids {
		t, err := j.r.a.Themes.Theme(j.r.ctx, j.r.point(), id)
		if err != nil {
			return nil, err
		}
		w := &weighed{about: t.Summary, whole: whole[id]}
		if t.Written != nil {
			w.about = t.Written.Title + ". " + t.Written.Summary
		}
		w.Name, w.Entities, w.ThemeID, w.Size = t.Title, []Name{}, t.ID, t.Size
		if w.Citations, err = j.sources(t, found[id]); err != nil {
			return nil, err
		}
		for _, x := range t.Inside {
			w.inside = append(w.inside, x.ID)
		}
		out = append(out, w)
	}
	if err := j.weigh(out); err != nil {
		return nil, err
	}
	for _, w := range out {
		if w.whole != nil && w.Score > 0 {
			w.whole.opened = true
		}
	}
	return out, nil
}

// sources are the numbers of the facts that stand for a theme: those found for the question, then those of its
// findings.
func (j *judge) sources(t *knowledge.ThemeReport, found []finding) ([]int, error) {
	var out []int
	for _, f := range found[:min(len(found), themeSources)] {
		out = append(out, j.r.cites.n(*f.fact, "context"))
	}
	var ids []string
	for _, f := range t.Findings {
		ids = append(ids, f.FactIDs...)
	}
	ids = unique(ids)
	facts, err := j.r.rd.byIDs(j.r.ctx, ids[:min(len(ids), themeSources)], j.r.tx)
	for _, f := range facts {
		out = append(out, j.r.cites.n(f, "context"))
	}
	out = unique(out)
	return out[:min(len(out), themeSources)], err
}

// batch is what the model reads at once: groups by their number, with the sources shown of each.
type batch struct {
	text    strings.Builder
	tokens  int
	sources map[int]map[int]bool
}

// batches packs groups, each with its name, what it is about and its sources. What has no room is left out.
func (j *judge) batches(groups []*weighed) []*batch {
	var out []*batch
	for i, w := range groups {
		var at *batch
		for _, n := range w.Citations {
			row := j.e.row(j.r.cites.list[n-1]) + "\n"
			size := agentloop.Tokens(row)
			if size > j.room {
				break
			}
			if at == nil && len(out) > 0 && len(out[len(out)-1].sources) < batchGroups {
				at = out[len(out)-1]
			}
			if at == nil || at.tokens+size > batchTokens {
				at = &batch{sources: map[int]map[int]bool{}}
				out = append(out, at)
			}
			at.add(i, n, w, row)
			j.room -= size
		}
		if at == nil {
			j.missed++
		} else {
			j.read++
		}
	}
	return out
}

// add writes one source of a group, with the name of the group before its first.
func (b *batch) add(i, n int, w *weighed, row string) {
	if b.sources[i] == nil {
		b.sources[i] = map[int]bool{}
		row = fmt.Sprintf("\nGroup %d: %s\n%s", i+1, w.Name, orStr(w.about, "Sources:")) + "\n" + row
	}
	b.sources[i][n] = true
	b.text.WriteString(row)
	b.tokens += agentloop.Tokens(row)
}

// weigh has the model judge groups, in batches. A batch that fails is left out, and the error is returned when all do.
func (j *judge) weigh(groups []*weighed) error {
	all := j.batches(groups)
	got, errs := make([]*gatewayv1.GenerateResponse, len(all)), make([]error, len(all))
	many := atOnce
	if j.r.req.Tokens > 0 || j.r.req.BudgetUSD > 0 {
		many = 1
	}
	for first := 0; first < len(all); first += many {
		var wg sync.WaitGroup
		last := min(len(all), first+many)
		for i := first; i < last; i++ {
			wg.Go(func() { got[i], errs[i] = j.ask(all[i]) })
		}
		wg.Wait()
		for i := first; i < last; i++ {
			j.take(groups, all[i], got[i])
		}
	}
	failed := 0
	for i, err := range errs {
		if err != nil {
			failed++
			j.read, j.missed = j.read-len(all[i].sources), j.missed+len(all[i].sources)
		}
	}
	j.r.rd.note(Read{"step": weighStep, "groups": len(groups), "found": len(slices.DeleteFunc(slices.Clone(groups),
		func(w *weighed) bool { return w.Score == 0 }))})
	if failed > 0 && failed == len(all) {
		return errs[0]
	}
	return nil
}

// ask has the model judge one batch.
func (j *judge) ask(b *batch) (*gatewayv1.GenerateResponse, error) {
	if most := j.r.req.BudgetUSD; most > 0 && j.out.CostUSD >= most {
		return nil, errSmallBudget
	}
	return j.r.a.generate(j.r.ctx, j.out, j.r.req, prompting{step: weighStep,
		system: StepPrompt(j.r.ctx, weighStep).System, schema: pointsSchema(), most: longestWeighed,
		input: prompts.Fill("ask/weigh_message", "question", j.out.Question, "today", nice(j.out.today),
			"scope", j.out.scope(), "sources", strings.TrimSpace(b.text.String()))})
}

// take keeps the points that name sources which the model was shown with that group.
func (j *judge) take(groups []*weighed, b *batch, got *gatewayv1.GenerateResponse) {
	if got == nil {
		return
	}
	j.out.spend(got.GetUsage())
	j.out.Model = orStr(got.GetModel(), j.out.Model)
	for _, v := range got.GetStructured().GetFields()["points"].GetListValue().GetValues() {
		f := v.GetStructValue().GetFields()
		i := int(f["group"].GetNumberValue()) - 1
		text, nums := takeMarks(f["text"].GetStringValue())
		for _, n := range f["sources"].GetListValue().GetValues() {
			nums = append(nums, int(n.GetNumberValue()))
		}
		score := min(100, f["score"].GetNumberValue())
		if text == "" || score <= 0 || len(nums) == 0 ||
			slices.ContainsFunc(nums, func(n int) bool { return !b.sources[i][n] }) {
			continue
		}
		w := groups[i]
		w.Points = append(w.Points, Point{Text: text, Score: score, Citations: unique(nums)})
		slices.SortStableFunc(w.Points, func(a, b Point) int { return cmp.Compare(b.Score, a.Score) })
		w.Score = w.Points[0].Score
	}
}

// pointsSchema is the structured output of the first stage.
func pointsSchema() *structpb.Struct {
	st, _ := structpb.NewStruct(map[string]any{"type": "object", "additionalProperties": false,
		"required": []any{"points"},
		"properties": map[string]any{"points": map[string]any{"type": "array", "items": map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"group", "text", "score", "sources"},
			"properties": map[string]any{"group": map[string]any{"type": "integer"},
				"text": map[string]any{"type": "string"}, "score": map[string]any{"type": "integer"},
				"sources": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}}}}}})
	return st
}

// write is the second stage: one answer from the best points.
func (j *judge) write(groups []*weighed) error {
	out := j.out
	if len(groups) == 0 && j.missed == 0 {
		j.r.unanswered(out, out.Model)
		out.Overview = nil
		return nil
	}
	if len(groups) == 0 {
		return errors.New("it found nothing in the part that it could read")
	}
	var points []Point
	from := map[string]string{}
	for _, w := range groups {
		for _, p := range w.Points {
			points, from[p.Text] = append(points, p), w.Name
		}
	}
	slices.SortStableFunc(points, func(a, b Point) int { return cmp.Compare(b.Score, a.Score) })
	var rows strings.Builder
	given, room := map[int]bool{}, pointTokens
	for _, p := range points {
		row := fmt.Sprintf("- score %.0f, from %q: %s\n", p.Score, from[p.Text],
			Statement{Text: p.Text, Sources: p.Citations}.inText(false))
		if room -= agentloop.Tokens(row); room < 0 {
			break
		}
		rows.WriteString(row)
		for _, n := range p.Citations {
			given[n] = true
		}
	}
	d, note := j.join(rows.String(), given)
	if note != "" {
		d = draft{enough: true}
		for i, p := range points[:min(topPoints, len(points))] {
			d.text += Statement{Text: "- " + p.Text, Sources: p.Citations}.inText(i > 0)
		}
	}
	out.WriterNote, out.Writer = note, writerModel
	out.Status = statusAnswered
	if !d.enough || d.partly || d.absent {
		out.Status = statusPartial
	}
	j.settle(groups, d.text)
	return nil
}

// join asks the model for the answer. One that names a source which no point rests on is asked for once more. The note
// says why there is none.
func (j *judge) join(points string, given map[int]bool) (draft, string) {
	const instead = "so the best points stand here as they are."
	system := StepPrompt(j.r.ctx, joinPrompt).System
	input := prompts.Fill("ask/join_message", "question", j.out.Question, "today", nice(j.out.today), "scope",
		j.out.scope(), "sources", points)
	again := ""
	for range rounds {
		d, err := j.r.a.draft(j.r.ctx, j.out, j.r.req, system, input+again)
		if err != nil {
			slog.WarnContext(j.r.ctx, "a language model did not join the points", "error", err)
			return d, fmt.Sprintf("The model judged the groups but wrote no answer (%s), "+instead,
				j.r.whyNot(err))
		}
		used, ok := 0, d.text != ""
		renumbered(d.text, func(n int) int {
			used, ok = used+1, ok && given[n]
			return n
		})
		if ok && (used > 0 || d.absent) {
			return d, ""
		}
		if d.text == "" {
			break
		}
		again = "\n\n" + prompts.Fill("ask/cite_again", "answer", d.text)
	}
	return draft{}, "The model's answer did not keep to the numbered sources, " + instead
}

// settle puts the answer and the groups that help in the place of what the rules wrote, and numbers their sources from
// 1 without a gap, those of the best group first.
func (j *judge) settle(groups []*weighed, text string) {
	r, now := j.r, map[int]int{}
	var kept []Citation
	number := func(n int) int {
		if now[n] == 0 {
			c := r.cites.list[n-1]
			now[n] = len(kept) + 1
			c.N = now[n]
			kept = append(kept, c)
		}
		return now[n]
	}
	o := &Overview{More: r.overview.More, Levels: r.overview.Levels, Level: r.overview.Level, Weighed: j.read}
	for _, w := range groups {
		g := w.OverviewGroup
		var ns []int
		for i := range g.Points {
			for k, n := range g.Points[i].Citations {
				g.Points[i].Citations[k] = number(n)
			}
			ns = append(ns, g.Points[i].Citations...)
		}
		for _, n := range g.Citations {
			ns = append(ns, number(n))
		}
		g.Citations = unique(ns)
		g.Facts, g.Passages, g.Documents = countedOf(kept, g.Citations)
		o.Groups = append(o.Groups, g)
	}
	all := make([]int, len(kept))
	for i := range all {
		all[i] = i + 1
	}
	o.Facts, o.Passages, o.Documents = countedOf(kept, all)
	r.cites.list, r.overview = kept, o
	j.out.Answer, j.out.Citations, j.out.Overview = renumbered(text, number), kept, o
	notes := slices.DeleteFunc(slices.Clone(r.notes), func(n string) bool { return n == r.unjudged })
	line := fmt.Sprintf("A model judged %s and kept %d.", several(j.read, j.thing()), len(groups))
	if j.missed > 0 {
		line += fmt.Sprintf(" It did not read %s more, because of a limit or an error.", several(j.missed, j.thing()))
	}
	j.out.Notes = append([]string{line}, notes...)
}

// thing is what the model judged.
func (j *judge) thing() string {
	if j.r.req.Mode == themesMode {
		return "theme"
	}
	return "group"
}

// countedOf counts the facts, passages and documents behind numbers of a list of citations.
func countedOf(from []Citation, ns []int) (facts, passages, documents int) {
	seen := map[string]bool{}
	for _, n := range ns {
		c := from[n-1]
		if c.Kind == kindPassage {
			passages++
		} else {
			facts++
		}
		for _, q := range c.Evidence {
			seen[q.DocID] = true
		}
	}
	return facts, passages, len(seen)
}

// renumbered gives every source number in a text another one.
func renumbered(text string, change func(n int) int) string {
	return numbersRe.ReplaceAllStringFunc(text, func(m string) string {
		var out strings.Builder
		for x := range strings.SplitSeq(m[1:len(m)-1], ",") {
			n, _ := strconv.Atoi(strings.TrimSpace(x))
			fmt.Fprintf(&out, "[%d]", change(n))
		}
		return out.String()
	})
}

// Reflect: a model that searches several times before it answers. It runs only when a question asks for it. The rules
// answer first, and what they found, with one look at every kind of source, is what the model starts from. Then it
// searches with the tools of ask.go, round by round, and ends with statements that are each marked as stated,
// concluded or missing and name their sources. An answer that names a source it was not given is sent back, and when no
// valid answer comes the rules answer stands.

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
		return r.keepRules(out, err)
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
	if r.ctx.Err() != nil && !fault.Late(r.ctx) {
		return r.ctx.Err()
	}
	if err != nil {
		slog.WarnContext(r.ctx, "a language model did not answer", "error", err)
		r.note(out, err)
		return nil
	}
	out.Model = got.Model()
	return r.settle(out, t.said)
}

// keepRules leaves the answer by rules when the time was over before a model was asked. Any other error stays one.
func (r *run) keepRules(out *Answer, err error) error {
	if !fault.Late(r.ctx) {
		return err
	}
	r.note(out, err)
	return nil
}

// note says on an answer by rules why the model gave none.
func (r *run) note(out *Answer, err error) {
	out.WriterNote = fmt.Sprintf("The model gave no answer (%s), so this one was written by rules.", r.whyNot(err))
	out.Stats.Reads, out.Stats.TookMS = basic.OrEmpty(r.rd.reads), r.took()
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
func unique[T comparable](ns []T) []T {
	out := []T{}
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
	out.Standing = nil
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

// The tools of Reflect. They read the graph and the documents the way the rest of Ask does, within the options and the
// times of the question, whatever the model asks for: nothing learned after the moment of knowledge asked about is
// found, and nothing that did not hold on a day set by hand. What they find gets the next numbers.

//go:embed reflect_tools.json
var reflectToolsJSON []byte

// reflectTools are the descriptions and arguments of the tools, by name.
var reflectTools = func() map[string]struct {
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
} {
	var out map[string]struct {
		Description string         `json:"description"`
		InputSchema map[string]any `json:"input_schema"`
	}
	if err := json.Unmarshal(reflectToolsJSON, &out); err != nil {
		panic(err)
	}
	return out
}()

const (
	entityFacts = 40 // how many facts about one entity are read at once
	inPeriod    = 3  // how many times more is searched when a period narrows what was found
)

// toolbox is what the model of one answer works with.
type toolbox struct {
	r    *run
	e    *evidence
	said verdict

	searched bool
	thorough bool // send an answer back once that says something is missing before anything was searched for
}

// asked are the arguments of all tools.
type asked struct {
	Query  string `json:"query"`
	Entity string `json:"entity"`
	From   string `json:"from"`
	To     string `json:"to"`
	Source int    `json:"source"`
}

// sorry is what a tool tells the model when it cannot do what was asked.
type sorry string

// Error is the text.
func (s sorry) Error() string { return string(s) }

// tool is a tool under its description.
func (t *toolbox) tool(name string,
	run func(context.Context, json.RawMessage) (agentloop.Result, error)) agentloop.Tool {
	d := reflectTools[name]
	return agentloop.Tool{Name: name, Description: d.Description, Input: d.InputSchema, Run: run}
}

// tools are the tools for the kinds of sources the options allow.
func (t *toolbox) tools() []agentloop.Tool {
	var out []agentloop.Tool
	if yes(t.r.req.Facts, true) {
		out = append(out, t.reading("search_facts", t.searchFacts), t.tool("count_facts", t.countFacts))
	}
	if yes(t.r.req.Passages, true) {
		out = append(out, t.reading("search_passages", t.searchPassages), t.reading("read_around", t.readAround))
	}
	if yes(t.r.req.Facts, true) || yes(t.r.req.Summaries, true) || yes(t.r.req.Inferred, true) {
		out = append(out, t.reading("read_entity", t.readEntity))
	}
	return out
}

// reading is a tool that finds sources. It shows the new ones in full and the others by number.
func (t *toolbox) reading(name string, find func(asked) ([]int, error)) agentloop.Tool {
	return t.tool(name, func(_ context.Context, raw json.RawMessage) (agentloop.Result, error) {
		var in asked
		if err := json.Unmarshal(raw, &in); err != nil {
			return agentloop.Result{Text: "The arguments do not fit: " + err.Error(), Failed: true}, nil
		}
		before := len(t.r.cites.list)
		t.e.left, t.searched = 0, true
		ns, err := find(in)
		var no sorry
		if errors.As(err, &no) || errors.Is(err, fault.ErrInvalid) {
			return agentloop.Result{Text: err.Error(), Failed: true}, nil
		}
		if err != nil {
			return agentloop.Result{}, err
		}
		ns = unique(ns)
		return agentloop.Result{Text: t.e.found(ns, before), Detail: t.e.shown(ns)}, nil
	})
}

// found words what a tool found: new sources in full, those from before by number.
func (e *evidence) found(ns []int, before int) string {
	var rows, again []string
	for _, n := range ns {
		if n > before {
			rows = append(rows, e.row(e.r.cites.list[n-1]))
		} else {
			again = append(again, fmt.Sprintf("[%d]", n))
		}
	}
	if len(again) > 0 {
		rows = append(rows, "Found again: "+strings.Join(again, " "))
	}
	if e.left > 0 {
		rows = append(rows, fmt.Sprintf("%d more were found, but there is no room left to show them.", e.left))
	}
	if len(rows) == 0 {
		return "Nothing found."
	}
	return strings.Join(rows, "\n")
}

// period reads the days of a call.
func (in asked) period() (string, string, error) {
	from, err := bitemporal.NormTime(in.From)
	if err != nil {
		return "", "", sorry(err.Error())
	}
	to, err := bitemporal.NormTime(in.To)
	if err != nil {
		return "", "", sorry(err.Error())
	}
	return isoDate(from), isoDate(to), nil
}

// entity finds the entity a name stands for.
func (t *toolbox) entity(name string) (knowledge.EntityView, error) {
	u := t.r.lx.understand(name, nil, nil, nil)
	if len(u.Entities) > 0 {
		return u.Entities[0], nil
	}
	if len(u.Ambiguous) > 0 {
		var names []string
		for _, o := range u.Ambiguous[0].Options {
			names = append(names, fmt.Sprintf("%s (%s)", o.Name, o.Class))
		}
		return knowledge.EntityView{}, sorry(fmt.Sprintf("%q could be several things: %s. Give the full name.", name,
			strings.Join(names, ", ")))
	}
	return knowledge.EntityView{},
		sorry(fmt.Sprintf("Nothing on record is called %q. Search without the entity instead.",
			name))
}

// searchFacts finds facts.
func (t *toolbox) searchFacts(in asked) ([]int, error) {
	from, to, err := in.period()
	if err != nil {
		return nil, err
	}
	filters := map[string]any{}
	if in.Entity != "" {
		x, err := t.entity(in.Entity)
		if err != nil {
			return nil, err
		}
		filters["ends"] = x.ID
	}
	most := basic.LimitOr(t.r.req.MaxFacts, reflectFacts)
	limit := most
	if from != "" || to != "" {
		limit *= inPeriod
	}
	fs, err := t.r.foundFacts(in.Query, limit, filters, t.r.within())
	if err != nil {
		return nil, err
	}
	fs = slices.DeleteFunc(fs, func(f Fact) bool { return !overlapsWindow(f, from, to) })
	return t.e.facts(fs[:min(most, len(fs))], "found"), nil
}

// counting are the arguments of count_facts.
type counting struct {
	Count string `json:"count"`
	By    string `json:"by"`
	Order string `json:"order"`
	Limit int    `json:"limit"`
}

// countFacts counts or compares over all facts, so that a model never has to. It reads its arguments the way a question
// is read, and gives the numbers with the sources of the first facts behind each.
func (t *toolbox) countFacts(_ context.Context, raw json.RawMessage) (agentloop.Result, error) {
	var in counting
	if err := json.Unmarshal(raw, &in); err != nil {
		return agentloop.Result{Text: "The arguments do not fit: " + err.Error(), Failed: true}, nil
	}
	if _, ok := rankWords[in.Order]; !ok {
		in.Order = "most"
	}
	q := "which " + in.By + " has the " + in.Order + " " + in.Count
	g := t.r.lx.understand(q, nil, nil, nil).standing
	if g == nil {
		return agentloop.Result{Text: "Name a kind of thing or a property that is on record, for count and for by.",
			Failed: true}, nil
	}
	g.top = min(max(in.Limit, 0), maxListed)
	before := len(t.r.cites.list)
	t.e.left, t.searched = 0, true
	out, err := t.r.order(g)
	if err != nil {
		return agentloop.Result{}, err
	}
	if len(out.rows) == 0 {
		return agentloop.Result{Text: out.nothing(t.r.scope)}, nil
	}
	rows, all := []string{out.headline(t.r.scope)}, []int(nil)
	for i, x := range out.shown().Rows {
		fs := out.rows[i].facts
		ns := t.e.facts(fs[:min(rowFacts, len(fs))], "found")
		all = append(all, ns...)
		rows = append(rows, fmt.Sprintf("%s: %s, sources %v", x.Name, x.Value, ns))
	}
	rows = append(append(rows, out.how()), out.left...)
	rows = append(rows, t.e.found(unique(all), before))
	return agentloop.Result{Text: strings.Join(rows, "\n"), Detail: t.e.shown(unique(all))}, nil
}

// searchPassages finds passages.
func (t *toolbox) searchPassages(in asked) ([]int, error) {
	from, to, err := in.period()
	if err != nil {
		return nil, err
	}
	most := basic.LimitOr(t.r.req.MaxPassages, reflectPassages)
	limit := most
	if from != "" || to != "" {
		limit *= inPeriod
	}
	hits, dates, err := t.r.foundPassages(in.Query, limit, t.r.within())
	if err != nil {
		return nil, err
	}
	if from != "" || to != "" {
		hits = slices.DeleteFunc(hits, func(x map[string]any) bool {
			day := isoDate(dates[basic.String(x["doc_id"])])
			return day == "" || day < from || to != "" && day >= to
		})
	}
	return t.e.hits(hits[:min(most, len(hits))], dates), nil
}

// readEntity reads what is known about one entity: its summary, what follows about it, and its facts by their time.
func (t *toolbox) readEntity(in asked) ([]int, error) {
	x, err := t.entity(in.Entity)
	if err != nil {
		return nil, err
	}
	var out []int
	if yes(t.r.req.Summaries, true) {
		cs, err := t.r.summaries([]string{x.ID})
		if err != nil {
			return nil, err
		}
		out = append(out, t.e.others(cs)...)
	}
	if yes(t.r.req.Inferred, true) {
		cs, err := t.r.inferred([]string{x.ID})
		if err != nil {
			return nil, err
		}
		out = append(out, t.e.others(cs)...)
	}
	if !yes(t.r.req.Facts, true) {
		return out, nil
	}
	state := "all"
	if t.r.wall() != "" {
		state = "live"
	}
	fs, err := t.r.rd.facts(t.r.ctx, t.r.wall(), t.r.tx, state, 0, search.FactQuery{EntityID: x.ID})
	if err != nil {
		return nil, err
	}
	fs = uniq(fs, usable)
	sortFacts(fs, func(a, b Fact) bool { return score(a, t.r.u, t.r.kw) > score(b, t.r.u, t.r.kw) })
	most := basic.LimitOr(t.r.req.MaxFacts, entityFacts)
	t.e.left += max(0, len(fs)-most)
	fs = fs[:min(most, len(fs))]
	sortFacts(fs, func(a, b Fact) bool { return a.ValidFrom < b.ValidFrom })
	if fs, err = t.r.quotedThen(fs); err != nil {
		return nil, err
	}
	return append(out, t.e.facts(fs, "found")...), nil
}

// readAround reads the passages next to a source.
func (t *toolbox) readAround(in asked) ([]int, error) {
	if in.Source < 1 || in.Source > len(t.r.cites.list) {
		return nil, sorry(fmt.Sprintf("There is no source %d.", in.Source))
	}
	c := t.r.cites.list[in.Source-1]
	if len(c.Evidence) == 0 {
		return nil, sorry(fmt.Sprintf("Source %d has no text around it.", in.Source))
	}
	q, x := c.Evidence[0], t.r.rd.x
	ctx := store.WithView(t.r.ctx, bitemporal.Point{TxAt: t.r.tx})
	got, err := x.Docs.Passages(ctx, []string{q.DocID}, false)
	if errors.Is(err, documents.ErrUnsupported) {
		return nil, sorry("The documents of that time cannot be read.")
	}
	if err != nil {
		return nil, err
	}
	dates, err := x.Dates(ctx, []string{q.DocID})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(got, func(a, b documents.Passage) int { return a.Idx - b.Idx })
	at := slices.IndexFunc(got, func(p documents.Passage) bool { return p.Start <= q.Start && q.Start < p.End })
	if at < 0 {
		return nil, sorry(fmt.Sprintf("The text around source %d is not there any more.", in.Source))
	}
	var rows []map[string]any
	for _, p := range got[max(0, at-1):min(len(got), at+2)] {
		rows = append(rows, map[string]any{"id": p.ID, "doc_id": p.DocID, "start": p.Start, "text": p.Text,
			"table_header": p.TableHeader, "label": string(q.DocTitle)})
	}
	return t.e.hits(rows, dates), nil
}

// The answer to a question as the API and the Ask screen read it: the text, how the question was read, the numbered
// citations and what goes with them.

// The statuses of an answer.
const (
	statusAnswered  = "answered"
	statusPartial   = "partial"
	statusNone      = "none"
	statusAmbiguous = "ambiguous"
)

// The writers of an answer.
const (
	writerRules = "rules"
	writerModel = "model"
)

// Answer is the answer to one question. A model rewrites only the text, never the facts it rests on.
type Answer struct {
	Question       string         `json:"question"`
	Answer         string         `json:"answer"`
	Writer         string         `json:"writer"`
	WriterNote     string         `json:"writer_note,omitempty"`
	Model          string         `json:"model,omitempty"`
	Status         string         `json:"status"`
	Interpretation Interpretation `json:"interpretation"`
	Citations      []Citation     `json:"citations"`
	Compare        *Comparison    `json:"compare"`
	Timeline       *Timeline      `json:"timeline"`
	Overview       *Overview      `json:"overview,omitempty"`
	Standing       *Standing      `json:"standing,omitempty"`
	Broad          bool           `json:"broad,omitempty"` // an overview may serve the question better
	Ambiguous      []Choice       `json:"ambiguous"`
	Notes          []string       `json:"notes"`
	More           *More          `json:"more"`
	Followups      []string       `json:"followups"`
	Context        AnswerContext  `json:"context"`
	Stats          Stats          `json:"stats"`
	CostUSD        float64        `json:"cost_usd"`
	Statements     []Statement    `json:"statements,omitempty"`
	Rounds         int            `json:"rounds,omitempty"`
	InputTokens    int            `json:"input_tokens,omitempty"`
	OutputTokens   int            `json:"output_tokens,omitempty"`

	today string // the day the question was asked on, for the model that writes
}

// The kinds of a statement.
const (
	kindStated    = "stated"
	kindConcluded = "concluded"
	kindMissing   = "missing"
)

// Statement is one part of a reflected answer. It is stated in its sources, or concluded from them by the model, or it
// says what is missing on record, and then has no source.
type Statement struct {
	Text    string `json:"text"`
	Kind    string `json:"kind"`
	Sources []int  `json:"sources"` // the numbers of the citations it rests on
}

// Interpretation is how a question was read.
type Interpretation struct {
	Intent     string                 `json:"intent"`
	Entities   []knowledge.EntityView `json:"entities"`
	Properties []PropertyName         `json:"properties"`
	Classes    []Name                 `json:"classes"`
	Filter     *Filter                `json:"filter"`
	Carried    bool                   `json:"carried"`
	Valid      TimeScope              `json:"valid"`
	Known      TimeScope              `json:"known"`
	EntityList []Name                 `json:"entity_list,omitempty"`
}

// Name is the id of a thing and what people call it.
type Name struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Label string `json:"label,omitempty"`
}

// PropertyName names a property. Its kind tells whether its label reads as a verb or as an attribute.
type PropertyName struct {
	ID    string     `json:"id"`
	Label string     `json:"label"`
	Kind  basic.Text `json:"kind"`
}

// Filter is a numeric condition of a question ("more than 500").
type Filter struct {
	Op    string  `json:"op"`
	N     float64 `json:"n"`
	Label string  `json:"label"`
}

// Choice is a name in a question that several things on record have.
type Choice struct {
	Text    string                 `json:"text"`
	Options []knowledge.EntityView `json:"options"`
}

// Citation is one numbered source of an answer: a fact, a passage of a document, the summary of an entity, or something
// that follows from facts by logic.
type Citation struct {
	N    int    `json:"n"`
	Kind string `json:"kind"`
	Role string `json:"role"`
	ID   string `json:"id"`
	Text string `json:"text"`
	*CitedFact
	Reason        string  `json:"reason,omitempty"` // why it follows, for what follows by logic
	Evidence      []Quote `json:"evidence"`
	EvidenceCount int     `json:"evidence_count"`

	from, to, dated string // when a passage held and was written, for the model that writes
}

// CitedFact is what a citation says about its fact.
type CitedFact struct {
	Subject    *EntityName  `json:"subject"`
	Property   PropertyName `json:"property"`
	Object     *EntityName  `json:"object"`
	Value      string       `json:"value"`
	Stance     string       `json:"stance"`
	State      string       `json:"state"`
	Review     string       `json:"review"`
	Confidence float64      `json:"confidence"`
	Locked     bool         `json:"locked"`
	ValidFrom  basic.Text   `json:"valid_from"`
	ValidTo    basic.Text   `json:"valid_to"`
	LearnedAt  basic.Text   `json:"learned_at"`

	sentence  string // the fact as told to a reader without the source, for the model that writes
	unusual   bool   // it waits for review only because its ends are of other kinds than its property was made for
	timeSaid  string // the words of the source that give the start, for the model that writes
	sourceDay bool   // the start is only the day of the source, for the model that writes
}

// EntityName names an end of a cited fact.
type EntityName struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Class basic.Text `json:"class"`
}

// Quote is the words of a source and where they are.
type Quote struct {
	Quote    string     `json:"quote"`
	DocID    string     `json:"doc_id"`
	DocTitle basic.Text `json:"doc_title"`
	Start    int        `json:"start"`
	End      int        `json:"end"`
	Speaker  basic.Text `json:"speaker"`
	Context  basic.Text `json:"context"`
}

// Comparison says how an answer about another time differs from today.
type Comparison struct {
	Same bool   `json:"same"`
	Text string `json:"text"`
}

// Timeline draws the values of the properties an answer is about along the days of the world.
type Timeline struct {
	Lanes   []TimelineLane `json:"lanes"`
	At      basic.Text     `json:"at"`
	Today   string         `json:"today"`
	KnownAt basic.Text     `json:"known_at"`
}

// TimelineLane is one property of the subject.
type TimelineLane struct {
	Subject  basic.Text    `json:"subject"`
	Property string        `json:"property"`
	Bars     []TimelineBar `json:"bars"`
}

// TimelineBar is one value and when it held.
type TimelineBar struct {
	ID        string     `json:"id"`
	Value     string     `json:"value"`
	ValidFrom basic.Text `json:"valid_from"`
	ValidTo   basic.Text `json:"valid_to"`
	Stance    string     `json:"stance"`
	State     string     `json:"state"`
	Cited     bool       `json:"cited"`
}

// More says how many facts match beyond those shown, and where to see them.
type More struct {
	Count      int        `json:"count"`
	EntityID   basic.Text `json:"entity_id"`
	PropertyID basic.Text `json:"property_id"`
}

// AnswerContext is what the next question may refer to.
type AnswerContext struct {
	EntityIDs   []string `json:"entity_ids"`
	PropertyIDs []string `json:"property_ids"`
}

// Stats counts what an answer rests on and the reads that found it.
type Stats struct {
	Facts    int     `json:"facts"`
	Quotes   int     `json:"quotes"`
	Sources  int     `json:"sources"`
	Reviewed int     `json:"reviewed"`
	Engine   string  `json:"engine"`
	Reads    []Read  `json:"reads"`
	TookMS   float64 `json:"took_ms"`
}

// Read is one step of retrieval with its filters and what it found, for a person who wants to see how an answer came
// to be. Each kind of step has its own fields.
type Read = map[string]any

// Suggestions are starter questions, and how far both time axes reach.
type Suggestions struct {
	Questions []Suggestion `json:"questions"`
	Axes      Axes         `json:"axes"`
}

// Suggestion is one starter question under its heading.
type Suggestion struct {
	Group string `json:"group"`
	Q     string `json:"q"`
}

// Axes is the extent of what was believed and of when it held.
type Axes struct {
	Tx    Extent `json:"tx"`
	Valid Extent `json:"valid"`
}

// Extent is the first and the last moment on a time axis, nil when nothing is on it.
type Extent struct {
	Min any `json:"min"`
	Max any `json:"max"`
}

// How a passage is cited in full, and how the numbers of a model's text are checked and put in order. Each passage says
// when it held, so that one that ended or was cancelled is not taken for the present.

// numbersRe finds the source numbers of a text, also several in one pair of brackets.
var numbersRe = regexp.MustCompile(`\[\d+(?:\s*,\s*\d+)*\]`)

// markRe finds the ways models write a source into a text, though it has a field of its own: [2], [2, 5], 【2】 and
// 【2†L1-L3】.
var markRe = regexp.MustCompile(`\s*(?:\[(\d+(?:\s*,\s*\d+)*)\]|【(\d+)[^】]*】)`)

// takeMarks takes the numbers of sources out of a text.
func takeMarks(text string) (string, []int) {
	var nums []int
	for _, m := range markRe.FindAllStringSubmatch(text, -1) {
		for x := range strings.SplitSeq(m[1]+m[2], ",") {
			n, _ := strconv.Atoi(strings.TrimSpace(x))
			nums = append(nums, n)
		}
	}
	return strings.TrimSpace(markRe.ReplaceAllString(text, "")), nums
}

// when is the time the question is about, on both axes. Without one, passages of any time are looked at.
func (r *run) when() search.When {
	return search.When{ValidAt: r.vAt, ValidFrom: r.vFrom, ValidTo: r.vTo, TxAt: r.tx}
}

// passageOf cites a whole passage.
func passageOf(x map[string]any) Citation {
	title, text := basic.String(x["label"]), basic.String(x["text"])
	c := Citation{Kind: kindPassage, Role: "source", ID: basic.String(x["id"]), Text: orStr(title, "source"),
		EvidenceCount: 1,
		Evidence: []Quote{{Quote: strings.TrimSpace(text), DocID: basic.String(x["doc_id"]),
			DocTitle: basic.Text(title),
			Start:    intOf(x["start"]), End: intOf(x["end"]), Context: basic.Text(basic.String(x["table_header"]))}}}
	c.from, c.to = basic.String(x["valid_from"]), basic.String(x["valid_to"])
	return c
}

// passageRow is one numbered passage for the model writer. One that starts in the middle of a table has the header row
// of that table above it.
func passageRow(c Citation) string {
	held := "no date"
	if c.from != "" {
		held = "from " + nice(c.from) + " on"
	}
	if c.to != "" {
		held = fmt.Sprintf("held from %s until %s, not after", orStr(nice(c.from), "an unknown start"), nice(c.to))
	}
	name := c.Text
	if c.dated != "" {
		name += " (dated " + dayOf(c.dated).Format("Monday 2 January 2006") + ")"
	}
	text := c.Evidence[0].Quote
	if head := string(c.Evidence[0].Context); head != "" {
		text = head + "\n…\n" + text
	}
	return fmt.Sprintf("[%d] passage | %s | %s\n<<<\n%s\n>>>%s", c.N, name, held, text, spoken(c))
}

// spoken is a line with the days that words such as "last week" in a passage stand for, empty without any.
func spoken(c Citation) string {
	from := orStr(c.dated, c.from)
	var said []string
	for _, x := range knowledge.SpokenDays(c.Evidence[0].Quote, from) {
		a, b, long := strings.Cut(x.Days, " to ")
		days := niceDays(a)
		if long {
			days += " to " + niceDays(b)
		}
		said = append(said, fmt.Sprintf("“%s” is %s", x.Phrase, days))
	}
	if len(said) == 0 {
		return ""
	}
	return "\n    counted from " + nice(from) + ": " + strings.Join(said, ", ")
}

// niceDays writes a day or a month as people do, and leaves a year as it is.
func niceDays(d string) string {
	if month, err := time.Parse("2006-01", d); err == nil {
		return month.Format("January 2006")
	}
	return nice(d)
}

// quoted is the most characters of a passage that an answer shows as its quote.
const quoted = 600

// cited checks that a text cites sources and only ones that are there. It returns the text and the sources that go
// with it, numbered from 1 without a gap: those that the text cites, and every fact the rules answered from, which are
// the first ruled ones. A text that says what the sources do not speak of may cite none, and then nothing goes with it.
func (e *evidence) cited(text string, ruled int, absent bool) (string, []Citation, bool) {
	from := e.r.cites.list
	used, ok := map[int]bool{}, true
	renumbered(text, func(n int) int {
		used[n], ok = true, ok && n > 0 && n <= len(from)
		return n
	})
	if len(used) == 0 {
		return text, []Citation{}, absent && text != ""
	}
	if !ok {
		return "", nil, false
	}
	var kept []Citation
	now := map[int]int{}
	for _, c := range from {
		if !used[c.N] && (c.N > ruled || e.r.status == statusNone) {
			continue
		}
		now[c.N] = len(kept) + 1
		c.N, c.Evidence = now[c.N], slices.Clone(c.Evidence)
		if c.Kind == kindPassage {
			c.Evidence[0] = shorter(c.Evidence[0])
		}
		kept = append(kept, c)
	}
	return renumbered(text, func(n int) int { return now[n] }), kept, true
}

// shorter cuts a quote to what an answer shows of it.
func shorter(q Quote) Quote {
	if rs := []rune(q.Quote); len(rs) > quoted {
		q.Quote, q.End = string(rs[:quoted])+"…", q.Start+quoted
	}
	return q
}

// Ranges of time in a question ("between March and May", "from 2023 to 2025"): two expressions that are read as one.
// Also the words that look like a time and could not be read, which the answer mentions.

// edgeAlt are the words between a preposition and a time that name one of its ends.
const edgeAlt = `(?:the\s+)?(?:(?:end|start|beginning)\s+of\s+|early\s+|late\s+)?(?:the\s+)?$`

var (
	betweenRe = regexp.MustCompile(`(?i)\bbetween\s+` + edgeAlt)
	linkRe    = regexp.MustCompile(`(?i)^(?:\s*,?\s+(and|to|through|until|till|up to)\s+|\s*[-–]\s*)` + edgeAlt)
	// fromDayRe is the first day of "from 3 to 5 March", which shares the month of the last.
	fromDayRe = regexp.MustCompile(`(?i)\b(?:between|from)\s+(?:the\s+)?(\d{1,2})(?:st|nd|rd|th)?` +
		`(?:\s+(?:and|to|until|till)\s+|\s*[-–]\s*)(?:the\s+)?$`)
	unreadRe = regexp.MustCompile(`(?i)(?:\bon\s+)?\b\d{1,2}(?:/\d{1,2}/(?:\d{4}|\d{2})|\.\d{1,2}\.(?:19|20)\d{2})\b|` +
		`\b(?:on|since|until|before|after|by|last|this|next)\s+(?:mon|tues|wednes|thurs|fri|satur|sun)day\b|` +
		`\b(?:in|during|since|last|this|next)\s+(?:the\s+)?(?:spring|summer|autumn|winter|weekend|decade)\b|` +
		`\b(?:last|past|previous|next)\s+(?:few|couple of|several|` + countAlt + `)\s+` +
		`(?:day|week|month|quarter|year|decade)s?\b|` +
		`\bin\s+(?:` + countAlt + `)\s+(?:day|week|month|quarter|year)s\b|` +
		`\b(?:few|couple of|several)\s+(?:day|week|month|quarter|year)s\s+ago\b|\b(?:last night|tonight)\b`)
)

// links tells whether the words between an expression and a place in the text make a range of both: "March to May",
// and "March and May" behind "between".
func (f *finder) links(a timeRef, at int) bool {
	if at < a.Span[1] || a.First != "" || !slices.Contains([]string{"", "from", "since", "after"}, a.Lead) {
		return false
	}
	m := linkRe.FindStringSubmatch(f.text[a.Span[1]:at])
	return m != nil && (!strings.EqualFold(m[1], "and") || betweenRe.MatchString(f.text[:a.Span[0]]))
}

// closesRange tells whether what stands at a place in the text would be the second end of a range.
func (f *finder) closesRange(at int) bool {
	return slices.ContainsFunc(f.out, func(a timeRef) bool { return f.links(a, at) })
}

// ranges puts the expressions in the order of the text and joins those that are the two ends of one range.
func (f *finder) ranges() []timeRef {
	slices.SortStableFunc(f.out, func(a, b timeRef) int { return cmp.Compare(a.Span[0], b.Span[0]) })
	var out []timeRef
	for _, b := range f.out {
		n := len(out) - 1
		if n >= 0 && f.links(out[n], b.Span[0]) {
			out[n] = join(out[n], b)
		} else if a, ok := f.sameMonth(b); ok {
			out = append(out, join(a, b))
		} else {
			out = append(out, b)
		}
	}
	return out
}

// sameMonth is the first day of a range whose month is only said with the last one.
func (f *finder) sameMonth(b timeRef) (timeRef, bool) {
	m := fromDayRe.FindStringSubmatchIndex(f.text[:b.Span[0]])
	if m == nil || !b.point() || b.Now {
		return timeRef{}, false
	}
	n, _ := strconv.Atoi(group(f.text, m, 1))
	if n < 1 || n >= b.Start.Day() {
		return timeRef{}, false
	}
	d := date(b.Start.Year(), int(b.Start.Month()), n)
	return timeRef{Start: d, End: d.AddDate(0, 0, 1), Label: fmtDay(d), Span: [2]int{m[2], m[3]}}, true
}

// join is the range from the start of one expression to the end of another. One that ends now is open.
func join(a, b timeRef) timeRef {
	span := [2]int{a.Span[0], b.Span[1]}
	if b.Now {
		a.Span, a.Lead = span, cmp.Or(a.Lead, "since")
		return a
	}
	a, b = sameYears(a, b)
	a, b = a.cut(), b.cut()
	if b.Start.Before(a.Start) {
		a, b = b, a
	}
	if a.Lead == "after" && a.End.Before(b.End) {
		a.Start, a.Label = a.End, "after "+a.Label
	}
	return timeRef{Start: a.Start, End: b.End, Label: a.Label + " to " + b.Label, First: a.Label, Last: b.Label,
		Span: span}
}

// sameYears gives an end of a range without a year the year of the other end, so that the range does not run backwards.
func sameYears(a, b timeRef) (timeRef, timeRef) {
	if a.in == nil && b.in != nil {
		if b = b.inYear(a.Start.Year()); b.Start.Before(a.Start) {
			b = b.inYear(a.Start.Year() + 1)
		}
		return a, b
	}
	if a.in == nil {
		return a, b
	}
	if b.in == nil {
		a = a.inYear(b.End.AddDate(0, 0, -1).Year())
	}
	if a.Start.After(b.Start) {
		a = a.inYear(a.Start.Year() - 1)
	}
	return a, b
}

// unreadTimes are the words of a question that look like a time and are none of the expressions read.
func unreadTimes(question string, read []timeRef) []string {
	var out []string
	for _, m := range unreadRe.FindAllStringIndex(question, -1) {
		if !slices.ContainsFunc(read, func(r timeRef) bool { return m[0] < r.Span[1] && r.Span[0] < m[1] }) {
			out = append(out, question[m[0]:m[1]])
		}
	}
	return out
}

// The agent tools outside agents call over MCP: read tools only, each answering at the (valid_at, tx_at) point it is
// called with. The names, descriptions and input schemas are a contract with the agents that call them.

//go:embed tools.json
var toolsJSON []byte

// Tool is one agent tool as agents see it.
type Tool = tool.Tool

// ErrNoTool marks a call to a tool that does not exist.
var ErrNoTool = tool.ErrNoTool

// Tools lists the agent tools, sorted by name.
func Tools() []Tool {
	return tool.Parse(toolsJSON)
}

// args are the arguments of a tool call.
type args map[string]any

// str reads a string argument.
func (a args) str(k string) string {
	v, _ := a[k].(string)
	return v
}

// num reads an integer argument, def when absent.
func (a args) num(k string, def int) int {
	if v, ok := a[k].(float64); ok {
		return int(v)
	}
	return def
}

// flag reads a boolean argument.
func (a args) flag(k string) bool {
	v, _ := a[k].(bool)
	return v
}

// ranking reads how a search is tuned, nil when it is not.
func (a args) ranking() (*settingsv1.Ranking, error) {
	if a["ranking"] == nil {
		return nil, nil
	}
	b, err := json.Marshal(a["ranking"])
	if err != nil {
		return nil, err
	}
	k := &settingsv1.Ranking{}
	return k, fault.As(fault.ErrInvalid, rpc.Read(b, k))
}

// strs reads a list of strings.
func (a args) strs(k string) []string {
	xs, _ := a[k].([]any)
	var out []string
	for _, x := range xs {
		if v, ok := x.(string); ok {
			out = append(out, v)
		}
	}
	return out
}

// clamp keeps n in [lo, hi].
func clamp(n, lo, hi int) int {
	return max(lo, min(n, hi))
}

// Call runs one tool with its JSON arguments. A tool that cannot answer as asked returns {"error": ...}.
func (a *Asker) Call(ctx context.Context, name string, raw []byte, models *commonv1.Models) (any, error) {
	var in args
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return map[string]any{"error": "the arguments are not a JSON object: " + err.Error()}, nil
		}
	}
	fn, ok := a.tools()[name]
	if !ok {
		return nil, tool.Unknown(name)
	}
	limit, err := kset.SearchTimeout(ctx, basic.Int32(in.num("timeout_ms", 0)))
	if name == askTool {
		limit, err = kset.AskTimeout(ctx, basic.Int32(in.num("timeout_ms", 0)))
	}
	if err != nil {
		return tool.Answer(nil, err)
	}
	ctx, stop := fault.Within(ctx, limit, "The tool "+name)
	defer stop()
	out, err := fn(ctx, in, models)
	return tool.Answer(out, fault.InTime(ctx, err))
}

// askTool is the tool that answers a question, which gets the time of one.
const askTool = "ask_graph"

// toolFn runs one tool.
type toolFn func(ctx context.Context, in args, models *commonv1.Models) (any, error)

// tools are the tools by name.
func (a *Asker) tools() map[string]toolFn {
	return map[string]toolFn{askTool: a.askGraph, "search": a.searchTool, "search_facts": a.searchFacts,
		"neighbours": a.neighbours, "facts_as_of": a.factsAsOf, "search_entities": a.searchEntities,
		"count": a.count, "fact_history": a.factHistory, "entity_timeline": a.entityTimeline,
		"what_changed":   a.whatChanged,
		"facts_in_range": a.factsInRange, "diff_points": a.diffPoints}
}

// askGraph answers a question with numbered citations.
func (a *Asker) askGraph(ctx context.Context, in args, models *commonv1.Models) (any, error) {
	q := Request{Question: in.str("question"), ValidAt: in.str("valid_at"), TxAt: in.str("tx_at"), Mode: "rules",
		Models: models, Options: Options{ReviewedOnly: in.flag("reviewed_only")}, Waiting: true}
	if err := cmp.Or(q.Choose(in.strs("include"), true), q.Choose(in.strs("exclude"), false)); err != nil {
		return nil, err
	}
	if in.flag("overview") {
		q.Mode, q.MaxFacts, q.MaxPassages = overviewMode, toolOverview, toolOverview
	}
	if in.flag("themes") {
		q.Mode = themesMode
	}
	var err error
	if q.Ranking, err = in.ranking(); err != nil {
		return nil, err
	}
	r, err := a.Ask(ctx, q)
	if err != nil {
		return nil, err
	}
	out := toolAnswer{Answer: r.Answer, Status: r.Status, Notes: r.Notes, Citations: []toolCitation{},
		Scope: toolScope{World: r.Interpretation.Valid, Knowledge: r.Interpretation.Known}}
	for _, c := range r.Citations {
		x := toolCitation{N: c.N, Fact: c.Text, ID: c.ID, Quotes: []toolQuote{}}
		for _, q := range c.Evidence {
			x.Quotes = append(x.Quotes, toolQuote{Quote: q.Quote, Source: string(q.DocTitle)})
		}
		if c.Kind == kindSummary || c.Kind == kindInferred || c.Kind == kindDocument {
			x.Kind = c.Kind
		}
		if f := c.CitedFact; f != nil {
			x.ValidFrom, x.ValidTo, x.Review, x.Confidence = f.ValidFrom, f.ValidTo, f.Review, f.Confidence
			x.Stance = f.Stance
		}
		out.Citations = append(out.Citations, x)
	}
	if r.Compare != nil {
		out.Today = basic.Text(r.Compare.Text)
	}
	return out, nil
}

// toolOverview is how many facts and how many passages an agent gets in an overview, since it reads all of them. The
// operation ask_question goes further.
const toolOverview = 30

// toolAnswer is an answer as an agent reads it: only what it needs to repeat the answer and its sources.
type toolAnswer struct {
	Answer    string         `json:"answer"`
	Status    string         `json:"status"`
	Scope     toolScope      `json:"scope"`
	Today     basic.Text     `json:"today"`
	Notes     []string       `json:"notes"`
	Citations []toolCitation `json:"citations"`
}

// toolScope is the point an answer was read at.
type toolScope struct {
	World     TimeScope `json:"world"`
	Knowledge TimeScope `json:"knowledge"`
}

// toolCitation is one numbered source for an agent.
type toolCitation struct {
	N          int         `json:"n"`
	Kind       string      `json:"kind,omitempty"` // what it is when it is no fact of a source
	Fact       string      `json:"fact"`
	ID         string      `json:"id"`
	Stance     string      `json:"assertion_status,omitempty"`
	ValidFrom  basic.Text  `json:"valid_from"`
	ValidTo    basic.Text  `json:"valid_to"`
	Review     string      `json:"review,omitempty"`
	Confidence float64     `json:"confidence,omitempty"`
	Quotes     []toolQuote `json:"quotes"`
}

// toolQuote is the words of a source and its title.
type toolQuote struct {
	Quote  string `json:"quote"`
	Source string `json:"source"`
}

// searchTool is hybrid search over every kind.
func (a *Asker) searchTool(ctx context.Context, in args, models *commonv1.Models) (any, error) {
	k, err := in.ranking()
	if err != nil {
		return nil, err
	}
	return a.B.Search(ctx, search.Request{Q: in.str("query"), Ranking: k, Kinds: in.strs("kinds"),
		Mode: orStr(in.str("mode"), "hybrid"), Limit: clamp(in.num("limit", 10), 1, 50),
		BudgetTokens: in.num("budget_tokens", 0),
		When:         search.When{ValidAt: in.str("valid_at"), TxAt: in.str("tx_at")}, Trace: in.flag("trace"),
		Models: models})
}

// searchFacts is hybrid search over facts, narrowed by entity, property, class or review.
func (a *Asker) searchFacts(ctx context.Context, in args, models *commonv1.Models) (any, error) {
	f := map[string]map[string]any{"entities": {}, "facts": {}, "chunks": {}, "schema": {}, "documents": {}}
	if c := in.str("class_id"); c != "" {
		f["entities"]["class_path"], f["facts"]["classes"] = c, c
	}
	if rv := basic.SortedKeys(search.TagSet(in.str("review"))); len(rv) > 0 {
		f["entities"]["review"], f["facts"]["review"], f["schema"]["review"] = rv, rv, rv
	}
	if p := in.str("property_id"); p != "" {
		f["facts"]["property_id"] = p
	}
	if e := in.str("entity_id"); e != "" {
		f["facts"]["ends"] = e
	}
	k, err := in.ranking()
	if err != nil {
		return nil, err
	}
	return a.B.Search(ctx, search.Request{Q: in.str("query"), Ranking: k, Kinds: []string{"facts"}, Mode: "hybrid",
		Limit: clamp(in.num("limit", 15), 1, 50), Filters: f, When: search.When{ValidAt: in.str("valid_at")},
		BudgetTokens: in.num("budget_tokens", 0), Trace: in.flag("trace"), Models: models})
}

// at is the context of a read at the point the call names.
func at(ctx context.Context, in args) (context.Context, error) {
	p, err := bitemporal.PointOf(in.str("valid_at"), in.str("tx_at"))
	if err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	return store.WithView(ctx, p), nil
}

// factsAsOf lists the facts believed at tx_at that held at valid_at.
func (a *Asker) factsAsOf(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	vctx, err := at(ctx, in)
	if err != nil {
		return nil, err
	}
	sid, limit := in.str("subject_id"), clamp(in.num("limit", 30), 1, 200)
	q := search.FactQuery{Q: in.str("query"), PropertyID: in.str("property_id"), EntityID: sid, Limit: limit}
	if sid != "" {
		q.Limit = 0
	}
	items, total, err := a.B.Explorer().Facts(vctx, q)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, f := range items {
		if sid != "" && f.SubjectID() != sid {
			continue
		}
		out = append(out, map[string]any{"id": f.ID, "subject": basic.Text(f.SubjectName()),
			"property": f.Property.Label,
			"object":   f.Says(), "assertion_status": f.AssertionStatus, "confidence": f.Confidence,
			"review": f.Review, "valid_from": f.ValidFrom,
			"valid_to": f.ValidTo})
	}
	if sid != "" {
		total = len(out)
		out = out[:min(limit, len(out))]
	}
	return map[string]any{"total": total, "valid_at": basic.NilIfBlank(in.str("valid_at")),
		"tx_at": basic.NilIfBlank(in.str("tx_at")),
		"items": out}, nil
}

// searchEntities finds active entities by a part of their name.
func (a *Asker) searchEntities(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	vctx, err := at(ctx, in)
	if err != nil {
		return nil, err
	}
	o, err := a.B.Explorer().Registry.Schema(vctx)
	if err != nil {
		return nil, err
	}
	rows, err := a.B.K.Store().Rows(vctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	q, limit := strings.ToLower(in.str("query")), in.num("limit", 20)
	out := []any{}
	for _, e := range rows {
		if !strings.Contains(strings.ToLower(store.Str(e, "name")), q) || len(out) >= limit {
			continue
		}
		var label any
		if c, ok := o.Class(store.Str(e, "class_id")); ok {
			label = c.Label
		}
		out = append(out, map[string]any{"id": e["id"], "name": e["name"], "class": label,
			"aliases": basic.OrEmpty(store.Strings(e, "aliases"))})
	}
	return out, nil
}

// labelsNow are the labels of current belief.
func (a *Asker) labelsNow(ctx context.Context) (context.Context, *labels, error) {
	ctx = store.Live(ctx)
	l, err := newLabels(ctx, a.B.Explorer())
	return ctx, l, err
}

// version is a version for an agent: its intervals, who changed it and why, and a readable label.
func (l *labels) version(v store.Row) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"vid", "kind", "id", "valid_from", "valid_to", "tx_from", "tx_to", "author_kind",
		"author",
		"reason", "prev_vid"} {
		out[k] = v[k]
	}
	d := store.Map(v, "data")
	if store.Str(v, "kind") == "assertions" {
		f := l.fact(d)
		out["label"] = f.String()
		out["fact"] = f
	} else {
		out["label"] = describe(d)
	}
	if ch, ok := v["changed"]; ok {
		out["changed"] = ch
	}
	return out
}

// describe is a short label of a version's data that is not a fact.
func describe(d map[string]any) string {
	for _, k := range []string{"name", "title", "label", "quote", "tag", "text", "id"} {
		if v := docs.Text(d[k]); v != "" && d[k] != nil {
			r := []rune(v)
			return string(r[:min(140, len(r))])
		}
	}
	return ""
}

// versions writes versions for an agent.
func (l *labels) versions(vs []store.Row, limit int) []any {
	out := []any{}
	for _, v := range vs[:min(limit, len(vs))] {
		out = append(out, l.version(v))
	}
	return out
}

// factHistory is every version of one fact, oldest belief first, with the fields that changed.
func (a *Asker) factHistory(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	vs, err := a.B.K.Store().History(ctx, "assertions", in.str("fact_id"))
	if err != nil {
		return nil, err
	}
	if len(vs) == 0 {
		return map[string]any{"error": fmt.Sprintf("No fact has the id %q. ask_graph, search_facts and facts_as_of "+
			"give the ids of facts.", in.str("fact_id"))}, nil
	}
	return map[string]any{"id": in.str("fact_id"), "versions": lab.versions(vs, len(vs))}, nil
}

// entityTimeline is one entity along valid time, as believed at tx_at.
func (a *Asker) entityTimeline(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := bitemporal.NormTime(in.str("tx_at"))
	if err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	id := in.str("entity_id")
	r := &run{a: a, ctx: ctx, tx: tx}
	lanes, err := r.lanes(ctx, lab, id)
	if err != nil {
		return nil, err
	}
	if lanes == nil {
		if vs, err := a.B.K.Store().VersionsOf(ctx, "entities", id); err != nil || len(vs) == 0 {
			return map[string]any{"error": "no such entity"}, err
		}
	}
	out := []any{}
	for _, ln := range lanes {
		bars := []any{}
		for _, b := range ln.bars {
			bars = append(bars, b)
		}
		out = append(out, map[string]any{"property_id": ln.pid, "property": ln.label, "inverse": ln.inverse,
			"bars": bars})
	}
	return map[string]any{"entity": map[string]any{"id": id, "name": basic.NilIfBlank(lab.ent(id))},
		"tx_at": basic.NilIfBlank(tx),
		"lanes": out}, nil
}

// whatChanged lists the versions that began in a window of transaction time.
func (a *Asker) whatChanged(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	from, err1 := bitemporal.NormTime(in.str("tx_from"))
	to, err2 := bitemporal.NormTime(in.str("tx_to"))
	if err := errors.Join(err1, err2); err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	kind := "assertions"
	if v, ok := in["kind"]; ok {
		kind, _ = v.(string)
	}
	vs, err := a.B.K.Store().Learned(ctx, kind, from, to, in.num("limit", 100))
	if err != nil {
		return nil, err
	}
	vs = lab.told(vs)
	return lab.versions(vs, len(vs)), nil
}

// factsInRange lists fact versions whose intervals overlap the windows on both axes.
func (a *Asker) factsInRange(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	w := store.Window{Kind: "assertions", Limit: in.num("limit", 100)}
	var errs []error
	for _, f := range []struct {
		k string
		p *string
	}{{"valid_from", &w.ValidFrom}, {"valid_to", &w.ValidTo}, {"tx_from", &w.TxFrom}, {"tx_to", &w.TxTo}} {
		v, err := bitemporal.NormTime(in.str(f.k))
		*f.p, errs = v, append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	vs, err := a.B.K.Store().Range(ctx, w)
	if err != nil {
		return nil, err
	}
	vs = lab.told(vs)
	return lab.versions(vs, len(vs)), nil
}

// diffPoints is what differs between two points of the plane.
func (a *Asker) diffPoints(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	ctx, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	pa, err1 := bitemporal.PointOf(in.str("from_valid"), in.str("from_tx"))
	pb, err2 := bitemporal.PointOf(in.str("to_valid"), in.str("to_tx"))
	if err := errors.Join(err1, err2); err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	kind := orStr(in.str("kind"), "assertions")
	d, err := a.B.K.Store().DiffPoints(ctx, kind, pa, pb, true)
	if err != nil {
		return nil, err
	}
	d.Added, d.Removed, d.Changed = lab.told(d.Added), lab.told(d.Removed), lab.told(d.Changed)
	changed := []any{}
	for _, c := range d.Changed[:min(200, len(d.Changed))] {
		label := describe(store.Map(c, "data"))
		if kind == "assertions" {
			label = lab.fact(store.Map(c, "data")).String()
		}
		changed = append(changed, map[string]any{"id": c["id"], "label": label, "fields": c["fields"],
			"by":     c["author"],
			"reason": c["reason"]})
	}
	return map[string]any{"added": lab.versions(d.Added, 200), "removed": lab.versions(d.Removed, 200),
		"changed": changed}, nil
}

// spanned is the context and the time of a read over facts: at the day valid_at, at some time from valid_from until
// before valid_to, which takes in what was replaced since, else today.
func spanned(ctx context.Context, in args) (context.Context, knowledge.During, error) {
	none := knowledge.During{}
	from, err1 := bitemporal.NormTime(in.str("valid_from"))
	to, err2 := bitemporal.NormTime(in.str("valid_to"))
	if err := cmp.Or(err1, err2); err != nil {
		return nil, none, fault.Invalid("%s", err.Error())
	}
	period := from != "" || to != ""
	switch {
	case period && in.str("valid_at") != "":
		return nil, none, fault.Invalid("give valid_at for one day, or valid_from and valid_to for a period, not both")
	case from != "" && to != "" && to <= from:
		return nil, none, fault.Invalid("valid_to is the first day after the period, so it comes after valid_from")
	}
	vctx, err := at(ctx, in)
	if !period && in.str("valid_at") == "" {
		from = isoDate(bitemporal.Today())
	}
	return vctx, knowledge.During{ValidFrom: from, ValidTo: to, Past: period}, err
}

// countRows is how many numbers a count gives when the agent does not say.
const countRows = 50

// numbered is one number of a count: of an entity, a value or a class, in a stretch of time when it is by time.
type numbered struct {
	When string `json:"when,omitempty"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	N    int    `json:"n"`
}

// count counts over every fact on record, by a class, a value or time. Without any of these and without properties it
// counts the entities of each class.
func (a *Asker) count(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	_, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	vctx, q, err := lab.tallyOf(ctx, in)
	if err != nil {
		return nil, err
	}
	if q.By == nil && !q.Values && q.Every == "" && len(q.Properties) == 0 {
		return a.countKinds(vctx, lab, q, clamp(in.num("limit", countRows), 1, maxListed))
	}
	got, err := a.B.K.Tally(vctx, q)
	if err != nil {
		return nil, err
	}
	rows := []numbered{}
	for _, g := range got.Groups[:min(len(got.Groups), clamp(in.num("limit", countRows), 1, maxListed))] {
		rows = append(rows, numbered{When: g.When, ID: g.ID, Name: cmp.Or(lab.ent(g.ID), g.Said, g.Value), N: g.N})
	}
	out := map[string]any{"rows": rows, "total_rows": len(got.Groups), "counted": got.Counted}
	if q.By != nil {
		out["with_none"] = got.None
	}
	if got.Undated > 0 {
		out["note"] = fmt.Sprintf("%d facts are left out: nobody knows when they began.", got.Undated)
	}
	return out, nil
}

// byValue counts by the values or the objects of facts instead of by a class.
const byValue = "value"

// tallyOf reads what a call of count asks for, and the context to count in.
func (l *labels) tallyOf(ctx context.Context, in args) (context.Context, knowledge.TallyQuery, error) {
	q := knowledge.TallyQuery{Properties: in.strs("property_ids"), Every: in.str("every"),
		Values: in.str("by") == byValue, Least: in.flag("least")}
	var err error
	if ctx, q.During, err = spanned(ctx, in); err != nil {
		return nil, q, err
	}
	if q.Every != "" && in.str("valid_from")+in.str("valid_to")+in.str("valid_at") == "" {
		q.During = knowledge.During{Past: true}
	}
	if q.Values && len(q.Properties) == 0 {
		return nil, q, fault.Invalid("by value needs property_ids: the properties whose values are counted")
	}
	if q.Of, err = l.familyOf(in.str("of")); err != nil || q.Values {
		return ctx, q, err
	}
	q.By, err = l.familyOf(in.str("by"))
	return ctx, q, err
}

// familyOf are the ids of the class that a text names and those below it, nil when there is no text.
func (l *labels) familyOf(said string) (map[string]bool, error) {
	if said == "" {
		return nil, nil
	}
	id, why := l.meant("class", said)
	if why != "" {
		return nil, fault.Invalid("%s", why)
	}
	return l.o.Family(id), nil
}

// countKinds counts the entities of each class, the largest first.
func (a *Asker) countKinds(ctx context.Context, lab *labels, q knowledge.TallyQuery, limit int) (any, error) {
	kinds, err := a.B.K.CountEntities(ctx, q.Of)
	if err != nil {
		return nil, err
	}
	rows, all := []numbered{}, 0
	for id, n := range kinds {
		rows, all = append(rows, numbered{ID: id, Name: lab.o.Label(id), N: n}), all+n
	}
	slices.SortFunc(rows, func(x, y numbered) int {
		d := y.N - x.N
		if q.Least {
			d = -d
		}
		return cmp.Or(d, cmp.Compare(x.Name, y.Name))
	})
	return map[string]any{"rows": rows[:min(limit, len(rows))], "total_rows": len(rows), "counted": all}, nil
}

// neighbours are the entities linked to one and the facts that link them, folded into one edge per (subject,
// property, object and how the sources put it) with the fact that began last.
func (a *Asker) neighbours(ctx context.Context, in args, _ *commonv1.Models) (any, error) {
	vctx, during, err := spanned(ctx, in)
	if err != nil {
		return nil, err
	}
	_, lab, err := a.labelsNow(ctx)
	if err != nil {
		return nil, err
	}
	nodes, edges, err := a.B.K.Neighbours(vctx, in.str("entity_id"), knowledge.Follow{During: during,
		Properties: in.strs("property_ids"), Direction: in.str("direction")}, in.num("depth", 1),
		clamp(in.num("limit", 40), 2, 200))
	if err != nil {
		return nil, err
	}
	count, last := map[[4]string]int{}, map[[4]string]knowledge.Edge{}
	var keys [][4]string
	for _, e := range edges {
		k := [4]string{e.From, e.PropertyID, e.To, e.Status}
		if count[k] == 0 {
			keys = append(keys, k)
		}
		if count[k]++; count[k] == 1 || e.ValidFrom > last[k].ValidFrom {
			last[k] = e
		}
	}
	sort.Slice(keys, func(i, j int) bool { return strings.Join(keys[i][:], "|") < strings.Join(keys[j][:], "|") })
	outE := []any{}
	for _, k := range keys {
		outE = append(outE, map[string]any{"subject": basic.NilIfBlank(lab.ent(k[0])), "property": lab.prop(k[1]),
			"object": basic.NilIfBlank(lab.ent(k[2])), "assertion_status": k[3], "facts": count[k],
			"fact_id": last[k].FactID, "valid_from": basic.NilIfBlank(last[k].ValidFrom),
			"valid_to": basic.NilIfBlank(last[k].ValidTo)})
	}
	outN := []any{}
	for _, n := range nodes {
		var label any
		if c, ok := lab.o.Class(store.Str(n, "class_id")); ok {
			label = c.Label
		}
		outN = append(outN, map[string]any{"id": n["id"], "name": n["name"], "class": label})
	}
	return map[string]any{"nodes": outN, "edges": outE}, nil
}

// Understanding a question: the entities, properties and classes it names. Names are anchored in Postgres: the lexicon
// is every active entity's name and aliases as currently believed, so a renamed or merged entity is still found. A name
// given in part or misspelt is read by its words, and a follow-up carries the previous answer's entities.

// lexicon is the names of everything in the graph, for finding them in a question.
type lexicon struct {
	O       *search.Schema
	ents    map[string]knowledge.EntityView
	names   map[string][]string
	byToken map[string]map[string]bool
	byAlias map[string]map[string]bool // the words of other names
	tokens  []string
	longest int
	classes []form
	props   []form
	vocab   map[string]bool
}

// form is a class or property and the stemmed word forms of its label and aliases.
type form struct {
	c     knowledge.Class
	p     knowledge.Property
	forms [][]string
}

// propStop are the small words left out of a property's forms.
var propStop = map[string]bool{"to": true, "of": true, "by": true, "in": true, "for": true, "on": true, "at": true,
	"is": true, "has": true}

// newLexicon reads the active entities as currently believed.
func newLexicon(ctx context.Context, x *search.Explorer) (*lexicon, error) {
	g, err := x.Load(store.Live(ctx))
	if err != nil {
		return nil, err
	}
	lx := &lexicon{O: g.Schema, ents: map[string]knowledge.EntityView{}, names: map[string][]string{},
		byToken: map[string]map[string]bool{}, byAlias: map[string]map[string]bool{}, longest: 1,
		vocab: map[string]bool{}}
	for _, e := range g.Active() {
		lx.addEntity(e)
	}
	lx.schemaForms()
	return lx, nil
}

// addEntity indexes one entity by its names and the words of its name.
func (lx *lexicon) addEntity(e store.Row) {
	id, cid := store.Str(e, "id"), store.Str(e, "class_id")
	class, _ := lx.O.Class(cid)
	lx.ents[id] = knowledge.EntityView{ID: id, Name: store.Str(e, "name"), ClassID: cid, Class: basic.Text(class.Label)}
	for _, n := range append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...) {
		k := key(n)
		ks := keyStr(k)
		if len(k) > 0 && !slices.Contains(lx.names[ks], id) {
			lx.names[ks] = append(lx.names[ks], id)
			lx.longest = max(lx.longest, len(k))
		}
	}
	for _, t := range key(store.Str(e, "name")) {
		if utf8.RuneCountInString(t) > 2 && !stopWords[t] {
			if lx.byToken[t] == nil {
				lx.byToken[t] = map[string]bool{}
				lx.tokens = append(lx.tokens, t)
			}
			lx.byToken[t][id] = true
		}
	}
	for _, n := range store.Strings(e, "aliases") {
		for _, t := range key(n) {
			if lx.byAlias[t] == nil {
				lx.byAlias[t] = map[string]bool{}
			}
			lx.byAlias[t][id] = true
		}
	}
}

// schemaForms stems the labels and aliases of the active classes and properties. An alias that is only a class
// word names the class, not the property.
func (lx *lexicon) schemaForms() {
	cwords := map[string]bool{}
	for _, c := range lx.O.ActiveClasses() {
		f := form{c: c}
		for _, n := range append([]string{c.Label}, c.Aliases...) {
			if n == "" {
				continue
			}
			st := stems(n, nil)
			f.forms = append(f.forms, st)
			cwords[keyStr(st)] = true
		}
		lx.classes = append(lx.classes, f)
	}
	for _, p := range lx.O.ActiveProperties("") {
		f := form{p: p}
		for _, n := range append([]string{p.Label}, p.Aliases...) {
			if st := stems(n, propStop); n != "" && !cwords[keyStr(st)] {
				f.forms = append(f.forms, st)
			}
		}
		lx.props = append(lx.props, f)
	}
	for _, fs := range [][]form{lx.classes, lx.props} {
		for _, f := range fs {
			for _, x := range f.forms {
				for _, t := range x {
					lx.vocab[t] = true
				}
			}
		}
	}
}

// stems are the stems of the words of a name, without the words to skip.
func stems(name string, skip map[string]bool) []string {
	var out []string
	for _, t := range key(name) {
		if !skip[t] {
			out = append(out, stem(t))
		}
	}
	return out
}

// word is one word of a question.
type word struct {
	raw, n, s, used string
	i, j            int
	cap             bool
}

// understood is what a question names.
type understood struct {
	Entities   []knowledge.EntityView
	Properties []knowledge.Property
	Classes    []knowledge.Class
	Ambiguous  []Choice
	Notes      []string
	Carried    bool
	Filter     *Filter
	Count      bool
	Listing    bool
	YesNo      bool
	Keywords   []string
	unread     []string
	loose      []*word   // words that are only like one in the name of a property the answer goes by
	standing   *standing // what the question wants put in order, nil when nothing
	strange    []*word   // the words behind unread that are worth telling
	missing    []string  // names that nothing on record goes by, as the question writes them
	// against holds the entities that stand behind "before" or "after", so that something is compared with them.
	against map[string]bool
}

var (
	// backRe finds a word that points at what was said before.
	backRe   = regexp.MustCompile(`(?i)\b(?:it|its|it's|they|their|them|that|those|this one|the same)\b`)
	followRe = regexp.MustCompile(`(?i)^\s*(?:and|what about|how about|then|also|same)\b|` +
		`\b(?:it|its|it's|they|their|them|that|those|this one|the same)\b`)
	countRe   = regexp.MustCompile(`(?i)\bhow many\b|\bnumber of\b|\bcount\b`)
	listingRe = regexp.MustCompile(`(?i)^\s*(?:list|show|name)\b|\b(?:are there|do we have|exist)\b`)
	yesnoRe   = regexp.MustCompile(`(?i)^\s*(?:does|do|did|is|are|was|were|has|have|had)\b`)
)

// understand reads what a question names, spans are the stretches already read as times.
func (lx *lexicon) understand(question string, spans [][2]int, ctxEnts, ctxProps []string) *understood {
	u := &understood{against: map[string]bool{}}
	words := lx.words(question, spans)
	lx.names1(words, u)
	free := make([]*word, 0, len(words))
	for _, w := range words {
		if w.used == "" {
			free = append(free, w)
		}
	}
	lx.classesOf(free, u)
	props := lx.propsOf(question, free)
	sp := lx.spellingOf(question, words)
	if len(u.Entities) == 0 && len(u.Ambiguous) == 0 {
		lx.partial(sp, u)
	}
	u.missing = lx.missing(sp, u)
	if len(u.Entities) == 0 && len(u.Ambiguous) == 0 && followRe.MatchString(question) &&
		(len(u.missing) == 0 || backRe.MatchString(question)) {
		lx.carry(u, ctxEnts)
	}
	u.Entities = dedupe(u.Entities)
	props = lx.impliedProps(props, u, ctxProps)
	u.Properties = topProps(props)
	u.strange = lx.unused(question, free, u)
	u.Filter = filterOf(question)
	u.Count, u.Listing, u.YesNo = countRe.MatchString(question), listingRe.MatchString(question),
		yesnoRe.MatchString(question)
	for _, w := range free {
		if !stopWords[w.n] && utf8.RuneCountInString(w.n) > 2 {
			u.Keywords = append(u.Keywords, w.n)
		}
	}
	lx.unreadIn(question, free, u)
	u.standing = lx.standingOf(question, words, u)
	u.Entities, u.Classes = u.Entities[:min(3, len(u.Entities))], u.Classes[:min(3, len(u.Classes))]
	return u
}

// carry takes over the first two entities of the answer before, for a question that goes on from there.
func (lx *lexicon) carry(u *understood, before []string) {
	for _, id := range before {
		if e, ok := lx.ents[id]; ok && len(u.Entities) < 2 {
			u.Entities = append(u.Entities, e)
		}
	}
	u.Carried = len(u.Entities) > 0
}

// unreadIn notes the stems of the words of a question that name nothing the graph knows and are no small words: not a
// name, a class, a property, a time or a numeric condition. Those that are no fillers or numbers are strange.
func (lx *lexicon) unreadIn(question string, free []*word, u *understood) {
	cond := conditionIn(question)
	for _, w := range free {
		if w.used != "" || stopWords[w.n] || lx.vocab[w.s] || cond(w) {
			continue
		}
		u.unread = append(u.unread, w.s)
		if !fillers[w.n] && !ranks[w.n] && !titles[w.n] {
			u.strange = append(u.strange, w)
		}
	}
}

// conditionIn tells which words of a question belong to a numeric condition.
func conditionIn(question string) func(*word) bool {
	at := cmpRe.FindStringIndex(question)
	return func(w *word) bool { return at != nil && at[0] <= w.i && w.i < at[1] }
}

// unused are the words that rank or compare, and those of properties that the answer does not go by. One that is only
// like the word of a property and stands before a kind of thing says which of them are meant: open tickets are not the
// ones that somebody opened.
func (lx *lexicon) unused(question string, free []*word, u *understood) []*word {
	cond := conditionIn(question)
	used, literal := lx.wordsOf(u.Properties)
	var out []*word
	for i, w := range free {
		if w.used != "" || cond(w) || stopWords[w.n] && !ranks[w.n] {
			continue
		}
		alike := used[w.s] && !literal[w.n] && !lx.isClass(w.s)
		switch {
		case ranks[w.n] || (lx.vocab[w.s] && !used[w.s]) || (alike && lx.isKind(free[i+1:])):
			out = append(out, w)
		case alike:
			u.loose = append(u.loose, w)
		}
	}
	return out
}

// wordsOf are the stems of the names of properties and of all kinds of things, and the words of the properties as they
// are written.
func (lx *lexicon) wordsOf(ps []knowledge.Property) (map[string]bool, map[string]bool) {
	used, literal := map[string]bool{}, map[string]bool{}
	for _, c := range lx.classes {
		for _, f := range c.forms {
			markAll(used, f)
		}
	}
	for _, p := range ps {
		for _, name := range append([]string{p.Label}, p.Aliases...) {
			markAll(literal, key(name))
			markAll(used, stems(name, nil))
		}
	}
	return used, literal
}

// isKind tells whether words begin with the name of a class.
func (lx *lexicon) isKind(words []*word) bool {
	return len(words) > 0 && lx.isClass(words[0].s)
}

// markAll puts words into a set.
func markAll(set map[string]bool, words []string) {
	for _, w := range words {
		set[w] = true
	}
}

// number tells whether a word is a plain number.
func (w *word) number() bool {
	return w.n != "" && numRe.FindString(w.n) == w.n
}

// words splits a question into words, marking those inside a time expression.
func (lx *lexicon) words(question string, spans [][2]int) []*word {
	var out []*word
	for _, ix := range askWordRe.FindAllStringIndex(question, -1) {
		raw := question[ix[0]:ix[1]]
		w := &word{raw: raw, n: norm(raw), i: ix[0], j: ix[1]}
		for _, sp := range spans {
			if sp[0] <= w.i && w.i < sp[1] {
				w.used = "time"
			}
		}
		w.s = stem(w.n)
		w.cap = isUpper(raw) && w.i > 0
		out = append(out, w)
	}
	return out
}

// isUpper tells whether a word starts with a capital letter.
func isUpper(raw string) bool {
	r, _ := utf8.DecodeRuneInString(raw)
	return unicode.IsUpper(r)
}

// names1 finds the longest runs of words that are a name or an alias.
func (lx *lexicon) names1(words []*word, u *understood) {
	for n := min(lx.longest, len(words)); n >= 1; n-- {
		for k := 0; k+n <= len(words); k++ {
			win := words[k : k+n]
			if anyUsed(win) {
				continue
			}
			ks := make([]string, n)
			for i, w := range win {
				ks[i] = w.n
			}
			ids := lx.names[keyStr(ks)]
			if len(ids) == 0 {
				continue
			}
			ids = lx.called(ids, strings.Join(ks, " "))
			if n == 1 && lx.tooPlain(win[0]) {
				continue
			}
			raws := make([]string, n)
			for i, w := range win {
				w.used, raws[i] = "entity", w.raw
			}
			if len(ids) == 1 {
				u.Entities = append(u.Entities, lx.ents[ids[0]])
				u.against[ids[0]] = k > 0 && (words[k-1].n == "before" || words[k-1].n == "after")
				continue
			}
			opts := []knowledge.EntityView{}
			for _, id := range ids[:min(6, len(ids))] {
				opts = append(opts, lx.ents[id])
			}
			u.several(strings.Join(raws, " "), opts)
		}
	}
}

// tooPlain tells whether a word is too common or too short to be read as a name when it stands alone.
func (lx *lexicon) tooPlain(w *word) bool {
	return stopWords[w.n] || utf8.RuneCountInString(w.n) < 3 || (lx.vocab[w.s] && !isUpper(w.raw))
}

// several reads a name that could mean several things. The person asking picks one, unless all have the same name: a
// choice between them would say nothing, so the answer is about all of them.
func (u *understood) several(text string, opts []knowledge.EntityView) {
	name := textutil.NormName(opts[0].Name)
	if slices.ContainsFunc(opts, func(e knowledge.EntityView) bool { return textutil.NormName(e.Name) != name }) {
		u.Ambiguous = append(u.Ambiguous, Choice{Text: text, Options: opts})
		return
	}
	u.Entities = append(u.Entities, opts...)
	u.Notes = append(u.Notes, "Several things on record are called "+opts[0].Name+". This may mix them.")
}

// called picks, of several entities that a name may mean, the ones with exactly this name when there are any, and else
// those whose own name it is: "Ann" is the person called so, not "Ann's", and "Ann's family" is the family, not a trip
// that also goes by that name.
func (lx *lexicon) called(ids []string, name string) []string {
	exact := func(id string) bool {
		return strings.Join(strings.Fields(textutil.Fold(lx.ents[id].Name)), " ") == name
	}
	own := func(id string) bool {
		n := lx.ents[id].Name
		return !strings.HasSuffix(n, "'s") && !strings.HasSuffix(n, "’s") && strings.Join(key(n), " ") == name
	}
	for _, fits := range []func(string) bool{exact, own} {
		if got := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !fits(id) }); len(got) > 0 {
			return got
		}
	}
	return ids
}

// anyUsed tells whether any word of a window is already read.
func anyUsed(ws []*word) bool {
	for _, w := range ws {
		if w.used != "" {
			return true
		}
	}
	return false
}

// classesOf finds the classes the free words name, in the order of the question.
func (lx *lexicon) classesOf(free []*word, u *understood) {
	stems := make([]string, len(free))
	for i, w := range free {
		stems[i] = w.s
	}
	at := map[string]int{}
	for _, c := range lx.classes {
		if k := firstOf(c.forms, stems); k >= 0 {
			at[c.c.ID] = k
			u.Classes = append(u.Classes, c.c)
		}
	}
	slices.SortStableFunc(u.Classes, func(a, b knowledge.Class) int { return at[a.ID] - at[b.ID] })
}

// firstOf is where the first of the forms begins among the words, -1 when none is there.
func firstOf(forms [][]string, stems []string) int {
	for k := range stems {
		for _, f := range forms {
			if len(f) > 0 && k+len(f) <= len(stems) && slices.Equal(stems[k:k+len(f)], f) {
				return k
			}
		}
	}
	return -1
}

// scored is a property and how well the question names it.
type scored struct {
	sc float64
	p  knowledge.Property
}

// countedKind are the stems of the name of a class that stands right behind "how many".
func (lx *lexicon) countedKind(question string, free []*word) map[string]bool {
	at := countRe.FindStringIndex(question)
	if at == nil {
		return nil
	}
	var stems []string
	for _, w := range free {
		if w.i >= at[1] {
			stems = append(stems, w.s)
		}
	}
	out := map[string]bool{}
	for _, c := range lx.classes {
		for _, f := range c.forms {
			if firstOf([][]string{f}, stems) == 0 {
				markAll(out, f)
			}
		}
	}
	return out
}

// propsOf scores the properties by the share of their words in the question. The words of the kind of thing to count do
// not name a part of a property: how many missions there are does not ask for a mission specialist.
func (lx *lexicon) propsOf(question string, free []*word) []scored {
	sset, kinds := map[string]bool{}, lx.countedKind(question, free)
	for _, w := range free {
		if !stopWords[w.n] {
			sset[w.s] = true
		}
	}
	var out []scored
	for _, p := range lx.props {
		best := 0.0
		for _, f := range p.forms {
			got, own := 0, false
			for _, t := range f {
				if sset[t] {
					got++
					own = own || !kinds[t]
				}
			}
			if got > 0 && (got == len(f) || own) {
				best = max(best, float64(got)/float64(len(f))+0.05*float64(got))
			}
		}
		if best >= 0.5 {
			out = append(out, scored{best, p.p})
		}
	}
	return out
}

// partial reads a name given in part ("Juniper") or with a typo ("Junipr Retail") by its words.
func (lx *lexicon) partial(sp *spelling, u *understood) {
	cs := lx.coulds(sp)
	if len(cs) == 0 {
		return
	}
	ids := maps.Clone(cs[0].ids)
	for _, c := range cs[1:] {
		for id := range ids {
			if !c.ids[id] {
				delete(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		ids = cs[0].ids
	}
	var raws []string
	fuzzy := false
	for _, c := range cs {
		if basic.Overlap(c.ids, ids) {
			c.w.used = "entity"
			raws = append(raws, c.w.raw)
			fuzzy = fuzzy || c.fuzzy
		}
	}
	text := strings.Join(raws, " ")
	lx.readPartial(u, ids, text, fuzzy)
}

// could is a word that may be part of a name, the entities it may name and whether it was read through a typo.
type could struct {
	w     *word
	ids   map[string]bool
	fuzzy bool
}

// coulds are the free words that may be part of a name. A word with a digit is never a typo: INC-12197 is another
// incident than INC-12987. Neither is a word of a longer name that is another one: Zebra Logistics is not Juniper
// Logistics.
func (lx *lexicon) coulds(sp *spelling) []could {
	var cs []could
	for at, w := range sp.words {
		if w.used != "" || stopWords[w.n] || utf8.RuneCountInString(w.n) < 4 || lx.vocab[w.s] {
			continue
		}
		ids, fuzzy := maps.Clone(lx.byToken[w.n]), false
		if len(ids) == 0 && (w.cap || utf8.RuneCountInString(w.n) > 5) && !strings.ContainsFunc(w.n, unicode.IsDigit) {
			if c, ok := textutil.Closest(w.n, lx.tokens, 0.82); ok {
				ids, fuzzy = maps.Clone(lx.byToken[c]), true
			}
		}
		if len(ids) == 0 {
			ids = maps.Clone(lx.byAlias[w.n])
		}
		maps.DeleteFunc(ids, func(id string, _ bool) bool { return !lx.fits(sp, at, id) })
		if len(ids) > 0 {
			cs = append(cs, could{w, ids, fuzzy})
		}
	}
	return cs
}

// Names that nothing on record goes by. An answer about something else would look like one to the question, so they are
// told apart from the words of a question by how they are written: with a capital, or as a code such as TCK-9004.

// spelling is the words of a question with those that are written like a name.
type spelling struct {
	text  string
	words []*word
	name  []bool   // written like a name, and no word of the schema
	plain bool     // capitals tell nothing, because all words have one or none has
	other [][2]int // the names that were nearly read as something else
}

var (
	// codeRe finds a word that is a code: letters and then a number.
	codeRe = regexp.MustCompile(`^\p{L}[\p{L}.&-]*\d`)
	// titles are the words that stand beside a name and are not part of it.
	titles = map[string]bool{"mr": true, "mrs": true, "ms": true, "dr": true, "prof": true, "sir": true, "inc": true,
		"corp": true, "corporation": true, "co": true, "company": true, "ltd": true, "limited": true, "llc": true,
		"plc": true, "gmbh": true, "ag": true, "sa": true, "bv": true, "group": true, "holdings": true}
)

// spellingOf finds the words of a question that are written like a name.
func (lx *lexicon) spellingOf(question string, words []*word) *spelling {
	sp := &spelling{text: question, words: words, name: make([]bool, len(words)), plain: allAlike(words)}
	cond := conditionIn(question)
	for i, w := range words {
		if w.used == "time" || stopWords[w.n] || lx.vocab[w.s] || cond(w) {
			continue
		}
		sp.name[i] = codeRe.MatchString(w.n) || lx.numbers(sp, i) || (w.cap && !sp.plain && !sp.opens(i))
	}
	return sp
}

// allAlike tells whether all words but the first have a capital, or none has.
func allAlike(words []*word) bool {
	upper, lower := 0, 0
	for _, w := range words[min(1, len(words)):] {
		if w.cap {
			upper++
		} else if !unicode.IsDigit([]rune(w.raw)[0]) {
			lower++
		}
	}
	return upper == 0 || lower == 0
}

// numbers tells whether a word is the number in a name, as in Apollo 11 or ticket 9004.
func (lx *lexicon) numbers(sp *spelling, i int) bool {
	n := sp.words[i].n
	if numRe.FindString(n) != n || !sp.beside(i) {
		return false
	}
	before := sp.words[i-1]
	return sp.name[i-1] || lx.byToken[before.n] != nil || (len(n) > 2 && lx.isClass(before.s))
}

// isClass tells whether a word is the name of a class.
func (lx *lexicon) isClass(stem string) bool {
	return slices.ContainsFunc(lx.classes, func(f form) bool { return firstOf(f.forms, []string{stem}) == 0 })
}

// beside tells whether only a space is between a word and the one before it.
func (sp *spelling) beside(i int) bool {
	return i > 0 && strings.TrimSpace(sp.text[sp.words[i-1].j:sp.words[i].i]) == ""
}

// opens tells whether a word is the first of its sentence, which has a capital anyway.
func (sp *spelling) opens(i int) bool {
	before := strings.TrimRight(sp.text[:sp.words[i].i], " \t\"“'(")
	return before == "" || strings.ContainsAny(before[len(before)-1:], ".!?:\n")
}

// run is the stretch of words around one that are written as one name, from the first to behind the last.
func (sp *spelling) run(at int) (int, int) {
	lo, hi := at, at+1
	for sp.beside(lo) && sp.name[lo-1] {
		lo--
	}
	for hi < len(sp.words) && sp.beside(hi) && sp.name[hi] {
		hi++
	}
	return lo, hi
}

// fits tells whether an entity may be meant by a word: every word of the name around it is one of the entity's, or the
// name is a longer form of the entity's own.
func (lx *lexicon) fits(sp *spelling, at int, id string) bool {
	own := key(lx.ents[id].Name)
	lo, hi := lx.around(sp, at, own[0])
	var said []string
	for _, w := range sp.words[lo:hi] {
		said = append(said, w.n)
	}
	strange := slices.ContainsFunc(said, func(n string) bool {
		return !titles[n] && !lx.byAlias[n][id] && !lx.like(n, own)
	})
	short := slices.ContainsFunc(own, func(n string) bool { return !titles[n] && !lx.like(n, said) })
	if strange && short {
		sp.other = append(sp.other, [2]int{lo, hi})
		return false
	}
	return true
}

// around is the name around a word that may stand for an entity whose name begins with first. Where capitals tell
// nothing, the word before counts as part of the name when it stands where the entity has another word.
func (lx *lexicon) around(sp *spelling, at int, first string) (int, int) {
	lo, hi := sp.run(at)
	if lo < at || !sp.beside(at) || (!sp.plain && at != 1) || lx.like(sp.words[at].n, []string{first}) {
		return lo, hi
	}
	if w := sp.words[at-1]; w.used == "" && !stopWords[w.n] && !lx.vocab[w.s] {
		lo--
	}
	return lo, hi
}

// roman are the numbers that a name may have in letters: Artemis 2 is Artemis II.
var roman = strings.Fields("0 i ii iii iv v vi vii viii ix x xi xii xiii xiv xv xvi xvii xviii xix xx")

// numeral writes a short number in roman letters, and leaves any other word as it is.
func numeral(n string) string {
	if i, err := strconv.Atoi(n); err == nil && i > 0 && i < len(roman) {
		return roman[i]
	}
	return n
}

// like tells whether a word is one of others, or nearly. Numbers and codes have to be the same.
func (lx *lexicon) like(n string, others []string) bool {
	if slices.ContainsFunc(others, func(o string) bool { return numeral(o) == numeral(n) }) {
		return true
	}
	if strings.ContainsFunc(n, unicode.IsDigit) {
		return false
	}
	_, ok := textutil.Closest(n, others, 0.82)
	return ok
}

// missing are the names of a question that nothing on record goes by. Beside something that was found, a single word
// with a capital says too little, and so does one right next to its name, such as a title.
func (lx *lexicon) missing(sp *spelling, u *understood) []string {
	found := len(u.Entities) > 0 || len(u.Ambiguous) > 0
	var out []string
	add := func(lo, hi int) {
		text := strings.TrimSuffix(sp.text[sp.words[lo].i:sp.words[hi-1].j], "'s")
		if !slices.ContainsFunc(out, func(o string) bool { return strings.Contains(o, text) }) {
			out = append(out, text)
		}
	}
	for _, o := range sp.other {
		if !anyRead(sp.words[o[0]:o[1]]) {
			add(o[0], o[1])
		}
	}
	for i := 0; i < len(sp.words); i++ {
		if !sp.name[i] {
			continue
		}
		lo, hi := sp.run(i)
		i = hi
		words := sp.words[lo:hi]
		code := slices.ContainsFunc(words, func(w *word) bool { return codeRe.MatchString(w.n) })
		named := slices.ContainsFunc(words, func(w *word) bool { return !titles[w.n] })
		if named && !anyRead(words) && (!found || code || hi-lo > 1) {
			add(lo, hi)
		}
	}
	if lo, hi := lx.placed(sp, found); len(out) == 0 && hi > 0 {
		add(lo, hi)
	}
	return out
}

// placed finds the first word in small letters that stands where a name does, up to behind the end of that name.
func (lx *lexicon) placed(sp *spelling, found bool) (int, int) {
	for i := range sp.words {
		if hi := lx.inPlace(sp, i, found); hi > 0 {
			return i, hi
		}
	}
	return 0, 0
}

// inPlace tells whether a word in small letters stands where a name does, and gives the end of that name: before a
// number, as in apollo 11, with an 's, after a word such as does, or behind one such as of when nothing belongs to it.
// Beside a name that was found, only the surest places count.
func (lx *lexicon) inPlace(sp *spelling, i int, found bool) int {
	w, next := sp.words[i], &word{}
	if w.used != "" || stopWords[w.n] || lx.vocab[w.s] || noName(w.n) {
		return 0
	}
	if i+1 < len(sp.words) {
		next = sp.words[i+1]
	}
	switch {
	case !found && next.used == "" && next.number() && sp.beside(i+1):
		return i + 2
	case strings.HasSuffix(w.raw, "'s") || (sp.beside(i) && lx.led(sp.words[i-1].n, w.n, next, found)):
		return i + 1
	}
	return 0
}

// noName tells whether a word is a number or another one that no name begins with.
func noName(n string) bool {
	return fillers[n] || ranks[n] || unicode.IsDigit([]rune(n)[0])
}

// led tells whether the word before one says that it is a name, going by the word after it too. A plural is rather
// another word for a kind of thing.
func (lx *lexicon) led(before, n string, next *word, found bool) bool {
	if strings.HasSuffix(n, "s") && !strings.HasSuffix(n, "ss") {
		return false
	}
	if beforeDoer[before] {
		return next.n != "" && !lx.isClass(next.s)
	}
	return !found && beforeName[before] && (next.n == "" || stopWords[next.n] || next.used == "time")
}

// anyRead tells whether a word of a stretch was read as the name of an entity.
func anyRead(ws []*word) bool {
	return slices.ContainsFunc(ws, func(w *word) bool { return w.used == "entity" })
}

// readPartial records what a partial name was read as.
func (lx *lexicon) readPartial(u *understood, ids map[string]bool, text string, fuzzy bool) {
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	sort.Slice(list, func(i, j int) bool {
		if a, b := lx.ents[list[i]].Name, lx.ents[list[j]].Name; a != b {
			return a < b
		}
		return list[i] < list[j]
	})
	switch {
	case len(list) == 1:
		e := lx.ents[list[0]]
		u.Entities = append(u.Entities, e)
		if fuzzy || keyStr(key(text)) != keyStr(key(e.Name)) {
			u.Notes = append(u.Notes, "Read “"+text+"” as "+e.Name+".")
		}
	case len(list) <= 6:
		opts := []knowledge.EntityView{}
		for _, id := range list {
			opts = append(opts, lx.ents[id])
		}
		u.several(text, opts)
	}
}

// dedupe keeps the first of each entity.
func dedupe(es []knowledge.EntityView) []knowledge.EntityView {
	seen := map[string]bool{}
	return slices.DeleteFunc(es, func(e knowledge.EntityView) bool {
		again := seen[e.ID]
		seen[e.ID] = true
		return again
	})
}

// impliedProps adds the properties a class word implies for a named entity ("which plan is Acme on"), or the
// previous answer's properties for a follow-up.
func (lx *lexicon) impliedProps(props []scored, u *understood, ctxProps []string) []scored {
	o := lx.O
	if len(props) == 0 && len(u.Entities) > 0 && len(u.Classes) > 0 {
		for _, p := range o.ActiveProperties("object") {
			for _, e := range u.Entities {
				for _, c := range u.Classes {
					if links(o, p, e.ClassID, c.ID) {
						props = append(props, scored{0.6, p})
					}
				}
			}
		}
	}
	if len(props) == 0 && u.Carried && len(ctxProps) > 0 && len(u.Classes) == 0 {
		for _, id := range ctxProps {
			if p, ok := o.Property(id); ok {
				props = append(props, scored{0.5, p})
			}
		}
	}
	return props
}

// links tells whether a property links an entity's class to a named class, either way round.
func links(o *search.Schema, p knowledge.Property, ec, cc string) bool {
	return (o.IsA(ec, p.Domain) && (o.IsA(cc, p.Range) || o.IsA(p.Range, cc))) ||
		(o.IsA(ec, p.Range) && (o.IsA(cc, p.Domain) || o.IsA(p.Domain, cc)))
}

// topProps keeps the best-named properties, at most three.
func topProps(props []scored) []knowledge.Property {
	sort.SliceStable(props, func(i, j int) bool { return props[i].sc > props[j].sc })
	var out []knowledge.Property
	if len(props) == 0 {
		return nil
	}
	top, seen := props[0].sc, map[string]bool{}
	for _, x := range props {
		if x.sc >= top-0.26 && !seen[x.p.ID] && len(out) < 3 {
			seen[x.p.ID] = true
			out = append(out, x.p)
		}
	}
	return out
}

// filterOf reads a numeric condition ("more than 500").
func filterOf(question string) *Filter {
	mm := cmpRe.FindStringSubmatch(question)
	if mm == nil {
		return nil
	}
	n, _ := strconv.ParseFloat(strings.ReplaceAll(mm[2], ",", ""), 64)
	switch strings.ToLower(mm[3]) {
	case "k":
		n *= 1e3
	case "m":
		n *= 1e6
	}
	op := map[string]string{"more than": ">", "over": ">", "above": ">", "greater than": ">", "at least": ">=",
		"less than": "<", "under": "<", "below": "<", "fewer than": "<", "at most": "<=",
		"exactly": "=="}[strings.ToLower(mm[1])]
	return &Filter{Op: op, N: n, Label: strings.ToLower(mm[1]) + " " + mm[2] + mm[3]}
}

// Words: stemming and keys for matching names in a question, dates as the answer writes them, and one fact as a
// sentence.

// Fact is a fact with its evidence, as search reads it.
type Fact = knowledge.Cited

var stopWords = wordSet(`a an the of to in on at by for from with about and or is are was were be been
being do does did has have had will would can could should it its this that these those there here what which who
whom whose when where why how many much any all some tell me show give list find us we you i our your their his her
they them as so if than then also please per vs not no yes get got know known knew believe believed think thought say
said did does into over under up down out off again ever still just only kind sort thing things something anything
record recorded graph knowledge base system data fact facts currently now today time during since before after until
between last next past previous ago same day week month quarter year change changed changes history happened happen
look looked like have having am s t`)

var (
	// fillers are words that change nothing about what a question asks. They are no stop words, because a source may
	// be found by them.
	fillers = wordSet(`anyone anybody someone somebody everyone everybody one ones each every both either
late early beginning start end other others another such several various different exactly really actually
already ever always often usually typically roughly around nearly almost about total overall altogether together so
far course default example free present name named call called mention mentioned exist existing available possible
let want need help question answer explain describe summarize summarise summary detail details information info
overview use used using went go goes going made make makes take takes took learn learned learnt new added corrected
might may must shall`)
	// ranks are the words that pick some of what an answer lists, turn a question around or ask for a reason, which
	// rules cannot do.
	ranks = wordSet(`most least fewest fewer more less top first last next previous latest newest oldest earliest
biggest largest highest lowest smallest longest shortest
not no nobody never without except none nor why don't doesn't didn't isn't aren't wasn't weren't hasn't haven't`)
	// beforeName and beforeDoer are words that a name follows.
	beforeName = wordSet("of for by from with in")
	beforeDoer = wordSet("does did will has had can could would should")
)

// wordSet makes a set of the words of a text.
func wordSet(text string) map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(text) {
		m[w] = true
	}
	return m
}

// whoStems are the stems of whoWords.
var whoStems = func() map[string]bool {
	m := map[string]bool{}
	for w := range whoWords {
		m[stem(w)] = true
	}
	return m
}()

var irregular = map[string]string{"used": "use", "using": "use", "uses": "use", "ran": "run", "paid": "pay",
	"pays": "pay", "people": "person", "has": "have", "had": "have", "owned": "own", "costs": "price", "cost": "price",
	"located": "locat", "location": "locat", "based": "locat", "employer": "work", "employed": "work",
	"subscription": "subscrib", "seats": "seat", "users": "seat", "licences": "seat", "licenses": "seat",
	"tier": "plan", "package": "plan"}

var (
	askWordRe = regexp.MustCompile(`[\p{L}\p{Nd}][\p{L}\p{M}\p{Nd}&.\-]*(?:'[a-z]+)?`)
	normRe    = regexp.MustCompile(`'s$|[.\-&]+$`)
	cmpRe     = regexp.MustCompile(`(?i)\b(more than|over|above|greater than|at least|less than|under|below|` +
		`fewer than|at most|exactly)\s+\$?(\d[\d,.]*)\s*(k|m)?\b`)
	numRe = regexp.MustCompile(`-?\d[\d,]*\.?\d*`)
)

// stem reduces a word to the stem names are matched on.
func stem(w string) string {
	w = strings.ToLower(w)
	if s, ok := irregular[w]; ok {
		return s
	}
	w = plural(w)
	if strings.HasSuffix(w, "ing") && len(w) > 5 {
		w = w[:len(w)-3]
	} else if strings.HasSuffix(w, "ed") && len(w) > 4 {
		w = w[:len(w)-2]
	}
	if strings.HasSuffix(w, "e") && len(w) > 4 {
		w = w[:len(w)-1]
	}
	if s, ok := irregular[w]; ok {
		return s
	}
	return w
}

// plural takes the plural ending off a word.
func plural(w string) string {
	switch {
	case strings.HasSuffix(w, "ies") && len(w) > 4:
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "sses"):
		return w[:len(w)-2]
	case strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") &&
		!strings.HasSuffix(w, "is") && len(w) > 3:
		return w[:len(w)-1]
	}
	return w
}

// norm is a folded word without a possessive or trailing punctuation.
func norm(w string) string {
	return normRe.ReplaceAllString(textutil.Fold(w), "")
}

// key is the words of a text as names are matched.
func key(text string) []string {
	ms := askWordRe.FindAllString(text, -1)
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = norm(m)
	}
	return out
}

// keyStr joins a key into one map key.
func keyStr(k []string) string {
	return strings.Join(k, "\x00")
}

// nice writes a date as 1 Mar 2026, what is not a date stays as it is.
func nice(d string) string {
	if d == "" {
		return ""
	}
	if len(d) < 10 {
		return d
	}
	x, err := time.Parse("2006-01-02", d[:10])
	if err != nil {
		return d
	}
	return fmtDay(x)
}

// moment writes an instant as a day when it is the last minute of one, else as 1 Mar 2026 09:00 UTC.
func moment(t string) string {
	if t == "" {
		return ""
	}
	x, err := parseInstant(t)
	if err != nil {
		return nice(t)
	}
	if x.Hour() == 23 && x.Minute() == 59 {
		return nice(t)
	}
	return fmt.Sprintf("%s %02d:%02d UTC", nice(t), x.Hour(), x.Minute())
}

// parseInstant reads an ISO instant or day.
func parseInstant(t string) (time.Time, error) {
	t = strings.Replace(t, "Z", "+00:00", 1)
	for _, l := range []string{"2006-01-02T15:04:05.999999999-07:00", "2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04-07:00", "2006-01-02"} {
		if x, err := time.Parse(l, t); err == nil {
			return x, nil
		}
	}
	return time.Time{}, fmt.Errorf("not a time: %q", t)
}

// periodOf is a valid interval in words.
func periodOf(from, to basic.Text) string {
	switch {
	case from != "" && to != "":
		return "from " + nice(string(from)) + " until " + nice(string(to))
	case from != "":
		return "since " + nice(string(from))
	case to != "":
		return "until " + nice(string(to))
	}
	return ""
}

// tailOf is ", <period>" when there is one.
func tailOf(from, to basic.Text) string {
	if p := periodOf(from, to); p != "" {
		return ", " + p
	}
	return ""
}

// period is a fact's valid interval in words.
func period(f Fact) string {
	return periodOf(f.ValidFrom, f.ValidTo)
}

// periodTail is ", <period>" when a fact has one.
func periodTail(f Fact) string {
	return tailOf(f.ValidFrom, f.ValidTo)
}

// m reads a map.
func m(v any) map[string]any {
	x, _ := v.(map[string]any)
	return x
}

// value is the object's name or the value of a fact, as text.
func value(f Fact) string {
	return docs.Text(f.Says())
}

// num reads the first number in a text.
func num(v string) (float64, bool) {
	x := numRe.FindString(v)
	if x == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(x, ",", ""), 64)
	return f, err == nil
}

// verb splits a property label that reads as a verb in the third person ("subscribes to") into its base and the
// rest ("subscribe", "to").
func verb(label string) (string, string, bool) {
	first, rest, _ := strings.Cut(label, " ")
	if strings.HasSuffix(first, "s") && !strings.HasSuffix(first, "ss") && len(first) > 3 && first != "status" &&
		first != "address" && first != "business" {
		if strings.HasSuffix(first, "ies") {
			return first[:len(first)-3] + "y", rest, true
		}
		return first[:len(first)-1], rest, true
	}
	return "", "", false
}

// stance is a fact's assertion status, asserted when unset.
func stance(f Fact) string {
	return orStr(f.AssertionStatus, "asserted")
}

// sentence is one fact as a sentence, with its subject and value in bold.
func sentence(f Fact, past bool) string {
	sb := orStr(f.SubjectName(), "Something")
	p, v := f.Property.Label, value(f)
	is, does := "is", "does"
	if past {
		is, does = "was", "did"
	}
	var core, neg string
	if f.Property.Kind == "data" {
		core = fmt.Sprintf("**%s**'s %s %s **%s**", sb, p, is, v)
		neg = fmt.Sprintf("**%s**'s %s %s not **%s**", sb, p, is, v)
	} else {
		core = fmt.Sprintf("**%s** %s **%s**", sb, p, v)
		if base, rest, ok := verb(p); ok {
			neg = strings.ReplaceAll(fmt.Sprintf("**%s** %s not %s %s **%s**", sb, does, base, rest, v), "  ", " ")
		} else {
			neg = fmt.Sprintf("It is not the case that **%s** %s **%s**", sb, p, v)
		}
	}
	switch st := stance(f); st {
	case "negated":
		return neg
	case "asserted":
		return core
	default:
		return fmt.Sprintf("%s (%s, not stated as fact)", core, st)
	}
}

// factWords are the stems of a fact's subject, property and value.
func factWords(f Fact) map[string]bool {
	out := map[string]bool{}
	for _, t := range key(f.SubjectName() + " " + f.Property.Label + " " + value(f)) {
		out[stem(t)] = true
	}
	return out
}

// Optional: a model writes the sentences of an answer from the numbered facts only. It is used when the settings
// (ask.writer = model) or the request (mode model) ask for it and the answer step may call a model. An answer
// that cites a number it was not given is thrown away and the rules answer stands.

// longestAnswer is the most tokens the model may use, its thinking included.
const longestAnswer = 6000

// wantsModel tells whether a model should write this answer: asked for by the request or the settings.
func (r *run) wantsModel() bool {
	switch r.req.Mode {
	case "model", "claude":
		return true
	case "rules", overviewMode, themesMode:
		return false
	}
	return kset.Effective(r.ctx).GetAsk().GetWriter() == "model"
}

// writes tells whether a model words this answer in one go: it is asked for, and there is one.
func (r *run) writes() bool {
	return !r.req.Reflect && r.standing == nil && r.wantsModel() && r.a.Gen != nil && kset.LLMOn(r.ctx, "answer")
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
	if r.standing != nil {
		return "The numbers were counted from every fact on record."
	}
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
		d, err := r.a.draft(r.ctx, out, r.req, StepPrompt(r.ctx, "answer").System,
			writerInput(out, e.told()))
		switch {
		case errors.Is(err, errSmallBudget) && i > 1:
			return last, unfit
		case errors.Is(err, errSmallBudget):
			return d, "The token budget is too small for a model, so this answer was written by rules."
		case err != nil:
			slog.WarnContext(r.ctx, "a language model did not answer", "error", err)
			return d, fmt.Sprintf("The model could not be used (%s), so this answer was written by rules.",
				r.whyNot(err))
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

// whyNot says for what reason a model did not answer.
func (r *run) whyNot(err error) string {
	if fault.Late(r.ctx) {
		return "the time for the answer was over"
	}
	return llmgateway.Why(err)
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
	again, err := r.a.draft(r.ctx, out, r.req, StepPrompt(r.ctx, "answer").System, writerInput(out,
		e.told())+"\n\n"+prompts.Fill("ask/cite_again", "answer", d.text))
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
	case weighStep:
		return guidance.Prompt{System: prompts.Text("ask/weigh"), Message: prompts.Form("ask/weigh_message")}
	case joinPrompt:
		return guidance.Prompt{System: guidance.Add(ctx, prompts.Fill("ask/join", "answers",
			guidance.Standard(ctx, guidance.Answers)), guidance.Answers), Message: prompts.Form("ask/join_message")}
	case documentStep:
		return guidance.Prompt{System: documentSystem(ctx), Message: prompts.Form("ask/document_message")}
	}
	return guidance.Prompt{}
}

// prompting is one call of a model: the step it is for, what it is told and given, the fields it answers with, and the
// most tokens it may write.
type prompting struct {
	step, system, input string
	schema              *structpb.Struct
	most                int32
}

// generate calls a model once, within what is left of the token budget after what the answer has used so far.
func (a *Asker) generate(ctx context.Context, out *Answer, q Request, p prompting) (*gatewayv1.GenerateResponse,
	error) {
	sc, _ := scope.From(ctx)
	budget := q.BudgetUSD
	if q.RunID == "" {
		budget = 0
	}
	room, ok := agentloop.Room(q.Tokens, out.InputTokens+out.OutputTokens+agentloop.Tokens(p.system+p.input), p.most)
	if !ok {
		return nil, errSmallBudget
	}
	spec := llmgateway.Resolve(ctx, p.step, q.Models)
	resp, err := a.Gen.Generate(ctx, &gatewayv1.GenerateRequest{Context: &gatewayv1.CallContext{Step: p.step,
		RunId: q.RunID, BudgetUsd: budget,
		Scope: &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}}, Model: spec, System: p.system,
		Messages: []*gatewayv1.Message{{Role: "user", Content: []*gatewayv1.ContentPart{
			{Part: &gatewayv1.ContentPart_Text{Text: p.input}}}}},
		OutputSchema: p.schema, MaxTokens: room})
	if err == nil && resp.GetModel() == "" {
		resp.Model = spec.GetModel()
	}
	return resp, err
}

// spend adds what one call of a model used.
func (out *Answer) spend(u *gatewayv1.Usage) {
	out.CostUSD += u.GetCostUsd()
	out.Rounds++
	out.InputTokens += int(u.GetInputTokens() + u.GetCacheReadTokens() + u.GetCacheWriteTokens())
	out.OutputTokens += int(u.GetOutputTokens())
}

// draft asks the model for an answer once, with what writerInput wrote.
func (a *Asker) draft(ctx context.Context, out *Answer, q Request, system, input string) (draft, error) {
	resp, err := a.generate(ctx, out, q, prompting{step: "answer", system: system, input: input,
		schema: answerSchema(), most: longestAnswer})
	if err != nil {
		return draft{}, err
	}
	out.spend(resp.GetUsage())
	fields := resp.GetStructured().GetFields()
	statements := fields["statements"].GetListValue().GetValues()
	d := draft{enough: true, model: resp.GetModel()}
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
	return prompts.Fill("ask/answer_message", "question", out.Question, "today", nice(out.today), "scope", out.scope(),
		"status", out.Status, "sources", rows)
}

// scope says which day in the world and which moment of knowledge the answer is about.
func (out *Answer) scope() string {
	it := out.Interpretation
	return fmt.Sprintf("world: %s; knowledge: %s", it.Valid.Label, it.Known.Label)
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

// Live documents as a source. A section that argus wrote from facts and passages is good to start from, so Reflect
// reads the ones that fit the question first. It is no source of its own: every statement counts only when the answer
// may use everything the statement rests on, and a section that is out of date is left to its sources.

const (
	mostSections = 3    // how many sections one answer starts from
	sectionChars = 1600 // the most text of one of them
	halfOfWords  = 0.5  // how many words of a question that names nothing have to be in a section
)

// Documents lists the sections of the live documents of the context's scope that are about today and not out of date,
// or those that there were at a moment of knowledge.
type Documents interface {
	Sections(ctx context.Context, knownAt string) ([]WrittenSection, error)
}

// WrittenSection is a section of a live document.
type WrittenSection struct {
	ID    string // of the document and the section, with a slash between
	Name  string // of the document, with the section's title
	Lines []WrittenLine
	Own   bool // a person worded it
}

// WrittenLine is a statement with what it rests on.
type WrittenLine struct {
	Text  string
	Facts []string
	Other bool // it rests on something besides facts too
}

// written finds the sections that fit the question best.
func (r *run) written() ([]Citation, error) {
	if r.a.Docs == nil || r.wall() != "" {
		return nil, nil
	}
	all, err := r.a.Docs.Sections(r.ctx, r.tx)
	if err != nil {
		return nil, err
	}
	fit := map[string]float64{}
	all = slices.DeleteFunc(all, func(x WrittenSection) bool {
		fit[x.ID] = r.fits(x)
		return fit[x.ID] == 0
	})
	slices.SortStableFunc(all, func(a, b WrittenSection) int {
		return cmp.Or(cmp.Compare(fit[b.ID], fit[a.ID]), cmp.Compare(a.ID, b.ID))
	})
	var out []Citation
	for _, x := range all {
		c, err := r.usableLines(x)
		if err != nil {
			return nil, err
		}
		if c.Text != "" {
			out = append(out, c)
		}
		if len(out) == mostSections {
			break
		}
	}
	r.rd.note(Read{"step": "documents", "found": len(out)})
	return out, nil
}

// fits says how well a section fits the question, 0 for not at all. It has to speak of something the question names,
// or hold half of its words when it names nothing.
func (r *run) fits(x WrittenSection) float64 {
	text := x.Name
	for _, l := range x.Lines {
		text += " " + l.Text
	}
	named, folded := 0.0, " "+strings.Join(textutil.Words(text), " ")+" "
	for _, e := range r.u.Entities {
		if strings.Contains(folded, " "+strings.Join(textutil.Words(e.Name), " ")+" ") {
			named++
		}
	}
	have := map[string]bool{}
	for _, t := range key(text) {
		have[stem(t)] = true
	}
	n := 0
	for k := range r.kw {
		if have[k] {
			n++
		}
	}
	share := float64(n) / float64(max(len(r.kw), 1))
	if named == 0 && (len(r.u.Entities) > 0 || share < halfOfWords) {
		return 0
	}
	return named + share
}

// usableLines is a section as a source, with the statements that rest on nothing the options rule out.
func (r *run) usableLines(x WrittenSection) (Citation, error) {
	c := Citation{Kind: kindDocument, Role: "context", ID: x.ID, Reason: x.Name}
	var ids []string
	for _, l := range x.Lines {
		ids = append(ids, l.Facts...)
	}
	facts, may, err := r.allowed(ids)
	if err != nil {
		return c, err
	}
	narrow := !yes(r.req.Passages, true) || r.req.ReviewedOnly || r.req.MinConfidence > 0
	var text []string
	size := 0
	for _, l := range x.Lines {
		if narrow && (l.Other || len(l.Facts) == 0 && !x.Own) ||
			slices.ContainsFunc(l.Facts, func(id string) bool { return !may[id] }) {
			continue
		}
		if size += len(l.Text); size > sectionChars && len(text) > 0 {
			break
		}
		text = append(text, l.Text)
	}
	c.Text = strings.Join(text, " ")
	c.Evidence, c.EvidenceCount = quotesOf(facts)
	return c, nil
}

// Standings: which things have the most, the fewest, the highest or the latest of something, and how many of one thing
// there are for each of another. The database counts the facts and every fact of a property is compared, so nothing is
// left to chance or to a model. An answer shows what was counted and the facts behind each number.

// standing is what a question wants put in order.
type standing struct {
	by     *knowledge.Class // the things that get a number, any when nil
	of     *knowledge.Class // what is counted for them, whatever the facts link when nil
	props  []knowledge.Property
	named  bool // what is counted is the property itself, not only how the two are linked
	values bool // count by the value or the far end of the facts, as for the most common plan
	size   bool // compare the values themselves, as for the highest price
	dates  bool // compare them as dates
	least  bool // the smallest first
	each   bool // all of them, as for incidents per customer
	top    int  // how many are wanted, 0 when the question does not say
}

// rankWords are the words that put things in order, each with the order it asks for.
var rankWords = map[string]standing{"most": {}, "fewest": {least: true}, "least": {least: true}, "top": {},
	"highest": {size: true}, "largest": {size: true}, "biggest": {size: true}, "greatest": {size: true},
	"longest": {size: true}, "lowest": {size: true, least: true}, "smallest": {size: true, least: true},
	"shortest": {size: true, least: true}, "latest": {size: true, dates: true}, "newest": {size: true, dates: true},
	"earliest": {size: true, dates: true, least: true}, "oldest": {size: true, dates: true, least: true}}

var (
	// eachWords stand before the kind of thing that each gets its number.
	eachWords = wordSet("per each every")
	// oftenWords turn "most" into a question about the value itself: the most common plan.
	oftenWords = wordSet("common commonly frequent frequently popular often used")
	// numberWords turn a size into a count: the highest number of incidents.
	numberWords = wordSet("number count amount")
	// notRanked are the words around "most" and "least" that make it mean something else: at least, most recent.
	notRanked = wordSet("at of recent recently likely important")
)

// span is a class or a property named by words next to each other.
type span struct {
	form
	at, n int
}

// standingOf reads what a question wants put in order, nil when it does not ask for that or names one thing.
func (lx *lexicon) standingOf(question string, words []*word, u *understood) *standing {
	if len(u.Entities)+len(u.Ambiguous)+len(u.missing) > 0 {
		return nil
	}
	s := &scan{lx: lx, words: words, used: map[int]bool{}}
	out := s.each()
	if !u.Count || out == nil {
		if out = s.ranked(); out == nil {
			return nil
		}
	}
	if !s.complete(out, question) {
		return nil
	}
	u.strange = slices.DeleteFunc(u.strange, func(w *word) bool { return s.used[slices.Index(words, w)] })
	u.loose = nil
	return out
}

// scan looks for names among the words of a question, and notes which words it used.
type scan struct {
	lx    *lexicon
	words []*word
	used  map[int]bool
}

// next is the first class or property named by the words from one place to another, the longest when several begin
// there.
func (s *scan) next(from, to int) *span {
	for at := max(from, 0); at < min(to, len(s.words)); at++ {
		var best *span
		for _, fs := range [][]form{s.lx.classes, s.lx.props} {
			for _, f := range fs {
				for _, x := range f.forms {
					if s.reads(x, at, to) && (best == nil || len(x) > best.n) {
						best = &span{f, at, len(x)}
					}
				}
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

// reads tells whether the words at a place are these stems, all before an end and none read as a time.
func (s *scan) reads(stems []string, at, to int) bool {
	if len(stems) == 0 || at+len(stems) > min(to, len(s.words)) {
		return false
	}
	for i, x := range stems {
		if w := s.words[at+i]; w.s != x || w.used == "time" || s.used[at+i] {
			return false
		}
	}
	return true
}

// take marks words as used.
func (s *scan) take(at, n int) {
	for i := range n {
		s.used[at+i] = true
	}
}

// kind takes the class of a span, nil when it is a property or nothing.
func (s *scan) kind(x *span) *knowledge.Class {
	if x == nil || x.c.ID == "" {
		return nil
	}
	s.take(x.at, x.n)
	return &x.c
}

// each reads "how many incidents per customer".
func (s *scan) each() *standing {
	for i, w := range s.words {
		if !eachWords[w.n] {
			continue
		}
		if by := s.next(i+1, len(s.words)); by != nil && by.at == i+1 && by.c.ID != "" {
			out := &standing{each: true, by: s.kind(by)}
			s.take(i, 1)
			s.counted(out, s.next(0, i))
			return out
		}
	}
	return nil
}

// counted takes what is counted or compared.
func (s *scan) counted(out *standing, x *span) {
	if x == nil {
		return
	}
	if out.of = s.kind(x); out.of == nil {
		s.take(x.at, x.n)
		out.props, out.named = []knowledge.Property{x.p}, true
	}
}

// ranked reads "which customer has the most incidents" and "the top 5 customers by incidents".
func (s *scan) ranked() *standing {
	for i, w := range s.words {
		rank, ok := rankWords[w.n]
		if !ok || w.used != "" || notRanked[s.word(i-1)] || notRanked[s.word(i+1)] {
			continue
		}
		s.take(i, 1)
		if w.n == "top" {
			return s.topOf(&rank, i+1)
		}
		return s.behindRank(&rank, i)
	}
	return nil
}

// behindRank reads what a word such as most puts in order, nil when that is something nobody knows.
func (s *scan) behindRank(out *standing, i int) *standing {
	at := i + 1
	if numberWords[s.word(at)] && s.word(at+1) == "of" {
		s.take(at, 1)
		out.size, out.dates = false, false
	}
	if oftenWords[s.word(at)] {
		s.take(at, 1)
		out.values = true
	} else {
		out.by = s.kind(s.before(i))
	}
	found := s.next(at, len(s.words))
	if out.by == nil && !out.values && !out.size && found != nil && s.unknown(at, found.at) {
		return nil
	}
	s.counted(out, found)
	if out.by == nil && !out.values {
		s.behind(out, at)
	}
	return out
}

// unknown tells whether a word between two places means something that is not known, as in the most experienced
// astronaut.
func (s *scan) unknown(from, to int) bool {
	return slices.ContainsFunc(s.words[min(from, to):to], func(w *word) bool {
		return !stopWords[w.n] && !s.lx.vocab[w.s]
	})
}

// word is a word of the question, nothing outside of it.
func (s *scan) word(at int) string {
	if at < 0 || at >= len(s.words) {
		return ""
	}
	return s.words[at].n
}

// before is the class named before a place.
func (s *scan) before(to int) *span {
	x := s.next(0, to)
	for x != nil && x.c.ID == "" {
		x = s.next(x.at+x.n, to)
	}
	return x
}

// behind reads the things that get a number behind what is counted: the most incidents by customer.
func (s *scan) behind(out *standing, from int) {
	for i := from; i < len(s.words); i++ {
		if n := s.words[i].n; n == "by" || eachWords[n] || n == "of" || n == "among" {
			if x := s.next(i+1, len(s.words)); x != nil && x.at <= i+2 && x.c.ID != "" {
				out.by = s.kind(x)
				s.take(i, 1)
				return
			}
		}
	}
}

// topOf reads what stands behind "top": a number, the things, and behind "by" what puts them in order.
func (s *scan) topOf(out *standing, at int) *standing {
	if n, err := strconv.Atoi(s.word(at)); err == nil && n > 0 {
		out.top = min(n, maxListed)
		s.take(at, 1)
	}
	out.by = s.kind(s.next(at, len(s.words)))
	for i := at; i < len(s.words); i++ {
		if n := s.words[i].n; n == "by" || n == "with" {
			s.counted(out, s.next(i+1, len(s.words)))
			break
		}
	}
	return out
}

// complete adds the properties that say how the two are linked, and tells whether there is enough to count or compare.
func (s *scan) complete(out *standing, question string) bool {
	if out.values && out.of != nil {
		out.by, out.of, out.values = out.of, nil, false
		return true
	}
	if !out.named {
		var rest []*word
		for i, w := range s.words {
			if !s.used[i] && w.used == "" {
				rest = append(rest, w)
			}
		}
		out.props = topProps(s.lx.propsOf(question, rest))
		for i, w := range s.words {
			if used, _ := s.lx.wordsOf(out.props); len(out.props) > 0 && used[w.s] {
				s.used[i] = true
			}
		}
	}
	if out.size {
		out.props = slices.DeleteFunc(out.props, func(p knowledge.Property) bool { return p.Kind != "data" })
		return len(out.props) > 0
	}
	return out.of != nil || len(out.props) > 0
}

// placed is one thing in an order, with its number and the facts behind it.
type placed struct {
	id, name string
	n        int // how many, when things were counted
	size     float64
	facts    []Fact
}

// standings are things in order, and how they came about.
type standings struct {
	*standing
	rows    []placed
	total   int // the things that have a number
	counted int // different things that were counted, or values compared
	none    int // things of the kind that have nothing
	left    []string
}

// shownRows is how many rows an answer lists when the question does not say, and rowFacts how many facts of each.
const (
	shownRows = 5
	rowFacts  = 3
)

// order puts things in the order a question asks for.
func (r *run) order(g *standing) (*standings, error) {
	if g.size || (g.named && g.props[0].Kind == "data" && !g.values) {
		if out, err := r.compared(g); err != nil || g.size || len(out.rows) > 0 {
			return out, err
		}
	}
	q := knowledge.TallyQuery{By: r.family(g.by), Of: r.family(g.of), Values: g.values, Least: g.least,
		During: knowledge.During{ValidFrom: r.vFrom, ValidTo: r.vTo, Past: r.period}}
	if !r.period && r.vAt == "" {
		q.ValidFrom = r.tday
	}
	for _, p := range g.props {
		q.Properties = append(q.Properties, p.ID)
	}
	got, err := r.tally(q)
	if err != nil {
		return nil, err
	}
	out := &standings{standing: g, total: len(got.Groups), counted: got.Counted, none: got.None}
	for _, t := range got.Groups[:g.rows(len(got.Groups), func(i int) bool {
		return got.Groups[i].N == got.Groups[0].N
	})] {
		p, err := r.behindNumber(g, q, t)
		if err != nil {
			return nil, err
		}
		out.rows = append(out.rows, p)
	}
	slices.SortStableFunc(out.rows, g.before)
	return out, nil
}

// before compares two counted things by their place, equal ones by name.
func (g *standing) before(a, b placed) int {
	d := b.n - a.n
	if g.least {
		d = -d
	}
	return cmp.Or(d, cmp.Compare(a.name, b.name))
}

// tally counts at the point of the question.
func (r *run) tally(q knowledge.TallyQuery) (*knowledge.Tally, error) {
	t0 := time.Now()
	got, err := r.a.B.K.Tally(store.WithView(r.ctx, r.point()), q)
	if err == nil {
		r.rd.note(Read{"step": "count", "valid_at": basic.NilIfBlank(r.vAt), "tx_at": basic.NilIfBlank(r.tx),
			"found": got.Pairs, "ms": float64(time.Since(t0).Microseconds()) / 1000})
	}
	return got, err
}

// family are the ids of a class and those below it, nil for any class.
func (r *run) family(c *knowledge.Class) map[string]bool {
	if c == nil {
		return nil
	}
	return r.o.Family(c.ID)
}

// rows is how many of some things in order to show: as many as asked for, and all that share the first place.
func (g *standing) rows(all int, first func(int) bool) int {
	n := basic.LimitOr(g.top, shownRows)
	if g.each && g.top == 0 {
		n = maxListed
	}
	for n < min(all, maxListed) && first(n) {
		n++
	}
	return min(n, all)
}

// behindNumber reads the facts behind one number.
func (r *run) behindNumber(g *standing, q knowledge.TallyQuery, t knowledge.Tallied) (placed, error) {
	out := placed{id: t.ID, name: t.Value, n: t.N}
	fq := search.FactQuery{EntityID: t.ID}
	if t.ID == "" {
		fq = search.FactQuery{PropertyID: g.props[0].ID}
	}
	fs, err := r.held(fq)
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, f := range fs {
		if len(q.Properties) > 0 && !slices.Contains(q.Properties, f.Property.ID) {
			continue
		}
		name, other, ok := g.side(f, t, q)
		if !ok || seen[other] {
			continue
		}
		seen[other] = true
		out.name = name
		out.facts = append(out.facts, f)
	}
	return out, nil
}

// side tells whether a fact is behind the number of a thing, the name of the thing in it, and what it counted.
func (g *standing) side(f Fact, t knowledge.Tallied, q knowledge.TallyQuery) (string, string, bool) {
	object, far := knowledge.EntityView{}, value(f)
	if f.Object != nil {
		object, far = *f.Object, f.Object.ID
	}
	fits := func(by, of knowledge.EntityView) bool {
		return (q.By == nil || q.By[by.ClassID]) && (q.Of == nil || q.Of[of.ClassID])
	}
	switch {
	case g.values && t.ID == "":
		return value(f), f.Subject.ID, f.Object == nil && string(f.ValueNorm) == t.Value
	case g.values:
		return object.Name, f.Subject.ID, object.ID == t.ID
	case f.Subject.ID == t.ID && fits(*f.Subject, object):
		return f.Subject.Name, far, true
	}
	return object.Name, f.Subject.ID, object.ID == t.ID && !fits(*f.Subject, object) && fits(object, *f.Subject)
}

// held reads all facts of a query that are stated and hold in the scope of the question.
func (r *run) held(q search.FactQuery) ([]Fact, error) {
	at, state := r.vAt, "live"
	if r.vAt == "" {
		at, state = "", "all"
	}
	fs, err := r.rd.facts(r.ctx, at, r.tx, state, 0, q)
	if err != nil {
		return nil, err
	}
	if r.vAt == "" {
		fs = r.inScope(fs)
	}
	return slices.DeleteFunc(fs, func(f Fact) bool { return f.Subject == nil || stance(f) != "asserted" }), nil
}

// compared puts things in the order of the values of a property, each with its best one. Values that are no numbers or
// have another unit than most are left out, and the answer says how many.
func (r *run) compared(g *standing) (*standings, error) {
	units, unread, err := r.sizes(g)
	if err != nil {
		return nil, err
	}
	out := &standings{standing: g}
	all, unit := 0, ""
	for _, u := range basic.SortedKeys(units) {
		all += len(units[u])
		if len(units[u]) > len(units[unit]) {
			unit = u
		}
	}
	if !g.size && unread > all {
		return out, nil
	}
	rows := g.best(units[unit])
	out.total, out.counted = len(rows), len(units[unit])
	out.rows = rows[:g.rows(len(rows), func(i int) bool { return rows[i].size == rows[0].size })]
	if unread > 0 {
		out.left = append(out.left, fmt.Sprintf("Left out, because the value says no %s: %d.",
			map[bool]string{true: "date", false: "number"}[g.dates], unread))
	}
	if other := all - len(units[unit]); other > 0 {
		out.left = append(out.left, fmt.Sprintf("Left out, because the value is in another unit than %s: %d.",
			orStr(unit, "the others"), other))
	}
	return out, nil
}

// sizes reads the values of the properties by their unit, and counts those that are no number or date.
func (r *run) sizes(g *standing) (units map[string][]placed, unread int, err error) {
	units = map[string][]placed{}
	family := r.family(g.by)
	for _, p := range g.props {
		fs, err := r.held(search.FactQuery{PropertyID: p.ID})
		if err != nil {
			return nil, 0, err
		}
		for _, f := range fs {
			if family != nil && !family[f.Subject.ClassID] {
				continue
			}
			size, unit, ok := r.sizeOf(g, value(f))
			if !ok {
				unread++
				continue
			}
			units[unit] = append(units[unit], placed{id: f.Subject.ID, name: f.Subject.Name, size: size,
				facts: []Fact{f}})
		}
	}
	return units, unread, nil
}

// best puts things in the order of their sizes, each with its first one.
func (g *standing) best(all []placed) []placed {
	best := map[string]placed{}
	sign := map[bool]float64{true: -1, false: 1}[g.least]
	for _, x := range all {
		if old, ok := best[x.id]; !ok || sign*x.size > sign*old.size {
			best[x.id] = x
		}
	}
	return slices.SortedFunc(maps.Values(best), func(a, b placed) int {
		return cmp.Or(cmp.Compare(sign*b.size, sign*a.size), cmp.Compare(a.name, b.name), cmp.Compare(a.id, b.id))
	})
}

var (
	// sizeRe finds a number with the word that makes it a thousand or a million times larger, and its unit.
	sizeRe = regexp.MustCompile(`(?i)([$€£])?\s*(-?\d[\d,]*(?:\.\d+)?)` +
		`(?:(k|m|bn|b)\b|\s+(thousand|million|billion|trillion)\b)?` +
		`[\s-]*([\pL%$€£]+)?`)
	// times is how much larger such a word makes a number.
	times = map[string]float64{"": 1, "k": 1e3, "thousand": 1e3, "m": 1e6, "million": 1e6, "b": 1e9, "bn": 1e9,
		"billion": 1e9, "trillion": 1e12}
	// seconds is how long a unit of time lasts.
	seconds = map[string]float64{"second": 1, "minute": 60, "hour": 3600, "day": 86400, "week": 604800,
		"month": 2629746, "year": 31556952}
	// money are other ways to write a currency.
	money = map[string]string{"$": "USD", "€": "EUR", "£": "GBP", "dollar": "USD", "euro": "EUR", "pound": "GBP"}
)

// sizeOf reads how large a value is, and in which unit. Times of several units add up, so 3 days and 4 hours is more
// than 3 days.
func (r *run) sizeOf(g *standing, text string) (float64, string, bool) {
	if g.dates {
		t := dateIn(text, r.today)
		if t == nil || t.Start.Year() <= 1 {
			return 0, "", false
		}
		return float64(t.Start.Unix()), "", true
	}
	sum := 0.0
	for i, x := range sizeRe.FindAllStringSubmatch(text, -1) {
		n, err := strconv.ParseFloat(strings.ReplaceAll(x[2], ",", ""), 64)
		if err != nil {
			return 0, "", false
		}
		n *= times[strings.ToLower(x[3]+x[4])]
		word := strings.ToLower(x[5])
		if per := seconds[strings.TrimSuffix(word, "s")]; per > 0 {
			sum += n * per
			continue
		}
		if i > 0 {
			break
		}
		unit := orStr(x[1], word)
		return n, orStr(money[strings.TrimSuffix(unit, "s")], unit), true
	}
	return sum, "time", sum > 0
}

// stands answers a question for the most, the highest or how many there are for each.
func (r *run) stands() (*Answer, error) {
	g := r.u.standing
	out, err := r.order(g)
	if err != nil {
		return nil, err
	}
	if len(out.rows) == 0 && len(g.props) > 0 && !g.named && g.of != nil && g.by != nil {
		words := r.ptxt()
		g.props = nil
		if out, err = r.order(g); err != nil {
			return nil, err
		}
		r.unsure = append(r.unsure, fmt.Sprintf("No “%s” links the two, so every link between them counts here.",
			words))
	}
	r.standing = out.shown()
	if len(out.rows) == 0 {
		r.status, r.standing = statusNone, nil
		r.lines = append(r.lines, out.nothing(r.scope))
		r.notes = append(r.notes, out.left...)
		return r.finish()
	}
	r.lines = append(r.lines, out.headline(r.scope))
	for i, x := range out.rows {
		var ns []string
		for _, f := range x.facts[:min(rowFacts, len(x.facts))] {
			n := r.cites.n(f, "answer")
			ns = append(ns, fmt.Sprintf("[%d]", n))
			r.standing.Rows[i].Citations = append(r.standing.Rows[i].Citations, n)
		}
		r.lines = append(r.lines, fmt.Sprintf("- **%s**: %s %s.", x.name, r.standing.Rows[i].Value,
			strings.Join(ns, " ")))
	}
	if left := out.total - len(out.rows); left > 0 {
		r.lines = append(r.lines, fmt.Sprintf("And %d more.", left))
	}
	r.notes = append(append(r.notes, out.how()), out.left...)
	return r.finish()
}

// Standing is an answer in order, for a table or a chart.
type Standing struct {
	What  string        `json:"what"`         // what was counted or compared
	By    string        `json:"by,omitempty"` // the kind of thing in the rows
	Least bool          `json:"least"`
	Sizes bool          `json:"sizes"` // the numbers are values, not counts
	Total int           `json:"total"` // how many things have a number
	None  int           `json:"none"`  // how many have nothing
	Rows  []StandingRow `json:"rows"`
}

// StandingRow is one thing with its number. Citations are the sources of the first facts behind it.
type StandingRow struct {
	ID        string  `json:"id,omitempty"`
	Name      string  `json:"name"`
	N         float64 `json:"n"`
	Value     string  `json:"value"`
	Citations []int   `json:"citations"`
}

// shown is the order as an answer carries it.
func (x *standings) shown() *Standing {
	out := &Standing{What: x.what(), Least: x.least, Sizes: x.sized(), Total: x.total, None: x.none}
	if x.by != nil {
		out.By = x.by.Label
	}
	for _, p := range x.rows {
		row := StandingRow{ID: p.id, Name: p.name, N: float64(p.n), Value: strconv.Itoa(p.n)}
		if p.n == 0 {
			row.N, row.Value = p.size, value(p.facts[0])
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

// sized tells whether values were compared instead of things counted.
func (x *standings) sized() bool { return len(x.rows) > 0 && x.rows[0].n == 0 }

// what names what was counted or compared.
func (x *standings) what() string {
	if x.of != nil {
		return x.of.Label
	}
	var names []string
	for _, p := range x.props {
		names = append(names, "“"+p.Label+"”")
	}
	return strings.Join(names, " or ")
}

// nothing says that there is nothing to put in order.
func (x *standings) nothing(scope string) string {
	if x.by != nil && x.what() != "" {
		return fmt.Sprintf("No %s on record has any %s%s.", x.by.Label, x.what(), scope)
	}
	return fmt.Sprintf("There is nothing on record to count or compare here%s.", scope)
}

// headline says what comes first, or how many things have something.
func (x *standings) headline(scope string) string {
	if x.each {
		return fmt.Sprintf("**%d** %s with any %s%s:", x.total, severalOf(x.by.Label, x.total), x.what(), scope)
	}
	first := x.rows[:1]
	for len(first) < len(x.rows) && x.rows[len(first)].n == first[0].n && x.rows[len(first)].size == first[0].size {
		first = x.rows[:len(first)+1]
	}
	names := make([]string, len(first))
	for i, p := range first {
		names[i] = "**" + p.name + "**"
	}
	who, comes := strings.Join(names, ", "), "comes"
	if len(first) > 1 {
		who, comes = strings.Join(names[:len(names)-1], ", ")+" and "+names[len(names)-1], "come"
	}
	place := "first"
	if x.least {
		place = "last"
	}
	if x.none > 0 && x.least && !x.sized() {
		return fmt.Sprintf("**%d** %s without any %s%s. Of the others, %s %s last:", x.none,
			severalOf(x.by.Label, x.none), x.what(), scope, who, comes)
	}
	if x.sized() && x.dates {
		place = map[bool]string{true: "earliest", false: "latest"}[x.least]
	}
	return fmt.Sprintf("%s %s %s by %s%s:", who, comes, place, x.whatOf(), scope)
}

// whatOf is what was counted or compared, as the reason for a place.
func (x *standings) whatOf() string {
	switch {
	case x.sized():
		return x.what()
	case x.of != nil:
		return "number of " + severals(x.of.Label)
	case x.what() == "":
		return "number of links"
	}
	return "number of facts for " + x.what()
}

// severalOf is a label for so many things.
func severalOf(label string, n int) string {
	if n == 1 {
		return label
	}
	return severals(label)
}

// severals is a label in the plural.
func severals(label string) string {
	for _, end := range []string{"s", "x", "ch", "sh"} {
		if strings.HasSuffix(label, end) {
			return label + "es"
		}
	}
	before, ok := strings.CutSuffix(label, "y")
	if ok && before != "" && !strings.Contains("aeiou", before[len(before)-1:]) {
		return before + "ies"
	}
	return label + "s"
}

// how says what was counted or compared.
func (x *standings) how() string {
	if x.sized() {
		return fmt.Sprintf("Every value of %s on record was compared, not only those that a search finds: %d.",
			x.what(), x.counted)
	}
	what := "different things"
	if x.of != nil {
		what = "different " + severals(x.of.Label)
	}
	through := ""
	if len(x.props) > 0 && x.of != nil {
		through = " through " + (&standings{standing: &standing{props: x.props}}).what()
	}
	return fmt.Sprintf("Every fact on record was counted, not only those that a search finds: %d %s%s. What no fact "+
		"says is not counted.", x.counted, what, through)
}
