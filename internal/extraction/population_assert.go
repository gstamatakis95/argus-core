// Asserting one mapped fact: learned polarity, value checks, types implied by the property, valid time, the
// calibrated score, then the write through the knowledge domain and the review items a fact earns (a flag for a
// low score, a random audit of what went live on its own).

package extraction

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// written are the counters of the knowledge writer that population reports as its own.
var written = []string{"conflicts", "superseded", "rule_blocked", "queued", "violations_queued"}

// literalOf is the planned literal, nil when there is none.
func (pl planned) literalOf() any {
	if !pl.hasLit {
		return nil
	}
	return pl.literal
}

// label is a class's label, its id when unknown.
func (pp *population) label(id string) string {
	if c, ok := pp.o.Classes[id]; ok {
		return c.Label
	}
	return id
}

// checkValue normalises a data value and lists its datatype and enum violations.
func checkValue(p *registry.PropertyDef, lit any) (string, []string) {
	var violations []string
	rng := p.Range
	if rng == "string" {
		rng = ""
	}
	dtype, norm := knowledge.Normalize(lit, rng)
	if p.Range == "string" && dtype != "string" {
		_, norm = knowledge.Normalize(lit, "")
	} else if !knowledge.Compatible(p.Range, dtype) {
		violations = append(violations, fmt.Sprintf("datatype: expected %s, got %s", p.Range, dtype))
	}
	if p.Range == "enum" && len(p.EnumValues) > 0 && !slices.Contains(p.EnumValues, norm) {
		violations = append(violations, fmt.Sprintf("enum: %s not in %s", loose.Quote(norm),
			loose.QuoteList(p.EnumValues)))
	}
	return norm, violations
}

// narrow gives the fact's entities the class the property requires when they hold an ancestor of it (unless a
// person fixed their type), so the fact is available instead of held, true when it did.
func (pp *population) narrow(p *registry.PropertyDef, sid, oid string) bool {
	pairs := [][2]string{{sid, p.Domain}}
	if p.Kind == "object" {
		pairs = append(pairs, [2]string{oid, p.Range})
	}
	did := false
	for _, pr := range pairs {
		e := pp.ents[pr[0]]
		if e == nil || e.locked || e.class == pr[1] || !pp.o.IsA(pr[1], e.class) {
			continue
		}
		pp.retype(e, pr[1], "implied by "+p.Label)
		did = true
	}
	return did
}

// classOf is the class population knows an entity by.
func (pp *population) classOf(id string) string {
	if e := pp.ents[id]; e != nil {
		return e.class
	}
	return ""
}

// timeQualifier tells whether a date read as a date property's value only says when another fact held ("on
// Scale since 12 April 2026"), a sentence with the property's own word ("expires on ...") states the value.
func (pp *population) timeQualifier(dx *DocExtraction, f *RawFact, p *registry.PropertyDef, lit, norm string) bool {
	h := knowledge.Resolve(f.Quote, dx.Date)
	if !h.Found() {
		return false
	}
	switch strings.SplitN(h.Rule, "+", 2)[0] {
	case "since", "until", "from_to":
	default:
		return false
	}
	low := strings.ToLower(f.Quote)
	for _, lab := range append([]string{p.Label}, p.Aliases...) {
		for w := range strings.FieldsSeq(textutil.NormLabel(lab)) {
			if utf8.RuneCountInString(w) > 3 && w != "date" && strings.Contains(low, sl(w, 0, 4)) {
				return false
			}
		}
	}
	return strings.Contains(strings.ToLower(h.Phrase), strings.ToLower(lit)) ||
		(norm != "" && (norm == h.ValidFrom || norm == h.ValidTo))
}

// assert validates and scores one fact and lines it up to be written.
func (pp *population) assert(ctx context.Context, dx *DocExtraction, pl planned, sid, oid string,
	typeInferred bool) error {
	f, p := pl.f, pp.o.Properties[pl.pid]
	if learned := pp.polarity[[2]string{wordingOf(f.asRead()), pl.pid}]; learned != "" && learned != f.Status {
		f = relearned(f, learned)
		pp.inc("status_rule_applied", 1)
	}
	if p.Kind == "data" {
		pl.literal = datedValue(p.Range, pl.literal, dx.Date)
	}
	norm, violations, narrowed := pp.validate(pl, p, sid, oid)
	typeInferred = typeInferred || narrowed
	okey := oid
	if okey == "" {
		okey = norm
	}
	if p.Kind == "data" && p.Range == "date" && pp.p.Temporal && pl.literal != "" &&
		pp.timeQualifier(dx, f, p, pl.literal, norm) {
		pp.inc("time_qualifier_not_value", 1)
		return nil
	}
	if pp.blocked[[3]string{sid, pl.pid, okey}] {
		pp.inc("rule_blocked", 1)
		return nil
	}
	return pp.score(ctx, dx, pl, f, p, sid, oid, violations, typeInferred)
}

