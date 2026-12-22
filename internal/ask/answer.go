// Package ask answers a question in plain words with an answer made only of facts on record, each with its source
// quotes (the port of Python's ask.py). The steps are rules: understand the question (the entities, properties and
// classes it names, which anchor the read in Postgres, and the time it is about on each axis), read the facts at
// that point through the search domain's read models, select and rank them, number them as citations, and write
// sentences that each carry a citation number. When nothing anchors, the facts come from hybrid search with the
// ask recipe. A model may rewrite the sentences only, and an answer that cites a number it was not given is
// thrown away in favour of the rules answer.
package ask

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/search"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// ErrInvalid marks a question that cannot be asked as given.
var ErrInvalid = errors.New("invalid question")

// invalid wraps ErrInvalid with the message the Python service gives.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Message is the text of an error without the ErrInvalid prefix.
func Message(err error) string {
	return strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
}

// Asker answers questions over the scope of a bound search domain.
type Asker struct {
	B   *search.Bound
	Gen llmgateway.Generator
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
	valid    map[string]any
	known    map[string]any
	tx       string
	vAt      string
	vFrom    string
	vTo      string
	period   bool
	u        *Understood
	o        *search.Schema
	rd       *reader
	cites    *cites
	notes    []string
	lines    []string
	status   string
	compare  any
	timeline any
	more     any
	first    string
	interp   map[string]any
	scope    string
	past     bool
	kw       map[string]bool
	lead     map[string]any
	raw      []Fact
	cand     []Fact
	pids     map[string]bool
	relaxed  bool
}

// Ask answers one question, with its outcome and latency reported to telemetry.
func (a *Asker) Ask(ctx context.Context, req Request) (map[string]any, error) {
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
		outcome = s(out["status"])
	}
	telemetry.Count("argus.ask.questions", 1, map[string]string{"outcome": outcome})
	telemetry.Timed("argus.ask.latency", t0, map[string]string{"outcome": outcome})
	return out, err
}

// ask is Ask without the telemetry.
func (a *Asker) ask(ctx context.Context, req Request) (map[string]any, error) {
	r := &run{a: a, ctx: ctx, req: req, t0: time.Now(), rd: &reader{x: a.B.Explorer()}, cites: &cites{},
		status: "answered"}
	r.q = strings.TrimSpace(req.Question)
	if r.q == "" {
		return nil, invalid("ask a question")
	}
	if utf8.RuneCountInString(r.q) > 600 {
		return nil, invalid("the question is too long (600 characters at most)")
	}
	r.today = req.Today
	if r.today.IsZero() {
		r.today = time.Now().UTC()
	}
	r.today = date(r.today.Year(), int(r.today.Month()), r.today.Day())
	r.tday = isoDay(r.today)
	tm := ReadTime(r.q, r.today)
	if err := r.scopeOf(tm); err != nil {
		return nil, err
	}
	if err := r.understand(tm); err != nil {
		return nil, err
	}
	return r.answer()
}

// scopeOf settles the point to read from the person's choice, the question and the time bar, strongest first.
func (r *run) scopeOf(tm map[string]any) error {
	r.valid, _ = tm["valid"].(map[string]any)
	r.known, _ = tm["known"].(map[string]any)
	r.intent = s(tm["intent"])
	if err := r.worldOf(); err != nil {
		return err
	}
	if err := r.knownOf(); err != nil {
		return err
	}
	if at := s(r.known["at"]); at != "" && head(at, 10) >= isoDay(r.today.AddDate(0, 0, 1)) {
		k := map[string]any{}
		for key, v := range r.known {
			k[key] = v
		}
		k["at"] = nil
		r.known = k
	}
	if at := s(r.known["at"]); at != "" && r.valid == nil && r.intent != "changes" {
		r.valid = map[string]any{"at": head(at, 10), "label": nice(at), "source": "same day as the knowledge"}
	}
	r.tx = s(r.known["at"])
	r.vAt, r.vFrom, r.vTo = s(r.valid["at"]), s(r.valid["from"]), s(r.valid["to"])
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
			w = head(n, 10)
		}
		label := "now"
		if w != "" {
			label = nice(w)
		}
		r.valid = map[string]any{"at": nullable(w), "label": label, "source": "you", "now": w == ""}
	case r.valid == nil && r.req.ValidAt != "":
		n, err := bitemporal.NormTime(r.req.ValidAt)
		if err != nil {
			return invalid("%s", err.Error())
		}
		r.valid = map[string]any{"at": head(n, 10), "label": nice(n), "source": "time bar"}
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
		r.known = map[string]any{"at": nullable(k), "label": label, "source": "you", "now": k == ""}
		if r.intent == "changes" {
			r.intent = "lookup"
		}
	case r.known == nil && r.req.TxAt != "":
		n, err := bitemporal.NormTime(r.req.TxAt)
		if err != nil {
			return invalid("%s", err.Error())
		}
		r.known = map[string]any{"at": n, "label": "on " + moment(n), "source": "time bar"}
	}
	return nil
}

