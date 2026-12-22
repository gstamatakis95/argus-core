// argus eval-knowledge (evals/knowledge.py): the three knowledge passes (entity resolution beyond the name,
// contradiction handling, entity summaries) scored on a small knowledge base with planted cases and known answers,
// written straight to the store so the score does not depend on extraction. No model is called.

package evals

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// scenarioOntology is the scenario's ontology.
func scenarioOntology() *knowledge.MemOntology {
	o := knowledge.NewMemOntology()
	o.AddClass(knowledge.Class{ID: "c_org", Label: "organization"})
	o.AddClass(knowledge.Class{ID: "c_acc", Label: "account", Parent: "c_org"})
	o.AddClass(knowledge.Class{ID: "c_person", Label: "person"})
	o.AddClass(knowledge.Class{ID: "c_contact", Label: "contact", Parent: "c_person"})
	for _, c := range [][2]string{{"c_feature", "feature"}, {"c_tool", "tool"}, {"c_plan", "plan"},
		{"c_ticket", "ticket"}} {
		o.AddClass(knowledge.Class{ID: c[0], Label: c[1]})
	}
	for _, p := range []knowledge.Property{
		{ID: "p_uses", Kind: "object", Label: "uses", Domain: "c_acc", Range: "c_feature", Cardinality: "many"},
		{ID: "p_int", Kind: "object", Label: "integrates with", Domain: "c_acc", Range: "c_tool", Cardinality: "many"},
		{ID: "p_sub", Kind: "object", Label: "subscribes to", Domain: "c_acc", Range: "c_plan", Cardinality: "one"},
		{ID: "p_works", Kind: "object", Label: "works for", Domain: "c_contact", Range: "c_acc", Cardinality: "one"},
		{ID: "p_raised", Kind: "object", Label: "raised by", Domain: "c_ticket", Range: "c_acc", Cardinality: "one"},
		{ID: "p_email", Kind: "data", Label: "email", Domain: "c_person", Range: "string", Cardinality: "one"},
	} {
		o.AddProperty(p)
	}
	o.SetKey("c_person", "p_email")
	return o
}

// kworld is one scenario knowledge base in a namespace of its own.
type kworld struct {
	ctx    context.Context
	d      *db.DB
	sp     scope.Scope
	k      *knowledge.Knowledge
	onto   *knowledge.MemOntology
	review *knowledge.MemReview
	docs   *knowledge.MemDocs
	ids    map[string]string
	docOf  map[string]string
	body   map[string]string
	facts  []string
}

// open opens the knowledge domain of the world, with a judge for model-mode summaries.
func (w *kworld) open(j knowledge.Judge) (*knowledge.Knowledge, error) {
	modes := knowledge.Modes{Resolution: "auto", Contradiction: "rules", Summaries: "template"}
	return knowledge.Open(w.ctx, w.d, w.sp, knowledge.Options{Registry: w.onto, Review: w.review, Docs: w.docs,
		Modes: &modes, Judge: j})
}

// buildScenario writes the scenario into a fresh namespace.
func buildScenario(ctx context.Context, d *db.DB) (*kworld, error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	sp, err := scope.New("eval", "k"+hex.EncodeToString(b))
	if err != nil {
		return nil, err
	}
	w := &kworld{ctx: scope.With(ctx, sp), d: d, sp: sp, onto: scenarioOntology(), review: knowledge.NewMemReview(),
		docs: knowledge.NewMemDocs(), ids: map[string]string{}, docOf: map[string]string{}, body: map[string]string{}}
	if w.k, err = w.open(nil); err != nil {
		return nil, err
	}
	for _, e := range scenarioEntities {
		id, err := w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: e[1], Name: e[0]})
		if err != nil {
			return nil, err
		}
		w.ids[e[0]] = id
	}
	for _, f := range scenarioFacts {
		id, err := w.fact(f)
		if err != nil {
			return nil, err
		}
		w.facts = append(w.facts, id)
	}
	return w, nil
}