// relearned is a fact with the status a person gave its wording. A denial that starts on a day becomes a fact that
// ended on it when the sentence says that it no longer holds.
func relearned(f *RawFact, status string) *RawFact {
	cp := *f
	cp.Status = status
	if status == "asserted" && f.Status == "negated" && endedWording(f) {
		cp.ValidFrom, cp.ValidTo = "", cmp.Or(f.ValidFrom, f.ValidTo)
	}
	return &cp
}

// validate normalises the value, narrows the entities' types the property implies and lists what breaks the
// schema.
func (pp *population) validate(pl planned, p *registry.PropertyDef, sid, oid string) (string, []string, bool) {
	var violations []string
	norm := ""
	if p.Kind == "data" {
		norm, violations = checkValue(p, pl.literalOf())
	}
	narrowed := pp.narrow(p, sid, oid)
	if s := pp.classOf(sid); !pp.o.IsA(s, p.Domain) {
		violations = append(violations, fmt.Sprintf("domain: %s is not a %s", pp.label(s), pp.label(p.Domain)))
	}
	if o := pp.classOf(oid); p.Kind == "object" && !pp.o.IsA(o, p.Range) {
		violations = append(violations, fmt.Sprintf("range: %s is not a %s", pp.label(o), pp.label(p.Range)))
	}
	return norm, violations, narrowed
}

// features are the signals the calibrator scores a new fact by.
func (pp *population) features(ctx context.Context, f *RawFact, how string, violations []string, typeInferred bool,
	tinfo map[string]any) (map[string]any, error) {
	verified, vconf, err := pp.be.Verify(ctx, f, f.Quote)
	if err != nil {
		return nil, err
	}
	vc := 0.0
	if independent(pp.be) {
		vc = basic.Round(vconf, 3)
	}
	feats := map[string]any{"backend_conf": f.Confidence, "verified": verified, "verify_conf": vc, "support": 1,
		"mapped_by": how, "pronoun": f.Confidence < 0.75, "type_inferred": typeInferred,
		"table": strings.HasPrefix(f.Quote, "|"), "predicate": wordsOf(f.asRead()), "wording": wordingOf(f.asRead()),
		"violations": basic.Anys(violations)}
	if len(tinfo) > 0 {
		feats["temporal"] = tinfo
	}
	if f.ReadAs != "" {
		feats["read_as"] = f.ReadAs
	}
	if f.Sentence != "" {
		feats["sentence"] = f.Sentence
	}
	return feats, nil
}

// score has the backend verify the fact, scores it and lines it up to be written.
func (pp *population) score(ctx context.Context, dx *DocExtraction, pl planned, f *RawFact, p *registry.PropertyDef,
	sid, oid string, violations []string, typeInferred bool) error {
	vf, vt, tinfo := pp.validTime(dx, f, p)
	feats, err := pp.features(ctx, f, pl.how, violations, typeInferred, tinfo)
	if err != nil {
		return err
	}
	conf := pp.cal.Score(feats)
	low := conf < pp.p.CommitThreshold
	feats["flagged"] = low && len(violations) == 0 && !pp.p.HoldLowConfidence
	status, doubts := "", []string(nil)
	if f.Unnamed != "" {
		doubts = []string{knowledge.NeverNamed(f.Unnamed)}
		pp.inc("subject_unnamed", 1)
	}
	if len(violations)+len(doubts) > 0 || (low && pp.p.HoldLowConfidence) {
		status = "pending"
	}
	in := knowledge.FactIn{SubjectID: sid, PropertyID: pl.pid, ObjectID: oid, AssertionStatus: f.Status,
		ValidFrom: vf, ValidTo: vt, Confidence: conf, Status: status, Speaker: f.Speaker, Origin: "agent",
		Features: feats, RunID: pp.runID, Doubts: doubts, Evidence: []knowledge.Span{datedEvidence(dx, f, vf, vt)}}
	if p.Kind == "data" {
		in.Value = pl.literalOf()
	}
	pp.later(func(ctx context.Context) error { return pp.write(ctx, dx, f, in) })
	return nil
}

