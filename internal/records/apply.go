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
func (s *Service) apply(ctx context.Context, st *store.Store, until time.Time) (bool, error) {
	ks, err := allKinds(ctx, st)
	if err != nil {
		return false, err
	}
	for _, k := range ks {
		if k, err = s.ready(ctx, st, k); err != nil {
			return false, err
		}
		if k == nil {
			continue
		}
		for {
			if !until.IsZero() && time.Now().After(until) {
				return true, nil
			}
			n := 0
			err := st.Exclusive(ctx, lock, func(ctx context.Context) error {
				n, err = s.applySome(ctx, st, k)
				return err
			})
			if err != nil {
				return false, err
			}
			if n == 0 {
				break
			}
		}
	}
	return false, nil
}

// ready brings the rules of a kind up to date with its records and gives them their places in the ontology. It returns
// nil when they cannot be applied, and notes why.
func (s *Service) ready(ctx context.Context, st *store.Store, k *kind) (*kind, error) {
	n, err := st.Count(ctx, rows, expr.Eq("kind_id", k.id))
	if err != nil || n == 0 {
		return nil, err
	}
	was := k.version
	if err := k.again(ctx, st, n); err != nil {
		return nil, err
	}
	if !k.active {
		return k, k.keep(ctx, st, was)
	}
	todo, err := st.Count(ctx, rows, k.outdated())
	if err != nil || todo == 0 {
		return nil, errors.Join(err, k.keep(ctx, st, was))
	}
	for i := range k.rules {
		if k.rules[i].Thing() {
			k.rules[i].Link = linkName(k.rules[i].Field)
		}
	}
	spec, err := s.Graph.Words(ctx, Spec{Name: k.name, Class: k.class, Rules: k.rules, Author: k.author})
	var no *refused
	if errors.As(err, &no) {
		k.note = no.msg
		return nil, k.keep(ctx, st, was)
	}
	if err != nil {
		return nil, err
	}
	k.class, k.rules, k.note = spec.Class, spec.Rules, ""
	if spec.Out {
		k.note = "The class of this kind was taken out of the ontology. Bring it back or give the kind another name."
		return nil, k.keep(ctx, st, was)
	}
	return k, k.keep(ctx, st, was)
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
// another in time.
func (s *Service) applySome(ctx context.Context, st *store.Store, k *kind) (int, error) {
	some, err := st.Rows(ctx, rows, store.Query{Where: k.outdated(),
		Order: []expr.Order{expr.Asc("date"), expr.Asc("id")}, Limit: atOnce})
	if err != nil || len(some) == 0 {
		return 0, err
	}
	ids := make([]string, len(some))
	for i, r := range some {
		ids[i] = store.Str(r, "id")
	}
	ds, err := s.Docs.List(ctx, documents.Query{IDs: ids, Body: true})
	if err != nil {
		return 0, err
	}
	by := map[string]documents.Document{}
	for _, d := range ds {
		by[d.ID] = d
	}
	for _, r := range some {
		if err := s.write(ctx, st, k, r, by); err != nil {
			return 0, err
		}
	}
	return len(some), nil
}

// write writes one record to the graph and notes what came of it. The row of a document that is gone goes too.
func (s *Service) write(ctx context.Context, st *store.Store, k *kind, r store.Row,
	by map[string]documents.Document) error {
	id := store.Str(r, "id")
	d, ok := by[id]
	if !ok {
		_, err := st.Delete(ctx, rows, expr.Eq("id", id))
		return err
	}
	e := Entry{Doc: d, Older: store.Str(r, "older"), Changed: store.Str(r, "changed"), Kind: k.id,
		Wrote: rawOf(r["wrote"])}
	if k.active {
		repeated, err := k.repeated(ctx, st, r)
		if err != nil {
			return err
		}
		k.fill(&e, repeated)
		e.Claimed = func(ctx context.Context, entity string) (bool, error) {
			n, err := st.Count(ctx, rows, expr.And(expr.Eq("entity_id", entity), expr.Ne("id", id)))
			return n > 0, err
		}
	}
	entity, wrote, err := s.Graph.Write(ctx, e)
	if err != nil {
		return err
	}
	vals := store.Row{"applied": k.appliedOf(), "entity_id": nullable(entity), "wrote": nil, "older": nil,
		"changed": nil}
	if len(wrote) > 0 {
		var v any
		convert(wrote, &v)
		vals["wrote"] = v
	}
	_, err = st.Update(ctx, rows, expr.Eq("id", id), "", vals)
	return err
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
	paths := map[string][]string{} // of the things, by rule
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
