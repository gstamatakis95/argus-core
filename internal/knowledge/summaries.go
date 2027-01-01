// Entity summaries backed by quotes. A summary is a short list of sentences about one entity. Every sentence cites the
// facts it was built from and, through them, the exact quotes, with a proof count. A sentence that cites no existing
// fact is dropped, so a summary cannot say more than the knowledge base. Summaries are regenerated when the facts
// behind them change (a hash over the facts, their state, review tag and evidence), and every version is kept. A
// person's own wording is locked and marked stale, never overwritten.

package knowledge

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	maxSentences      = 12
	quotesPerSentence = 2
)

// SumFact is one fact as the summariser sees it: rows that say the same thing are one fact with pooled evidence.
type SumFact struct {
	ID              string
	IDs             []string
	Property        string
	Direction       string
	Other           string
	IsAttribute     bool
	AssertionStatus string
	Ended           bool
	ValidFrom       string
	ValidTo         string
	Review          string
	Evidence        []store.Row
}

type sumContext struct {
	at     string
	o      Ontology
	tags   map[string]string
	byEnt  map[string][]store.Row
	ev     map[string][]store.Row
	ents   map[string]store.Row
	order  []string
	titles map[string]string
}

// Summaries writes and reads entity summaries.
type Summaries struct {
	k      *Knowledge
	mode   string
	fixed  bool
	models *commonv1.Models
	stats  map[string]int
	titles map[string]string
}

// NewSummaries makes the summariser in the configured mode, models choose the model in model mode.
func (k *Knowledge) NewSummaries(ctx context.Context, models *commonv1.Models) *Summaries {
	return &Summaries{k: k, mode: k.modesFor(ctx).Summaries, models: models, stats: map[string]int{}}
}

// WithMode returns the summariser in another mode. The mode then wins over the algorithm the settings choose.
func (s *Summaries) WithMode(mode string) *Summaries {
	out := *s
	out.mode, out.fixed = mode, true
	return &out
}

// writer is the chosen algorithm.
func (s *Summaries) writer(ctx context.Context) (Writer, error) {
	in := modelInput{Judge: s.k.judge, Models: s.models}
	if s.fixed {
		return writers.Build(in, algo.Spec{Name: s.mode}, nil)
	}
	return writers.Build(in, s.k.choice(ctx, writers.Name(), s.mode, "summarize", "template"), nil)
}

// empty is a context without facts: the ontology, the review tags and the day it is seen from.
func (s *Summaries) empty(ctx context.Context) (*sumContext, error) {
	o, err := s.k.onto(ctx)
	if err != nil {
		return nil, err
	}
	tags, err := s.k.review.Tags(ctx)
	if err != nil {
		return nil, err
	}
	at := bitemporal.Today()
	if v := store.ViewOf(ctx); v != nil && v.ValidAt != "" {
		at = v.ValidAt
	}
	return &sumContext{at: at, o: o, tags: tags, byEnt: map[string][]store.Row{}, ev: map[string][]store.Row{},
		ents: map[string]store.Row{}, titles: map[string]string{}}, nil
}

// context reads every live fact that is not rejected, with evidence, entities and document titles.
func (s *Summaries) context(ctx context.Context) (*sumContext, error) {
	c, err := s.empty(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.k.rows(ctx, Assertions, expr.In("status", "committed", "superseded"))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, a := range rows {
		if _, ok := c.o.Property(store.Str(a, "property_id")); !ok || ReviewTag(a, c.tags) == "REJECTED" {
			continue
		}
		ids = append(ids, store.Str(a, "id"))
		c.byEnt[store.Str(a, "subject_id")] = append(c.byEnt[store.Str(a, "subject_id")], a)
		if ob := store.Str(a, "object_id"); ob != "" {
			c.byEnt[ob] = append(c.byEnt[ob], a)
		}
	}
	if err := s.loadEvidence(ctx, c, ids); err != nil {
		return nil, err
	}
	ents, err := s.k.rows(ctx, Entities, nil)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		c.ents[store.Str(e, "id")] = e
		c.order = append(c.order, store.Str(e, "id"))
	}
	return c, nil
}

// loadEvidence reads the evidence of the facts and the titles of their documents.
func (s *Summaries) loadEvidence(ctx context.Context, c *sumContext, ids []string) error {
	docs := map[string]bool{}
	for start := 0; start < len(ids); start += 500 {
		evs, err := s.k.st.Rows(ctx, Evidence, store.Query{Where: expr.In("target_id", ids[start:min(len(ids),
			start+500)]...), Order: []expr.Order{expr.Asc("doc_id"), expr.Asc("start"), expr.Asc("id")}})
		if err != nil {
			return err
		}
		for _, e := range evs {
			c.ev[store.Str(e, "target_id")] = append(c.ev[store.Str(e, "target_id")], e)
			docs[store.Str(e, "doc_id")] = true
		}
	}
	if len(docs) == 0 {
		return nil
	}
	got, err := s.k.docs.Documents(ctx, basic.SortedKeys(docs))
	if err != nil {
		return err
	}
	for id, d := range got {
		c.titles[id] = d.Title
	}
	return nil
}

// facts are the facts of one entity, rows that say the same thing pooled.
func (s *Summaries) facts(eid string, c *sumContext) []*SumFact {
	merged := map[string]*SumFact{}
	var out []*SumFact
	for _, a := range c.byEnt[eid] {
		p, _ := c.o.Property(store.Str(a, "property_id"))
		isOut := store.Str(a, "subject_id") == eid
		otherID := store.Str(a, "subject_id")
		if isOut {
			otherID = store.Str(a, "object_id")
		}
		if IsAside(c.ents[otherID]) {
			continue
		}
		other := ""
		if e := c.ents[otherID]; otherID != "" && e != nil {
			other = store.Str(e, "name")
		} else if a["value"] != nil {
			other = basic.Show(a["value"])
		} else {
			other = basic.Show(a["value_norm"])
		}
		dir := "in"
		if isOut {
			dir = "out"
		}
		f := &SumFact{ID: store.Str(a, "id"), IDs: []string{store.Str(a, "id")}, Property: p.Label, Direction: dir,
			Other: other, IsAttribute: p.Kind == "data", AssertionStatus: store.Str(a, "assertion_status"),
			Ended: hasEnded(a, c.at), ValidFrom: store.Str(a, "valid_from"),
			ValidTo: store.Str(a, "valid_to"), Review: ReviewTag(a, c.tags), Evidence: append([]store.Row(nil),
				c.ev[store.Str(a, "id")]...)}
		key := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%v", p.ID, dir, cmp.Or(otherID, other), f.AssertionStatus,
			f.Ended)
		if m, ok := merged[key]; ok {
			m.IDs = append(m.IDs, f.ID)
			m.Evidence = append(m.Evidence, f.Evidence...)
			continue
		}
		merged[key] = f
		out = append(out, f)
	}
	return out
}

// hasEnded tells whether a fact no longer holds at a moment. A fact whose end is still to come holds.
func hasEnded(a store.Row, at string) bool {
	vt := store.Str(a, "valid_to")
	return store.Str(a, "status") == "superseded" || (vt != "" && vt <= at)
}

// sourceHash is the signature of what a summary says: the facts, their period and whether it is over, their state,
// tag, object and evidence count.
func sourceHash(facts []*SumFact, name string) string {
	return signature(facts, name, true)
}

// upToDate tells whether a stored signature is the one of the facts. A summary written before the signature held the
// start of a fact counts as up to date by what was in it then, so an upgrade marks no summary stale.
func upToDate(stored string, facts []*SumFact, name string) bool {
	return stored == sourceHash(facts, name) || stored == signature(facts, name, false)
}