// understand reads the question against the names in the graph and lays out the interpretation.
func (r *run) understand(tm map[string]any) error {
	ctx := store.WithView(r.ctx, bitemporal.Point{})
	o, err := r.a.B.Explorer().Registry.Schema(ctx)
	if err != nil {
		return err
	}
	r.o = o
	lx, err := NewLexicon(ctx, r.a.B.K.Store(), o)
	if err != nil {
		return err
	}
	var spans [][2]int
	for _, sp := range tm["spans"].([]any) {
		x := sp.([]int)
		spans = append(spans, [2]int{x[0], x[1]})
	}
	r.u = lx.understand(r.q, spans, r.req.CtxEntities, r.req.CtxProperties)
	if r.first, err = firstTx(ctx, r.a.B.K.Store()); err != nil {
		return err
	}
	r.notes = append([]string{}, r.u.Notes...)
	props := make([]map[string]any, 0, len(r.u.Properties))
	r.pids = map[string]bool{}
	for _, p := range r.u.Properties {
		props = append(props, map[string]any{"id": p["id"], "label": p["label"], "kind": p["kind"]})
		r.pids[s(p["id"])] = true
	}
	r.interp = map[string]any{"intent": r.intent, "entities": list(r.u.Entities), "properties": props,
		"classes": list(r.u.Classes), "filter": mapOrNil(r.u.Filter), "carried": r.u.Carried,
		"valid": map[string]any{"at": nullable(r.vAt), "from": nullable(r.vFrom), "to": nullable(r.vTo),
			"label": orStr(s(r.valid["label"]), "now"), "source": orStr(s(r.valid["source"]), "default")},
		"known": map[string]any{"at": nullable(r.tx), "from": r.known["from"],
			"label": orStr(s(r.known["label"]), "now"), "source": orStr(s(r.known["source"]), "default")}}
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

// mapOrNil is nil for an empty map, so it is written as null.
func mapOrNil(v map[string]any) any {
	if len(v) == 0 {
		return nil
	}
	return v
}

// orStr is v, or def when v is empty.
func orStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// answer writes the answer for the intent.
func (r *run) answer() (map[string]any, error) {
	if out, done, err := r.special(); done {
		return out, err
	}
	if err := r.candidates(); err != nil {
		return nil, err
	}
	r.narrow()
	u := r.u
	if len(r.cand) == 0 || (r.relaxed && r.intent != "history") {
		return r.nothing()
	}
	oneData := len(u.Properties) == 1 && u.Properties[0]["kind"] == "data"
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
func (r *run) special() (map[string]any, bool, error) {
	u := r.u
	switch {
	case r.tx != "" && r.first != "" && r.tx < r.first:
		r.status = "none"
		r.lines = append(r.lines, fmt.Sprintf("Nothing was on record yet on %s. The first thing this knowledge base "+
			"learned dates from **%s**.", moment(r.tx), moment(r.first)))
	case len(u.Ambiguous) > 0 && len(u.Entities) == 0:
		r.status = "ambiguous"
		a := u.Ambiguous[0]
		r.lines = append(r.lines, fmt.Sprintf("“%s” could be %d things on record. Which one do you mean?", s(a["text"]),
			lenOf(a["options"])))
	case r.intent == "changes":
		out, err := r.changes()
		return out, true, err
	case len(u.Entities) == 0 && len(u.Classes) > 0 && len(u.Filter) == 0 &&
		(len(u.Properties) == 0 || u.Listing) && !u.Count:
		out, err := r.entityList()
		return out, true, err
	default:
		return nil, false, nil
	}
	out, err := r.finish()
	return out, true, err
}

// lenOf is the length of a list value.
func lenOf(v any) int {
	switch x := v.(type) {
	case []any:
		return len(x)
	case []map[string]any:
		return len(x)
	}
	return 0
}

// entityList answers with the entities of a class when nothing else is asked.
func (r *run) entityList() (map[string]any, error) {
	c := r.u.Classes[0]
	items, total, err := r.rd.x.Entities(store.WithView(r.ctx, bitemporal.Point{ValidAt: r.vAt, TxAt: r.tx}),
		s(c["id"]), 40)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range items {
		if st := s(e["status"]); st == "" || st == "active" {
			names = append(names, s(e["name"]))
		}
	}
	label := s(c["label"])
	if len(names) == 0 {
		r.status = "none"
		r.lines = append(r.lines, fmt.Sprintf("There is no %s on record%s.", label, r.scope))
		return r.finish()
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
		strings.Join(names[:min(40, len(names))], ", "), more))
	r.notes = append(r.notes, "A list of entities is read straight from the graph; open one to see its facts and "+
		"their sources.")
	el := []any{}
	for _, e := range items[:min(40, len(items))] {
		el = append(el, map[string]any{"id": e["id"], "name": e["name"]})
	}
	r.interp["entity_list"] = el
	return r.finish()
}

// finish dates each cited fact from its first version and lays out the result.
func (r *run) finish() (map[string]any, error) {
	if r.lead == nil && len(r.cites.list) > 0 && r.cites.list[0]["kind"] == "fact" {
		r.lead = r.cites.list[0]
	}
	stats, err := r.stats()
	if err != nil {
		return nil, err
	}
	eids := []any{}
	for _, e := range r.u.Entities {
		eids = append(eids, e["id"])
	}
	pids := []any{}
	for _, p := range r.u.Properties {
		pids = append(pids, p["id"])
	}
	out := map[string]any{"question": r.q, "answer": strings.TrimSpace(strings.Join(r.lines, "\n")), "writer": "rules",
		"status": r.status, "interpretation": r.interp, "citations": list(r.cites.list), "compare": r.compare,
		"timeline": r.timeline, "ambiguous": list(r.u.Ambiguous), "notes": list(r.notes), "more": r.more,
		"followups": list(followups(r.u, r.interp, r.status, r.first, r.tday, r.lead)),
		"context":   map[string]any{"entity_ids": eids, "property_ids": pids}, "stats": stats, "cost_usd": 0.0}
	if r.wantsModel() && len(r.cites.list) > 0 && (r.status == "answered" || r.status == "partial") {
		r.a.rewrite(r.ctx, out, r.req)
		stats["took_ms"] = float64(time.Since(r.t0).Microseconds()) / 1000
	}
	return out, nil
}

// stats counts the cited facts, quotes, sources and reviewed facts, dating each fact from its first version.
func (r *run) stats() (map[string]any, error) {
	quotes, reviewed, facts := 0, 0, 0
	docs := map[string]bool{}
	for _, c := range r.cites.list {
		if c["kind"] == "fact" {
			facts++
			if err := r.learnedAt(c); err != nil {
				return nil, err
			}
		}
		ev, _ := c["evidence"].([]any)
		quotes += len(ev)
		for _, e := range ev {
			if d := s(m(e)["doc_id"]); d != "" {
				docs[d] = true
			}
		}
		if rv := s(c["review"]); rv == "ACCEPTED" || rv == "REVIEWED" {
			reviewed++
		}
	}
	return map[string]any{"facts": facts, "quotes": quotes, "sources": len(docs), "reviewed": reviewed,
		"engine": "postgres", "reads": list(r.rd.reads),
		"took_ms": float64(time.Since(r.t0).Microseconds()) / 1000}, nil
}

// learnedAt dates a cited fact from the start of its first version, not the row's timestamp.
func (r *run) learnedAt(c map[string]any) error {
	vs, err := r.a.B.K.Store().VersionsOf(store.WithView(r.ctx, bitemporal.Point{}), "assertions", s(c["id"]))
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
		c["learned_at"] = least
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
	if e := subj(f); e != nil {
		out[s(e["id"])] = true
	}
	if e := obj(f); e != nil {
		out[s(e["id"])] = true
	}
	return out
}