// doc is the document of a date ("" is undated), made when it is new.
func (w *kworld) doc(date string) string {
	key := date
	if key == "" {
		key = "undated"
	}
	if id, ok := w.docOf[key]; ok {
		return id
	}
	id := "doc_" + strings.ReplaceAll(key, "-", "")
	w.docs.Put(knowledge.Document{ID: id, Title: "Call of " + key, SourceRef: "scenario-" + key, Date: date})
	w.docOf[key] = id
	return id
}

// fact writes a committed fact with its evidence and mentions.
func (w *kworld) fact(f scenarioFact) (string, error) {
	prop, _ := w.onto.Property(f.P)
	doc := w.doc(f.Date)
	start := len([]rune(w.body[doc]))
	w.body[doc] += f.Quote + "\n"
	var vf any
	if f.Date != "" {
		vf = f.Date
	}
	r := store.Row{"subject_id": w.ids[f.S], "property_id": f.P, "assertion_status": f.Status, "confidence": 0.9,
		"status": "committed", "valid_from": vf, "valid_to": nil, "ontology_version": w.onto.Version(),
		"origin": "agent", "locked": f.Locked, "features": map[string]any{"support": 1}}
	if prop.Kind == "object" {
		r["object_id"] = w.ids[f.O]
	} else {
		r["value"], r["value_norm"] = f.O, f.O
	}
	aid, err := w.k.Store().Insert(w.ctx, knowledge.Assertions, r)
	if err != nil {
		return "", err
	}
	if _, err := w.k.AddEvidence(w.ctx, "assertion", aid, knowledge.Span{DocID: doc, Start: start,
		End: start + len([]rune(f.Quote)), Quote: f.Quote}); err != nil {
		return "", err
	}
	return aid, w.mentions(f, doc, start)
}

// mentions writes the mentions of a fact's subject and object found in its quote.
func (w *kworld) mentions(f scenarioFact, doc string, start int) error {
	seen := map[string]bool{}
	for _, name := range []string{f.S, f.O} {
		if _, ok := w.ids[name]; !ok || seen[name] {
			continue
		}
		seen[name] = true
		n := strings.TrimRight(name, ".")
		at := strings.Index(f.Quote, n)
		if at < 0 {
			continue
		}
		at = len([]rune(f.Quote[:at]))
		e, err := w.k.Entity(w.ctx, w.ids[name])
		if err != nil {
			return err
		}
		if _, err := w.k.Store().Insert(w.ctx, knowledge.Mentions, store.Row{"doc_id": doc, "start": start + at,
			"end": start + at + len([]rune(n)), "text": n, "entity_id": w.ids[name],
			"class_id": e["class_id"]}); err != nil {
			return err
		}
	}
	return nil
}

// rows reads every row of a table.
func (w *kworld) rows(t *store.Table, where expr.Expr) ([]store.Row, error) {
	return w.k.Store().Rows(w.ctx, t, store.Query{Where: where})
}

