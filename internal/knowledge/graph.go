// Walking the graph: live facts between entities, either direction, and how the facts about one entity changed over
// time.

package knowledge

import (
	"context"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// LiveFactStates are the statuses of facts in the live view.
var LiveFactStates = []any{"committed", "pending"}

// Edge is one live fact between two entities. Status is how the source states it, such as asserted or negated.
type Edge struct {
	From, To, PropertyID, FactID, Status string
}

// hop is one step from an entity along a fact.
type hop struct {
	fact, other string
}

// Uses names a live fact or entity that is about an entity, a class or a property, empty when there is none.
func (k *Knowledge) Uses(ctx context.Context, id string) (string, error) {
	facts, err := k.st.Rows(ctx, Assertions, store.Query{Limit: 1, Where: expr.And(
		expr.In("status", LiveFactStates...), expr.Or(expr.Eq("subject_id", id), expr.Eq("object_id", id),
			expr.Eq("property_id", id)))})
	if err != nil {
		return "", err
	}
	if len(facts) > 0 {
		return "the fact " + store.Str(facts[0], "id"), nil
	}
	ents, err := k.st.Rows(ctx, Entities, store.Query{Limit: 1, Where: expr.And(expr.Eq("status", "active"),
		expr.Eq("class_id", id))})
	if err != nil || len(ents) == 0 {
		return "", err
	}
	return "the entity " + store.Str(ents[0], "id"), nil
}

// adjacency loads the live facts between entities, indexed both ways.
func (k *Knowledge) adjacency(ctx context.Context) (map[string][]hop, map[string]store.Row, error) {
	rows, err := k.rows(ctx, Assertions, expr.And(expr.In("status", LiveFactStates...), expr.NotNull("object_id")))
	if err != nil {
		return nil, nil, err
	}
	adj, byID := map[string][]hop{}, map[string]store.Row{}
	for _, f := range rows {
		s, o, id := store.Str(f, "subject_id"), store.Str(f, "object_id"), store.Str(f, "id")
		adj[s] = append(adj[s], hop{fact: id, other: o})
		adj[o] = append(adj[o], hop{fact: id, other: s})
		byID[id] = f
	}
	return adj, byID, nil
}

// edgeOf is the edge a fact row makes.
func edgeOf(f store.Row) Edge {
	return Edge{From: store.Str(f, "subject_id"), To: store.Str(f, "object_id"),
		PropertyID: store.Str(f, "property_id"), FactID: store.Str(f, "id"),
		Status: store.Str(f, "assertion_status")}
}

// Neighbours returns the entities within depth hops of an entity (itself first) and the facts between them, at
// most limit entities (200 when not positive), depth between 1 and 3.
func (k *Knowledge) Neighbours(ctx context.Context, id string, depth, limit int) ([]store.Row, []Edge, error) {
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if e == nil {
		return nil, nil, fault.Missing(id)
	}
	depth, limit = max(1, min(depth, 3)), limitOf(limit, 200)
	adj, byID, err := k.adjacency(ctx)
	if err != nil {
		return nil, nil, err
	}
	order, seen := []string{store.Str(e, "id")}, map[string]bool{store.Str(e, "id"): true}
	frontier := order
	for d := 0; d < depth && len(order) < limit; d++ {
		var next []string
		for _, n := range frontier {
			for _, h := range adj[n] {
				if !seen[h.other] && len(order) < limit {
					seen[h.other] = true
					order = append(order, h.other)
					next = append(next, h.other)
				}
			}
		}
		frontier = next
	}
	return k.neighbourhood(ctx, order, seen, byID)
}

// neighbourhood reads the entities found and the edges among them.
func (k *Knowledge) neighbourhood(ctx context.Context, order []string, seen map[string]bool,
	byID map[string]store.Row) ([]store.Row, []Edge, error) {
	ents := make([]store.Row, 0, len(order))
	for _, id := range order {
		e, err := k.get(ctx, Entities, id)
		if err != nil {
			return nil, nil, err
		}
		if e != nil {
			ents = append(ents, e)
		}
	}
	ids := make([]string, 0, len(byID))
	for id, f := range byID {
		if seen[store.Str(f, "subject_id")] && seen[store.Str(f, "object_id")] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	edges := make([]Edge, 0, len(ids))
	for _, id := range ids {
		edges = append(edges, edgeOf(byID[id]))
	}
	return ents, edges, nil
}

// limitOf returns n, or def when n is not positive.
func limitOf(n, def int) int {
	if n > 0 {
		return n
	}
	return def
}

// Paths returns the shortest chains of live facts between two entities, either direction, as edges from a to b:
// at most limit (3 when not positive) of at most maxHops facts (4 when not positive, at most 6).
func (k *Knowledge) Paths(ctx context.Context, a, b string, maxHops, limit int) ([][]Edge, error) {
	ea, err := k.Entity(ctx, a)
	if err != nil {
		return nil, err
	}
	eb, err := k.Entity(ctx, b)
	if err != nil {
		return nil, err
	}
	if ea == nil || eb == nil {
		return nil, fault.Missing(map[bool]string{true: a, false: b}[ea == nil])
	}
	hops, limit := max(1, min(limitOf(maxHops, 4), 6)), limitOf(limit, 3)
	adj, byID, err := k.adjacency(ctx)
	if err != nil {
		return nil, err
	}
	chains := shortest(adj, store.Str(ea, "id"), store.Str(eb, "id"), hops)
	if len(chains) > limit {
		chains = chains[:limit]
	}
	out := make([][]Edge, 0, len(chains))
	for _, c := range chains {
		p := make([]Edge, 0, len(c))
		for _, fid := range c {
			p = append(p, edgeOf(byID[fid]))
		}
		out = append(out, p)
	}
	return out, nil
}

// step is a node reached by a walk and the facts that led there.
type step struct {
	node string
	path []string
}

// shortest is the breadth-first search of graphview.paths: every chain of the first depth that reaches b.
func shortest(adj map[string][]hop, a, b string, hops int) [][]string {
	var chains [][]string
	frontier, seen := []step{{node: a}}, map[string]int{a: 0}
	for depth := range hops {
		var next []step
		for _, s := range frontier {
			for _, h := range adj[s.node] {
				path := append(append([]string{}, s.path...), h.fact)
				if h.other == b {
					chains = append(chains, path)
					continue
				}
				d, ok := seen[h.other]
				if (!ok || d >= depth+1) && h.other != a {
					seen[h.other] = depth + 1
					next = append(next, step{node: h.other, path: path})
				}
			}
		}
		if len(chains) > 0 {
			break
		}
		frontier = next
	}
	return chains
}

// Band is how the facts of one property of an entity changed: every version, oldest belief first.
type Band struct {
	PropertyID string
	Versions   []store.Row
}

// factVersions reads every version of some facts, by fact and oldest belief first.
func (k *Knowledge) factVersions(ctx context.Context, facts []store.Row) (map[string][]store.Row, error) {
	out := map[string][]store.Row{}
	if len(facts) == 0 {
		return out, nil
	}
	ids := make([]string, len(facts))
	for i, f := range facts {
		ids[i] = store.Str(f, "id")
	}
	all, err := k.st.RawRows(ctx, store.Versions, store.Query{
		Where: expr.And(expr.Eq("kind", Assertions.Name), expr.In("id", ids...)),
		Order: []expr.Order{expr.Asc("tx_from"), expr.Asc("valid_from"), expr.Asc("vid")}})
	for _, v := range all {
		out[store.Str(v, "id")] = append(out[store.Str(v, "id")], v)
	}
	return out, err
}

// Timeline returns the entity and, per property (in id order), the versions of every fact it is the subject or
// object of.
func (k *Knowledge) Timeline(ctx context.Context, id string) (store.Row, []Band, error) {
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if e == nil {
		return nil, nil, fault.Missing(id)
	}
	eid := store.Str(e, "id")
	facts, err := k.rows(ctx, Assertions, expr.Or(expr.Eq("subject_id", eid), expr.Eq("object_id", eid)))
	if err != nil {
		return nil, nil, err
	}
	versions, err := k.factVersions(ctx, facts)
	if err != nil {
		return nil, nil, err
	}
	byProp := map[string][]store.Row{}
	for _, f := range facts {
		p := store.Str(f, "property_id")
		byProp[p] = append(byProp[p], versions[store.Str(f, "id")]...)
	}
	props := make([]string, 0, len(byProp))
	for p := range byProp {
		props = append(props, p)
	}
	sort.Strings(props)
	bands := make([]Band, 0, len(props))
	for _, p := range props {
		vs := byProp[p]
		sort.SliceStable(vs, func(i, j int) bool { return store.Str(vs[i], "tx_from") < store.Str(vs[j], "tx_from") })
		bands = append(bands, Band{PropertyID: p, Versions: vs})
	}
	return e, bands, nil
}
