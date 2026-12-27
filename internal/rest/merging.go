// Merging two classes or two properties on the merge screen: which ones may be one, the two side by side with what a
// merge would move and what could go wrong, the merges made so far, and the pairs that people keep apart. The merge
// itself is an op of POST /ontology/ops, and taking it back is the revert of its change set.

package rest

import (
	"cmp"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// mergingRoutes registers the routes of the merge screen.
func (g *API) mergingRoutes() {
	g.handle("GET /ui/ontology/duplicates", access.OntologyRead, g.schemaDuplicates)
	g.handle("GET /ui/ontology/merge", access.OntologyRead, g.mergePreview)
	g.handle("POST /ui/ontology/keep-apart", access.OntologyEdit, g.undoable(g.keepApart))
}

// named is a class or property by id and label.
type named struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// madeMerge is a merge that still stands. Changes counts the changes made with it, which an undo takes back too.
type madeMerge struct {
	named
	Kind      string `json:"kind"`
	Into      named  `json:"into"`
	By        string `json:"by"`
	ByPerson  bool   `json:"by_person"`
	At        string `json:"at"`
	ChangeSet string `json:"changeset_id"`
	Changes   int    `json:"changes"`
}

// schemaDuplicates answers GET /ui/ontology/duplicates: the pairs that may be one, only those of one element with of,
// and the merges that still stand, newest first.
func (g *API) schemaDuplicates(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	pairs, err := w.r.SchemaPairs(c.ctx)
	if err != nil {
		return nil, err
	}
	if of := c.q("of", ""); of != "" {
		pairs = slices.DeleteFunc(pairs, func(p review.SchemaPair) bool { return p.A.ID != of && p.B.ID != of })
	}
	made, err := w.madeMerges()
	if err != nil {
		return nil, err
	}
	return map[string]any{"pairs": pairs, "merged": made}, nil
}

// madeMerges lists the merges of classes and properties that still stand, newest first.
func (w *wb) madeMerges() ([]madeMerge, error) {
	rows, err := w.regRows(registry.OpLog, expr.Eq("layer", "tbox"), expr.Desc("seq"))
	if err != nil {
		return nil, err
	}
	with := map[string]int{}
	for _, r := range rows {
		with[store.Str(r, "changeset_id")]++
	}
	out, seen := []madeMerge{}, map[string]bool{}
	for _, r := range rows {
		op := store.Map(r, "op")
		src := loose.String(op["source"])
		if registry.Kind(op) != "merge" || seen[src] || mergedInto(w.o, src) == "" {
			continue
		}
		seen[src] = true
		into, cs := w.o.Resolve(src), store.Str(r, "changeset_id")
		out = append(out, madeMerge{named: w.named(src), Kind: elementKind(w.o.Get(src)), Into: w.named(into),
			By: store.Str(r, "author"), ByPerson: store.Str(r, "author_kind") == "human",
			At: store.Str(r, "created_at"), ChangeSet: cs, Changes: with[cs]})
	}
	return out, nil
}

// named is an element by id and label.
func (w *wb) named(id string) named {
	return named{ID: id, Label: w.label(id)}
}

// mergedInto is the element that one was merged into, empty for one that stands by itself.
func mergedInto(o *registry.Ontology, id string) string {
	switch el := o.Get(id).(type) {
	case *registry.ClassDef:
		return basic.Deref(el.MergedInto)
	case *registry.PropertyDef:
		return basic.Deref(el.MergedInto)
	}
	return ""
}

// elementKind says whether an element is a class or a property.
func elementKind(el registry.Element) string {
	if _, ok := el.(*registry.ClassDef); ok {
		return "class"
	}
	return "property"
}

// keepApart answers POST /ui/ontology/keep-apart: two elements are different, and nobody is asked about them again.
func (g *API) keepApart(c *call) (any, error) {
	if access.ByAgent(c.ctx) {
		return nil, status(http.StatusForbidden, "%s", access.OnlyPerson)
	}
	var body struct {
		A        string `json:"a"`
		B        string `json:"b"`
		Reviewer string `json:"reviewer"`
	}
	body.Reviewer = "reviewer"
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	a, b, err := w.twoOf(body.A, body.B)
	if err != nil {
		return nil, err
	}
	id, err := w.r.AddRule(c.ctx, "cannot_merge", map[string]any{"kind": elementKind(a), "a": elementLabel(a),
		"b": elementLabel(b), "a_id": body.A, "b_id": body.B}, body.Reviewer, "review")
	if err != nil {
		return nil, err
	}
	return map[string]any{"kept_apart": []string{body.A, body.B}, "rule_id": id}, nil
}

// twoOf looks up two different elements of one kind.
func (w *wb) twoOf(a, b string) (registry.Element, registry.Element, error) {
	x, y := w.o.Get(a), w.o.Get(b)
	if x == nil || y == nil {
		return nil, nil, notFoundErr(map[bool]string{true: a, false: b}[x == nil])
	}
	if a == b || reflect.TypeOf(x) != reflect.TypeOf(y) {
		return nil, nil, status(http.StatusBadRequest, "choose two different classes, or two different properties")
	}
	return x, y, nil
}

// mergeSide is one of the two elements, with what a person compares.
type mergeSide struct {
	named
	Definition  string      `json:"definition"`
	Aliases     []string    `json:"aliases"`
	Review      string      `json:"review"`
	Locked      bool        `json:"locked"`
	Status      string      `json:"status"`
	Uses        int         `json:"uses"`
	Examples    []string    `json:"examples"`
	Path        []named     `json:"path"`
	Children    []named     `json:"children"`
	Properties  []mergeProp `json:"properties"`
	Domain      string      `json:"domain"`
	Range       string      `json:"range"`
	Holds       string      `json:"holds"`
	Cardinality string      `json:"cardinality"`
}

// mergeProp is a property of a class on the merge screen, or a link that points at it.
type mergeProp struct {
	named
	Range    string `json:"range"`
	Facts    int    `json:"facts"`
	Incoming bool   `json:"incoming"`
}

// sharedProp is a property of the source that the target has too, so that the two can be merged along.
type sharedProp struct {
	Source mergeProp `json:"source"`
	Target mergeProp `json:"target"`
	Note   string    `json:"note"`
}

// mergeView is the two sides, and what merging source into target does. Problem says why it cannot be done.
type mergeView struct {
	Kind      string       `json:"kind"`
	Source    mergeSide    `json:"source"`
	Target    mergeSide    `json:"target"`
	Moves     int          `json:"moves"`
	SameNames []string     `json:"same_names"`
	Repeats   int          `json:"repeats"`
	Clashes   int          `json:"clashes"`
	Shared    []sharedProp `json:"shared"`
	Warnings  []string     `json:"warnings"`
	Problem   string       `json:"problem"`
}

// mergePreview answers GET /ui/ontology/merge: source and target side by side and what the merge would do.
func (g *API) mergePreview(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	src, dst := c.q("source", ""), c.q("target", "")
	a, b, err := w.twoOf(src, dst)
	if err != nil {
		return nil, err
	}
	_, facts, err := w.uses()
	if err != nil {
		return nil, err
	}
	out := &mergeView{Kind: elementKind(a), SameNames: []string{}, Shared: []sharedProp{}, Warnings: []string{}}
	if s, ok := a.(*registry.ClassDef); ok {
		w.compareClasses(out, s, b.(*registry.ClassDef), facts)
	} else if err := w.compareProperties(out, a.(*registry.PropertyDef), b.(*registry.PropertyDef)); err != nil {
		return nil, err
	}
	for _, s := range []mergeSide{out.Source, out.Target} {
		if s.Status != "accepted" {
			out.Problem = "“" + s.Label + "” is retired."
		}
	}
	out.Moves = out.Source.Uses
	return out, nil
}

// tag is the review tag of an element that has none of its own when nobody looked at it.
func (w *wb) tag(id, origin string) string {
	return reviewOf(map[string]any{"id": id, "origin": origin}, w.c.Tags)
}

// compareClasses fills the view of two classes.
func (w *wb) compareClasses(v *mergeView, src, dst *registry.ClassDef, facts map[string]int) {
	v.Source, v.Target = w.classSide(src, facts), w.classSide(dst, facts)
	v.Shared = append(v.Shared, w.sharedProps(src, dst, facts)...)
	names := map[string]bool{}
	for _, e := range w.membersOf(dst.ID) {
		names[textutil.EntityKey(store.Str(e, "name"))] = true
	}
	for _, e := range w.membersOf(src.ID) {
		if n := store.Str(e, "name"); names[textutil.EntityKey(n)] {
			v.SameNames = append(v.SameNames, n)
		}
	}
	switch {
	case w.o.IsA(src.ID, dst.ID):
		v.Warnings = append(v.Warnings, fmt.Sprintf("“%s” is a kind of “%s”. After the merge nothing tells its "+
			"entities from the others any more.", src.Label, dst.Label))
	case w.o.IsA(dst.ID, src.ID):
		v.Warnings = append(v.Warnings, fmt.Sprintf("“%s” is a kind of “%s”. The narrower one stays, and every “%s” "+
			"becomes one. Swap them to keep the wider one.", dst.Label, src.Label, src.Label))
	}
	if slices.Contains(src.DisjointWith, dst.ID) || slices.Contains(dst.DisjointWith, src.ID) {
		v.Warnings = append(v.Warnings, "The ontology says that nothing can be both. The merge drops that statement.")
	}
}

// membersOf lists the active entities filed right under a class.
func (w *wb) membersOf(class string) []store.Row {
	var out []store.Row
	for _, e := range w.ents {
		if store.Str(e, "status") == "active" && store.Str(e, "class_id") == class {
			out = append(out, e)
		}
	}
	return out
}

// classSide shows a class.
func (w *wb) classSide(c *registry.ClassDef, facts map[string]int) mergeSide {
	s := mergeSide{named: named{c.ID, c.Label}, Definition: c.Definition, Aliases: list0(c.Aliases),
		Review: w.tag(c.ID, c.Origin), Locked: c.Locked, Status: c.Status, Examples: []string{}, Path: []named{},
		Children: []named{}, Properties: []mergeProp{}}
	for _, a := range slices.Backward(w.o.Ancestors(c.ID)) {
		s.Path = append(s.Path, w.named(a))
	}
	for _, ch := range w.o.Children(c.ID) {
		s.Children = append(s.Children, w.named(ch))
	}
	for _, p := range w.o.ActiveProperties("") {
		if concerns(p, c.ID) {
			s.Properties = append(s.Properties, w.mergeProp(p, p.Domain != c.ID, facts))
		}
	}
	members := w.membersOf(c.ID)
	s.Uses = len(members)
	for _, e := range page(members, 0, 5) {
		s.Examples = append(s.Examples, store.Str(e, "name"))
	}
	return s
}

// list0 is a list that is never nil.
func list0(xs []string) []string {
	return append([]string{}, xs...)
}

// mergeProp shows a property. An incoming one is named with the class it comes from.
func (w *wb) mergeProp(p *registry.PropertyDef, incoming bool, facts map[string]int) mergeProp {
	other := p.Range
	if incoming {
		other = p.Domain
	}
	return mergeProp{named: named{p.ID, p.Label}, Range: w.label(other), Facts: facts[p.ID], Incoming: incoming}
}

// sharedProps finds the properties of src that dst has too once the two are one: of the same name, on the same side.
func (w *wb) sharedProps(src, dst *registry.ClassDef, facts map[string]int) []sharedProp {
	at := func(id string) string {
		if id == src.ID {
			return dst.ID
		}
		return id
	}
	var out []sharedProp
	taken := map[string]bool{}
	for _, p := range w.o.ActiveProperties("") {
		if !concerns(p, src.ID) {
			continue
		}
		others := w.o.ActiveProperties(p.Kind)
		i := slices.IndexFunc(others, func(q *registry.PropertyDef) bool {
			return !concerns(q, src.ID) && !taken[q.ID] && w.o.IsA(at(p.Domain), q.Domain) && sameWord(p, q)
		})
		if i < 0 {
			continue
		}
		q, r, in := others[i], at(p.Range), p.Domain != src.ID
		s := sharedProp{Source: w.mergeProp(p, in, facts), Target: w.mergeProp(q, in, facts)}
		if p.Kind == "data" && r != q.Range || p.Kind == "object" && !w.o.IsA(r, q.Range) {
			s.Note = fmt.Sprintf("One points to %s, the other to %s.", w.label(p.Range), w.label(q.Range))
		}
		taken[q.ID] = true
		out = append(out, s)
	}
	return out
}

// concerns tells whether a property belongs to a class or links to it.
func concerns(p *registry.PropertyDef, class string) bool {
	return p.Domain == class || p.Kind == "object" && p.Range == class
}

// sameWord tells whether two properties share a name.
func sameWord(p, q *registry.PropertyDef) bool {
	names := map[string]bool{}
	for _, n := range append([]string{p.Label}, p.Aliases...) {
		names[textutil.NormLabel(n)] = true
	}
	return slices.ContainsFunc(append([]string{q.Label}, q.Aliases...),
		func(n string) bool { return names[textutil.NormLabel(n)] })
}

// compareProperties fills the view of two properties: what they say twice, where they disagree, and what does not fit.
func (w *wb) compareProperties(v *mergeView, src, dst *registry.PropertyDef) error {
	rows, err := w.rows(knowledge.Assertions, expr.And(expr.In("property_id", src.ID, dst.ID),
		expr.In("status", "committed", "pending")), expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return err
	}
	facts, err := w.cited(rows)
	if err != nil {
		return err
	}
	v.Source, v.Target = w.propertySide(src, facts), w.propertySide(dst, facts)
	if src.Kind != dst.Kind {
		v.Problem = "One is a link to another entity and the other holds a plain value. They cannot be one."
		return nil
	}
	v.Repeats, v.Clashes = meeting(facts, src.ID, dst)
	v.Warnings = append(v.Warnings, w.misfits(src, dst)...)
	return nil
}

// propertySide shows a property.
func (w *wb) propertySide(p *registry.PropertyDef, facts []factview.Cited) mergeSide {
	s := mergeSide{named: named{p.ID, p.Label}, Definition: p.Definition, Aliases: list0(p.Aliases),
		Review: w.tag(p.ID, p.Origin), Locked: p.Locked, Status: p.Status, Examples: []string{}, Path: []named{},
		Children: []named{}, Properties: []mergeProp{}, Domain: w.label(p.Domain), Range: w.label(p.Range),
		Holds: p.Kind, Cardinality: p.Cardinality}
	for _, f := range facts {
		if f.Property.ID != p.ID {
			continue
		}
		if s.Uses++; s.Uses <= 4 && f.Subject != nil {
			s.Examples = append(s.Examples, f.Subject.Name+": "+valueText(f))
		}
	}
	return s
}

// valueText is what a fact says about its subject.
func valueText(f factview.Cited) string {
	if f.Object != nil {
		return f.Object.Name
	}
	return loose.Show(f.Value)
}

// meeting counts the facts of src that dst states already, and the subjects that end up with several values where dst
// takes one.
func meeting(facts []factview.Cited, src string, dst *registry.PropertyDef) (repeats, clashes int) {
	has := map[string]map[string]bool{}
	for _, f := range facts {
		if f.Property.ID == dst.ID && f.Subject != nil {
			if has[f.Subject.ID] == nil {
				has[f.Subject.ID] = map[string]bool{}
			}
			has[f.Subject.ID][strings.ToLower(valueText(f))] = true
		}
	}
	two := map[string]bool{}
	for _, f := range facts {
		if f.Property.ID != src || f.Subject == nil || has[f.Subject.ID] == nil {
			continue
		}
		if has[f.Subject.ID][strings.ToLower(valueText(f))] {
			repeats++
		} else if dst.Cardinality == "one" {
			two[f.Subject.ID] = true
		}
	}
	return repeats, len(two)
}

// misfits says where the facts of src do not fit what dst belongs to and points to.
func (w *wb) misfits(src, dst *registry.PropertyDef) []string {
	var out []string
	if !w.o.IsA(src.Domain, dst.Domain) {
		out = append(out, fmt.Sprintf("“%s” belongs to %s and “%s” to %s. The facts move, but %s will not fit the "+
			"property until you change what it belongs to.", src.Label, w.label(src.Domain), dst.Label,
			w.label(dst.Domain), w.label(src.Domain)))
	}
	if src.Kind == "object" && !w.o.IsA(src.Range, dst.Range) {
		out = append(out, fmt.Sprintf("“%s” points to %s and “%s” to %s.", src.Label, w.label(src.Range), dst.Label,
			w.label(dst.Range)))
	}
	if src.Kind == "data" && src.Range != dst.Range {
		out = append(out, fmt.Sprintf("The values of “%s” are of type %s, those of “%s” of type %s. "+
			"They stay as they were written.", src.Label, src.Range, dst.Label, dst.Range))
	}
	return out
}

// putBack moves the entities and facts of undone merges back to the class or property they came from. was is the
// ontology before the undo. Those that somebody moved elsewhere since stay there.
func (g *API) putBack(c *call, was *registry.Ontology, reviewer string) (*migration, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	rows, err := w.regRows(registry.OpLog, expr.Eq("layer", "tbox"), expr.Desc("seq"))
	if err != nil {
		return nil, err
	}
	made := map[string]store.Row{}
	for _, r := range rows {
		op := store.Map(r, "op")
		src := loose.String(op["source"])
		if registry.Kind(op) != "merge" || made[src] != nil {
			continue
		}
		if mergedInto(was, src) != "" && mergedInto(w.o, src) == "" {
			made[src] = r
		}
	}
	undone := make([]string, 0, len(made))
	for id := range made {
		undone = append(undone, id)
	}
	slices.SortFunc(undone, func(a, b string) int {
		return cmp.Compare(store.Int(made[a], "seq"), store.Int(made[b], "seq"))
	})
	out := &migration{}
	for _, id := range undone {
		if err := w.putBackOne(id, was.Resolve(id), store.Str(made[id], "created_at"), reviewer, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// putBackOne moves back what was filed under one element when it was merged at a time.
func (w *wb) putBackOne(id, into, at, reviewer string, out *migration) error {
	t, col, n := knowledge.Assertions, "property_id", &out.Repointed
	if _, ok := w.o.Classes[id]; ok {
		t, col, n = knowledge.Entities, "class_id", &out.Retyped
	}
	st := w.k.Store()
	then, err := st.Snapshot(w.ctx, t.Name, "", at, false)
	if err != nil {
		return err
	}
	seen, ids := map[string]bool{}, []any{}
	for _, v := range then {
		if k := store.Str(v, "id"); store.Str(store.Map(v, "data"), col) == id && !seen[k] {
			seen[k] = true
			ids = append(ids, k)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	ctx := st.Acting(w.ctx, "human", reviewer, "undo merge", false)
	moved, err := st.Update(ctx, t, expr.And(expr.In("id", ids...), expr.Eq(col, into)), "", store.Row{col: id})
	*n += moved
	return err
}
