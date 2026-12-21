// People's decisions on slots (accept, reject, no_match, reset), the bulk accept of strong suggestions, and the
// lookup of one standard term.

package align

import (
	"context"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry"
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

// checkDecision validates the element, vocabulary and relation, and reads the slot's rows.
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
		return nil, nil, &KeyError{Key: d.ElementID}
	}
	if _, ok := reg.ByID[d.Vocab]; !ok {
		return nil, nil, &ValueError{Msg: "unknown vocabulary " + pyRepr(d.Vocab)}
	}
	if d.Relation != "" && !contains(Relations, d.Relation) {
		return nil, nil, &ValueError{Msg: "relation must be one of " + strings.Join(Relations, ", ")}
	}
	kind, label, _ := elementInfo(el)
	dc := &decideCtx{d: d, kind: kind, label: label, rows: map[string]store.Row{},
		slot:  expr.And(expr.Eq("element_id", d.ElementID), expr.Eq("vocab", d.Vocab)),
		stamp: store.Row{"decided_by": d.By, "decided_at": store.Now()}}
	rows, err := a.St.Rows(ctx, Alignments, store.Query{Where: dc.slot})
	if err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		dc.rows[store.Str(r, "term")] = r
	}
	return dc, reg, nil
}

// elementStatus is the status of a class or property.
func elementStatus(el registry.Element) string {
	if c, ok := el.(*registry.ClassDef); ok {
		return c.Status
	}
	return el.(*registry.PropertyDef).Status
}

// Decide applies a decision: accept and reject name a term; no_match is about the slot; reset takes back the
// decision on the slot, or on one term when a term is given. Accepting a term returns any other accepted term
// of the slot to the matcher, so a slot holds at most one.
func (a *Aligner) Decide(ctx context.Context, d Decision) (*Decided, error) {
	dc, reg, err := a.checkDecision(ctx, d)
	if err != nil {
		return nil, err
	}
	var out *Decided
	actx := a.St.Acting(ctx, "human", d.By, "alignment: "+d.Action, true)
	err = a.St.InTx(actx, func(ctx context.Context) error {
		var err error
		switch d.Action {
		case "reset":
			out, err = a.reset(ctx, dc)
		case "no_match":
			out, err = a.noMatch(ctx, dc)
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
	for k, v := range dc.stamp {
		r[k] = v
	}
	for k, v := range vals {
		r[k] = v
	}
	return r
}

// update changes rows of the slot matching more conditions.
func (a *Aligner) update(ctx context.Context, where expr.Expr, vals store.Row) error {
	_, err := a.St.Update(ctx, Alignments, where, "", vals)
	return err
}

// reset takes back a decision on one term, or the accepted mapping or the no-equivalent of the slot.
func (a *Aligner) reset(ctx context.Context, dc *decideCtx) (*Decided, error) {
	if dc.d.Term != "" {
		row, ok := dc.rows[dc.d.Term]
		if !ok {
			return nil, &KeyError{Key: dc.d.Term}
		}
		id := expr.Eq("id", store.Str(row, "id"))
		var err error
		if store.Str(row, "origin") == "human" {
			_, err = a.St.Delete(ctx, Alignments, id)
		} else {
			err = a.update(ctx, id, undecided)
		}
		return &Decided{State: "reset", Term: dc.d.Term}, err
	}
	if _, err := a.St.Delete(ctx, Alignments, expr.And(dc.slot, expr.Eq("status", "no_match"))); err != nil {
		return nil, err
	}
	_, err := a.St.Delete(ctx, Alignments, expr.And(dc.slot, expr.Eq("origin", "human"),
		expr.Eq("status", "accepted")))
	if err != nil {
		return nil, err
	}
	return &Decided{State: "reset"}, a.update(ctx, expr.And(dc.slot, expr.Eq("status", "accepted")), undecided)
}

// noMatch records that the vocabulary has nothing for the element.
func (a *Aligner) noMatch(ctx context.Context, dc *decideCtx) (*Decided, error) {
	if err := a.update(ctx, expr.And(dc.slot, expr.Eq("status", "accepted")), undecided); err != nil {
		return nil, err
	}
	if _, ok := dc.rows[NoTerm]; !ok {
		_, err := a.St.Insert(ctx, Alignments, dc.row(store.Row{"term": NoTerm, "relation": "", "confidence": 1.0,
			"signals": map[string]any{}, "status": "no_match"}))
		if err != nil {
			return nil, err
		}
	}
	return &Decided{State: "no_match"}, nil
}

// orStr is Python's `a or b` on strings.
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
		return nil, &ValueError{Msg: pyRepr(d.Term) + " is not a term of " + d.Vocab}
	}
	if t.Kind != dc.kind {
		return nil, &ValueError{Msg: t.ID + " is a " + t.Kind + "; " + dc.label + " is a " + dc.kind}
	}
	row, ok := dc.rows[d.Term]
	switch d.Action {
	case "reject":
		return &Decided{State: "rejected", Term: d.Term}, a.reject(ctx, dc, row, ok)
	case "accept":
	default:
		return nil, &ValueError{Msg: "action must be accept, reject, no_match or reset"}
	}
	if _, err := a.St.Delete(ctx, Alignments, expr.And(dc.slot, expr.Eq("status", "no_match"))); err != nil {
		return nil, err
	}
	err := a.update(ctx, expr.And(dc.slot, expr.Eq("status", "accepted"), expr.Ne("term", d.Term)), undecided)
	if err != nil {
		return nil, err
	}
	rel := orStr(d.Relation, "closeMatch")
	if !ok {
		_, err = a.St.Insert(ctx, Alignments, dc.row(store.Row{"term": d.Term, "relation": rel, "confidence": 1.0,
			"signals": map[string]any{"why": []any{"chosen by a person"}}, "status": "accepted"}))
		return &Decided{State: "accepted", Term: d.Term, Relation: rel}, err
	}
	rel = orStr(d.Relation, orStr(store.Str(row, "relation"), "closeMatch"))
	vals := store.Row{"status": "accepted", "relation": orStr(d.Relation, store.Str(row, "relation")),
		"note": noteOr(d.Note, row)}
	for k, v := range dc.stamp {
		vals[k] = v
	}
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
		_, err := a.St.Insert(ctx, Alignments, dc.row(store.Row{"term": dc.d.Term,
			"relation": orStr(dc.d.Relation, "closeMatch"), "confidence": 0.0, "signals": map[string]any{},
			"status": "rejected"}))
		return err
	}
	vals := store.Row{"status": "rejected", "note": noteOr(dc.d.Note, row)}
	for k, v := range dc.stamp {
		vals[k] = v
	}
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

// BulkAccept accepts the suggestion of every undecided slot whose confidence is at least minConfidence,
// optionally only in one vocabulary or for one kind of element.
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
			if _, err := a.Decide(ctx, Decision{ElementID: id, Vocab: vid, Action: "accept",
				Term: s.Suggestion.Term, By: by}); err != nil {
				return nil, err
			}
			out.Items = append(out.Items, BulkItem{Element: id, Term: s.Suggestion.Term})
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
	family := setOf(append(voc.Ancestors(t.ID, 40), t.ID))
	var own []*Term
	inherited, children := 0, 0
	for _, p := range voc.List() {
		if p.Kind == "property" && contains(p.Domains, t.ID) {
			own = append(own, p)
		}
		if p.Kind == "property" && meets(family, p.Domains) {
			inherited++
		}
		if p.Kind == "class" && contains(p.Parents, t.ID) {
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
		return nil, &KeyError{Key: id}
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
