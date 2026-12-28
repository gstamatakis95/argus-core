// The film of the graph (film.py, GET /temporal/film): a bounded slice of the graph and, for every fact in it,
// all of its versions with both intervals, so the Timeline screen can work out the graph at any point of the
// plane itself. The answer also cuts the knowledge axis into steps: one per source the agents read and one per
// sitting in which a person corrected something. Read-only, no model call.

package rest

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	filmMaxVersions = 200_000 // versions of facts read for one film, past this the answer says it is cut
	filmMaxSteps    = 240     // more than this and neighbouring steps are folded together
	personGapS      = 120     // two corrections by one person further apart than this are two sittings
)

// filmRoutes registers GET /temporal/film.
func (g *API) filmRoutes() {
	g.handle("GET /temporal/film", access.OntologyRead, g.filmRoute)
}

// filmRoute answers GET /temporal/film, always over the whole record whatever point the caller looks at.
func (g *API) filmRoute(c *call) (any, error) {
	limit, err := c.qint("limit", 150)
	if err != nil {
		return nil, err
	}
	ctx := store.Live(c.ctx)
	f, err := g.newFilm(ctx)
	if err != nil {
		return nil, err
	}
	return f.run(ctx, c.q("focus", ""), max(2, min(400, limit)))
}

// filmFact is one fact of the film with the ends of its latest version.
type filmFact struct {
	id, s, o, p string
	label       any
	one         bool
	value       any
	stance      string
	vs          []store.Row
}

// filmEvent is one thing a version did to belief.
type filmEvent struct {
	at, fact, what, who, by, why string
}

// stepKey groups events into steps: a person, a run, or nothing.
type stepKey struct {
	kind, val string
}

// filmStep is one step of the knowledge axis being built.
type filmStep struct {
	key            stepKey
	from, at, kind string
	by             any
	tally          map[string]int
	facts, runs    map[string]bool
	why            map[string]bool
}

// evidenceAt is when a source was recorded behind a fact, and by which run.
type evidenceAt struct {
	at, doc, run string
}

// film is what one film request reads.
type film struct {
	k      *knowledge.Knowledge
	docs   docs.Reader
	o      *registry.Ontology
	ents   map[string]store.Row
	memo   map[string]string
	facts  map[string]*filmFact
	order  []string
	adj    map[string]map[string]bool
	has    map[string]bool
	degree map[string]int
}

// newFilm binds the domains and reads the entities and the ontology.
func (g *API) newFilm(ctx context.Context) (*film, error) {
	f := &film{ents: map[string]store.Row{}, memo: map[string]string{}, facts: map[string]*filmFact{},
		adj: map[string]map[string]bool{}, has: map[string]bool{}, degree: map[string]int{}, docs: g.d.Docs}
	var err error
	if f.k, err = g.d.KnowledgeIn(ctx); err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	if f.o, err = reg.Ontology(ctx, ""); err != nil {
		return nil, err
	}
	rows, err := f.k.Store().RawRows(ctx, knowledge.Entities, store.Query{})
	for _, e := range rows {
		f.ents[store.Str(e, "id")] = e
	}
	return f, err
}

// res follows merges to the entity that survives, empty when the id leads nowhere.
func (f *film) res(eid string) string {
	if eid == "" {
		return ""
	}
	if r, ok := f.memo[eid]; ok {
		return r
	}
	seen := map[string]bool{}
	cur, out := eid, ""
	for cur != "" && !seen[cur] {
		e, ok := f.ents[cur]
		if !ok {
			break
		}
		seen[cur] = true
		if store.Str(e, "status") != "merged" || store.Str(e, "merged_into") == "" {
			out = cur
			break
		}
		cur = store.Str(e, "merged_into")
	}
	f.memo[eid] = out
	return out
}

