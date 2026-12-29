// Applying the rules of the kinds. A record is written again whenever its kind has another version than the one it was
// written with, and writing it brings the graph in line: a rule that is gone takes its facts along.

package records

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	// atOnce is how many records are written before others get a turn.
	atOnce = 25
	// mostItems is how many items of one list of a record go to the graph.
	mostItems = 100
)

// apply writes the records whose kind changed since they were written. It tells whether some are left at the deadline.
// Records that point to one that came later are written once more, so a second turn may be needed.
func (s *Service) apply(ctx context.Context, st *store.Store, until time.Time) (bool, error) {
	ks, err := s.current(ctx, st)
	if err != nil {
		return false, err
	}
	for more := true; more; {
		more = false
		for _, k := range ordered(ks) {
			left, touched, err := s.applyKind(ctx, st, k, ks, until)
			if err != nil || left {
				return left, err
			}
			more = more || touched
		}
	}
	return false, nil
}

// current reads the kinds and brings the rules that argus proposed up to date with the records.
func (s *Service) current(ctx context.Context, st *store.Store) ([]*kind, error) {
	ks, err := allKinds(ctx, st)
	if err != nil {
		return nil, err
	}
	for _, k := range ks {
		n, err := st.Count(ctx, rows, expr.Eq("kind_id", k.id))
		if err != nil {
			return nil, err
		}
		was, learned := k.version, k.learned
		if err := k.again(ctx, st, n); err != nil {
			return nil, err
		}
		if k.learned == learned {
			continue
		}
		if err := k.keep(ctx, st, was); err != nil {
			return nil, err
		}
	}
	return ks, s.refer(ctx, st, ks)
}

// applyKind writes the records of a kind that are outdated. It tells whether some are left at the deadline, and
// whether records that point to them have to be written again.
func (s *Service) applyKind(ctx context.Context, st *store.Store, k *kind, ks []*kind, until time.Time) (left,
	touched bool, err error) {
	ok, err := s.ready(ctx, st, k, ks)
	for err == nil && ok {
		if !until.IsZero() && time.Now().After(until) {
			return true, touched, nil
		}
		n, t := 0, false
		err = st.Exclusive(ctx, lock, func(ctx context.Context) error {
			var err error
			n, t, err = s.applySome(ctx, st, k, ks)
			return err
		})
		touched, ok = touched || t, n > 0
	}
	return false, touched, err
}

// ready gives the rules of a kind their places in the ontology. It is false when there is nothing to apply or when
// they cannot be applied, and notes why.
func (s *Service) ready(ctx context.Context, st *store.Store, k *kind, ks []*kind) (bool, error) {
	was := k.version
	if !k.active {
		return true, nil
	}
	todo, err := st.Count(ctx, rows, k.outdated())
	if err != nil || todo == 0 {
		return false, err
	}
	k.lead(ks)
	for i := range k.rules {
		if k.rules[i].Thing() {
			k.rules[i].Link = linkName(k.rules[i].Field)
		}
	}
	spec, err := s.Graph.Words(ctx, Spec{Name: k.name, Class: k.class, Rules: k.rules, Author: k.author})
	var no *refused
	if errors.As(err, &no) {
		k.note = no.msg
		return false, k.keep(ctx, st, was)
	}
	if err != nil {
		return false, err
	}
	k.class, k.rules, k.note = spec.Class, spec.Rules, ""
	if spec.Out {
		k.note = "The class of this kind was taken out of the ontology. Bring it back or give the kind another name."
		return false, k.keep(ctx, st, was)
	}
	return true, k.keep(ctx, st, was)
}

// keep saves a kind unless somebody changed it since it had a version, whose change then counts.
func (k *kind) keep(ctx context.Context, st *store.Store, version int64) error {
	return st.Exclusive(ctx, lock, func(ctx context.Context) error {
		now, err := st.Get(ctx, kinds, k.id)
		if err != nil || now == nil || store.Int(now, "version") != version {
			return err
		}
		return k.save(ctx, st)
	})
}

// outdated are the records of the kind that the rules are yet to be applied to. Of an inactive one only those count
// that are in the graph.
func (k *kind) outdated() expr.Expr {
	if !k.active {
		return expr.And(expr.Eq("kind_id", k.id), expr.NotNull("entity_id"))
	}
	return expr.And(expr.Eq("kind_id", k.id), expr.Ne("applied", k.appliedOf()))
}

// applySome writes some records of a kind, those that happened first before the others, so that values follow one
// another in time. It tells how many, and whether others that point to them have to be written again.
func (s *Service) applySome(ctx context.Context, st *store.Store, k *kind, ks []*kind) (int, bool, error) {
	some, err := st.Rows(ctx, rows, store.Query{Where: k.outdated(),
		Order: []expr.Order{expr.Asc("date"), expr.Asc("id")}, Limit: atOnce})
	if err != nil || len(some) == 0 {
		return 0, false, err
	}
	ids := make([]string, len(some))
	for i, r := range some {
		ids[i] = store.Str(r, "id")
	}
	ds, err := s.Docs.List(ctx, documents.Query{IDs: ids, Body: true})
	if err != nil {
		return 0, false, err
	}
	by := map[string]documents.Document{}
	for _, d := range ds {
		by[d.ID] = d
	}
	var moved []store.Row
	for _, r := range some {
		entity, err := s.write(ctx, st, k, r, by)
		if err != nil {
			return 0, false, err
		}
		if entity != store.Str(r, "entity_id") {
			moved = append(moved, r)
		}
	}
	touched, err := touch(ctx, st, ks, moved)
	return len(some), touched, err
}

