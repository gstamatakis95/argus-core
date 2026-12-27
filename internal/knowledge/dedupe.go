// Merging near-duplicate facts. The same fact reaches the store more than once: two sources word a value differently,
// an entity merge leaves two rows with the same subject, relation and object, or a value differs by a typo. Each group
// folds into one surviving fact that keeps every source. The others stay with status merged and merged_into set, and
// every step is a version.

package knowledge

import (
	"context"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

var dedupeLive = []string{"committed", "pending", "superseded"}

// thousandsRx is a comma that groups the digits of a number.
var thousandsRx = regexp.MustCompile(`(\d),(\d{3})\b`)

// valueKey is what two duplicate facts share: the object entity, the number, or the text of a value (textKey).
func valueKey(a store.Row) string {
	if o := store.Str(a, "object_id"); o != "" {
		return "e:" + o
	}
	v := ""
	if a["value_norm"] != nil {
		v = loose.Show(a["value_norm"])
	} else if a["value"] != nil {
		v = loose.Show(a["value"])
	}
	if f, ok := parseNumber(strings.ReplaceAll(v, ",", "")); ok {
		return "n:" + strconv.FormatFloat(f, 'g', -1, 64)
	}
	return "s:" + textKey(v)
}

// textKey is what the spellings of one value have in common. Case, accents, spaces and punctuation do not count in
// words, apart from the sign that ends a grade such as A- or a name such as C++. In a value with digits only case,
// accents and spaces do not count, so 1.5% is not 15%, $5M is not €5M and 1.11.2 is not 11.1.2.
func textKey(v string) string {
	v = strings.Trim(v, " \t\r\n\"'")
	if !strings.ContainsFunc(v, unicode.IsDigit) {
		if strings.HasSuffix(v, "-") {
			return textutil.EntityKey(v) + "-"
		}
		return textutil.EntityKey(v)
	}
	v = strings.TrimRight(textutil.Fold(v), ".,;:!?")
	for thousandsRx.MatchString(v) {
		v = thousandsRx.ReplaceAllString(v, "$1$2")
	}
	return joinWords(strings.Fields(v))
}

// joinWords writes words without the spaces between them, except where two numbers would become one.
func joinWords(ws []string) string {
	var b strings.Builder
	last := rune(0)
	for _, w := range ws {
		if first, _ := utf8.DecodeRuneInString(w); unicode.IsDigit(last) && unicode.IsDigit(first) {
			b.WriteByte(' ')
		}
		b.WriteString(w)
		last, _ = utf8.DecodeLastRuneInString(w)
	}
	return b.String()
}

// parseNumber reads a number in the shapes values take.
func parseNumber(s string) (float64, bool) {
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

// near tells whether two value keys name the same value. A digit or a sign is never a typo.
func (p nearParams) near(k1, k2 string) bool {
	if k1 == k2 {
		return true
	}
	if !p.Typos || !strings.HasPrefix(k1, "s:") || !strings.HasPrefix(k2, "s:") ||
		min(utf8.RuneCountInString(k1), utf8.RuneCountInString(k2)) < p.MinLength+len("s:") {
		return false
	}
	return !strings.ContainsAny(k1+k2, "0123456789+#-") && edit1(k1, k2)
}

// FindDuplicates returns the groups of near-duplicate facts, survivor first, with entity ids, only facts that
// touch them.
func (k *Knowledge) FindDuplicates(ctx context.Context, entityIDs []string) ([][]store.Row, error) {
	w := expr.In("status", dedupeLive...)
	if len(entityIDs) > 0 {
		w = expr.And(w, expr.Or(expr.In("subject_id", entityIDs...), expr.In("object_id", entityIDs...)))
	}
	return k.duplicatesIn(ctx, w)
}

// duplicatesIn returns the groups of near-duplicate facts among those that a filter selects.
func (k *Knowledge) duplicatesIn(ctx context.Context, w expr.Expr) ([][]store.Row, error) {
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
	g, err := groupers.Build(struct{}{}, kset.Algorithm(ctx, groupers.Name()), nil)
	if err != nil {
		return nil, err
	}
	var groups [][]store.Row
	for _, key := range order {
		groups = append(groups, g.Group(by[key])...)
	}
	return groups, nil
}

// Group folds the facts of one subject, property and status into groups of near duplicates, survivor first. The
// groups do not depend on the order of the facts, and folding them leaves nothing more to fold.
func (p nearParams) Group(facts []store.Row) [][]store.Row {
	keys := make(map[string]string, len(facts))
	for _, a := range facts {
		keys[store.Str(a, "id")] = valueKey(a)
	}
	var out [][]store.Row
	for _, g := range p.joined(facts, keys) {
		for _, f := range p.byLock(g, keys) {
			if len(f) > 1 {
				out = append(out, f)
			}
		}
	}
	return out
}

// joined splits facts into sets, joining two sets as long as a value of one is near a value of the other and their
// periods touch.
func (p nearParams) joined(facts []store.Row, keys map[string]string) [][]store.Row {
	groups := make([][]store.Row, len(facts))
	for i, a := range facts {
		groups[i] = []store.Row{a}
	}
	for again := true; again; {
		again = false
		for i := 0; i < len(groups); i++ {
			for j := i + 1; j < len(groups); {
				if !p.linked(groups[i], groups[j], keys) {
					j++
					continue
				}
				groups[i] = append(groups[i], groups[j]...)
				groups = slices.Delete(groups, j, j+1)
				again = true
			}
		}
	}
	return groups
}

// linked tells whether two sets of facts name a near value and have periods that touch.
func (p nearParams) linked(g, h []store.Row, keys map[string]string) bool {
	near := slices.ContainsFunc(g, func(a store.Row) bool {
		return slices.ContainsFunc(h, func(b store.Row) bool {
			return p.near(keys[store.Str(a, "id")], keys[store.Str(b, "id")])
		})
	})
	return near && slices.ContainsFunc(h, func(b store.Row) bool { return touchesAny(g, b) })
}

// byLock orders a set of duplicates, survivor first. A locked fact is a person's word and is never folded or widened,
// so it only takes the facts whose period it covers. The others are duplicates among themselves.
func (p nearParams) byLock(g []store.Row, keys map[string]string) [][]store.Row {
	sort.SliceStable(g, func(i, j int) bool { return survivorLess(g[i], g[j]) })
	locked := 0
	for locked < len(g) && store.Bool(g[locked], "locked") {
		locked++
	}
	if locked == 0 {
		return [][]store.Row{g}
	}
	out := make([][]store.Row, locked)
	for i := range out {
		out[i] = []store.Row{g[i]}
	}
	var rest []store.Row
	for _, x := range g[locked:] {
		i := slices.IndexFunc(g[:locked], func(l store.Row) bool { return covers(l, x) })
		if i < 0 {
			rest = append(rest, x)
			continue
		}
		out[i] = append(out[i], x)
	}
	for _, r := range p.joined(rest, keys) {
		sort.SliceStable(r, func(i, j int) bool { return survivorLess(r[i], r[j]) })
		out = append(out, r)
	}
	return out
}

// covers tells whether a fact's period holds all of another's. A start that is not known takes nothing away.
func covers(l, x store.Row) bool {
	return (store.Str(x, "valid_from") == "" || store.Str(l, "valid_from") <= store.Str(x, "valid_from")) &&
		bitemporal.Hi(store.Str(x, "valid_to")) <= bitemporal.Hi(store.Str(l, "valid_to"))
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
	fold          string
}

// MergeFacts folds losers into the survivor, keeping the provenance of all of them, nil when nothing was folded.
func (k *Knowledge) MergeFacts(ctx context.Context, survivorID string, loserIDs []string,
	reason string) (*FactMerge, error) {
	var out *FactMerge
	err := k.st.InTx(ctx, func(ctx context.Context) (err error) {
		out, err = k.fold(ctx, survivorID, loserIDs, reason)
		return err
	})
	return out, err
}

// fold does the work of MergeFacts inside one database transaction.
func (k *Knowledge) fold(ctx context.Context, survivorID string, loserIDs []string, reason string) (*FactMerge, error) {
	sv, err := k.get(ctx, Assertions, survivorID)
	if err != nil || sv == nil || store.Str(sv, "status") == "merged" {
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
	undo := map[string]any{"survivor": survivorID, "before": foldState(sv)}
	have, moved, err := k.moveEvidence(ctx, survivorID, losers, undo)
	if err != nil {
		return nil, err
	}
	if err := k.updateSurvivor(ctx, sv, losers, len(have)); err != nil {
		return nil, err
	}
	if sv, err = k.get(ctx, Assertions, survivorID); err != nil {
		return nil, err
	}
	undo["after"] = foldState(sv)
	ids := idsOf(losers)
	seq, err := k.insert(ctx, factFolds, store.Row{"survivor_id": survivorID, "undo": undo})
	if err != nil {
		return nil, err
	}
	err = k.logABox(ctx, map[string]any{"op": "merge_facts", "id": survivorID, "merged": anyList(ids),
		"reason": reason}, kind, author)
	return &FactMerge{Survivor: survivorID, Merged: ids, EvidenceMoved: moved, fold: seq}, err
}

// moveEvidence moves the losers' evidence to the survivor (a passage it has already is dropped) and marks the
// losers merged. What it does to each loser is noted in undo, without the words of the evidence, which a purge of the
// source would not find there.
func (k *Knowledge) moveEvidence(ctx context.Context, survivorID string, losers []store.Row, undo map[string]any) (
	map[[3]any]bool, int, error) {
	have := map[[3]any]bool{}
	mine, err := k.EvidenceFor(ctx, survivorID)
	if err != nil {
		return nil, 0, err
	}
	for _, e := range mine {
		have[passage(e)] = true
	}
	moved := 0
	notes := make([]any, 0, len(losers))
	for _, lo := range losers {
		evs, err := k.EvidenceFor(ctx, store.Str(lo, "id"))
		if err != nil {
			return nil, 0, err
		}
		gave := []any{}
		for _, e := range evs {
			gave = append(gave, map[string]any{"id": e["id"], "doc_id": e["doc_id"], "start": e["start"],
				"end": e["end"]})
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
		notes = append(notes, map[string]any{"id": lo["id"], "status": lo["status"], "evidence": gave})
	}
	undo["own_evidence"], undo["losers"] = len(mine), notes
	return have, moved, nil
}

// updateSurvivor sums support and, for an agent's fact, joins the valid intervals and takes the best confidence.
func (k *Knowledge) updateSurvivor(ctx context.Context, sv store.Row, losers []store.Row, passages int) error {
	feats := store.MapCopy(sv, "features")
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
		vals["features"] = endOfUnion(all, feats, vt)
	}
	vals["valid_from"], vals["valid_to"], vals["confidence"] = nullable(vf), nullable(vt), conf
	if store.Str(sv, "status") != "pending" || (committed && len(store.List(store.Row{"v": feats["violations"]},
		"v")) == 0) {
		vals["status"] = statusAt(vt)
	}
}

// endOfUnion gives the survivor's features the source of the end the group has together.
func endOfUnion(all []store.Row, feats map[string]any, vt string) map[string]any {
	for _, x := range all {
		if store.Str(x, "valid_to") != vt || vt == "" {
			continue
		}
		src := endSource(x)
		if src == "" && hasExplicitEnd(x) {
			src = endStated
		}
		return stampEnd(feats, src, store.Str(store.Map(x, "features"), "kept_end"))
	}
	return stampEnd(feats, "", "")
}

// MergeDuplicates finds the groups and folds each one. A group is folded in a transaction of its own, so that nobody
// waits for all of them, unless the caller has one open already.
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
		done, err := k.foldGroup(ctx, idsOf(g), reason)
		if err != nil {
			return n, out, err
		}
		for _, r := range done {
			out = append(out, r)
			n += len(r.Merged)
		}
	}
	return n, out, nil
}

// foldGroup folds facts that were found to be duplicates, as far as they still are.
func (k *Knowledge) foldGroup(ctx context.Context, ids []string, reason string) ([]FactMerge, error) {
	var out []FactMerge
	err := k.st.InTx(ctx, func(ctx context.Context) error {
		out = nil
		groups, err := k.duplicatesIn(ctx, expr.And(expr.In("id", ids...), expr.In("status", dedupeLive...)))
		if err != nil {
			return err
		}
		for _, g := range groups {
			r, err := k.fold(ctx, store.Str(g[0], "id"), idsOf(g[1:]), reason)
			if err != nil {
				return err
			}
			if r != nil {
				out = append(out, *r)
			}
		}
		return nil
	})
	return out, err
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
