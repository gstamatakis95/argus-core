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
	"slices"
	"sort"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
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

// context reads every live fact that is not rejected, with evidence, entities and document titles.
func (s *Summaries) context(ctx context.Context) (*sumContext, error) {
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
	c := &sumContext{at: at, o: o, tags: tags, byEnt: map[string][]store.Row{}, ev: map[string][]store.Row{},
		ents: map[string]store.Row{}, titles: map[string]string{}}
	rows, err := s.k.rows(ctx, Assertions, expr.In("status", "committed", "superseded"))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, a := range rows {
		if _, ok := o.Property(store.Str(a, "property_id")); !ok || ReviewTag(a, tags) == "REJECTED" {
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
		other := ""
		if e := c.ents[otherID]; otherID != "" && e != nil {
			other = store.Str(e, "name")
		} else if a["value"] != nil {
			other = loose.Show(a["value"])
		} else {
			other = loose.Show(a["value_norm"])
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
func compose(name string, facts []*SumFact) []Drafted {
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
		out = append(out, Drafted{Text: sentence(name, k.prop, k.dir, k.kind, fs), FactIDs: factIDs(fs)})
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
			"doc_title": loose.OrNil(s.titles[store.Str(e, "doc_id")])})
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
			"assertion_status": f.AssertionStatus, "ended": f.Ended, "valid_from": loose.OrNil(f.ValidFrom),
			"valid_to": loose.OrNil(f.ValidTo), "quotes": append([]any{}, quotes...)}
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
