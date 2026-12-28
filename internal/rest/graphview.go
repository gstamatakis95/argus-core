// The instance graph of the workbench (graphview.py, routes under /ui/instances): entities as nodes, the facts
// that link two entities as edges, folded into one edge per subject, property and object. Every answer is a
// bounded slice: the most connected entities that pass the filters, or the neighbourhood of the focused ones.

package rest

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// maxGraphNodes is the most nodes one answer draws.
const maxGraphNodes = 800

// reviewOrder ranks review tags, the least trusted first: an edge shows the least trusted of its facts.
var reviewOrder = map[string]int{"REJECTED": 0, "UNREVIEWED": 1, "REVIEWED": 2, "ACCEPTED": 3}

// graphRoutes registers the routes of the graph view.
func (g *API) graphRoutes() {
	g.handle("GET /ui/instances/graph", access.OntologyRead, g.instanceGraph)
	g.handle("GET /ui/instances/facts", access.OntologyRead, g.instanceFacts)
	g.handle("GET /ui/instances/paths", access.OntologyRead, g.instancePaths)
}

// round2 rounds to cents.
func round2(x float64) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 2, 64), 64)
	return v
}

// graphQuery is what a graph request asks for.
type graphQuery struct {
	focus   []string
	depth   int
	classes map[string]bool
	props   map[string]bool
	want    map[string]bool
	minConf float64
	flagged bool
	hidden  map[string]bool
	limit   int
	// fold draws the numbered things of a class that has many as one node, but for the classes in unfold.
	fold   bool
	unfold map[string]bool
}

// graphQueryOf reads the graph parameters.
func (w *wb) graphQueryOf(c *call) (*graphQuery, error) {
	depth, err := c.qint("depth", 1)
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 150)
	if err != nil {
		return nil, err
	}
	q := &graphQuery{fold: c.qbool("fold", false), unfold: basic.SetOf(commas(c.q("unfold", ""))),
		depth: 1, limit: max(2, min(maxGraphNodes, limit)),
		props: basic.SetOf(commas(c.q("property_id", ""))),
		want:  map[string]bool{}, hidden: basic.SetOf(commas(c.q("hide", ""))), flagged: c.qbool("flagged", false)}
	if depth >= 2 {
		q.depth = 2
	}
	if f := qfloat(c, "min_conf"); f != nil {
		q.minConf = *f
	}
	for _, r := range commas(c.q("review", "")) {
		q.want[strings.ToUpper(r)] = true
	}
	if cid := c.q("class_id", ""); cid != "" {
		q.classes = map[string]bool{}
		for _, x := range commas(cid) {
			q.classes[x] = true
			for _, d := range w.o.Descendants(x) {
				q.classes[d] = true
			}
		}
	}
	for _, f := range commas(c.q("focus", "")) {
		if e := w.c.Resolve(f); e != nil && !slices.Contains(q.focus, store.Str(e, "id")) {
			q.focus = append(q.focus, store.Str(e, "id"))
		}
	}
	return q, nil
}

// graphEdge is one edge: the facts between two entities under one property.
type graphEdge struct {
	m     map[string]any
	facts []string
}

// graphBuild is the graph as it is folded together.
type graphBuild struct {
	w      *wb
	q      *graphQuery
	keep   map[string]bool
	edges  map[string]*graphEdge
	order  []string
	byProp counter
	adj    map[string]map[string]bool
	nodes  []string
	// folded maps the entities that are drawn as one to their class, groups are the nodes that stand for them, and
	// members the entities behind each.
	folded  map[string]string
	groups  map[string]store.Row
	members map[string]map[string]bool
}

// okNode tells whether an entity passes the node filters.
func (b *graphBuild) okNode(id string) bool {
	if b.keep[id] {
		return true
	}
	return !b.q.hidden[id] && (b.q.classes == nil || b.q.classes[store.Str(b.w.c.Entities[id], "class_id")])
}

// passes tells whether a fact passes the edge filters, with its tag, confidence and whether it is flagged.
func (b *graphBuild) passes(a store.Row) (string, float64, bool, bool) {
	tag := b.w.tagOf(a)
	conf := 1.0
	if a["confidence"] != nil {
		conf = store.Float(a, "confidence")
	}
	flagged := loose.Present(store.Map(a, "features")["flagged"]) && tag == "UNREVIEWED"
	if (len(b.q.want) > 0 && !b.q.want[tag]) || conf < b.q.minConf || (b.q.flagged && !flagged) {
		return tag, conf, flagged, false
	}
	return tag, conf, flagged, true
}