// signature computes sourceHash, or its older form without the start and the state of the period.
func signature(facts []*SumFact, name string, period bool) string {
	type sig struct {
		id, status, to, review, other, period string
		n                                     int
	}
	var sigs []sig
	for _, f := range facts {
		held := ""
		if period {
			held = fmt.Sprintf(", %s, %t", asciiJSON(f.ValidFrom), f.Ended)
		}
		for _, id := range f.IDs {
			sigs = append(sigs, sig{id, f.AssertionStatus, f.ValidTo, f.Review, f.Other, held, len(f.Evidence)})
		}
	}
	sort.Slice(sigs, func(i, j int) bool {
		a, b := sigs[i], sigs[j]
		for _, p := range [][2]string{{a.id, b.id}, {a.status, b.status}, {a.to, b.to}, {a.review, b.review},
			{a.other, b.other}} {
			if p[0] != p[1] {
				return p[0] < p[1]
			}
		}
		return a.n < b.n
	})
	parts := make([]string, len(sigs))
	for i, g := range sigs {
		parts[i] = fmt.Sprintf("[%s, %s, %s, %s, %s, %d%s]", asciiJSON(g.id), asciiJSON(g.status), asciiJSON(g.to),
			asciiJSON(g.review), asciiJSON(g.other), g.n, g.period)
	}
	sum := sha256.Sum256([]byte("[" + asciiJSON(name) + ", [" + strings.Join(parts, ", ") + "]]"))
	return hex.EncodeToString(sum[:])
}

// asciiJSON writes a text as JSON with everything beyond ASCII escaped.
func asciiJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20 || (r > 0x7f && r < 0x10000):
			fmt.Fprintf(&b, `\u%04x`, r)
		case r >= 0x10000:
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// joinNames joins names with commas and a final "and", each once.
func joinNames(xs []string) string {
	var u []string
	for _, x := range xs {
		if !slices.Contains(u, x) {
			u = append(u, x)
		}
	}
	if len(u) == 1 {
		return u[0]
	}
	return strings.Join(u[:len(u)-1], ", ") + " and " + u[len(u)-1]
}

// compose writes the template sentences: one per property and direction for what holds now, one for what used to
// hold, one each for what is denied, asked for or only talked about.
func compose(name string, facts []*SumFact) []Drafted { return composeMost(name, facts, len(facts)) }

// composeMost is compose with at most so many facts in a sentence, which then says how many more there are.
func composeMost(name string, facts []*SumFact, most int) []Drafted {
	type gk struct{ prop, dir, kind string }
	groups := map[gk][]*SumFact{}
	var order []gk
	for _, f := range facts {
		kind := f.AssertionStatus
		if f.Ended {
			kind = "past"
			if f.AssertionStatus != "asserted" {
				kind = "past_" + f.AssertionStatus
			}
		}
		if strings.HasPrefix(kind, "past_") && kind != "past_negated" {
			continue
		}
		k := gk{f.Property, f.Direction, kind}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], f)
	}
	out := make([]Drafted, 0, len(order))
	for _, k := range order {
		fs := groups[k]
		sort.SliceStable(fs, func(i, j int) bool {
			if fs[i].ValidFrom != fs[j].ValidFrom {
				return fs[i].ValidFrom < fs[j].ValidFrom
			}
			return fs[i].Other < fs[j].Other
		})
		ids := factIDs(fs)
		if len(fs) > most {
			more := &SumFact{Other: fmt.Sprint(len(fs)-most, " more"), IsAttribute: fs[0].IsAttribute}
			fs, ids = append(fs[:most:most], more), ids[:most]
		}
		out = append(out, Drafted{Text: sentence(name, k.prop, k.dir, k.kind, fs), FactIDs: ids})
	}
	return out
}

// sentence words one group of facts.
func sentence(name, prop, dir, kind string, fs []*SumFact) string {
	others := make([]string, len(fs))
	for i, f := range fs {
		others[i] = f.Other
	}
	all := joinNames(others)
	c := name + " " + prop + " " + all
	if dir != "out" {
		c = all + " " + prop + " " + name
	}
	if fs[0].IsAttribute {
		c = name + ": " + prop + " " + all
	}
	until := ""
	for _, f := range fs {
		until = max(until, f.ValidTo)
	}
	switch kind {
	case "asserted":
		if since := sinceOf(fs); len(fs) == 1 && since != "" {
			return c + " (since " + since + ")."
		}
		return c + "."
	case "past":
		return "Earlier: " + c + untilPart(until) + "."
	case "past_negated":
		return "Denied earlier: " + c + untilPart(until) + "."
	case "negated":
		return "Denied: " + c + "."
	case "requested":
		return "Asked for: " + c + "."
	}
	return "Discussed as a possibility: " + c + "."
}

// sinceOf is the earliest start of a group of facts.
func sinceOf(fs []*SumFact) string {
	since := ""
	for _, f := range fs {
		if f.ValidFrom != "" && (since == "" || f.ValidFrom < since) {
			since = f.ValidFrom
		}
	}
	return since
}

// untilPart is " (until day)" when there is a day.
func untilPart(until string) string {
	if until == "" {
		return ""
	}
	return " (until " + until + ")"
}

// factIDs lists the first id of each fact.
func factIDs(fs []*SumFact) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.ID
	}
	return out
}

// Built is a summary before it is stored.
type Built struct {
	Text       string
	Sentences  []map[string]any
	ProofCount int
	FactCount  int
	Dropped    int
}

// Build writes the sentences (by the model in model mode, else by template) and keeps only those that cite facts.
func (s *Summaries) Build(ctx context.Context, entity map[string]any, facts []*SumFact) (*Built, error) {
	byID := map[string]*SumFact{}
	for _, f := range facts {
		byID[f.ID] = f
	}
	w, err := s.writer(ctx)
	if err != nil {
		return nil, err
	}
	draft, err := w.Write(ctx, entity, facts)
	if err != nil {
		return nil, err
	}
	if draft.ModelCalls > 0 {
		s.stats["model_calls"] += draft.ModelCalls
	}
	b := &Built{FactCount: len(facts), Sentences: []map[string]any{}}
	type ranked struct {
		m       map[string]any
		current bool
		proof   int
		text    string
	}
	var rs []ranked
	for _, d := range draft.Sentences {
		cited := citedFacts(d, byID)
		if len(cited) == 0 || strings.TrimSpace(d.Text) == "" {
			b.Dropped++
			continue
		}
		m := s.sentenceOf(strings.TrimSpace(d.Text), cited)
		rs = append(rs, ranked{m, m["current"].(bool), m["proof_count"].(int), m["text"].(string)})
	}
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].current != rs[j].current {
			return rs[i].current
		}
		if rs[i].proof != rs[j].proof {
			return rs[i].proof > rs[j].proof
		}
		return rs[i].text < rs[j].text
	})
	texts := []string{}
	for _, r := range rs[:min(maxSentences, len(rs))] {
		b.Sentences = append(b.Sentences, r.m)
		texts = append(texts, r.text)
	}
	b.Text = strings.Join(texts, " ")
	b.ProofCount = proofOf(facts)
	return b, nil
}

// citedFacts are the existing facts a sentence cites, each once.
func citedFacts(d Drafted, byID map[string]*SumFact) []*SumFact {
	var out []*SumFact
	seen := map[string]bool{}
	for _, id := range d.FactIDs {
		if f, ok := byID[id]; ok && !seen[id] {
			out = append(out, f)
		}
		seen[id] = true
	}
	return out
}