// snapshot is a sorted dump of entities and facts, and with mentions what undoing must restore.
func (w *kworld) snapshot(withMentions bool) (string, error) {
	var parts []string
	ents, err := w.rows(knowledge.Entities, nil)
	if err != nil {
		return "", err
	}
	for _, r := range ents {
		parts = append(parts, fmt.Sprint("E", r["id"], r["status"], store.Str(r, "merged_into"),
			store.Strings(r, "aliases")))
	}
	facts, err := w.rows(knowledge.Assertions, nil)
	if err != nil {
		return "", err
	}
	for _, r := range facts {
		if withMentions {
			parts = append(parts, fmt.Sprint("A", r["id"], r["subject_id"], store.Str(r, "object_id")))
		} else {
			parts = append(parts, fmt.Sprint("A", r["id"], r["subject_id"], store.Str(r, "object_id"), r["status"],
				store.Str(r, "valid_to")))
		}
	}
	if withMentions {
		ms, err := w.rows(knowledge.Mentions, nil)
		if err != nil {
			return "", err
		}
		for _, r := range ms {
			parts = append(parts, fmt.Sprint("M", r["id"], r["entity_id"]))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n"), nil
}

// pairKey is an unordered pair of names.
func pairKey(a, b string) [2]string {
	if a > b {
		a, b = b, a
	}
	return [2]string{a, b}
}

// kgates are name, metric, comparison, threshold and whether the gate is hard.
var kgates = []struct {
	name, key, cmp, thr string
	hard                bool
}{
	{"Automatic merges that are correct", "merge_precision", ">=", "1.0", true},
	{"Pairs kept apart that should be", "apart_respected", ">=", "1.0", true},
	{"True duplicates found (merged or suggested)", "duplicate_recall", ">=", "0.8", false},
	{"Suggestions that are true duplicates", "suggestion_precision", ">=", "0.5", false},
	{"Retired facts that should have been retired", "retire_precision", ">=", "1.0", true},
	{"Facts that should be retired and were", "retire_recall", ">=", "0.8", false},
	{"Retired at the right date", "retire_date_accuracy", ">=", "1.0", false},
	{"Facts a person confirmed that the agent retired", "locked_retired", "<=", "0", true},
	{"Summary sentences backed by at least one quote", "summary_support", ">=", "1.0", true},
	{"Current facts covered by the summary of their subject", "summary_coverage", ">=", "0.95", false},
	{"Unsupported sentences from a backend that got in", "unsupported_admitted", "<=", "0", true},
	{"Undo restores the state exactly", "undo_exact", ">=", "1.0", true},
	{"A second run changes nothing", "idempotent", ">=", "1.0", true},
}

// RunKnowledge builds the scenario, runs the passes and checks every gate.
func RunKnowledge(ctx context.Context, d *db.DB) (M, error) {
	w, err := buildScenario(ctx, d)
	if err != nil {
		return nil, err
	}
	m := M{}
	res, err := w.resolution(m)
	if err != nil {
		return nil, err
	}
	undone, err := undoMerges(ctx, d, m["merges"].(int) > 0)
	if err != nil {
		return nil, err
	}
	con, err := w.contradictions(m)
	if err != nil {
		return nil, err
	}
	linkOK, err := w.undoLink()
	if err != nil {
		return nil, err
	}
	m["undo_exact"] = 0.0
	if linkOK && undone {
		m["undo_exact"] = 1.0
	}
	if err := w.summaries(m); err != nil {
		return nil, err
	}
	if m["idempotent"], err = w.idempotent(); err != nil {
		return nil, err
	}
	return knowledgeResult(m, res, con), nil
}

// knowledgeResult checks the gates and assembles the result.
func knowledgeResult(m M, res, con map[string]int) M {
	gates := []M{}
	passed, hard := 0, true
	for _, g := range kgates {
		v, _ := num(m[g.key])
		var thr float64
		_, _ = fmt.Sscan(g.thr, &thr)
		ok := v >= thr
		if g.cmp == "<=" {
			ok = v <= thr
		}
		passed += b2i(ok)
		hard = hard && (ok || !g.hard)
		gates = append(gates, M{"gate": g.name, "key": g.key, "value": m[g.key], "threshold": g.cmp + " " + g.thr,
			"hard": g.hard, "passed": ok})
	}
	return M{"metrics": m, "gates": gates, "passes": M{"resolution": res, "contradiction": con},
		"summary": M{"passed": passed, "total": len(gates), "hard_gates_passed": hard},
		"scenario": M{"entities": len(scenarioEntities), "facts": len(scenarioFacts),
			"planted_pairs": len(scenarioPairs)}}
}

// b2i is 1 for true.
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// share is round(a / b, 4), or the default when b is zero.
func share(a, b int, def float64) float64 {
	if b == 0 {
		return def
	}
	return metrics.Round(float64(a)/float64(b), 4)
}

// sortedPairs lists pairs in order, as sorted lists.
func sortedPairs(ps map[[2]string]bool, keep func([2]string) bool) []any {
	var ks [][2]string
	for p := range ps {
		if keep(p) {
			ks = append(ks, p)
		}
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i][0] < ks[j][0] || ks[i][0] == ks[j][0] && ks[i][1] < ks[j][1] })
	out := []any{}
	for _, p := range ks {
		out = append(out, []any{p[0], p[1]})
	}
	return out
}

