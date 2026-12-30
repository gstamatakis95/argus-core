// The Aligner: mappings from the learned ontology to standard vocabularies, suggested by the matcher and decided by
// people.
//
// One row of alignments is one candidate: (learned element, standard term) with a relation, a confidence and the
// evidence behind it. For each element and vocabulary (a slot) the rows are ranked. A person can accept one,
// reject any, pick a different term by hand, or declare that the vocabulary has no equivalent. Nothing a person
// decided is touched when the matcher runs again, and a slot holds at most one accepted term. Rows are written
// through the store, so every suggestion and every decision has both time axes.

package align

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables()...)
}

// alignments is the table of candidates and decisions. A term has one row in a slot. Postgres also holds a slot to one
// accepted term, elsewhere the locks of Decide do.
var alignments = &store.Table{Name: "alignments", Columns: store.Cols(
	"id", store.Text, "element_id", store.Text, "element_kind", store.Text, "vocab", store.Text, "term", store.Text,
	"relation", store.Text, "confidence", store.Real, "signals", store.JSON, "status", store.Text,
	"origin", store.Text, "decided_by", store.Text, "decided_at", store.Stamp, "note", store.Text,
	"created_at", store.Stamp), Unique: [][]string{{"element_id", "vocab", "term"}},
	Past: []string{"element_id"}}

// Tables lists the tables to open a kit store with.
func Tables() []*store.Table {
	return []*store.Table{alignments}
}

// Schema is the align domain's Postgres schema.
const Schema = "align"

// noTerm is the term of a no_match row: a person said this vocabulary has nothing for the element.
const noTerm = "-"

// relationHelp says what each relation means.
var relationHelp = map[string]string{"exactMatch": "the same thing", "closeMatch": "nearly the same thing",
	"broadMatch": "ours is a narrower kind of it", "narrowMatch": "ours is a broader kind of it",
	"relatedMatch": "related, not the same"}

// Ontologies gives the current ontology of the context's scope and view (the registry domain implements it).
type Ontologies interface {
	Ontology(ctx context.Context) (*registry.Ontology, error)
}

// Tags gives the review tags of classes and properties (the review domain implements it).
type Tags interface {
	ReviewTags(ctx context.Context) (map[string]registry.ReviewTag, error)
}

// RegistryOntologies reads the ontology from the registry's store, bound to the context's scope.
type RegistryOntologies struct {
	St *store.Store
}

// Ontology returns the latest ontology as of the context's view.
func (r RegistryOntologies) Ontology(ctx context.Context) (*registry.Ontology, error) {
	sc, ok := scope.From(ctx)
	if !ok {
		sc = r.St.Scope()
	}
	st, err := r.St.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	return registry.NewStore(st).Ontology(ctx, "")
}

// staticOntology serves one fixed ontology (tests, and a process with no registry).
type staticOntology struct {
	O *registry.Ontology
}

// Ontology returns the fixed ontology.
func (s staticOntology) Ontology(context.Context) (*registry.Ontology, error) {
	return s.O, nil
}

// Aligner is the alignment domain over one scope's store.
type Aligner struct {
	St   *store.Store
	Onto Ontologies
	Tags Tags
}

// KeyError is an unknown element, term or decision, the API answers 404 with "not found: <repr>".
type KeyError struct {
	Key string
}

// Error is the message the API gives.
func (e *KeyError) Error() string {
	return "not found: " + loose.Quote(e.Key)
}

// ValueError is a request the domain refuses, the API answers 400 with its message.
type ValueError struct {
	Msg string
}

// Error is the message.
func (e *ValueError) Error() string {
	return e.Msg
}

// For returns the aligner bound to another scope.
func (a *Aligner) For(ctx context.Context, sc scope.Scope) (*Aligner, error) {
	st, err := a.St.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	return &Aligner{St: st, Onto: a.Onto, Tags: a.Tags}, nil
}

// State is what the last matching run recorded.
type State struct {
	At              string            `json:"at"`
	OntologyVersion string            `json:"ontology_version"`
	Embedder        string            `json:"embedder"`
	Suggestions     int               `json:"suggestions"`
	Elements        []string          `json:"elements,omitempty"`
	Vocabularies    map[string]string `json:"vocabularies"`
}