// write writes one record to the graph, notes what came of it and returns its entity. The row of a document that is
// gone goes too.
func (s *Service) write(ctx context.Context, st *store.Store, k *kind, r store.Row,
	by map[string]documents.Document) (string, error) {
	id := store.Str(r, "id")
	d, ok := by[id]
	if !ok {
		_, err := st.Delete(ctx, rows, expr.Eq("id", id))
		return "", err
	}
	e := Entry{Doc: d, Older: store.Str(r, "older"), Changed: store.Str(r, "changed"), Kind: k.id,
		Wrote: rawOf(r["wrote"])}
	if k.active {
		repeated, err := k.repeated(ctx, st, r)
		if err != nil {
			return "", err
		}
		k.fill(&e, repeated)
		if err := s.find(ctx, st, &e); err != nil {
			return "", err
		}
		e.Claimed = func(ctx context.Context, entity string) (bool, error) {
			n, err := st.Count(ctx, rows, expr.And(expr.Eq("entity_id", entity), expr.Ne("id", id)))
			return n > 0, err
		}
	}
	entity, wrote, err := s.Graph.Write(ctx, e)
	if err != nil {
		return "", err
	}
	vals := store.Row{"applied": k.appliedOf(), "entity_id": nullable(entity), "wrote": nil, "older": nil,
		"changed": nil}
	if len(wrote) > 0 {
		var v any
		convert(wrote, &v)
		vals["wrote"] = v
	}
	if _, err = st.Update(ctx, rows, expr.Eq("id", id), "", vals); err != nil {
		return "", err
	}
	report(e, k.active)
	return entity, nil
}

// repeated tells whether other records of the kind are called the same.
func (k *kind) repeated(ctx context.Context, st *store.Store, r store.Row) (bool, error) {
	names := textsOf(store.Map(r, "fields")[k.nameField])
	if k.nameField == "" || len(names) == 0 {
		return false, nil
	}
	n, err := st.Count(ctx, rows, expr.And(expr.Eq("kind_id", k.id),
		expr.Listed{Col: "fields", Name: k.nameField, Test: expr.Is, Vals: names[:1]}))
	return n > 1, err
}

// lineOf is a field with its place in the document.
func lineOf(body []rune, f record.Placed) Line {
	l := Line{Value: f.Value, Quote: string(body[f.Start:f.End]), Start: f.Start, End: f.End, ValueEnd: f.End}
	l.ValueAt = f.End - len([]rune(f.Value))
	return l
}

// fill gives an entry what the rules of the kind take from the record. repeated tells that others have its name.
func (k *kind) fill(e *Entry, repeated bool) {
	about, _ := record.Of(e.Doc.Meta)
	placed := record.Read(e.Doc.Body, about)
	body := []rune(e.Doc.Body)
	by := map[string][]record.Placed{}
	fields := make([]record.Field, len(placed))
	for i, f := range placed {
		key := record.Key(f.Path)
		if len(by[key]) < mostItems {
			by[key] = append(by[key], f)
		}
		fields[i] = f.Field
	}
	e.Class = k.class
	k.call(e, by[k.nameField], fields, body, repeated)
	paths := map[string][]string{}
	places := map[string][]int{}
	for _, r := range k.rules {
		if !r.Thing() || r.Out {
			continue
		}
		for _, f := range by[r.Field] {
			paths[r.Field] = append(paths[r.Field], f.Path)
			places[r.Field] = append(places[r.Field], len(e.Things))
			e.Things = append(e.Things, Named{Rule: r, Line: lineOf(body, f)})
		}
	}
	for _, r := range k.rules {
		if r.Thing() || r.Out {
			continue
		}
		for _, f := range by[r.Field] {
			at := -1
			if r.About != "" {
				i := beside(f.Path, paths[r.About])
				if i < 0 {
					continue
				}
				at = places[r.About][i]
			}
			e.Facts = append(e.Facts, Stated{Rule: r, Line: lineOf(body, f), About: at})
		}
	}
}

// beside finds the name of the thing that a field is about: the one in the same object, or the only one there is.
func beside(path string, names []string) int {
	for i, n := range names {
		if object := record.Parent(n); object != "" && strings.HasPrefix(path, object+".") {
			return i
		}
	}
	if len(names) == 1 {
		return 0
	}
	return -1
}

// call finds the names of the record: the value of its name field, or its title, with the id of the record behind it
// when others are called the same.
func (k *kind) call(e *Entry, named []record.Placed, fields []record.Field, body []rune, repeated bool) {
	name := e.Doc.Name()
	if len(named) > 0 {
		name = record.Title([]record.Field{{Path: "name", Value: named[0].Value}})
		e.At = lineOf(body, named[0])
	} else if len(fields) > 0 {
		end := len(body)
		if i := strings.IndexByte(e.Doc.Body, '\n'); i >= 0 {
			end = len([]rune(e.Doc.Body[:i]))
		}
		e.At = Line{Quote: string(body[:end]), End: end, ValueEnd: end}
	}
	id := record.ID(fields)
	if id == "" || id == name {
		id = e.Doc.SourceRef[strings.LastIndexAny(e.Doc.SourceRef, "#/")+1:]
	}
	e.Names = []string{name, name + " (" + id + ")"}
	if repeated {
		e.Names = e.Names[1:]
	}
}
