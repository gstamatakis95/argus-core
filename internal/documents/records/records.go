// Package records is the records domain: documents with many fields, such as one big JSON object each. It keeps the
// fields of every record where they can be filtered, whatever they are and without any setup.
// Records with about the same fields are of one kind. For a kind argus proposes which fields name things and
// which are facts, people correct that, and the rules are applied to every record of the kind, old and new
// . A field that holds the id of another record links the two. No step asks
// a model.
//
// The domain reads documents through ports/documents and reaches the graph through the port Graph, which core fills.
package records

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1/recordsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// The places that the value of a field can go to.
const (
	thing = "thing"
	fact  = "fact"
	item  = "item" // each object of the list is a thing of its own
)

// Rule says where the value of one field goes.
type Rule struct {
	Field    string `json:"field"`
	Goes     string `json:"goes"`
	Name     string `json:"name"`               // the class of the thing or the items, or what the fact is called
	About    string `json:"about,omitempty"`    // for a fact, the field of the thing it is about
	People   bool   `json:"people,omitempty"`   // somebody set it
	Class    string `json:"class,omitempty"`    // the id of the class, once the ontology has it
	Property string `json:"property,omitempty"` // the id of the property of the fact, or of the link to the thing
	Range    string `json:"range,omitempty"`    // the datatype of the fact
	Link     string `json:"link,omitempty"`     // for a thing or an item, what the link to it is called
	In       string `json:"in,omitempty"`       // the list whose items the field belongs to, when that has a rule
	Out      bool   `json:"out,omitempty"`      // people took its class or property out of the ontology
	Of       string `json:"of,omitempty"`       // for a thing that is a record itself, the id of its kind
	By       string `json:"by,omitempty"`       // the field of that kind that has the value
}

// Thing tells whether the field names a thing.
func (r Rule) Thing() bool { return r.Goes == thing }

// Item tells whether the objects of the list are things of their own.
func (r Rule) Item() bool { return r.Goes == item }

// Fact tells whether the field is a fact.
func (r Rule) Fact() bool { return r.Goes == fact }

// Spec is what a kind of record has in the ontology.
type Spec struct {
	Name   string
	Class  string // its id, once the ontology has it
	Out    bool   // people took the class out of the ontology
	Rules  []Rule
	Author *commonv1.Author
}

// Line is a value with its place in the document: Start and End are those of the whole line.
type Line struct {
	Value             string
	Quote             string
	Start, End        int
	ValueAt, ValueEnd int
}

// Named is a thing that a record names, or an item of one of its lists.
type Named struct {
	Rule   Rule
	Line   Line
	In     int    // the place of the item that it belongs to, or -1 for the record
	Entity string // of the record that it is, once that is in the graph
	Self   bool   // it is the record that names it
	// Label is what tells an item from the others of its list, and Key the same with the list that it is in. They do
	// not change when the item moves.
	Label, Key string
}

// Stated is a fact that a record states about itself, about one of its things or about one of its items.
type Stated struct {
	Rule  Rule
	Line  Line
	About int // the place of the thing or the item, or -1
}

// Entry is a record as the graph takes it. Without a class nothing of it is to be in the graph.
type Entry struct {
	Doc     documents.Document
	Older   string // the document of the text before, when this is a newer one
	Changed string // since when what is new in it holds, for a newer one
	Kind    string
	Class   string
	Names   []string // what to call it, the best one first
	At      Line     // where its name stands
	Things  []Named
	Facts   []Stated
	Wrote   json.RawMessage // what the last writing returned
	Claimed func(ctx context.Context, entity string) (bool, error)
}

// Graph is what the domain needs of the knowledge graph.
type Graph interface {
	// Words gives the class of a kind and its rules their places in the ontology, and adds what the ontology does not
	// have yet. What people took out of the ontology is not added again but marked as out.
	Words(ctx context.Context, s Spec) (Spec, error)
	// Called maps the ids of classes and properties to what they are called now.
	Called(ctx context.Context, ids []string) (map[string]string, error)
	// Write brings the graph in line with a record. It returns the entity of the record and what to pass as Wrote the
	// next time.
	Write(ctx context.Context, e Entry) (entity string, wrote json.RawMessage, err error)
	// Waits tells whether a proposal waits for a person in the context's scope, because of its settings.
	Waits(ctx context.Context) bool
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home  *store.Store
	Jobs  jobs.Store
	Docs  docs.Reader
	Graph Graph

	mu    sync.Mutex
	filed map[scope.Scope]int64 // the last window that following was filed for
}

// file queues a job, unless the scope has one with the key.
func (s *Service) file(ctx context.Context, sc scope.Scope, key string, at time.Time) error {
	return jobs.Once(ctx, s.Jobs, sc, jobs.Job{Kind: FollowKind, DedupeKey: key, RunAfter: at})
}

// argus is the author of what the service does on its own.
var argus = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_AGENT, Id: "argus"}

// Applying the rules of the kinds. A record is written again whenever its kind has another version than the one it was
// written with, and writing it brings the graph in line: a rule that is gone takes its facts along.

const (
	// atOnce is how many records are written before others get a turn.
	atOnce = 25
	// listed is how many records to write are looked up at a time.
	listed = 5000
	// mostItems is how many items of one list of a record go to the graph.
	mostItems = 100
)

// errChanged says that somebody changed a kind since the job read it.
var errChanged = errors.New("the kind changed")

// apply writes the records whose kind changed since they were written. It tells whether some are left at the deadline.
// Records that point to one that came later are written once more, so a second turn may be needed. When a kind changes
// meanwhile, all are read again: two jobs with other rules for one kind would undo what the other writes.
func (s *Service) apply(ctx context.Context, st *store.Store, until time.Time) (bool, error) {
	for {
		ks, err := s.current(ctx, st)
		if err != nil {
			return false, err
		}
		if left, err := s.applyAll(ctx, st, ks, until); !errors.Is(err, errChanged) {
			return left, err
		}
	}
}