// decidedTerms returns, per (element, vocabulary), the terms people decided on.
func (a *Aligner) decidedTerms(ctx context.Context) (map[[2]string]map[string]bool, error) {
	rows, err := a.St.Rows(ctx, alignments, store.Query{Where: expr.Ne("status", "suggested")})
	if err != nil {
		return nil, err
	}
	out := map[[2]string]map[string]bool{}
	for _, r := range rows {
		k := [2]string{store.Str(r, "element_id"), store.Str(r, "vocab")}
		if out[k] == nil {
			out[k] = map[string]bool{}
		}
		out[k][store.Str(r, "term")] = true
	}
	return out, nil
}

// suggestionRow is the row of one candidate the matcher put up.
func suggestionRow(eid, kind, vid string, c *candidate) store.Row {
	sig := map[string]any{}
	for _, k := range c.Signals.Keys {
		sig[k] = basic.Round(c.Signals.Vals[k], 3)
	}
	why := []any{}
	for _, w := range c.Why {
		why = append(why, w)
	}
	sig["why"] = why
	return store.Row{"element_id": eid, "element_kind": kind, "vocab": vid, "term": c.Term.ID,
		"relation": c.Relation, "confidence": basic.Round(c.Confidence, 4), "signals": sig, "status": "suggested",
		"origin": "agent"}
}

