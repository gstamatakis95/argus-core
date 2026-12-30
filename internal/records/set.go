// What people do with the kinds: look at them, correct where a field goes, switch a kind off, and make a kind of a
// record that they think there are more of. A change counts at once for new records and is applied to the old ones in
// the background.

package records

import (
	"cmp"
	"context"
	"slices"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
			to := pb.Goes_GOES_FACT
			if r.Thing() {
				to = pb.Goes_GOES_THING
			}
			m.Rules = append(m.Rules, &pb.Rule{Field: r.Field, Goes: to, Name: cmp.Or(called[r.named()], r.Name),
				About: r.About, People: r.People, RecordKind: r.Of, RecordField: r.By})
		}
		out[i] = m
	}
	return out, nil
}

// named is the id of what gives the rule its name: the class of a thing, the property of a fact.
func (r Rule) named() string {
	if r.Thing() {
		return r.Class
	}
	return r.Property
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
		if r.Of != "" && r.People || r.Of == "" && !slices.ContainsFunc(k.base, r.same) {
			return false
		}
	}
	return !slices.ContainsFunc(k.base, func(b Rule) bool {
		return !taken(k.rules, b.Field) && (!links || !b.Thing())
	})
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
	if !slices.ContainsFunc(k.rules, func(r Rule) bool { return !r.Thing() && r.Range == "" }) {
		return nil
	}
	view, err := k.sample(ctx, st, sampleSize)
	if err != nil {
		return err
	}
	for i, r := range k.rules {
		if r.Thing() || r.Range != "" {
			continue
		}
		k.rules[i].Range = "string"
		if f := view.fields[r.Field]; f != nil {
			k.rules[i].Range = f.datatype()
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
	default:
		return r, fault.Invalid("say whether %s names a thing or is a fact, or leave its rule out", r.Field)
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