// resolution runs entity resolution and scores the merges and suggestions.
func (w *kworld) resolution(m M) (map[string]int, error) {
	group := map[string]string{}
	for _, e := range scenarioEntities {
		group[e[0]] = e[2]
	}
	nameOf := map[string]string{}
	for n, id := range w.ids {
		nameOf[id] = n
	}
	res, err := w.k.NewResolver(knowledge.DefaultResParams()).Run(w.ctx, "")
	if err != nil {
		return nil, err
	}
	merges, err := w.k.Merges(w.ctx, "applied")
	if err != nil {
		return nil, err
	}
	merged, suggested := map[[2]string]bool{}, map[[2]string]bool{}
	for _, x := range merges {
		merged[pairKey(nameOf[store.Str(x, "source_id")], nameOf[store.Str(x, "target_id")])] = true
	}
	items, err := w.review.Items(w.ctx, "duplicate")
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		if ns := store.Strings(it.Payload, "names"); len(ns) == 2 {
			suggested[pairKey(ns[0], ns[1])] = true
		}
	}
	same := func(p [2]string) bool { return group[p[0]] == group[p[1]] }
	scorePairs(m, merged, suggested, same)
	return res, nil
}

// scorePairs scores merged and suggested pairs against the planted ones.
func scorePairs(m M, merged, suggested map[[2]string]bool, same func([2]string) bool) {
	count := func(ps map[[2]string]bool, f func([2]string) bool) int {
		n := 0
		for p := range ps {
			n += b2i(f(p))
		}
		return n
	}
	trueDup, apart, strong := map[[2]string]bool{}, map[[2]string]bool{}, 0
	strongHit := 0
	for _, p := range scenarioPairs {
		k := pairKey(p[0], p[1])
		switch p[2] {
		case "merge":
			trueDup[k] = true
			strong++
			strongHit += b2i(merged[k])
		case "find":
			trueDup[k] = true
		default:
			apart[k] = true
		}
	}
	found := count(trueDup, func(p [2]string) bool { return merged[p] || suggested[p] })
	m["merges"], m["suggestions"] = len(merged), len(suggested)
	m["merge_precision"] = share(count(merged, same), len(merged), 1.0)
	m["merge_recall_strong"] = share(strongHit, strong, 0)
	m["duplicate_recall"] = share(found, len(trueDup), 0)
	m["suggestion_precision"] = share(count(suggested, same), len(suggested), 1.0)
	m["apart_respected"] = metrics.Round(1-float64(count(apart, func(p [2]string) bool { return merged[p] }))/
		float64(len(apart)), 4)
	m["wrong_merges"] = sortedPairs(merged, func(p [2]string) bool { return !same(p) })
	m["wrong_suggestions"] = sortedPairs(suggested, func(p [2]string) bool { return !same(p) })
	m["missed_duplicates"] = sortedPairs(trueDup, func(p [2]string) bool { return !merged[p] && !suggested[p] })
}