// sentenceOf is one stored sentence: its text, the facts and quotes behind it and its proof count.
func (s *Summaries) sentenceOf(text string, cited []*SumFact) map[string]any {
	idx := map[[3]any]int{}
	var evs []store.Row
	ids := []any{}
	current := false
	for _, f := range cited {
		for _, id := range f.IDs {
			ids = append(ids, id)
		}
		current = current || !f.Ended
		for _, e := range f.Evidence {
			k := passage(e)
			if i, ok := idx[k]; ok {
				evs[i] = e
				continue
			}
			idx[k] = len(evs)
			evs = append(evs, e)
		}
	}
	sort.SliceStable(evs, func(i, j int) bool {
		if store.Str(evs[i], "doc_id") != store.Str(evs[j], "doc_id") {
			return store.Str(evs[i], "doc_id") < store.Str(evs[j], "doc_id")
		}
		return store.Int(evs[i], "start") < store.Int(evs[j], "start")
	})
	quotes := []any{}
	for _, e := range evs[:min(quotesPerSentence, len(evs))] {
		quotes = append(quotes, map[string]any{"doc_id": store.Str(e, "doc_id"), "start": store.Int(e, "start"),
			"end": store.Int(e, "end"), "quote": e["quote"], "speaker": e["speaker"],
			"doc_title": basic.OrNil(s.titles[store.Str(e, "doc_id")])})
	}
	return map[string]any{"text": text, "fact_ids": ids, "proof_count": len(evs), "current": current,
		"quotes": quotes}
}

// proofOf counts the separate passages behind a set of facts.
func proofOf(facts []*SumFact) int {
	seen := map[[3]any]bool{}
	for _, f := range facts {
		for _, e := range f.Evidence {
			seen[passage(e)] = true
		}
	}
	return len(seen)
}

// slim is what the model sees of the facts.
func slim(facts []*SumFact) []map[string]any {
	out := make([]map[string]any, len(facts))
	for i, f := range facts {
		var quotes []any
		for _, e := range f.Evidence[:min(quotesPerSentence, len(f.Evidence))] {
			quotes = append(quotes, e["quote"])
		}
		out[i] = map[string]any{"id": f.ID, "property": f.Property, "direction": f.Direction, "other": f.Other,
			"assertion_status": f.AssertionStatus, "ended": f.Ended, "valid_from": basic.OrNil(f.ValidFrom),
			"valid_to": basic.OrNil(f.ValidTo), "quotes": append([]any{}, quotes...)}
	}
	return out
}

// Refresh brings summaries in line with the facts. Only entities whose facts changed are rewritten.
func (s *Summaries) Refresh(ctx context.Context, entityIDs []string, force bool) (map[string]int, error) {
	s.stats = map[string]int{}
	if s.mode == "off" {
		return s.stats, nil
	}
	c, err := s.context(ctx)
	if err != nil {
		return nil, err
	}
	s.titles = c.titles
	cur, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	todo := entityIDs
	if todo == nil {
		for _, id := range c.order {
			if store.Str(c.ents[id], "status") == "active" {
				todo = append(todo, id)
			}
		}
	}
	for _, eid := range todo {
		if err := s.refreshOne(ctx, c, cur[eid], eid, force); err != nil {
			return nil, err
		}
	}
	return s.stats, nil
}

// current indexes the current summaries by entity.
func (s *Summaries) current(ctx context.Context) (map[string]store.Row, error) {
	rows, err := s.k.rows(ctx, EntitySummaries, expr.Eq("current", true))
	if err != nil {
		return nil, err
	}
	out := map[string]store.Row{}
	for _, r := range rows {
		out[store.Str(r, "entity_id")] = r
	}
	return out, nil
}

// refreshOne rewrites the summary of one entity when its facts changed.
func (s *Summaries) refreshOne(ctx context.Context, c *sumContext, cur store.Row, eid string, force bool) (
	err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "summary")
	defer func() { done(err) }()
	e := c.ents[eid]
	if e == nil || store.Str(e, "status") != "active" {
		return nil
	}
	facts := s.facts(eid, c)
	h := sourceHash(facts, store.Str(e, "name"))
	if cur != nil && store.Str(cur, "source_hash") == h && !force {
		s.stats["unchanged"]++
		return nil
	}
	if cur != nil && store.Bool(cur, "locked") {
		if upToDate(store.Str(cur, "source_hash"), facts, store.Str(e, "name")) {
			s.stats["unchanged"]++
			return nil
		}
		return s.markStale(ctx, cur, h)
	}
	if len(facts) == 0 && cur == nil {
		return nil
	}
	return s.rewrite(ctx, c, cur, e, h, facts)
}

// markStale marks a person's summary stale when the facts moved on. It is never rewritten.
func (s *Summaries) markStale(ctx context.Context, cur store.Row, h string) error {
	if store.Bool(cur, "stale") || store.Str(cur, "source_hash") == h {
		return nil
	}
	s.stats["marked_stale"]++
	_, err := s.k.update(ctx, EntitySummaries, expr.Eq("id", store.Str(cur, "id")), store.Row{"stale": true})
	return err
}

// rewrite builds and stores a new version of an entity's summary.
func (s *Summaries) rewrite(ctx context.Context, c *sumContext, cur, e store.Row, h string, facts []*SumFact) error {
	eid := store.Str(e, "id")
	ent := map[string]any{"name": store.Str(e, "name"), "class": nil}
	if cl, ok := c.o.Class(store.Str(e, "class_id")); ok {
		ent["class"] = cl.Label
	}
	built, err := s.Build(ctx, ent, facts)
	if err != nil {
		return err
	}
	w, err := s.writer(ctx)
	if err != nil {
		return err
	}
	if err := s.store(ctx, cur, eid, h, built, w.Name()); err != nil {
		return err
	}
	s.stats["written"]++
	s.stats["sentences_dropped"] += built.Dropped
	return nil
}

// store writes a new current version of an entity's summary.
func (s *Summaries) store(ctx context.Context, cur store.Row, eid, h string, b *Built, author string) error {
	version := int64(1)
	if cur != nil {
		version = store.Int(cur, "version") + 1
		if _, err := s.k.update(ctx, EntitySummaries, expr.Eq("id", store.Str(cur, "id")),
			store.Row{"current": false}); err != nil {
			return err
		}
	}
	sentences := make([]any, len(b.Sentences))
	for i, m := range b.Sentences {
		sentences[i] = m
	}
	_, err := s.k.insert(ctx, EntitySummaries, store.Row{"entity_id": eid, "version": version, "current": true,
		"source_hash": h, "stale": false, "locked": false, "origin": "agent", "author": author, "text": b.Text,
		"sentences": sentences, "proof_count": b.ProofCount, "fact_count": b.FactCount, "dropped": b.Dropped})
	return err
}

// Get returns the current summary of an entity (following merges) with stale set when the facts moved on, nil
// when there is none.
func (s *Summaries) Get(ctx context.Context, eid string) (store.Row, error) {
	e, err := s.k.Entity(ctx, eid)
	if err != nil || e == nil {
		return nil, err
	}
	rows, err := s.k.rows(ctx, EntitySummaries, expr.And(expr.Eq("entity_id", store.Str(e, "id")),
		expr.Eq("current", true)))
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	c, err := s.context(ctx)
	if err != nil {
		return nil, err
	}
	out := store.Copy(rows[0])
	fresh := upToDate(store.Str(out, "source_hash"), s.facts(store.Str(e, "id"), c), store.Str(e, "name"))
	out["stale"] = store.Bool(out, "stale") || !fresh
	return out, nil
}

// History lists every version of an entity's summary, newest first.
func (s *Summaries) History(ctx context.Context, eid string) ([]store.Row, error) {
	id := eid
	if e, err := s.k.Entity(ctx, eid); err != nil {
		return nil, err
	} else if e != nil {
		id = store.Str(e, "id")
	}
	return s.k.st.Rows(ctx, EntitySummaries, store.Query{Where: expr.Eq("entity_id", id),
		Order: []expr.Order{expr.Desc("version")}})
}

