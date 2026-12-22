// argus eval-active (evals/active.py): does the active review order earn its keep? Synthetic corpora are read by
// the agents, a reviewer who knows the gold answers works through a queue a batch at a time, and each ordering is
// scored by how fast it finds the wrong facts and how well the confidence fits the facts nobody has looked at.
// Natural worlds use the rule-based extractor as it is; noisy worlds wrap it so that some facts are corrupted on
// purpose, more often for some wordings, while their stated confidence barely moves.

package evals

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pyrand"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// The seeds, domains, batch size and review budgets of the experiment.
var (
	DevSeeds      = []int{7, 8, 9}
	TestSeeds     = []int{11, 12, 13, 14, 15}
	activeDomains = []string{"saas_support", "insurance_claims"}
	budgets       = []float64{0.1, 0.2, 0.3}
)

// batch is how many facts a reviewer takes at a time.
const batch = 10

// unitHash is a number in [0, 1) from a hash of the parts (active._u).
func unitHash(parts ...any) float64 {
	s := make([]string, len(parts))
	for i, p := range parts {
		s[i] = fmt.Sprint(p)
	}
	h := sha256.Sum256([]byte(strings.Join(s, "|")))
	n, _ := new(big.Int).SetString(hex.EncodeToString(h[:])[:12], 16)
	f, _ := new(big.Float).SetInt(n).Float64()
	return f / float64(int64(1)<<48)
}

// Noisy is the rule-based extractor made to be wrong in patches: a fact is corrupted with probability base, times
// hardMult when the first word of its predicate is one of the seed's hard words, times hedgedMult when it is not a
// plain assertion. A relation moves to another entity nearby, a value changes a digit, else the status flips; the
// stated confidence drops by 0.15 for a third of them.
type Noisy struct {
	*extraction.Heuristic
	Seed                       int
	Base, HardMult, HedgedMult float64
}

// NewNoisy is the noisy extractor of a seed with the Python defaults.
func NewNoisy(seed int) *Noisy {
	return &Noisy{Heuristic: extraction.NewHeuristic(), Seed: seed, Base: 0.04, HardMult: 9.0, HedgedMult: 3.0}
}

// Name names the backend.
func (n *Noisy) Name() string { return "heuristic+noise" }

// hard tells whether a predicate's first word is one the seed made hard.
func (n *Noisy) hard(pred string) bool {
	w := ""
	if f := strings.Fields(pred); len(f) > 0 {
		w = strings.ToLower(f[0])
		if r := []rune(w); len(r) > 5 {
			w = string(r[:5])
		}
	}
	return unitHash(n.Seed, "hard", w) < 0.2
}

// pyTarget is Python's f.object or f.value.
func pyTarget(f *extraction.RawFact) string {
	if f.HasObject && f.Object != "" {
		return f.Object
	}
	if f.HasValue {
		return f.Value
	}
	return "None"
}

// Extract reads a chunk with the rules and corrupts some facts.
func (n *Noisy) Extract(ctx context.Context, ch extraction.Chunk, schema *extraction.SchemaView,
	docCtx map[string]any) (*extraction.Extraction, error) {
	out, err := n.Heuristic.Extract(ctx, ch, schema, docCtx)
	if err != nil || out == nil {
		return out, err
	}
	var names []string
	for _, m := range out.Mentions {
		if !m.Pronoun {
			names = append(names, m.Text)
		}
	}
	for _, f := range out.Facts {
		rate := n.Base
		if n.hard(f.Predicate) {
			rate *= n.HardMult
		}
		if f.Status != "asserted" {
			rate *= n.HedgedMult
		}
		if unitHash(n.Seed, "hit", f.Quote, f.Predicate, pyTarget(f)) >= rate {
			continue
		}
		corrupt(f, names, pyrand.NewString(fmt.Sprintf("%d|%s|%s", n.Seed, f.Quote, f.Predicate)))
	}
	return out, nil
}

