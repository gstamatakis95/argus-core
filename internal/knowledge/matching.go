// Matching inside the save. The published rules are kept next to the facts. Every transaction that changes the graph
// is matched against them before it commits, and what it matched is written with it: no change is missed, and none
// that was undone is reported. Each save reads the number of the current set, so a rule counts from the next save on.

package knowledge

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/flow"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// ruleSets and ruleMatches are not among Tables: rules belong to a namespace and not to what it knows, so a clone of
// a namespace starts without any.
var (
	ruleSets = &store.Table{Name: "rule_sets", Unversioned: true, Columns: store.Cols("id", store.Text,
		"revision", store.Integer, "defs", store.JSON)}
	ruleMatches = &store.Table{Name: "rule_matches", Unversioned: true, IDPrefix: "mat", Columns: store.Cols(
		"id", store.Text, "rule_id", store.Text, "rule_version", store.Integer, "change", store.JSON,
		"fault", store.Text, "due", store.Stamp, "created_at", store.Stamp)}
)

// The rows of a rule set: its number, which every save reads, the rules, and the names they use.
const (
	setNumber = "number"
	setRules  = "rules"
	setNames  = "names"
)

// Match is a rule that a change started, as it was written with the change.
type Match struct {
	ID      string
	Rule    string
	Version int
	Change  Change
	Data    map[string]any
	Fault   string
	Due     time.Time
	Holds   bool
}

// kept is what a match keeps of the change.
type kept struct {
	Change Change         `json:"change"`
	Data   map[string]any `json:"data"`
	// Holds is set when the change is not new: it held already when a rule was published.
	Holds bool `json:"holds,omitempty"`
}

// setCache holds the rules of each scope at their last known number.
type setCache struct {
	mu   sync.Mutex
	sets map[scope.Scope]numbered
}

// numbered is a set with its number and the names it uses.
type numbered struct {
	n     int64
	set   *flow.Set
	names map[string]string
}

// PublishRules makes a set of rules the one every later save is matched against.
func (k *Knowledge) PublishRules(ctx context.Context, defs []flow.Def) error {
	if _, err := flow.NewSet(defs); err != nil {
		return err
	}
	return k.st.Exclusive(ctx, "rules", func(ctx context.Context) error { return k.putSet(ctx, setRules, defs) })
}

// putSet writes a row of the set and moves the number on.
func (k *Knowledge) putSet(ctx context.Context, id string, v any) error {
	n, err := k.ruleNumber(ctx)
	if err != nil {
		return err
	}
	for id, r := range map[string]store.Row{id: {"revision": n + 1, "defs": v},
		setNumber: {"revision": n + 1, "defs": nil}} {
		done, err := k.st.Update(ctx, ruleSets, expr.Eq("id", id), "", r)
		if err != nil {
			return err
		}
		if done == 0 {
			r["id"] = id
			if _, err := k.st.Insert(ctx, ruleSets, r); err != nil {
				return err
			}
		}
	}
	return nil
}

// ruleNumber is the number of the current set, 0 when none was published.
func (k *Knowledge) ruleNumber(ctx context.Context) (int64, error) {
	rows, err := k.st.Rows(ctx, ruleSets, store.Query{Where: expr.Eq("id", setNumber)})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return store.Int(rows[0], "revision"), nil
}

// published is the current set, empty when there is none.
func (k *Knowledge) published(ctx context.Context) (numbered, error) {
	n, err := k.ruleNumber(ctx)
	if err != nil || n == 0 {
		return numbered{}, err
	}
	c := k.st.Shared("rules", func() any { return &setCache{sets: map[scope.Scope]numbered{}} }).(*setCache)
	c.mu.Lock()
	have := c.sets[k.st.Scope()]
	c.mu.Unlock()
	if have.n == n {
		return have, nil
	}
	have = numbered{n: n}
	rows, err := k.st.Rows(ctx, ruleSets, store.Query{Where: expr.Eq("id", setRules)})
	if err != nil {
		return numbered{}, err
	}
	var defs []flow.Def
	if len(rows) > 0 {
		b, err := json.Marshal(rows[0]["defs"])
		if err != nil {
			return numbered{}, err
		}
		if err := json.Unmarshal(b, &defs); err != nil {
			return numbered{}, err
		}
	}
	if have.set, err = flow.NewSet(defs); err != nil {
		return numbered{}, err
	}
	names, err := k.readNames(ctx)
	if err != nil {
		return numbered{}, err
	}
	have.names = names.of
	c.mu.Lock()
	c.sets[k.st.Scope()] = have
	c.mu.Unlock()
	return have, nil
}

// watcher matches what a transaction changed, and calls matched once a match is saved.
func (k *Knowledge) watcher(matched func(ctx context.Context, s scope.Scope)) store.Watcher {
	return func(ctx context.Context, st *store.Store, changed []store.Changed) (func(context.Context), error) {
		b, err := k.For(ctx, st.Scope())
		if err != nil {
			return nil, err
		}
		n, err := b.match(ctx, changed)
		if err != nil || n == 0 {
			return nil, err
		}
		return func(ctx context.Context) { matched(ctx, st.Scope()) }, nil
	}
}

