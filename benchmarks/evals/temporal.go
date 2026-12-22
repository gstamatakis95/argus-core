// argus eval-temporal (evals/temporal.run_temporal): correctness gates for the two time axes. The calls of the
// temporal world are read one at a time, in several orders, with people's edits, an entity merge and a source
// deletion in between, and the store is checked against what could be known at each step. Hard gates are exact
// properties of the model (nothing lost, nothing ambiguous, the past reproducible); soft gates are accuracies.

package evals

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// expression is a sentence, the day of its source and the valid interval it should give.
type expression struct{ text, ref, from, to string }

// expressions are the time expressions the resolver is held to (temporal.EXPRESSIONS).
var expressions = []expression{
	{"Acme has been on Scale since March.", "2026-06-09", "2026-03-01", ""},
	{"Acme has been on Scale since 12 April 2026.", "2026-06-09", "2026-04-12", ""},
	{"Since 2026-04-12 Acme is on Scale.", "2026-06-09", "2026-04-12", ""},
	{"Acme moved to Scale two weeks ago.", "2026-06-09", "2026-05-26", ""},
	{"Acme upgraded three months ago.", "2026-06-09", "2026-03-09", ""},
	{"Last month Acme signed up for Scale.", "2026-06-09", "2026-05-01", ""},
	{"Acme signed up for Scale last quarter.", "2026-06-09", "2026-01-01", ""},
	{"Acme signed up yesterday.", "2026-06-09", "2026-06-08", ""},
	{"As of yesterday the owner is Dana.", "2026-06-09", "2026-06-08", ""},
	{"As of 1 May 2026 Acme is on Scale.", "2026-06-09", "2026-05-01", ""},
	{"Effective 2026-07-01 Acme is on Summit.", "2026-06-09", "2026-07-01", ""},
	{"Acme will be on Summit starting next month.", "2026-06-09", "2026-07-01", ""},
	{"Acme moves to Summit next quarter.", "2026-06-09", "2026-07-01", ""},
	{"Starting in 2 weeks Bob is the owner.", "2026-06-09", "2026-06-23", ""},
	{"Acme has been a customer since 2021.", "2026-06-09", "2021-01-01", ""},
	{"Acme joined in Q3 2025.", "2026-06-09", "2025-07-01", ""},
	{"Acme joined in March 2025.", "2026-06-09", "2025-03-01", ""},
	{"Acme joined on March 3, 2025.", "2026-06-09", "2025-03-03", ""},
	{"Acme joined on 3rd of March 2025.", "2026-06-09", "2025-03-03", ""},
	{"Since November Acme uses Audit Log.", "2026-01-20", "2025-11-01", ""},
	{"Acme is on Launch until 30 June 2026.", "2026-06-09", "", "2026-06-30"},
	{"The contract runs through 30 June 2026.", "2026-06-09", "", "2026-07-01"},
	{"Acme stays on Launch through the end of 2026.", "2026-06-09", "", "2027-01-01"},
	{"Acme was on Launch until March 2026.", "2026-06-09", "", "2026-03-01"},
	{"Acme was on Launch from January 2025 to March 2026.", "2026-06-09", "2025-01-01", "2026-03-01"},
	{"Acme was on Launch from 2025-01-15 until 2026-03-02.", "2026-06-09", "2025-01-15", "2026-03-02"},
	{"Between March 2025 and May 2025 Bob was the owner.", "2026-06-09", "2025-03-01", "2025-05-01"},
	{"Acme no longer uses Audit Log.", "2026-06-09", "", "2026-06-09"},
	{"Acme used to be on Launch.", "2026-06-09", "", "2026-06-09"},
	{"Acme stopped using Audit Log in May.", "2026-06-09", "", "2026-05-01"},
	{"Acme cancelled two weeks ago.", "2026-06-09", "", "2026-05-26"},
	{"Acme is on Scale.", "2026-06-09", "", ""},
	{"Acme has 2024 seats.", "2026-06-09", "", ""},
	{"The renewal date is 3 March 2027.", "2026-06-09", "", ""},
	{"Acme may move to Scale.", "2026-06-09", "", ""},
	{"Acme pays 1,200 per month.", "2026-06-09", "", ""},
	{"We met Acme and they are on Scale.", "2026-06-09", "", ""},
	{"Ticket TCK-2026 is assigned to Dana.", "2026-06-09", "", ""},
	{"Acme has been on Scale for three months.", "2026-06-09", "2026-03-09", ""},
	{"Acme switched to Scale at the beginning of the year.", "2026-06-09", "2026-01-01", ""},
	{"Acme renewed on the 3rd.", "2026-06-09", "2026-06-03", ""},
	{"Acme left us in early May.", "2026-06-09", "", "2026-05-01"},
	{"Acme moved to Scale the week before last.", "2026-06-09", "2026-05-25", ""},
	{"Acme joined a year and a half ago.", "2026-06-09", "2024-12-09", ""},
	{"Acme has been with us since the summer of 2024.", "2026-06-09", "2024-06-01", ""},
	{"Acme is on Scale until the end of June.", "2026-06-09", "", "2026-07-01"},
	{"Acme stays on Launch through the end of Q2.", "2026-06-09", "", "2026-07-01"},
	{"Acme has used Smart Routing for the last two months.", "2026-06-09", "2026-04-09", ""},
	{"Acme is on Launch until the start of July.", "2026-06-09", "", "2026-07-01"},
	{"Q2 was a good quarter for Acme.", "2026-06-09", "", ""},
	{"Acme will be on Summit by the end of June.", "2026-06-09", "2026-07-01", ""},
}

