// The changes that already happened, read back from the version log. A person tries a rule on them before publishing
// it, asks why a rule did or did not start, and can start a new rule on what holds already.

package knowledge

import (
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// maxPast is how many versions are read back at most. Most of them change nothing that a rule could see, such as a new
// quote for a known fact.
const maxPast = 2000

// PastChange is a change with what a rule sees of it.
type PastChange struct {
	Change Change
	Data   map[string]any
}

// Past lists the last changes, of one entity or of the whole graph, the newest first.
func (k *Knowledge) Past(ctx context.Context, entity string, limit int) ([]PastChange, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	v, err := k.viewer(ctx, o)
	if err != nil {
		return nil, err
	}
	vs, err := k.lastVersions(ctx, entity)
	if err != nil {
		return nil, err
	}
	steps, err := k.steps(ctx, vs)
	if err != nil {
		return nil, err
	}
	var out []PastChange
	lines := map[[2]string][]store.Row{}
	for _, s := range steps {
		r := k.reading(o, s.changed)
		r.lines = lines
		if err := r.all(ctx); err != nil {
			return nil, err
		}
		at, _ := momentOf(s.at)
		for _, c := range r.out {
			if !c.Due.After(r.now) {
				c.Due = at
			}
			data, err := v.data(ctx, c)
			if err != nil {
				continue
			}
			if out = append(out, PastChange{Change: c, Data: data}); len(out) == limit {
				return out, nil
			}
		}
	}
	return out, nil
}

// lastVersions reads the newest versions of facts and things.
func (k *Knowledge) lastVersions(ctx context.Context, entity string) ([]store.Row, error) {
	where := expr.In("kind", Assertions.Name, Entities.Name)
	if entity != "" {
		rows, err := k.rows(ctx, Assertions, expr.Eq("subject_id", entity))
		if err != nil {
			return nil, err
		}
		ids := []string{entity}
		for _, r := range rows {
			ids = append(ids, store.Str(r, "id"))
		}
		where = expr.And(where, expr.In("id", ids...))
	}
	return k.st.Rows(ctx, store.Versions, store.Query{Where: where, Limit: maxPast,
		Order: []expr.Order{expr.Desc("tx_from"), expr.Desc("valid_from"), expr.Desc("vid")}})
}

// written is what was written at one transaction time.
type written struct {
	at      string
	changed []store.Changed
}

// steps groups versions, the newest first, by the time they were written, each with the state before it.
func (k *Knowledge) steps(ctx context.Context, vs []store.Row) ([]written, error) {
	ids := map[string]bool{}
	for _, v := range vs {
		ids[store.Str(v, "id")] = true
	}
	all, err := k.st.Rows(ctx, store.Versions, store.Query{Where: expr.In("id", basic.SortedKeys(ids)...),
		Order: []expr.Order{expr.Asc("tx_from"), expr.Asc("valid_from"), expr.Asc("vid")}})
	if err != nil {
		return nil, err
	}
	history := map[string][]store.Row{}
	for _, v := range all {
		id := store.Str(v, "id")
		history[id] = append(history[id], v)
	}
	var out []written
	seen := map[[2]string]bool{}
	for _, v := range vs {
		id, at := store.Str(v, "id"), store.Str(v, "tx_from")
		if seen[[2]string{id, at}] {
			continue
		}
		seen[[2]string{id, at}] = true
		if len(out) == 0 || out[len(out)-1].at != at {
			out = append(out, written{at: at})
		}
		c := store.Changed{Kind: store.Str(v, "kind"), ID: id, New: store.Map(v, "data")}
		for _, h := range history[id] {
			if store.Str(h, "tx_from") >= at {
				break
			}
			c.Old = store.Map(h, "data")
		}
		out[len(out)-1].changed = append(out[len(out)-1].changed, c)
	}
	return out, nil
}

// present is what holds today, read as if it had just been learned.
type present struct {
	set     *flow.Set
	v       *viewer
	changes []Change
}

// holds reads what holds today for some rules.
func (k *Knowledge) holds(ctx context.Context, defs []flow.Def) (*present, error) {
	set, err := flow.NewSet(defs)
	if err != nil {
		return nil, err
	}
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	v, err := k.viewer(ctx, o)
	if err != nil {
		return nil, err
	}
	r := k.reading(o, nil)
	if slices.ContainsFunc(defs, func(d flow.Def) bool { return strings.Contains(d.Type, "entity") }) {
		things, err := k.rows(ctx, Entities, expr.Eq("status", "active"))
		if err != nil {
			return nil, err
		}
		for _, e := range things {
			r.add(flow.EntityAdded, e, nil, e, "")
		}
	}
	facts, err := k.current(ctx, expr.Eq("assertion_status", "asserted"))
	if err != nil {
		return nil, err
	}
	for _, f := range facts {
		if err := r.appeared(ctx, f); err != nil {
			return nil, err
		}
	}
	return &present{set: set, v: v, changes: r.out}, nil
}

// WouldStart counts the matches that StartNow would write.
func (k *Knowledge) WouldStart(ctx context.Context, defs []flow.Def) (int, error) {
	h, err := k.holds(ctx, defs)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, c := range h.changes {
		hits, _, err := k.hits(ctx, h.v, h.set, c)
		if err != nil {
			return 0, err
		}
		total += len(hits)
	}
	return total, nil
}

// StartNow matches what holds today as if it had just been learned, writes the matches like any other and says how
// many there are. It serves a rule that should also start for what was known before the rule.
func (k *Knowledge) StartNow(ctx context.Context, defs []flow.Def, limit int) (int, error) {
	h, err := k.holds(ctx, defs)
	if err != nil {
		return 0, err
	}
	total := 0
	err = k.st.InTx(ctx, func(ctx context.Context) error {
		for _, c := range h.changes {
			n, err := k.keep(ctx, h.v, h.set, c, true)
			if err != nil {
				return err
			}
			if total += n; total > limit {
				return fault.Invalid("the rule would start for more than %d things that are already in the graph",
					limit)
			}
		}
		return nil
	})
	return total, err
}
