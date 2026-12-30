// People's decisions on slots (accept, reject, no_match, reset, note), the bulk accept of strong suggestions, and the
// lookup of one standard term.

package align

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Decision is one person's decision on a slot.
type Decision struct {
	ElementID string
	Vocab     string
	Action    string
	Term      string
	Relation  string
	By        string
	Note      string
}

// Decided is what a decision did.
type Decided struct {
	State    string `json:"state"`
	Term     string `json:"term,omitempty"`
	Relation string `json:"relation,omitempty"`
}

// decideCtx is a decision being written: the slot's filter and rows and the stamp of who decided when.
type decideCtx struct {
	d     Decision
	kind  string
	label string
	slot  expr.Expr
	rows  map[string]store.Row
	stamp store.Row
}

// undecided are the values that take a decision back.
var undecided = store.Row{"status": "suggested", "decided_by": nil, "decided_at": nil}

// checkDecision validates the element, vocabulary and relation.
func (a *Aligner) checkDecision(ctx context.Context, d Decision) (*decideCtx, *Registry, error) {
	o, err := a.Onto.Ontology(ctx)
	if err != nil {
		return nil, nil, err
	}
	reg, err := Vocabularies()
	if err != nil {
		return nil, nil, err
	}
	el := o.Get(d.ElementID)
	if el == nil || elementStatus(el) != "accepted" {
		return nil, nil, fault.Missing(d.ElementID)
	}
	if _, ok := reg.ByID[d.Vocab]; !ok {
		return nil, nil, fault.Invalid("%s", "unknown vocabulary "+loose.Quote(d.Vocab))
	}
	if d.Relation != "" && !slices.Contains(relations, d.Relation) {
		return nil, nil, fault.Invalid("%s", "relation must be one of "+strings.Join(relations, ", "))
	}
	kind, label, _ := elementInfo(el)
	dc := &decideCtx{d: d, kind: kind, label: label, rows: map[string]store.Row{},
		slot:  expr.And(expr.Eq("element_id", d.ElementID), expr.Eq("vocab", d.Vocab)),
		stamp: store.Row{"decided_by": d.By, "decided_at": store.Now()}}
	return dc, reg, nil
}

// lockSlots names the lock that every decision holds shared and a refresh holds alone, since a refresh writes all
// slots.
const lockSlots = "alignments"

// lock takes a named lock of the scope until the open transaction ends.
func (a *Aligner) lock(ctx context.Context, name string, shared bool) error {
	sc := a.St.Scope()
	return a.St.DB().InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		return tx.Lock(ctx, strings.Join([]string{Schema, a.St.DB().Schema(), sc.Key(), name}, "\x1f"), shared)
	})
}

// openSlot keeps other decisions on the slot and refreshes out until the transaction ends, then reads the slot's rows.
func (a *Aligner) openSlot(ctx context.Context, dc *decideCtx) error {
	if err := a.lock(ctx, lockSlots, true); err != nil {
		return err
	}
	if err := a.lock(ctx, lockSlots+"\x1f"+dc.d.ElementID+"\x1f"+dc.d.Vocab, false); err != nil {
		return err
	}
	rows, err := a.St.Rows(ctx, alignments, store.Query{Where: dc.slot})
	if err != nil {
		return err
	}
	for _, r := range rows {
		dc.rows[store.Str(r, "term")] = r
	}
	return nil
}

// elementStatus is the status of a class or property.
func elementStatus(el registry.Element) string {
	if c, ok := el.(*registry.ClassDef); ok {
		return c.Status
	}
	return el.(*registry.PropertyDef).Status
}

// Decide applies a decision: accept and reject name a term, no_match is about the slot, reset takes back the
// decision on the slot, or on one term when a term is given. Accepting a term returns any other accepted term
// of the slot to the matcher, or drops it when a person had picked it by hand, so a slot holds at most one. note
// rewrites the note of a decision and leaves the decision as it is.
func (a *Aligner) Decide(ctx context.Context, d Decision) (*Decided, error) {
	return a.decideWhen(ctx, d, nil)
}