// Write stores a person's own wording, locked until a person changes it or hands it back.
func (s *Summaries) Write(ctx context.Context, eid, text, reviewer string) (store.Row, error) {
	e, err := s.k.Entity(ctx, eid)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(eid)
	}
	if strings.TrimSpace(text) == "" {
		return nil, fault.Invalid("the summary text is empty")
	}
	c, err := s.context(ctx)
	if err != nil {
		return nil, err
	}
	id := store.Str(e, "id")
	facts := s.facts(id, c)
	rows, err := s.k.rows(ctx, EntitySummaries, expr.And(expr.Eq("entity_id", id), expr.Eq("current", true)))
	if err != nil {
		return nil, err
	}
	if err := Yields(ctx, rows...); err != nil {
		return nil, err
	}
	version := int64(1)
	if len(rows) > 0 {
		version = store.Int(rows[0], "version") + 1
	}
	if _, err := s.k.update(ctx, EntitySummaries, expr.And(expr.Eq("entity_id", id), expr.Eq("current", true)),
		store.Row{"current": false}); err != nil {
		return nil, err
	}
	if _, err := s.k.insert(ctx, EntitySummaries, store.Row{"entity_id": id, "version": version, "current": true,
		"text": strings.TrimSpace(text), "sentences": []any{}, "proof_count": proofOf(facts),
		"fact_count": len(facts), "source_hash": sourceHash(facts, store.Str(e, "name")), "stale": false,
		"locked": !access.ByAgent(ctx), "origin": access.Hand(ctx), "author": reviewer, "dropped": 0}); err != nil {
		return nil, err
	}
	if err := s.k.logABox(ctx, map[string]any{"op": "write_summary", "entity": id}, "human", reviewer); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Release hands a person's summary back: the next version is generated from the facts again.
func (s *Summaries) Release(ctx context.Context, eid, reviewer string) (store.Row, error) {
	e, err := s.k.Entity(ctx, eid)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(eid)
	}
	if err := OnlyPerson(ctx); err != nil {
		return nil, err
	}
	id := store.Str(e, "id")
	if _, err := s.k.update(ctx, EntitySummaries, expr.And(expr.Eq("entity_id", id), expr.Eq("current", true)),
		store.Row{"locked": false}); err != nil {
		return nil, err
	}
	if err := s.k.logABox(ctx, map[string]any{"op": "release_summary", "entity": id}, "human", reviewer); err != nil {
		return nil, err
	}
	if _, err := s.Refresh(ctx, []string{id}, true); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Facts returns the facts of one entity as the summariser sees them.
func (s *Summaries) Facts(ctx context.Context, eid string) ([]*SumFact, error) {
	c, err := s.context(ctx)
	if err != nil {
		return nil, err
	}
	s.titles = c.titles
	return s.facts(eid, c), nil
}

// Stats is what the last refresh or build did.
func (s *Summaries) Stats() map[string]int {
	return s.stats
}

// ProofCounts says how many separate passages support each fact.
func (k *Knowledge) ProofCounts(ctx context.Context, ids []string) (map[string]int, error) {
	seen := map[string]map[[3]any]bool{}
	for start := 0; start < len(ids); start += 500 {
		evs, err := k.st.Rows(ctx, Evidence, store.Query{Where: expr.In("target_id", ids[start:min(len(ids),
			start+500)]...)})
		if err != nil {
			return nil, err
		}
		for _, e := range evs {
			t := store.Str(e, "target_id")
			if seen[t] == nil {
				seen[t] = map[[3]any]bool{}
			}
			seen[t][passage(e)] = true
		}
	}
	out := make(map[string]int, len(ids))
	for _, id := range ids {
		out[id] = len(seen[id])
	}
	return out, nil
}

// A summary to read at any point in time: the kept one while it is up to date, else one put together on the spot from
// the facts of that point, without a model and without keeping it.

// Said is a summary of an entity, sentence by sentence.
type Said struct {
	EntityID  string
	Name      string
	Kept      bool // it is the kept summary, written by the algorithm of the namespace or by a person
	Sentences []Sentence
}

// Sentence is one sentence of a summary and the facts it rests on.
type Sentence struct {
	Text    string
	FactIDs []string
}

// Say gives the summaries of entities at the context's point, without those that nothing is known about.
func (s *Summaries) Say(ctx context.Context, ids []string) ([]Said, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	c, err := s.context(ctx)
	if err != nil {
		return nil, err
	}
	kept, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	var out []Said
	for _, id := range ids {
		x, err := s.WithMode("template").say(ctx, c, kept[id], id)
		if err != nil {
			return nil, err
		}
		if len(x.Sentences) > 0 {
			out = append(out, x)
		}
	}
	return out, nil
}

// say gives the summary of one entity.
func (s *Summaries) say(ctx context.Context, c *sumContext, kept store.Row, id string) (Said, error) {
	e := c.ents[id]
	if e == nil {
		return Said{}, nil
	}
	name, facts := store.Str(e, "name"), s.facts(id, c)
	out := Said{EntityID: id, Name: name}
	if len(facts) == 0 {
		return out, nil
	}
	if kept != nil && !store.Bool(kept, "stale") && upToDate(store.Str(kept, "source_hash"), facts, name) {
		out.Kept = true
		out.Sentences = sentencesOf(store.List(kept, "sentences"))
		return out, nil
	}
	ent := map[string]any{"name": name, "class": nil}
	if cl, ok := c.o.Class(store.Str(e, "class_id")); ok {
		ent["class"] = cl.Label
	}
	b, err := s.Build(ctx, ent, facts)
	if err != nil {
		return out, err
	}
	for _, x := range b.Sentences {
		out.Sentences = append(out.Sentences, sentencesOf([]any{x})...)
	}
	return out, nil
}

// sentencesOf reads the sentences of a stored or a built summary.
func sentencesOf(list []any) []Sentence {
	var out []Sentence
	for _, x := range list {
		m, _ := x.(map[string]any)
		s := Sentence{Text: basic.String(m["text"])}
		ids, _ := m["fact_ids"].([]any)
		for _, id := range ids {
			s.FactIDs = append(s.FactIDs, basic.String(id))
		}
		if s.Text != "" {
			out = append(out, s)
		}
	}
	return out
}

// What the clusters domain writes: an entity stands for a cluster of documents, every document of the cluster mentions
// it, and argus links the entities in those documents to it. All of it can be taken back.

// ClusterFeature is the feature of a fact that was written because of a cluster. It holds the entity the cluster was
// given at first.
const ClusterFeature = "cluster"

// mentionLock names the lock of the mentions that are written for a cluster.
const mentionLock = "cluster mentions"

// Mention records where documents mention an entity. A document that mentions it already is passed over, also when two
// runs come with the same documents at once.
func (k *Knowledge) Mention(ctx context.Context, entity, class, author string, at []Span) error {
	if len(at) == 0 {
		return nil
	}
	ctx = k.acting(ctx, access.Agent, author, "documents of a cluster", true)
	return k.st.Exclusive(ctx, mentionLock, func(ctx context.Context) error {
		docs := make([]string, len(at))
		for i, sp := range at {
			docs[i] = sp.DocID
		}
		have, err := k.st.Distinct(ctx, Mentions, expr.And(expr.Eq("entity_id", entity), expr.In("doc_id", docs...)),
			"doc_id")
		if err != nil {
			return err
		}
		var rows []store.Row
		for _, sp := range at {
			if !have[sp.DocID] {
				rows = append(rows, store.Row{"doc_id": sp.DocID, "start": sp.Start, "end": sp.End, "text": sp.Quote,
					"entity_id": entity, "class_id": class})
			}
		}
		if len(rows) == 0 {
			return nil
		}
		return k.st.InsertMany(k.ctx(ctx), Mentions, rows)
	})
}

