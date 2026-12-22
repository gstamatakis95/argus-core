// Merging near-duplicate facts (the port of dedupe.py). The same fact reaches the store more than once: two sources
// word a value differently, an entity merge leaves two rows with the same subject, relation and object, or a value
// differs by a typo. Each group folds into one surviving fact that keeps every source; the others stay with status
// merged and merged_into set, and every step is a version.

package knowledge

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

var dedupeLive = []string{"committed", "pending", "superseded"}

// valueKey is what two duplicate facts share: the object entity, the number, or the letters and digits of a value
// (the value itself when it has none).
func valueKey(a store.Row) string {
	if o := store.Str(a, "object_id"); o != "" {
		return "e:" + o
	}
	v := ""
	if a["value_norm"] != nil {
		v = pyStr(a["value_norm"])
	} else if a["value"] != nil {
		v = pyStr(a["value"])
	}
	if f, ok := pyFloat(strings.ReplaceAll(v, ",", "")); ok {
		return "n:" + strconv.FormatFloat(f, 'g', -1, 64)
	}
	if ws := textutil.Words(v); len(ws) > 0 {
		return "s:" + strings.Join(ws, "")
	}
	return "s:" + strings.TrimSpace(v)
}

// pyFloat parses a number the way Python's float() does for the shapes values take.
func pyFloat(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "_xXpP") {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

// edit1 tells whether two strings are within one edit of a character.
func edit1(s, t string) bool {
	a, b := []rune(s), []rune(t)
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if len(a) < len(b) {
		return slices.Equal(a[i:], b[i+1:])
	}
	return i == len(a) || slices.Equal(a[i+1:], b[i+1:])
}

// near tells whether two value keys name the same value.
func (p NearParams) near(k1, k2 string) bool {
	if k1 == k2 {
		return true
	}
	if !p.Typos || !strings.HasPrefix(k1, "s:") || !strings.HasPrefix(k2, "s:") ||
		min(utf8.RuneCountInString(k1), utf8.RuneCountInString(k2)) < p.MinLength+len("s:") {
		return false
	}
	return !strings.ContainsAny(k1+k2, "0123456789") && edit1(k1, k2)
}

// FindDuplicates returns the groups of near-duplicate facts, survivor first; with entity ids, only facts that
// touch them.
func (k *Knowledge) FindDuplicates(ctx context.Context, entityIDs []string) ([][]store.Row, error) {
	w := expr.In("status", dedupeLive...)
	if len(entityIDs) > 0 {
		w = expr.And(w, expr.Or(expr.In("subject_id", entityIDs...), expr.In("object_id", entityIDs...)))
	}
	rows, err := k.rows(ctx, Assertions, w)
	if err != nil {
		return nil, err
	}
	by := map[[3]string][]store.Row{}
	var order [][3]string
	for _, a := range rows {
		key := [3]string{store.Str(a, "subject_id"), store.Str(a, "property_id"), store.Str(a, "assertion_status")}
		if _, ok := by[key]; !ok {
			order = append(order, key)
		}
		by[key] = append(by[key], a)
	}
	g, err := Groupers.Build(struct{}{}, kset.Algorithm(ctx, Groupers.Name()), nil)
	if err != nil {
		return nil, err
	}
	var groups [][]store.Row
	for _, key := range order {
		groups = append(groups, g.Group(by[key])...)
	}
	return groups, nil
}

// Group folds the facts of one subject, property and status into groups of near duplicates.
func (p NearParams) Group(facts []store.Row) [][]store.Row {
	if len(facts) < 2 {
		return nil
	}
	keys := make(map[string]string, len(facts))
	for _, a := range facts {
		keys[store.Str(a, "id")] = valueKey(a)
	}
	used := map[string]bool{}
	var out [][]store.Row
	for _, a := range facts {
		if used[store.Str(a, "id")] {
			continue
		}
		g := []store.Row{a}
		for _, b := range facts {
			bid := store.Str(b, "id")
			aid := store.Str(a, "id")
			if bid != aid && !used[bid] && p.near(keys[aid], keys[bid]) && touchesAny(g, b) {
				g = append(g, b)
			}
		}
		if g = survivorFirst(g); len(g) > 1 {
			for _, x := range g {
				used[store.Str(x, "id")] = true
			}
			out = append(out, g)
		}
	}
	return out
}

// touchesAny tells whether a fact's valid interval overlaps or touches one of a group's.
func touchesAny(g []store.Row, b store.Row) bool {
	for _, x := range g {
		if bitemporal.Lo(store.Str(x, "valid_from")) <= bitemporal.Hi(store.Str(b, "valid_to")) &&
			bitemporal.Lo(store.Str(b, "valid_from")) <= bitemporal.Hi(store.Str(x, "valid_to")) {
			return true
		}
	}
	return false
}

// survivorFirst orders a group: a person's fact, then the one with most support, then the oldest. Two locked facts
// are both a person's word, so only the first locked one stays in the group.
func survivorFirst(g []store.Row) []store.Row {
	if len(g) < 2 {
		return g
	}
	sort.SliceStable(g, func(i, j int) bool { return survivorLess(g[i], g[j]) })
	locked := 0
	for _, x := range g {
		if store.Bool(x, "locked") {
			locked++
		}
	}
	if locked <= 1 {
		return g
	}
	out := []store.Row{g[0]}
	for _, x := range g[1:] {
		if !store.Bool(x, "locked") {
			out = append(out, x)
		}
	}
	return out
}

// survivorLess compares two facts by the survivor rank.
func survivorLess(a, b store.Row) bool {
	ka := []int{boolInt(!store.Bool(a, "locked")), boolInt(store.Str(a, "origin") != "human"),
		boolInt(store.Str(a, "status") == "pending")}
	kb := []int{boolInt(!store.Bool(b, "locked")), boolInt(store.Str(b, "origin") != "human"),
		boolInt(store.Str(b, "status") == "pending")}
	for i := range ka {
		if ka[i] != kb[i] {
			return ka[i] < kb[i]
		}
	}
	if sa, sb := supportOf(a), supportOf(b); sa != sb {
		return sa > sb
	}
	return store.Str(a, "created_at") < store.Str(b, "created_at")
}

// supportOf is how many passages support a fact (1 when not counted).
func supportOf(a store.Row) float64 {
	f := store.Map(a, "features")
	if v, ok := f["support"]; ok && v != nil {
		return store.Float(store.Row{"v": v}, "v")
	}
	return 1
}

// boolInt is 1 for true.
func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// FactMerge is what one fold did.
type FactMerge struct {
	Survivor      string   `json:"survivor"`
	Merged        []string `json:"merged"`
	EvidenceMoved int      `json:"evidence_moved"`
}

// MergeFacts folds losers into the survivor, keeping the provenance of all of them; nil when nothing was folded.
func (k *Knowledge) MergeFacts(ctx context.Context, survivorID string, loserIDs []string,
	reason string) (*FactMerge, error) {
	sv, err := k.get(ctx, Assertions, survivorID)
	if err != nil || sv == nil {
		return nil, err
	}
	var losers []store.Row
	for _, id := range loserIDs {
		a, err := k.get(ctx, Assertions, id)
		if err != nil {
			return nil, err
		}
		if a != nil && id != survivorID && store.Str(a, "status") != "merged" {
			losers = append(losers, a)
		}
	}
	if len(losers) == 0 {
		return nil, nil
	}
	kind, author := actorOf(ctx, "agent", "dedupe")
	ctx = k.acting(ctx, kind, author, reason, true)
	have, moved, err := k.moveEvidence(ctx, survivorID, losers)
	if err != nil {
		return nil, err
	}
	if err := k.updateSurvivor(ctx, sv, losers, len(have)); err != nil {
		return nil, err
	}
	ids := idsOf(losers)
	err = k.logABox(ctx, map[string]any{"op": "merge_facts", "id": survivorID, "merged": anyList(ids),
		"reason": reason}, kind, author)
	return &FactMerge{Survivor: survivorID, Merged: ids, EvidenceMoved: moved}, err
}

// moveEvidence moves the losers' evidence to the survivor (a passage it has already is dropped) and marks the
// losers merged.
func (k *Knowledge) moveEvidence(ctx context.Context, survivorID string, losers []store.Row) (map[[3]any]bool, int,
	error) {
	have := map[[3]any]bool{}
	mine, err := k.EvidenceFor(ctx, survivorID)
	if err != nil {
		return nil, 0, err
	}
	for _, e := range mine {
		have[passage(e)] = true
	}
	moved := 0
	for _, lo := range losers {
		evs, err := k.EvidenceFor(ctx, store.Str(lo, "id"))
		if err != nil {
			return nil, 0, err
		}
		for _, e := range evs {
			if have[passage(e)] {
				_, err = k.st.Delete(ctx, Evidence, expr.Eq("id", store.Str(e, "id")))
			} else {
				have[passage(e)] = true
				_, err = k.update(ctx, Evidence, expr.Eq("id", store.Str(e, "id")), store.Row{"target_id": survivorID})
				moved++
			}
			if err != nil {
				return nil, 0, err
			}
		}
		if err := k.review.SupersedeOpen(ctx, store.Str(lo, "id")); err != nil {
			return nil, 0, err
		}
		_, err = k.update(ctx, Assertions, expr.Eq("id", store.Str(lo, "id")),
			store.Row{"status": "merged", "merged_into": survivorID})
		if err != nil {
			return nil, 0, err
		}
	}
	return have, moved, nil
}

// updateSurvivor sums support and, for an agent's fact, joins the valid intervals and takes the best confidence.
func (k *Knowledge) updateSurvivor(ctx context.Context, sv store.Row, losers []store.Row, passages int) error {
	feats := copyMap(store.Map(sv, "features"))
	if passages > 0 {
		feats["support"] = passages
	} else if _, ok := feats["support"]; !ok {
		feats["support"] = 1
	}
	from := map[string]bool{}
	for _, x := range store.Strings(store.Row{"v": feats["merged_from"]}, "v") {
		from[x] = true
	}
	for _, x := range losers {
		from[store.Str(x, "id")] = true
	}
	feats["merged_from"] = anyList(sortedStrings(from))
	vals := store.Row{"features": feats}
	if !store.Bool(sv, "locked") {
		unionInterval(sv, losers, feats, vals)
	}
	_, err := k.update(ctx, Assertions, expr.Eq("id", store.Str(sv, "id")), vals)
	return err
}

// unionInterval sets the survivor's interval to the union of the group's when it is one stretch.
func unionInterval(sv store.Row, losers []store.Row, feats map[string]any, vals store.Row) {
	all := append([]store.Row{sv}, losers...)
	ivs := make([]bitemporal.Interval, len(all))
	conf := 0.0
	committed := false
	for i, x := range all {
		ivs[i] = bitemporal.Interval{From: store.Str(x, "valid_from"), To: store.Str(x, "valid_to")}
		conf = max(conf, store.Float(x, "confidence"))
		if i > 0 && store.Str(x, "status") == "committed" {
			committed = true
		}
	}
	vf, vt := store.Str(sv, "valid_from"), store.Str(sv, "valid_to")
	if u := bitemporal.Coalesce(ivs); len(u) == 1 {
		vf, vt = u[0].From, u[0].To
	}
	vals["valid_from"], vals["valid_to"], vals["confidence"] = nullable(vf), nullable(vt), conf
	if store.Str(sv, "status") == "superseded" && vt == "" {
		vals["status"] = "committed"
	}
	if store.Str(sv, "status") == "pending" && committed && len(store.List(store.Row{"v": feats["violations"]},
		"v")) == 0 {
		vals["status"] = "committed"
	}
}

// MergeDuplicates finds the groups and folds each one.
func (k *Knowledge) MergeDuplicates(ctx context.Context, entityIDs []string, reason string) (int, []FactMerge,
	error) {
	if reason == "" {
		reason = "near-duplicate"
	}
	groups, err := k.FindDuplicates(ctx, entityIDs)
	if err != nil {
		return 0, nil, err
	}
	var out []FactMerge
	n := 0
	for _, g := range groups {
		r, err := k.MergeFacts(ctx, store.Str(g[0], "id"), idsOf(g[1:]), reason)
		if err != nil {
			return 0, nil, err
		}
		if r != nil {
			out = append(out, *r)
			n += len(r.Merged)
		}
	}
	return n, out, nil
}

// passage identifies a piece of evidence by document and offsets.
func passage(e store.Row) [3]any {
	return [3]any{store.Str(e, "doc_id"), store.Int(e, "start"), store.Int(e, "end")}
}

// idsOf lists the ids of rows.
func idsOf(rows []store.Row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = store.Str(r, "id")
	}
	return out
}

// copyMap returns a shallow copy of a JSON object, never nil.
func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// pyStr formats a value the way Python's str() shows it.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == float64(int64(x)) && x < 1e16 && x > -1e16 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return expr.Format(v)
}