// decideWhen is Decide for a slot that still is as the caller saw it. It decides nothing and returns nil when the
// check says no.
func (a *Aligner) decideWhen(ctx context.Context, d Decision, check func(*decideCtx) bool) (*Decided, error) {
	if access.ByAgent(ctx) {
		return nil, fault.Invalid("%s", access.OnlyPerson)
	}
	dc, reg, err := a.checkDecision(ctx, d)
	if err != nil {
		return nil, err
	}
	var out *Decided
	actx := a.St.Acting(ctx, "human", d.By, "alignment: "+d.Action, true)
	err = a.St.InTx(actx, func(ctx context.Context) error {
		err := a.openSlot(ctx, dc)
		if err != nil || (check != nil && !check(dc)) {
			return err
		}
		switch d.Action {
		case "reset":
			out, err = a.reset(ctx, dc)
		case "no_match":
			out, err = a.noMatch(ctx, dc)
		case "note":
			out, err = a.annotate(ctx, dc)
		default:
			out, err = a.decideTerm(ctx, dc, reg)
		}
		return err
	})
	return out, err
}

// row merges values into a new row of the decision's slot.
func (dc *decideCtx) row(vals store.Row) store.Row {
	r := store.Row{"element_id": dc.d.ElementID, "element_kind": dc.kind, "vocab": dc.d.Vocab, "origin": "human",
		"note": dc.d.Note}
	maps.Copy(r, dc.stamp)
	maps.Copy(r, vals)
	return r
}

// update changes rows of the slot matching more conditions.
func (a *Aligner) update(ctx context.Context, where expr.Expr, vals store.Row) error {
	_, err := a.St.Update(ctx, alignments, where, "", vals)
	return err
}

// reset takes back a decision on one term, or the accepted mapping or the no-equivalent of the slot.
func (a *Aligner) reset(ctx context.Context, dc *decideCtx) (*Decided, error) {
	if dc.d.Term != "" {
		row, ok := dc.rows[dc.d.Term]
		if !ok {
			return nil, fault.Missing(dc.d.Term)
		}
		id := expr.Eq("id", store.Str(row, "id"))
		var err error
		if store.Str(row, "origin") == "human" {
			_, err = a.St.Delete(ctx, alignments, id)
		} else {
			err = a.update(ctx, id, undecided)
		}
		return &Decided{State: "reset", Term: dc.d.Term}, err
	}
	if _, err := a.St.Delete(ctx, alignments, expr.And(dc.slot, expr.Eq("status", "no_match"))); err != nil {
		return nil, err
	}
	return &Decided{State: "reset"}, a.withdraw(ctx, dc.slot)
}

// withdraw takes back the accepted mappings among the rows. One that the matcher put up is a suggestion again. One that
// a person picked by hand goes away, since the matcher never suggested it.
func (a *Aligner) withdraw(ctx context.Context, where expr.Expr) error {
	accepted := expr.And(where, expr.Eq("status", "accepted"))
	if _, err := a.St.Delete(ctx, alignments, expr.And(accepted, expr.Eq("origin", "human"))); err != nil {
		return err
	}
	return a.update(ctx, accepted, undecided)
}

// noMatch records that the vocabulary has nothing for the element.
func (a *Aligner) noMatch(ctx context.Context, dc *decideCtx) (*Decided, error) {
	if err := a.withdraw(ctx, dc.slot); err != nil {
		return nil, err
	}
	if _, ok := dc.rows[noTerm]; !ok {
		_, err := a.St.Insert(ctx, alignments, dc.row(store.Row{"term": noTerm, "relation": "", "confidence": 1.0,
			"signals": map[string]any{}, "status": "no_match"}))
		if err != nil {
			return nil, err
		}
	}
	return &Decided{State: "no_match"}, nil
}

// annotate writes the note of the decision on a term, or on the slot when no term is given. An empty one takes it away.
func (a *Aligner) annotate(ctx context.Context, dc *decideCtx) (*Decided, error) {
	for term, row := range dc.rows {
		st := store.Str(row, "status")
		if dc.d.Term != "" && term != dc.d.Term || dc.d.Term == "" && st == "rejected" || st == "suggested" {
			continue
		}
		var note any
		if dc.d.Note != "" {
			note = dc.d.Note
		}
		out := &Decided{State: st, Relation: store.Str(row, "relation")}
		if term != noTerm {
			out.Term = term
		}
		return out, a.update(ctx, expr.Eq("id", store.Str(row, "id")), store.Row{"note": note})
	}
	return nil, fault.Invalid("%s", "nobody has decided this yet, and a note belongs to a decision")
}