// undoMerges builds the scenario again, merges, undoes every merge newest first and checks the state is the one
// before and that the pairs stay apart afterwards. Without merges there is nothing to check.
func undoMerges(ctx context.Context, d *db.DB, any bool) (bool, error) {
	if !any {
		return true, nil
	}
	w, err := buildScenario(ctx, d)
	if err != nil {
		return false, err
	}
	base, err := w.snapshot(true)
	if err != nil {
		return false, err
	}
	if _, err := w.k.NewResolver(knowledge.DefaultResParams()).Run(w.ctx, ""); err != nil {
		return false, err
	}
	ms, err := w.k.Merges(w.ctx, "applied")
	if err != nil {
		return false, err
	}
	sort.SliceStable(ms, func(i, j int) bool { return store.Str(ms[i], "created_at") > store.Str(ms[j], "created_at") })
	for _, x := range ms {
		if _, _, err := w.k.UndoMerge(w.ctx, store.Str(x, "id"), "eval"); err != nil {
			return false, err
		}
	}
	got, err := w.snapshot(true)
	if err != nil {
		return false, err
	}
	again, err := w.k.NewResolver(knowledge.DefaultResParams()).Run(w.ctx, "")
	if err != nil {
		return false, err
	}
	return got == base && again["merged"] == 0, nil
}

// contradictions runs contradiction handling and scores what was retired and asked about.
func (w *kworld) contradictions(m M) (map[string]int, error) {
	con, err := w.k.Contradictions(w.ctx, nil)
	if err != nil {
		return nil, err
	}
	all, err := w.rows(knowledge.Assertions, nil)
	if err != nil {
		return nil, err
	}
	rows := map[string]store.Row{}
	for _, a := range all {
		rows[store.Str(a, "id")] = a
	}
	items, err := w.review.Items(w.ctx, "contradiction")
	if err != nil {
		return nil, err
	}
	asks := map[string]bool{}
	for _, it := range items {
		asks[it.TargetID] = true
	}
	scoreRetired(m, rows, asks, w.facts)
	return con, nil
}

// scoreRetired compares the retired and asked-about facts with the planted fates.
func scoreRetired(m M, rows map[string]store.Row, asks map[string]bool, ids []string) {
	should, wantAsk := map[string]string{}, map[string]bool{}
	for i, f := range scenarioFacts {
		switch f.Fate {
		case "":
		case "ask":
			wantAsk[ids[i]] = true
		default:
			should[ids[i]] = f.Fate
		}
	}
	retired, hit, dateOK, locked := 0, 0, 0, 0
	wrong, missed := []any{}, []any{}
	for i, f := range scenarioFacts {
		a := rows[ids[i]]
		isRet := store.Str(a, "status") == "superseded"
		want, sh := should[ids[i]]
		label := fmt.Sprintf("%s / %s (%s)", f.S, f.O, f.Status)
		retired += b2i(isRet)
		hit += b2i(isRet && sh)
		dateOK += b2i(isRet && sh && store.Str(a, "valid_to") == want)
		locked += b2i(isRet && store.Bool(a, "locked"))
		if isRet && !sh {
			wrong = append(wrong, label)
		}
		if !isRet && sh {
			missed = append(missed, label)
		}
	}
	askHit := 0
	for id := range asks {
		askHit += b2i(wantAsk[id])
	}
	m["retired"], m["asked"] = retired, len(asks)
	m["retire_precision"] = share(hit, retired, 1.0)
	m["retire_recall"] = share(hit, len(should), 0)
	m["retire_date_accuracy"] = share(dateOK, max(1, hit), 0)
	m["ask_recall"] = share(askHit, len(wantAsk), 0)
	m["unexpected_asks"] = len(asks) - askHit
	m["locked_retired"], m["wrongly_retired"], m["missed_retirements"] = locked, wrong, missed
}