// orNil is nil for an empty string.
func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// resolverAccuracy checks every expression against the resolver.
func resolverAccuracy() M {
	bad := []any{}
	for _, e := range expressions {
		h := knowledge.Resolve(e.text, e.ref)
		if h.ValidFrom != e.from || h.ValidTo != e.to {
			bad = append(bad, M{"text": e.text, "expected": []any{orNil(e.from), orNil(e.to)},
				"got": []any{orNil(h.ValidFrom), orNil(h.ValidTo)}})
		}
	}
	return M{"n": len(expressions), "accuracy": metrics.Round(1-float64(len(bad))/float64(len(expressions)), 4),
		"errors": bad}
}

// fact is a live asserted fact by names: subject, property, value, from and to.
type fact [5]string

// trun is one reading of the calls into a fresh world.
type trun struct {
	w      *pipeline.World
	be     extraction.Backend
	docIDs map[string]string
}

// newRun opens a service world with the gold ontology seeded.
func newRun(pe *pipeline.Env, h *pipeline.Harness, g *pipeline.Gold) (*trun, error) {
	w, err := pe.NewServiceWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	if err := w.SeedGold(g); err != nil {
		return nil, err
	}
	return &trun{w: w, be: h.Backend(), docIDs: map[string]string{}}, nil
}

// read reads one call.
func (r *trun) read(c Call) error {
	b, _ := json.Marshal(M{"id": c.Ref, "date": c.Date, "title": c.Ref,
		"turns": []any{M{"speaker": "Dana Agent", "role": "agent", "text": c.Text}}})
	id, err := r.w.Read(r.be, string(b), c.Ref)
	r.docIDs[c.Ref] = id
	return err
}

