// Watches: what a person follows (an entity, a class, a property or a fact), narrowed to key details or picked
// properties and to some kinds of alert.

package alerts

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// WatchIn is a watch to make or replace.
type WatchIn struct {
	Kind       string
	ID         string
	Scope      string
	Properties []string
	Kinds      []string
}

// WatchPatch changes a watch, nil fields stay.
type WatchPatch struct {
	Scope      *string
	Properties *[]string
	Kinds      *[]string
}

// validScope tells whether a watch scope is known.
func validScope(s string) bool {
	return s == "all" || s == "key" || s == "custom"
}

// knownKinds keeps the alert kinds that exist.
func knownKinds(ks []string) []any {
	out := []any{}
	for _, k := range ks {
		if slices.Contains(Kinds, k) {
			out = append(out, k)
		}
	}
	return out
}

// anyStrings turns strings into a JSON array.
func anyStrings(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// describe is the label and link of a watch target.
func (a *Alerts) describe(ctx context.Context, kind, tid string, l *look) (string, string, error) {
	switch kind {
	case "class", "property":
		lab, ok := l.label(tid)
		if !ok {
			lab = tid
		}
		return lab, "#/ontology/" + tid, nil
	case "entity":
		if e := l.Resolve(tid); e != nil {
			return store.Str(e, "name"), "#/entities/" + store.Str(e, "id"), nil
		}
		return tid, "#/entities/" + tid, nil
	case "fact":
		f, err := a.fact(ctx, tid)
		if err != nil || f == nil {
			return "a fact", "#/item/fact/" + tid, err
		}
		shown := l.Fact(f)
		return fmt.Sprintf("%s, %s, %s", cmp.Or(shown.SubjectName(), "?"), shown.Property.Label,
			loose.Show(shown.Says())), "#/item/fact/" + tid, nil
	}
	return tid, "", nil
}

// target checks that a watch target exists and returns its label and link.
func (a *Alerts) target(ctx context.Context, kind, tid string, l *look) (string, string, error) {
	ok := false
	switch kind {
	case "class", "property":
		_, ok = l.label(tid)
	case "entity":
		_, ok = l.Entities[tid]
	case "fact":
		f, err := a.fact(ctx, tid)
		if err != nil {
			return "", "", err
		}
		ok = f != nil
	}
	if !ok {
		return "", "", fault.Missing(tid)
	}
	return a.describe(ctx, kind, tid, l)
}

// resolveEntity follows merges from an entity id, keeping the id when there is no entity.
func (l *look) resolveEntity(kind, tid string) string {
	if kind != "entity" {
		return tid
	}
	if e := l.Resolve(tid); e != nil {
		return store.Str(e, "id")
	}
	return tid
}

// watchedAs lists the ids a watch on a target may be kept under: its own and those of the entities merged into it.
func (l *look) watchedAs(kind, tid string) []string {
	ids := []string{tid}
	if kind != "entity" {
		return ids
	}
	for id := range l.Entities {
		if id != tid && l.resolveEntity(kind, id) == tid {
			ids = append(ids, id)
		}
	}
	return ids
}

// requireMember returns the name of the caller as the team has it, and refuses one who is not on the team.
func (a *Alerts) requireMember(ctx context.Context, actor string) (string, error) {
	m, err := memberOf(ctx, a.team, actor)
	if err != nil {
		return "", err
	}
	if m == nil {
		return "", fault.Forbidden("Choose who you are first: alerts are sent to a person on the team.")
	}
	return m.Name, nil
}

// Person is the name of a caller as the team has it, whatever case and spaces they wrote it with. Somebody who is not
// on the team keeps their own.
func (a *Alerts) Person(ctx context.Context, actor string) (string, error) {
	m, err := memberOf(ctx, a.team, actor)
	if err != nil || m == nil {
		return actor, err
	}
	return m.Name, nil
}

// watchOn is a person's watch on a target, nil when there is none. One on the target itself comes before one on an
// entity that was merged into it.
func (a *Alerts) watchOn(ctx context.Context, member, kind, tid string, l *look) (store.Row, error) {
	rows, err := a.st.Rows(ctx, Watches, store.Query{Where: expr.And(expr.Eq("member", member),
		expr.In("target_id", l.watchedAs(kind, tid)...)), Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	for _, w := range rows {
		if store.Str(w, "target_id") == tid {
			return w, nil
		}
	}
	return rows[0], nil
}

// Watch makes or replaces the caller's watch on a target and returns it with its label.
func (a *Alerts) Watch(ctx context.Context, actor string, in WatchIn) (store.Row, error) {
	name, err := a.requireMember(ctx, actor)
	if err != nil {
		return nil, err
	}
	return a.WatchFor(ctx, name, in)
}

// WatchFor is Watch for somebody who need not be on the team: whoever loads a sample may not have said yet who they
// are.
func (a *Alerts) WatchFor(ctx context.Context, actor string, in WatchIn) (store.Row, error) {
	if in.Scope == "" {
		in.Scope = "all"
	}
	if !slices.Contains([]string{"entity", "class", "property", "fact"}, in.Kind) || !validScope(in.Scope) {
		return nil, fault.Invalid("kind is entity, class, property or fact. scope is all, key or custom")
	}
	l, err := a.base(ctx)
	if err != nil {
		return nil, err
	}
	tid := l.resolveEntity(in.Kind, in.ID)
	label, link, err := a.target(ctx, in.Kind, tid, l)
	if err != nil {
		return nil, err
	}
	vals := store.Row{"scope": "all", "properties": []any{}, "kinds": knownKinds(in.Kinds)}
	if in.Kind == "entity" || in.Kind == "class" {
		vals["scope"] = in.Scope
	}
	if in.Scope == "custom" {
		vals["properties"] = anyStrings(in.Properties)
	}
	old, err := a.watchOn(ctx, actor, in.Kind, tid, l)
	if err != nil {
		return nil, err
	}
	vals["target_id"] = tid
	var wid string
	if old != nil {
		wid = store.Str(old, "id")
		_, err = a.st.Update(ctx, Watches, expr.Eq("id", wid), "", vals)
	} else {
		vals["member"], vals["target_kind"] = actor, in.Kind
		if wid, err = a.st.Insert(ctx, Watches, vals); err == nil {
			err = a.team.Event(ctx, "watch", actor, "started watching \u201c"+label+"\u201d", link, tid)
		}
	}
	if err != nil {
		return nil, err
	}
	w, err := a.st.Get(ctx, Watches, wid)
	if err != nil {
		return nil, err
	}
	w["label"] = label
	return w, nil
}

// mineWatch reads one of the caller's watches.
func (a *Alerts) mineWatch(ctx context.Context, actor, wid string) (store.Row, error) {
	w, err := a.st.Get(ctx, Watches, wid)
	if err != nil {
		return nil, err
	}
	if w == nil || store.Str(w, "member") != actor {
		return nil, fault.Missing(wid)
	}
	return w, nil
}

// PatchWatch changes the scope, properties or kinds of one of the caller's watches.
func (a *Alerts) PatchWatch(ctx context.Context, actor, wid string, p WatchPatch) (store.Row, error) {
	w, err := a.mineWatch(ctx, actor, wid)
	if err != nil {
		return nil, err
	}
	vals := store.Row{}
	scope := store.Str(w, "scope")
	if p.Scope != nil {
		if !validScope(*p.Scope) {
			return nil, fault.Invalid("scope is all, key or custom")
		}
		scope = *p.Scope
		vals["scope"] = scope
	}
	if p.Properties != nil {
		vals["properties"] = anyStrings(*p.Properties)
	}
	if scope != "custom" {
		vals["properties"] = []any{}
	}
	if p.Kinds != nil {
		vals["kinds"] = knownKinds(*p.Kinds)
	}
	if _, err := a.st.Update(ctx, Watches, expr.Eq("id", wid), "", vals); err != nil {
		return nil, err
	}
	return a.st.Get(ctx, Watches, wid)
}

// Unwatch removes one of the caller's watches.
func (a *Alerts) Unwatch(ctx context.Context, actor, wid string) error {
	if _, err := a.mineWatch(ctx, actor, wid); err != nil {
		return err
	}
	_, err := a.st.Delete(ctx, Watches, expr.Eq("id", wid))
	return err
}

// MyWatches lists the caller's watches, newest first, each with its label, link, the entity's class, the picked
// properties' labels and how many alerts it raised.
func (a *Alerts) MyWatches(ctx context.Context, actor string) ([]store.Row, error) {
	l, err := a.base(ctx)
	if err != nil {
		return nil, err
	}
	n, err := a.watchCounts(ctx, actor)
	if err != nil {
		return nil, err
	}
	rows, err := a.st.Rows(ctx, Watches, store.Query{Where: expr.Eq("member", actor),
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	for _, w := range rows {
		kind, tid := store.Str(w, "target_kind"), store.Str(w, "target_id")
		label, link, err := a.target(ctx, kind, tid, l)
		if err != nil {
			label, link = "(no longer exists)", "#/alerts"
		}
		hint := ""
		if kind == "entity" {
			if e := l.Entities[tid]; e != nil {
				if c, ok := l.o.Class(store.Str(e, "class_id")); ok {
					hint = c.Label
				}
			}
		}
		props := []any{}
		for _, p := range store.Strings(w, "properties") {
			if pr, ok := l.o.Property(p); ok {
				props = append(props, pr.Label)
			}
		}
		w["label"], w["link"], w["hint"], w["property_labels"] = label, link, hint, props
		w["alerts"] = n[store.Str(w, "id")]
	}
	return rows, nil
}

// watchCounts counts the caller's alerts per watch that raised them.
func (a *Alerts) watchCounts(ctx context.Context, actor string) (map[string]int, error) {
	rows, err := a.st.Rows(ctx, alertRows, store.Query{Where: expr.Eq("member", actor), Cols: []string{"why"}})
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, r := range rows {
		for _, w := range store.List(r, "why") {
			if m, ok := w.(map[string]any); ok && strOf(m, "watch_id") != "" {
				n[strOf(m, "watch_id")]++
			}
		}
	}
	return n, nil
}

// KeyProperty is a property a watch on an entity or class can be narrowed to.
type KeyProperty struct {
	ID    string
	Label string
	Key   bool
	Facts int
}

// Watching is who watches a target.
type Watching struct {
	Watch      store.Row
	Others     []string
	Properties []KeyProperty
	Member     bool
}

// Watching says whether the caller watches a target, who else does and which properties a watch on it can be
// narrowed to.
func (a *Alerts) Watching(ctx context.Context, actor, kind, tid string) (Watching, error) {
	l, err := a.base(ctx)
	if err != nil {
		return Watching{}, err
	}
	tid = l.resolveEntity(kind, tid)
	rows, err := a.st.Rows(ctx, Watches, store.Query{Where: expr.In("target_id", l.watchedAs(kind, tid)...),
		Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return Watching{}, err
	}
	out := Watching{Others: []string{}}
	for _, w := range rows {
		if m := store.Str(w, "member"); m != actor && !slices.Contains(out.Others, m) {
			out.Others = append(out.Others, m)
		}
	}
	if out.Watch, err = a.watchOn(ctx, actor, kind, tid, l); err != nil {
		return Watching{}, err
	}
	sort.Strings(out.Others)
	if kind == "entity" || kind == "class" {
		if out.Properties, err = a.keyProps(ctx, kind, tid, l); err != nil {
			return Watching{}, err
		}
	}
	m, err := memberOf(ctx, a.team, actor)
	out.Member = m != nil
	return out, err
}

// keyProps lists the accepted properties of the target's classes and the ones its facts use, key details first,
// then the most used, then by label.
func (a *Alerts) keyProps(ctx context.Context, kind, tid string, l *look) ([]KeyProperty, error) {
	cid := ""
	if e := l.Entities[tid]; kind == "entity" && e != nil {
		cid = store.Str(e, "class_id")
	} else if kind == "class" {
		cid = tid
	}
	path := l.classPath(cid)
	used := map[string]int{}
	if kind == "entity" {
		facts, err := a.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
			expr.Eq("subject_id", tid), expr.In("status", "committed", "superseded")), Cols: []string{"property_id"}})
		if err != nil {
			return nil, err
		}
		for _, f := range facts {
			used[store.Str(f, "property_id")]++
		}
	}
	out := []KeyProperty{}
	for _, p := range l.o.Properties() {
		if p.Status == "accepted" && (slices.Contains(path, p.Domain) || used[p.ID] > 0) {
			out = append(out, KeyProperty{ID: p.ID, Label: p.Label, Key: p.Cardinality == "one", Facts: used[p.ID]})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.Key != y.Key {
			return x.Key
		}
		if x.Facts != y.Facts {
			return x.Facts > y.Facts
		}
		return x.Label < y.Label
	})
	return out, nil
}