// run builds the film.
func (f *film) run(ctx context.Context, focus string, limit int) (map[string]any, error) {
	cut, err := f.readFacts(ctx)
	if err != nil {
		return nil, err
	}
	focusID := f.res(focus)
	if focus != "" && focusID == "" {
		return nil, status(http.StatusNotFound, "no such entity: '%s'", focus)
	}
	chosen, reachable := f.choose(focusID, limit)
	kept := f.keep(chosen, focusID)
	born, err := f.born(ctx, chosen)
	if err != nil {
		return nil, err
	}
	steps, err := f.steps(ctx, kept)
	if err != nil {
		return nil, err
	}
	pairs, err := f.pairs(ctx, kept)
	if err != nil {
		return nil, err
	}
	var fo any
	if focusID != "" {
		fo = map[string]any{"id": focusID, "name": f.ents[focusID]["name"]}
	}
	facts, nv := make([]map[string]any, 0, len(kept)), 0
	for _, x := range kept {
		facts = append(facts, x.json())
		nv += len(x.vs)
	}
	return map[string]any{"focus": fo, "nodes": f.nodes(chosen, born, focusID), "facts": facts, "steps": steps,
		"pairs": pairs, "valid": validExtent(kept), "now": bitemporal.Today(),
		"total": map[string]any{"entities": reachable, "versions": nv}, "truncated": len(chosen) < reachable,
		"log_cut": cut}, nil
}

// readFacts reads every version of every fact and keeps each fact once, with the ends of its latest version.
func (f *film) readFacts(ctx context.Context) (bool, error) {
	versions, err := f.k.Store().Range(ctx, store.Window{Kind: "assertions", Limit: filmMaxVersions + 1})
	if err != nil {
		return false, err
	}
	cut := len(versions) > filmMaxVersions
	byFact := map[string][]store.Row{}
	var order []string
	for _, v := range versions[:min(len(versions), filmMaxVersions)] {
		id := store.Str(v, "id")
		if _, ok := byFact[id]; !ok {
			order = append(order, id)
		}
		byFact[id] = append(byFact[id], v)
	}
	for _, id := range order {
		f.addFact(id, byFact[id])
	}
	for n := range f.has {
		f.degree[n] = len(f.adj[n])
	}
	return cut, nil
}

// addFact records one fact and the link it makes.
func (f *film) addFact(id string, vs []store.Row) {
	sort.SliceStable(vs, func(i, j int) bool {
		a, b := store.Str(vs[i], "tx_from"), store.Str(vs[j], "tx_from")
		return a < b || (a == b && bitemporal.Lo(store.Str(vs[i], "valid_from")) <
			bitemporal.Lo(store.Str(vs[j], "valid_from")))
	})
	d := store.Map(vs[len(vs)-1], "data")
	s, ob := f.res(loose.String(d["subject_id"])), f.res(loose.String(d["object_id"]))
	if s == "" || (loose.Present(d["object_id"]) && (ob == "" || ob == s)) {
		return
	}
	pid := loose.String(d["property_id"])
	p := f.o.Properties[f.o.Resolve(pid)]
	x := &filmFact{id: id, s: s, o: ob, p: pid, label: d["property_id"], stance: "asserted", vs: vs}
	if p != nil {
		x.label, x.one = p.Label, p.Cardinality == "one"
	}
	if ob == "" {
		x.value = factview.Value(d)
	}
	if st := loose.String(d["assertion_status"]); st != "" {
		x.stance = st
	}
	f.facts[id] = x
	f.order = append(f.order, id)
	f.has[s] = true
	if ob == "" {
		return
	}
	f.has[ob] = true
	if anyInWorld(vs) {
		f.link(s, ob)
		f.link(ob, s)
	}
}

// anyInWorld tells whether some version of a fact was part of the world.
func anyInWorld(vs []store.Row) bool {
	for _, v := range vs {
		switch store.Map(v, "data")["status"] {
		case "committed", "superseded", "pending":
			return true
		}
	}
	return false
}

// link adds b to the neighbours of a.
func (f *film) link(a, b string) {
	if f.adj[a] == nil {
		f.adj[a] = map[string]bool{}
	}
	f.adj[a][b] = true
}

// rank sorts entities by degree, most first, then by name.
func (f *film) rank(ids map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for n := range ids {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if f.degree[a] != f.degree[b] {
			return f.degree[a] > f.degree[b]
		}
		na, nb := strings.ToLower(store.Str(f.ents[a], "name")), strings.ToLower(store.Str(f.ents[b], "name"))
		if na != nb {
			return na < nb
		}
		return a < b
	})
	return out
}