// undoLink undoes the first retirement, checks the fact is current again and stays so on the next run, then
// retires it again so the summaries see the scenario as it was.
func (w *kworld) undoLink() (bool, error) {
	links, err := w.k.Links(w.ctx, "", "applied")
	if err != nil || len(links) == 0 {
		return true, err
	}
	l := links[0]
	if _, err := w.k.UndoLink(w.ctx, store.Str(l, "id"), "eval"); err != nil {
		return false, err
	}
	b := store.Str(l, "b_id")
	a, err := w.k.Store().Get(w.ctx, knowledge.Assertions, b)
	if err != nil {
		return false, err
	}
	ok := store.Str(a, "status") == "committed" && store.Str(a, "valid_to") == ""
	if _, err := w.k.Contradictions(w.ctx, nil); err != nil {
		return false, err
	}
	if a, err = w.k.Store().Get(w.ctx, knowledge.Assertions, b); err != nil {
		return false, err
	}
	ok = ok && store.Str(a, "status") == "committed"
	hctx := w.k.Store().Acting(w.ctx, "human", "eval", store.Str(l, "reason"), false)
	_, err = w.k.CloseValid(hctx, b, store.Str(l, "ended_at"), store.Str(l, "reason"), store.Str(l, "a_id"))
	return ok, err
}

// summaries writes the summaries and scores support, coverage and the dropping of invented sentences.
func (w *kworld) summaries(m M) error {
	if _, err := w.k.NewSummaries(w.ctx, nil).Refresh(w.ctx, nil, false); err != nil {
		return err
	}
	cur, err := w.rows(knowledge.EntitySummaries, expr.Eq("current", true))
	if err != nil {
		return err
	}
	cited, n, backed := map[string]map[string]bool{}, 0, 0
	for _, r := range cur {
		cited[store.Str(r, "entity_id")] = map[string]bool{}
		for _, s := range store.List(r, "sentences") {
			sm, _ := s.(map[string]any)
			n++
			backed += b2i(len(store.List(sm, "quotes")) > 0 && len(store.List(sm, "fact_ids")) > 0)
			for _, id := range store.Strings(sm, "fact_ids") {
				cited[store.Str(r, "entity_id")][id] = true
			}
		}
	}
	covered, live, err := w.coverage(cited)
	if err != nil {
		return err
	}
	admitted, dropped, err := w.inventing(cur)
	if err != nil {
		return err
	}
	m["summaries"], m["summary_sentences"] = len(cur), n
	m["summary_support"] = share(backed, n, 0)
	m["summary_coverage"] = share(covered, live, 0)
	m["unsupported_admitted"], m["unsupported_dropped"] = admitted, dropped
	return nil
}

// coverage counts the current facts cited by the summary of their subject.
func (w *kworld) coverage(cited map[string]map[string]bool) (int, int, error) {
	facts, err := w.rows(knowledge.Assertions, expr.Eq("status", "committed"))
	if err != nil {
		return 0, 0, err
	}
	covered, live := 0, 0
	for _, a := range facts {
		if store.Str(a, "valid_to") != "" {
			continue
		}
		live++
		subj, err := w.k.Entity(w.ctx, store.Str(a, "subject_id"))
		if err != nil {
			return 0, 0, err
		}
		covered += b2i(cited[store.Str(subj, "id")][store.Str(a, "id")])
	}
	return covered, live, nil
}

// inventing builds one summary with a backend that invents sentences: how many got in, how many were dropped.
func (w *kworld) inventing(cur []store.Row) (int, int, error) {
	var some string
	for _, r := range cur {
		if store.Int(r, "fact_count") >= 2 {
			some = store.Str(r, "entity_id")
			break
		}
	}
	if some == "" {
		return 0, 0, nil
	}
	k, err := w.open(inventing{})
	if err != nil {
		return 0, 0, err
	}
	inv := k.NewSummaries(w.ctx, nil).WithMode("model")
	ent, err := k.Entity(w.ctx, some)
	if err != nil {
		return 0, 0, err
	}
	facts, err := inv.Facts(w.ctx, some)
	if err != nil {
		return 0, 0, err
	}
	b, err := inv.Build(w.ctx, ent, facts)
	if err != nil {
		return 0, 0, err
	}
	admitted := 0
	for _, s := range b.Sentences {
		txt, _ := s["text"].(string)
		admitted += b2i(strings.Contains(txt, "churn") || strings.Contains(txt, "1999"))
	}
	return admitted, b.Dropped, nil
}