// add folds one fact into its edge.
func (b *graphBuild) add(a store.Row) {
	s := b.w.c.Resolve(store.Str(a, "subject_id"))
	ob := b.w.c.Resolve(store.Str(a, "object_id"))
	if s == nil || ob == nil || store.Str(s, "id") == store.Str(ob, "id") {
		return
	}
	tag, conf, flagged, ok := b.passes(a)
	sid, oid, pid := store.Str(s, "id"), store.Str(ob, "id"), store.Str(a, "property_id")
	if !ok || !b.okNode(sid) || !b.okNode(oid) {
		return
	}
	b.byProp.add(pid)
	if len(b.q.props) > 0 && !b.q.props[pid] {
		return
	}
	if sid, oid = b.home(sid), b.home(oid); sid == oid || b.q.hidden[sid] || b.q.hidden[oid] {
		return
	}
	b.edge(sid, pid, oid, a["assertion_status"]).fold(a, tag, conf, flagged)
}

// fold adds a fact to the edge, which shows the best confidence and the review that is most needed.
func (e *graphEdge) fold(a store.Row, tag string, conf float64, flagged bool) {
	e.facts = append(e.facts, store.Str(a, "id"))
	e.m["confidence"] = max(e.m["confidence"].(float64), round2(conf))
	e.m["flagged"] = e.m["flagged"].(bool) || flagged
	if reviewOrder[tag] < reviewOrder[e.m["review"].(string)] {
		e.m["review"] = tag
	}
	if store.Str(a, "assertion_status") == "asserted" {
		e.m["stance"] = "asserted"
	}
}

// edge is the edge between two nodes under a property, made when it is the first fact of its kind.
func (b *graphBuild) edge(sid, pid, oid string, stance any) *graphEdge {
	k := sid + "|" + pid + "|" + oid
	e := b.edges[k]
	if e == nil {
		label := pid
		if p, ok := b.w.o.Properties[pid]; ok {
			label = p.Label
		}
		e = &graphEdge{m: map[string]any{"id": k, "source": sid, "target": oid, "property_id": pid, "label": label,
			"confidence": 0.0, "review": "ACCEPTED", "flagged": false, "stance": stance}}
		b.edges[k] = e
		b.order = append(b.order, k)
	}
	return e
}

// link records the adjacency of every edge, nodes in the order they first appear.
func (b *graphBuild) link() {
	b.adj = map[string]map[string]bool{}
	touch := func(x, y string) {
		if b.adj[x] == nil {
			b.adj[x] = map[string]bool{}
			b.nodes = append(b.nodes, x)
		}
		b.adj[x][y] = true
	}
	for _, k := range b.order {
		e := b.edges[k].m
		touch(e["source"].(string), e["target"].(string))
		touch(e["target"].(string), e["source"].(string))
	}
}

// rank orders entities by how many neighbours they have, then by name.
func (b *graphBuild) rank(ids []string) []string {
	out := append([]string(nil), ids...)
	sort.SliceStable(out, func(i, j int) bool {
		di, dj := len(b.adj[out[i]]), len(b.adj[out[j]])
		if di != dj {
			return di > dj
		}
		a, b := store.Str(b.entity(out[i]), "name"), store.Str(b.entity(out[j]), "name")
		return strings.ToLower(a) < strings.ToLower(b)
	})
	return out
}

// neighbours lists an entity's neighbours in the order they were linked.
func (b *graphBuild) neighbours(n string) []string {
	out := []string{}
	for _, m := range b.nodes {
		if b.adj[n][m] {
			out = append(out, m)
		}
	}
	return out
}

// choose picks the nodes to draw and how many could be reached.
func (b *graphBuild) choose() ([]string, int) {
	if len(b.q.focus) == 0 {
		r := b.rank(b.nodes)
		return r[:min(b.q.limit, len(r))], len(b.nodes)
	}
	chosen := append([]string(nil), b.q.focus...)
	seen := basic.SetOf(chosen)
	ring := append([]string(nil), b.q.focus...)
	for range b.q.depth {
		var next []string
		for _, n := range ring {
			for _, m := range b.rank(b.neighbours(n)) {
				if !seen[m] {
					seen[m] = true
					next = append(next, m)
				}
			}
		}
		chosen = append(chosen, next...)
		ring = next
	}
	return chosen[:min(len(chosen), max(b.q.limit, len(b.q.focus)))], len(seen)
}