// names maps every entity, merged ones too, to its name.
func (r *trun) names() (map[string]string, error) {
	rows, err := r.w.K.Store().Rows(r.w.Ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range rows {
		out[store.Str(e, "id")] = store.Str(e, "name")
	}
	return out, nil
}

// valueOf is a fact's object name or normalised value.
func valueOf(a map[string]any, nm map[string]string) string {
	if o := store.Str(a, "object_id"); o != "" {
		if n, ok := nm[o]; ok {
			return n
		}
	}
	if v, ok := a["value_norm"]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return "None"
}

// isLive tells whether a fact state counts as believed (store.LIVE_STATES).
func isLive(status string) bool {
	return status == "committed" || status == "superseded"
}

// facts are the live asserted facts by names, sorted; rows nil means the current facts.
func (r *trun) facts(rows []map[string]any) ([]fact, error) {
	nm, err := r.names()
	if err != nil {
		return nil, err
	}
	if rows == nil {
		cur, err := r.w.K.Store().Rows(r.w.Ctx, knowledge.Assertions, store.Query{})
		if err != nil {
			return nil, err
		}
		rows = append(rows, datasOf(cur)...)
	}
	out := []fact{}
	for _, a := range rows {
		if !isLive(store.Str(a, "status")) || store.Str(a, "assertion_status") != "asserted" {
			continue
		}
		s, ok := nm[store.Str(a, "subject_id")]
		if !ok {
			s = "?"
		}
		out = append(out, fact{s, store.Str(a, "property_id"), valueOf(a, nm), store.Str(a, "valid_from"),
			store.Str(a, "valid_to")})
	}
	sortFacts(out)
	return out, nil
}

// sortFacts sorts facts by every part.
func sortFacts(fs []fact) {
	sort.Slice(fs, func(i, j int) bool {
		for k := range fs[i] {
			if fs[i][k] != fs[j][k] {
				return fs[i][k] < fs[j][k]
			}
		}
		return false
	})
}

// sameFacts compares two sorted fact lists.
func sameFacts(a, b []fact) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// datas reads the data of versions.
func datas(vs []store.Row) []map[string]any {
	out := make([]map[string]any, len(vs))
	for i, v := range vs {
		out[i] = store.Map(v, "data")
	}
	return out
}

// logState is a signature of every version of the knowledge store, and the last transaction time.
func (r *trun) logState() (map[string]string, string, error) {
	vs, err := r.w.K.Store().Range(r.w.Ctx, store.Window{Limit: 1 << 30})
	if err != nil {
		return nil, "", err
	}
	out, last := map[string]string{}, ""
	for _, v := range vs {
		b, _ := json.Marshal([]any{v["kind"], v["id"], v["valid_from"], v["valid_to"], v["tx_from"], v["data"]})
		h := sha256.Sum256(b)
		out[store.Str(v, "vid")] = hex.EncodeToString(h[:])[:16] + "|" + store.Str(v, "tx_to")
		if t := store.Str(v, "tx_from"); t > last {
			last = t
		}
	}
	return out, last, nil
}

// appendOnly counts versions that vanished, changed content, or had a closed tx_to moved.
func appendOnly(before, after map[string]string) int {
	bad := 0
	for vid, sig := range before {
		a, ok := after[vid]
		if !ok {
			bad++
			continue
		}
		h0, t0, _ := strings.Cut(sig, "|")
		h1, t1, _ := strings.Cut(a, "|")
		if h0 != h1 || (t0 != "" && t0 != t1) {
			bad++
		}
	}
	return bad
}

// step is what was believed after reading some calls.
type step struct {
	tx    string
	facts []fact
	n     int
}

// factSet is a set of facts.
func factSet(fs []fact) map[fact]bool {
	out := map[fact]bool{}
	for _, f := range fs {
		out[f] = true
	}
	return out
}

// factList lists the facts of a set that the other lacks, sorted, at most n, as JSON lists.
func factList(a, b map[fact]bool, n int) []any {
	var fs []fact
	for f := range a {
		if !b[f] {
			fs = append(fs, f)
		}
	}
	sortFacts(fs)
	out := []any{}
	for _, f := range fs[:min(n, len(fs))] {
		out = append(out, []any{f[0], f[1], f[2], f[3], f[4]})
	}
	return out
}

// count counts rows.
func (r *trun) count(t *store.Table, where expr.Expr) (int, error) {
	return r.w.K.Store().Count(r.w.Ctx, t, where)
}