// WithdrawCluster takes back the entity of a cluster: the facts that argus wrote because of it, its mentions, and the
// entity itself. What people wrote or confirmed stays, and then the entity stays too. An entity that was merged into
// another one is only parted from the facts.
func (k *Knowledge) WithdrawCluster(ctx context.Context, entity, kind, author string) (bool, error) {
	kept := false
	ctx = k.acting(ctx, kind, author, "cluster unpinned", true)
	return kept, k.st.InTx(ctx, func(ctx context.Context) error {
		e, err := k.Entity(ctx, entity)
		if err != nil || e == nil {
			return err
		}
		o, err := k.onto(ctx)
		if err != nil {
			return err
		}
		id := store.Str(e, "id")
		c := newCascade(k, o, "", kind, author, &Removal{})
		c.why = "cluster unpinned"
		if kept, err = c.unlink(ctx, entity, id); err != nil {
			return err
		}
		if err := c.finish(ctx); err != nil {
			return err
		}
		if id != entity || kept || store.Str(e, "status") != "active" {
			kept = true
			return nil
		}
		if _, err := k.st.Delete(k.ctx(ctx), Mentions, expr.Eq("entity_id", id)); err != nil {
			return err
		}
		if _, err := k.update(ctx, Entities, expr.Eq("id", id), store.Row{"status": Orphaned}); err != nil {
			return err
		}
		return k.logABox(ctx, map[string]any{"op": "withdraw_entity", "id": id}, kind, author)
	})
}

// PartCluster parts documents from the entity of a cluster: they no longer mention it, and no longer stand behind the
// facts that argus wrote because of it. A fact without another document goes.
func (k *Knowledge) PartCluster(ctx context.Context, entity, kind, author string, docs []string) error {
	ctx = k.acting(ctx, kind, author, "documents left the cluster", true)
	return k.st.InTx(ctx, func(ctx context.Context) error {
		e, err := k.Entity(ctx, entity)
		if err != nil || e == nil || len(docs) == 0 {
			return err
		}
		o, err := k.onto(ctx)
		if err != nil {
			return err
		}
		id := store.Str(e, "id")
		if _, err := k.st.Delete(k.ctx(ctx), Mentions, expr.And(expr.Eq("entity_id", id),
			expr.In("doc_id", docs...))); err != nil {
			return err
		}
		c := newCascade(k, o, "", kind, author, &Removal{})
		c.why = "documents left the cluster"
		facts, err := k.rows(ctx, Assertions, expr.And(expr.Or(expr.Eq("subject_id", id), expr.Eq("object_id", id)),
			expr.In("status", "committed", "pending", "superseded")))
		if err != nil {
			return err
		}
		for _, a := range facts {
			if store.Str(store.Map(a, "features"), ClusterFeature) != entity || store.Str(a, "origin") != access.Agent {
				continue
			}
			if err := c.part(ctx, store.Str(a, "id"), docs); err != nil {
				return err
			}
		}
		return c.finish(ctx)
	})
}

// part takes documents away from what a fact is based on.
func (c *cascade) part(ctx context.Context, fact string, docs []string) error {
	n, err := c.k.st.Delete(c.k.ctx(ctx), Evidence, expr.And(expr.Eq("target_id", fact), expr.In("doc_id", docs...)))
	if err != nil || n == 0 {
		return err
	}
	return c.fact(ctx, fact)
}

// unlink retracts the facts that argus wrote because of a cluster. id is the entity that stands for the cluster now. It
// tells whether that has other facts.
func (c *cascade) unlink(ctx context.Context, entity, id string) (bool, error) {
	facts, err := c.k.rows(ctx, Assertions, expr.And(expr.Or(expr.Eq("subject_id", id), expr.Eq("object_id", id)),
		expr.In("status", "committed", "pending", "superseded")))
	if err != nil {
		return false, err
	}
	others := false
	for _, a := range facts {
		of := store.Str(store.Map(a, "features"), ClusterFeature)
		if of == "" || id != entity && of != entity || store.Bool(a, "locked") ||
			store.Str(a, "origin") != access.Agent {
			others = true
			continue
		}
		if err := c.retract(ctx, a); err != nil {
			return false, err
		}
	}
	return others, nil
}

// Walking the graph: live facts between entities, either direction, and how the facts about one entity changed over
// time.

// LiveFactStates are the statuses of facts in the live view.
var LiveFactStates = []any{"committed", "pending"}

// Edge is one live fact between two entities. Status is how the source states it, such as asserted or negated.
type Edge struct {
	From, To, PropertyID, FactID, Status string
	ValidFrom, ValidTo                   string
}

// The ways a walk may take a link: from the subject of a fact to its object, or back. Empty takes both.
const (
	Outwards = "out"
	Inwards  = "in"
)

// Follow says which links a walk takes: every one on record when nothing is set.
type Follow struct {
	Properties []string // only facts of these properties
	Direction  string   // Outwards or Inwards, seen from where the walk stands
	During
}

// During narrows facts to those that held at some time from ValidFrom until before ValidTo, open when empty. Past takes
// in facts that were replaced since.
type During struct {
	ValidFrom, ValidTo string
	Past               bool
}

// where are the conditions on the facts.
func (d During) where() []expr.Expr {
	out := []expr.Expr{expr.In("status", LiveFactStates...)}
	if d.Past {
		out[0] = expr.In("status", append(slices.Clone(LiveFactStates), "superseded")...)
	}
	if d.ValidTo != "" {
		out = append(out, expr.Or(expr.IsNull("valid_from"), expr.Lt("valid_from", d.ValidTo)))
	}
	if d.ValidFrom != "" {
		out = append(out, expr.Or(expr.IsNull("valid_to"), expr.Gt("valid_to", d.ValidFrom)))
	}
	return out
}

// hop is one step from an entity along a fact.
type hop struct {
	fact, other string
}

// Uses names a live fact or entity that is about an entity, a class or a property, empty when there is none.
func (k *Knowledge) Uses(ctx context.Context, id string) (string, error) {
	facts, err := k.st.Rows(ctx, Assertions, store.Query{Limit: 1, Where: expr.And(
		expr.In("status", LiveFactStates...), expr.Or(expr.Eq("subject_id", id), expr.Eq("object_id", id),
			expr.Eq("property_id", id)))})
	if err != nil {
		return "", err
	}
	if len(facts) > 0 {
		return "the fact " + store.Str(facts[0], "id"), nil
	}
	ents, err := k.st.Rows(ctx, Entities, store.Query{Limit: 1, Where: expr.And(expr.Eq("status", "active"),
		expr.Eq("class_id", id))})
	if err != nil || len(ents) == 0 {
		return "", err
	}
	return "the entity " + store.Str(ents[0], "id"), nil
}

// walker reads the graph around some entities, one ring at a time, so that a look at a few entities costs the same in a
// graph of a hundred and of a million. It keeps what it has read.
type walker struct {
	k    *Knowledge
	by   Follow
	adj  map[string][]hop     // the links of the entities that were opened, oldest first
	fact map[string]store.Row // the facts behind them
}

// walkCols are the columns of a fact that a walk needs, and ringRead is how many entities one read opens.
var walkCols = []string{"id", "subject_id", "object_id", "property_id", "assertion_status", "valid_from",
	"valid_to", "created_at"}

const ringRead = 1000

// walker starts a walk along some links.
func (k *Knowledge) walker(by Follow) *walker {
	return &walker{k: k, by: by, adj: map[string][]hop{}, fact: map[string]store.Row{}}
}

// open reads the live facts that link some entities to others, without those that are set aside, and gives the links.
func (w *walker) open(ctx context.Context, ids []string) error {
	out, in := w.by.Direction != Inwards, w.by.Direction != Outwards
	for part := range slices.Chunk(ids, ringRead) {
		var ends []expr.Expr
		if out {
			ends = append(ends, expr.In("subject_id", part...))
		}
		if in {
			ends = append(ends, expr.In("object_id", part...))
		}
		rows, err := w.k.links(ctx, w.by, expr.Or(ends...))
		if err != nil {
			return err
		}
		if rows, err = w.k.withoutAside(ctx, rows); err != nil {
			return err
		}
		opens := basic.SetOf(part)
		for _, f := range rows {
			s, o, id := store.Str(f, "subject_id"), store.Str(f, "object_id"), store.Str(f, "id")
			w.fact[id] = f
			if out && opens[s] {
				w.adj[s] = append(w.adj[s], hop{fact: id, other: o})
			}
			if in && opens[o] && o != s {
				w.adj[o] = append(w.adj[o], hop{fact: id, other: s})
			}
		}
	}
	return nil
}