// corrupt makes one fact wrong.
func corrupt(f *extraction.RawFact, names []string, rng *pyrand.Rand) {
	others, digits := otherNames(f, names), digitsOf(f.Value)
	how := rng.Random()
	switch {
	case f.HasObject && len(others) > 0 && how < 0.7:
		f.Object, f.ObjectType = pyrand.Choice(rng, others), ""
	case f.HasValue && len(digits) > 0 && how < 0.7:
		v := []rune(f.Value)
		i := pyrand.Choice(rng, digits)
		v[i] = rune('0' + (int(v[i]-'0')+rng.RandInt(1, 8))%10)
		f.Value = string(v)
	case f.Status == "asserted":
		f.Status = "negated"
	default:
		f.Status = "asserted"
	}
	if rng.Random() < 0.33 {
		f.Confidence = max(0.3, f.Confidence-0.15)
	}
}

// otherNames are the names a wrong object can be drawn from: every one but the fact's own arguments.
func otherNames(f *extraction.RawFact, names []string) []string {
	set := map[string]bool{}
	for _, nm := range names {
		if nm != f.Subject && (!f.HasObject || nm != f.Object) {
			set[nm] = true
		}
	}
	return sortedKeys(set)
}

// digitsOf are the positions of the digits of a value.
func digitsOf(v string) []int {
	var out []int
	for i, r := range []rune(v) {
		if unicode.IsDigit(r) {
			out = append(out, i)
		}
	}
	return out
}

// sortedKeys lists a set in order.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ARow is one extracted fact of a world with what the learner reads and the gold verdict.
type ARow struct {
	review.FactRow
	V1    float64
	Conf0 float64
	OK    bool
}

// AWorld is one corpus read by the agents.
type AWorld struct {
	Domain string
	Seed   int
	Noisy  bool
	Rows   []*ARow
}

// oracleVerdicts is what a reviewer who knows the gold would say about every fact: keep it or not.
func oracleVerdicts(w *pipeline.World, g *pipeline.Gold, loc *pipeline.LocatedSet) (map[string]bool, error) {
	facts, err := pipeline.StateFacts(w, g, loc, pipeline.DefaultConfig())
	if err != nil {
		return nil, err
	}
	truth := map[[3]string]map[string]bool{}
	for _, v := range loc.All() {
		for _, f := range v.Facts {
			k := [3]string{f.S, f.P, f.O}
			if truth[k] == nil {
				truth[k] = map[string]bool{}
			}
			truth[k][f.Status] = true
		}
	}
	out := map[string]bool{}
	for id, p := range facts {
		out[id] = truth[[3]string{p.S, p.P, p.O}][p.Status]
	}
	return out, nil
}

// BuildActiveWorld reads one synthetic corpus with the agents and returns one row per extracted fact.
func BuildActiveWorld(ctx context.Context, pe *pipeline.Env, domain string, seed int, noisy bool) (*AWorld, error) {
	gs, err := goldSet(domain, seed)
	if err != nil {
		return nil, err
	}
	var be extraction.Backend = extraction.NewHeuristic()
	if noisy {
		be = NewNoisy(seed)
	}
	w, err := pe.NewServiceWorld(ctx)
	if err != nil {
		return nil, err
	}
	loc, err := pipeline.IngestGold(w, gs, gs.Docs())
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, v := range loc.All() {
		ids = append(ids, v.DocID)
	}
	if _, err := w.Discover(be, extraction.DefaultParams(), ids); err != nil {
		return nil, err
	}
	if _, err := w.Populate(be, extraction.DefaultPopParams(), ids); err != nil {
		return nil, err
	}
	if _, err := w.K.AfterPopulation(w.Ctx, nil); err != nil {
		return nil, err
	}
	verdict, err := oracleVerdicts(w, gs, loc)
	if err != nil {
		return nil, err
	}
	rows, err := worldRows(w, verdict)
	if err != nil {
		return nil, err
	}
	return &AWorld{Domain: domain, Seed: seed, Noisy: noisy, Rows: renameRows(rows, domain, seed)}, nil
}

