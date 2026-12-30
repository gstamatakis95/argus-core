// Keeping the links between kinds right. Links are proposed again when a kind came or grew, and the records that point
// to another one are written again when that one enters the graph or leaves it. Until the other record is there, a link
// leads to a thing with the name that the field has.

package records

import (
	"context"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
		for _, v := range loose.Strings(store.Map(r, "fields")[by]) {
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
					values = append(values, loose.Strings(store.Map(o, "fields")[r.By])...)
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
				loose.Strings(store.Map(was, "fields")[r.By]), loose.Strings(store.Map(now, "fields")[r.By]))
		})
	})
}