// instanceGraph answers GET /ui/instances/graph.
func (g *API) instanceGraph(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	q, err := w.graphQueryOf(c)
	if err != nil {
		return nil, err
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"), expr.Asc("created_at"),
		expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	b := &graphBuild{w: w, q: q, keep: basic.SetOf(q.focus), edges: map[string]*graphEdge{}}
	rows = linkedFacts(rows)
	if q.fold {
		b.fold(rows)
	}
	for _, a := range rows {
		b.add(a)
	}
	b.link()
	return b.answer(), nil
}

// answer is the graph as the screen reads it.
func (b *graphBuild) answer() map[string]any {
	chosen, reachable := b.choose()
	shown := basic.SetOf(chosen)
	nfacts := 0
	edges := []map[string]any{}
	for _, k := range b.order {
		e := b.edges[k]
		nfacts += len(e.facts)
		if shown[e.m["source"].(string)] && shown[e.m["target"].(string)] {
			e.m["count"] = len(e.facts)
			e.m["facts"] = e.facts[:min(25, len(e.facts))]
			edges = append(edges, e.m)
		}
	}
	sort.SliceStable(edges, func(i, j int) bool { return edges[i]["id"].(string) < edges[j]["id"].(string) })
	nodes, byClass := b.nodeViews(chosen, shown)
	focus := []map[string]any{}
	for _, f := range b.q.focus {
		focus = append(focus, map[string]any{"id": f, "name": b.w.c.Entities[f]["name"]})
	}
	return map[string]any{"nodes": nodes, "edges": edges,
		"total":     map[string]any{"nodes": len(b.nodes), "edges": len(b.edges), "facts": nfacts},
		"truncated": len(shown) < reachable, "reachable": reachable, "focus": focus,
		"facets": map[string]any{"class": b.classFacet(byClass), "property": b.propertyFacet()}}
}

// nodeViews are the drawn nodes, with how many of each class are drawn.
func (b *graphBuild) nodeViews(chosen []string, shown map[string]bool) ([]map[string]any, map[string]int) {
	focus := basic.SetOf(b.q.focus)
	byClass := map[string]int{}
	nodes := []map[string]any{}
	for _, n := range chosen {
		e := b.entity(n)
		cid := store.Str(e, "class_id")
		byClass[cid]++
		more := 0
		for m := range b.adj[n] {
			if !shown[m] {
				more++
			}
		}
		nodes = append(nodes, map[string]any{"id": n, "name": e["name"], "class_id": e["class_id"],
			"class": b.w.className(cid), "review": b.w.tagOf(e), "degree": len(b.adj[n]), "more": more,
			"focus": focus[n], "folded": len(b.members[n])})
	}
	return nodes, byClass
}

// classFacet counts the linked entities by class, most first.
func (b *graphBuild) classFacet(shown map[string]int) []map[string]any {
	var all counter
	for _, n := range b.nodes {
		for range max(1, len(b.members[n])) {
			all.add(store.Str(b.entity(n), "class_id"))
		}
	}
	out := []map[string]any{}
	for _, k := range all.common() {
		label := k
		if c, ok := b.w.o.Classes[k]; ok {
			label = c.Label
		}
		out = append(out, map[string]any{"id": k, "label": label, "n": all.n[k], "shown": shown[k]})
	}
	return out
}

// propertyFacet counts the facts that passed the filters by property, most first.
func (b *graphBuild) propertyFacet() []map[string]any {
	out := []map[string]any{}
	for _, k := range b.byProp.common() {
		label := k
		if p, ok := b.w.o.Properties[k]; ok {
			label = p.Label
		}
		out = append(out, map[string]any{"id": k, "label": label, "n": b.byProp.n[k]})
	}
	return out
}

// instanceFacts answers GET /ui/instances/facts: the facts behind an edge, at most 25.
func (g *API) instanceFacts(c *call) (any, error) {
	want := commas(c.q("ids", ""))
	want = want[:min(25, len(want))]
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	rows, err := w.factRows(want)
	if err != nil {
		return nil, err
	}
	return w.cited(rows)
}

// pathEdge is one step of the walk: the fact and the entity at its other end.
type pathEdge struct {
	fact, other string
}

// pathStep is a node of the walk with the facts that led to it.
type pathStep struct {
	node string
	path []string
}

// instancePaths answers GET /ui/instances/paths: the shortest chains of live facts between two entities.
func (g *API) instancePaths(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	hops, err := c.qint("max_hops", 4)
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 3)
	if err != nil {
		return nil, err
	}
	a, b := c.q("a", ""), c.q("b", "")
	ea, eb := w.c.Resolve(a), w.c.Resolve(b)
	if ea == nil || eb == nil {
		missing := a
		if ea != nil {
			missing = b
		}
		return nil, status(http.StatusNotFound, "not found: '%s'", missing)
	}
	hops = max(1, min(hops, 6))
	chains, err := w.walk(store.Str(ea, "id"), store.Str(eb, "id"), hops, max(1, min(limit, 10)))
	if err != nil {
		return nil, err
	}
	paths, err := w.pathViews(store.Str(ea, "id"), chains)
	if err != nil {
		return nil, err
	}
	return map[string]any{"from": map[string]any{"id": ea["id"], "name": ea["name"]},
		"to": map[string]any{"id": eb["id"], "name": eb["name"]}, "max_hops": hops, "engine": "in-process",
		"paths": paths}, nil
}