// idempotent runs every pass again and tells whether anything changed.
func (w *kworld) idempotent() (float64, error) {
	snap, err := w.snapshot(false)
	if err != nil {
		return 0, err
	}
	r2, err := w.k.NewResolver(knowledge.DefaultResParams()).Run(w.ctx, "")
	if err != nil {
		return 0, err
	}
	c2, err := w.k.Contradictions(w.ctx, nil)
	if err != nil {
		return 0, err
	}
	s2, err := w.k.NewSummaries(w.ctx, nil).Refresh(w.ctx, nil, false)
	if err != nil {
		return 0, err
	}
	after, err := w.snapshot(false)
	if err != nil {
		return 0, err
	}
	if after != snap || r2["merged"]+r2["suggested"]+c2["retired"]+c2["asked"]+s2["written"] != 0 {
		return 0, nil
	}
	return 1, nil
}

// inventing is a backend whose summaries include sentences with nothing behind them; they must not get in.
type inventing struct{}

// Name names the backend.
func (inventing) Name() string { return "inventing" }

// Contradicts is never asked.
func (inventing) Contradicts(context.Context, *commonv1.Models, knowledge.FactCard, knowledge.FactCard) (string,
	float64, error) {
	return "compatible", 0, nil
}

// Summarize restates two facts and invents two sentences.
func (inventing) Summarize(_ context.Context, _ *commonv1.Models, entity map[string]any,
	facts []map[string]any) ([]knowledge.Drafted, error) {
	var out []knowledge.Drafted
	for _, f := range facts[:min(2, len(facts))] {
		id, _ := f["id"].(string)
		out = append(out, knowledge.Drafted{Text: fmt.Sprintf("%v %v %v.", entity["name"], f["property"], f["other"]),
			FactIDs: []string{id}})
	}
	return append(out, knowledge.Drafted{Text: fmt.Sprintf("%v is about to churn.", entity["name"]),
		FactIDs: []string{}}, knowledge.Drafted{Text: fmt.Sprintf("%v was founded in 1999.", entity["name"]),
		FactIDs: []string{"asr_does_not_exist"}}), nil
}

// KnowledgeMarkdown is the gate table.
func KnowledgeMarkdown(res M) string {
	out := []string{"| Gate | Value | Threshold | Hard | Result |", "| --- | --- | --- | --- | --- |"}
	for _, g := range res["gates"].([]M) {
		hard, ok := "no", "FAIL"
		if g["hard"] == true {
			hard = "yes"
		}
		if g["passed"] == true {
			ok = "pass"
		}
		out = append(out, fmt.Sprintf("| %v | %v | %v | %s | %s |", g["gate"], pyNum(g["value"]), g["threshold"], hard,
			ok))
	}
	return strings.Join(out, "\n")
}

// pyNum renders a number as Python's str does (1.0, not 1).
func pyNum(v any) string {
	if f, ok := v.(float64); ok && f == float64(int64(f)) {
		return fmt.Sprintf("%.1f", f)
	}
	return fmt.Sprint(v)
}

// knowledgeCmd is argus eval-knowledge.
func knowledgeCmd(ctx context.Context, args []string, env Env) error {
	fs := flag.NewFlagSet("eval-knowledge", flag.ContinueOnError)
	fs.SetOutput(env.Err)
	out := fs.String("out", "", "write the result JSON here")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if env.DatabaseURL == "" {
		return ErrNoDatabase
	}
	pe, err := pipeline.OpenEnv(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pe.Close()
	res, err := RunKnowledge(ctx, pe.KnowledgeDB())
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(env.Out, KnowledgeMarkdown(res))
	if *out != "" {
		if err := writeJSON(*out, res); err != nil {
			return err
		}
	}
	if res["summary"].(M)["hard_gates_passed"] != true {
		return ErrGates
	}
	return nil
}

// writeJSON writes a result file, making its directory.
func writeJSON(file string, v any) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o600)
}
