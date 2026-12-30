// Texts as records. Documents with the same wording differ in a few places, and each place is a field once it has a
// name. Whoever finds such documents makes a kind of them with the form that tells how to read them (Make), and says
// which documents are of it whenever that changes (Keep). From there on they are records like any other: people see
// their fields, say which go to the graph, and the rules are applied to all of them. A kind that is made this way waits
// for a person to switch it on.

package records

import (
	"context"
	"slices"
	"time"
	"unicode/utf8"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/form"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// reads is a field of a record with its line in the document.
type reads struct {
	record.Field
	Line Line
}

// readAs reads the fields of a document: by a form when there is one, else those of a JSON record. ok is false when it
// can be read neither way.
func readAs(d documents.Document, by *form.Form) (out []reads, ok bool) {
	if by != nil {
		found, ok := by.Read(d.Body)
		for _, f := range found {
			out = append(out, reads{record.Field{Path: f.Name, Value: f.Text}, Line{Value: f.Text, Quote: f.Quote,
				Start: f.QuoteStart, End: f.QuoteEnd, ValueAt: f.Start, ValueEnd: f.End}})
		}
		return out, ok
	}
	about, ok := record.Of(d.Meta)
	if !ok {
		return nil, false
	}
	body := []rune(d.Body)
	for _, f := range record.Read(d.Body, about) {
		out = append(out, reads{f.Field, Line{Value: f.Value, Quote: string(body[f.Start:f.End]), Start: f.Start,
			End: f.End, ValueAt: f.End - utf8.RuneCountInString(f.Value), ValueEnd: f.End}})
	}
	return out, true
}

// reading reads documents that go into the table together.
type reading struct {
	into   *kind
	before map[string]store.Row // by source: the row of the same document with another text, or of an older revision
	forms  map[string]*kind     // the kinds with a form, by id
	// dropped are those that are being taken away.
	dropped map[string]bool
}

// prepare reads the rows of the texts before, and the kinds that have a form.
func (r *reading) prepare(ctx context.Context, st *store.Store, ds []documents.Document) error {
	refs := make([]string, len(ds))
	for i, d := range ds {
		refs[i] = d.SourceRef
	}
	got, err := st.Rows(ctx, rows, store.Query{Where: expr.In("source_ref", refs...)})
	if err != nil {
		return err
	}
	r.before, r.forms, r.dropped = map[string]store.Row{}, map[string]*kind{}, map[string]bool{}
	for _, x := range got {
		r.before[store.Str(x, "source_ref")] = x
	}
	with, err := st.Rows(ctx, kinds, store.Query{Where: expr.NotNull("form")})
	for _, x := range with {
		k := kindIn(x)
		if k.learned == dropped {
			r.dropped[k.id] = true
			continue
		}
		r.forms[k.id] = k
	}
	return err
}

// moves tells whether a record goes into another kind than it is of. It does when that one is being taken away.
func (r *reading) moves(have store.Row) bool {
	kind := store.Str(have, "kind_id")
	return r.into != nil && kind != "" && kind != r.into.id && r.dropped[kind]
}

// settled tells whether the row of a document is as it should be.
func (r *reading) settled(have store.Row, d documents.Document) bool {
	return have != nil && !r.moves(have) && store.Str(have, "stamp") == d.Stamp &&
		sameMoment(store.Str(have, "date"), since(d))
}

// row is the row of a document, nil for one that is no record. A text whose older revision was read by a form is read
// by the same one.
func (r *reading) row(d documents.Document, was store.Row) store.Row {
	k := r.into
	if _, ok := record.Of(d.Meta); ok {
		k = nil
	} else if known := r.forms[store.Str(was, "kind_id")]; k == nil && known != nil {
		k = known
	}
	var by *form.Form
	if k != nil {
		by = k.form
	}
	read, ok := readAs(d, by)
	if !ok {
		return nil
	}
	out := rowOf(d, read, was)
	if k != nil {
		out["kind_id"] = k.id
	}
	return out
}

// FormKind is a kind to make of texts with the same wording. A rule names a gap of the form. Without rules argus
// proposes them as it does for all records.
type FormKind struct {
	Name  string
	Form  form.Form
	Rules []Rule
}

// Make makes a kind of some documents that follow a form. It is not active, so nothing goes to the graph until a person
// switches it on. More documents come with Keep.
func (s *Service) Make(ctx context.Context, sc scope.Scope, m FormKind, docs []string, by *commonv1.Author) (string,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return "", err
	}
	k := &kind{form: &m.Form, version: 1, author: by}
	err = st.Exclusive(ctx, lock, func(ctx context.Context) error {
		ks, err := allKinds(ctx, st)
		if err != nil {
			return err
		}
		k.name = freeName([]string{m.Name}, ks)
		if err := k.save(ctx, st); err != nil {
			return err
		}
		if err := s.settle(ctx, st, docs[:min(len(docs), pageSize)], k); err != nil {
			return err
		}
		some, err := st.Rows(ctx, rows, store.Query{Where: expr.Eq("kind_id", k.id)})
		if err != nil {
			return err
		}
		view := look(some)
		if k.rules = view.known(m.Rules); len(k.rules) == 0 {
			k.rules = view.rules()
		}
		k.base = slices.Clone(k.rules)
		k.learned = int64(len(some))
		return k.save(ctx, st)
	})
	return k.id, err
}

