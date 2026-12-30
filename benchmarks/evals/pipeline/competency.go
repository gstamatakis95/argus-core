// Competency questions (harness.competency_coverage): each question is a basic graph pattern over O*, rewritten through
// the alignment and run on the predicted knowledge base. The patterns are conjunctions of triple patterns with VALUES
// or a FILTER on a literal, which a small matcher evaluates the same way.

package pipeline

import (
	"maps"
	"sort"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// typePred is rdf:type in the matcher's graphs.
const typePred = "\x00a"

// resNS is the namespace of instance IRIs, which unlinked answers keep.
const resNS = "https://argus.example/id/"

// graph is a set of triples, indexed by predicate.
type graph map[string][][2]string

// add adds a triple once.
func (g graph) add(s, p, o string) {
	for _, x := range g[p] {
		if x[0] == s && x[1] == o {
			return
		}
	}
	g[p] = append(g[p], [2]string{s, o})
}

// pattern is a triple pattern: terms starting with ? are variables.
type pattern struct{ s, p, o string }

// query is a select over patterns with optional values for one variable and a literal filter.
type query struct {
	sel      string
	pats     []pattern
	valVar   string
	values   []string
	hasVals  bool
	filtVar  string
	filtLit  string
	hasFilte bool
}

// bind extends a binding with a term for a pattern position, false on a clash.
func bind(b map[string]string, term, v string) (map[string]string, bool) {
	if !strings.HasPrefix(term, "?") {
		return b, term == v
	}
	if cur, ok := b[term]; ok {
		return b, cur == v
	}
	n := make(map[string]string, len(b)+1)
	maps.Copy(n, b)
	n[term] = v
	return n, true
}

// run evaluates the query and returns the distinct values of the selected variable.
func (g graph) run(q query) map[string]bool {
	rows := []map[string]string{{}}
	if q.hasVals {
		rows = nil
		for _, v := range q.values {
			rows = append(rows, map[string]string{q.valVar: v})
		}
	}
	for _, p := range q.pats {
		var next []map[string]string
		for _, b := range rows {
			for _, t := range g[p.p] {
				if b1, ok := bind(b, p.s, t[0]); ok {
					if b2, ok := bind(b1, p.o, t[1]); ok {
						next = append(next, b2)
					}
				}
			}
		}
		rows = next
	}
	out := map[string]bool{}
	for _, b := range rows {
		if q.hasFilte && b[q.filtVar] != q.filtLit {
			continue
		}
		if v, ok := b[q.sel]; ok {
			out[v] = true
		}
	}
	return out
}

// goldGraph is the gold KB the documents evidence: types with every ancestor, and asserted facts that are not
// stale.
func goldGraph(g *Gold, loc *LocatedSet) graph {
	gg := graph{}
	for _, v := range loc.all() {
		for _, m := range v.Mentions {
			for c := g.Entities[m.Entity].Cls; c != ""; c = g.Parent[c] {
				gg.add(m.Entity, typePred, c)
			}
		}
	}
	stale := map[t3]bool{}
	for _, f := range g.Data.Facts {
		if f.ValidTo != "" && f.V == nil {
			stale[t3{f.S, f.P, f.O}] = true
		}
	}
	for _, v := range loc.all() {
		for _, f := range v.Facts {
			if f.Status == "asserted" && !stale[t3{f.S, f.P, f.O}] {
				gg.add(f.S, f.P, f.O)
			}
		}
	}
	return gg
}

// kbGraph is the predicted KB (export.kb_graph): committed, asserted facts that hold now.
func kbGraph(w *World, o *registry.Ontology) (graph, error) {
	kg := graph{}
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	in := map[string]bool{}
	for _, e := range ents {
		id := store.Str(e, "id")
		in[id] = true
		cid := o.Resolve(store.Str(e, "class_id"))
		if _, ok := o.Classes[cid]; !ok {
			continue
		}
		for _, c := range append([]string{cid}, o.Ancestors(cid)...) {
			kg.add(id, typePred, c)
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.And(expr.Eq("status", "committed"),
		expr.Eq("assertion_status", "asserted")))
	if err != nil {
		return nil, err
	}
	for _, a := range rows {
		p := o.Properties[o.Resolve(store.Str(a, "property_id"))]
		if p == nil || p.Status != "accepted" || !in[store.Str(a, "subject_id")] || !holdsNow(a) {
			continue
		}
		if p.Kind == "object" {
			if ob := store.Str(a, "object_id"); in[ob] {
				kg.add(store.Str(a, "subject_id"), p.ID, ob)
			}
			continue
		}
		kg.add(store.Str(a, "subject_id"), p.ID, literalText(store.Str(a, "value_norm"), p.Range))
	}
	return kg, nil
}

// literalText is str() of the literal the export writes for a value.
func literalText(v, rng string) string {
	if rng == "integer" {
		if n, err := strconv.Atoi(strings.TrimSpace(strings.ReplaceAll(v, "_", ""))); err == nil {
			return strconv.Itoa(n)
		}
	}
	return v
}

// holdsNow tells whether a fact's valid interval is open on evalDay (store.holds with no view).
func holdsNow(a store.Row) bool {
	to := store.Str(a, "valid_to")
	return to == "" || evalDay < to
}

// patterns rewrites a question for the gold or the predicted side, nil when the alignment cannot.
func patterns(q gold.Question, side string, g *Gold, al *Alignment) []pattern {
	if q.Cls != "" {
		c := q.Cls
		if side == "pred" {
			var ok bool
			if c, ok = al.PredOf("class", q.Cls); !ok {
				return nil
			}
		}
		return []pattern{{"?x", typePred, c}}
	}
	var tr []pattern
	for _, pv := range q.Path {
		tr = append(tr, pattern{q.S, pv[0], pv[1]})
	}
	if len(q.Then) == 3 {
		tr = append(tr, pattern{q.Then[0], q.Then[1], q.Then[2]})
	}
	if side == "gold" {
		return tr
	}
	out := make([]pattern, 0, len(tr))
	for _, t := range tr {
		kind := "attribute"
		if _, ok := g.Relations[t.p]; ok {
			kind = "relation"
		}
		pp, ok := al.PredOf(kind, t.p)
		if !ok {
			return nil
		}
		s, o := t.s, t.o
		if kind == "relation" && al.Inverse(pp) {
			s, o = o, s
		}
		out = append(out, pattern{s, pp, o})
	}
	return out
}

// competency runs every question on both sides and scores the answers.
func competency(w *World, o *registry.Ontology, g *Gold, ls *linkState, loc *LocatedSet, cfg Config) (M, error) {
	gg := goldGraph(g, loc)
	pg, err := kbGraph(w, o)
	if err != nil {
		return nil, err
	}
	rev := map[string][]string{}
	pes := make([]string, 0, len(ls.link))
	for pe := range ls.link {
		pes = append(pes, pe)
	}
	sort.Strings(pes)
	for _, pe := range pes {
		rev[ls.link[pe]] = append(rev[ls.link[pe]], pe)
	}
	rng := seeded.New(uint64(cfg.Seed))
	mentioned := map[string]bool{}
	for _, v := range loc.all() {
		for _, m := range v.Mentions {
			mentioned[m.Entity] = true
		}
	}
	results := []any{}
	correct, rewritable, f1sum := 0, 0, 0.0
	for _, q := range g.Data.CompetencyQuestions() {
		binds := []string{""}
		if len(q.Bind) == 2 {
			var pool []string
			for e := range mentioned {
				if g.IsA(g.Entities[e].Cls, q.Bind[1]) {
					pool = append(pool, e)
				}
			}
			sort.Strings(pool)
			binds = seeded.Sample(rng, pool, min(4, len(pool)))
		}
		for _, b := range binds {
			r := answer(q, b, gg, pg, g, ls, rev)
			if r == nil {
				continue
			}
			results = append(results, r)
			correct += basic.Bit(r["correct"].(bool))
			rewritable += basic.Bit(r["rewritable"].(bool))
			f1sum += r["answer_f1"].(float64)
		}
	}
	n := len(results)
	out := M{"coverage": ratio(correct, n), "n_questions": n, "rewritable": ratio(rewritable, n),
		"mean_answer_f1": nil, "questions": results}
	if n > 0 {
		out["mean_answer_f1"] = basic.Round(f1sum/float64(n), 4)
	}
	return out, nil
}

// answer runs one question with one bound entity ("" for none), nil when gold has no answer.
func answer(q gold.Question, b string, gg, pg graph, g *Gold, ls *linkState, rev map[string][]string) M {
	gp, pp := patterns(q, "gold", g, ls.al), patterns(q, "pred", g, ls.al)
	gq, pq := query{sel: q.Select, pats: gp}, query{sel: q.Select, pats: pp}
	if b != "" {
		gq.valVar, gq.values, gq.hasVals = q.Bind[0], []string{b}, true
		pq.valVar, pq.values, pq.hasVals = q.Bind[0], rev[b], true
	}
	if len(q.BindLit) == 2 {
		gq.filtVar, gq.filtLit, gq.hasFilte = q.BindLit[0], q.BindLit[1], true
		pq.filtVar, pq.filtLit, pq.hasFilte = q.BindLit[0], q.BindLit[1], true
	}
	want := gg.run(gq)
	if len(want) == 0 {
		return nil
	}
	got := map[string]bool{}
	if pp != nil && (b == "" || len(rev[b]) > 0) {
		for v := range pg.run(pq) {
			if l, ok := ls.link[v]; ok {
				got[l] = true
			} else if isEntity(pg, v) {
				got[resNS+v] = true
			} else {
				got[v] = true
			}
		}
	}
	inter := 0
	for v := range want {
		inter += basic.Bit(got[v])
	}
	p := 0.0
	if len(got) > 0 {
		p = float64(inter) / float64(len(got))
	}
	r := float64(inter) / float64(len(want))
	var bound any
	if b != "" {
		bound = b
	}
	return M{"question": q.Text, "bound": bound, "rewritable": pp != nil, "correct": setEq(want, got),
		"answer_f1": basic.Round(metrics.HMean(p, r), 4), "n_expected": len(want), "n_returned": len(got)}
}

// isEntity tells whether a term is an instance of the predicted graph (typed), not a literal.
func isEntity(g graph, v string) bool {
	for _, t := range g[typePred] {
		if t[0] == v {
			return true
		}
	}
	return false
}

// setEq tells equal sets.
func setEq(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}