// goldSet regenerates a gold set from a seed.
func goldSet(domain string, seed int) (*pipeline.Gold, error) {
	s, err := goldGenerate(domain, seed)
	if err != nil {
		return nil, err
	}
	return pipeline.NewGold(s), nil
}

// named is a fact row with the name it is renamed by.
type named struct {
	row  *ARow
	name string
}

// worldRows are the agent facts in the fixed queue, with their queue parts, conflicts and verdicts.
func worldRows(w *pipeline.World, verdict map[string]bool) ([]named, error) {
	q, err := w.Rv.WorkQueue(w.Ctx, review.QueueQuery{Actor: "eval", Scope: "all", Kind: "fact", Limit: 1_000_000,
		Order: "classic"})
	if err != nil {
		return nil, err
	}
	v1 := map[string]*review.QueueItem{}
	for _, it := range q.Items {
		v1[it.ID] = it
	}
	st := w.K.Store()
	entRows, err := st.Rows(w.Ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	ents := map[string]store.Row{}
	for _, e := range entRows {
		ents[store.Str(e, "id")] = e
	}
	live, err := st.Rows(w.Ctx, knowledge.Assertions, store.Query{Where: expr.In("status", "committed", "pending")})
	if err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	clash := review.Clashing(w.Ctx, live, o)
	all, err := w.Assertions()
	if err != nil {
		return nil, err
	}
	label := labels(o)
	var out []named
	for _, a := range all {
		id := store.Str(a, "id")
		s := store.Str(a, "status")
		it, ok := v1[id]
		if store.Str(a, "origin") != "agent" || (s != "committed" && s != "pending") || !ok {
			continue
		}
		r := &ARow{FactRow: review.FactRow{ID: id, Features: store.Map(a, "features"),
			PropertyID: label(store.Str(a, "property_id")), AssertionStatus: store.Str(a, "assertion_status"),
			Clash: clash[id], Impact: it.Parts["impact"], Risk: it.Parts["risk"]}, V1: float64(it.Score),
			Conf0: store.Float(a, "confidence"), OK: verdict[id]}
		if e, ok := ents[store.Str(a, "subject_id")]; ok {
			r.ClassID = label(store.Str(e, "class_id"))
		}
		if r.Features == nil {
			r.Features = map[string]any{}
		}
		out = append(out, named{row: r, name: factName(a, ents, label)})
	}
	return out, nil
}

// labels names classes and properties by what they are called, a property with the class it belongs to, since their ids
// are random.
func labels(o *registry.Ontology) func(string) string {
	return func(id string) string {
		if c, ok := o.Classes[id]; ok {
			return c.Label
		}
		if p, ok := o.Properties[id]; ok {
			if c, ok := o.Classes[p.Domain]; ok {
				return c.Label + "." + p.Label
			}
			return p.Label
		}
		return id
	}
}

// pyStr is Python's str of a JSON value.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case float64:
		if x == float64(int64(x)) && x < 1e16 && x > -1e16 {
			return strconv.FormatFloat(x, 'f', 1, 64)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(v)
}

// factName names a fact by what it says, so that a run is reproducible whatever ids the store drew.
func factName(a store.Row, ents map[string]store.Row, label func(string) string) string {
	name := func(id string) any {
		if e, ok := ents[id]; ok && id != "" {
			return store.Str(e, "name")
		}
		return nil
	}
	return strings.Join([]string{label(store.Str(a, "property_id")), pyStr(name(store.Str(a, "subject_id"))),
		pyStr(name(store.Str(a, "object_id"))), pyStr(a["value_norm"]), pyStr(a["confidence"])}, "|")
}

// renameRows gives every fact an id made from its name and sorts the rows by it.
func renameRows(rows []named, domain string, seed int) []*ARow {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].name != rows[j].name {
			return rows[i].name < rows[j].name
		}
		return !rows[i].row.OK && rows[j].row.OK
	})
	seen := map[string]int{}
	out := make([]*ARow, len(rows))
	for i, r := range rows {
		seen[r.name]++
		h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%s|%d", domain, seed, r.name, seen[r.name])))
		r.row.ID = hex.EncodeToString(h[:])[:16]
		out[i] = r.row
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