// links reads the facts between entities that a walk may take, the oldest first.
func (k *Knowledge) links(ctx context.Context, by Follow, where expr.Expr) ([]store.Row, error) {
	all := append(by.where(), expr.NotNull("object_id"), where)
	if len(by.Properties) > 0 {
		all = append(all, expr.In("property_id", by.Properties...))
	}
	return k.st.Rows(ctx, Assertions, store.Query{Cols: walkCols, Where: expr.And(all...),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
}

// withoutAside leaves out the facts that have an end which is set aside.
func (k *Knowledge) withoutAside(ctx context.Context, facts []store.Row) ([]store.Row, error) {
	ends := map[string]bool{}
	for _, f := range facts {
		ends[store.Str(f, "subject_id")], ends[store.Str(f, "object_id")] = true, true
	}
	aside := map[string]bool{}
	for part := range slices.Chunk(basic.SortedKeys(ends), ringRead) {
		rows, err := k.st.Rows(ctx, Entities, store.Query{Cols: []string{"id"},
			Where: expr.And(expr.In("id", part...), expr.In("status", Waiting, "rejected"))})
		if err != nil {
			return nil, err
		}
		for _, e := range rows {
			aside[store.Str(e, "id")] = true
		}
	}
	return slices.DeleteFunc(facts, func(f store.Row) bool {
		return aside[store.Str(f, "subject_id")] || aside[store.Str(f, "object_id")]
	}), nil
}

// edgeOf is the edge a fact row makes.
func edgeOf(f store.Row) Edge {
	return Edge{From: store.Str(f, "subject_id"), To: store.Str(f, "object_id"),
		PropertyID: store.Str(f, "property_id"), FactID: store.Str(f, "id"),
		Status: store.Str(f, "assertion_status"), ValidFrom: store.Str(f, "valid_from"),
		ValidTo: store.Str(f, "valid_to")}
}

// Neighbours returns the entities within depth hops of an entity (itself first) along some links and the facts between
// them, at most limit entities (200 when not positive), depth between 1 and 3. With a direction the facts are only
// those that the walk took.
func (k *Knowledge) Neighbours(ctx context.Context, id string, by Follow, depth, limit int) ([]store.Row, []Edge,
	error) {
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if e == nil {
		return nil, nil, fault.Missing(id)
	}
	depth, limit = max(1, min(depth, 3)), basic.LimitOr(limit, 200)
	w := k.walker(by)
	order, seen := []string{store.Str(e, "id")}, map[string]bool{store.Str(e, "id"): true}
	ring := order
	for d := 0; d < depth && len(order) < limit && len(ring) > 0; d++ {
		if err := w.open(ctx, ring); err != nil {
			return nil, nil, err
		}
		start := len(order)
		for _, n := range ring {
			for _, h := range w.adj[n] {
				if !seen[h.other] && len(order) < limit {
					seen[h.other] = true
					order = append(order, h.other)
				}
			}
		}
		ring = order[start:]
	}
	return w.neighbourhood(ctx, order)
}

// neighbourhood reads the entities found and the edges among them.
func (w *walker) neighbourhood(ctx context.Context, order []string) ([]store.Row, []Edge, error) {
	k := w.k
	rows, err := k.st.Rows(ctx, Entities, store.Query{Where: expr.In("id", order...)})
	if err != nil {
		return nil, nil, err
	}
	at := make(map[string]store.Row, len(rows))
	for _, e := range rows {
		at[store.Str(e, "id")] = e
	}
	ents := make([]store.Row, 0, len(order))
	for _, id := range order {
		if at[id] != nil {
			ents = append(ents, at[id])
		}
	}
	facts := slices.Collect(maps.Values(w.fact))
	if w.by.Direction == "" {
		facts, err = k.links(ctx, w.by, expr.And(expr.In("subject_id", order...), expr.In("object_id", order...)))
	}
	if err != nil {
		return nil, nil, err
	}
	edges := make([]Edge, 0, len(facts))
	for _, f := range facts {
		if e := edgeOf(f); at[e.From] != nil && at[e.To] != nil {
			edges = append(edges, e)
		}
	}
	slices.SortFunc(edges, func(a, b Edge) int { return cmp.Compare(a.FactID, b.FactID) })
	return ents, edges, nil
}

// Paths returns the shortest chains of facts between two entities along some links, as edges from a to b: at most limit
// (3 when not positive) of at most maxHops facts (4 when not positive, at most 6). The links go either way.
func (k *Knowledge) Paths(ctx context.Context, a, b string, by Follow, maxHops, limit int) ([][]Edge, error) {
	by.Direction = ""
	ea, err := k.Entity(ctx, a)
	if err != nil {
		return nil, err
	}
	eb, err := k.Entity(ctx, b)
	if err != nil {
		return nil, err
	}
	if ea == nil || eb == nil {
		return nil, fault.Missing(map[bool]string{true: a, false: b}[ea == nil])
	}
	hops, limit := max(1, min(basic.LimitOr(maxHops, 4), 6)), basic.LimitOr(limit, 3)
	w := k.walker(by)
	chains, err := w.shortest(ctx, store.Str(ea, "id"), store.Str(eb, "id"), hops, limit)
	if err != nil {
		return nil, err
	}
	out := make([][]Edge, 0, len(chains))
	for _, c := range chains {
		p := make([]Edge, 0, len(c))
		for _, fid := range c {
			p = append(p, edgeOf(w.fact[fid]))
		}
		out = append(out, p)
	}
	return out, nil
}

// shortest finds the shortest chains of facts between two entities, at most so many. It searches from both ends and
// always goes on at the end with fewer entities, so it reads two small balls and not one large one.
func (w *walker) shortest(ctx context.Context, a, b string, hops, limit int) ([][]string, error) {
	if a == b {
		return nil, nil
	}
	seen := [2]map[string]bool{{a: true}, {b: true}}
	ring := [2][]string{{a}, {b}}
	for depth := 1; depth <= hops; depth++ {
		side := 0
		if len(ring[1]) < len(ring[0]) {
			side = 1
		}
		if err := w.open(ctx, ring[side]); err != nil {
			return nil, err
		}
		next, met := w.ring(ring[side], seen[side], seen[1-side])
		if met {
			return w.chains(a, b, depth, limit), nil
		}
		if len(next) == 0 {
			return nil, nil
		}
		ring[side] = next
	}
	return nil, nil
}

// ring is what lies one link beyond some entities and was not seen from this end, and whether the other end has seen
// any of it.
func (w *walker) ring(from []string, seen, other map[string]bool) (next []string, met bool) {
	for _, n := range from {
		for _, h := range w.adj[n] {
			if !seen[h.other] {
				seen[h.other] = true
				next = append(next, h.other)
				met = met || other[h.other]
			}
		}
	}
	return next, met
}

// chains lists the chains of exactly so many facts from a to b in what was read, where no shorter one exists. Each step
// goes to an entity that is one link closer to b, so none leads nowhere.
func (w *walker) chains(a, b string, length, limit int) [][]string {
	links := map[string][]hop{}
	facts := slices.SortedFunc(maps.Values(w.fact), func(x, y store.Row) int {
		return cmp.Or(cmp.Compare(store.Str(x, "created_at"), store.Str(y, "created_at")),
			cmp.Compare(store.Str(x, "id"), store.Str(y, "id")))
	})
	for _, f := range facts {
		id, s, o := store.Str(f, "id"), store.Str(f, "subject_id"), store.Str(f, "object_id")
		links[s], links[o] = append(links[s], hop{id, o}), append(links[o], hop{id, s})
	}
	left := map[string]int{b: 0}
	for ring, d := []string{b}, 1; d <= length; d++ {
		var next []string
		for _, n := range ring {
			for _, h := range links[n] {
				if _, ok := left[h.other]; !ok {
					left[h.other] = d
					next = append(next, h.other)
				}
			}
		}
		ring = next
	}
	var out [][]string
	var walk func(at string, path []string)
	walk = func(at string, path []string) {
		if at == b {
			out = append(out, slices.Clone(path))
			return
		}
		for _, h := range links[at] {
			if d, ok := left[h.other]; ok && d == left[at]-1 && len(out) < limit {
				walk(h.other, append(path, h.fact))
			}
		}
	}
	walk(a, nil)
	return out
}

// Band is how the facts of one property of an entity changed: every version, oldest belief first.
type Band struct {
	PropertyID string
	Versions   []store.Row
}

// factVersions reads every version of some facts, by fact and oldest belief first.
func (k *Knowledge) factVersions(ctx context.Context, facts []store.Row) (map[string][]store.Row, error) {
	out := map[string][]store.Row{}
	if len(facts) == 0 {
		return out, nil
	}
	ids := make([]string, len(facts))
	for i, f := range facts {
		ids[i] = store.Str(f, "id")
	}
	all, err := k.st.RawRows(ctx, store.Versions, store.Query{
		Where: expr.And(expr.Eq("kind", Assertions.Name), expr.In("id", ids...)),
		Order: []expr.Order{expr.Asc("tx_from"), expr.Asc("valid_from"), expr.Asc("vid")}})
	for _, v := range all {
		out[store.Str(v, "id")] = append(out[store.Str(v, "id")], v)
	}
	return out, err
}

// Timeline returns the entity and, per property (in id order), the versions of every fact it is the subject or
// object of.
func (k *Knowledge) Timeline(ctx context.Context, id string) (store.Row, []Band, error) {
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if e == nil {
		return nil, nil, fault.Missing(id)
	}
	eid := store.Str(e, "id")
	facts, err := k.rows(ctx, Assertions, expr.Or(expr.Eq("subject_id", eid), expr.Eq("object_id", eid)))
	if err != nil {
		return nil, nil, err
	}
	versions, err := k.factVersions(ctx, facts)
	if err != nil {
		return nil, nil, err
	}
	byProp := map[string][]store.Row{}
	for _, f := range facts {
		p := store.Str(f, "property_id")
		byProp[p] = append(byProp[p], versions[store.Str(f, "id")]...)
	}
	props := make([]string, 0, len(byProp))
	for p := range byProp {
		props = append(props, p)
	}
	sort.Strings(props)
	bands := make([]Band, 0, len(props))
	for _, p := range props {
		vs := byProp[p]
		sort.SliceStable(vs, func(i, j int) bool { return store.Str(vs[i], "tx_from") < store.Str(vs[j], "tx_from") })
		bands = append(bands, Band{PropertyID: p, Versions: vs})
	}
	return e, bands, nil
}

// The graph as rules see it: things with their class and the classes above, values as JSON has them, and the names
// rules use in place of ids.

// viewer shows facts and things to rules.
type viewer struct {
	k *Knowledge
	o Ontology
	n *names
}

// viewer makes one for the ontology as it is now.
func (k *Knowledge) viewer(ctx context.Context, o Ontology) (*viewer, error) {
	n, err := k.words(ctx, o)
	return &viewer{k: k, o: o, n: n}, err
}

// thing shows an entity.
func (v *viewer) thing(ctx context.Context, id string) (map[string]any, error) {
	e, err := v.k.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(id)
	}
	class := store.Str(e, "class_id")
	return map[string]any{"id": e["id"], "name": store.Str(e, "name"), "class": v.n.call(class),
		"classes": basic.Anys(v.classes(class))}, nil
}

// classes lists a class and those above it.
func (v *viewer) classes(class string) []string {
	return v.n.all(family(class, v.o.Ancestors(class)))
}

// data is what a rule sees of a change.
func (v *viewer) data(ctx context.Context, c Change) (map[string]any, error) {
	subject, err := v.thing(ctx, c.Subject)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": c.ID, "kind": c.Kind, "at": c.Due.Format(time.RFC3339), "subject": subject}
	if c.Kind == flow.EntityAdded {
		return out, nil
	}
	out["property"], out["before"], out["after"] = v.n.call(c.Property), nil, nil
	for side, r := range map[string]store.Row{"before": c.before, "after": c.after} {
		if r == nil {
			continue
		}
		x, err := v.value(ctx, r)
		if err != nil {
			return nil, err
		}
		out[side] = map[string]any{"id": r["id"], "value": x, "from": stamped(store.Str(r, "valid_from")),
			"until": stamped(store.Str(r, "valid_to"))}
	}
	return out, nil
}

// value shows the value of a fact: a thing, a number, a time, a text and so on.
func (v *viewer) value(ctx context.Context, r store.Row) (any, error) {
	if id := store.Str(r, "object_id"); id != "" {
		return v.thing(ctx, id)
	}
	p, _ := v.o.Property(store.Str(r, "property_id"))
	norm := store.Str(r, "value_norm")
	switch p.Range {
	case "integer", "number":
		if f, ok := parseNumber(norm); ok {
			return f, nil
		}
	case "boolean":
		return norm == "true", nil
	case "date":
		if t := stamped(norm); t != nil {
			return t, nil
		}
	case "money":
		amount, currency, _ := strings.Cut(norm, " ")
		if f, ok := parseNumber(amount); ok {
			return map[string]any{"amount": f, "currency": basic.NilIfBlank(currency)}, nil
		}
	case "enum":
		return norm, nil
	}
	if s, ok := r["value"].(string); ok {
		return s, nil
	}
	return norm, nil
}

// Known are the facts that hold about a thing now, a field per property of its class. Properties that can have
// several values are lists.
func (k *Knowledge) Known(ctx context.Context, id string) (map[string]any, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	v, err := k.viewer(ctx, o)
	if err != nil {
		return nil, err
	}
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(id)
	}
	class, out := store.Str(e, "class_id"), map[string]any{}
	for _, p := range o.Properties() {
		if !o.IsA(class, p.Domain) {
			continue
		}
		out[v.n.call(p.ID)] = nil
		if p.Cardinality != "one" {
			out[v.n.call(p.ID)] = []any{}
		}
	}
	rows, err := k.current(ctx, expr.Eq("subject_id", e["id"]))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		x, err := v.value(ctx, r)
		if err != nil {
			return nil, err
		}
		name := v.n.call(store.Str(r, "property_id"))
		if list, many := out[name].([]any); many {
			out[name] = append(list, x)
		} else {
			out[name] = x
		}
	}
	return out, nil
}