// match writes a row for every rule a change starts, and says how many.
func (k *Knowledge) match(ctx context.Context, changed []store.Changed) (int, error) {
	have, err := k.published(ctx)
	if err != nil || have.set.Empty() {
		return 0, err
	}
	o, err := k.onto(ctx)
	if err != nil {
		return 0, err
	}
	v, err := k.viewer(ctx, o)
	if err != nil {
		return 0, err
	}
	r := k.reading(o, changed)
	if err := r.all(ctx); err != nil {
		return 0, err
	}
	total := 0
	for _, c := range r.out {
		n, err := k.keep(ctx, v, have.set, c, false)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// keep writes a row for every rule that one change starts.
func (k *Knowledge) keep(ctx context.Context, v *viewer, set *flow.Set, c Change, holds bool) (int, error) {
	hits, data, err := k.hits(ctx, v, set, c)
	if err != nil {
		return 0, err
	}
	for _, h := range hits {
		r := store.Row{"rule_id": h.Rule, "rule_version": h.Version,
			"change": kept{Change: c, Data: data, Holds: holds},
			"fault":  nullable(h.Fault), "due": c.Due.Format(time.RFC3339Nano), "created_at": store.Now()}
		if _, err := k.st.Insert(ctx, ruleMatches, r); err != nil {
			return 0, err
		}
	}
	return len(hits), nil
}

// hits lists the rules a change starts, with what they see of it.
func (k *Knowledge) hits(ctx context.Context, v *viewer, set *flow.Set, c Change) ([]flow.Hit, map[string]any,
	error) {
	e, err := k.Entity(ctx, c.Subject)
	if err != nil || e == nil {
		return nil, nil, err
	}
	var data map[string]any
	read := func(ctx context.Context) (map[string]any, error) {
		if data == nil {
			data, err = v.data(ctx, c)
		}
		return data, err
	}
	hits, err := set.Match(ctx, flow.Change{Kind: c.Kind, Classes: v.classes(store.Str(e, "class_id")),
		Property: v.n.call(c.Property), At: c.Due, Data: read})
	if err != nil || len(hits) == 0 {
		return nil, nil, err
	}
	_, err = read(ctx)
	return hits, data, err
}

// Matches lists matches that were not taken yet, the oldest first.
func (k *Knowledge) Matches(ctx context.Context, limit int) ([]Match, error) {
	rows, err := k.st.Rows(ctx, ruleMatches, store.Query{Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")},
		Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]Match, len(rows))
	for i, r := range rows {
		b, err := json.Marshal(r["change"])
		if err != nil {
			return nil, err
		}
		var x kept
		if err := json.Unmarshal(b, &x); err != nil {
			return nil, err
		}
		due, _ := momentOf(store.Str(r, "due"))
		out[i] = Match{ID: store.Str(r, "id"), Rule: store.Str(r, "rule_id"),
			Version: int(store.Int(r, "rule_version")),
			Change:  x.Change, Data: x.Data, Fault: store.Str(r, "fault"), Due: due, Holds: x.Holds}
	}
	return out, nil
}

// TakeMatch forgets a match once a run was made of it.
func (k *Knowledge) TakeMatch(ctx context.Context, id string) error {
	_, err := k.st.Delete(ctx, ruleMatches, expr.Eq("id", id))
	return err
}

// Vocabulary gives the classes and properties as rules name them. A name that was given once stays.
func (k *Knowledge) Vocabulary(ctx context.Context) (flow.Vocabulary, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	n, err := k.keepNames(ctx, o)
	return vocabulary{o: o, n: n}, err
}

// vocabulary is an ontology in the terms of the rules.
type vocabulary struct {
	o Ontology
	n *names
}

// Classes lists the classes.
func (v vocabulary) Classes() []string {
	return slices.Sorted(slices.Values(v.n.all(v.o.Classes())))
}

// valueKinds are the kinds of value by datatype.
var valueKinds = map[string]string{"integer": flow.NumberValue, "number": flow.NumberValue, "date": flow.TimeValue,
	"money": flow.MoneyValue, "boolean": flow.BoolValue, "enum": flow.WordValue}

// Properties lists the properties.
func (v vocabulary) Properties() []flow.Property {
	var out []flow.Property
	for _, p := range v.o.Properties() {
		x := flow.Property{ID: v.n.call(p.ID), Domain: v.n.call(p.Domain), Value: flow.TextValue,
			Many: p.Cardinality != "one"}
		if p.Kind == "object" {
			x.Value, x.Range = flow.ThingValue, v.n.call(p.Range)
		} else if kind, ok := valueKinds[p.Range]; ok {
			x.Value, x.Words = kind, p.EnumValues
		}
		out = append(out, x)
	}
	return out
}

// Under lists a class and those below it.
func (v vocabulary) Under(class string) []string {
	id := v.n.find(class)
	return v.n.all(family(id, v.o.Descendants(id)))
}

// Above lists a class and those above it.
func (v vocabulary) Above(class string) []string {
	id := v.n.find(class)
	return v.n.all(family(id, v.o.Ancestors(id)))
}

// family puts a class first and leaves it out of the rest.
func family(class string, rest []string) []string {
	out := []string{class}
	for _, c := range rest {
		if c != class {
			out = append(out, c)
		}
	}
	return out
}