// applyAll applies the rules of the kinds as they were read.
func (s *Service) applyAll(ctx context.Context, st *store.Store, ks []*kind, until time.Time) (bool, error) {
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

// applyKind writes the records of a kind that its rules are yet to be applied to. It tells whether some are left at the
// deadline, and whether records that point to them have to be written again.
func (s *Service) applyKind(ctx context.Context, st *store.Store, k *kind, ks []*kind, until time.Time) (left,
	touched bool, err error) {
	if ok, err := s.ready(ctx, st, k, ks); err != nil || !ok {
		return false, false, err
	}
	for {
		next, err := k.next(ctx, st)
		if err != nil || len(next) == 0 {
			return false, touched, err
		}
		for some := range slices.Chunk(next, atOnce) {
			if !until.IsZero() && time.Now().After(until) {
				return true, touched, nil
			}
			err := st.Exclusive(ctx, lock, func(ctx context.Context) error {
				if err := k.same(ctx, st); err != nil {
					return err
				}
				again, err := s.applySome(ctx, st, k, ks, some)
				touched = touched || again
				return err
			})
			if err != nil {
				return false, touched, err
			}
		}
	}
}

// next lists the first records that the rules are yet to be applied to, those that happened first before the others, so
// that values follow one another in time. To find them it looks through all records of the kind, so it takes many.
func (k *kind) next(ctx context.Context, st *store.Store) ([]string, error) {
	rs, err := st.Rows(ctx, rows, store.Query{Where: k.outdated(), Cols: []string{"id"},
		Order: []expr.Order{expr.Asc("date"), expr.Asc("id")}, Limit: listed})
	ids := make([]string, len(rs))
	for i, r := range rs {
		ids[i] = store.Str(r, "id")
	}
	return ids, err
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
	enclose(k.rules)
	for i := range k.rules {
		if r := &k.rules[i]; !r.Fact() {
			r.Link = linkIn(r.In, r.Field)
		}
	}
	spec, err := s.Graph.Words(ctx, Spec{Name: k.name, Class: k.class, Rules: k.rules, Author: k.author})
	if fault.KindOf(err) != nil {
		k.note = err.Error()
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

// same is errChanged when the kind is not in the store as it was read, or gone.
func (k *kind) same(ctx context.Context, st *store.Store) error {
	now, err := st.Get(ctx, kinds, k.id)
	if err != nil {
		return err
	}
	if now == nil || store.Int(now, "version") != k.version || store.Bool(now, "active") != k.active ||
		store.Int(now, "learned") == dropped {
		return errChanged
	}
	return nil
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

// applySome writes some records of a kind in their order. One that was written or taken away since they were listed is
// passed over. It tells whether others that point to them have to be written again.
func (s *Service) applySome(ctx context.Context, st *store.Store, k *kind, ks []*kind, ids []string) (
	_ bool, err error) {
	ctx, done := telemetry.Work(ctx, "records", "write")
	defer func() { done(err) }()
	some, err := st.Rows(ctx, rows, store.Query{Where: expr.And(expr.In("id", ids...), k.outdated()),
		Order: []expr.Order{expr.Asc("date"), expr.Asc("id")}})
	if err != nil || len(some) == 0 {
		return false, err
	}
	ds, err := s.Docs.List(ctx, documents.Query{IDs: ids, Body: true})
	if err != nil {
		return false, err
	}
	by := map[string]documents.Document{}
	for _, d := range ds {
		by[d.ID] = d
	}
	var moved []store.Row
	for _, r := range some {
		entity, err := s.write(ctx, st, k, r, by)
		if err != nil {
			return false, err
		}
		if entity != store.Str(r, "entity_id") {
			moved = append(moved, r)
		}
	}
	return touch(ctx, st, ks, moved)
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
	vals := store.Row{"applied": k.appliedOf(), "entity_id": basic.NilIfBlank(entity), "wrote": nil, "older": nil,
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
	names := basic.Strings(store.Map(r, "fields")[k.nameField])
	if k.nameField == "" || len(names) == 0 {
		return false, nil
	}
	n, err := st.Count(ctx, rows, expr.And(expr.Eq("kind_id", k.id),
		expr.Listed{Col: "fields", Name: k.nameField, Test: expr.Is, Vals: names[:1]}))
	return n > 1, err
}

// fill gives an entry what the rules of the kind take from the record. repeated tells that others have its name.
func (k *kind) fill(e *Entry, repeated bool) {
	all, _ := readAs(e.Doc, k.form)
	by := map[string][]reads{}
	for _, f := range all {
		key := record.Key(f.Path)
		if len(by[key]) < mostItems {
			by[key] = append(by[key], f)
		}
	}
	e.Class = k.class
	k.call(e, by[k.nameField], fieldsOf(all), repeated)
	at := k.itemize(e, all)
	paths := map[string][]string{}
	places := map[string][]int{}
	for _, r := range k.rules {
		if !r.Thing() || r.Out {
			continue
		}
		for _, f := range by[r.Field] {
			in, ok := at.of(r, f.Path)
			if !ok {
				continue
			}
			paths[r.Field] = append(paths[r.Field], f.Path)
			places[r.Field] = append(places[r.Field], len(e.Things))
			e.Things = append(e.Things, Named{Rule: r, Line: f.Line, In: in})
		}
	}
	about := func(r Rule, path string) (int, bool) {
		if r.About == "" {
			return at.of(r, path)
		}
		if i := beside(path, paths[r.About]); i >= 0 {
			return places[r.About][i], true
		}
		return 0, false
	}
	for _, r := range k.rules {
		if r.Fact() && !r.Out {
			e.state(r, by[r.Field], about)
		}
	}
}

// state adds the facts of a rule to an entry. about finds the thing or the item that a field is about, and is false
// when the record does not say which one that is.
func (e *Entry) state(r Rule, found []reads, about func(r Rule, path string) (int, bool)) {
	for _, f := range found {
		if at, ok := about(r, f.Path); ok {
			e.Facts = append(e.Facts, Stated{Rule: r, Line: f.Line, About: at})
		}
	}
}

// beside finds the name of the thing that a field is about: the one in the same object, else the only one in the same
// item of a list, else the only one there is, unless that belongs to another item of the list.
func beside(path string, names []string) int {
	own := path[:strings.LastIndex(path, "].")+1]
	at, near := -1, 0
	for i, n := range names {
		if object := record.Parent(n); object != "" && strings.HasPrefix(path, object+".") {
			return i
		}
		if own != "" && strings.HasPrefix(n, own+".") {
			at, near = i, near+1
		}
	}
	switch {
	case near == 1:
		return at
	case len(names) == 1 && (own == "" || !strings.HasPrefix(record.Key(names[0]), record.Key(own)+".")):
		return 0
	}
	return -1
}

// Items of lists. A record often has a list of objects, such as the packages that a vulnerability affects, each with
// the version that repairs it. As facts of the record the versions would lose their packages, and as facts of the
// packages the vulnerability. So each object can be a thing of its own, between the record and what the object names.

// itemOf is the path of the item of a list that a field lies in, affected[2] for affected[2].package.name and the list
// affected[]. It is empty when the field lies in none.
func itemOf(path, list string) string {
	for at, r := range path {
		if r == ']' && strings.HasPrefix(path[at:], "].") && record.Key(path[:at+1]) == list {
			return path[:at+1]
		}
	}
	return ""
}

// enclose notes for each rule the innermost list with a rule that its field lies in.
func enclose(rules []Rule) {
	for i := range rules {
		r := &rules[i]
		r.In = ""
		for _, l := range rules {
			if l.Item() && strings.HasPrefix(r.Field, l.Field+".") && len(l.Field) > len(r.In) {
				r.In = l.Field
			}
		}
	}
}

// placed are the places of the items among the things of an entry, by their paths.
type placed map[string]int

// of is the place of the item that a field belongs to by its rule, or -1 for the record. ok is false when the item was
// left out.
func (p placed) of(r Rule, path string) (at int, ok bool) {
	if r.In == "" {
		return -1, true
	}
	at, ok = p[itemOf(path, r.In)]
	return at, ok
}

// itemize adds the items of the lists that have a rule to the things of an entry, the outer ones first.
func (k *kind) itemize(e *Entry, all []reads) placed {
	at := placed{}
	lists := slices.DeleteFunc(slices.Clone(k.rules), func(r Rule) bool { return !r.Item() || r.Out })
	slices.SortStableFunc(lists, func(a, b Rule) int { return cmp.Compare(len(a.Field), len(b.Field)) })
	for _, r := range lists {
		some := itemsOf(all, r.Field)
		some = slices.DeleteFunc(some, func(i *listItem) bool {
			_, ok := at.of(r, i.path)
			return !ok
		})
		for _, i := range some {
			i.in, _ = at.of(r, i.path)
			i.label = k.label(r, i)
		}
		number(some)
		for _, i := range some {
			key := r.Field + ": " + i.label
			if i.in >= 0 {
				key = e.Things[i.in].Key + " / " + key
			}
			at[i.path] = len(e.Things)
			e.Things = append(e.Things, Named{Rule: r, Line: i.line, In: i.in, Label: i.label, Key: key})
		}
	}
	return at
}

// listItem is an object of a list.
type listItem struct {
	path  string
	in    int
	reads []reads
	line  Line // of what it is called
	label string
}

// itemsOf are the first items of a list with their fields.
func itemsOf(all []reads, list string) []*listItem {
	var out []*listItem
	by := map[string]*listItem{}
	for _, f := range all {
		path := itemOf(f.Path, list)
		if path == "" {
			continue
		}
		if by[path] == nil {
			if len(out) == mostItems {
				continue
			}
			by[path] = &listItem{path: path, line: f.Line}
			out = append(out, by[path])
		}
		by[path].reads = append(by[path].reads, f)
	}
	return out
}

// label is what an item is called: the thing it names, else its own name or id, else its place.
func (k *kind) label(r Rule, i *listItem) string {
	fields := make([]string, 0, len(naming))
	for _, t := range k.rules {
		if t.Thing() && t.In == r.Field {
			fields = append(fields, t.Field)
		}
	}
	for _, n := range naming {
		fields = append(fields, r.Field+"."+n)
	}
	for _, field := range fields {
		for _, f := range i.reads {
			if strings.EqualFold(record.Key(f.Path), field) {
				i.line = f.Line
				return record.Title([]record.Field{{Path: "name", Value: f.Value}})
			}
		}
	}
	at, _ := strconv.Atoi(i.path[strings.LastIndex(i.path, "[")+1 : len(i.path)-1])
	return strconv.Itoa(at + 1)
}

// number tells the items of one list apart that are called the same. They are counted in the order of what is in them,
// which stays when they change places.
func number(some []*listItem) {
	type called struct {
		in    int
		label string
	}
	same := map[called][]*listItem{}
	for _, i := range some {
		same[called{i.in, i.label}] = append(same[called{i.in, i.label}], i)
	}
	for _, of := range same {
		slices.SortStableFunc(of, func(a, b *listItem) int { return cmp.Compare(a.text(), b.text()) })
		for n, i := range of[1:] {
			i.label += fmt.Sprintf(" (%d)", n+2)
		}
	}
}

// text is what is in an item, without its place.
func (i *listItem) text() string {
	var b strings.Builder
	for _, f := range i.reads {
		b.WriteString(record.Key(f.Path[len(i.path):]) + ": " + f.Value + "\n")
	}
	return b.String()
}

// Items are the objects in the lists of a record, by the list, with the texts under each path in them. Lists that lie
// deeper than others are left to the filters on the whole record.
func Items(fields []record.Field) map[string]any {
	type spot struct{ list, path string }
	var order []spot
	by := map[spot]map[string]any{}
	for _, f := range fields {
		deep := 0
		for at, r := range f.Path {
			if r != ']' || !strings.HasPrefix(f.Path[at:], "].") {
				continue
			}
			if deep++; deep > deepest {
				break
			}
			s := spot{record.Key(f.Path[:at+1]), f.Path[:at+1]}
			if by[s] == nil {
				by[s], order = map[string]any{}, append(order, s)
			}
			key := record.Key(f.Path[at+2:])
			texts, _ := by[s][key].([]any)
			by[s][key] = append(texts, f.Value)
		}
	}
	out := map[string]any{}
	for _, s := range order {
		all, _ := out[s.list].([]any)
		out[s.list] = append(all, by[s])
	}
	return out
}

// call finds the names of the record: the value of its name field, or its title, with the id of the record behind it
// when others are called the same.
func (k *kind) call(e *Entry, named []reads, fields []record.Field, repeated bool) {
	name := e.Doc.Name()
	if len(named) > 0 {
		name = record.Title([]record.Field{{Path: "name", Value: named[0].Value}})
		e.At = named[0].Line
	} else if len(fields) > 0 {
		first, _, _ := strings.Cut(e.Doc.Body, "\n")
		end := utf8.RuneCountInString(first)
		e.At = Line{Quote: first, End: end, ValueEnd: end}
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

// What a cloned namespace must not take over from its source as it was: how far the records were written.

// CloseCloned has every record of a clone written again. The rows say what is in the graph of today, and that of a
// clone may be an earlier one. The next job compares the rows with the documents of the clone, and writing what is
// there already changes nothing.
func CloseCloned(ctx context.Context, _, to *store.Store) error {
	if _, err := to.Update(ctx, rows, expr.Ne("applied", ""), "", store.Row{"applied": ""}); err != nil {
		return err
	}
	return to.KVSet(ctx, versionKey, "")
}

// Finding records by what is in their fields. Every field can be asked for, also one that a single record has. Whether
// a field is there, and whether it has a value, the database answers from its index.

const (
	pageUsual   = 50
	pageMost    = 500
	mostFilters = 20
	mostWanted  = 100 // values of one filter
	mostColumns = 50
	fewFields   = 8    // of a record when no columns are asked for
	lookedAt    = 1000 // records that the list of fields is made from
	mostListed  = 300  // fields in the list
	mostOften   = 8    // values of each

	// none stands for no kind where a kind is asked for.
	none = "none"
)

// tests are the tests of the filters, and whether they are turned around.
var tests = map[pb.Test]struct {
	test expr.Test
	not  bool
}{
	pb.Test_TEST_UNSPECIFIED: {expr.Is, false}, pb.Test_TEST_IS: {expr.Is, false}, pb.Test_TEST_IS_NOT: {expr.Is, true},
	pb.Test_TEST_CONTAINS: {expr.Contains, false}, pb.Test_TEST_FROM: {expr.From, false},
	pb.Test_TEST_UP_TO: {expr.UpTo, false}, pb.Test_TEST_HAS: {expr.Has, false}, pb.Test_TEST_HAS_NOT: {expr.Has, true},
}

// condition is a filter as the store takes it.
func condition(f *pb.Filter) (expr.Expr, error) {
	t, ok := tests[f.Test]
	if !ok {
		return nil, fault.Invalid("there is no test %d", f.Test)
	}
	x := expr.Listed{Col: "fields", Name: record.Key(strings.TrimSpace(f.Field)), Test: t.test, Vals: f.Values}
	switch {
	case t.test == expr.Has && x.Name == "":
		return nil, fault.Invalid("name the field that should or should not be there")
	case t.test != expr.Has && len(f.Values) == 0:
		return nil, fault.Invalid("the filter on %s has no value", cmp.Or(x.Name, "any field"))
	case len(f.Values) > mostWanted:
		return nil, fault.Invalid("a filter has at most %d values", mostWanted)
	}
	if t.test == expr.From || t.test == expr.UpTo {
		for _, v := range f.Values {
			if !expr.IsNumber(v) && !expr.IsDate(v) {
				return nil, fault.Invalid("%q is neither a number nor a date like 2026-12-31", shortened(v))
			}
		}
	}
	if t.not {
		return expr.Not(x), nil
	}
	return x, nil
}

// ofKind selects the records of a kind, all for an empty id.
func ofKind(id string) expr.Expr {
	switch id {
	case "":
		return nil
	case none:
		return expr.IsNull("kind_id")
	}
	return expr.Eq("kind_id", id)
}

// Find filters the records of a scope. A page that is gone since somebody opened it is empty, so the way back stays.
func (s *Service) Find(ctx context.Context, sc scope.Scope, m *pb.FindRecordsRequest) (*pb.FindRecordsResponse,
	error) {
	if len(m.Filters) > mostFilters || len(m.Columns) > mostColumns {
		return nil, fault.Invalid("at most %d filters and %d columns", mostFilters, mostColumns)
	}
	parts := []expr.Expr{ofKind(m.KindId)}
	for _, f := range m.Filters {
		x, err := condition(f)
		if err != nil {
			return nil, err
		}
		parts = append(parts, x)
	}
	parts, inOne := inOneItem(parts)
	from, size, err := pageOf(m.Page)
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if inOne {
		if err := s.readItems(ctx, st, sc); err != nil {
			return nil, err
		}
	}
	where := expr.And(parts...)
	total, err := st.Count(ctx, rows, where)
	if err != nil {
		return nil, err
	}
	if from >= total {
		return &pb.FindRecordsResponse{Total: basic.Int32(total), Page: &commonv1.PageResponse{}}, nil
	}
	got, err := st.Rows(ctx, rows, store.Query{Where: where, Limit: from + size,
		Order: []expr.Order{expr.Desc("date"), expr.Asc("id")}, Cols: []string{"id", "size"}})
	if err != nil {
		return nil, err
	}
	out := &pb.FindRecordsResponse{Total: basic.Int32(total), Page: &commonv1.PageResponse{}}
	if out.Records, err = s.shown(ctx, st, got[min(from, len(got)):], m.Columns); err != nil {
		return nil, err
	}
	if from+size < total {
		out.Page.Next = strconv.Itoa(from + size)
	}
	return out, nil
}

// inOneItem has the conditions of filters on fields of one list hold for the same item of it, and tells whether there
// are any. Several that compare one field with a value are about several items, such as a vulnerability that affects
// this package and that one, and hold for the whole record. So do those that only say what is not there. A record that
// was not read for its items yet passes as a whole.
func inOneItem(parts []expr.Expr) ([]expr.Expr, bool) {
	times := map[string]int{}
	for _, p := range parts {
		if l, _ := listedIn(p); l.Test == expr.Is || l.Test == expr.Contains {
			times[l.Name]++
		}
	}
	by := map[string][]int{}
	for i, p := range parts {
		if l, _ := listedIn(p); times[l.Name] <= 1 {
			for _, list := range listsOf(l.Name) {
				by[list] = append(by[list], i)
			}
		}
	}
	whole := slices.Clone(parts)
	var out []expr.Expr
	for _, list := range slices.Backward(slices.Sorted(maps.Keys(by))) {
		x, ok := together(list, by[list], parts, whole)
		if ok {
			out = append(out, x)
		}
	}
	return append(whole, out...), len(out) > 0
}

// together is the condition that one item of a list passes some of the parts. What is not to be there is only asked of
// that item, so it is taken out of the conditions on the whole record. ok is false when there is nothing to hold
// together.
func together(list string, of []int, parts, whole []expr.Expr) (x expr.Expr, ok bool) {
	var one, lacks []expr.Expr
	var taken []int
	for _, i := range of {
		l, not := listedIn(parts[i])
		l.Col, l.Name = expr.Item, l.Name[len(list)+1:]
		if !not {
			one = append(one, l)
		} else if whole[i] != nil {
			lacks, taken = append(lacks, parts[i]), append(taken, i)
			one = append(one, expr.Not(l))
		}
	}
	if len(one) < 2 || len(one) == len(taken) {
		return nil, false
	}
	for _, i := range taken {
		whole[i] = nil
	}
	return expr.Or(expr.And(append(lacks, expr.IsNull("items"))...),
		expr.Within{Col: "items", Name: list, Where: expr.And(one...)}), true
}

// listedIn is the test of a condition, and whether it is turned around.
func listedIn(x expr.Expr) (l expr.Listed, not bool) {
	n, not := x.(expr.Negation)
	if not {
		x = n.Of
	}
	l, _ = x.(expr.Listed)
	return l, not
}

// listsOf are the lists of objects that a field lies in, the outermost one first: a[] and a[].b[] for a[].b[].c.
func listsOf(field string) []string {
	var out []string
	for at := range field {
		if strings.HasPrefix(field[at:], "[].") && len(out) < deepest {
			out = append(out, field[:at+2])
		}
	}
	return out
}

// readItems has a job read the items of the records that an older version stored without them.
func (s *Service) readItems(ctx context.Context, st *store.Store, sc scope.Scope) error {
	n, err := st.Count(ctx, rows, expr.IsNull("items"))
	if err != nil || n == 0 {
		return err
	}
	return s.file(ctx, sc, "items "+time.Now().UTC().Format("2006-01-02T15:04"), time.Time{})
}

// pageOf reads which records are asked for.
func pageOf(p *commonv1.PageRequest) (from, size int, err error) {
	size = min(cmp.Or(int(p.GetSize()), pageUsual), pageMost)
	if c := p.GetCursor(); c != "" {
		if from, err = strconv.Atoi(c); err != nil || from < 0 {
			return 0, 0, fault.Invalid("%q is no cursor of an answer", c)
		}
	}
	if size < 0 {
		return 0, 0, fault.Invalid("a page cannot have %d records", size)
	}
	return from, size, nil
}

// shown reads the records of a page with the columns that are asked for, some at a time when they have many fields.
func (*Service) shown(ctx context.Context, st *store.Store, page []store.Row, columns []string) ([]*pb.Record,
	error) {
	out := make([]*pb.Record, 0, len(page))
	for len(page) > 0 {
		n := within(page, mostFieldsRead)
		got, err := whole(ctx, st, page[:n])
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			out = append(out, messageOf(r, columns))
		}
		page = page[n:]
	}
	return out, nil
}

const (
	// mostFieldsRead is how many fields the records that are looked at together have. It keeps records with thousands
	// of fields from filling the memory.
	mostFieldsRead = 200_000
	// mostFieldsSorted is mostFieldsRead for the sorting of records without a kind, which one worker does at a time.
	mostFieldsSorted = 1_000_000
)

// within is how many of some records, at least one, have a number of fields together.
func within(some []store.Row, most int) int {
	fields := 0
	for i, r := range some {
		if fields += int(store.Int(r, "size")); fields > most && i > 0 {
			return i
		}
	}
	return len(some)
}

// bounded reads the first records of a query that have a number of fields together. all tells that these are all.
func bounded(ctx context.Context, st *store.Store, q store.Query, most int) (some []store.Row, all bool, err error) {
	q.Cols = []string{"id", "size"}
	light, err := st.Rows(ctx, rows, q)
	if err != nil {
		return nil, false, err
	}
	n := within(light, most)
	some, err = whole(ctx, st, light[:n])
	return some, n == len(light), err
}

// whole reads some records with everything that is known of them, in the same order.
func whole(ctx context.Context, st *store.Store, some []store.Row) ([]store.Row, error) {
	if len(some) == 0 {
		return nil, nil
	}
	ids := make([]string, len(some))
	for i, r := range some {
		ids[i] = store.Str(r, "id")
	}
	got, err := st.Rows(ctx, rows, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return nil, err
	}
	by := map[string]store.Row{}
	for _, r := range got {
		by[store.Str(r, "id")] = r
	}
	out := make([]store.Row, 0, len(ids))
	for _, id := range ids {
		if r := by[id]; r != nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// messageOf writes a row as a message, with some of its fields.
func messageOf(r store.Row, columns []string) *pb.Record {
	fields := store.Map(r, "fields")
	if len(columns) == 0 {
		columns = make([]string, 0, len(fields))
		for path := range fields {
			columns = append(columns, path)
		}
		slices.SortFunc(columns, func(a, b string) int {
			return cmp.Or(cmp.Compare(depth(a), depth(b)), cmp.Compare(a, b))
		})
		columns = columns[:min(fewFields, len(columns))]
	}
	out := &pb.Record{Id: store.Str(r, "id"), Title: store.Str(r, "title"), Date: store.Str(r, "date"),
		KindId: store.Str(r, "kind_id"), EntityId: store.Str(r, "entity_id"),
		Fields: basic.Int32(int(store.Int(r, "size")))}
	for _, c := range columns {
		c = record.Key(c)
		for _, v := range basic.Strings(fields[c]) {
			out.Values = append(out.Values, &pb.Value{Path: c, Value: shortened(v)})
		}
	}
	return out
}

// Get reads one record with all of its fields, in the order they have in it.
func (s *Service) Get(ctx context.Context, sc scope.Scope, id string) (*pb.Record, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := st.Get(ctx, rows, id)
	if err != nil {
		return nil, err
	}
	ds, err := s.Docs.List(ctx, documents.Query{IDs: []string{id}, Body: true})
	if err != nil {
		return nil, err
	}
	if r == nil || len(ds) == 0 {
		return nil, fault.NotFound("there is no record %s", id)
	}
	out := messageOf(r, nil)
	out.Values = nil
	k, err := st.Get(ctx, kinds, store.Str(r, "kind_id"))
	if err != nil {
		return nil, err
	}
	var by *textutil.Form
	if k != nil {
		by = kindIn(k).form
	}
	all, _ := readAs(ds[0], by)
	for _, f := range all {
		out.Values = append(out.Values, &pb.Value{Path: f.Path, Value: f.Value})
	}
	return out, nil
}

// Fields lists the fields that the newest records have. One that is asked for by name is found in them however few
// have it.
func (s *Service) Fields(ctx context.Context, sc scope.Scope, m *pb.GetFieldsRequest) (*pb.GetFieldsResponse,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	some, _, err := bounded(ctx, st, store.Query{Where: ofKind(m.KindId), Limit: lookedAt,
		Order: []expr.Order{expr.Desc("date"), expr.Asc("id")}}, mostFieldsRead)
	if err != nil {
		return nil, err
	}
	out := &pb.GetFieldsResponse{LookedAt: basic.Int32(len(some))}
	for _, f := range look(some).sorted() {
		if !strings.Contains(strings.ToLower(f.path), strings.ToLower(strings.TrimSpace(m.Search))) {
			continue
		}
		if len(out.Fields) == mostListed {
			out.LeftOut++
			continue
		}
		out.Fields = append(out.Fields, &pb.Field{Path: f.path, Shape: f.shape(), Records: basic.Int32(f.in),
			Values: basic.Int32(len(f.values)), Often: f.often(mostOften)})
	}
	return out, nil
}

// Following the documents. A change of the documents files one job per scope and window. The job takes the fields of
// new records, sorts records into kinds and applies the rules of the kinds. It works in small steps, each of which can
// be repeated, and files another job when a minute was not enough.

const (
	// FollowKind is the kind of the jobs that keep the records current.
	FollowKind = "records.follow"

	// window is how long changes are collected before a job looks at them together.
	window = 2 * time.Second
	// shift is how long one job goes on.
	shift = time.Minute
	// pageSize is how many documents are read at a time.
	pageSize = 200
	// lock keeps two jobs of a scope from changing the same records at once.
	lock = "records"

	// The places in the store of a scope where a job notes how far it got.
	versionKey = "records.version"
	cursorKey  = "records.cursor"
	scopeKey   = "records.scope"
)

// Changed files a job after something in a scope changed. It costs next to nothing when it is called again in the same
// window, and two small reads when no document changed.
func (s *Service) Changed(ctx context.Context, sc scope.Scope) error {
	end := time.Now().UnixNano()/int64(window) + 1
	s.mu.Lock()
	done := s.filed[sc] >= end
	s.mu.Unlock()
	if done {
		return nil
	}
	c, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	version, err := s.Docs.Version(c)
	if err != nil {
		return err
	}
	known, err := st.KVGet(c, versionKey, "")
	if err != nil || known == version {
		return err
	}
	if err := s.file(ctx, sc, strconv.FormatInt(end, 10), time.Unix(0, end*int64(window))); err != nil {
		return err
	}
	s.mu.Lock()
	if s.filed == nil {
		s.filed = map[scope.Scope]int64{}
	}
	s.filed[sc] = max(s.filed[sc], end)
	s.mu.Unlock()
	return nil
}

// soon files a job that runs now.
func (s *Service) soon(ctx context.Context, sc scope.Scope) error {
	return s.file(ctx, sc, "now "+strconv.FormatInt(time.Now().UnixNano(), 10), time.Time{})
}

// Follow is the handler of records.follow jobs.
func (s *Service) Follow(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	left, err := s.CatchUp(ctx, j.Scope, time.Now().Add(shift))
	if left {
		err = errors.Join(err, s.soon(ctx, j.Scope))
	}
	return nil, err
}

// CatchUp brings the records of a scope and what they say in the graph up to date. It stops at a deadline, unless that
// is zero, and tells whether something is left to do.
func (s *Service) CatchUp(ctx context.Context, sc scope.Scope, until time.Time) (bool, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return false, err
	}
	if err := kset.Known(ctx); err != nil {
		return false, err
	}
	version, err := s.Docs.Version(ctx)
	if err != nil {
		return false, err
	}
	if err := s.take(ctx, st); err != nil {
		return false, err
	}
	if err := s.itemsLeft(ctx, st); err != nil {
		return false, err
	}
	if err := st.Exclusive(ctx, lock, func(ctx context.Context) error { return s.sort(ctx, st) }); err != nil {
		return false, err
	}
	left, err := s.clear(ctx, st, until)
	if err != nil || left {
		return left, err
	}
	left, err = s.apply(ctx, st, until)
	if err != nil || left {
		return left, err
	}
	return false, st.KVSet(ctx, versionKey, version)
}

// take brings the fields in line with the documents, by the change feed when the document store keeps one. A scope that
// was copied from another one starts with a full comparison, because the feed of its documents is another one.
func (s *Service) take(ctx context.Context, st *store.Store) (err error) {
	ctx, done := telemetry.Work(ctx, "records", "read")
	defer func() { done(err) }()
	own := st.Scope().Key()
	was, err := st.KVGet(ctx, scopeKey, "")
	if err != nil {
		return err
	}
	if !s.Docs.Store.Capabilities().Feed {
		return s.compare(ctx, st)
	}
	if was != "" && was != own {
		if err := s.compare(ctx, st); err != nil {
			return err
		}
		if err := st.KVSet(ctx, cursorKey, ""); err != nil {
			return err
		}
	}
	if was != own {
		if err := st.KVSet(ctx, scopeKey, own); err != nil {
			return err
		}
	}
	for more := true; more; {
		err := st.Exclusive(ctx, lock, func(ctx context.Context) error {
			more, err = s.next(ctx, st)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// next takes one page of the feed. It is false at the end of it.
func (s *Service) next(ctx context.Context, st *store.Store) (bool, error) {
	at, err := st.KVGet(ctx, cursorKey, "")
	if err != nil {
		return false, err
	}
	cursor, _ := at.(string)
	changes, err := s.Docs.Changes(ctx, cursor, pageSize)
	if err != nil || len(changes) == 0 {
		return false, err
	}
	var ids []string
	about := map[string]bool{}
	for _, c := range changes {
		for _, id := range []string{c.Previous, c.DocID} {
			if id != "" && !about[id] {
				about[id], ids = true, append(ids, id)
			}
		}
	}
	if err := s.settle(ctx, st, ids, nil); err != nil {
		return false, err
	}
	return true, st.KVSet(ctx, cursorKey, changes[len(changes)-1].Cursor)
}

// compare takes the documents that are not known with the text they have now, and lets go of the others.
func (s *Service) compare(ctx context.Context, st *store.Store) error {
	return st.Exclusive(ctx, lock, func(ctx context.Context) error {
		have, err := st.Rows(ctx, rows, store.Query{Cols: []string{"id", "stamp"}})
		if err != nil {
			return err
		}
		stamps := map[string]string{}
		for _, r := range have {
			stamps[store.Str(r, "id")] = store.Str(r, "stamp")
		}
		ds, err := s.Docs.List(ctx, documents.Query{Current: true})
		if err != nil {
			return err
		}
		var ids []string
		for _, d := range ds {
			stamp, known := stamps[d.ID]
			delete(stamps, d.ID)
			if _, ok := record.Of(d.Meta); (ok || known) && stamp != d.Stamp || ok && !known {
				ids = append(ids, d.ID)
			}
		}
		for id := range stamps {
			ids = append(ids, id)
		}
		for len(ids) > 0 {
			n := min(len(ids), pageSize)
			if err := s.settle(ctx, st, ids[:n], nil); err != nil {
				return err
			}
			ids = ids[n:]
		}
		return nil
	})
}

// settle brings the rows of some documents in line with them. A document that is gone, replaced or taken back, or that
// is no record, has none. Texts are read by the form of the kind that they are to go into, if there is one.
func (s *Service) settle(ctx context.Context, st *store.Store, ids []string, into *kind) error {
	ds, err := s.Docs.List(ctx, documents.Query{IDs: ids, Body: true})
	if err != nil {
		return err
	}
	have, err := st.Rows(ctx, rows, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return err
	}
	old := map[string]store.Row{}
	for _, r := range have {
		old[store.Str(r, "id")] = r
	}
	r := &reading{into: into}
	if err := r.prepare(ctx, st, ds); err != nil {
		return err
	}
	var fresh []store.Row
	var newer [][2]store.Row
	for _, d := range ds {
		if d.Superseded || d.Period.Void {
			continue
		}
		have, was := old[d.ID], r.before[d.SourceRef]
		if r.settled(have, d) {
			delete(old, d.ID)
			continue
		}
		row := r.row(d, was)
		if row == nil {
			continue
		}
		fresh = append(fresh, row)
		if was != nil {
			old[store.Str(was, "id")], newer = nil, append(newer, [2]store.Row{was, row})
		}
	}
	if err := s.replace(ctx, st, old, fresh); err != nil {
		return err
	}
	return s.moved(ctx, st, old, newer)
}

// moved has the records written again that point to records that are gone, or whose newer text has another id.
func (*Service) moved(ctx context.Context, st *store.Store, gone map[string]store.Row, newer [][2]store.Row) error {
	ks, err := allKinds(ctx, st)
	if err != nil {
		return err
	}
	var others []store.Row
	for _, n := range newer {
		if renamed(ks, n[0], n[1]) {
			others = append(others, n[0], n[1])
		}
	}
	for _, r := range gone {
		if r != nil {
			others = append(others, r)
		}
	}
	_, err = touch(ctx, st, ks, others)
	return err
}

// replace deletes the rows of documents that are gone, with what they said in the graph, and writes the fresh ones. A
// row without content stands for a record whose newer text takes over what it said.
func (s *Service) replace(ctx context.Context, st *store.Store, old map[string]store.Row, fresh []store.Row) error {
	var gone []string
	for id, r := range old {
		gone = append(gone, id)
		if store.Str(r, "entity_id") == "" {
			continue
		}
		if _, _, err := s.Graph.Write(ctx, Entry{Doc: documents.Document{ID: id, SourceRef: store.Str(r, "source_ref")},
			Wrote: rawOf(r["wrote"])}); err != nil {
			return err
		}
	}
	if len(gone) > 0 {
		if _, err := st.Delete(ctx, rows, expr.In("id", gone...)); err != nil {
			return err
		}
	}
	return st.InsertMany(ctx, rows, fresh)
}

// since is when a record happened, as its document says, else when it was stored.
func since(d documents.Document) string {
	if at := d.Start(); at != "" {
		return at
	}
	return d.CreatedAt
}

// sameMoment tells whether two texts are the same moment, in whatever form they write it.
func sameMoment(a, b string) bool {
	x, err := bitemporal.NormTime(a)
	if err != nil {
		return a == b
	}
	y, err := bitemporal.NormTime(b)
	return err == nil && bitemporal.Day(x) == bitemporal.Day(y)
}

// rowOf is the row of a record. A newer text keeps the kind and takes over what the one before said in the graph. What
// is new in it holds since the date it gives, or since it was stored when that date is not a later one.
func rowOf(d documents.Document, read []reads, was store.Row) store.Row {
	fs := fieldsOf(read)
	r := store.Row{"id": d.ID, "source_ref": d.SourceRef, "title": d.Name(), "date": since(d), "stamp": d.Stamp,
		"fields": textsOf(fs), "items": Items(fs), "size": len(fs), "applied": "", "kind_id": nil,
		"entity_id": nil, "wrote": nil, "older": nil, "changed": nil}
	if was == nil {
		return r
	}
	r["kind_id"], r["entity_id"], r["wrote"] = was["kind_id"], was["entity_id"], was["wrote"]
	if store.Str(was, "id") == d.ID {
		return r
	}
	r["older"], r["changed"] = store.Str(was, "id"), d.CreatedAt
	if at := since(d); at > store.Str(was, "date") {
		r["changed"] = at
	}
	return r
}

// textsOf are the texts under each path of some fields, with all items of a list under one path.
func textsOf(fields []record.Field) map[string]any {
	out := map[string]any{}
	for _, f := range fields {
		key := record.Key(f.Path)
		texts, _ := out[key].([]any)
		out[key] = append(texts, f.Value)
	}
	return out
}

// itemsLeft reads the items of records that an older version stored without them. What the records say in the graph
// stays as it is.
func (s *Service) itemsLeft(ctx context.Context, st *store.Store) error {
	for more := true; more; {
		err := st.Exclusive(ctx, lock, func(ctx context.Context) error {
			some, err := st.Rows(ctx, rows, store.Query{Where: expr.IsNull("items"), Cols: []string{"id"},
				Limit: pageSize})
			if more = len(some) > 0; err != nil || !more {
				return err
			}
			ids, items := make([]string, len(some)), map[string]map[string]any{}
			for i, r := range some {
				ids[i] = store.Str(r, "id")
				items[ids[i]] = map[string]any{}
			}
			ds, err := s.Docs.List(ctx, documents.Query{IDs: ids, Body: true})
			if err != nil {
				return err
			}
			for _, d := range ds {
				read, _ := readAs(d, nil)
				items[d.ID] = Items(fieldsOf(read))
			}
			for id, of := range items {
				if _, err := st.Update(ctx, rows, expr.Eq("id", id), "", store.Row{"items": of}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// fieldsOf are fields without their lines.
func fieldsOf(read []reads) []record.Field {
	out := make([]record.Field, len(read))
	for i, f := range read {
		out[i] = f.Field
	}
	return out
}

// rawOf is a JSON value of a row as text.
func rawOf(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

// Gone lets go of the records of deleted documents. What they said in the graph went with the documents, save for what
// a job wrote while they were deleted, which goes now. Records that point to them are written again by the next job.
func (s *Service) Gone(ctx context.Context, sc scope.Scope, ids []string) error {
	c, st, err := s.Home.In(ctx, sc)
	if err != nil || len(ids) == 0 {
		return err
	}
	where := expr.In("id", ids...)
	if n, err := st.Count(c, rows, where); err != nil || n == 0 {
		return err
	}
	again := false
	err = st.Exclusive(c, lock, func(c context.Context) error {
		gone, err := st.Rows(c, rows, store.Query{Where: where})
		if err != nil {
			return err
		}
		ks, err := allKinds(c, st)
		if err != nil {
			return err
		}
		old := map[string]store.Row{}
		for _, r := range gone {
			old[store.Str(r, "id")] = r
		}
		if err := s.replace(c, st, old, nil); err != nil {
			return err
		}
		again, err = touch(c, st, ks, gone)
		return err
	})
	if err != nil || !again {
		return err
	}
	return s.soon(ctx, sc)
}

// appliedOf is how the rows of a kind note that its rules were applied.
func (k *kind) appliedOf() string {
	if !k.active {
		return "off"
	}
	return fmt.Sprint(k.version)
}

// Texts as records. Documents with the same wording differ in a few places, and each place is a field once it has a
// name. Whoever finds such documents makes a kind of them with the form that tells how to read them (Make), and says
// which documents are of it whenever that changes (Keep). From there on they are records like any other: people see
// their fields, say which go to the graph, and the rules are applied to all of them. A kind that is made this way waits
// for a person to switch it on.

// reads is a field of a record with its line in the document.
type reads struct {
	record.Field
	Line Line
}

// readAs reads the fields of a document: by a form when there is one, else those of a JSON record. ok is false when it
// can be read neither way.
func readAs(d documents.Document, by *textutil.Form) (out []reads, ok bool) {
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
	var by *textutil.Form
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
	Form  textutil.Form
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

// The access actions of RecordsService. Records are documents, so they take the right that reading the documents
// takes. Changing a kind adds classes and properties, which is an edit of the ontology.

// Calls are the procedures that the domain serves, each with the right it takes.
func (s *Service) Calls() []rpc.Mount {
	edit, read := access.OntologyEdit, access.OntologyRead
	return []rpc.Mount{
		rpc.Call(recordsv1connect.RecordsServiceFindRecordsProcedure, read, rpc.In(s.Find)),
		rpc.Call(recordsv1connect.RecordsServiceGetFieldsProcedure, read, rpc.In(s.Fields)),
		rpc.Call(recordsv1connect.RecordsServiceGetRecordProcedure, read,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.GetRecordRequest) (*pb.Record, error) {
				return s.Get(ctx, sc, m.Id)
			})),
		rpc.Call(recordsv1connect.RecordsServiceListKindsProcedure, read,
			rpc.In(func(ctx context.Context, sc scope.Scope, _ *pb.ListKindsRequest) (*pb.ListKindsResponse, error) {
				return s.Kinds(ctx, sc)
			})),
		rpc.Call(recordsv1connect.RecordsServiceSetKindProcedure, edit, rpc.Signed(s.Set)),
	}
}

// Kinds of records. Which kind a record is of goes by the names of its fields alone: a kind remembers how many of its
// records have each field, and a record belongs to the kind whose usual fields it shares most of. Fields that only some
// records of a kind have count little, so records may differ and still be of one kind.

const (
	// alike is how much of the fields two records share to be of one kind, from 0 to 1.
	alike = 0.5
	// enough is how many records that are alike make a kind.
	enough = 3
	// mostSorted is how many records without a kind are compared with each other, the newest ones.
	mostSorted = 2000
	// mostCounted is how many records of a kind are counted in its profile.
	mostCounted = 5000
	// mostKinds is how many kinds argus makes on its own.
	mostKinds = 200
	// growth is how many times as many records a kind needs for its rules to be proposed anew.
	growth = 4
	// sampleSize is how many records of a kind the rules are proposed from.
	sampleSize = 500
	// mostPaths is how many paths of a kind its profile holds.
	mostPaths = 5000
)

// profile counts how many of some records have each path.
type profile struct {
	Of    int            `json:"of"`
	Paths map[string]int `json:"paths"`
}

// add counts one more record with some fields.
func (p *profile) add(fields map[string]any) {
	if p.Paths == nil {
		p.Paths = map[string]int{}
	}
	p.Of++
	for path := range fields {
		if _, ok := p.Paths[path]; ok || len(p.Paths) < mostPaths {
			p.Paths[path]++
		}
	}
}

// like is how much of the fields of a kind a record shares: what both have over what either has, where a field of the
// kind counts as much as the share of its records that have it. A full profile holds only some of the fields, so no
// more than that are asked of the record.
func (p *profile) like(fields map[string]any) float64 {
	if p.Of == 0 {
		return 0
	}
	both, either := 0.0, float64(len(fields))
	if len(p.Paths) >= mostPaths {
		either = min(either, mostPaths)
	}
	for path, n := range p.Paths {
		share := float64(n) / float64(p.Of)
		if _, ok := fields[path]; ok {
			both += share
		} else {
			either += share
		}
	}
	if either == 0 {
		return 0
	}
	return both / either
}

// kind is a kind of records.
type kind struct {
	id, name, class, nameField string
	rules                      []Rule
	base                       []Rule // as proposed from its own fields, without links to other kinds
	active                     bool
	version, learned           int64
	profile                    profile
	note                       string
	author                     *commonv1.Author
	form                       *textutil.Form // how texts are read as records of the kind, nil for JSON records
}

// kindIn reads a kind from its row.
func kindIn(r store.Row) *kind {
	k := &kind{id: store.Str(r, "id"), name: store.Str(r, "name"), class: store.Str(r, "class_id"),
		nameField: store.Str(r, "name_field"), active: store.Bool(r, "active"), version: store.Int(r, "version"),
		learned: store.Int(r, "learned"), note: store.Str(r, "note"), author: store.AuthorOf(r)}
	convert(r["rules"], &k.rules)
	convert(r["base"], &k.base)
	if r["base"] == nil {
		k.base = slices.Clone(k.rules)
	}
	convert(r["profile"], &k.profile)
	convert(r["form"], &k.form)
	return k
}

// convert reads a JSON value into a Go one. What does not fit stays empty.
func convert(from, to any) {
	if raw, err := json.Marshal(from); err == nil {
		_ = json.Unmarshal(raw, to)
	}
}

// row is what the table holds of a kind.
func (k *kind) row() store.Row {
	r := store.Row{"name": k.name, "class_id": basic.NilIfBlank(k.class), "name_field": basic.NilIfBlank(k.nameField),
		"rules": basic.OrEmpty(k.rules), "base": basic.OrEmpty(k.base), "active": k.active, "version": k.version,
		"profile": k.profile, "learned": k.learned, "note": basic.NilIfBlank(k.note),
		"author_kind": store.AuthorKind(k.author),
		"author":      k.author.GetId(), "form": nil}
	if k.form != nil {
		r["form"] = k.form
	}
	return r
}

// save writes a kind, a new one under an id of its own.
func (k *kind) save(ctx context.Context, st *store.Store) error {
	if k.id == "" {
		id, err := st.Insert(ctx, kinds, k.row())
		k.id = id
		return err
	}
	_, err := st.Update(ctx, kinds, expr.Eq("id", k.id), "", k.row())
	return err
}

// proposed tells whether nobody has changed the kind since argus proposed it.
func (k *kind) proposed() bool {
	return k.author.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT && k.author.GetId() == argus.Id
}

// allKinds reads the kinds of a scope, the oldest first, without those that are being taken away.
func allKinds(ctx context.Context, st *store.Store) ([]*kind, error) {
	got, err := st.Rows(ctx, kinds, store.Query{Where: expr.Ne("learned", dropped),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]*kind, len(got))
	for i, r := range got {
		out[i] = kindIn(r)
	}
	return out, nil
}

// closest is the kind that a record is most like, nil when it is like none. Texts of one wording are of the kind that
// was made for them, whatever their fields.
func closest(ks []*kind, fields map[string]any) *kind {
	var best *kind
	most := alike
	for _, k := range ks {
		if k.form != nil {
			continue
		}
		if l := k.profile.like(fields); l >= most && (best == nil || l > most) {
			best, most = k, l
		}
	}
	return best
}

// sort gives every record without a kind the kind it is like. Records that are like none of them but like each other
// become a new kind, once there are enough of them.
func (s *Service) sort(ctx context.Context, st *store.Store) (err error) {
	ctx, done := telemetry.Work(ctx, "records", "sort")
	defer func() { done(err) }()
	for {
		seen, found, err := s.sortSome(ctx, st)
		if err != nil || seen < mostSorted || found == 0 {
			return err
		}
	}
}

// sortSome sorts the newest records without a kind. It tells how many it looked at and how many got one.
func (s *Service) sortSome(ctx context.Context, st *store.Store) (seen, found int, err error) {
	loose, all, err := bounded(ctx, st, store.Query{Where: expr.IsNull("kind_id"),
		Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")}, Limit: mostSorted}, mostFieldsSorted)
	if err != nil || len(loose) == 0 {
		return 0, 0, err
	}
	ks, err := allKinds(ctx, st)
	if err != nil {
		return 0, 0, err
	}
	ks, in := group(ks, loose, !s.Graph.Waits(ctx))
	for _, k := range ks {
		if err := join(ctx, st, k, in[k]); err != nil {
			return 0, 0, err
		}
		found += len(in[k])
	}
	if !all {
		return mostSorted, found, nil
	}
	return len(loose), found, nil
}

// group finds the kind of each record among some kinds, and makes new ones of those that are like none of them. It
// returns the kinds that got records, and which. A new kind needs enough of them. Of the records that are like nothing
// yet only the last ones are remembered, so that many odd ones do not stand in the way of those that are alike.
func group(ks []*kind, loose []store.Row, active bool) ([]*kind, map[*kind][]store.Row) {
	in := map[*kind][]store.Row{}
	odd := func(k *kind) bool { return k.id == "" && len(in[k]) < enough }
	for _, r := range loose {
		fields := store.Map(r, "fields")
		k := closest(ks, fields)
		if k == nil && len(ks) >= mostKinds {
			at := slices.IndexFunc(ks, odd)
			if at < 0 {
				continue
			}
			delete(in, ks[at])
			ks = slices.Delete(ks, at, at+1)
		}
		if k == nil {
			k = &kind{active: active, author: argus}
			ks = append(ks, k)
		}
		in[k] = append(in[k], r)
		if k.profile.Of < mostCounted {
			k.profile.add(fields)
		}
	}
	return slices.DeleteFunc(ks, func(k *kind) bool {
		return len(in[k]) == 0 || odd(k)
	}), in
}

// Learned is a kind that argus found by itself: the places of its records in the list, and the rules it proposes. Of in
// a rule is the place of another kind in the answer.
type Learned struct {
	Records []int
	Rules   []Rule
}

// Learn finds the kinds of some records and proposes their rules, as the service does, without keeping anything. from
// has what the source of each record is called, such as upload:tickets.json#12, or is empty.
func Learn(all [][]record.Field, from []string) []Learned {
	loose := make([]store.Row, len(all))
	for i, fields := range all {
		loose[i] = store.Row{"fields": textsOf(fields), "items": Items(fields), "at": i}
		if len(from) > 0 {
			loose[i]["source_ref"] = from[i]
		}
	}
	ks, in := group(nil, loose, true)
	out, views := make([]Learned, len(ks)), map[*kind]*view{}
	for i, k := range ks {
		views[k] = look(in[k])
		k.id, k.name = strconv.Itoa(i), freeName(views[k].kindNames(), ks[:i])
	}
	for i, k := range ks {
		links, _ := views[k].links(k, ks, views, func(to *kind, by string, values []string) (int, bool, error) {
			n, several := among(in[to], by, values)
			return n, several, nil
		})
		out[i].Rules = views[k].linked(views[k].rules(), links)
		for _, r := range in[k] {
			out[i].Records = append(out[i].Records, int(store.Int(r, "at")))
		}
	}
	return out
}

// join puts records into a kind. One that is new gets a name and its rules from them.
func join(ctx context.Context, st *store.Store, k *kind, some []store.Row) error {
	if k.id == "" {
		if err := k.start(ctx, st, some); err != nil {
			return err
		}
	}
	if err := k.save(ctx, st); err != nil {
		return err
	}
	for part := range slices.Chunk(some, pageSize) {
		ids := make([]string, len(part))
		for i, r := range part {
			ids[i] = store.Str(r, "id")
		}
		if _, err := st.Update(ctx, rows, expr.In("id", ids...), "", store.Row{"kind_id": k.id,
			"applied": ""}); err != nil {
			return err
		}
	}
	return nil
}

// start makes a kind of records that are alike: a name that no other kind has, and the rules that argus proposes.
func (k *kind) start(ctx context.Context, st *store.Store, some []store.Row) error {
	ks, err := allKinds(ctx, st)
	if err != nil {
		return err
	}
	view := look(some)
	k.name, k.nameField = freeName(view.kindNames(), ks), view.nameField()
	k.base, k.version, k.learned = view.rules(), 1, int64(len(some))
	k.rules = slices.Clone(k.base)
	return nil
}

// again proposes the rules of a kind anew once it has many more records than they were made from. What people changed
// is left alone. The rules follow in refer, with the links to other kinds. The caller saves the kind.
func (k *kind) again(ctx context.Context, st *store.Store, n int) error {
	if k.form != nil || !k.proposed() || int64(n) < k.learned*growth || k.learned >= sampleSize {
		return nil
	}
	view, err := k.sample(ctx, st, sampleSize)
	if err != nil {
		return err
	}
	was := k.nameField
	k.base, k.nameField, k.learned = view.rules(), view.nameField(), int64(n)
	if was != k.nameField {
		k.version++
	}
	return nil
}

// same tells whether two rules send a field to the same place, whatever it is called in the ontology.
func (r Rule) same(o Rule) bool {
	return r.Field == o.Field && r.Goes == o.Goes && r.About == o.About && r.Name == o.Name &&
		r.Of == o.Of && r.By == o.By
}

// Links between kinds. A ticket with the customer_id C-100 speaks of the customer whose own id is C-100. When records
// of both kinds are there, the field leads to that record, and not to a thing that is called C-100. A link is only
// proposed when the values bear it out: most of them have to be the ids of records of the other kind. When the name of
// the field says nothing about the kind, nearly all of them have to be, and numbers are not enough, because small
// numbers are in every list of ids.

const (
	mostLinks   = 6   // links of a kind to others
	linkSample  = 200 // records of each kind that are compared
	mostProbed  = 50  // values of a field that are looked for among the ids of a kind
	fewestAlike = 3   // values that have to be found when the names say nothing
	shortestID  = 3   // characters of such a value
	mostPoint   = 500 // fields of a kind that may lead to others, those that most records have
	mostKeys    = 100 // fields of a kind that others may lead to
)

var (
	// marks are the words at the end of the name of a field that only say that it is an id.
	marks = wordsOf(strings.Join(naming, " ") + " no nr num ref reference")
	// people are words for somebody. A field called owner may hold the id of an employee.
	people = wordsOf("owner assignee reporter author manager employee contact user person member account supervisor " +
		"lead")
	// kin are the words for a field that names another record of the same kind.
	kin = wordsOf("parent manager supervisor lead predecessor previous successor next original duplicate replaces " +
		"related root blocked")
)

// pointer is a field whose values are those of a field of another kind.
type pointer struct {
	field string
	to    *kind
	by    string
	// sure tells that nearly all values were found, and told that the names agree.
	sure, told bool
	found      int
}

// finder looks for values in a field of the records of a kind. It tells how many of them it found, and whether one
// belongs to several records.
type finder func(to *kind, by string, values []string) (found int, several bool, err error)

// noun is what the name of a field speaks of, without the part that says that it is an id: customer for customer_id
// and for customer.id.
func noun(path string) string {
	for _, part := range []string{record.Last(path), record.Last(record.Parent(path))} {
		ws := strings.Fields(split(part))
		for len(ws) > 0 && marks[ws[len(ws)-1]] {
			ws = ws[:len(ws)-1]
		}
		if len(ws) > 0 {
			return strings.Join(ws, " ")
		}
	}
	return ""
}

// calls tells whether a word at the end of a text is the name of a kind.
func calls(text string, k *kind) bool {
	word, name := singular(lastWord(text)), singular(lastWord(strings.ToLower(k.name)))
	return word != "" && word == name
}

// akin tells whether a field names another record of its own kind.
func akin(path string) bool {
	return slices.ContainsFunc(strings.Fields(split(record.Last(path))), func(w string) bool { return kin[w] })
}

// identifies tells whether the name of a field says that it holds an id.
func identifies(path string) bool { return marks[lastWord(split(record.Last(path)))] }

// agree tells whether the names say that a field holds the ids of a kind.
func agree(f string, to *kind, by string) bool {
	of := noun(f)
	if name := split(record.Last(f)); name == split(record.Last(by)) && !marks[name] {
		return true
	}
	return identifies(by) && (calls(of, to) ||
		people[singular(lastWord(of))] && people[singular(lastWord(strings.ToLower(to.name)))])
}

// keys are the fields that tell the records apart: nearly all records have one, each another value. Those that are
// named like an id come first, so that they are among the ones that count when there are many.
func (v *view) keys() []*seen {
	if v.keyed != nil {
		return v.keyed
	}
	var ids, others []*seen
	for _, f := range v.sorted() {
		s := f.shape()
		switch {
		case f.listed || 20*f.in < 19*v.n || len(f.values) < min(f.in, mostValues) || f.words > 6 ||
			strings.Contains(f.path, "[]") || depth(f.path) > 1 || !f.fits() ||
			s != pb.Shape_SHAPE_TEXT && s != pb.Shape_SHAPE_NUMBER:
		case identifies(f.path):
			ids = append(ids, f)
		default:
			others = append(others, f)
		}
	}
	v.keyed = append(ids, others...)
	v.keyed = v.keyed[:min(len(v.keyed), mostKeys)]
	return v.keyed
}

// points tells whether the values of a field could be ids of other records.
func (f *seen) points() bool {
	s := f.shape()
	return f.called() && f.in >= 2 && depth(f.path) <= deepest && f.words <= 6 && f.fits() &&
		(s == pb.Shape_SHAPE_TEXT || s == pb.Shape_SHAPE_NUMBER)
}

// alikeIn is how many values two fields share, those apart that are too short to mean anything.
func (f *seen) alikeIn(g *seen) int {
	n := 0
	for v := range f.values {
		if g.values[v] > 0 && utf8.RuneCountInString(v) >= shortestID {
			n++
		}
	}
	return n
}

// probe is some values of a field, the same ones each time.
func (f *seen) probe() []string {
	vs := slices.Sorted(maps.Keys(f.values))
	step := max(1, len(vs)/mostProbed)
	var out []string
	for i := 0; i < len(vs) && len(out) < mostProbed; i += step {
		out = append(out, vs[i])
	}
	return out
}

// links finds the fields of a kind that lead to records of the kinds in views.
func (v *view) links(from *kind, to []*kind, views map[*kind]*view, find finder) ([]pointer, error) {
	var out []pointer
	fields := v.sorted()
	for _, f := range fields[:min(len(fields), mostPoint)] {
		if !f.points() || calls(noun(f.path), from) && !akin(f.path) {
			continue
		}
		var best pointer
		for _, k := range to {
			l, err := f.leads(from, k, views[k], find)
			if err != nil {
				return nil, err
			}
			if l.to != nil && (best.to == nil || l.told && !best.told || l.told == best.told && l.found > best.found) {
				best = l
			}
		}
		if best.to != nil {
			out = append(out, best)
		}
	}
	return out[:min(len(out), mostLinks)], nil
}

// may tells whether it is worth looking for the values of f in a field of a kind, and whether their names agree.
func (f *seen) may(from, to *kind, g *seen) (told, worth bool) {
	if from == to {
		told = akin(f.path) && f.path != g.path && identifies(g.path)
		return told, told
	}
	if agree(f.path, to, g.path) {
		return true, true
	}
	return false, identifies(g.path) && f.shape() != pb.Shape_SHAPE_NUMBER && f.alikeIn(g) >= fewestAlike
}

// leads finds the field of a kind that has the values of f. The pointer has no kind when there is none.
func (f *seen) leads(from, to *kind, v *view, find finder) (pointer, error) {
	var best pointer
	for _, g := range v.keys() {
		told, worth := f.may(from, to, g)
		if !worth {
			continue
		}
		values := f.probe()
		n, several, err := find(to, g.path, values)
		if err != nil {
			return best, err
		}
		l := pointer{field: f.path, to: to, by: g.path, told: told, found: n, sure: 10*n >= 9*len(values)}
		if !several && n > best.found && (l.sure || told && 2*n >= len(values)) {
			best = l
		}
	}
	return best, nil
}

// linked puts links in the place of the rules for the same fields. Where another field of the same thing has its name,
// the link takes over when nearly all of its records are there, because the others would lose that name.
func (v *view) linked(rules []Rule, links []pointer) []Rule {
	out := slices.Clone(rules)
	for _, l := range links {
		r := Rule{Field: l.field, Goes: thing, Name: l.to.name, Of: l.to.id, By: l.by}
		at := slices.IndexFunc(out, func(o Rule) bool { return o.Thing() && v.group(o.Field) == v.group(l.field) })
		if at >= 0 && out[at].Field != l.field {
			if out[at].Of != "" || !l.sure {
				continue
			}
			for i := range out {
				if out[i].About == out[at].Field {
					out[i].About = l.field
				}
			}
			out[at].Field = l.field
		}
		if at = slices.IndexFunc(out, func(o Rule) bool { return o.Thing() && o.Field == l.field }); at >= 0 {
			out[at] = r
			out = slices.DeleteFunc(out, func(o Rule) bool { return !o.Thing() && o.Field == l.field })
			continue
		}
		out = slices.DeleteFunc(out, func(o Rule) bool { return o.Field == l.field })
		out = append([]Rule{r}, out...)
	}
	items := v.itemRules(out)
	out = slices.DeleteFunc(out, func(o Rule) bool { return o.Fact() && taken(items, o.Field) })
	return append(out, items...)
}

// group is the thing that a field names, the same for customer_id and customer_name.
func (v *view) group(path string) string {
	if f := v.fields[path]; f != nil {
		if c, ok := v.names(f); ok {
			return c.of
		}
	}
	return path
}

// signature tells which kinds there are and from how many records argus last proposed the rules of each.
func signature(ks []*kind) string {
	var b strings.Builder
	for _, k := range ks {
		fmt.Fprintln(&b, k.id, k.name, k.active, k.proposed(), k.learned)
	}
	return b.String()
}

// Looking at some records together: for each field, how many of them have it, what its values look like and how often
// they come again. What argus proposes for a kind, and the list of fields that people choose filters from, are both
// made from it.

// mostValues is how many different values of a field are told apart.
const mostValues = 1000

// seen is what is known of a field in some records.
type seen struct {
	path   string
	in     int            // records that have it
	values map[string]int // how many records have each value
	shapes [6]int         // how many values have each shape
	words  int            // of the longest value
	listed bool           // some record has it more than once
}

// view is some records looked at together.
type view struct {
	n      int
	fields map[string]*seen
	some   []store.Row
	keyed  []*seen             // what keys found
	beside map[string][]string // what differing found
}

// look looks at records.
func look(some []store.Row) *view {
	v := &view{n: len(some), fields: map[string]*seen{}, some: some, beside: map[string][]string{}}
	for _, r := range some {
		for path, texts := range store.Map(r, "fields") {
			f := v.fields[path]
			if f == nil {
				f = &seen{path: path, values: map[string]int{}}
				v.fields[path] = f
			}
			f.add(basic.Strings(texts))
		}
	}
	return v
}

// add counts the values that one record has.
func (f *seen) add(texts []string) {
	f.in++
	f.listed = f.listed || len(texts) > 1
	once := map[string]bool{}
	for _, t := range texts {
		f.shapes[shapeOf(t)]++
		f.words = max(f.words, len(strings.Fields(t)))
		if _, known := f.values[t]; !once[t] && (known || len(f.values) < mostValues) {
			f.values[t]++
		}
		once[t] = true
	}
}

// shapeOf is what one value looks like.
func shapeOf(v string) pb.Shape {
	switch {
	case expr.IsNumber(v):
		return pb.Shape_SHAPE_NUMBER
	case v == "true" || v == "false":
		return pb.Shape_SHAPE_YES_NO
	case expr.IsDate(v) && len(v) <= len("2006-01-02T15:04:05.000000000-07:00"):
		return pb.Shape_SHAPE_DATE
	case record.IsProse(v):
		return pb.Shape_SHAPE_PROSE
	}
	return pb.Shape_SHAPE_TEXT
}

// shape is what the values look like: the shape they all have, else text, or prose when many of them are.
func (f *seen) shape() pb.Shape {
	all := 0
	for _, n := range f.shapes {
		all += n
	}
	for s, n := range f.shapes {
		if n == all {
			return pb.Shape(s) //nolint:gosec // one of six
		}
	}
	if 4*f.shapes[pb.Shape_SHAPE_PROSE] >= all {
		return pb.Shape_SHAPE_PROSE
	}
	return pb.Shape_SHAPE_TEXT
}

// repeats is how many records there are for each different value.
func (f *seen) repeats() float64 { return float64(f.in) / float64(max(1, len(f.values))) }

// often are the most frequent values.
func (f *seen) often(n int) []*pb.Often {
	vs := slices.SortedFunc(maps.Keys(f.values), func(a, b string) int {
		return cmp.Or(cmp.Compare(f.values[b], f.values[a]), cmp.Compare(a, b))
	})
	var out []*pb.Often
	for _, v := range vs[:min(n, len(vs))] {
		out = append(out, &pb.Often{Value: shortened(v), Records: basic.Int32(f.values[v])})
	}
	return out
}

// sorted are the fields in the order that a person looks for them: those that most records have first, and of those the
// ones that lie less deep.
func (v *view) sorted() []*seen {
	return slices.SortedFunc(maps.Values(v.fields), func(a, b *seen) int {
		return cmp.Or(cmp.Compare(b.in, a.in), cmp.Compare(depth(a.path), depth(b.path)), cmp.Compare(a.path, b.path))
	})
}

// depth is how deep a field lies.
func depth(path string) int { return strings.Count(path, ".") + strings.Count(path, "[]") }

// mostShown is how many characters of a value a list shows.
const mostShown = 200

// shortened is a value as a list shows it.
func shortened(v string) string {
	if r := []rune(v); len(r) > mostShown {
		return string(r[:mostShown]) + "…"
	}
	return v
}

//nolint:gosec // capped

// What the domain reports about its work, besides the requests and jobs that are measured elsewhere.

// report counts a record that was written to the graph, or taken out of it when its kind is off, the items of its lists
// and the links to other records in it. A link without its record leads to a thing with the name that the field has.
func report(e Entry, on bool) {
	outcome := "written"
	if !on {
		outcome = "removed"
	}
	telemetry.Count("argus.records.written", 1, map[string]string{"outcome": outcome})
	n, items := map[string]int{}, 0
	for _, t := range e.Things {
		switch {
		case t.Rule.Item():
			items++
		case t.Rule.Of == "":
		case t.Entity != "" || t.Self:
			n["found"]++
		default:
			n["open"]++
		}
	}
	if items > 0 {
		telemetry.Count("argus.records.items", float64(items), nil)
	}
	for outcome, links := range n {
		telemetry.Count("argus.records.links", float64(links), map[string]string{"outcome": outcome})
	}
}

// What argus proposes for a kind of record, from the names of its fields and from how their values come again. An
// object with a name or an id, such as host: {name, ip}, is a thing, and what stays the same for it is a fact about it.
// A field called severity or status, or one with a few values that come again and again, is a fact about the record.
// All else stays on the record. The rules are few on purpose: a graph with every field in it helps nobody, and every
// field can be filtered anyway.

const (
	mostThings   = 6  // fields that name things
	mostFacts    = 8  // facts about the record
	mostAbout    = 3  // facts about each thing
	fewValues    = 12 // up to so many different values make a field one that sorts records
	longestName  = 80 // characters that the name of a thing has
	deepest      = 3  // objects that a field may lie in
	mostFactText = 60 // characters that the value of a fact has
)

// words is a set of lower-case words.
type words map[string]bool

// wordsOf makes a set of the words of a text.
func wordsOf(text string) words {
	out := words{}
	for w := range strings.FieldsSeq(text) {
		out[w] = true
	}
	return out
}

var (
	// naming are the names of the fields that say what an object is called, the best one first.
	naming = strings.Fields("name fullname displayname title hostname username login handle email label id key code " +
		"number uuid")
	// wrappers are objects that hold the fields of a record and are no things themselves.
	wrappers = wordsOf("data meta metadata attributes attrs details detail payload fields properties props source " +
		"body info labels context event record item result response request extra custom params")
	// things are the words for fields that name a thing with nothing but its name.
	things = wordsOf("host hostname machine server node instance device user username account login customer client " +
		"company organization organisation vendor supplier partner product application app service " +
		"component repository repo project team department owner assignee reporter author manager " +
		"employee contact rule policy cluster database city country office site location campaign " +
		"order contract invoice ticket")
	// persons are those of them that say which part a person plays.
	persons = wordsOf("owner assignee reporter author manager employee contact")
	// factual are the words for fields that people sort records by.
	factual = wordsOf("severity status state priority level type category class outcome result action environment " +
		"env region zone stage phase risk score verdict decision impact urgency reason tactic " +
		"technique plan tier amount total price currency version protocol method resolution")
	// setWords say nothing about what the records of a file are.
	setWords = wordsOf("export exports dump data all new records record list items item output out file files json " +
		"jsonl sample samples test latest full part batch upload db backup raw input final copy my the " +
		"of from")

	ending = regexp.MustCompile(`(?i)[ _-]?(name|id|key|code|number|uuid|login|email)$`)
	hash   = regexp.MustCompile(`^[0-9a-fA-F-]{16,}$`)
	link   = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://`)
	ip     = regexp.MustCompile(`^(\d{1,3}\.){3}\d{1,3}$|^[0-9a-fA-F:]+:[0-9a-fA-F:]+$`)
)

// split writes a name of the code kind as words: src_ip, srcIp and src-ip are all "src ip".
func split(name string) string {
	var b strings.Builder
	last := ' '
	for _, r := range name {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			r = ' '
		case unicode.IsUpper(r) && (unicode.IsLower(last) || unicode.IsDigit(last)):
			b.WriteRune(' ')
		}
		b.WriteRune(r)
		last = r
	}
	return strings.ToLower(strings.Join(strings.Fields(b.String()), " "))
}

// lastWord is the last word of a text.
func lastWord(s string) string { return s[strings.LastIndex(s, " ")+1:] }

// singular is a word for one of many.
func singular(w string) string {
	switch {
	case strings.HasSuffix(w, "ies") && len(w) > 4:
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "sses"), strings.HasSuffix(w, "xes"), strings.HasSuffix(w, "ches"),
		strings.HasSuffix(w, "shes"):
		return w[:len(w)-2]
	case strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") &&
		!strings.HasSuffix(w, "is") && len(w) > 3:
		return w[:len(w)-1]
	}
	return w
}

// className is words as the name of a class: the last one in the singular, the first letter large.
func className(s string) string {
	if s == "" {
		return ""
	}
	last := lastWord(s)
	s = s[:len(s)-len(last)] + singular(last)
	if last == "ip" {
		return "IP address"
	}
	r, n := utf8.DecodeRuneInString(s)
	return fitting(string(unicode.ToUpper(r)) + s[n:])
}

// kindNames are what the records could be called, the best one first: what their file or source is called, then a type
// that they all have.
func (v *view) kindNames() []string {
	var out []string
	from := ""
	if len(v.some) > 0 {
		from = store.Str(v.some[0], "source_ref")
	}
	if name := setName(from); name != "" {
		out = append(out, name)
	}
	for _, path := range []string{"record_type", "event_type", "object_type", "doc_type", "type", "kind", "@type",
		"object", "event.type", "event.kind"} {
		f := v.fields[path]
		if f == nil || f.in < v.n || len(f.values) != 1 {
			continue
		}
		for value := range f.values {
			if s := split(value); s != "" && len(s) <= mostFactText && !hash.MatchString(value) {
				out = append(out, className(s))
			}
		}
	}
	return append(out, "Record")
}

// setName is what the reference of a source says its records are: alerts for upload:alerts-2026-12.json#12 and for
// alerts/12. It is empty when the reference says nothing.
func setName(ref string) string {
	ref = strings.TrimPrefix(ref, "upload:")
	ref, _, cut := strings.Cut(ref, "#")
	if !cut {
		at := strings.LastIndex(ref, "/")
		if at < 0 {
			return ""
		}
		ref = ref[:at]
	}
	ref = ref[strings.LastIndex(ref, "/")+1:]
	if at := strings.Index(ref, "."); at > 0 {
		ref = ref[:at]
	}
	var said []string
	for w := range strings.FieldsSeq(split(ref)) {
		if !setWords[w] && !strings.ContainsFunc(w, unicode.IsDigit) && utf8.RuneCountInString(w) > 1 {
			said = append(said, w)
		}
	}
	return className(strings.Join(said[:min(3, len(said))], " "))
}

// freeName is the first name that no kind has, else the first one with a number.
func freeName(names []string, ks []*kind) string {
	taken := func(name string) bool {
		return slices.ContainsFunc(ks, func(k *kind) bool { return strings.EqualFold(k.name, name) })
	}
	for _, n := range names {
		if !taken(n) {
			return n
		}
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s %d", names[0], i); !taken(n) {
			return n
		}
	}
}

// nameField is the field that says what a record is called, empty when its title does.
func (v *view) nameField() string {
	for _, path := range []string{"title", "name", "subject", "summary", "headline"} {
		if f := v.fields[path]; f != nil && 2*f.in >= v.n {
			return path
		}
	}
	return ""
}

// rules are the rules that argus proposes.
func (v *view) rules() []Rule {
	out := v.thingRules()
	for _, t := range slices.Clone(out) {
		out = append(out, v.aboutRules(t, out)...)
	}
	out = append(out, v.itemRules(out)...)
	return append(out, v.factRules(out)...)
}

// taken tells whether a field has a rule.
func taken(rs []Rule, path string) bool {
	return slices.ContainsFunc(rs, func(r Rule) bool { return r.Field == path })
}

// candidate is a field that could name a thing, with the class it would have.
type candidate struct {
	f     *seen
	class string
	of    string // what is named: the object, or the field itself
	rank  int    // of the name among those of the same thing, the smallest one is best
}

// thingRules finds the fields that name things.
func (v *view) thingRules() []Rule {
	best := map[string]candidate{}
	var order []string
	for _, f := range v.sorted() {
		c, ok := v.names(f)
		if !ok {
			continue
		}
		was, there := best[c.of]
		if !there {
			order = append(order, c.of)
		}
		if !there || c.rank < was.rank && 2*f.in >= was.f.in {
			best[c.of] = c
		}
	}
	order = slices.DeleteFunc(order, func(of string) bool { return v.part(best, of) })
	slices.SortStableFunc(order, func(a, b string) int {
		x, y := best[a], best[b]
		return cmp.Or(cmp.Compare(y.f.in, x.f.in), cmp.Compare(y.f.repeats(), x.f.repeats()))
	})
	var out []Rule
	for _, of := range order[:min(len(order), mostThings)] {
		c := best[of]
		out = append(out, Rule{Field: c.f.path, Goes: thing, Name: c.class})
	}
	return out
}

// part tells whether a candidate lies in the object of another one and is always the same for it, such as the system of
// a host. It says something about that thing then and is none of its own.
func (v *view) part(best map[string]candidate, of string) bool {
	path := best[of].f.path
	for other, c := range best {
		if other != of && record.Parent(c.f.path) == other && strings.HasPrefix(path, other+".") &&
			v.settled(c.f.path, path) {
			return true
		}
	}
	return false
}

// names tells whether a field names a thing, and which.
func (v *view) names(f *seen) (candidate, bool) {
	s := f.shape()
	if f.in < 2 || depth(f.path) > deepest || f.words > 6 || s != pb.Shape_SHAPE_TEXT && s != pb.Shape_SHAPE_NUMBER {
		return candidate{}, false
	}
	last, object := split(record.Last(f.path)), split(record.Last(record.Parent(f.path)))
	if at := slices.Index(naming, strings.ReplaceAll(last, " ", "")); at >= 0 && object != "" && !wrappers[object] {
		return candidate{f: f, rank: at, of: record.Parent(f.path), class: className(object)}, f.fits() &&
			(s != pb.Shape_SHAPE_NUMBER || strings.HasSuffix(last, "id") || last == "number")
	}
	return f.named(last)
}

// named tells whether a field outside the object of a thing names one by its own name, such as hostname, src_ip or
// customer_id.
func (f *seen) named(last string) (candidate, bool) {
	c := candidate{f: f}
	word, stem := lastWord(last), strings.TrimSpace(ending.ReplaceAllString(last, ""))
	switch {
	case things[last] || things[word]:
		c.of, c.class = f.path, className(word)
	case word == "ip" && f.are(ip):
		c.of, c.class = f.path, "IP address"
	case stem != last && things[lastWord(stem)]:
		c.of, c.class = strings.TrimSuffix(f.path, record.Last(f.path))+stem, className(lastWord(stem))
		c.rank = slices.Index(naming, lastWord(last))
	default:
		return c, false
	}
	if persons[strings.ToLower(c.class)] {
		c.class = "Person"
	}
	return c, f.fits()
}

// fits tells whether the values could be names: short ones that are no addresses of pages and no hashes.
func (f *seen) fits() bool {
	for v := range f.values {
		if utf8.RuneCountInString(v) > longestName || link.MatchString(v) {
			return false
		}
	}
	return !f.are(hash) || f.repeats() >= 2
}

// are tells whether every value has a form.
func (f *seen) are(form *regexp.Regexp) bool {
	for v := range f.values {
		if !form.MatchString(v) {
			return false
		}
	}
	return len(f.values) > 0
}

// aboutRules finds what the object of a thing says about it: the fields in it that have the same value
// whenever the thing comes again.
func (v *view) aboutRules(t Rule, have []Rule) []Rule {
	object := record.Parent(t.Field)
	if object == "" || wrappers[split(record.Last(object))] || strings.Contains(t.Field, "[]") {
		return nil
	}
	var out []Rule
	for _, f := range v.sorted() {
		if len(out) == mostAbout {
			break
		}
		if !f.called() || !strings.HasPrefix(f.path, object+".") || taken(have, f.path) ||
			2*f.in < v.fields[t.Field].in || !f.short() ||
			f.listed || f.shape() == pb.Shape_SHAPE_DATE || !v.settled(t.Field, f.path) {
			continue
		}
		out = append(out, Rule{Field: f.path, Goes: fact, Name: aboutName(f.path[len(object)+1:]), About: t.Field,
			Range: f.datatype()})
	}
	return out
}

// itemRules finds the lists whose items are things of their own. The values prove it: something else stands beside the
// same thing in another record, such as another repaired version beside the same package. It is then neither about the
// thing nor about the record. What is always the same for one of the things in the list, such as the mail address of a
// guest, proves nothing.
func (v *view) itemRules(have []Rule) []Rule {
	var out []Rule
	for _, t := range have {
		list := listOf(t.Field)
		if !t.Thing() || list == "" || taken(have, list) || taken(out, list) {
			continue
		}
		var facts []Rule
		for _, path := range v.differing(t.Field) {
			if len(facts) < mostAbout && !taken(have, path) && v.differsForAll(have, list, path) {
				facts = append(facts, Rule{Field: path, Goes: fact, Name: aboutName(path[len(list)+1:]),
					Range: v.fields[path].datatype()})
			}
		}
		if len(facts) > 0 {
			out = append(append(out, Rule{Field: list, Goes: item, Name: itemName(list, t.Name)}), facts...)
		}
	}
	return out
}

// differsForAll tells whether a field differs for each of the things that the items of a list name.
func (v *view) differsForAll(have []Rule, list, path string) bool {
	return !slices.ContainsFunc(have, func(t Rule) bool {
		return t.Thing() && listOf(t.Field) == list && !slices.Contains(v.differing(t.Field), path)
	})
}

// listOf is the innermost list of objects that a field lies in, empty when there is none.
func listOf(field string) string {
	if at := strings.LastIndex(field, "[]."); at >= 0 {
		return field[:at+2]
	}
	return ""
}

// differing are the fields that have different values in the items with the same value of a field, those that people
// sort by first.
func (v *view) differing(name string) []string {
	if out, known := v.beside[name]; known {
		return out
	}
	list := listOf(name)
	of := map[string]map[string]string{}
	differ := map[string]bool{}
	for _, r := range v.some {
		items, _ := store.Map(r, "items")[list].([]any)
		for _, i := range items {
			texts, _ := i.(map[string]any)
			names := basic.Strings(texts[name[len(list)+1:]])
			if len(names) != 1 {
				continue
			}
			if of[names[0]] == nil {
				of[names[0]] = map[string]string{}
			}
			compare(texts, of[names[0]], differ)
		}
	}
	var out []string
	for _, f := range v.sorted() {
		if strings.HasPrefix(f.path, list+".") && differ[f.path[len(list)+1:]] && listOf(f.path) == list &&
			f.called() && f.short() {
			out = append(out, f.path)
		}
	}
	slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(rankOf(a), rankOf(b)) })
	v.beside[name] = out
	return out
}

// compare notes the fields of an item that have another value than they had before, and remembers the values.
func compare(texts map[string]any, was map[string]string, differ map[string]bool) {
	for path, t := range texts {
		value := strings.Join(basic.Strings(t), "\n")
		if before, there := was[path]; there && before != value {
			differ[path] = true
		}
		was[path] = value
	}
}

// rankOf puts the fields that people sort by before the others.
func rankOf(path string) int {
	if factual[lastWord(split(record.Last(path)))] {
		return 0
	}
	return 1
}

// itemName is the class of the items of a list, which is another one than that of the thing they name: Affected
// package for affected[], and Product item for a list that is only called items.
func itemName(list, of string) string {
	word := split(record.Last(list))
	one := singular(lastWord(word))
	switch {
	case wrappers[one] || setWords[one] || strings.EqualFold(className(word), of):
		return fitting(of + " item")
	case one == lastWord(word):
		return className(word + " " + strings.ToLower(of))
	}
	return className(word)
}

// aboutName is what a fact about a thing is called, by its path in the object of the thing: os for os.name.
func aboutName(path string) string {
	name := split(path)
	if short := strings.TrimSuffix(name, " name"); strings.Contains(path, ".") {
		return fitting(short)
	}
	return fitting(name)
}

// fitting is a name cut to the length that names may have.
func fitting(name string) string {
	if r := []rune(name); len(r) > mostLetters {
		return strings.TrimSpace(string(r[:mostLetters]))
	}
	return name
}

// settled tells whether a field has one value for each value of another one, and some of those come again, so that it
// is not by chance.
func (v *view) settled(name, path string) bool {
	of, again := map[string]string{}, false
	for _, r := range v.some {
		fields := store.Map(r, "fields")
		names, values := basic.Strings(fields[name]), basic.Strings(fields[path])
		if len(names) != 1 || len(values) != 1 {
			continue
		}
		was, there := of[names[0]]
		if there && was != values[0] {
			return false
		}
		again = again || there
		of[names[0]] = values[0]
	}
	return again
}

// short tells whether the values are short enough for facts.
func (f *seen) short() bool {
	for v := range f.values {
		if utf8.RuneCountInString(v) > mostFactText || link.MatchString(v) {
			return false
		}
	}
	return f.shape() != pb.Shape_SHAPE_PROSE && !f.are(hash)
}

// datatype is the range of the property that the values are facts of.
func (f *seen) datatype() string {
	switch f.shape() {
	case pb.Shape_SHAPE_NUMBER:
		return "number"
	case pb.Shape_SHAPE_DATE:
		return "date"
	case pb.Shape_SHAPE_YES_NO:
		return "boolean"
	}
	return "string"
}

// factRules finds the facts about the record itself.
func (v *view) factRules(have []Rule) []Rule {
	var known, sorting []Rule
	for _, f := range v.sorted() {
		if !f.called() || taken(have, f.path) || 5*f.in < v.n || f.in < 2 || depth(f.path) > deepest || !f.short() ||
			f.shape() == pb.Shape_SHAPE_DATE || v.belongs(have, f.path) {
			continue
		}
		r := Rule{Field: f.path, Goes: fact, Name: factName(f.path), Range: f.datatype()}
		if slices.ContainsFunc(slices.Concat(known, sorting), func(o Rule) bool { return o.Name == r.Name }) {
			continue
		}
		switch {
		case factual[lastWord(split(record.Last(f.path)))]:
			known = append(known, r)
		case f.sorts(v.n):
			sorting = append(sorting, r)
		}
	}
	out := slices.Concat(known, sorting)
	return out[:min(len(out), mostFacts)]
}

// sorts tells whether people could sort records by the field: it has a few values that come again and again.
func (f *seen) sorts(n int) bool {
	s := f.shape()
	return n >= 10 && 2*f.in >= n && len(f.values) >= 2 && len(f.values) <= fewValues && f.repeats() >= 5 &&
		depth(f.path) <= 1 && (s == pb.Shape_SHAPE_TEXT || s == pb.Shape_SHAPE_YES_NO)
}

// belongs tells whether a field lies in the object of a thing or in an item, so that it is not about the record.
func (*view) belongs(have []Rule, path string) bool {
	return slices.ContainsFunc(have, func(r Rule) bool {
		if r.Item() {
			return strings.HasPrefix(path, r.Field+".")
		}
		object := record.Parent(r.Field)
		return r.Thing() && object != "" && !wrappers[split(record.Last(object))] && strings.HasPrefix(path, object+".")
	})
}

// called tells whether the name of a field has a letter or a digit, which what it says needs to be called something.
func (f *seen) called() bool { return split(record.Last(f.path)) != "" }

// factName is what a fact is called: the name of its field, with that of its object in front unless that only wraps
// the record.
func factName(path string) string {
	path = strings.TrimSuffix(path, "[]")
	name, object := split(record.Last(path)), split(record.Last(record.Parent(path)))
	if object != "" && !wrappers[object] {
		name = object + " " + name
	}
	return fitting(name)
}

// linkName is what the link from a record to a thing is called: the words of the field without the part that only says
// that it is a name.
func linkName(path string) string {
	path = strings.TrimSuffix(path, "[]")
	last := split(record.Last(path))
	stem := strings.TrimSpace(ending.ReplaceAllString(last, ""))
	parent := record.Parent(path)
	if parent != "" && (stem == "" || slices.Contains(naming, strings.ReplaceAll(last, " ", ""))) {
		return factName(parent)
	}
	return factName(strings.TrimSuffix(path, record.Last(path)) + cmp.Or(stem, last))
}

// linkIn is linkName for a field that lies in an item of a list, where the name of the list says nothing new.
func linkIn(list, path string) string {
	if list == "" {
		return linkName(path)
	}
	name := path[len(list)+1:]
	if record.Parent(name) == "" && slices.Contains(naming, strings.ReplaceAll(split(record.Last(name)), " ", "")) {
		return singular(split(record.Last(list)))
	}
	return linkName(name)
}

// Keeping the links between kinds right. Links are proposed again when a kind came or grew, and the records that point
// to another one are written again when that one enters the graph or leaves it. Until the other record is there, a link
// leads to a thing with the name that the field has.

// linksKey is where the store of a scope keeps which kinds were compared last.
const linksKey = "records.links"

// kindOfID is the kind with an id, nil when there is none.
func kindOfID(ks []*kind, id string) *kind {
	if i := slices.IndexFunc(ks, func(k *kind) bool { return k.id == id }); i >= 0 {
		return ks[i]
	}
	return nil
}

// sample looks at the newest records of a kind.
func (k *kind) sample(ctx context.Context, st *store.Store, n int) (*view, error) {
	some, _, err := bounded(ctx, st, store.Query{Where: expr.Eq("kind_id", k.id),
		Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")}, Limit: n}, mostFieldsRead)
	return look(some), err
}

// stored finds values among all records of a kind.
func stored(ctx context.Context, st *store.Store) finder {
	return func(to *kind, by string, values []string) (int, bool, error) {
		got, err := st.Rows(ctx, rows, store.Query{Where: expr.And(expr.Eq("kind_id", to.id),
			expr.Listed{Col: "fields", Name: by, Test: expr.Is, Vals: values}), Limit: 2 * len(values)})
		n, several := among(got, by, values)
		return n, several, err
	}
}

// among counts the values that records have in a field, and tells whether two of them share one.
func among(some []store.Row, by string, values []string) (int, bool) {
	seen, several := map[string]bool{}, false
	for _, r := range some {
		for _, v := range basic.Strings(store.Map(r, "fields")[by]) {
			if slices.Contains(values, v) {
				several = several || seen[v]
				seen[v] = true
			}
		}
	}
	return len(seen), several
}

// refer proposes the links between the kinds, unless they are those that it compared last. It
// keeps only the counts of the records it looks at, which are much smaller than the records.
func (*Service) refer(ctx context.Context, st *store.Store, ks []*kind) error {
	now := signature(ks)
	if was, err := st.KVGet(ctx, linksKey, ""); err != nil || was == now {
		return err
	}
	views := map[*kind]*view{}
	var to []*kind
	for _, k := range ks {
		v, err := k.sample(ctx, st, linkSample)
		if err != nil {
			return err
		}
		for _, f := range v.sorted() {
			if listOf(f.path) != "" && f.points() {
				v.differing(f.path)
			}
		}
		v.some, views[k] = nil, v
		if k.active {
			to = append(to, k)
		}
	}
	for _, k := range ks {
		if !k.proposed() {
			continue
		}
		links, err := views[k].links(k, to, views, stored(ctx, st))
		if err != nil {
			return err
		}
		if err := k.propose(ctx, st, views[k].linked(k.base, links)); err != nil {
			return err
		}
	}
	return st.KVSet(ctx, linksKey, now)
}

// propose gives a kind other rules. Those that it had keep their places in the ontology.
func (k *kind) propose(ctx context.Context, st *store.Store, rules []Rule) error {
	for i, r := range rules {
		if at := slices.IndexFunc(k.rules, r.same); at >= 0 {
			rules[i] = k.rules[at]
		}
	}
	if slices.Equal(k.rules, rules) {
		return nil
	}
	was := k.version
	k.rules = rules
	k.version++
	return k.keep(ctx, st, was)
}

// ordered puts the kinds that others lead to before those others, so that most links find their record at once.
func ordered(ks []*kind) []*kind {
	var out []*kind
	met := map[*kind]bool{}
	var visit func(k *kind)
	visit = func(k *kind) {
		if k == nil || met[k] {
			return
		}
		met[k] = true
		for _, r := range k.rules {
			visit(kindOfID(ks, r.Of))
		}
		out = append(out, k)
	}
	for _, k := range ks {
		visit(k)
	}
	return out
}

// lead gives the links of a kind the classes of the kinds they lead to. Those come first, so they have theirs.
func (k *kind) lead(ks []*kind) {
	for i := range k.rules {
		if r := &k.rules[i]; r.Class == "" {
			if to := kindOfID(ks, r.Of); to != nil {
				r.Name, r.Class = to.name, to.class
			}
		}
	}
}

// find gives the things of an entry that are records of their own the entities of those. A value that several records
// have names none of them.
func (*Service) find(ctx context.Context, st *store.Store, e *Entry) error {
	for i := range e.Things {
		t := &e.Things[i]
		if t.Rule.Of == "" {
			continue
		}
		got, err := st.Rows(ctx, rows, store.Query{Cols: []string{"id", "entity_id"}, Limit: 2, Where: expr.And(
			expr.Eq("kind_id", t.Rule.Of),
			expr.Listed{Col: "fields", Name: t.Rule.By, Test: expr.Is, Vals: []string{t.Line.Value}})})
		if err != nil {
			return err
		}
		if len(got) == 1 {
			t.Entity, t.Self = store.Str(got[0], "entity_id"), store.Str(got[0], "id") == e.Doc.ID
		}
	}
	return nil
}

// touch marks the records that point to some others, so that they are written again. It tells whether there are any.
func touch(ctx context.Context, st *store.Store, ks []*kind, others []store.Row) (bool, error) {
	any := false
	for _, k := range ks {
		for _, r := range k.rules {
			var values []string
			for _, o := range others {
				if r.Of != "" && store.Str(o, "kind_id") == r.Of {
					values = append(values, basic.Strings(store.Map(o, "fields")[r.By])...)
				}
			}
			if len(values) == 0 {
				continue
			}
			n, err := st.Update(ctx, rows, expr.And(expr.Eq("kind_id", k.id), expr.Ne("applied", ""),
				expr.Listed{Col: "fields", Name: r.Field, Test: expr.Is, Vals: values}), "", store.Row{"applied": ""})
			if err != nil {
				return false, err
			}
			any = any || n > 0
		}
	}
	return any, nil
}

// renamed tells whether a field that others point to has another value in the newer text of a record.
func renamed(ks []*kind, was, now store.Row) bool {
	return slices.ContainsFunc(ks, func(k *kind) bool {
		return slices.ContainsFunc(k.rules, func(r Rule) bool {
			return r.Of != "" && r.Of == store.Str(was, "kind_id") && !slices.Equal(
				basic.Strings(store.Map(was, "fields")[r.By]), basic.Strings(store.Map(now, "fields")[r.By]))
		})
	})
}

// What people do with the kinds: look at them, correct where a field goes, switch a kind off, and make a kind of a
// record that they think there are more of. A change counts at once for new records and is applied to the old ones in
// the background.

const (
	mostRules   = 100
	mostLetters = 100 // characters of a name
)

// Kinds lists the kinds of a scope, the one with the most records first.
func (s *Service) Kinds(ctx context.Context, sc scope.Scope) (*pb.ListKindsResponse, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	ks, err := allKinds(ctx, st)
	if err != nil {
		return nil, err
	}
	out := &pb.ListKindsResponse{}
	if out.Kinds, err = s.messages(ctx, st, ks); err != nil {
		return nil, err
	}
	slices.SortStableFunc(out.Kinds, func(a, b *pb.Kind) int { return cmp.Compare(b.Records, a.Records) })
	all, err := st.Count(ctx, rows, nil)
	if err != nil {
		return nil, err
	}
	unsorted, err := st.Count(ctx, rows, expr.IsNull("kind_id"))
	out.Records, out.Unsorted = basic.Int32(all), basic.Int32(unsorted)
	return out, err
}

// goes are the places of the rules as messages have them.
var goes = map[string]pb.Goes{thing: pb.Goes_GOES_THING, fact: pb.Goes_GOES_FACT, item: pb.Goes_GOES_ITEM}

// messages writes kinds as messages, with the names that their classes and properties have in the ontology now.
func (s *Service) messages(ctx context.Context, st *store.Store, ks []*kind) ([]*pb.Kind, error) {
	var ids []string
	for _, k := range ks {
		ids = append(ids, k.class)
		for _, r := range k.rules {
			ids = append(ids, r.named())
		}
	}
	called, err := s.Graph.Called(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*pb.Kind, len(ks))
	for i, k := range ks {
		m := &pb.Kind{Id: k.id, Name: cmp.Or(called[k.class], k.name), NameField: k.nameField, Active: k.active,
			Author: k.author, Note: k.note, OfTexts: k.form != nil}
		n, err := st.Count(ctx, rows, expr.Eq("kind_id", k.id))
		if err != nil {
			return nil, err
		}
		todo, err := st.Count(ctx, rows, k.outdated())
		if err != nil {
			return nil, err
		}
		m.Records, m.Waiting = basic.Int32(n), basic.Int32(todo)
		for _, r := range k.rules {
			m.Rules = append(m.Rules, &pb.Rule{Field: r.Field, Goes: goes[r.Goes],
				Name: cmp.Or(called[r.named()], r.Name), About: r.About, People: r.People,
				RecordKind: r.Of, RecordField: r.By})
		}
		out[i] = m
	}
	return out, nil
}

// named is the id of what gives the rule its name: the class of a thing or of items, the property of a fact.
func (r Rule) named() string {
	if r.Fact() {
		return r.Property
	}
	return r.Class
}

// Set changes a kind, or makes one of the records that are like a given one.
func (s *Service) Set(ctx context.Context, sc scope.Scope, m *pb.SetKindRequest, by *commonv1.Author) (
	*pb.SetKindResponse, error) {
	c, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := &pb.SetKindResponse{}
	err = st.Exclusive(c, lock, func(c context.Context) error {
		var k *kind
		var err error
		if m.Like != "" {
			if k, err = s.found(c, st, m.Like); err == nil {
				k.author = by
			}
		} else {
			k, err = s.changed(c, st, m.Kind, by, out)
		}
		if err != nil {
			return err
		}
		if err := k.save(c, st); err != nil {
			return err
		}
		ms, err := s.messages(c, st, []*kind{k})
		if err != nil {
			return err
		}
		out.Kind = ms[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, s.soon(ctx, sc)
}

// changed reads a kind and gives it what somebody asks for. The kind before goes into the answer. One that is again as
// argus proposed it, such as after an undo, is one of argus, which then goes on learning it.
func (s *Service) changed(ctx context.Context, st *store.Store, m *pb.Kind, by *commonv1.Author,
	out *pb.SetKindResponse) (*kind, error) {
	r, err := st.Get(ctx, kinds, m.GetId())
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fault.NotFound("there is no kind %q", m.GetId())
	}
	k := kindIn(r)
	before, err := s.messages(ctx, st, []*kind{k})
	if err != nil {
		return nil, err
	}
	out.Before = before[0]
	rules, err := rulesOf(m.Rules, k.rules, before[0].Rules)
	if err != nil {
		return nil, err
	}
	ks, err := allKinds(ctx, st)
	if err != nil {
		return nil, err
	}
	if err := k.joined(ctx, st, rules, ks); err != nil {
		return nil, err
	}
	name, err := named("a kind", m.Name)
	if err != nil {
		return nil, err
	}
	if name != before[0].Name {
		k.name, k.class = name, ""
		if err := k.recalled(ctx, st, ks); err != nil {
			return nil, err
		}
		unnamed(rules, k.id)
	}
	k.rules, k.nameField, k.active, k.note = rules, record.Key(m.NameField), m.Active, ""
	k.version++
	if err := k.ranged(ctx, st); err != nil {
		return nil, err
	}
	if err := k.itemized(ctx, st); err != nil {
		return nil, err
	}
	k.author = by
	if name != before[0].Name {
		return k, nil
	}
	return k, k.returned(ctx, st)
}

// returned makes a kind one of argus again when it is as argus proposed it.
func (k *kind) returned(ctx context.Context, st *store.Store) error {
	if !k.active || k.form != nil || !k.asProposed() {
		return nil
	}
	view, err := k.sample(ctx, st, sampleSize)
	if err != nil || view.nameField() != k.nameField {
		return err
	}
	k.author = argus
	for i := range k.rules {
		k.rules[i].People = false
	}
	return nil
}

// asProposed tells whether the rules are those that argus proposes: the ones from the fields of the kind, where its own
// links to other kinds may have taken the place of some.
func (k *kind) asProposed() bool {
	links := false
	for _, r := range k.rules {
		links = links || r.Of != ""
		known := r.Of != "" || slices.ContainsFunc(k.base, r.same)
		if r.Of != "" && r.People || !known && (r.People || !k.linkedIn(r)) {
			return false
		}
	}
	return !slices.ContainsFunc(k.base, func(b Rule) bool {
		return !taken(k.rules, b.Field) && (!links || !b.Thing())
	})
}

// linkedIn tells whether a rule is about a list whose items name records, which argus proposes along with the link.
func (k *kind) linkedIn(r Rule) bool {
	list := cmp.Or(listOf(r.Field), r.Field)
	return slices.ContainsFunc(k.rules, func(o Rule) bool { return o.Of != "" && listOf(o.Field) == list })
}

// joined finds the kinds that new rules lead to, and the fields of them that the values are in.
func (k *kind) joined(ctx context.Context, st *store.Store, rules []Rule, ks []*kind) error {
	for i := range rules {
		r := &rules[i]
		if r.Of == "" || r.Name != "" {
			continue
		}
		to := kindOfID(ks, r.Of)
		if to == nil {
			return fault.Invalid("%s leads to records of the kind %q, which is not there", r.Field, r.Of)
		}
		r.Name = to.name
		if r.By == "" {
			by, err := k.match(ctx, st, r.Field, to)
			if err != nil {
				return err
			}
			r.By = by
		}
		if to.id == k.id && r.By == r.Field {
			return fault.Invalid("%s cannot lead to itself", r.Field)
		}
	}
	return nil
}

// match is the field that tells the records of a kind apart and has the most values of a field of this one.
func (k *kind) match(ctx context.Context, st *store.Store, field string, to *kind) (string, error) {
	mine, err := k.sample(ctx, st, sampleSize)
	if err != nil {
		return "", err
	}
	theirs, err := to.sample(ctx, st, sampleSize)
	if err != nil {
		return "", err
	}
	best, most := "", 0
	if f := mine.fields[field]; f != nil {
		for _, g := range theirs.keys() {
			if to.id == k.id && g.path == field {
				continue
			}
			n, _, err := stored(ctx, st)(to, g.path, f.probe())
			if err != nil {
				return "", err
			}
			if n > most {
				best, most = g.path, n
			}
		}
	}
	if best == "" {
		return "", fault.Invalid("no field of %s has the values of %s, so it leads to none of them", to.name,
			field)
	}
	return best, nil
}

// recalled has the kinds that lead to this one look its class up again, because it has another name now.
func (k *kind) recalled(ctx context.Context, st *store.Store, ks []*kind) error {
	for _, o := range ks {
		if o.id == k.id || !unnamed(o.rules, k.id) {
			continue
		}
		o.version++
		if err := o.save(ctx, st); err != nil {
			return err
		}
	}
	return nil
}

// unnamed takes the class from the rules that lead to a kind, and tells whether there are any.
func unnamed(rules []Rule, to string) bool {
	any := false
	for i := range rules {
		if rules[i].Of == to {
			rules[i].Class, any = "", true
		}
	}
	return any
}

// ranged gives the facts that are new among the rules the datatype that their values have.
func (k *kind) ranged(ctx context.Context, st *store.Store) error {
	if !slices.ContainsFunc(k.rules, func(r Rule) bool { return r.Fact() && r.Range == "" }) {
		return nil
	}
	view, err := k.sample(ctx, st, sampleSize)
	if err != nil {
		return err
	}
	for i, r := range k.rules {
		if !r.Fact() || r.Range != "" {
			continue
		}
		k.rules[i].Range = "string"
		if f := view.fields[r.Field]; f != nil {
			k.rules[i].Range = f.datatype()
		}
	}
	return nil
}

// itemized refuses a new rule for the items of a list that holds no objects, such as a list of words, because each of
// those is a value and not a thing with fields.
func (k *kind) itemized(ctx context.Context, st *store.Store) error {
	if !slices.ContainsFunc(k.rules, func(r Rule) bool { return r.Item() && r.Class == "" }) {
		return nil
	}
	view, err := k.sample(ctx, st, sampleSize)
	if err != nil {
		return err
	}
	for _, r := range k.rules {
		inside := func(path string) bool { return strings.HasPrefix(path, r.Field+".") }
		if r.Item() && r.Class == "" && !slices.ContainsFunc(slices.Collect(maps.Keys(view.fields)), inside) {
			return fault.Invalid("the items of %s have no fields. Let the list name things or be a fact", r.Field)
		}
	}
	return nil
}

// named is a name that somebody gave, without spaces around it.
func named(what, name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len([]rune(name)) > mostLetters {
		return "", fault.Invalid("%s needs a name of at most %d characters", what, mostLetters)
	}
	return name, nil
}

// rulesOf reads the rules of a request. One that says the same as before keeps its place in the ontology and whoever
// set it.
func rulesOf(ms []*pb.Rule, was []Rule, shown []*pb.Rule) ([]Rule, error) {
	if len(ms) > mostRules {
		return nil, fault.Invalid("a kind has at most %d rules", mostRules)
	}
	out := make([]Rule, 0, len(ms))
	thingAt := map[string]bool{}
	for _, m := range ms {
		thingAt[record.Key(m.Field)] = m.Goes == pb.Goes_GOES_THING
	}
	for _, m := range ms {
		r, err := ruleOf(m)
		switch {
		case err != nil:
			return nil, err
		case r.Field == "" || taken(out, r.Field):
			return nil, fault.Invalid("every rule names a field of its own")
		case r.About != "" && !thingAt[r.About]:
			return nil, fault.Invalid("%s is about %s, which names no thing", r.Field, r.About)
		}
		out = append(out, r.kept(was, shown))
	}
	return out, nil
}

// kept is the rule as it was when it says the same. A link says the same whatever name comes with it, because it has
// that of its kind.
func (r Rule) kept(was []Rule, shown []*pb.Rule) Rule {
	for i, o := range was {
		if o.Field != r.Field || o.Goes != r.Goes || o.About != r.About || o.Of != r.Of {
			continue
		}
		if r.Of == "" && shown[i].Name == r.Name || r.Of != "" && (r.By == "" || r.By == o.By) {
			return o
		}
	}
	return r
}

// ruleOf reads one rule of a request.
func ruleOf(m *pb.Rule) (Rule, error) {
	r := Rule{Field: record.Key(strings.TrimSpace(m.Field)), Goes: fact, About: record.Key(m.About), People: true}
	switch m.Goes {
	case pb.Goes_GOES_FACT:
	case pb.Goes_GOES_THING:
		r.Goes, r.About, r.Of, r.By = thing, "", m.RecordKind, record.Key(strings.TrimSpace(m.RecordField))
		if r.Of != "" {
			return r, nil
		}
	case pb.Goes_GOES_ITEM:
		if r.Goes, r.About = item, ""; !strings.HasSuffix(r.Field, "[]") {
			return r, fault.Invalid("%s is no list. Write a list with its brackets, such as lines[]", r.Field)
		}
	default:
		return r, fault.Invalid("say whether %s names a thing, is a fact or has things of its own as items, or leave "+
			"its rule out", r.Field)
	}
	var err error
	r.Name, err = named("the field "+r.Field, m.Name)
	return r, err
}

// found makes a kind of a record and of those without a kind that are like it.
func (s *Service) found(ctx context.Context, st *store.Store, like string) (*kind, error) {
	r, err := st.Get(ctx, rows, like)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fault.NotFound("there is no record %s", like)
	}
	if store.Str(r, "kind_id") != "" {
		return nil, fault.Invalid("this record is of a kind already")
	}
	k := &kind{active: true}
	k.profile.add(store.Map(r, "fields"))
	some := []store.Row{r}
	loose, _, err := bounded(ctx, st, store.Query{Where: expr.And(expr.IsNull("kind_id"), expr.Ne("id", like)),
		Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")}, Limit: mostSorted}, mostFieldsSorted)
	if err != nil {
		return nil, err
	}
	for _, o := range loose {
		if fields := store.Map(o, "fields"); k.profile.like(fields) >= alike {
			k.profile.add(fields)
			some = append(some, o)
		}
	}
	k.author = argus
	return k, join(ctx, st, k, some)
}

// The tables of the records schema, as the store reads them. None of them keeps versions: the documents keep theirs,
// and the graph keeps the history of what the records say.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "records"

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables...)
}

// rows are the records, under the ids of their documents.
var rows = &store.Table{Name: "records", Unversioned: true, Index: []string{"kind_id", "source_ref", "entity_id"},
	Columns: store.Cols("id", store.Text, "source_ref", store.Text, "title", store.Text, "date", store.Moment,
		"stamp", store.Text, "kind_id", store.Text, "fields", store.JSON, "items", store.JSON, "size", store.Integer,
		"applied", store.Text,
		"entity_id", store.Text, "wrote", store.JSON, "older", store.Text, "changed", store.Text,
		"created_at", store.Stamp)}

// kinds are the kinds of records.
var kinds = &store.Table{Name: "kinds", IDPrefix: "knd", Unversioned: true, Columns: store.Cols("id", store.Text,
	"name", store.Text, "class_id", store.Text, "name_field", store.Text, "rules", store.JSON, "base", store.JSON,
	"active", store.Boolean, "version", store.Integer, "profile", store.JSON, "learned", store.Integer,
	"note", store.Text, "form", store.JSON,
	"author_kind", store.Text, "author", store.Text, "created_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{rows, kinds}