// orStr is a text, or another when it is empty.
func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// decideTerm accepts or rejects one term of the slot.
func (a *Aligner) decideTerm(ctx context.Context, dc *decideCtx, reg *Registry) (*Decided, error) {
	d := dc.d
	t := reg.Find(d.Term)
	if t == nil || t.Vocab != d.Vocab {
		return nil, fault.Invalid("%s", loose.Quote(d.Term)+" is not a term of "+d.Vocab)
	}
	if t.Kind != dc.kind {
		return nil, fault.Invalid("%s", t.ID+" is a "+t.Kind+", "+dc.label+" is a "+dc.kind)
	}
	row, ok := dc.rows[d.Term]
	switch d.Action {
	case "reject":
		return &Decided{State: "rejected", Term: d.Term}, a.reject(ctx, dc, row, ok)
	case "accept":
	default:
		return nil, fault.Invalid("%s", "action must be accept, reject, no_match, reset or note")
	}
	if _, err := a.St.Delete(ctx, alignments, expr.And(dc.slot, expr.Eq("status", "no_match"))); err != nil {
		return nil, err
	}
	err := a.withdraw(ctx, expr.And(dc.slot, expr.Ne("term", d.Term)))
	if err != nil {
		return nil, err
	}
	rel := orStr(d.Relation, "closeMatch")
	if !ok {
		_, err = a.St.Insert(ctx, alignments, dc.row(store.Row{"term": d.Term, "relation": rel, "confidence": 1.0,
			"signals": map[string]any{"why": []any{"chosen by a person"}}, "status": "accepted"}))
		return &Decided{State: "accepted", Term: d.Term, Relation: rel}, err
	}
	rel = orStr(d.Relation, orStr(store.Str(row, "relation"), "closeMatch"))
	vals := store.Row{"status": "accepted", "relation": orStr(d.Relation, store.Str(row, "relation")),
		"note": noteOr(d.Note, row)}
	maps.Copy(vals, dc.stamp)
	return &Decided{State: "accepted", Term: d.Term, Relation: rel},
		a.update(ctx, expr.Eq("id", store.Str(row, "id")), vals)
}

// noteOr is the new note, else the row's own.
func noteOr(note string, row store.Row) any {
	if note != "" {
		return note
	}
	return row["note"]
}

// reject marks one term of the slot as wrong, inserting a row when the matcher never put it up.
func (a *Aligner) reject(ctx context.Context, dc *decideCtx, row store.Row, ok bool) error {
	if !ok {
		_, err := a.St.Insert(ctx, alignments, dc.row(store.Row{"term": dc.d.Term,
			"relation": orStr(dc.d.Relation, "closeMatch"), "confidence": 0.0, "signals": map[string]any{},
			"status": "rejected"}))
		return err
	}
	vals := store.Row{"status": "rejected", "note": noteOr(dc.d.Note, row)}
	maps.Copy(vals, dc.stamp)
	return a.update(ctx, expr.Eq("id", store.Str(row, "id")), vals)
}

// BulkItem is one slot a bulk accept decided.
type BulkItem struct {
	Element string `json:"element"`
	Term    string `json:"term"`
}

// Bulk is what a bulk accept did.
type Bulk struct {
	Accepted int        `json:"accepted"`
	Items    []BulkItem `json:"items"`
}

// stillSuggested tells whether nobody has decided on the slot or on the decision's term.
func stillSuggested(dc *decideCtx) bool {
	for _, r := range dc.rows {
		if s := store.Str(r, "status"); s == "accepted" || s == "no_match" {
			return false
		}
	}
	return store.Str(dc.rows[dc.d.Term], "status") == "suggested"
}