// choose picks the entities shown: the neighbourhood of the focus, else the most connected.
func (f *film) choose(focusID string, limit int) ([]string, int) {
	if focusID != "" {
		r := f.rank(f.adj[focusID])
		return append([]string{focusID}, r[:min(len(r), limit-1)]...), 1 + len(f.adj[focusID])
	}
	r := f.rank(f.has)
	return r[:min(len(r), limit)], len(f.has)
}

// keep lists the facts among the shown entities, by id, around a focus, its own facts and the links among its
// neighbours.
func (f *film) keep(chosen []string, focusID string) []*filmFact {
	shown := map[string]bool{}
	for _, n := range chosen {
		shown[n] = true
	}
	var out []*filmFact
	for _, id := range f.order {
		x := f.facts[id]
		if !shown[x.s] || (x.o != "" && !shown[x.o]) {
			continue
		}
		if focusID != "" && x.s != focusID && x.o != focusID && x.o == "" {
			continue
		}
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// born is when each shown entity first entered the record.
func (f *film) born(ctx context.Context, chosen []string) (map[string]string, error) {
	shown := map[string]bool{}
	for _, n := range chosen {
		shown[n] = true
	}
	vs, err := f.k.Store().Range(ctx, store.Window{Kind: "entities", Limit: filmMaxVersions})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, v := range vs {
		r, tx := f.res(store.Str(v, "id")), store.Str(v, "tx_from")
		if old, ok := out[r]; shown[r] && (!ok || tx < old) {
			out[r] = tx
		}
	}
	return out, nil
}

// what says what one new version did to belief about its fact.
func what(prev, v store.Row) string {
	d := store.Map(v, "data")
	if prev == nil {
		return whatFirst(d)
	}
	p := store.Map(prev, "data")
	if p["status"] == "pending" && d["status"] == "committed" {
		return whatFirst(d)
	}
	if w := whatStatus(loose.String(p["status"]), loose.String(d["status"])); w != "" {
		return w
	}
	pf, pt, vf, vt := store.Str(prev, "valid_from"), store.Str(prev, "valid_to"), store.Str(v, "valid_from"),
		store.Str(v, "valid_to")
	if pf != vf || pt != vt {
		if pt == "" && vt != "" && pf == vf {
			return "ended"
		}
		return "redated"
	}
	for _, k := range []string{"object_id", "value", "value_norm", "property_id", "subject_id", "assertion_status"} {
		if fmt.Sprint(p[k]) != fmt.Sprint(d[k]) {
			return "edited"
		}
	}
	return "support"
}

// whatFirst is what the first version of a fact did.
func whatFirst(d map[string]any) string {
	switch {
	case d["status"] == "pending":
		return "held"
	case d["assertion_status"] == "negated":
		return "denied"
	}
	return "learned"
}

// whatStatus is what a change of status did, empty when the status did not change in a way that tells.
func whatStatus(was, state string) string {
	if state == was {
		return ""
	}
	switch {
	case state == "rejected" || state == "retracted" || state == "merged":
		return "withdrawn"
	case state == "superseded":
		return "ended"
	case was == "rejected" || was == "retracted":
		return "learned"
	}
	return ""
}

// events lists what every version of the kept facts did, in time order.
func events(kept []*filmFact) []filmEvent {
	var out []filmEvent
	for _, x := range kept {
		var prev store.Row
		starts := map[string]bool{}
		for _, v := range x.vs {
			out = append(out, filmEvent{at: store.Str(v, "tx_from"), fact: x.id, what: what(prev, v),
				who: store.Str(v, "author_kind"), by: store.Str(v, "author"), why: store.Str(v, "reason")})
			prev = v
			starts[store.Str(v, "tx_from")] = true
		}
		for _, v := range x.vs {
			if to := store.Str(v, "tx_to"); to != "" && !starts[to] && !replaced(v, x.vs) {
				out = append(out, filmEvent{at: to, fact: x.id, what: "withdrawn", who: "system", why: "deleted"})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.at != b.at {
			return a.at < b.at
		}
		if a.fact != b.fact {
			return a.fact < b.fact
		}
		return a.what < b.what
	})
	return out
}

// replaced tells whether a later version covers some of a version's valid time.
func replaced(v store.Row, vs []store.Row) bool {
	for _, x := range vs {
		if store.Str(x, "tx_from") > store.Str(v, "tx_from") && bitemporal.Overlaps(store.Str(x, "valid_from"),
			store.Str(x, "valid_to"), store.Str(v, "valid_from"), store.Str(v, "valid_to")) {
			return true
		}
	}
	return false
}

// keyOf is the step an event names: its person, or its run.
func keyOf(e filmEvent) stepKey {
	if e.who == "human" {
		return stepKey{"person", e.by}
	}
	if strings.HasPrefix(e.why, "run ") {
		return stepKey{"run", e.why}
	}
	return stepKey{}
}

// secs reads an instant as seconds since the epoch.
func secs(ts string) float64 {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0
	}
	return float64(t.UnixMicro()) / 1e6
}

// cutSteps groups the events into steps of the knowledge axis.
func cutSteps(evs []filmEvent) []*filmStep {
	ahead := make([]*filmEvent, len(evs))
	var nxt *filmEvent
	for i := len(evs) - 1; i >= 0; i-- {
		ahead[i] = nxt
		if keyOf(evs[i]).kind != "" {
			nxt = &evs[i]
		}
	}
	var steps []*filmStep
	var cur *filmStep
	for i, e := range evs {
		person, key := e.who == "human", keyOf(e)
		if nx := ahead[i]; key.kind == "" && cur != nil && nx != nil && keyOf(*nx) != cur.key &&
			secs(nx.at)-secs(e.at) < secs(e.at)-secs(cur.at) {
			key = keyOf(*nx)
			person = key.kind == "person"
		}
		if newStep(cur, key, person, e) {
			cur = openStep(key, person, e)
			steps = append(steps, cur)
		}
		cur.add(e)
	}
	return steps
}

// newStep tells whether an event starts a new step.
func newStep(cur *filmStep, key stepKey, person bool, e filmEvent) bool {
	return cur == nil || (key.kind != "" && key != cur.key) || (key.kind == "" && cur.key.kind == "person") ||
		(person && secs(e.at)-secs(cur.at) > personGapS)
}

// openStep starts a step at an event.
func openStep(key stepKey, person bool, e filmEvent) *filmStep {
	s := &filmStep{key: key, from: e.at, at: e.at, kind: "source", tally: map[string]int{}, facts: map[string]bool{},
		runs: map[string]bool{}, why: map[string]bool{}}
	if key.kind == "" {
		s.key = stepKey{"auto", ""}
	}
	if person {
		s.kind = "person"
		if key.kind != "" {
			s.by = key.val
		}
	}
	return s
}

// add counts an event into its step.
func (s *filmStep) add(e filmEvent) {
	s.at = max(s.at, e.at)
	if e.what != "support" {
		s.tally[e.what]++
	}
	s.facts[e.fact] = true
	if strings.HasPrefix(e.why, "run ") {
		s.runs[e.why] = true
	}
	if e.who == "human" && e.why != "" {
		s.why[e.why] = true
	}
}

// steps cuts the knowledge axis into the moments worth stopping at.
func (f *film) steps(ctx context.Context, kept []*filmFact) ([]map[string]any, error) {
	ev, err := f.evidence(ctx, kept)
	if err != nil {
		return nil, err
	}
	docRows, err := f.docs.List(store.Live(ctx), documents.Query{})
	if err != nil {
		return nil, err
	}
	docs := map[string]store.Row{}
	for _, d := range docRows {
		docs[d.ID] = documentRow(d)
	}
	out := []map[string]any{}
	for _, s := range cutSteps(events(kept)) {
		if len(s.tally) > 0 {
			out = append(out, s.json(ev, docs))
		}
	}
	if len(out) > filmMaxSteps {
		out = foldSteps(out)
	}
	return out, nil
}

// evidence lists, per kept fact, when each source was recorded behind it.
func (f *film) evidence(ctx context.Context, kept []*filmFact) (map[string][]evidenceAt, error) {
	ids := map[string]bool{}
	for _, x := range kept {
		ids[x.id] = true
	}
	vs, err := f.k.Store().Range(ctx, store.Window{Kind: "evidence", Limit: filmMaxVersions})
	if err != nil {
		return nil, err
	}
	out := map[string][]evidenceAt{}
	for _, v := range vs {
		d := store.Map(v, "data")
		t, doc := loose.String(d["target_id"]), loose.String(d["doc_id"])
		if ids[t] && doc != "" {
			out[t] = append(out[t], evidenceAt{store.Str(v, "tx_from"), doc, store.Str(v, "reason")})
		}
	}
	for _, xs := range out {
		sort.Slice(xs, func(i, j int) bool {
			a, b := xs[i], xs[j]
			if a.at != b.at {
				return a.at < b.at
			}
			if a.doc != b.doc {
				return a.doc < b.doc
			}
			return a.run < b.run
		})
	}
	return out, nil
}

// sources lists the documents a step read: the evidence written by the same run, without a run by the same moment.
func (s *filmStep) sources(ev map[string][]evidenceAt) []string {
	var seen []string
	have := map[string]bool{}
	for _, fid := range sortedSet(s.facts) {
		for _, e := range ev[fid] {
			same := s.runs[e.run]
			if len(s.runs) == 0 {
				same = math.Abs(secs(e.at)-secs(s.at)) <= 2 && s.kind != "person"
			}
			if same && !have[e.doc] {
				have[e.doc] = true
				seen = append(seen, e.doc)
			}
		}
	}
	return seen
}

// sortedSet lists a set's members in order.
func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// plural is "" for one and "s" otherwise.
func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// json writes a step for the API.
func (s *filmStep) json(ev map[string][]evidenceAt, docs map[string]store.Row) map[string]any {
	seen := s.sources(ev)
	n := 0
	for _, v := range s.tally {
		n += v
	}
	src := []map[string]any{}
	for _, id := range seen[:min(6, len(seen))] {
		src = append(src, sourceJSON(id, docs))
	}
	var label string
	switch {
	case s.kind == "person":
		by := loose.String(s.by)
		if by == "" {
			by = "A person"
		}
		label = fmt.Sprintf("%s corrected %d fact%s", by, n, plural(n))
	case len(seen) == 1:
		label = "Read " + loose.Show(src[0]["title"])
	case len(seen) > 0:
		label = fmt.Sprintf("Read %d sources", len(seen))
	default:
		label = fmt.Sprintf("The agents revised %d fact%s", n, plural(n))
	}
	why := sortedSet(s.why)
	return map[string]any{"at": s.at, "from": s.from, "kind": s.kind, "by": s.by, "label": label, "sources": src,
		"n_sources": len(seen), "tally": s.tally, "why": why[:min(3, len(why))], "folded": 1}
}

// sourceJSON names one source of a step.
func sourceJSON(id string, docs map[string]store.Row) map[string]any {
	d, ok := docs[id]
	if !ok {
		return map[string]any{"id": id, "title": "a source deleted since", "date": nil, "gone": true}
	}
	title := firstOr(loose.OrNil(d["title"]), loose.OrNil(d["source_ref"]))
	if title == nil {
		title = "Untitled source"
	}
	return map[string]any{"id": id, "title": title, "date": store.Map(d, "meta")["date"], "gone": false}
}

// foldSteps folds neighbouring steps so the axis stays usable.
func foldSteps(steps []map[string]any) []map[string]any {
	k := (len(steps) + filmMaxSteps - 1) / filmMaxSteps
	var out []map[string]any
	for i := 0; i < len(steps); i += k {
		out = append(out, foldGroup(steps[i:min(len(steps), i+k)]))
	}
	return out
}

// foldGroup is one folded step.
func foldGroup(g []map[string]any) map[string]any {
	tally := map[string]int{}
	people := map[string]bool{}
	ns, allPeople := 0, true
	var src []map[string]any
	for _, x := range g {
		for a, b := range x["tally"].(map[string]int) {
			tally[a] += b
		}
		if by := loose.String(x["by"]); by != "" {
			people[by] = true
		}
		ns += x["n_sources"].(int)
		allPeople = allPeople && x["kind"] == "person"
		src = append(src, x["sources"].([]map[string]any)...)
	}
	ps := strings.Join(sortedSet(people), ", ")
	label := fmt.Sprintf("%d moments: %d source%s read", len(g), ns, plural(ns))
	if ps != "" {
		label += ", corrections by " + ps
	}
	kind := "source"
	if allPeople {
		kind = "person"
	}
	return map[string]any{"at": g[len(g)-1]["at"], "from": g[0]["from"], "kind": kind, "by": loose.OrNil(ps),
		"label": label, "sources": src[:min(6, len(src))], "n_sources": ns, "tally": tally, "why": []string{},
		"folded": len(g)}
}

// pairs are statements that answer each other: a denial of something asserted, and what the contradiction pass
// linked.
func (f *film) pairs(ctx context.Context, kept []*filmFact) ([]map[string]any, error) {
	ids := map[string]bool{}
	for _, x := range kept {
		ids[x.id] = true
	}
	out := []map[string]any{}
	have := map[[2]string]bool{}
	for _, d := range denials(kept) {
		out = append(out, map[string]any{"a": d[0], "b": d[1], "reason": "denial"})
		have[d] = true
	}
	links, err := f.k.Store().RawRows(ctx, knowledge.FactLinks, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		a, b := store.Str(l, "a_id"), store.Str(l, "b_id")
		if store.Str(l, "status") == "applied" && ids[a] && ids[b] && !have[[2]string{a, b}] {
			out = append(out, map[string]any{"a": a, "b": b, "reason": firstOr(loose.OrNil(l["reason"]), l["kind"])})
			have[[2]string{a, b}] = true
		}
	}
	return out, nil
}

// denials are the facts that deny another one, each with the fact it denies.
func denials(kept []*filmFact) [][2]string {
	byTriple := map[string][]*filmFact{}
	var order []string
	for _, x := range kept {
		end := any(x.o)
		if x.o == "" {
			end = x.value
		}
		key := fmt.Sprintf("%s\x00%s\x00%v", x.s, x.p, end)
		if _, ok := byTriple[key]; !ok {
			order = append(order, key)
		}
		byTriple[key] = append(byTriple[key], x)
	}
	var out [][2]string
	for _, key := range order {
		for _, neg := range byTriple[key] {
			for _, pos := range byTriple[key] {
				if neg.stance == "negated" && pos.stance == "asserted" {
					out = append(out, [2]string{neg.id, pos.id})
				}
			}
		}
	}
	return out
}

// json writes a fact with its versions for the API.
func (x *filmFact) json() map[string]any {
	vs := make([]map[string]any, 0, len(x.vs))
	for _, v := range x.vs {
		d := store.Map(v, "data")
		feats, _ := d["features"].(map[string]any)
		tmp, _ := feats["temporal"].(map[string]any)
		vs = append(vs, map[string]any{"vf": v["valid_from"], "vt": v["valid_to"], "tf": v["tx_from"],
			"tt": v["tx_to"], "state": d["status"], "who": v["author_kind"], "by": v["author"], "why": v["reason"],
			"locked": loose.Present(d["locked"]), "conf": d["confidence"], "phrase": tmp["phrase"]})
	}
	return map[string]any{"id": x.id, "s": x.s, "o": loose.OrNil(x.o), "p": x.p, "label": x.label, "one": x.one,
		"value": x.value, "stance": x.stance, "versions": vs}
}

// validExtent is the first and last day any kept fact's valid time names.
func validExtent(kept []*filmFact) map[string]any {
	lo, hi := "", ""
	for _, x := range kept {
		for _, v := range x.vs {
			for _, t := range []string{store.Str(v, "valid_from"), store.Str(v, "valid_to")} {
				if t != "" {
					lo, hi = minStr(lo, t), max(hi, t)
				}
			}
		}
	}
	day := func(s string) any {
		if s == "" {
			return nil
		}
		return s[:min(10, len(s))]
	}
	return map[string]any{"min": day(lo), "max": day(hi)}
}

// nodes writes the shown entities.
func (f *film) nodes(chosen []string, born map[string]string, focusID string) []map[string]any {
	out := make([]map[string]any, 0, len(chosen))
	for _, n := range chosen {
		e := f.ents[n]
		var cls any
		if c, ok := f.o.Classes[store.Str(e, "class_id")]; ok {
			cls = c.Label
		}
		var known any
		if b, ok := born[n]; ok {
			known = b
		}
		out = append(out, map[string]any{"id": n, "name": e["name"], "class_id": e["class_id"], "class": cls,
			"degree": f.degree[n], "known_from": known, "focus": n == focusID})
	}
	return out
}