// write sends the fact to the knowledge domain and books what happened to it.
func (pp *population) write(ctx context.Context, dx *DocExtraction, f *RawFact, in knowledge.FactIn) error {
	ws := knowledge.WriteStats{}
	if dx.Period.Set() {
		src := dx.about()
		in.Source = &src
	}
	id, err := pp.k.WriteFact(ctx, in, ws)
	if err != nil {
		return err
	}
	for _, k := range written {
		if ws[k] != 0 {
			pp.inc(k, ws[k])
		}
	}
	switch {
	case ws["rule_blocked"] > 0:
		return nil
	case ws["support_added"] > 0:
		return pp.supported(ctx, id, ws["committed"] > 0)
	}
	return pp.booked(ctx, dx, f, id, in.Confidence)
}

// supported books more support for a fact already there: its score is recomputed from its features, a flag a
// confident fact no longer needs is lifted, and a waiting fact the support made live counts as committed.
func (pp *population) supported(ctx context.Context, id string, madeLive bool) error {
	pp.inc("support_added", 1)
	if madeLive {
		pp.inc("committed", 1)
		pp.inc("queued", -1)
	}
	a, err := pp.k.Store().Get(ctx, knowledge.Assertions, id)
	if err != nil || a == nil || store.Str(a, "origin") != "agent" {
		return err
	}
	feats := store.Map(a, "features")
	conf := pp.cal.Score(feats)
	upd := store.Row{}
	if conf != store.Float(a, "confidence") {
		upd["confidence"] = conf
	}
	if !madeLive && store.Str(a, "status") == "committed" && fbool(feats, "flagged", false) &&
		conf >= pp.p.CommitThreshold {
		feats["flagged"] = false
		upd["features"] = feats
		if err := pp.k.Review().SupersedeOpen(ctx, id); err != nil {
			return err
		}
		pp.inc("flagged", -1)
	}
	if len(upd) == 0 {
		return nil
	}
	_, err = pp.k.Store().Update(ctx, knowledge.Assertions, expr.Eq("id", id), "", upd)
	return err
}

// booked opens the review items a new fact earns: a flag when its score is low, an audit sample when it went
// live on its own.
func (pp *population) booked(ctx context.Context, dx *DocExtraction, f *RawFact, id string, conf float64) error {
	a, err := pp.k.Store().Get(ctx, knowledge.Assertions, id)
	if err != nil || a == nil || store.Str(a, "status") != "committed" {
		return err
	}
	pp.inc("committed", 1)
	payload := map[string]any{"quote": f.Quote, "doc_id": dx.DocID}
	if fbool(store.Map(a, "features"), "flagged", false) {
		pp.inc("flagged", 1)
		payload["available"] = true
		_, err := pp.k.Review().AddItem(ctx, knowledge.Item{Kind: "assertion", TargetID: id, Status: "open",
			Confidence: conf, Priority: basic.Round(1-math.Abs(conf-0.5), 3), Payload: payload})
		return err
	}
	rate := pp.p.AuditRateCold
	if pp.cal.W != nil {
		rate = pp.p.AuditRate
	}
	if !audited(id, rate) {
		return nil
	}
	_, err = pp.k.Review().AddItem(ctx, knowledge.Item{Kind: "audit", TargetID: id, Status: "open", Confidence: conf,
		Priority: 0.2, Payload: payload})
	return err
}

// audited tells whether a fact falls in the audit sample: its id's hash decides, so the sample is stable.
func audited(id string, rate float64) bool {
	h := sha256.Sum256([]byte(id))
	n := new(big.Int).SetBytes(h[:])
	m := new(big.Int).Mod(n, big.NewInt(10000)).Int64()
	return float64(m) < rate*10000
}