// Refresh runs the matcher over the current ontology and replaces the undecided suggestions with its output. The
// embedder comes from the namespace's align.embedder setting.
func (a *Aligner) Refresh(ctx context.Context, by string) (_ *State, err error) {
	ctx, done := telemetry.Work(ctx, "align", "match")
	defer func() { done(err) }()
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	ix, err := GetIndex(kset.Effective(ctx).GetAlign().GetEmbedder())
	if err != nil {
		return nil, &ValueError{Msg: err.Error()}
	}
	res := newMatcher(o, ix, nil, 5).Run()
	var rows []store.Row
	ids := make([]string, 0, len(res))
	for _, el := range elements(o) {
		kind, _, eid := elementInfo(el)
		ids = append(ids, eid)
		for _, vid := range res[eid].Order {
			for _, c := range res[eid].Get(vid) {
				if c.Confidence >= 0.08 {
					rows = append(rows, suggestionRow(eid, kind, vid, c))
				}
			}
		}
	}
	actx := a.St.Acting(ctx, "agent", by, "alignment: suggestions refreshed", true)
	err = a.St.InTx(actx, func(ctx context.Context) (err error) {
		rows, err = a.suggest(ctx, rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(ids)
	st := &State{At: store.Now(), OntologyVersion: o.VersionString(), Embedder: ix.Embedder.Name,
		Suggestions: len(rows), Elements: ids, Vocabularies: map[string]string{}}
	for _, v := range ix.Vocabs.List() {
		st.Vocabularies[v.ID] = v.Version
	}
	if err := a.St.KVSet(ctx, "align.state", toAny(st)); err != nil {
		return nil, err
	}
	st.Elements = nil
	return st, nil
}

// suggest replaces the undecided suggestions by new ones, without the terms people decided on, and returns those it
// wrote. No decision is made while it runs.
func (a *Aligner) suggest(ctx context.Context, rows []store.Row) ([]store.Row, error) {
	if err := a.lock(ctx, lockSlots, false); err != nil {
		return nil, err
	}
	decided, err := a.decidedTerms(ctx)
	if err != nil {
		return nil, err
	}
	fresh := make([]store.Row, 0, len(rows))
	for _, r := range rows {
		if !decided[[2]string{store.Str(r, "element_id"), store.Str(r, "vocab")}][store.Str(r, "term")] {
			fresh = append(fresh, r)
		}
	}
	if _, err := a.St.Delete(ctx, alignments, expr.Eq("status", "suggested")); err != nil {
		return nil, err
	}
	return fresh, a.St.InsertMany(ctx, alignments, fresh)
}

// toAny turns a value into plain JSON values.
func toAny(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

// State returns what the last matching run recorded, nil before the first.
func (a *Aligner) State(ctx context.Context) (*State, error) {
	v, err := a.St.KVGet(ctx, "align.state", nil)
	if err != nil || v == nil {
		return nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var st State
	return &st, json.Unmarshal(b, &st)
}

// SlotTerm is one row of a slot with its term, as the API shows it.
type SlotTerm struct {
	Row        string         `json:"row"`
	Term       string         `json:"term"`
	IRI        string         `json:"iri"`
	Label      string         `json:"label"`
	Comment    string         `json:"comment"`
	Vocab      string         `json:"vocab"`
	Relation   string         `json:"relation"`
	Confidence float64        `json:"confidence"`
	Status     string         `json:"status"`
	Origin     string         `json:"origin"`
	Why        []string       `json:"why"`
	Signals    map[string]any `json:"signals"`
	DecidedBy  *string        `json:"decided_by"`
	DecidedAt  *string        `json:"decided_at"`
	Note       *string        `json:"note"`
}

// NoMatch is who said a vocabulary has nothing for an element, when, and their note.
type NoMatch struct {
	By   *string `json:"by"`
	At   *string `json:"at"`
	Note *string `json:"note"`
}

// Slot is one element and vocabulary: the accepted term, the no-equivalent decision or the ranked suggestions.
type Slot struct {
	State        string     `json:"state"`
	Accepted     *SlotTerm  `json:"accepted"`
	NoMatch      *NoMatch   `json:"no_match"`
	Suggestion   *SlotTerm  `json:"suggestion"`
	Alternatives []SlotTerm `json:"alternatives"`
	Rejected     []SlotTerm `json:"rejected"`
}

// Slots are the slots of one element, in vocabulary order.
type Slots struct {
	Order []string
	ByID  map[string]*Slot
}

// MarshalJSON writes the slots as an object in vocabulary order.
func (s Slots) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteString("{")
	for i, k := range s.Order {
		kb, _ := json.Marshal(k)
		vb, err := json.Marshal(s.ByID[k])
		if err != nil {
			return nil, err
		}
		if i > 0 {
			b.WriteString(",")
		}
		b.Write(kb)
		b.WriteString(":")
		b.Write(vb)
	}
	b.WriteString("}")
	return []byte(b.String()), nil
}

// optStr reads a nullable text column.
func optStr(r store.Row, k string) *string {
	if v, ok := r[k].(string); ok {
		return &v
	}
	return nil
}

// slotTerm joins a row with its standard term, nil when the term is unknown.
func slotTerm(reg *Registry, r store.Row) *SlotTerm {
	t := reg.Find(store.Str(r, "term"))
	if t == nil {
		return nil
	}
	sig := map[string]any{}
	maps.Copy(sig, store.Map(r, "signals"))
	why := []string{}
	if w, ok := sig["why"].([]any); ok {
		for _, x := range w {
			why = append(why, fmt.Sprint(x))
		}
	}
	delete(sig, "why")
	return &SlotTerm{Row: store.Str(r, "id"), Term: t.ID, IRI: t.IRI, Label: t.Label, Comment: t.Comment,
		Vocab: t.Vocab, Relation: store.Str(r, "relation"), Confidence: store.Float(r, "confidence"),
		Status: store.Str(r, "status"), Origin: store.Str(r, "origin"), Why: why, Signals: sig,
		DecidedBy: optStr(r, "decided_by"), DecidedAt: optStr(r, "decided_at"), Note: optStr(r, "note")}
}

// slotTerms joins rows with their terms, dropping unknown terms.
func slotTerms(reg *Registry, rows []store.Row) []SlotTerm {
	out := []SlotTerm{}
	for _, r := range rows {
		if t := slotTerm(reg, r); t != nil {
			out = append(out, *t)
		}
	}
	return out
}

// firstWith returns the first row with a status, nil when none has it.
func firstWith(rows []store.Row, status string) store.Row {
	for _, r := range rows {
		if store.Str(r, "status") == status {
			return r
		}
	}
	return nil
}

// withStatus returns the rows with a status.
func withStatus(rows []store.Row, status string) []store.Row {
	var out []store.Row
	for _, r := range rows {
		if store.Str(r, "status") == status {
			out = append(out, r)
		}
	}
	return out
}

// buildSlot ranks the rows of one slot and says what state it is in.
func buildSlot(reg *Registry, rows []store.Row) *Slot {
	acc, none := firstWith(rows, "accepted"), firstWith(rows, "no_match")
	sugg := withStatus(rows, "suggested")
	sort.SliceStable(sugg, func(i, j int) bool {
		return store.Float(sugg[i], "confidence") > store.Float(sugg[j], "confidence")
	})
	cands := slotTerms(reg, sugg)
	s := &Slot{Rejected: slotTerms(reg, withStatus(rows, "rejected")), Alternatives: cands}
	switch {
	case acc != nil:
		s.State = "accepted"
	case none != nil:
		s.State = "no_match"
	case len(cands) > 0 && cands[0].Confidence >= suggestAt:
		s.State = "suggested"
	case len(cands) > 0:
		s.State = "weak"
	default:
		s.State = "none"
	}
	if acc != nil {
		s.Accepted = slotTerm(reg, acc)
	}
	if none != nil {
		s.NoMatch = &NoMatch{By: optStr(none, "decided_by"), At: optStr(none, "decided_at"),
			Note: optStr(none, "note")}
	}
	if s.State == "suggested" || s.State == "weak" {
		s.Suggestion = &cands[0]
		s.Alternatives = cands[1:]
	}
	return s
}

// slots builds every slot of every active element.
func (a *Aligner) slots(ctx context.Context, o *registry.Ontology, reg *Registry) (map[string]*Slots, error) {
	rows, err := a.St.Rows(ctx, alignments, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	by := map[[2]string][]store.Row{}
	for _, r := range rows {
		k := [2]string{store.Str(r, "element_id"), store.Str(r, "vocab")}
		by[k] = append(by[k], r)
	}
	out := map[string]*Slots{}
	for _, el := range elements(o) {
		_, _, id := elementInfo(el)
		s := &Slots{ByID: map[string]*Slot{}}
		for _, vid := range reg.Order {
			s.Order = append(s.Order, vid)
			s.ByID[vid] = buildSlot(reg, by[[2]string{id, vid}])
		}
		out[id] = s
	}
	return out, nil
}

// ref names a class (or, for a data property's range, a datatype with no id).
type ref struct {
	ID    *string `json:"id"`
	Label string  `json:"label"`
}

// ElementView is what the screen shows of one class or property.
type ElementView struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Label      string   `json:"label"`
	Definition string   `json:"definition"`
	Aliases    []string `json:"aliases"`
	Locked     bool     `json:"locked"`
	Review     string   `json:"review"`
	Slots      *Slots   `json:"slots"`
	Unmatched  bool     `json:"unmatched"`
}

// classView is a class on the screen.
type classView struct {
	ElementView
	Parent *ref `json:"parent"`
	Depth  int  `json:"depth"`
}

// propertyView is a property on the screen.
type propertyView struct {
	ElementView
	Domain *ref   `json:"domain"`
	Range  *ref   `json:"range"`
	PKind  string `json:"pkind"`
}

// RelationView is one relation and what it means.
type RelationView struct {
	ID   string `json:"id"`
	Help string `json:"help"`
}

// View is the Standards screen: every element with its slots, and the counts per vocabulary and state.
type View struct {
	Vocabularies []VocabMeta               `json:"vocabularies"`
	Elements     []any                     `json:"elements"`
	Counts       map[string]map[string]int `json:"counts"`
	State        *State                    `json:"state"`
	Stale        int                       `json:"stale"`
	SuggestAt    float64                   `json:"suggest_at"`
	Relations    []RelationView            `json:"relations"`
}

// refOf names a class of the ontology, nil when it is not one.
func refOf(o *registry.Ontology, id string) *ref {
	c, ok := o.Classes[id]
	if !ok || id == "" {
		return nil
	}
	return &ref{ID: &c.ID, Label: c.Label}
}

// aliasesOf drops the inverse names (written ~name).
func aliasesOf(as []string) []string {
	out := []string{}
	for _, a := range as {
		if !strings.HasPrefix(a, "~") {
			out = append(out, a)
		}
	}
	return out
}

// elementView builds what the screen shows of one element.
func elementView(o *registry.Ontology, el registry.Element, tags map[string]registry.ReviewTag, slots *Slots,
	known map[string]bool) any {
	if c, ok := el.(*registry.ClassDef); ok {
		return classView{ElementView: ElementView{ID: c.ID, Kind: "class", Label: c.Label,
			Definition: definitionOf(c.Definition), Aliases: aliasesOf(c.Aliases), Locked: c.Locked,
			Review: registry.TagOf(c.ID, c.Origin, c.Status, tags), Slots: slots, Unmatched: !known[c.ID]},
			Parent: refOf(o, basic.Deref(c.Parent)), Depth: o.Depth(c.ID)}
	}
	p := el.(*registry.PropertyDef)
	rng := &ref{Label: p.Range}
	if r := refOf(o, p.Range); p.Kind == "object" && r != nil {
		rng = r
	}
	return propertyView{ElementView: ElementView{ID: p.ID, Kind: "property", Label: p.Label,
		Definition: definitionOf(p.Definition), Aliases: aliasesOf(p.Aliases), Locked: p.Locked,
		Review: registry.TagOf(p.ID, p.Origin, p.Status, tags), Slots: slots, Unmatched: !known[p.ID]},
		Domain: refOf(o, p.Domain), Range: rng, PKind: p.Kind}
}

// reviewTags reads the review tags when the review port is set.
func (a *Aligner) reviewTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	if a.Tags == nil {
		return map[string]registry.ReviewTag{}, nil
	}
	return a.Tags.ReviewTags(ctx)
}

// View returns every class and property with, per vocabulary, the accepted mapping or the ranked suggestions.
func (a *Aligner) View(ctx context.Context) (*View, error) {
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	tags, err := a.reviewTags(ctx)
	if err != nil {
		return nil, err
	}
	st, err := a.State(ctx)
	if err != nil {
		return nil, err
	}
	slots, err := a.slots(ctx, o, reg)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	if st != nil {
		known = basic.SetOf(st.Elements)
		st.Elements = nil
	}
	v := &View{Elements: []any{}, Counts: map[string]map[string]int{}, State: st, SuggestAt: suggestAt}
	for _, voc := range reg.List() {
		v.Vocabularies = append(v.Vocabularies, voc.Meta())
		v.Counts[voc.ID] = map[string]int{}
	}
	for _, el := range elements(o) {
		_, _, id := elementInfo(el)
		v.Elements = append(v.Elements, elementView(o, el, tags, slots[id], known))
		if !known[id] {
			v.Stale++
		}
		for _, vid := range reg.Order {
			v.Counts[vid][slots[id].ByID[vid].State]++
		}
	}
	for _, r := range relations {
		v.Relations = append(v.Relations, RelationView{ID: r, Help: relationHelp[r]})
	}
	return v, nil
}

// Mapping is one mapped (element, term) for the exports.
type Mapping struct {
	ElementID   string `json:"element_id"`
	ElementKind string `json:"element_kind"`
	SlotTerm
}

// Mappings returns one row per mapped (element, term) for export. With suggested, the candidate the matcher puts
// forward for a slot nobody decided is included too.
func (a *Aligner) Mappings(ctx context.Context, statuses ...string) ([]Mapping, error) {
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	slots, err := a.slots(ctx, o, reg)
	if err != nil {
		return nil, err
	}
	want := basic.SetOf(statuses)
	out := []Mapping{}
	for _, el := range elements(o) {
		kind, _, id := elementInfo(el)
		for _, vid := range slots[id].Order {
			s := slots[id].ByID[vid]
			var pick *SlotTerm
			if s.Accepted != nil && want["accepted"] {
				pick = s.Accepted
			}
			if pick == nil && want["suggested"] && s.State == "suggested" {
				pick = s.Suggestion
			}
			if pick != nil {
				out = append(out, Mapping{ElementID: id, ElementKind: kind, SlotTerm: *pick})
			}
		}
	}
	return out, nil
}