// walk is a breadth-first search over the live facts, in either direction, stopping at the first depth that
// reaches b.
func (w *wb) walk(a, b string, hops, limit int) ([][]string, error) {
	rows, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"), expr.Asc("created_at"),
		expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	adj := map[string][]pathEdge{}
	for _, f := range rows {
		s, o := store.Str(f, "subject_id"), store.Str(f, "object_id")
		if o == "" {
			continue
		}
		adj[s] = append(adj[s], pathEdge{store.Str(f, "id"), o})
		adj[o] = append(adj[o], pathEdge{store.Str(f, "id"), s})
	}
	var chains [][]string
	frontier, seen := []pathStep{{node: a}}, map[string]int{a: 0}
	for depth := range hops {
		var next []pathStep
		for _, st := range frontier {
			for _, e := range adj[st.node] {
				p := append(append([]string(nil), st.path...), e.fact)
				d, ok := seen[e.other]
				switch {
				case e.other == b:
					chains = append(chains, p)
				case (!ok || d >= depth+1) && e.other != a:
					seen[e.other] = depth + 1
					next = append(next, pathStep{e.other, p})
				}
			}
		}
		if len(chains) > 0 {
			break
		}
		frontier = next
	}
	return chains[:min(limit, len(chains))], nil
}

// pathViews describes each chain step by step, with a quote for each.
func (w *wb) pathViews(from string, chains [][]string) ([]pathView, error) {
	ids := map[string]bool{}
	for _, ch := range chains {
		for _, f := range ch {
			ids[f] = true
		}
	}
	rows, err := w.factRows(basic.SortedKeys(ids))
	if err != nil {
		return nil, err
	}
	cited, err := w.cited(rows)
	if err != nil {
		return nil, err
	}
	facts := make(map[string]factview.Cited, len(cited))
	for _, f := range cited {
		facts[f.ID] = f
	}
	out := []pathView{}
	for _, ch := range chains {
		if steps, ok := pathSteps(from, ch, facts); ok {
			out = append(out, pathView{Hops: len(steps), Steps: steps})
		}
	}
	return out, nil
}

// pathView is one chain of facts between two entities.
type pathView struct {
	Hops  int            `json:"hops"`
	Steps []pathStepView `json:"steps"`
}

// pathStepView is one fact of a chain. Forward tells whether the chain walks it from its subject to its object.
type pathStepView struct {
	Fact       string     `json:"fact"`
	Subject    string     `json:"subject"`
	Property   string     `json:"property"`
	Object     string     `json:"object"`
	Forward    bool       `json:"forward"`
	Review     string     `json:"review"`
	Confidence float64    `json:"confidence"`
	Quote      loose.Text `json:"quote"`
}

// pathSteps describes one chain, false when one of its facts or their ends is gone.
func pathSteps(at string, chain []string, facts map[string]factview.Cited) ([]pathStepView, bool) {
	steps := []pathStepView{}
	for _, id := range chain {
		f, ok := facts[id]
		if !ok || f.Subject == nil || f.Object == nil {
			return nil, false
		}
		step := pathStepView{Fact: id, Subject: f.Subject.Name, Property: f.Property.Label, Object: f.Object.Name,
			Forward: f.Subject.ID == at, Review: f.Review, Confidence: f.Confidence}
		if at = f.Subject.ID; step.Forward {
			at = f.Object.ID
		}
		if len(f.Evidence) > 0 {
			step.Quote = loose.Text(f.Evidence[0].Quote)
		}
		steps = append(steps, step)
	}
	return steps, true
}