// validTime is a fact's valid interval and who read it. A fact whose sentence says that it no longer holds always ends,
// also when the backend gave no date or only a start: on the day it stopped, else on the day of the source.
func (pp *population) validTime(dx *DocExtraction, f *RawFact, p *registry.PropertyDef) (string, string,
	map[string]any) {
	vf, vt, info := pp.readTime(dx, f, p)
	if !pp.p.Temporal || p.Range == "date" || f.Status != "asserted" || vt != "" {
		return vf, vt, info
	}
	cue, ended := f.Statement().Ended(f.Quote)
	if !ended {
		return vf, vt, info
	}
	start := ""
	if info["rule"] == "backend" {
		if knowledge.EndCue(f.TimePhrase) != "" {
			return "", vf, info
		}
		start = vf
	}
	pp.inc("time_ended_by_wording", 1)
	day := cmp.Or(dx.Date, store.Now()[:10])
	h := knowledge.ResolveFact(f.Quote, day, f.Statement())
	vf, vt = cmp.Or(h.ValidFrom, start), cmp.Or(h.ValidTo, day)
	if vf >= vt {
		vf = ""
	}
	return vf, vt, map[string]any{"rule": cmp.Or(h.Rule, "ended"),
		"phrase": cmp.Or(h.Phrase, cue)}
}

// readTime is a fact's valid interval as the backend or the rules read it. A date that is the fact's own value is
// never its valid time. A backend that reads time is believed both ways: when it gives an interval and when it says
// the text gives none. The rules read the quote when the backend reads no time. Without either the fact holds from the
// day of the source. The time source "rules" ignores the backend, and "both" also asks the rules when it found none.
func (pp *population) readTime(dx *DocExtraction, f *RawFact, p *registry.PropertyDef) (string, string,
	map[string]any) {
	day := dx.Date
	start := dx.about().Start()
	if !pp.p.Temporal || p.Range == "date" {
		return start, "", nil
	}
	src, read := pp.p.TimeSource, ""
	if src != "rules" {
		read = f.TimeRead
	}
	if read == "read" || (read == "" && src != "rules" && (f.ValidFrom != "" || f.ValidTo != "")) {
		return pp.backendTime(countedFrom(f, day), start)
	}
	if read == "none" && src != "both" {
		pp.inc("time_none_by_backend", 1)
		return start, "", nil
	}
	return pp.rulesTime(f, day, start)
}

// rulesTime is the valid interval the rules read in the quote. Words such as
// "last week" count from day, and a statement without a start holds from from. A denial starts on the stated day.
func (pp *population) rulesTime(f *RawFact, day, from string) (string, string, map[string]any) {
	h := knowledge.ResolveFact(f.Quote, day, f.Statement())
	if !h.Found() {
		return from, "", nil
	}
	pp.inc("time_from_rules", 1)
	info := map[string]any{"rule": h.Rule, "phrase": h.Phrase}
	if f.Status != "asserted" {
		start, end := h.ValidFrom, h.ValidTo
		if h.Ended {
			start, end = h.ValidTo, ""
		}
		return cmp.Or(start, h.ValidFrom, from), end, info
	}
	vf := h.ValidFrom
	if vf == "" && !h.Ended {
		vf = from
	}
	if vf != "" && h.ValidTo != "" && vf >= h.ValidTo {
		vf = ""
	}
	return vf, h.ValidTo, info
}

// countedFrom is a fact with its time counted again by rules, where the words that give it are only a time such as
// "last week": every reading then has the same days for them, and Ask writes the same days beside the passage. A fact
// with both a start and an end keeps what was read.
func countedFrom(f *RawFact, day string) *RawFact {
	first := knowledge.SpokenStart(f.TimePhrase, day)
	if first == "" || (f.ValidFrom == "") == (f.ValidTo == "") {
		return f
	}
	g := *f
	if g.ValidFrom != "" {
		g.ValidFrom = first
	} else {
		g.ValidTo = first
	}
	return &g
}

// backendTime is the valid interval the backend read. A denial starts on the stated day and has no end of its own.
func (pp *population) backendTime(f *RawFact, from string) (string, string, map[string]any) {
	pp.inc("time_from_backend", 1)
	rule := "backend"
	if f.ValidTo != "" && f.Status == "asserted" {
		rule = "backend+until"
	}
	info := map[string]any{"rule": rule}
	if f.TimePhrase != "" {
		info["phrase"] = f.TimePhrase
	}
	if f.Status != "asserted" {
		return cmp.Or(f.ValidFrom, f.ValidTo, from), "", info
	}
	vf := f.ValidFrom
	if vf == "" && f.ValidTo == "" {
		vf = from
	}
	return vf, f.ValidTo, info
}

// datedValue is the value of an attribute with a time said in words, such as "last Friday", as the date it was.
func datedValue(kind, value, date string) string {
	switch kind {
	case "date":
		return knowledge.DateValue(value, date)
	case "", "string":
		return knowledge.TextValue(value, date)
	}
	return value
}