// current lists the facts that hold today.
func (k *Knowledge) current(ctx context.Context, where expr.Expr) ([]store.Row, error) {
	rows, err := k.rows(ctx, Assertions, expr.And(where, expr.Eq("status", "committed")))
	if err != nil {
		return nil, err
	}
	today := bitemporal.Today()
	return slices.DeleteFunc(rows, func(r store.Row) bool {
		return !believed(r) || !bitemporal.Contains(store.Str(r, "valid_from"), store.Str(r, "valid_to"), today)
	}), nil
}

// Pointing lists the things whose facts lead to a thing now, by one property or by any.
func (k *Knowledge) Pointing(ctx context.Context, id, property string) ([]any, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	v, err := k.viewer(ctx, o)
	if err != nil {
		return nil, err
	}
	where := expr.Eq("object_id", id)
	if property != "" {
		where = expr.And(where, expr.Eq("property_id", v.n.find(property)))
	}
	rows, err := k.current(ctx, where)
	if err != nil {
		return nil, err
	}
	out, seen := []any{}, map[string]bool{}
	for _, r := range rows {
		sid := store.Str(r, "subject_id")
		if seen[sid] {
			continue
		}
		seen[sid] = true
		t, err := v.thing(ctx, sid)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// Counting over facts: which entities have the most or the fewest of something linked to them. The database groups the
// facts, so every one of them is counted and none has to be loaded.

// TallyQuery says what is counted, and by what. The families are class ids with those below them, nil for any class.
type TallyQuery struct {
	Properties []string        // only facts of these properties, all when empty
	By         map[string]bool // the classes of the entities that get a number
	Of         map[string]bool // the classes of what is counted, which then are entities
	Values     bool            // count by the value or object of the facts, instead of by either end
	Every      string          // also by the day, month, quarter or year in which a fact began, one of Spans
	Least      bool            // the smallest numbers first
	During                     // with Every, only facts that began in between
}

// Spans are the stretches of time that facts can be counted by.
var Spans = []string{"day", "month", "quarter", "year"}

// Tallied is the number of one entity, or of one value when ID is empty. When is the stretch of time it is for. Said is
// the value as a source wrote it.
type Tallied struct {
	ID    string
	Value string
	When  string
	Said  string
	N     int
}

// Tally is what was counted.
type Tally struct {
	Groups  []Tallied
	Counted int // different things that were counted
	Pairs   int // different pairs of a group and a thing counted for it
	None    int // entities of the classes counted by that have nothing
	Undated int // facts left out, because nobody knows when they began
}

// ends are the two ends of a counted pair: what gets the number, and what is counted.
type ends struct{ by, of Tallied }

// kinds tell the entities of the two families, and those that are set aside.
type kinds struct {
	q     TallyQuery
	by    map[string]bool
	of    map[string]bool
	aside map[string]bool
}

// Tally counts the different things that facts link to each entity. A fact counts from whichever end fits the classes,
// the subject first. By time alone it counts the different things of the classes, or the facts when there are none.
func (k *Knowledge) Tally(ctx context.Context, q TallyQuery) (*Tally, error) {
	where := append(q.where(), expr.Eq("assertion_status", "asserted"))
	if len(q.Properties) > 0 {
		where = append(where, expr.In("property_id", q.Properties...))
	}
	if q.Of != nil {
		where = append(where, expr.NotNull("object_id"))
	}
	cols := []string{"subject_id", "object_id", "value_norm", "value"}
	if q.Every != "" {
		cols = append(cols, "valid_from")
		if q.ValidFrom != "" {
			where = append(where, expr.Or(expr.IsNull("valid_from"), expr.Ge("valid_from", q.ValidFrom)))
		}
	}
	rows, err := k.st.GroupBy(ctx, Assertions, expr.And(where...), cols...)
	if err != nil {
		return nil, err
	}
	ks, err := k.kindsOf(ctx, q)
	if err != nil {
		return nil, err
	}
	return ks.tally(rows), nil
}

// kindsOf reads which entities are in the families of a query.
func (k *Knowledge) kindsOf(ctx context.Context, q TallyQuery) (*kinds, error) {
	out := &kinds{q: q, aside: map[string]bool{}}
	where := []expr.Expr{expr.In("status", Waiting, "rejected")}
	if q.By != nil {
		out.by = map[string]bool{}
		where = append(where, expr.In("class_id", basic.SortedKeys(q.By)...))
	}
	if q.Of != nil {
		out.of = map[string]bool{}
		where = append(where, expr.In("class_id", basic.SortedKeys(q.Of)...))
	}
	rows, err := k.st.Rows(ctx, Entities, store.Query{Cols: []string{"id", "class_id", "status"},
		Where: expr.Or(where...)})
	for _, e := range rows {
		id, class := store.Str(e, "id"), store.Str(e, "class_id")
		switch store.Str(e, "status") {
		case Waiting, "rejected":
			out.aside[id] = true
		case "active":
			if q.By[class] {
				out.by[id] = true
			}
			if q.Of[class] {
				out.of[id] = true
			}
		}
	}
	return out, err
}

// pair says which end of a fact gets the number, and false when neither fits.
func (ks *kinds) pair(g store.Group) (ends, bool) {
	text := func(i int) string { s, _ := g.Keys[i].(string); return s }
	s, o := Tallied{ID: text(0)}, Tallied{ID: text(1)}
	if o.ID == "" {
		o.Value = text(2)
	}
	if ks.aside[s.ID] || ks.aside[o.ID] {
		return ends{}, false
	}
	fits := func(by, of Tallied) bool {
		return (ks.by == nil || ks.by[by.ID]) && (ks.of == nil || ks.of[of.ID])
	}
	switch {
	case ks.q.Every != "" && ks.by == nil && !ks.q.Values:
		return ks.byTime(s, o)
	case ks.q.Values:
		return ends{by: o, of: s}, fits(o, s)
	case fits(s, o):
		return ends{by: s, of: o}, true
	}
	return ends{by: o, of: s}, o.ID != "" && fits(o, s)
}

// byTime says what a fact counts when only time gets a number: its end that is in the family, or itself.
func (ks *kinds) byTime(s, o Tallied) (ends, bool) {
	switch {
	case ks.of == nil:
		return ends{of: Tallied{ID: s.ID + " " + o.ID, Value: o.Value}}, true
	case ks.of[o.ID]:
		return ends{of: o}, true
	}
	return ends{of: s}, ks.of[s.ID]
}

// bucketOf is the stretch of time that a day or an instant lies in.
func bucketOf(every, at string) string {
	switch every {
	case "year":
		return at[:4]
	case "month":
		return at[:7]
	case "quarter":
		month, _ := strconv.Atoi(at[5:7])
		return fmt.Sprintf("%s-Q%d", at[:4], (month+2)/3)
	}
	return at[:10]
}

// tally adds up the pairs.
func (ks *kinds) tally(rows []store.Group) *Tally {
	pairs, counted, sums := map[ends]bool{}, map[Tallied]bool{}, map[Tallied]int{}
	out, some, said := &Tally{}, map[string]bool{}, map[string]string{}
	for _, g := range rows {
		p, ok := ks.pair(g)
		if !ok {
			continue
		}
		if ks.q.Every != "" {
			began, _ := g.Keys[4].(string)
			if began == "" {
				out.Undated += int(g.N)
				continue
			}
			p.by.When = bucketOf(ks.q.Every, began)
		}
		if pairs[p] {
			continue
		}
		pairs[p], counted[p.of], some[p.by.ID] = true, true, true
		sums[p.by]++
		if words, _ := g.Keys[3].(string); said[p.by.Value] == "" {
			said[p.by.Value] = words
		}
	}
	out.Counted, out.Pairs, out.None = len(counted), len(pairs), max(0, len(ks.by)-len(some))
	for g, n := range sums {
		g.N = n
		if g.ID == "" && g.Value != "" {
			g.Said = said[g.Value]
		}
		out.Groups = append(out.Groups, g)
	}
	slices.SortFunc(out.Groups, func(a, b Tallied) int {
		d := b.N - a.N
		if ks.q.Least {
			d = -d
		}
		return cmp.Or(cmp.Compare(a.When, b.When), d, cmp.Compare(a.Value, b.Value), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// CountEntities counts the entities of each class of a family, of every class when it is nil.
func (k *Knowledge) CountEntities(ctx context.Context, family map[string]bool) (map[string]int, error) {
	where := expr.Eq("status", "active")
	if family != nil {
		where = expr.And(where, expr.In("class_id", basic.SortedKeys(family)...))
	}
	rows, err := k.st.GroupBy(ctx, Entities, where, "class_id")
	out := make(map[string]int, len(rows))
	for _, g := range rows {
		id, _ := g.Keys[0].(string)
		out[id] = int(g.N)
	}
	return out, err
}