// RuleFor is a rule for a field: it names a thing of a class, or it is a fact with a name about the record or about the
// thing that another field names.
func RuleFor(field string, isThing bool, called, about string) Rule {
	r := Rule{Field: field, Goes: fact, Name: called, About: about}
	if isThing {
		r.Goes, r.About = thing, ""
	}
	return r
}

// known are the rules for fields that the records have, with the datatypes of their values.
func (v *view) known(rs []Rule) []Rule {
	var out []Rule
	for _, r := range rs {
		f := v.fields[r.Field]
		if f == nil || taken(out, r.Field) {
			continue
		}
		if !r.Thing() {
			r.Range = f.datatype()
		}
		out = append(out, r)
	}
	return slices.DeleteFunc(out, func(r Rule) bool {
		return r.About != "" && !slices.ContainsFunc(out, func(o Rule) bool { return o.Thing() && o.Field == r.About })
	})
}

// Keep says which documents are of a kind with a form now. Those that are new are read, and those that left are
// forgotten with what they said in the graph. It costs one read of ids when nothing changed.
func (s *Service) Keep(ctx context.Context, sc scope.Scope, id string, docs []string) error {
	c, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	k, err := formKind(c, st, id)
	if err != nil || k == nil {
		return err
	}
	have, err := st.Distinct(c, rows, expr.Eq("kind_id", id), "id")
	if err != nil {
		return err
	}
	var ids []string
	for _, d := range docs {
		if !have[d] {
			ids = append(ids, d)
		}
		delete(have, d)
	}
	if len(ids)+len(have) == 0 {
		return nil
	}
	for some := range slices.Chunk(ids, pageSize) {
		if err := st.Exclusive(c, lock, func(c context.Context) error { return s.settle(c, st, some, k) }); err != nil {
			return err
		}
	}
	if err := s.forget(c, st, expr.Eq("kind_id", id), have); err != nil {
		return err
	}
	return s.soon(ctx, sc)
}

// formKind is a kind that has a form, nil when there is none with the id.
func formKind(ctx context.Context, st *store.Store, id string) (*kind, error) {
	r, err := st.Get(ctx, kinds, id)
	if err != nil || r == nil || kindIn(r).form == nil || store.Int(r, "learned") == dropped {
		return nil, err
	}
	return kindIn(r), nil
}

// forget deletes rows with what they said in the graph.
func (s *Service) forget(ctx context.Context, st *store.Store, of expr.Expr, ids map[any]bool) error {
	list := make([]string, 0, len(ids))
	for id := range ids {
		if x, ok := id.(string); ok {
			list = append(list, x)
		}
	}
	slices.Sort(list)
	for some := range slices.Chunk(list, atOnce) {
		err := st.Exclusive(ctx, lock, func(ctx context.Context) error {
			got, err := st.Rows(ctx, rows, store.Query{Where: expr.And(of, expr.In("id", some...))})
			if err != nil {
				return err
			}
			old := map[string]store.Row{}
			for _, r := range got {
				old[store.Str(r, "id")] = r
			}
			if err := s.replace(ctx, st, old, nil); err != nil {
				return err
			}
			return s.moved(ctx, st, old, nil)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// dropped stands in the place of how many records a kind was learned from while a job takes the kind away.
const dropped = -1

// Drop forgets a kind with a form, its records and what they said in the graph. People see it no more, and a job clears
// it away.
func (s *Service) Drop(ctx context.Context, sc scope.Scope, id string) error {
	c, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	n, err := st.Update(c, kinds, expr.And(expr.Eq("id", id), expr.NotNull("form")), "",
		store.Row{"learned": dropped, "active": false})
	if err != nil || n == 0 {
		return err
	}
	return s.soon(ctx, sc)
}

// clear takes away the kinds that were dropped. It tells whether some are left at the deadline.
func (s *Service) clear(ctx context.Context, st *store.Store, until time.Time) (bool, error) {
	gone, err := st.Rows(ctx, kinds, store.Query{Where: expr.Eq("learned", dropped)})
	if err != nil {
		return false, err
	}
	for _, k := range gone {
		of := expr.Eq("kind_id", store.Str(k, "id"))
		for {
			if !until.IsZero() && time.Now().After(until) {
				return true, nil
			}
			some, err := st.Rows(ctx, rows, store.Query{Where: of, Limit: pageSize, Cols: []string{"id"}})
			if err != nil {
				return false, err
			}
			if len(some) == 0 {
				break
			}
			ids := map[any]bool{}
			for _, r := range some {
				ids[r["id"]] = true
			}
			if err := s.forget(ctx, st, of, ids); err != nil {
				return false, err
			}
		}
		if _, err := st.Delete(ctx, kinds, expr.Eq("id", store.Str(k, "id"))); err != nil {
			return false, err
		}
	}
	return false, nil
}