// BulkAccept accepts the suggestion of every undecided slot whose confidence is at least minConfidence,
// optionally only in one vocabulary or for one kind of element. A slot that a person decides meanwhile is left alone.
func (a *Aligner) BulkAccept(ctx context.Context, minConfidence float64, vocab, kind, by string) (*Bulk, error) {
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
	out := &Bulk{Items: []BulkItem{}}
	for _, el := range elements(o) {
		k, _, id := elementInfo(el)
		if kind != "" && (kind == "class") != (k == "class") {
			continue
		}
		for _, vid := range slots[id].Order {
			s := slots[id].ByID[vid]
			if s.State != "suggested" || s.Suggestion.Confidence < minConfidence || (vocab != "" && vid != vocab) {
				continue
			}
			done, err := a.decideWhen(ctx, Decision{ElementID: id, Vocab: vid, Action: "accept",
				Term: s.Suggestion.Term, By: by}, stillSuggested)
			if err != nil {
				return nil, err
			}
			if done != nil {
				out.Items = append(out.Items, BulkItem{Element: id, Term: s.Suggestion.Term})
			}
		}
	}
	out.Accepted = len(out.Items)
	return out, nil
}

// TermRef is a term by id and label.
type TermRef struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// TermDetail is one standard term with where it sits: its path, parents, and properties or domain and range.
type TermDetail struct {
	TermBrief
	Path                []TermRef  `json:"path"`
	Parents             []TermRef  `json:"parents"`
	VocabName           string     `json:"vocab_name"`
	Properties          *[]TermRef `json:"properties,omitempty"`
	MoreProperties      *int       `json:"more_properties,omitempty"`
	InheritedProperties *int       `json:"inherited_properties,omitempty"`
	Children            *int       `json:"children,omitempty"`
	Domains             *[]TermRef `json:"domains,omitempty"`
	Ranges              *[]TermRef `json:"ranges,omitempty"`
}

// refs names terms of a vocabulary, the local name when the vocabulary lacks one.
func refs(voc *Vocabulary, ids []string) []TermRef {
	out := []TermRef{}
	for _, i := range ids {
		lab := i[strings.Index(i, ":")+1:]
		if t, ok := voc.Terms[i]; ok {
			lab = t.Label
		}
		out = append(out, TermRef{ID: i, Label: lab})
	}
	return out
}

// classDetail adds a class's own properties, how many it inherits and how many classes sit under it.
func classDetail(voc *Vocabulary, t *Term, d *TermDetail) {
	family := basic.SetOf(append(voc.Ancestors(t.ID, 40), t.ID))
	var own []*Term
	inherited, children := 0, 0
	for _, p := range voc.List() {
		if p.Kind == "property" && slices.Contains(p.Domains, t.ID) {
			own = append(own, p)
		}
		if p.Kind == "property" && meets(family, p.Domains) {
			inherited++
		}
		if p.Kind == "class" && slices.Contains(p.Parents, t.ID) {
			children++
		}
	}
	sort.SliceStable(own, func(i, j int) bool { return own[i].Label < own[j].Label })
	props := []TermRef{}
	for i, p := range own {
		if i < 14 {
			props = append(props, TermRef{ID: p.ID, Label: p.Label})
		}
	}
	d.Properties = &props
	more, inh := max(0, len(own)-14), inherited-len(own)
	d.MoreProperties, d.InheritedProperties, d.Children = &more, &inh, &children
}

// TermInfo returns one standard term with where it sits.
func TermInfo(reg *Registry, id string) (*TermDetail, error) {
	t := reg.Find(id)
	if t == nil {
		return nil, fault.Missing(id)
	}
	voc := reg.ByID[t.Vocab]
	d := &TermDetail{TermBrief: t.Brief(), Path: refs(voc, voc.Path(t.ID)), Parents: refs(voc, t.Parents),
		VocabName: voc.Name}
	if t.Kind == "class" {
		classDetail(voc, t, d)
		return d, nil
	}
	dom, rng := refs(voc, t.Domains[:min(8, len(t.Domains))]), refs(voc, t.Ranges[:min(8, len(t.Ranges))])
	d.Domains, d.Ranges = &dom, &rng
	return d, nil
}
