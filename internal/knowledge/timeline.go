// The timeline of a property. One rule gives every end that was not set on purpose: a value ends where the next one
// starts, and a denied value ends where the first denial after it starts. A value without a date starts on the day it
// ended another one. These ends are worked out from the facts that are believed once a change is complete, never
// halfway through it.

package knowledge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Retime works out again where each value of a single-valued property ends after its timeline lost or gained a member.
// It leaves alone an end that was stated, denied or set by hand. It returns how many moved.
func (k *Knowledge) Retime(ctx context.Context, subjectID, propertyID string) (int, error) {
	return k.retime(ctx, subjectID, propertyID)
}

// retime does the work of Retime. gone are the values that moved or were removed, as they were before.
func (k *Knowledge) retime(ctx context.Context, subjectID, propertyID string, gone ...store.Row) (int, error) {
	facts, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", subjectID), expr.Eq("property_id", propertyID),
		expr.Eq("assertion_status", "asserted"), expr.In("status", "committed", "superseded")))
	if err != nil {
		return 0, err
	}
	starts := startsOf(facts, gone)
	known := map[string]bool{}
	for _, day := range starts {
		known[day] = true
	}
	for _, a := range gone {
		known[store.Str(a, "valid_from")] = true
	}
	slices.SortStableFunc(facts, func(a, b store.Row) int {
		return strings.Compare(starts[store.Str(a, "id")], starts[store.Str(b, "id")])
	})
	n := 0
	for _, a := range facts {
		open := store.Str(a, "valid_from") == "" && store.Str(a, "valid_to") == ""
		if open || store.Bool(a, "locked") && endSource(a) != endNext || !derivedEnd(a, known) {
			continue
		}
		end, feats := timelineEnd(a, nextStart(a, starts))
		if end == store.Str(a, "valid_to") {
			continue
		}
		if _, err := k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")),
			store.Row{"valid_to": basic.NilIfBlank(end),
				"status": statusAt(end), "features": feats}); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// startsOf gives the day on which each value starts, empty where nothing tells it.
func startsOf(facts, gone []store.Row) map[string]string {
	out, dated := map[string]string{}, map[string]bool{}
	for _, a := range facts {
		out[store.Str(a, "id")] = store.Str(a, "valid_from")
		dated[store.Str(a, "valid_from")] = true
	}
	for _, a := range facts {
		if store.Str(a, "valid_from") == "" {
			out[store.Str(a, "id")] = tookOver(a, slices.Concat(facts, gone), dated)
		}
	}
	return out
}

// tookOver is the day on which a value without a date ended another one: the last one before its own end where the
// timeline ended a value and none with a date starts. A value that is over by itself never ended one.
func tookOver(a store.Row, others []store.Row, dated map[string]bool) string {
	if statusAt(ownEnd(a)) == "superseded" {
		return ""
	}
	day, end := "", store.Str(a, "valid_to")
	for _, b := range others {
		at := store.Str(b, "valid_to")
		if endSource(b) == endNext && b["id"] != a["id"] && !dated[at] && (end == "" || at <= end) {
			day = max(day, at)
		}
	}
	return day
}

// nextStart is the first day on which another value starts after a value did, empty when none does. Where the start is
// not known, it is looked for from the value's end on. A value that another one of the same day ended keeps that end.
func nextStart(a store.Row, starts map[string]string) string {
	id, to := store.Str(a, "id"), store.Str(a, "valid_to")
	from, next := starts[id], ""
	for other, day := range starts {
		if other != id && day == from && day == to && day != "" {
			return day
		}
		if day > from && (from != "" || day >= to) {
			next = sooner(next, day)
		}
	}
	return next
}

// timelineEnd is where a value ends when the next one starts on a day, with its features: there, or at the end it has
// on purpose when that comes first.
func timelineEnd(a store.Row, next string) (string, map[string]any) {
	kept := keptEnd(a)
	switch {
	case kept != "" && (next == "" || kept <= next):
		return kept, stampEnd(store.Map(a, "features"), endStated, "")
	case next == "":
		return "", stampEnd(store.Map(a, "features"), "", "")
	}
	return next, stampEnd(store.Map(a, "features"), endNext, kept)
}

// settleEnds works out the ends that follow from some facts which were changed or removed. The facts are given as they
// were before, or as they are when they are new.
func (k *Knowledge) settleEnds(ctx context.Context, changed ...store.Row) error {
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	for _, a := range changed {
		if err := k.settleDenied(ctx, a); err != nil {
			return err
		}
		if p, ok := o.Property(store.Str(a, "property_id")); !ok || p.Cardinality != "one" {
			continue
		}
		var gone []store.Row
		if store.Str(a, "assertion_status") == "asserted" {
			gone = append(gone, a)
		}
		if _, err := k.retime(ctx, store.Str(a, "subject_id"), store.Str(a, "property_id"), gone...); err != nil {
			return err
		}
	}
	return nil
}

// settleDenied works out again where the facts end that a denial is or was about. One that a person locked keeps its
// end.
func (k *Knowledge) settleDenied(ctx context.Context, d store.Row) error {
	if store.Str(d, "assertion_status") != "negated" {
		return nil
	}
	rows, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", d["subject_id"]),
		expr.Eq("property_id", d["property_id"]), expr.In("status", "committed", "superseded")))
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(a store.Row) bool { return saysOf(a) != saysOf(d) })
	for _, a := range rows {
		if store.Str(a, "assertion_status") != "asserted" || store.Bool(a, "locked") {
			continue
		}
		end := firstDenial(rows, store.Str(a, "valid_from"))
		at := store.Str(a, "valid_to")
		was := endSource(a) == endDenied && at == store.Str(d, "valid_from")
		if at == end || !was && (end == "" || store.Str(a, "status") != "committed" || at != "" && at < end) {
			continue
		}
		vt, feats := deniedEnd(a, end)
		if _, err := k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")),
			store.Row{"valid_to": basic.NilIfBlank(vt),
				"status": statusAt(vt), "features": feats}); err != nil {
			return err
		}
	}
	return nil
}

// firstDenial is the day of the first denial among some facts that starts after a day, empty when there is none.
func firstDenial(rows []store.Row, after string) string {
	day := ""
	for _, d := range rows {
		if from := store.Str(d, "valid_from"); store.Str(d, "assertion_status") == "negated" && from > after {
			day = sooner(day, from)
		}
	}
	return day
}

// deniedEnd is where a value ends that is denied from a day on (empty for never), with its features: there, or at the
// end it has on purpose when that comes first.
func deniedEnd(a store.Row, denied string) (string, map[string]any) {
	kept := keptEnd(a)
	if endSource(a) == endDenied {
		kept = store.Str(store.Map(a, "features"), "kept_end")
	}
	switch {
	case kept != "" && (denied == "" || kept <= denied):
		return kept, stampEnd(store.Map(a, "features"), endStated, "")
	case denied == "":
		return "", stampEnd(store.Map(a, "features"), "", "")
	}
	return denied, stampEnd(store.Map(a, "features"), endDenied, kept)
}

// Contradiction handling for any fact. Population retires the old value of a single-valued property when a newer one
// arrives. This pass covers what that leaves current although the sources say it has ended: a statement both asserted
// and denied (the later one wins), a single-valued property left with two dated values (an entity merge can do that),
// and a many-valued property whose newer fact's wording says it replaces an older one. Nothing is deleted: the retired
// fact gets valid_to and the status superseded, and a fact_links row records which fact ended it and why. A fact a
// person confirmed is never retired by the agent, and a pair that cannot be ordered in time opens a contradiction
// review item instead.

// lately is what may stand between "was" and "replaced".
const lately = `(?:(?:\w+ly|now|just|since|also)\s+)?`

// replaceVerb starts a cue whose old value ends where the sentence names what came instead. afterBe says that such a
// verb is passive, so what follows it is not the old value.
var (
	replaceVerb = regexp.MustCompile(`(?i)^(?:replac|supersed|dropp|retir|cancel|got rid)`)
	insteadWord = regexp.MustCompile(`(?i)(?:^|\s)(?:by|with|for|in favou?r of)\b`)
	afterBe     = regexp.MustCompile(`(?i)\b(?:is|are|was|were|be|been|being|gets?|got)\s+` + lately + `$`)
)

var changeCues = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:moved|switched|migrated|changed|upgraded|downgraded|transferred|went|converted)\b` +
		`[^.?!]*?\b(?:from|off|away from)\s+(?P<old>[^.?!]*?)\s+\b(?:to|onto|over to|for)\b`),
	regexp.MustCompile(`(?i)\b(?:instead of|rather than|in place of|replac(?:es|ed|ing)|superseded?s?|` +
		`dropp(?:ed|ing)|retir(?:ed|ing)|no longer (?:on|uses?|using|with|has|have)|stopped using|got rid of|` +
		`cancell?ed)\s+(?P<old>[^.?!]*)`),
	regexp.MustCompile(`(?i)(?P<old>[^.?!]*?)\s+\b(?:was|were|has been|have been|is being|got)\s+` + lately +
		`(?:replaced|superseded|swapped out|retired|dropped)\b`),
	regexp.MustCompile(`(?i)\b(?:used to|formerly|previously|originally|until recently)\b(?P<old>[^.?!]*)`),
}

var anyCue = regexp.MustCompile(`(?i)\b(?:moved|switched|migrated|changed|upgraded|downgraded|transferred|` +
	`instead of|rather than|in place of|replac\w+|supersed\w+|dropped|retired|no longer|stopped|used to|formerly|` +
	`previously|originally|cancell?ed)\b`)

// FactCard is how the judge sees a fact: subject, property, value, every name of the value, date and quotes.
type FactCard struct {
	ID       string   `json:"id"`
	Subject  string   `json:"subject"`
	Property string   `json:"property"`
	Value    string   `json:"value"`
	Names    []string `json:"names"`
	Date     string   `json:"date"`
	Quotes   []string `json:"quotes"`
}

// ruleContradicts is the offline judgement: does the wording of the newer fact say the older value ended? It
// returns contradicts or compatible, a confidence and the wording that decided.
func ruleContradicts(newF, oldF FactCard) (string, float64, string) {
	set := map[string]bool{}
	for _, n := range oldF.Names {
		if n != "" && utf8.RuneCountInString(n) >= 2 {
			set[strings.ToLower(n)] = true
		}
	}
	if len(set) == 0 {
		return "compatible", 0, ""
	}
	names := basic.SortedKeys(set)
	sort.SliceStable(names, func(i, j int) bool {
		return utf8.RuneCountInString(names[i]) > utf8.RuneCountInString(names[j])
	})
	for _, q := range newF.Quotes {
		for _, rx := range changeCues {
			for _, m := range rx.FindAllStringSubmatchIndex(q, -1) {
				span := strings.ToLower(oldSpan(q, m, rx.SubexpIndex("old")))
				for _, n := range names {
					if wordIn(span, n) {
						return "contradicts", 0.85, truncate(strings.TrimSpace(q[m[0]:m[1]]), 200)
					}
				}
			}
		}
	}
	return "compatible", 0, ""
}

// oldSpan is the part of a matched sentence that names the value that ended. In "replaced Teams with Slack" it stops
// before "with", and in "was replaced by Slack" what follows the verb is not the old value at all.
func oldSpan(q string, m []int, group int) string {
	span := q[m[2*group]:m[2*group+1]]
	if !replaceVerb.MatchString(q[m[0]:m[1]]) || m[2*group] == m[0] {
		return span
	}
	if afterBe.MatchString(q[:m[0]]) {
		return ""
	}
	if at := insteadWord.FindStringIndex(span); at != nil {
		return span[:at[0]]
	}
	return span
}

// wordIn tells whether a name occurs in a text with no letter or digit right before or after it.
func wordIn(text, name string) bool {
	for at := 0; at <= len(text); {
		i := strings.Index(text[at:], name)
		if i < 0 {
			return false
		}
		i += at
		before, after := i == 0 || !isAlnum(text[i-1]), i+len(name) >= len(text) || !isAlnum(text[i+len(name)])
		if before && after {
			return true
		}
		at = i + 1
	}
	return false
}

// isAlnum tells whether a byte is a lower-case ASCII letter or a digit.
func isAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

// truncate cuts a string to at most n runes.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

type contradictions struct {
	k       *Knowledge
	judge   contradictor
	author  string
	o       Ontology
	ents    map[string]store.Row
	settled map[[2]string]bool
	keep    map[[2]string]bool
	closed  map[string]bool
	stats   map[string]int
}

// Contradictions runs the pass in the configured mode, models choose the model when it runs in model mode.
func (k *Knowledge) Contradictions(ctx context.Context, models *commonv1.Models) (_ map[string]int, err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "contradictions")
	defer func() { done(err) }()
	mode := k.modesFor(ctx).Contradiction
	if mode == "off" {
		return map[string]int{}, nil
	}
	judge, err := contradictors.Build(modelInput{Judge: k.judge, Models: models},
		k.choice(ctx, contradictors.Name(), mode, "contradict", "rules"), nil)
	if err != nil {
		return nil, err
	}
	c := &contradictions{k: k, judge: judge, author: "contradiction", closed: map[string]bool{},
		stats: map[string]int{}}
	live, err := c.load(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.denials(ctx, live); err != nil {
		return nil, err
	}
	if err := c.singleValued(ctx, live); err != nil {
		return nil, err
	}
	return c.stats, c.replacements(ctx, live)
}

// load reads the current facts and what is settled already.
func (c *contradictions) load(ctx context.Context) ([]store.Row, error) {
	var err error
	if c.o, err = c.k.onto(ctx); err != nil {
		return nil, err
	}
	rows, err := c.k.rows(ctx, Assertions, expr.Eq("status", "committed"))
	if err != nil {
		return nil, err
	}
	var live []store.Row
	for _, a := range rows {
		_, known := c.o.Property(store.Str(a, "property_id"))
		st := store.Str(a, "assertion_status")
		if store.Str(a, "valid_to") == "" && (st == "asserted" || st == "negated") && known {
			live = append(live, a)
		}
	}
	ents, err := c.k.rows(ctx, Entities, nil)
	if err != nil {
		return nil, err
	}
	c.ents = map[string]store.Row{}
	for _, e := range ents {
		c.ents[store.Str(e, "id")] = e
	}
	return live, c.loadSettled(ctx)
}

// loadSettled reads the pairs already linked or asked about, and the pairs a person said do not contradict. A fact that
// was folded into another one stands for that one, so what was settled about it still is. A question that the fold
// closed is asked again about the survivor.
func (c *contradictions) loadSettled(ctx context.Context) error {
	c.settled, c.keep = map[[2]string]bool{}, map[[2]string]bool{}
	links, err := c.k.rows(ctx, FactLinks, nil)
	if err != nil {
		return err
	}
	now, err := c.k.survivors(ctx)
	if err != nil {
		return err
	}
	for _, l := range links {
		c.settled[[2]string{now(store.Str(l, "a_id")), now(store.Str(l, "b_id"))}] = true
	}
	items, err := c.k.review.Items(ctx, "contradiction")
	if err != nil {
		return err
	}
	for _, it := range items {
		p := store.Strings(it.Payload, "pair")
		if len(p) != 2 {
			continue
		}
		c.settled[[2]string{p[0], p[1]}] = true
		if it.Status != "superseded" {
			c.settled[[2]string{now(p[0]), now(p[1])}] = true
		}
	}
	rules, err := c.k.review.ActiveRules(ctx, "not_contradiction")
	if err != nil {
		return err
	}
	for _, r := range rules {
		c.keep[pairKey(now(store.Str(r.Payload, "a")), now(store.Str(r.Payload, "b")))] = true
	}
	return nil
}

// followed returns a function that follows the merges of a table's rows from an id to the row that stands for it now.
func followed(rows []store.Row) func(string) string {
	into := map[string]string{}
	for _, r := range rows {
		into[store.Str(r, "id")] = store.Str(r, "merged_into")
	}
	return func(id string) string {
		seen := map[string]bool{}
		for into[id] != "" && !seen[id] {
			seen[id] = true
			id = into[id]
		}
		return id
	}
}

// survivors returns a function from a fact's id to the id of the fact it was folded into, or its own.
func (k *Knowledge) survivors(ctx context.Context) (func(string) string, error) {
	rows, err := k.rows(ctx, Assertions, expr.Eq("status", "merged"))
	return followed(rows), err
}

// withFolded adds to some facts every fact that was folded into them.
func (k *Knowledge) withFolded(ctx context.Context, ids []string) ([]string, error) {
	out := slices.Clone(ids)
	for next := ids; len(next) > 0; {
		rows, err := k.rows(ctx, Assertions, expr.And(expr.Eq("status", "merged"), expr.In("merged_into", next...)))
		if err != nil {
			return nil, err
		}
		next = nil
		for _, id := range idsOf(rows) {
			if !slices.Contains(out, id) {
				next = append(next, id)
			}
		}
		out = append(out, next...)
	}
	return out, nil
}

// done tells whether a pair is settled.
func (c *contradictions) done(newF, oldF store.Row) bool {
	n, o := store.Str(newF, "id"), store.Str(oldF, "id")
	return c.settled[[2]string{n, o}] || c.keep[pairKey(n, o)]
}

// groupBy groups rows by a key in the order the keys first appear.
func groupBy(rows []store.Row, key func(store.Row) (string, bool)) [][]store.Row {
	idx := map[string]int{}
	var out [][]store.Row
	for _, r := range rows {
		k, ok := key(r)
		if !ok {
			continue
		}
		i, seen := idx[k]
		if !seen {
			i = len(out)
			idx[k] = i
			out = append(out, nil)
		}
		out[i] = append(out[i], r)
	}
	return out
}

// denials ends a statement that was later denied, or a denial that was later asserted again.
func (c *contradictions) denials(ctx context.Context, live []store.Row) error {
	groups := groupBy(live, func(a store.Row) (string, bool) {
		return store.Str(a, "subject_id") + "\x00" + store.Str(a, "property_id") + "\x00" + factValue(a), true
	})
	for _, g := range groups {
		for _, p := range g {
			if store.Str(p, "assertion_status") != "asserted" {
				continue
			}
			for _, n := range g {
				if store.Str(n, "assertion_status") != "negated" {
					continue
				}
				if err := c.denial(ctx, p, n); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// denial settles one asserted and denied pair.
func (c *contradictions) denial(ctx context.Context, p, n store.Row) error {
	if c.closed[store.Str(p, "id")] || c.closed[store.Str(n, "id")] {
		return nil
	}
	dp, dn := store.Str(p, "valid_from"), store.Str(n, "valid_from")
	newF, oldF, detail := p, n, "asserted again after a denial"
	if dn >= dp {
		newF, oldF, detail = n, p, "denied later"
	}
	if c.done(newF, oldF) || c.done(oldF, newF) {
		return nil
	}
	if dp != "" && dn != "" && dp != dn {
		return c.apply(ctx, newF, oldF, "denial", detail, 0.9)
	}
	return c.ask(ctx, newF, oldF, "denial", "asserted and denied with no dates to order them", 0.5, "")
}

// singleValued keeps the newest dated value of a single-valued property. Each older one ends when the next different
// value starts.
func (c *contradictions) singleValued(ctx context.Context, live []store.Row) error {
	groups := groupBy(live, func(a store.Row) (string, bool) {
		p, _ := c.o.Property(store.Str(a, "property_id"))
		ok := store.Str(a, "assertion_status") == "asserted" && p.Cardinality == "one" && !c.closed[store.Str(a, "id")]
		return store.Str(a, "subject_id") + "\x00" + p.ID, ok
	})
	for _, g := range groups {
		vals := map[string]bool{}
		var dated []store.Row
		for _, a := range g {
			vals[factValue(a)] = true
			if store.Str(a, "valid_from") != "" {
				dated = append(dated, a)
			}
		}
		sort.SliceStable(dated, func(i, j int) bool {
			return store.Str(dated[i], "valid_from") < store.Str(dated[j], "valid_from")
		})
		if len(vals) < 2 || len(dated) < 2 {
			continue
		}
		for i, oldF := range dated {
			if newF := nextValue(oldF, dated[i+1:]); newF != nil && !c.done(newF, oldF) {
				if err := c.apply(ctx, newF, oldF, "single_valued", "a newer value of a property that holds one value",
					0.9); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// nextValue is the first of the later facts that starts after a fact and has another value, nil when there is none.
func nextValue(a store.Row, later []store.Row) store.Row {
	for _, b := range later {
		if store.Str(b, "valid_from") > store.Str(a, "valid_from") && factValue(b) != factValue(a) {
			return b
		}
	}
	return nil
}

// replacements ends an older value of a many-valued property when the newer fact's wording says it replaced it.
func (c *contradictions) replacements(ctx context.Context, live []store.Row) error {
	groups := groupBy(live, func(a store.Row) (string, bool) {
		p, _ := c.o.Property(store.Str(a, "property_id"))
		ok := store.Str(a, "assertion_status") == "asserted" && p.Cardinality != "one" && !c.closed[store.Str(a, "id")]
		return store.Str(a, "subject_id") + "\x00" + p.ID, ok
	})
	for _, g := range groups {
		if len(g) < 2 {
			continue
		}
		cards, err := c.cards(ctx, g)
		if err != nil {
			return err
		}
		for _, newF := range g {
			for _, oldF := range g {
				if err := c.replacement(ctx, newF, oldF, cards); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// replacement judges one ordered pair of a many-valued property.
func (c *contradictions) replacement(ctx context.Context, newF, oldF store.Row, cards map[string]FactCard) error {
	nid, oid := store.Str(newF, "id"), store.Str(oldF, "id")
	if nid == oid || factValue(newF) == factValue(oldF) || c.closed[oid] || c.closed[nid] || c.done(newF, oldF) {
		return nil
	}
	nv, ov := store.Str(newF, "valid_from"), store.Str(oldF, "valid_from")
	dated := nv != "" && ov != ""
	if dated && nv < ov {
		return nil
	}
	v, err := c.judge.Judge(ctx, cards[nid], cards[oid])
	if v.ModelCalls > 0 {
		c.stats["model_calls"] += v.ModelCalls
	}
	if err != nil || !v.Ended {
		return err
	}
	if dated && nv > ov {
		return c.apply(ctx, newF, oldF, "replacement", v.Wording, v.Confidence)
	}
	return c.ask(ctx, newF, oldF, "replacement", v.Wording, v.Confidence, "")
}

// cards builds the judge's view of each fact of a group.
func (c *contradictions) cards(ctx context.Context, g []store.Row) (map[string]FactCard, error) {
	out := map[string]FactCard{}
	for _, a := range g {
		evs, err := c.k.EvidenceFor(ctx, store.Str(a, "id"))
		if err != nil {
			return nil, err
		}
		var quotes []string
		for _, e := range evs {
			for _, x := range []string{store.Str(e, "quote"), store.Str(e, "context")} {
				if x != "" {
					quotes = append(quotes, x)
				}
			}
		}
		var names []string
		if e := c.ents[store.Str(a, "object_id")]; e != nil {
			names = namesOf(e)
		} else {
			names = []string{basic.Show(a["value"]), store.Str(a, "value_norm")}
		}
		subject := store.Str(a, "subject_id")
		if e := c.ents[subject]; e != nil {
			subject = store.Str(e, "name")
		}
		p, _ := c.o.Property(store.Str(a, "property_id"))
		out[store.Str(a, "id")] = FactCard{ID: store.Str(a, "id"), Subject: subject, Property: p.Label,
			Value: names[0], Names: names, Date: store.Str(a, "valid_from"), Quotes: quotes}
	}
	return out, nil
}

// apply retires the older fact, unless a person stands behind it.
func (c *contradictions) apply(ctx context.Context, newF, oldF store.Row, reason, detail string, conf float64) error {
	if store.Bool(oldF, "locked") {
		return c.ask(ctx, newF, oldF, reason, detail, conf,
			"a person confirmed or edited the fact that would be retired")
	}
	err := c.k.closeFact(ctx, oldF, newF, reason, detail, conf, "agent", c.author, "")
	if errors.Is(err, fault.ErrInvalid) {
		return nil
	}
	if err != nil {
		return err
	}
	c.closed[store.Str(oldF, "id")] = true
	c.stats["retired"]++
	c.stats["retired_"+reason]++
	return nil
}

// closeFact ends the older fact where the newer begins (or at when) and links the two. It refuses and links
// nothing when the fact cannot end then.
func (k *Knowledge) closeFact(ctx context.Context, oldF, newF store.Row, reason, detail string, conf float64,
	kind, author, when string) error {
	source := reason
	if reason == "single_valued" {
		source = endNext
	}
	if when == "" {
		when = store.Str(newF, "valid_from")
	} else if when != store.Str(newF, "valid_from") {
		source = endPerson
	}
	closed, err := k.closeAt(ctx, store.Str(oldF, "id"), when, reason, store.Str(newF, "id"), source)
	if err != nil {
		return err
	}
	if !closed {
		return fault.Invalid("this fact starts on %s, so it cannot end on %s", store.Str(oldF, "valid_from"), when)
	}
	_, err = k.insert(ctx, FactLinks, store.Row{"kind": "contradicts", "a_id": store.Str(newF, "id"),
		"b_id": store.Str(oldF, "id"), "reason": reason, "detail": detail, "confidence": conf,
		"ended_at": basic.NilIfBlank(when), "status": "applied", "author_kind": kind, "author": author})
	return err
}

// ask opens a contradiction review item that proposes the change.
func (c *contradictions) ask(ctx context.Context, newF, oldF store.Row, reason, detail string, conf float64,
	why string) error {
	_, err := c.k.review.AddItem(ctx, Item{Kind: "contradiction", TargetID: store.Str(oldF, "id"), Status: "open",
		Confidence: conf, Priority: 0.7, Payload: map[string]any{"pair": []any{store.Str(newF, "id"),
			store.Str(oldF, "id")}, "reason": reason, "detail": detail, "note": why,
			"valid_to": basic.NilIfBlank(store.Str(newF, "valid_from")), "available": true}})
	c.stats["asked"]++
	return err
}

// Links lists the contradiction links, optionally of one status and touching one fact or a fact folded into it, oldest
// first.
func (k *Knowledge) Links(ctx context.Context, factID, status string) ([]store.Row, error) {
	w := []expr.Expr{expr.Eq("kind", "contradicts")}
	if status != "" {
		w = append(w, expr.Eq("status", status))
	}
	if factID != "" {
		ids, err := k.withFolded(ctx, []string{factID})
		if err != nil {
			return nil, err
		}
		w = append(w, expr.Or(expr.In("a_id", ids...), expr.In("b_id", ids...)))
	}
	return k.rows(ctx, FactLinks, expr.And(w...))
}

// UndoLink takes a retirement back: the fact is current again, locked, and the pair is never retired again.
func (k *Knowledge) UndoLink(ctx context.Context, linkID, reviewer string) (string, error) {
	l, err := k.get(ctx, FactLinks, linkID)
	if err != nil {
		return "", err
	}
	if l == nil {
		return "", fault.Missing(linkID)
	}
	if st := store.Str(l, "status"); st != "applied" {
		return "", fault.Invalid("link is already %s", st)
	}
	b, err := k.factNow(ctx, store.Str(l, "b_id"))
	if err == nil {
		err = Yields(ctx, b)
	}
	if err != nil {
		return "", err
	}
	if _, err := k.reopen(ctx, l, "human", reviewer, true); err != nil {
		return "", err
	}
	if _, err := k.update(ctx, FactLinks, expr.Eq("id", linkID), store.Row{"status": "undone", "undone_by": reviewer,
		"undone_at": store.Now()}); err != nil {
		return "", err
	}
	_, err = k.review.AddRule(ctx, "not_contradiction", map[string]any{"a": store.Str(l, "a_id"),
		"b": store.Str(l, "b_id")}, reviewer, "review")
	return store.Str(l, "b_id"), err
}

// reopen makes the fact a link ended (or the one it was folded into) current again, when it is still as the link left
// it, also when its end is still to come. It tells whether it did.
func (k *Knowledge) reopen(ctx context.Context, l store.Row, kind, author string, byPerson bool) (bool, error) {
	a, err := k.factNow(ctx, store.Str(l, "b_id"))
	if err != nil || a == nil || (store.Str(a, "status") != "superseded" && store.Str(a, "status") != "committed") ||
		store.Str(a, "valid_to") == "" || store.Str(a, "valid_to") != store.Str(l, "ended_at") {
		return false, err
	}
	vals := store.Row{"status": "committed", "valid_to": nil, "features": stampEnd(store.Map(a, "features"), "", "")}
	op := map[string]any{"op": "reopen", "id": store.Str(a, "id"), "was_closed_by": store.Str(l, "a_id")}
	if byPerson {
		vals["locked"] = !access.ByAgent(ctx)
	} else {
		op["why"] = "the closing fact was removed"
	}
	if _, err := k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")), vals); err != nil {
		return false, err
	}
	if err := k.logABox(ctx, op, kind, author); err != nil {
		return false, err
	}
	if byPerson {
		return true, k.review.SetTag(ctx, "assertion", store.Str(a, "id"), "REVIEWED", author)
	}
	return true, nil
}

// DecideContradiction answers a contradiction item: accept retires the older fact (at the proposed date, or at
// validTo when given), reject keeps both current for good. It returns what was retired, and when.
func (k *Knowledge) DecideContradiction(ctx context.Context, it Item, action, reviewer, validTo string) (string,
	string, error) {
	p := store.Strings(it.Payload, "pair")
	if len(p) != 2 {
		return "", "", fault.Invalid("not a contradiction item")
	}
	if err := OnlyPerson(ctx); err != nil {
		return "", "", err
	}
	if action == "reject" {
		_, err := k.review.AddRule(ctx, "not_contradiction", map[string]any{"a": p[0], "b": p[1]}, reviewer, "review")
		return "", "", err
	}
	validTo, err := bitemporal.NormTime(validTo)
	if err != nil {
		return "", "", fault.Invalid("%v", err)
	}
	old, err := k.factNow(ctx, p[1])
	if err != nil || old == nil || store.Str(old, "valid_to") != "" {
		return "", "", err
	}
	when := validTo
	if when == "" {
		when = store.Str(it.Payload, "valid_to")
	}
	if when == "" {
		when = store.Now()[:10]
	}
	reason := store.Str(it.Payload, "reason")
	if reason == "" {
		reason = "contradiction"
	}
	newF, err := k.factNow(ctx, p[0])
	if err != nil {
		return "", "", err
	}
	if newF == nil {
		newF = store.Row{"id": p[0]}
	}
	if err := k.closeFact(ctx, old, newF, reason, store.Str(it.Payload, "detail"), 1.0, "human", reviewer,
		when); err != nil {
		return "", "", err
	}
	return store.Str(old, "id"), when, nil
}

// OnFactsRemoved makes current again every fact that a removed fact, or one folded into it, had ended, and returns how
// many.
func (k *Knowledge) OnFactsRemoved(ctx context.Context, ids []string, author string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if author == "" {
		author = "cascade"
	}
	ids, err := k.withFolded(ctx, ids)
	if err != nil {
		return 0, err
	}
	links, err := k.rows(ctx, FactLinks, expr.And(expr.In("a_id", ids...), expr.Eq("status", "applied")))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, l := range links {
		done, err := k.reopen(ctx, l, "agent", author, false)
		if err != nil {
			return 0, err
		}
		if done {
			n++
		}
		if _, err := k.update(ctx, FactLinks, expr.Eq("id", store.Str(l, "id")), store.Row{"status": "undone",
			"undone_by": author, "undone_at": store.Now()}); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// Facts whose sources hold for a limited time. A document can state from when and until when it holds, and another one
// can end it or take it back (ports/documents, Period). A fact holds as long as one of its sources says so: each piece
// of evidence gives a stretch, from the start its quote states or else that of the document, until the document's
// period ends, and the fact covers those stretches together. Where they leave a gap there is one fact for each side of
// it. A fact none of whose sources holds is retracted, and it comes back when one of them does again.
//
// Facts from documents without a period never come through here and keep their times as they were written. What a
// person locked is never moved.

// The features of a fact that follows the periods of its sources.
const (
	featPeriod = "follows_period" // its times are worked out from its evidence
	featLapsed = "lapsed"         // the status it had when the last source that says so stopped holding
)

// stretch is the time one piece of evidence gives a fact.
type stretch struct {
	from, to string // until the document's period ends
	stated   string // the end that the quote itself states
	ev       store.Row
}

// stretchOf is the stretch that a statement of a document gives, false when the document never held or was ended
// before the statement would have begun. A statement about a time after the document's own end is not cut by it.
func stretchOf(d documents.Document, from, to string) (stretch, bool) {
	from = cmp.Or(from, d.Start())
	if d.Never() || (d.Period.Ended != "" && from >= d.Period.Ended) {
		return stretch{}, false
	}
	own := d.Period.To
	if own != "" && from >= own {
		own = ""
	}
	return stretch{from: from, to: documents.Earlier(own, d.Period.Ended), stated: to}, true
}

// touches tells whether two stretches of time overlap or meet, where an unknown start reaches back without limit.
func touches(aFrom, aTo, bFrom, bTo string) bool {
	return (bTo == "" || aFrom <= bTo) && (aTo == "" || bFrom <= aTo)
}

// covered joins stretches, given in any order, into the periods they cover, earliest first, with the evidence of each.
// An end that a quote states holds for the whole period, unless something in it was said to begin after that end.
func covered(all []stretch) []stretch {
	slices.SortStableFunc(all, func(a, b stretch) int { return cmp.Compare(a.from, b.from) })
	var out []stretch
	for i := 0; i < len(all); {
		p, last := all[i], i+1
		for last < len(all) && touches(p.from, p.to, all[last].from, all[last].to) {
			if p.from == "" {
				p.from = all[last].from
			}
			p.to = later(p.to, all[last].to)
			last++
		}
		newest := all[last-1].from
		for _, s := range all[i:last] {
			if s.stated != "" && s.stated > newest {
				p.to = documents.Earlier(p.to, s.stated)
			}
		}
		out, i = append(out, p), last
	}
	return out
}

// later is the later of two ends, where an empty one is open.
func later(a, b string) string {
	if a == "" || b == "" {
		return ""
	}
	return max(a, b)
}

// follows tells whether a fact's times are worked out from the periods of its sources.
func follows(a store.Row) bool {
	return store.Bool(store.Map(a, "features"), featPeriod)
}

// SourceTimed settles the facts read from documents whose period changed.
func (k *Knowledge) SourceTimed(ctx context.Context, docIDs []string, sourceRef, kind, author string) (*Removal,
	error) {
	out := &Removal{}
	if len(docIDs) == 0 {
		return out, nil
	}
	ctx = k.acting(ctx, kind, author, "the period of source "+sourceRef+" changed", true)
	return out, k.st.InTx(ctx, func(ctx context.Context) error {
		o, err := k.onto(ctx)
		if err != nil {
			return err
		}
		evs, err := k.rows(ctx, Evidence, expr.And(expr.In("doc_id", docIDs...), expr.Eq("target_kind", "assertion")))
		if err != nil {
			return err
		}
		targets := map[string]bool{}
		for _, e := range evs {
			targets[store.Str(e, "target_id")] = true
		}
		c := newCascade(k, o, sourceRef, kind, author, out)
		c.why = "source no longer holds"
		for _, id := range basic.SortedKeys(targets) {
			if err := c.refit(ctx, id); err != nil {
				return err
			}
		}
		return c.finish(ctx)
	})
}

// refit works out one fact's period again from its evidence.
func (c *cascade) refit(ctx context.Context, id string) error {
	a, err := c.k.get(ctx, Assertions, id)
	if err != nil || a == nil {
		return err
	}
	st, was := store.Str(a, "status"), store.Str(store.Map(a, "features"), featLapsed)
	if st == "rejected" || st == "merged" || (st == "retracted" && was == "") {
		return nil
	}
	parts, err := c.stretches(ctx, a)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return c.lapse(ctx, a, was)
	}
	if store.Bool(a, "locked") || store.Str(a, "origin") == "human" {
		return nil
	}
	if was != "" {
		a["status"] = was
	}
	return c.fitAll(ctx, a, parts)
}

// fitAll gives a fact the first period that its evidence covers, and each further one to a fact of its own.
func (c *cascade) fitAll(ctx context.Context, a store.Row, parts []stretch) error {
	periods := covered(parts)
	if err := c.fit(ctx, a, periods[0]); err != nil {
		return err
	}
	for i, p := range periods[1:] {
		if err := c.split(ctx, a, p, partOf(parts, periods, i+1)); err != nil {
			return err
		}
	}
	return nil
}

// partOf is the evidence of one of the periods.
func partOf(parts, periods []stretch, i int) []store.Row {
	var out []store.Row
	for _, s := range parts {
		if s.from >= periods[i].from && (i+1 == len(periods) || s.from < periods[i+1].from) {
			out = append(out, s.ev)
		}
	}
	return out
}

// stretches are what the evidence of a fact gives it.
func (c *cascade) stretches(ctx context.Context, a store.Row) ([]stretch, error) {
	evs, err := c.k.EvidenceFor(ctx, store.Str(a, "id"))
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(evs))
	for i, e := range evs {
		ids[i] = store.Str(e, "doc_id")
	}
	docs, err := c.k.docs.Documents(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []stretch
	for _, e := range evs {
		d := docs[store.Str(e, "doc_id")]
		from, to := store.Str(e, "says_from"), store.Str(e, "says_to")
		if e["dated"] == nil {
			if from, to, err = c.adopt(ctx, a, e, d); err != nil {
				return nil, err
			}
		}
		if s, ok := stretchOf(d, from, to); ok {
			s.ev = e
			out = append(out, s)
		}
	}
	return out, nil
}

// adopt keeps what evidence from before its times were kept must have said: the times the fact has now, unless they are
// the document's own.
func (c *cascade) adopt(ctx context.Context, a, e store.Row, d documents.Document) (string, string, error) {
	from, to := store.Str(a, "valid_from"), ""
	if from == d.Date {
		from = ""
	}
	if src := endSource(a); src == endStated || (src == "" && hasExplicitEnd(a)) {
		to = store.Str(a, "valid_to")
	}
	_, err := c.k.update(ctx, Evidence, expr.Eq("id", store.Str(e, "id")),
		store.Row{"says_from": basic.NilIfBlank(from),
			"says_to": basic.NilIfBlank(to), "dated": true})
	return from, to, err
}

// lapse retracts a fact that no source holds any more and remembers the status it had. One that a person stands behind
// goes to review.
func (c *cascade) lapse(ctx context.Context, a store.Row, was string) error {
	if was != "" {
		return nil
	}
	if store.Bool(a, "locked") || store.Str(a, "origin") == "human" {
		return c.flag(ctx, store.Str(a, "id"), a, "the only source of this fact no longer holds")
	}
	feats := store.MapCopy(a, "features")
	feats[featPeriod], feats[featLapsed] = true, store.Str(a, "status")
	if _, err := c.k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")),
		store.Row{"features": feats}); err != nil {
		return err
	}
	return c.retract(ctx, a)
}

// fit gives a fact the period p. The end that the next value of a single-valued property puts to it is found by the
// timeline afterwards, and one that a denial put to it stays when it is the earlier one.
func (c *cascade) fit(ctx context.Context, a store.Row, p stretch) error {
	feats := store.MapCopy(a, "features")
	feats[featPeriod] = true
	delete(feats, featLapsed)
	end, at := p.to, store.Str(a, "valid_to")
	switch {
	case c.functional(a):
		feats = stampEnd(feats, endNext, end)
	case endSource(a) == endDenied && at > p.from && documents.Earlier(end, at) == at:
		feats, end = stampEnd(feats, endDenied, end), at
	case end != "":
		feats = stampEnd(feats, endStated, "")
	default:
		feats = stampEnd(feats, "", "")
	}
	vals := store.Row{"valid_from": basic.NilIfBlank(p.from), "valid_to": basic.NilIfBlank(end), "features": feats,
		"status": a["status"]}
	if st := store.Str(a, "status"); st == "committed" || st == "superseded" {
		vals["status"] = statusAt(end)
	}
	c.moved(a)
	a["valid_from"], a["valid_to"] = vals["valid_from"], vals["valid_to"]
	c.moved(a)
	_, err := c.k.update(ctx, Assertions, expr.Eq("id", store.Str(a, "id")), vals)
	return err
}

// split makes a fact of its own for a later period that a gap keeps apart, and gives it the evidence of that period.
func (c *cascade) split(ctx context.Context, a store.Row, p stretch, evs []store.Row) error {
	r := store.Row{}
	for _, col := range Assertions.Columns {
		if v := a[col.Name]; v != nil && col.Name != "id" && col.Name != "created_at" {
			r[col.Name] = v
		}
	}
	feats := stampEnd(store.Map(a, "features"), "", "")
	feats["support"] = len(evs)
	r["features"] = feats
	id, err := c.k.insert(ctx, Assertions, r)
	if err != nil {
		return err
	}
	ids := make([]string, len(evs))
	for i, e := range evs {
		ids[i] = store.Str(e, "id")
	}
	if _, err := c.k.update(ctx, Evidence, expr.In("id", ids...), store.Row{"target_id": id}); err != nil {
		return err
	}
	r["id"] = id
	return c.fit(ctx, r, p)
}

// cut gives the fact being written the period its document leaves it. It returns false when the document does not hold
// at any time the statement is about.
func (w *writer) cut() bool {
	s, ok := stretchOf(*w.f.Source, w.f.ValidFrom, w.f.ValidTo)
	if w.f.Features = store.MapCopy(store.Row{"f": w.f.Features}, "f"); ok {
		w.f.ValidTo = covered([]stretch{s})[0].to
	}
	w.f.Features[featPeriod] = true
	return ok
}

// apart tells whether an existing fact and the new statement of it are kept apart by a gap that follows from the
// periods of their sources.
func (w *writer) apart(a store.Row) bool {
	if !w.follows && !follows(a) {
		return false
	}
	to := store.Str(a, "valid_to")
	if src := endSource(a); src == endNext || src == endDenied {
		to = store.Str(store.Map(a, "features"), "kept_end")
	}
	return !touches(store.Str(a, "valid_from"), to, w.f.ValidFrom, w.f.ValidTo)
}

// refit works out the period of a fact that got new evidence, when it or the new source follows a period.
func (w *writer) refit(ctx context.Context, a store.Row) error {
	if !w.follows && !follows(a) {
		return nil
	}
	c := newCascade(w.k, w.o, "", "agent", "population", &Removal{})
	if err := c.refit(ctx, store.Str(a, "id")); err != nil {
		return err
	}
	return c.finish(ctx)
}

// never writes a statement whose document does not hold: it is kept as retracted, beside the timeline, so that it can
// come back with its document.
func (w *writer) never(ctx context.Context) (string, error) {
	was := "committed"
	if len(w.violations) > 0 || w.f.Status == "pending" {
		was = "pending"
	}
	w.f.Features[featLapsed] = was
	w.stats["lapsed"]++
	return w.store(ctx, "retracted", w.f.ValidTo)
}

// Where the end of a fact came from. An end that follows from the timeline moves when the timeline does.
// An end that was stated, denied or set by a person stays. The source is kept in features.end_source, and an end set on
// purpose that a later value cut short in features.kept_end, so it comes back when that value goes.

const (
	endNext   = "next"
	endStated = "stated"
	endDenied = "denied"
	endPerson = "person"
)

// stampEnd returns the features with the source of the fact's end, and the end set on purpose that it cut short.
func stampEnd(features map[string]any, source, kept string) map[string]any {
	out := map[string]any{}
	maps.Copy(out, features)
	delete(out, "end_source")
	delete(out, "kept_end")
	if source != "" {
		out["end_source"] = source
	}
	if kept != "" {
		out["kept_end"] = kept
	}
	return out
}

// endSource is where a fact's end came from, empty when it was not recorded.
func endSource(a store.Row) string {
	return store.Str(store.Map(a, "features"), "end_source")
}

// keptEnd is the end a fact has on purpose, whether or not a later value cut it short, empty when it has none.
func keptEnd(a store.Row) string {
	src := endSource(a)
	if src == endNext {
		return store.Str(store.Map(a, "features"), "kept_end")
	}
	if src != "" || hasExplicitEnd(a) {
		return store.Str(a, "valid_to")
	}
	return ""
}

// ownEnd is the end a fact has apart from the values after it, empty when it has none. Unlike keptEnd it also takes an
// end whose source was not recorded.
func ownEnd(a store.Row) string {
	if endSource(a) == endNext {
		return keptEnd(a)
	}
	return store.Str(a, "valid_to")
}

// derivedEnd tells whether a fact's end follows from its timeline. A fact written before sources were recorded has
// such an end when another value starts (or started) on that day.
func derivedEnd(a store.Row, starts map[string]bool) bool {
	vt := store.Str(a, "valid_to")
	switch src := endSource(a); {
	case vt == "" || src == endNext:
		return true
	case src == "":
		return !hasExplicitEnd(a) && starts[vt]
	}
	return false
}

// statusAt is the status of a believed fact with an end: superseded once the end has passed.
func statusAt(validTo string) string {
	if validTo != "" && validTo <= bitemporal.Today() {
		return "superseded"
	}
	return "committed"
}

// endAt ends a value on the day the next one starts, unless a person confirmed it and an agent is at work.
func (k *Knowledge) endAt(ctx context.Context, o store.Row, end string) error {
	if err := Yields(ctx, o); err != nil {
		return err
	}
	_, err := k.update(ctx, Assertions, expr.Eq("id", o["id"]), store.Row{"status": statusAt(end),
		"valid_to": end, "features": stampEnd(store.Map(o, "features"), endNext, keptEnd(o))})
	return err
}

// sooner is the first of two ends, of which the first may be open.
func sooner(end, other string) string {
	if end == "" {
		return other
	}
	return min(end, other)
}

// place finds where an asserted value of a single-valued property that a person decided on fits: it ends the values
// that held when it starts and returns the fact's own end, at the start of the next value, with its features. A value
// that starts later is left alone, and so is an end that a person set. An undated fact holds from today, as far as the
// others are concerned, and one that is over and has no known start leaves them all as they are.
func (k *Knowledge) place(ctx context.Context, a store.Row) (string, map[string]any, error) {
	from, vt := store.Str(a, "valid_from"), store.Str(a, "valid_to")
	if from == "" && statusAt(vt) == "superseded" {
		return vt, store.MapCopy(a, "features"), nil
	}
	others, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", a["subject_id"]),
		expr.Eq("property_id", a["property_id"]), expr.Eq("assertion_status", "asserted"),
		expr.In("status", "committed", "superseded"), expr.Ne("id", store.Str(a, "id"))))
	if err != nil {
		return "", nil, err
	}
	end, was := cmp.Or(from, store.Now()[:10]), vt
	for _, o := range others {
		of, ot := store.Str(o, "valid_from"), store.Str(o, "valid_to")
		switch {
		case of > end:
			if from != "" {
				vt = sooner(vt, of)
			}
		case ot == "" || from != "" && ot > end && (!store.Bool(o, "locked") || endSource(o) == endNext):
			if err := k.endAt(ctx, o, end); err != nil {
				return "", nil, err
			}
		}
	}
	feats := store.MapCopy(a, "features")
	if vt != was {
		feats = stampEnd(feats, endNext, keptEnd(a))
	}
	return vt, feats, nil
}

// The two writes the alerts domain makes on facts: closing a fact whose stated end has passed, and a person saying
// that a fact which ended, or is about to, still holds (alerts.py's expiry sweep and extend).

// Expire marks a committed fact whose end has passed as superseded, as an agent named author with the reason
// given, and logs it as a supersede.
func (k *Knowledge) Expire(ctx context.Context, id, validTo, author, reason string) error {
	wctx := k.acting(ctx, "agent", author, reason, false)
	if _, err := k.update(wctx, Assertions, expr.Eq("id", id), store.Row{"status": "superseded"}); err != nil {
		return err
	}
	op := map[string]any{"op": "supersede", "id": id, "valid_to": basic.NilIfBlank(validTo), "by": nil,
		"reason": "expired"}
	return k.logABox(ctx, op, "agent", author)
}

// KeepHolding is a person saying a fact still holds: it is committed again with a later end (validTo, empty for
// none) and locked, logged as a reopen (or an edit, when it was still committed) and tagged REVIEWED.
func (k *Knowledge) KeepHolding(ctx context.Context, id, validTo, reviewer, reason string) error {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return err
	}
	if a == nil {
		return fault.Missing(id)
	}
	if err := Yields(ctx, a); err != nil {
		return err
	}
	wctx := k.acting(ctx, "human", reviewer, reason, false)
	source := ""
	if validTo != "" {
		source = endPerson
	}
	vals := store.Row{"status": "committed", "valid_to": basic.NilIfBlank(validTo), "locked": !access.ByAgent(ctx),
		"features": stampEnd(store.Map(a, "features"), source, "")}
	if _, err := k.update(wctx, Assertions, expr.Eq("id", id), vals); err != nil {
		return err
	}
	kind := "edit"
	if store.Str(a, "status") == "superseded" {
		kind = "reopen"
	}
	op := map[string]any{"op": kind, "id": id, "valid_to": basic.NilIfBlank(validTo), "was": a["valid_to"]}
	if err := k.logABox(ctx, op, "human", reviewer); err != nil {
		return err
	}
	return k.review.SetTag(ctx, "assertion", id, "REVIEWED", reviewer)
}

// The days that words such as "last week" or "two days ago" stand for in a text, counted from the day it speaks from.

// Spoken is a time as a text says it, and the days it stands for: a date, a month 2023-05, a year 2022, or
// "2023-05-15 to 2023-05-21".
type Spoken struct {
	Phrase string
	Days   string
}

// spokenRe finds times that are counted from the day of the text and mean the same to everybody. "This Friday", "next
// Friday" and "a few weeks ago" are not among them.
var spokenRe = regexp.MustCompile(`(?i)\b(?:(?:last|past) (?:monday|tuesday|wednesday|thursday|friday|saturday|` +
	`sunday|weekend)|(?:last|next) (?:week|month|year)|the (?:week|month) before last|yesterday|tomorrow|` +
	`(?:\d+|an?|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve) (?:day|week|month|year)s? ago)\b`)

// agoRe is a time ago with its unit.
var agoRe = regexp.MustCompile(`^(.+) (day|week|month|year)s? ago$`)

// cueRe is a word before a time that does not move its first day.
var cueRe = regexp.MustCompile(`^(?:since|on|in|during|over|at) `)

// SpokenDays lists the times said in a text that are counted from its day (YYYY-MM-DD), each once, in their order.
// People who say "two weeks ago" mean about that week, so it stands for the week, and months and years likewise.
func SpokenDays(text, refDate string) []Spoken {
	ref, err := time.Parse("2006-01-02", refDate[:min(10, len(refDate))])
	if err != nil {
		return nil
	}
	var out []Spoken
	for _, phrase := range spokenRe.FindAllString(text, -1) {
		low := strings.ToLower(phrase)
		days := DateValue(low, refDate)
		if m := agoRe.FindStringSubmatch(low); m != nil && m[2] != "day" {
			days = around(shift(ref, -count(m[1]), m[2]), m[2])
		}
		again := slices.ContainsFunc(out, func(x Spoken) bool { return strings.EqualFold(x.Phrase, phrase) })
		if days != low && !again {
			out = append(out, Spoken{Phrase: phrase, Days: days})
		}
	}
	return out
}

// around is the week, month or year that a day is in.
func around(d day, unit string) string {
	switch unit {
	case "week":
		d = d.AddDate(0, 0, -weekday(d))
		return daysText(d, d.AddDate(0, 0, 7))
	case "month":
		return d.Format("2006-01")
	}
	return d.Format("2006")
}

// SpokenStart is the first day of a phrase that is nothing but a time counted from the day of its text, such as "last
// week" or "since last Friday". It is empty for any other phrase. Two weeks ago is that very day, as Resolve has it.
func SpokenStart(phrase, refDate string) string {
	low := strings.ToLower(strings.Join(strings.Fields(strings.Trim(phrase, " .,!?")), " "))
	low = cueRe.ReplaceAllString(low, "")
	if spokenRe.FindString(low) != low || low == "" {
		return ""
	}
	first, _, _ := strings.Cut(DateValue(low, refDate), " to ")
	for len(first) < len("2006-01-02") {
		first += "-01"
	}
	if _, err := time.Parse("2006-01-02", first); err != nil {
		return ""
	}
	return first
}

// The value of a date attribute that is said in words, "last Friday" or "two weeks ago", read against the day of its
// source.

var (
	// weekdayRe is a day of the week or a weekend, counted from the day of the source.
	weekdayRe = regexp.MustCompile(`^(?:on )?(?:(last|this past|past|this|next) )?` +
		`(monday|tuesday|wednesday|thursday|friday|saturday|sunday|weekend)$`)
	// leadRe are the words before a time that do not move it.
	leadRe = regexp.MustCompile(`^(?:(?:on|in|during|over|at) )?(?:the )?`)
	// movesRe is a word that gives a time another meaning on every day it is read.
	movesRe = regexp.MustCompile(`(?i)\b(?:last|next|this|past|ago|yesterday|today|tonight|tomorrow)\b`)
)

// TextValue is DateValue for an attribute that holds any text: only a time counted from the day of the source is turned
// into a date, so "Friday" as the day of a weekly meeting stays.
func TextValue(value, refDate string) string {
	if !movesRe.MatchString(value) {
		return value
	}
	return DateValue(value, refDate)
}

// DateValue is the date that a value says in words, relative to the day of its source (YYYY-MM-DD). A day becomes a
// date, a month 2023-05, a year 2022, and any other stretch the days it begins and ends. A value that is no time, or
// says more than a time, stays as it is.
func DateValue(value, refDate string) string {
	ref, err := time.Parse("2006-01-02", refDate[:min(10, len(refDate))])
	text := strings.ToLower(strings.Join(strings.Fields(strings.Trim(value, " .,!?")), " "))
	if err != nil || text == "" {
		return value
	}
	if _, ok := normDate(strings.TrimSpace(value)); ok {
		return value
	}
	if m := weekdayRe.FindStringSubmatch(text); m != nil {
		return daysText(weekdayOf(m[1], m[2], ref))
	}
	for _, t := range allMatches(tExpr, text) {
		if t.end() != len([]rune(text)) || leadRe.ReplaceAllString(string([]rune(text)[:t.start()]), "") != "" {
			continue
		}
		if a, b, ok := period(t, ref, false); ok {
			return daysText(a, b)
		}
	}
	return value
}

// weekdayOf is the day, or the two days of a weekend, that a word such as "last" picks. Without a word it is the one
// that just was, as in a story told afterwards.
func weekdayOf(which, name string, ref day) (day, day) {
	days := 1
	at := map[string]int{"monday": 0, "tuesday": 1, "wednesday": 2, "thursday": 3, "friday": 4, "saturday": 5,
		"sunday": 6, "weekend": 5}[name]
	if name == "weekend" {
		days = 2
	}
	back := (weekday(ref) - at + 7) % 7
	switch {
	case which == "next":
		back -= 7
	case which == "this" && back > 0:
		back -= 7
	case which != "this" && back < days && (which != "" || name == "weekend"):
		back += 7
	}
	a := ref.AddDate(0, 0, -back)
	return a, a.AddDate(0, 0, days)
}

// daysText writes the days from a up to and without b in the shortest exact form.
func daysText(a, b day) string {
	switch {
	case b.Equal(a.AddDate(0, 0, 1)):
		return iso(a)
	case a.Day() == 1 && b.Equal(shiftMonths(a, 1)):
		return a.Format("2006-01")
	case a.YearDay() == 1 && b.Equal(shiftMonths(a, 12)):
		return a.Format("2006")
	}
	return iso(a) + " to " + iso(b.AddDate(0, 0, -1))
}

// Literal detection and type normalisation: dates to ISO 8601, money to an amount with an ISO 4217 code, numbers to
// their canonical form, anything else to a trimmed, lower-cased string.

var months = []string{"january", "february", "march", "april", "may", "june", "july", "august", "september",
	"october", "november", "december"}

const monAlt = "January|February|March|April|May|June|July|August|September|October|November|December"

var (
	dateCore  = `(?:(\d{4})-(\d{2})-(\d{2})|(` + monAlt + `) (\d{1,2}), (\d{4})|(\d{1,2}) (` + monAlt + `) (\d{4}))`
	dateRx    = regexp.MustCompile(`\b` + dateCore + `\b`)
	dateFull  = regexp.MustCompile(`^` + dateCore + `$`)
	moneyCore = `(?:\$\s?([\d,]+(?:\.\d+)?)(k)?|\b(USD|EUR|GBP) ([\d,]+(?:\.\d+)?)|\b([\d,]+(?:\.\d+)?) ` +
		`(dollars|euros|pounds))`
	moneyRx    = regexp.MustCompile(moneyCore)
	moneyFull  = regexp.MustCompile(`^` + moneyCore + `$`)
	moneyAfter = regexp.MustCompile(`^([\d,]+(?:\.\d+)?) (USD|EUR|GBP)$`)
	intRx      = regexp2.MustCompile(`(?<![\w.$-])\d[\d,]*(?:\.\d+)?(?![\w-])`, regexp2.None)
	emailCore  = `\[EMAIL_[0-9a-f]{8}\]|\b[\w.+-]+@[\w-]+(?:\.[\w-]+)+\b`
	emailRx    = regexp.MustCompile(emailCore)
	emailFull  = regexp.MustCompile(`^(?:` + emailCore + `)$`)
	intFull    = regexp.MustCompile(`^-?\d[\d,]*$`)
	numFull    = regexp.MustCompile(`^-?\d[\d,]*\.\d+$`)
	currency   = map[string]string{"dollars": "USD", "euros": "EUR", "pounds": "GBP"}
)

// Literal is one value found in a text: where, its datatype and its normalised form.
type Literal struct {
	Start, End int
	Datatype   string
	Norm       string
}

// FindValues returns the non-overlapping literals of a text, longest patterns first, in text order.
func FindValues(text string) []Literal {
	var out []Literal
	add := func(s, e int, dtype, norm string) {
		for _, l := range out {
			if s < l.End && l.Start < e {
				return
			}
		}
		out = append(out, Literal{s, e, dtype, norm})
	}
	for _, m := range emailRx.FindAllStringIndex(text, -1) {
		add(m[0], m[1], "string", text[m[0]:m[1]])
	}
	for _, m := range dateRx.FindAllStringIndex(text, -1) {
		_, n := Normalize(text[m[0]:m[1]], "date")
		add(m[0], m[1], "date", n)
	}
	for _, m := range moneyRx.FindAllStringIndex(text, -1) {
		_, n := Normalize(text[m[0]:m[1]], "money")
		add(m[0], m[1], "money", n)
	}
	runes := []rune(text)
	for m, _ := intRx.FindStringMatch(text); m != nil; m, _ = intRx.FindNextMatch(m) {
		s := len(string(runes[:m.Index]))
		g := m.String()
		dtype := "integer"
		if strings.Contains(g, ".") {
			dtype = "number"
		}
		add(s, s+len(g), dtype, strings.ReplaceAll(g, ",", ""))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		return out[i].End < out[j].End
	})
	return out
}

// Normalize returns the datatype and canonical string of a raw value, datatype empty means detect it.
func Normalize(raw any, datatype string) (string, string) {
	s := strings.TrimSpace(basic.Show(raw))
	if dt, n, ok := normTyped(s, datatype); ok {
		return dt, n
	}
	low := strings.ToLower(s)
	if datatype == "boolean" && (low == "true" || low == "false" || low == "yes" || low == "no") {
		return "boolean", strconv.FormatBool(low == "true" || low == "yes")
	}
	if emailFull.MatchString(s) {
		return "string", s
	}
	if datatype == "enum" {
		return "enum", strings.Join(strings.Fields(low), " ")
	}
	return "string", strings.Join(strings.Fields(low), " ")
}

// normalized is Normalize for a value of a property. One whose range is a string is read as what it looks like.
func normalized(p Property, raw any) (string, string) {
	if p.Range == "string" {
		return Normalize(raw, "")
	}
	return Normalize(raw, p.Range)
}

// normTyped reads a date, an amount of money or a number, as the datatype allows (any when empty).
func normTyped(s, datatype string) (string, string, bool) {
	if datatype == "" || datatype == "date" {
		if d, ok := normDate(s); ok {
			return "date", d, true
		}
	}
	if datatype == "" || datatype == "money" {
		if m, ok := normMoney(s); ok {
			return "money", m, true
		}
	}
	if datatype == "" || datatype == "integer" || datatype == "number" {
		return normNumber(s)
	}
	return "", "", false
}

// normNumber reads a whole integer or decimal number, commas allowed.
func normNumber(s string) (string, string, bool) {
	if intFull.MatchString(s) {
		n, _ := new(big.Int).SetString(strings.ReplaceAll(s, ",", ""), 10)
		return "integer", n.String(), true
	}
	if numFull.MatchString(s) {
		f, _ := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
		return "number", formatNumber(f), true
	}
	return "", "", false
}

// normDate reads a whole date in one of the three shapes.
func normDate(s string) (string, bool) {
	m := dateFull.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	if m[1] != "" {
		return m[1] + "-" + m[2] + "-" + m[3], true
	}
	mon, day, year := m[4], m[5], m[6]
	if mon == "" {
		mon, day, year = m[8], m[7], m[9]
	}
	d, _ := strconv.Atoi(day)
	return fmt.Sprintf("%s-%02d-%02d", year, monthIndex(mon), d), true
}

// monthIndex is the number of a month name.
func monthIndex(name string) int {
	for i, m := range months {
		if m == strings.ToLower(name) {
			return i + 1
		}
	}
	return 0
}

// normMoney reads a whole amount of money.
func normMoney(s string) (string, bool) {
	if m := moneyFull.FindStringSubmatch(s); m != nil {
		var amt float64
		cur := "USD"
		switch {
		case m[1] != "":
			amt = parseAmount(m[1])
			if m[2] != "" {
				amt *= 1000
			}
		case m[3] != "":
			amt, cur = parseAmount(m[4]), m[3]
		default:
			amt, cur = parseAmount(m[5]), currency[m[6]]
		}
		return strconv.FormatFloat(amt, 'f', 2, 64) + " " + cur, true
	}
	if m := moneyAfter.FindStringSubmatch(s); m != nil {
		return strconv.FormatFloat(parseAmount(m[1]), 'f', 2, 64) + " " + m[2], true
	}
	return "", false
}

// parseAmount reads a number with thousands separators.
func parseAmount(s string) float64 {
	f, _ := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
	return f
}

// formatNumber writes a number with at least one decimal, in the form that stored values have.
func formatNumber(f float64) string {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return map[bool]string{true: "inf", false: "nan"}[math.IsInf(f, 1)]
	}
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mant, expS, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expS)
	if exp < -4 || exp >= 16 {
		sign := "+"
		if exp < 0 {
			sign, exp = "-", -exp
		}
		return fmt.Sprintf("%se%s%02d", mant, sign, exp)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// Compatible tells whether a detected literal type satisfies a declared property datatype.
func Compatible(datatype, found string) bool {
	if datatype == found {
		return true
	}
	switch [2]string{datatype, found} {
	case [2]string{"number", "integer"}, [2]string{"string", "enum"}, [2]string{"enum", "string"},
		[2]string{"string", "integer"}, [2]string{"string", "number"}:
		return true
	}
	return false
}

// TolerantEqual matches values loosely: numbers within 1%, strings with token F1 of at least 0.8.
func TolerantEqual(a, b, datatype string) bool {
	if a == b {
		return true
	}
	switch datatype {
	case "integer", "number", "money":
		fa, fb := strings.Fields(a), strings.Fields(b)
		if len(fa) == 0 || len(fb) == 0 {
			return false
		}
		x, err1 := strconv.ParseFloat(fa[0], 64)
		y, err2 := strconv.ParseFloat(fb[0], 64)
		if err1 != nil || err2 != nil {
			return false
		}
		return strings.Join(fa[1:], " ") == strings.Join(fb[1:], " ") &&
			math.Abs(x-y) <= 0.01*math.Max(math.Abs(x), math.Abs(y))
	case "string", "enum":
		return textutil.TokenF1(a, b) >= 0.8
	}
	return false
}

// What the wording of a sentence says about one fact: that it ended ("no longer works for Acme") or that it is not so
// ("doesn't work for Acme"). A cue counts only when it governs the fact: it stands between the subject and the object,
// or right before the predicate, in the same clause. The same words about something else in the sentence ("Alice,
// formerly of Globex, works for Acme") say nothing about it, and a question never ends or denies a fact. The rules that
// read time, and population when it checks a model's reading, both ask here, so they always agree.

// Statement is a fact as a sentence may state it: the words for its subject and predicate, and its object or value,
// in every wording it has.
type Statement struct {
	Subject   string
	Predicate string
	Objects   []string
}

const (
	pronouns = `she|he|they|it|we|i|you`
	joiners  = `for|with|at|on|in`
	// afterWhen is what may follow a finished clause about a fact: its end, a joining word or a time.
	afterWhen = `\s*(?:$|[.,;:!?)"]|(?:any ?more|and|or|but|in|on|at|for|since|as|by|with|from|after|before|until|` +
		`last|this|because|when|while|now|today|yesterday|recently|earlier|either|\d+|` + tNum + `)\b)`
	lastWhen = `\s*(?:$|[.,;:!?)"]|(?:in|on|by|since|from|as of|at|back in|after|before)\s+(?:the |early |mid |` +
		`late )*(?:` + tMon + `|\d|spring|summer|autumn|fall|winter|last|end|start|beginning|this|then|that)|` +
		`(?:last|this|` +
		`yesterday|today|recently|earlier|altogether|entirely|completely|` + tNum + ` ` + tUnit + ` ago)\b)`
)

var (
	straightener = strings.NewReplacer("’", "'", "‘", "'", "ʼ", "'", "＇", "'")
	tokenRx      = regexp.MustCompile(`[\p{L}\p{N}](?:[\p{L}\p{N}'_./-]*[\p{L}\p{N}])?|\S`)
	negatedRx    = regexp.MustCompile(`(?i)(?:\b(?:not|never|cannot)|n't)(?:\s+[a-z]+){0,2}\s*$`)
	usedToRx     = regexp.MustCompile(`(?i)(?:\b(?:is|are|was|were|am|be|been|being|get|gets|getting|got)|'s|'re|'m)` +
		`(?:\s+(?:not|now|already|still))?\s*$`)
	closesRx = regexp.MustCompile(`(?i)^(?:'s)?` + afterWhen)
	timedRx  = regexp.MustCompile(`(?i)\b(?:since|from|until|till|by|in|on|to)\s+(?:(?:the|early|mid|late)\s+)*0\b`)
	tDenied  = rx2(`\b(?:not|never|cannot|neither|nor)\b|n't\b`, true)
	// The cues behind an object: "Slack is no longer used", "Slack was cancelled", "used Slack but no longer does".
	tStillAfter = rx2(`\A(?:'s)?(?<mid>(?:\s+[\w'-]+){0,3}?)\s+(?<cue>no longer|not any ?more|any ?more)\b(?<tail>.*)`,
		true)
	tDroppedAfter = rx2(`\A(?:'s)?(?<mid>(?:\s+[\w'-]+){0,3}?)\s+(?:was|were|is|are|been|got)\s+`+
		`(?:(?:\w+ly|since|now) )?(?<cue>discontinued|cancell?ed|stopped|ceased)\b`, true)
	tThenAfter = rx2(`\A(?<mid>[^.;!?,]{0,60}?),?\s+(?:but|and|though|although|then)\s+(?<who>[\w'-]+\s+)?`+
		`(?:(?:has|have|had|is|are|since|then|now|later|recently|they've|we've)\s+)*`+
		`(?<cue>no longer|not any ?more|stopped|ceased|discontinued|cancell?ed|churned|left us)`+
		`(?:\s+(?:does|do|did|is|are|was|(?:\w+\s+(?:(?:`+joiners+`)\s+)?)?(?:it|them|there|that|so)))?`+
		`(?:`+lastWhen+`)`, true)

	// AuxWords only help a verb, so they are no part of a predicate's key.
	AuxWords = basic.WordSet("is are was were be been being am has have had do does did will 's")
	// asides are words that change nothing about what a verb says.
	asides = basic.WordSet("currently now also just really still already actually recently probably " +
		"definitely ever even")
	articles  = basic.WordSet("the a an our their your his her its my any")
	narrowing = basic.WordSet("just only merely simply solely")
	// breaks are the words that start another clause or name another subject.
	breaks = basic.WordSet("i you he she it we they who which that because when while since where " +
		"whose although though if " +
		"until before after once than then now instead yet whether so")
	telling = basic.WordSet("said says say told tells claimed claims announced mentioned reported " +
		"confirmed asked thought")
	lists     = map[string]bool{"and": true, "&": true, ",": true, "or": true, "nor": true}
	somewhere = basic.WordSet("by at in to over for off on with near short outside and when because")
	elsewhere = basic.WordSet("to for onto into")
	placing   = basic.WordSet("for by to in at on with from about into after over")
)

// Straight writes every apostrophe the plain way. The text keeps its length in code points.
func Straight(s string) string {
	return straightener.Replace(s)
}

// stem is the heuristic stemmer of English predicate words. A word in another alphabet stays as it is.
func stem(w string) string {
	if w[0] >= utf8.RuneSelf {
		return w
	}
	if len(w) > 4 && strings.HasSuffix(w, "ies") {
		return w[:len(w)-3] + "y"
	}
	for _, suf := range []string{"ing", "ed", "es", "s"} {
		if strings.HasSuffix(w, suf) && len(w)-len(suf) >= 3 {
			w = w[:len(w)-len(suf)]
			break
		}
	}
	if strings.HasSuffix(w, "e") && len(w) > 3 {
		return w[:len(w)-1]
	}
	return w
}

// PredKey is the normalisation key of predicate surface forms in any alphabet ("moved to", "moves to" and "move to"
// agree). It is empty when only helping words are left, and such a key names nothing.
func PredKey(label string) string {
	var out []string
	for _, t := range textutil.Words(label) {
		if !AuxWords[t] {
			out = append(out, stem(t))
		}
	}
	return strings.Join(out, " ")
}

// verbKey is PredKey with one key for every form of "use", which the stemmer keeps apart.
func verbKey(words string) string {
	toks := strings.Fields(PredKey(words))
	for i, t := range toks {
		if t == "using" || t == "used" {
			toks[i] = "use"
		}
	}
	return strings.Join(toks, " ")
}

// EndCue is the first wording for an end in a text, whatever it is about, empty when there is none.
func EndCue(text string) string {
	if m := search(tEnded, Straight(text)); m != nil {
		return m.m.String()
	}
	return ""
}

// Ended tells whether a text says that the fact no longer holds, and in which words. The last mention of the object
// that says anything about the fact decides.
func (s Statement) Ended(text string) (string, bool) {
	r := s.read(text)
	if len(r.objects) == 0 {
		return r.endedLoose()
	}
	return r.decide(r.endedAt)
}

// Denied tells whether a text says, in the words of the predicate, that the fact is not so.
func (s Statement) Denied(text string) bool {
	r := s.read(text)
	_, no := r.decide(r.deniedAt)
	return no
}

// span is a stretch of a text in code points.
type span struct{ from, to int }

// clause is a sentence of the text, and whether it asks.
type clause struct {
	span
	asks bool
}

// scan is a text in which a statement was looked up.
type scan struct {
	s        Statement
	pred     string
	text     []rune
	subjects []span
	objects  []span
	clauses  []clause
	own      map[string]bool
}

// read finds the statement's names and the sentences in a text.
func (s Statement) read(text string) *scan {
	r := &scan{s: s, pred: verbKey(s.Predicate), text: []rune(Straight(text)), own: map[string]bool{}}
	r.subjects, r.objects = r.spots(s.Subject), r.spots(s.Objects...)
	for w := range strings.FieldsSeq(Straight(s.Subject)) {
		r.own[w] = true
	}
	r.split()
	return r
}

// cut is a part of the text.
func (r *scan) cut(from, to int) string {
	return string(r.text[from:max(from, to)])
}

// inWord tells whether a letter or digit is on both sides of a place in the text.
func (r *scan) inWord(at int) bool {
	is := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }
	return at > 0 && at < len(r.text) && is(r.text[at-1]) && is(r.text[at])
}

// spots are the places where the text has one of the names as whole words, in order.
func (r *scan) spots(names ...string) []span {
	low := []rune(strings.Map(unicode.ToLower, string(r.text)))
	var out []span
	for _, n := range names {
		name := []rune(strings.Map(unicode.ToLower, Straight(strings.TrimSpace(n))))
		if len(name) == 0 {
			continue
		}
		for from := 0; ; {
			i := runeIndex(low[from:], name)
			if i < 0 {
				break
			}
			at := span{from + i, from + i + len(name)}
			if from = at.to; !r.inWord(at.from) && !r.inWord(at.to) && !slices.Contains(out, at) {
				out = append(out, at)
			}
		}
	}
	slices.SortFunc(out, func(a, b span) int { return a.from - b.from })
	return out
}

// split cuts the text into sentences. A full stop before a small letter belongs to a word such as "Inc.".
func (r *scan) split() {
	from := 0
	for i := 0; i < len(r.text); i++ {
		if !strings.ContainsRune(".!?\n", r.text[i]) {
			continue
		}
		end := i
		for end < len(r.text) && strings.ContainsRune(".!?\"')\n", r.text[end]) {
			end++
		}
		next := end
		for next < len(r.text) && unicode.IsSpace(r.text[next]) {
			next++
		}
		asks := slices.Contains(r.text[i:end], '?')
		if next == len(r.text) || r.stops(end, next) && (asks || r.text[i] != '.' || !unicode.IsLower(r.text[next])) {
			r.clauses = append(r.clauses, clause{span{from, end}, asks})
			from = next
		}
		i = end - 1
	}
	if from < len(r.text) {
		r.clauses = append(r.clauses, clause{span{from, len(r.text)}, false})
	}
}

// stops tells whether white space follows a mark that may end a sentence.
func (r *scan) stops(end, next int) bool {
	return next > end || r.text[end-1] == '\n'
}

// around is the sentence a place is in.
func (r *scan) around(at span) clause {
	for _, c := range r.clauses {
		if c.from <= at.from && at.from < c.to {
			return c
		}
	}
	return clause{span: span{0, len(r.text)}}
}

// decide asks about each mention of the object, the last one first, until one says something or states the fact.
func (r *scan) decide(judge func(c clause, at span) string) (string, bool) {
	for _, at := range slices.Backward(r.objects) {

		c := r.around(at)
		if c.asks {
			continue
		}
		if cue := judge(c, at); cue != "" {
			return cue, true
		}
		if r.states(r.cut(c.from, at.from)) {
			return "", false
		}
	}
	return "", false
}

// states tells whether words end in the predicate, so that what follows them is its object.
func (r *scan) states(before string) bool {
	toks := tokenRx.FindAllString(strings.ToLower(before), -1)
	for len(toks) > 0 && (articles[toks[len(toks)-1]] || asides[toks[len(toks)-1]]) {
		toks = toks[:len(toks)-1]
	}
	if r.pred == "" || len(toks) == 0 || PredKey(toks[len(toks)-1]) == "" {
		return false
	}
	return strings.HasSuffix(" "+verbKey(strings.Join(toks, " ")), " "+r.pred)
}

// endedAt is the cue that ends the fact at one mention of its object, empty when there is none.
func (r *scan) endedAt(c clause, at span) string {
	if cue := r.before(c, at, tEnded, r.ends); cue != "" {
		return cue
	}
	if who, ok := r.turned(c, at); ok {
		cue := r.before(c, who, tEnded, func(cue, before, gap, after string) bool {
			i := strings.LastIndex(before, r.cut(at.from, at.to))
			return i >= 0 && r.plain(before[i+len(r.cut(at.from, at.to)):]) && r.ends(cue, before, gap, after)
		})
		if cue != "" {
			return cue
		}
	}
	return r.endedBehind(c, at)
}

// turned is the subject when the sentence has it behind the object ("Slack is no longer used by Acme").
func (r *scan) turned(c clause, at span) (span, bool) {
	for _, s := range r.subjects {
		if s.from >= c.from && s.from < at.from {
			return span{}, false
		}
		if s.from >= at.to && s.from < c.to {
			return s, true
		}
	}
	return span{}, false
}

// deniedAt is the denial of the fact at one mention of its object, empty when there is none.
func (r *scan) deniedAt(c clause, at span) string {
	return r.before(c, at, tDenied, r.denies)
}

// before looks for a cue in front of a name that governs it. The check gets the cue, the words before it, those
// between it and the name, and those behind the name.
func (r *scan) before(c clause, at span, cues *regexp2.Regexp, governs func(cue, before, gap, after string) bool,
) string {
	for _, m := range allMatches(cues, r.cut(c.from, at.from)) {
		here := span{c.from + m.start(), c.from + m.end()}
		if r.named(here) || r.other(c, here) {
			continue
		}
		if governs(strings.ToLower(m.m.String()), r.cut(c.from, here.from), r.cut(here.to, at.from),
			r.cut(at.to, c.to)) {
			return m.m.String()
		}
	}
	return ""
}

// named tells whether a cue is part of a name.
func (r *scan) named(at span) bool {
	return slices.ContainsFunc(slices.Concat(r.subjects, r.objects), func(n span) bool {
		return at.from < n.to && n.from < at.to
	})
}

// other tells whether a cue has another name for its subject, right before it, than the fact has before that.
func (r *scan) other(c clause, cue span) bool {
	last := -1
	for _, s := range r.subjects {
		if s.from >= c.from && s.to <= cue.from {
			last = s.to
		}
	}
	if last < 0 {
		return false
	}
	toks := tokenRx.FindAllString(r.cut(last, cue.from), -1)
	for len(toks) > 0 && (AuxWords[strings.ToLower(toks[len(toks)-1])] || asides[strings.ToLower(toks[len(toks)-1])]) {
		toks = toks[:len(toks)-1]
	}
	return len(toks) > 0 && r.name(toks[len(toks)-1])
}

// name tells whether a word is the name of something other than the subject or a month.
func (r *scan) name(w string) bool {
	first := []rune(w)[0]
	return unicode.IsUpper(first) && w != "I" && !r.own[strings.TrimSuffix(w, "'s")] &&
		monthNum[strings.ToLower(strings.Trim(w, "."))] == 0
}

// ends tells whether a cue for an end governs the name behind the gap.
func (r *scan) ends(cue, before, gap, after string) bool {
	switch word, _, _ := strings.Cut(cue, " "); word {
	case "no", "not", "formerly", "previously":
		gap = r.fronted(gap)
		if r.states(before) {
			return false
		}
	case "any", "anymore":
		return false
	case "used":
		if usedToRx.MatchString(before) {
			return false
		}
	case "was", "were":
		if hasWord(gap, placing) {
			return false
		}
	default:
		if negatedRx.MatchString(before) || r.states(before) || !leaves(word, gap) {
			return false
		}
	}
	_, ok := r.scope(gap, after)
	return ok
}

// leaves tells whether a verb for an end can have what follows it as its object: "stopped by the office" has not, and
// what somebody moved to is not what they left.
func leaves(verb, gap string) bool {
	switch verb {
	case "stopped":
		w := tokenRx.FindString(strings.ToLower(gap))
		return !somewhere[w]
	case "moved", "switched", "churned", "left":
		return !hasWord(gap, elsewhere)
	}
	return true
}

// hasWord tells whether any word of a text is in a set.
func hasWord(text string, set map[string]bool) bool {
	return slices.ContainsFunc(tokenRx.FindAllString(strings.ToLower(text), -1), func(w string) bool { return set[w] })
}

// fronted drops the subject from the words behind an adverb that opens the clause ("previously, Alice worked for").
func (r *scan) fronted(gap string) string {
	who := pronouns
	if r.s.Subject != "" {
		who = regexp.QuoteMeta(Straight(r.s.Subject)) + "|" + who
	}
	re, err := regexp.Compile(`(?i)^\s*,?\s*(?:(?:does|do|did|has|have|had|is|are|was|were|the)\s+)?(?:` + who + `)\b`)
	if err != nil {
		return gap
	}
	return re.ReplaceAllString(gap, "")
}

// denies tells whether a denial governs the name behind the gap: the gap is the predicate, or the end of it.
func (r *scan) denies(_, _, gap, after string) bool {
	if w := tokenRx.FindString(strings.ToLower(gap)); narrowing[w] || r.pred == "" {
		return false
	}
	parts, ok := r.scope(gap, after)
	if !ok {
		return false
	}
	last := parts[len(parts)-1]
	if len(parts) > 1 && len(last.words) == 0 {
		last = parts[0]
	}
	return strings.HasSuffix(" "+r.pred, " "+verbKey(strings.Join(last.words, " "))) || len(last.words) == 0
}

// part is one member of a list, or all there is: the word that joins it to the one before, how many names of others it
// has, and its other words that say something.
type part struct {
	join  string
	names int
	words []string
}

// parts splits words at the joints of a list. It is false when another clause starts in them.
func (r *scan) parts(text string) ([]part, bool) {
	out := []part{{}}
	for _, tok := range tokenRx.FindAllString(strings.Trim(text, " ,\"'"), -1) {
		low, cur := strings.ToLower(tok), &out[len(out)-1]
		switch {
		case lists[low]:
			if len(cur.words)+cur.names == 0 && len(out) > 1 {
				cur.join = low
				continue
			}
			out = append(out, part{join: low})
		case breaks[low] || telling[low] || !unicode.IsLetter([]rune(tok)[0]) && !unicode.IsDigit([]rune(tok)[0]):
			return nil, false
		case r.name(tok):
			cur.names++
		case !articles[low] && !asides[low] && !AuxWords[low]:
			cur.words = append(cur.words, low)
		}
	}
	return out, true
}

// scope tells whether what a cue says reaches over the words behind it to the name that follows them. It does over one
// verb phrase, over "or", and over a list that the name is a member of ("no longer uses Slack and Teams").
func (r *scan) scope(gap, after string) ([]part, bool) {
	ps, ok := r.parts(gap)
	if !ok {
		return nil, false
	}
	last := ps[len(ps)-1]
	switch {
	case last.names > 0:
		return nil, false
	case len(ps) == 1 || last.join == "or" || last.join == "nor":
		return ps, true
	case len(last.words) > 0 || !closesRx.MatchString(after):
		return nil, false
	}
	mixed := slices.ContainsFunc(ps[1:], func(p part) bool { return p.names > 0 && len(p.words) > 0 })
	return ps, !mixed
}

// plain tells whether words stay in one clause and name nothing else.
func (r *scan) plain(text string) bool {
	ps, ok := r.parts(text)
	return ok && len(ps) == 1 && ps[0].names == 0
}

// timeless drops the times from a text, with the words that lead to them.
func timeless(text string) string {
	out, err := tExpr.Replace(text, "0", -1, -1)
	if err != nil {
		return text
	}
	return timedRx.ReplaceAllString(out, "")
}

// endedBehind is a cue behind the object that ends the fact, empty when there is none.
func (r *scan) endedBehind(c clause, at span) string {
	rest, stated := r.cut(at.to, c.to), r.states(r.cut(c.from, at.from))
	if m := search(tStillAfter, rest); m != nil && r.plain(m.g("mid")) {
		if closesRx.MatchString(m.g("tail")) || !stated && strings.HasPrefix(strings.ToLower(m.g("cue")), "no") {
			return m.g("cue")
		}
	}
	if m := search(tDroppedAfter, rest); m != nil && !stated && r.plain(m.g("mid")) &&
		!negatedRx.MatchString(m.g("mid")) {
		return m.g("cue")
	}
	if m := search(tThenAfter, rest); m != nil && r.plain(timeless(m.g("mid"))) && r.same(m.g("who")) {
		return m.g("cue")
	}
	return ""
}

// same tells whether a word in front of a verb means the subject of the clause before, or is no name at all.
func (r *scan) same(who string) bool {
	who = strings.TrimSpace(who)
	low := strings.ToLower(who)
	return who == "" || r.own[who] || AuxWords[low] || asides[low] || low == "since" || low == "later" ||
		slices.Contains(strings.Split(pronouns+"|who|then", "|"), low)
}

// endedLoose looks for an end in a text that does not name the object. The cue has to stand right before the predicate
// or alone in a simple sentence. Without any name to look for, every cue outside a question counts.
func (r *scan) endedLoose() (string, bool) {
	free := r.s.Subject == "" && r.pred == "" && len(r.s.Objects) == 0
	for _, c := range r.clauses {
		if c.asks {
			continue
		}
		for _, m := range allMatches(tEnded, r.cut(c.from, c.to)) {
			here := span{c.from + m.start(), c.from + m.end()}
			if !r.named(here) && (free || r.endsAlone(c, here)) {
				return m.m.String(), true
			}
		}
	}
	return "", false
}

// endsAlone tells whether a cue in a sentence that does not name the object is about the fact.
func (r *scan) endsAlone(c clause, cue span) bool {
	before, rest := r.cut(c.from, cue.from), r.cut(cue.to, c.to)
	word, _, _ := strings.Cut(strings.ToLower(r.cut(cue.from, cue.to)), " ")
	switch word {
	case "used":
		if usedToRx.MatchString(before) {
			return false
		}
	case "no", "not", "any", "anymore", "formerly", "previously", "was", "were":
	default:
		if negatedRx.MatchString(before) || !leaves(word, rest) {
			return false
		}
	}
	first, _, _ := strings.Cut(r.pred, " ")
	next, _, _ := strings.Cut(verbKey(rest), " ")
	if first != "" && first == next {
		return true
	}
	simple := func(w string) bool {
		return !lists[w] && !telling[w] && (!breaks[w] || slices.Contains(strings.Split(pronouns, "|"), w)) &&
			!strings.Contains(":;", w)
	}
	words := tokenRx.FindAllString(strings.ToLower(before+" "+strings.TrimRight(rest, ".!\"')")), -1)
	return !slices.ContainsFunc(words, func(w string) bool { return !simple(w) })
}

// Valid time from wording. A statement made on one day can be about another: "they moved to Enterprise two weeks ago",
// "on the Team plan since March", "the contract runs until 30 June", "they no longer use the connector". Resolve reads
// such expressions in the sentence that supports a fact and turns them into a valid interval relative to the day of the
// source. Only expressions with a cue word count: a bare date is as likely to be a value as the time a fact held. The
// patterns use look-around, so they run on regexp2.

var monthNum = map[string]int{"january": 1, "february": 2, "march": 3, "april": 4, "may": 5, "june": 6, "july": 7,
	"august": 8, "september": 9, "october": 10, "november": 11, "december": 12, "jan": 1, "feb": 2, "mar": 3,
	"apr": 4, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12, "sept": 9}

var numWords = map[string]int{"a": 1, "an": 1, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6,
	"seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12, "couple of": 2, "a couple of": 2,
	"few": 3, "a few": 3}

const (
	tMon = `(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|june?|july?|aug(?:ust)?|sep(?:t(?:ember)?)?|` +
		`oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)`
	tNum = `(?:\d+|a couple of|couple of|a few|few|an?|one|two|three|four|five|six|seven|eight|nine|ten|eleven|` +
		`twelve)`
	tUnit  = `(day|week|month|quarter|year)s?`
	tStart = `since|as of|as from|starting(?: from| on| in)?|effective(?: from| on)?|beginning(?: on| in)?|from|by`
	tEnd   = `until|till|up to|through|thru|ending(?: on| in)?|ends(?: on| in)?|ended(?: on| in)?|` +
		`expires?(?: on| in)?|expired(?: on| in)?|expiring(?: on| in)?|valid (?:to|until)|runs (?:to|until|through)`
	tAt = `on|in|at|during|back in`
)

// rx2 compiles a pattern with named groups for regexp2.
func rx2(p string, ignoreCase bool) *regexp2.Regexp {
	opt := regexp2.None
	if ignoreCase {
		opt = regexp2.IgnoreCase
	}
	return regexp2.MustCompile(strings.ReplaceAll(p, "(?P<", "(?<"), opt)
}

var (
	tExpr = rx2(`(?P<iso>\d{4}-\d{2}-\d{2})`+
		`|(?P<dmy>\d{1,2})(?:st|nd|rd|th)?(?: of)? (?P<dmy_m>`+tMon+`)\.?,?(?: (?P<dmy_y>\d{4}))?`+
		`|(?P<mdy_m>`+tMon+`)\.? (?P<mdy>\d{1,2})(?:st|nd|rd|th)?(?:,? (?P<mdy_y>\d{4}))?(?![\d-])`+
		`|(?P<my_m>`+tMon+`)\.?(?: of)?,? (?P<my_y>\d{4})`+
		`|\bq(?P<q>[1-4])(?:(?: of)?,? (?P<q_y>\d{4}))?(?![\w-])`+
		`|(?P<ago_n>`+tNum+`)(?P<ago_h1> and a half)? (?P<ago_u>`+tUnit+`)(?P<ago_h2> and a half)? ago`+
		`|the (?P<bl_u>week|month) before last`+
		`|(?:the )?(?P<edge>beginning|start|end) of (?:the|this|last|next) (?P<edge_u>year|month|quarter)`+
		`|(?P<season>spring|summer|autumn|fall|winter)(?: of)? (?P<season_y>\d{4})`+
		`|the (?P<dom>\d{1,2})(?:st|nd|rd|th)(?! of)`+
		`|in (?P<in_n>`+tNum+`) (?P<in_u>`+tUnit+`)(?:' time)?`+
		`|(?P<rel>last|this|next) (?P<rel_u>week|month|quarter|year)`+
		`|(?P<word>yesterday|today|tomorrow)`+
		`|(?:the )?(?:start|beginning|end) of (?P<of_y>\d{4})`+
		`|(?P<m_only>`+tMon+`)(?![a-z])`+
		`|(?<![\d$€£.,])(?P<y_only>(?:19|20)\d{2})(?![\d%-])`, true)
	tCue = rx2(`\b(?P<cue>`+tStart+`|`+tEnd+`|`+tAt+`)\s+(?:the\s+)?(?:(?P<part>early|mid|late|`+
		`(?:the\s+)?(?:beginning|start|end)\s+of)[\s-]+)?$`, true)
	tFor     = rx2(`\b(?:has|have|'s|'ve) been\b[^.;]*?\bfor (?P<n>`+tNum+`) (?P<u>`+tUnit+`)\b`, true)
	tForLast = rx2(`\bfor (?:the |over the )?(?:last|past) (?P<n>`+tNum+`) (?P<u>`+tUnit+`)\b`, true)
	tBetween = rx2(`\bbetween\s+(?:the\s+)?$`, true)
	tEnded   = rx2(`\b(no longer|not any ?more|any ?more|used to|formerly|previously|stopped|ceased|discontinued|`+
		`was (?:on|using|with|at)|were (?:on|using|with|at)|churned|cancell?ed|left us|moved (?:off|away from)|`+
		`switched (?:off|away from))\b`, true)
	tStartFull = rx2(`\A(?:`+tStart+`)\z`, false)
	tEndFull   = rx2(`\A(?:`+tEnd+`)\z`, false)
	tEdgeOf    = rx2(`of (the|this|last|next)`, true)
)

// Hit is the valid interval a sentence states, the rule that read it and the phrase it read.
type Hit struct {
	ValidFrom string
	ValidTo   string
	Rule      string
	Phrase    string
	Ended     bool
}

// Found tells whether the wording said anything about time.
func (h Hit) Found() bool {
	return h.ValidFrom != "" || h.ValidTo != "" || h.Ended
}

type day = time.Time

// mkDate makes a day, false when it does not exist.
func mkDate(y, m, d int) (day, bool) {
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	return t, y >= 1 && y <= 9999 && t.Year() == y && int(t.Month()) == m && t.Day() == d
}

// iso writes a day as YYYY-MM-DD.
func iso(d day) string {
	return d.Format("2006-01-02")
}

// daysIn is the number of days of a month.
func daysIn(y, m int) int {
	return time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// shiftMonths moves a day by n months, keeping the day of the month where it exists.
func shiftMonths(d day, n int) day {
	total := d.Year()*12 + int(d.Month()) - 1 + n
	y, m := floorDiv(total, 12), total-12*floorDiv(total, 12)
	return time.Date(y, time.Month(m+1), min(d.Day(), daysIn(y, m+1)), 0, 0, 0, 0, time.UTC)
}

// floorDiv divides rounding down.
func floorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// shift moves a day by n units.
func shift(d day, n int, unit string) day {
	switch strings.TrimRight(strings.ToLower(unit), "s") {
	case "day":
		return d.AddDate(0, 0, n)
	case "week":
		return d.AddDate(0, 0, 7*n)
	case "month":
		return shiftMonths(d, n)
	case "quarter":
		return shiftMonths(d, 3*n)
	}
	return shiftMonths(d, 12*n)
}

// count reads a number word or digits.
func count(tok string) int {
	tok = strings.ToLower(tok)
	if n, err := strconv.Atoi(tok); err == nil && textutil.Digits(tok) {
		return n
	}
	if n, ok := numWords[tok]; ok {
		return n
	}
	return 1
}

// weekday is the day of the week counted from Monday as 0.
func weekday(d day) int {
	return (int(d.Weekday()) + 6) % 7
}

// nearest is a month (and day) with no year: the occurrence closest to the reference day, or the latest past one.
func nearest(ref day, month, dom int, pastOnly bool) day {
	var cands []day
	for _, y := range []int{ref.Year() - 1, ref.Year(), ref.Year() + 1} {
		d := max(dom, 1)
		if t, ok := mkDate(y, month, d); ok {
			cands = append(cands, t)
		} else {
			cands = append(cands, time.Date(y, time.Month(month), daysIn(y, month), 0, 0, 0, 0, time.UTC))
		}
	}
	if pastOnly {
		var past []day
		for _, c := range cands {
			if !c.After(ref) {
				past = append(past, c)
			}
		}
		if len(past) == 0 {
			past = cands[:1]
		}
		best := past[0]
		for _, c := range past {
			if c.After(best) {
				best = c
			}
		}
		return best
	}
	best := cands[0]
	for _, c := range cands {
		if absDays(c, ref) < absDays(best, ref) {
			best = c
		}
	}
	return best
}

// absDays is the distance between two days.
func absDays(a, b day) int {
	d := int(a.Sub(b).Hours() / 24)
	if d < 0 {
		return -d
	}
	return d
}

type tmatch struct {
	m *regexp2.Match
}

// g returns a named group's text, empty when it did not take part.
func (t tmatch) g(name string) string {
	gr := t.m.GroupByName(name)
	if gr == nil || len(gr.Captures) == 0 {
		return ""
	}
	return gr.String()
}

// start and end are the rune offsets of the match.
func (t tmatch) start() int { return t.m.Index }

// end is the rune offset after the match.
func (t tmatch) end() int { return t.m.Index + t.m.Length }

// period is the [start, end) days an expression denotes.
func period(t tmatch, ref day, pastOnly bool) (day, day, bool) {
	oneDay := func(d day, ok bool) (day, day, bool) { return d, d.AddDate(0, 0, 1), ok }
	switch {
	case t.g("iso") != "":
		d, err := time.Parse("2006-01-02", t.g("iso"))
		return oneDay(d, err == nil)
	case t.g("dmy") != "" || t.g("mdy") != "":
		return oneDay(dayMonth(t, ref, pastOnly))
	case t.g("my_m") != "":
		y, _ := strconv.Atoi(t.g("my_y"))
		d, ok := mkDate(y, monthNum[strings.ToLower(t.g("my_m"))], 1)
		return d, shiftMonths(d, 1), ok
	case t.g("q") != "":
		y := ref.Year()
		if t.g("q_y") != "" {
			y, _ = strconv.Atoi(t.g("q_y"))
		}
		q, _ := strconv.Atoi(t.g("q"))
		d, ok := mkDate(y, 3*q-2, 1)
		return d, shiftMonths(d, 3), ok
	case t.g("ago_n") != "":
		return oneDay(ago(t, ref), true)
	case t.g("bl_u") != "":
		if strings.ToLower(t.g("bl_u")) == "week" {
			d := ref.AddDate(0, 0, -weekday(ref)-14)
			return d, d.AddDate(0, 0, 7), true
		}
		d := shiftMonths(firstOfMonth(ref), -2)
		return d, shiftMonths(d, 1), true
	case t.g("edge") != "":
		return edge(t, ref)
	}
	return period2(t, ref, pastOnly)
}

// period2 covers the remaining kinds of expression.
func period2(t tmatch, ref day, pastOnly bool) (day, day, bool) {
	switch {
	case t.g("season") != "":
		y, _ := strconv.Atoi(t.g("season_y"))
		seasons := map[string]int{"spring": 3, "summer": 6, "autumn": 9, "fall": 9, "winter": 12}
		m := seasons[strings.ToLower(t.g("season"))]
		d, ok := mkDate(y, m, 1)
		return d, shiftMonths(d, 3), ok
	case t.g("dom") != "":
		n, _ := strconv.Atoi(t.g("dom"))
		d, ok := mkDate(ref.Year(), int(ref.Month()), min(n, daysIn(ref.Year(), int(ref.Month()))))
		if d.After(ref) {
			d = shiftMonths(d, -1)
		}
		return d, d.AddDate(0, 0, 1), ok
	case t.g("in_n") != "":
		d := shift(ref, count(t.g("in_n")), t.g("in_u"))
		return d, d.AddDate(0, 0, 1), true
	case t.g("rel") != "":
		return relative(t, ref)
	case t.g("word") != "":
		d := ref.AddDate(0, 0, map[string]int{"yesterday": -1, "today": 0, "tomorrow": 1}[strings.ToLower(t.g("word"))])
		return d, d.AddDate(0, 0, 1), true
	case t.g("of_y") != "":
		y, _ := strconv.Atoi(t.g("of_y"))
		if strings.Contains(strings.ToLower(t.m.String()), "end") {
			a, ok := mkDate(y, 12, 31)
			return a, a.AddDate(0, 0, 1), ok
		}
		a, ok := mkDate(y, 1, 1)
		return a, a.AddDate(0, 0, 1), ok
	case t.g("m_only") != "":
		d := nearest(ref, monthNum[strings.ToLower(t.g("m_only"))], 0, pastOnly)
		return d, shiftMonths(d, 1), true
	case t.g("y_only") != "":
		y, _ := strconv.Atoi(t.g("y_only"))
		a, ok := mkDate(y, 1, 1)
		b, _ := mkDate(y+1, 1, 1)
		return a, b, ok
	}
	return day{}, day{}, false
}

// dayMonth reads "3 March 2025", "March 3" and the like.
func dayMonth(t tmatch, ref day, pastOnly bool) (day, bool) {
	dd, mm, yy := t.g("dmy"), t.g("dmy_m"), t.g("dmy_y")
	if dd == "" {
		dd, mm, yy = t.g("mdy"), t.g("mdy_m"), t.g("mdy_y")
	}
	mon, ok := monthNum[strings.TrimRight(strings.ToLower(mm), ".")]
	if !ok {
		return day{}, false
	}
	n, _ := strconv.Atoi(dd)
	if yy == "" {
		return nearest(ref, mon, n, pastOnly), true
	}
	y, _ := strconv.Atoi(yy)
	return mkDate(y, mon, n)
}

// ago reads "two weeks ago", "a year and a half ago".
func ago(t tmatch, ref day) day {
	d := shift(ref, -count(t.g("ago_n")), t.g("ago_u"))
	if t.g("ago_h1") != "" || t.g("ago_h2") != "" {
		half := map[string]struct {
			n    int
			unit string
		}{"year": {6, "month"}, "month": {15, "day"}, "week": {4, "day"}, "quarter": {6, "week"}, "day": {0, "day"}}
		h := half[strings.TrimRight(strings.ToLower(t.g("ago_u")), "s")]
		d = shift(d, -h.n, h.unit)
	}
	return d
}

// firstOfMonth is the first day of a day's month.
func firstOfMonth(d day) day {
	return time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// quarterStart is the first day of a day's quarter.
func quarterStart(d day) day {
	return time.Date(d.Year(), time.Month(3*((int(d.Month())-1)/3)+1), 1, 0, 0, 0, 0, time.UTC)
}

// edge reads "the end of last year", "the beginning of the quarter".
func edge(t tmatch, ref day) (day, day, bool) {
	m, _ := tEdgeOf.FindStringMatch(t.m.String())
	if m == nil {
		return day{}, day{}, false
	}
	k := map[string]int{"the": 0, "this": 0, "last": -1, "next": 1}[strings.ToLower(m.GroupByNumber(1).String())]
	var a day
	var n int
	switch strings.ToLower(t.g("edge_u")) {
	case "year":
		a, n = time.Date(ref.Year()+k, 1, 1, 0, 0, 0, 0, time.UTC), 12
	case "month":
		a, n = shiftMonths(firstOfMonth(ref), k), 1
	default:
		a, n = shiftMonths(quarterStart(ref), 3*k), 3
	}
	b := shiftMonths(a, n)
	if strings.ToLower(t.g("edge")) == "end" {
		return b.AddDate(0, 0, -1), b, true
	}
	return a, a.AddDate(0, 0, 1), true
}

// relative reads "last week", "this quarter", "next year".
func relative(t tmatch, ref day) (day, day, bool) {
	k := map[string]int{"last": -1, "this": 0, "next": 1}[strings.ToLower(t.g("rel"))]
	switch strings.ToLower(t.g("rel_u")) {
	case "week":
		d := ref.AddDate(0, 0, -weekday(ref)+7*k)
		return d, d.AddDate(0, 0, 7), true
	case "month":
		d := shiftMonths(firstOfMonth(ref), k)
		return d, shiftMonths(d, 1), true
	case "quarter":
		d := shiftMonths(quarterStart(ref), 3*k)
		return d, shiftMonths(d, 3), true
	}
	return time.Date(ref.Year()+k, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(ref.Year()+k+1, 1, 1, 0, 0, 0, 0,
		time.UTC), true
}

// allMatches lists every match of a pattern in a text.
func allMatches(re *regexp2.Regexp, text string) []tmatch {
	var out []tmatch
	for m, _ := re.FindStringMatch(text); m != nil; m, _ = re.FindNextMatch(m) {
		out = append(out, tmatch{m})
	}
	return out
}

// search returns the first match of a pattern, or nil.
func search(re *regexp2.Regexp, text string) *tmatch {
	m, _ := re.FindStringMatch(text)
	if m == nil {
		return nil
	}
	return &tmatch{m}
}

type resolver struct {
	text  []rune
	ref   day
	spans [][2]int
	ms    []tmatch
	hit   Hit
}

// Resolve reads the valid interval stated in a text, relative to the day of the source (YYYY-MM-DD). exclude lists
// the fact's own value or object, when they are all that is known of the fact.
func Resolve(text, refDate string, exclude ...string) Hit {
	return ResolveFact(text, refDate, Statement{Objects: slices.DeleteFunc(exclude,
		func(x string) bool { return x == "" })})
}

// ResolveFact reads the valid interval that a text states for a fact. A time expression inside the fact's own value or
// object is the value, not the time the fact held, and only wording about this fact ends it.
func ResolveFact(text, refDate string, s Statement) Hit {
	if len(refDate) > 10 {
		refDate = refDate[:10]
	}
	ref, err := time.Parse("2006-01-02", refDate)
	if err != nil {
		return Hit{}
	}
	r := &resolver{text: []rune(text), ref: ref, ms: allMatches(tExpr, text)}
	low := []rune(strings.ToLower(text))
	for _, x := range s.Objects {
		if x == "" {
			continue
		}
		if i := runeIndex(low, []rune(strings.ToLower(x))); i >= 0 {
			r.spans = append(r.spans, [2]int{i, i + len([]rune(x))})
		}
	}
	for i := 0; i < len(r.ms); i++ {
		if r.step(i) {
			i++
		}
	}
	r.durations()
	if cue, over := s.Ended(text); over {
		r.ended(cue)
	}
	if r.hit.ValidFrom != "" && r.hit.ValidTo != "" && r.hit.ValidFrom >= r.hit.ValidTo {
		return Hit{}
	}
	return r.hit
}

// runeIndex finds a rune slice in another, -1 when absent.
func runeIndex(hay, needle []rune) int {
	for i := 0; i+len(needle) <= len(hay); i++ {
		if string(hay[i:i+len(needle)]) == string(needle) {
			return i
		}
	}
	return -1
}

// excluded tells whether an offset falls inside the fact's own value.
func (r *resolver) excluded(at int) bool {
	for _, s := range r.spans {
		if s[0] <= at && at < s[1] {
			return true
		}
	}
	return false
}

// step reads one time expression. It returns true when it also used the next one (a from-to range).
func (r *resolver) step(i int) bool {
	m := r.ms[i]
	if r.excluded(m.start()) {
		return false
	}
	cueM, cue, part, rel, btw, ok := r.cueOf(m)
	if !ok {
		return false
	}
	isStart, _ := tStartFull.MatchString(cue)
	isEnd, _ := tEndFull.MatchString(cue)
	start, end, ok := period(m, r.ref, strings.HasPrefix(cue, "since") || cue == "back in")
	if !ok {
		return false
	}
	if (cue == "by" || (isStart && strings.Contains(part, "end"))) && strings.Contains(part, "end") {
		start = end
	}
	if r.fromTo(i, cue, btw, start) {
		return true
	}
	if btw {
		return false
	}
	phrase := m.m.String()
	if cueM != nil {
		phrase = string(r.text[cueM.start():m.end()])
	}
	r.place(cue, part, phrase, isStart, isEnd, rel, start, end)
	return false
}

// cueOf reads the cue before an expression (since, until, from ...), whether the expression is relative and
// whether a between precedes it, ok is false when the expression gives no time.
func (r *resolver) cueOf(m tmatch) (*tmatch, string, string, bool, bool, bool) {
	before := string(r.text[:m.start()])
	rel := cmp.Or(m.g("ago_n"), m.g("rel"), m.g("word"), m.g("in_n"), m.g("bl_u")) != ""
	cueM := search(tCue, before)
	cue, part := "", ""
	if cueM != nil {
		cue, part = strings.ToLower(cueM.g("cue")), strings.ToLower(cueM.g("part"))
	}
	if m.g("in_n") != "" {
		cue = "starting"
	}
	btw := search(tBetween, before) != nil
	if cue == "" && !rel && !btw {
		return nil, "", "", false, false, false
	}
	if (m.g("m_only") != "" || m.g("y_only") != "") && (cue == "at" || cue == "on" || cue == "") {
		return nil, "", "", false, false, false
	}
	return cueM, cue, part, rel, btw, true
}

// fromTo reads "from January to March" and "between March and May" as one interval.
func (r *resolver) fromTo(i int, cue string, btw bool, start day) bool {
	if i+1 >= len(r.ms) {
		return false
	}
	m, nxt := r.ms[i], r.ms[i+1]
	gap := strings.ToLower(strings.TrimSpace(string(r.text[m.end():nxt.start()])))
	isRange := cue == "from" && (gap == "to" || gap == "until" || gap == "till" || gap == "through" || gap == "-" ||
		gap == "–")
	if !isRange && (!btw || gap != "and") {
		return false
	}
	s2, e2, ok := period(nxt, r.ref, false)
	if !ok {
		return false
	}
	to := s2
	if gap == "through" {
		to = e2
	}
	r.hit = Hit{ValidFrom: iso(start), ValidTo: iso(to), Rule: "from_to", Phrase: string(r.text[m.start():nxt.end()])}
	return true
}

// place puts one expression on the interval: an end, or a start when none is known yet.
func (r *resolver) place(cue, part, phrase string, isStart, isEnd, rel bool, start, end day) {
	if isEnd {
		r.hit.ValidTo = iso(start)
		if inclusive(cue, part) {
			r.hit.ValidTo = iso(end)
		}
		r.hit.Rule = cmp.Or(r.hit.Rule, "until")
		r.hit.Phrase = cmp.Or(r.hit.Phrase, phrase)
		return
	}
	starts := isStart || rel || cue == "on" || cue == "in" || cue == "at" || cue == "during" || cue == "back in"
	if !starts || r.hit.ValidFrom != "" {
		return
	}
	r.hit.ValidFrom = iso(start)
	switch {
	case isStart:
		r.hit.Rule = "since"
	case rel:
		r.hit.Rule = "relative"
	default:
		r.hit.Rule = "at"
	}
	r.hit.Phrase = phrase
}

// inclusive tells whether an end cue includes the period it names (through March, expires end of May).
func inclusive(cue, part string) bool {
	incl := strings.HasPrefix(cue, "through") || strings.HasPrefix(cue, "thru") ||
		strings.HasPrefix(cue, "runs through") || strings.Contains(cue, "expire") || strings.Contains(cue, "ends") ||
		strings.Contains(cue, "ending")
	return (incl || strings.Contains(part, "end")) && !strings.Contains(part, "start") &&
		!strings.Contains(part, "beginning")
}

// durations reads "has been on Scale for three months" when nothing else gave a time.
func (r *resolver) durations() {
	text := string(r.text)
	d := search(tFor, text)
	if d == nil {
		d = search(tForLast, text)
	}
	if d == nil || r.hit.ValidFrom != "" || r.hit.ValidTo != "" {
		return
	}
	r.hit.ValidFrom = iso(shift(r.ref, -count(d.g("n")), d.g("u")))
	r.hit.Rule, r.hit.Phrase = "since", d.m.String()
}

// goneSince tells whether a start is when the fact stopped: "as of May, they stopped" and "no longer since March", but
// not "on Scale since March, no longer needed".
func (r *resolver) goneSince(cue string) bool {
	if r.hit.Rule != "since" || strings.HasPrefix(cue, "was ") || strings.HasPrefix(cue, "were ") {
		return false
	}
	text, phrase := Straight(string(r.text)), Straight(r.hit.Phrase)
	low := strings.ToLower(phrase)
	return strings.HasPrefix(low, "as ") || strings.HasPrefix(low, "effective") ||
		strings.Index(text, phrase) > strings.Index(text, cue)
}

// ended ends the fact on the day of the statement, or by the stated day, for wording that says it no longer holds.
func (r *resolver) ended(cue string) {
	h := &r.hit
	h.Ended = true
	if h.ValidTo == "" {
		if h.ValidFrom != "" && (h.Rule == "relative" || h.Rule == "at" || r.goneSince(cue)) &&
			h.ValidFrom <= iso(r.ref) {
			h.ValidTo, h.ValidFrom = h.ValidFrom, ""
		} else {
			h.ValidTo = iso(r.ref)
		}
	}
	if h.Rule != "" {
		h.Rule += "+ended"
	} else {
		h.Rule = "ended"
	}
	h.Phrase = cmp.Or(h.Phrase, cue)
}

// The changes that already happened, read back from the version log. A person tries a rule on them before publishing
// it, asks why a rule did or did not start, and can start a new rule on what holds already.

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

// What a transaction changed, in the words of the rules: a fact was added, replaced, ended, disputed, corrected or
// withdrawn, or a thing was added. The rows of one transaction are read together, since one hand-over is two rows.

// Change is one change of the graph. Before and After are the ids of the facts on its two sides, or of the thing
// that was added.
type Change struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Subject  string    `json:"subject"`
	Property string    `json:"property,omitempty"`
	Before   string    `json:"before,omitempty"`
	After    string    `json:"after,omitempty"`
	Until    string    `json:"until,omitempty"`
	Due      time.Time `json:"due"`

	before, after store.Row
}

// reading works out the changes of one transaction.
type reading struct {
	k       *Knowledge
	o       Ontology
	changed []store.Changed
	lines   map[[2]string][]store.Row
	now     time.Time
	out     []Change
}

// reading starts to read what a transaction changed.
func (k *Knowledge) reading(o Ontology, changed []store.Changed) *reading {
	return &reading{k: k, o: o, changed: changed, lines: map[[2]string][]store.Row{}, now: time.Now().UTC()}
}

// believed tells whether a fact counts: stated, and not waiting, rejected or merged away.
func believed(r store.Row) bool {
	s := store.Str(r, "status")
	return r != nil && store.Str(r, "assertion_status") == "asserted" && (s == "committed" || s == "superseded")
}

// waiting tells whether a fact waits for a decision.
func waiting(r store.Row) bool {
	return r != nil && store.Str(r, "assertion_status") == "asserted" && store.Str(r, "status") == "pending"
}

// valueOfFact identifies what a fact says of its subject.
func valueOfFact(r store.Row) string {
	return cmp.Or(store.Str(r, "object_id"), store.Str(r, "value_norm"))
}

// over tells whether a time has passed.
func over(until string) bool {
	return until != "" && until <= bitemporal.Today()
}

// all reads the changes out of the rows.
func (r *reading) all(ctx context.Context) error {
	for _, c := range r.changed {
		if c.New == nil {
			continue
		}
		switch c.Kind {
		case Entities.Name:
			if (c.Old == nil || store.Str(c.Old, "status") == Waiting) && store.Str(c.New, "status") == "active" {
				r.add(flow.EntityAdded, c.New, nil, c.New, store.Str(c.New, "valid_from"))
			}
		case Assertions.Name:
			if err := r.fact(ctx, c.Old, c.New); err != nil {
				return err
			}
		}
	}
	return nil
}

// add records a change. One that starts in the future is due then.
func (r *reading) add(kind string, of, before, after store.Row, from string) {
	c := Change{ID: textutil.NewID("chg"), Kind: kind, Subject: store.Str(of, "subject_id"),
		Property: store.Str(of, "property_id"), Before: store.Str(before, "id"), After: store.Str(after, "id"),
		Due: r.now, before: before, after: after}
	if kind == flow.EntityAdded {
		c.Subject = store.Str(of, "id")
	}
	if kind == flow.Ended {
		c.Until = store.Str(before, "valid_to")
	}
	if t, ok := momentOf(from); ok && t.After(c.Due) {
		c.Due = t
	}
	r.out = append(r.out, c)
}

// fact works out what one row of a fact means.
func (r *reading) fact(ctx context.Context, was, is store.Row) error {
	switch {
	case waiting(is) && !waiting(was):
		return r.disputed(ctx, is)
	case believed(is) && !believed(was):
		return r.appeared(ctx, is)
	case believed(is) && was["subject_id"] != is["subject_id"]:
		return r.taken(ctx, is)
	case believed(is):
		return r.ended(ctx, was, is)
	case believed(was):
		if st := store.Str(is, "status"); (st == "rejected" || st == "retracted") && r.correction(is) == nil {
			r.add(flow.Withdrawn, is, is, nil, "")
		}
	}
	return nil
}

// line lists the believed facts of a subject and property.
func (r *reading) line(ctx context.Context, of store.Row) ([]store.Row, error) {
	key := [2]string{store.Str(of, "subject_id"), store.Str(of, "property_id")}
	if got, ok := r.lines[key]; ok {
		return got, nil
	}
	rows, err := r.k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", key[0]), expr.Eq("property_id", key[1])))
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(x store.Row) bool { return !believed(x) })
	r.lines[key] = rows
	return rows, nil
}

// single tells whether a fact is of a property that has one value at a time.
func (r *reading) single(of store.Row) bool {
	p, ok := r.o.Property(store.Str(of, "property_id"))
	return ok && p.Cardinality == "one"
}

// disputed reports a statement that waits because another value holds.
func (r *reading) disputed(ctx context.Context, is store.Row) error {
	if !r.single(is) {
		return nil
	}
	x, err := r.rival(ctx, is)
	if err == nil && x != nil {
		r.add(flow.Disputed, is, x, is, "")
	}
	return err
}

// clash tells whether two facts say different things of the same time.
func clash(a, b store.Row) bool {
	return valueOfFact(a) != valueOfFact(b) && bitemporal.Overlaps(store.Str(a, "valid_from"), store.Str(a, "valid_to"),
		store.Str(b, "valid_from"), store.Str(b, "valid_to"))
}

// rival finds a believed fact that says something else.
func (r *reading) rival(ctx context.Context, is store.Row) (store.Row, error) {
	rows, err := r.line(ctx, is)
	i := slices.IndexFunc(rows, func(x store.Row) bool { return clash(x, is) })
	if err != nil || i < 0 {
		return nil, err
	}
	return rows[i], nil
}

// taken reports a fact that came to another thing, as when two things turn out to be one. It is new there, unless the
// thing has another value already. Then the two disagree.
func (r *reading) taken(ctx context.Context, is store.Row) error {
	if over(store.Str(is, "valid_to")) {
		return nil
	}
	if r.single(is) {
		x, err := r.rival(ctx, is)
		if err != nil {
			return err
		}
		if x != nil {
			r.add(flow.Disputed, is, x, is, "")
			return nil
		}
	}
	return r.appeared(ctx, is)
}

// appeared reports a fact that is believed from now on. A fact that was over before it was saved changes nothing
// about how things are, so no rule starts from it.
func (r *reading) appeared(ctx context.Context, is store.Row) error {
	from, until := store.Str(is, "valid_from"), store.Str(is, "valid_to")
	if over(until) {
		return nil
	}
	if wrong := r.corrected(is); wrong != nil {
		r.add(flow.Corrected, is, wrong, is, "")
		return nil
	}
	rows, err := r.line(ctx, is)
	if err != nil {
		return err
	}
	kind, before := flow.Added, store.Row(nil)
	followed := false
	for _, x := range rows {
		if !r.single(is) || x["id"] == is["id"] {
			continue
		}
		if from != "" && store.Str(x, "valid_to") == from && valueOfFact(x) != valueOfFact(is) {
			kind, before = flow.Replaced, x
		}
		followed = followed || until != "" && store.Str(x, "valid_from") == until
	}
	r.add(kind, is, before, is, from)
	if until != "" && !followed {
		r.add(flow.Ended, is, is, nil, until)
	}
	return nil
}

// ended reports a fact that got an end with nothing in its place.
func (r *reading) ended(ctx context.Context, was, is store.Row) error {
	until := store.Str(is, "valid_to")
	if until == "" || until == store.Str(was, "valid_to") {
		return nil
	}
	if r.single(is) {
		rows, err := r.line(ctx, is)
		if err != nil {
			return err
		}
		for _, x := range rows {
			if x["id"] != is["id"] && store.Str(x, "valid_from") == until {
				return nil
			}
		}
	}
	r.add(flow.Ended, is, is, nil, until)
	return nil
}

// corrected finds the fact that a person took back in the same transaction to put this one in its place.
func (r *reading) corrected(is store.Row) store.Row {
	if store.Str(is, "origin") != "human" {
		return nil
	}
	for _, c := range r.changed {
		if c.Kind == Assertions.Name && c.Old != nil && c.New != nil && store.Str(c.New, "status") == "rejected" &&
			store.Str(c.Old, "status") != "rejected" && c.New["subject_id"] == is["subject_id"] {
			return c.New
		}
	}
	return nil
}

// correction finds the fact that a person put in the place of one taken back in the same transaction.
func (r *reading) correction(was store.Row) store.Row {
	for _, c := range r.changed {
		if c.Kind == Assertions.Name && c.Old == nil && believed(c.New) && store.Str(c.New, "origin") == "human" &&
			c.New["subject_id"] == was["subject_id"] {
			return c.New
		}
	}
	return nil
}

// momentOf reads a valid time as an instant. A day begins at midnight UTC.
func momentOf(v string) (time.Time, bool) {
	for _, form := range []string{"2006-01-02", time.RFC3339Nano, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(form, v); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// stamped writes a valid time as rules read it, nil when there is none.
func stamped(v string) any {
	if t, ok := momentOf(v); ok {
		return t.Format(time.RFC3339)
	}
	return nil
}

// Stands tells whether a change is still how things are. A rule that waited asks before it goes on.
func (k *Knowledge) Stands(ctx context.Context, c Change) (bool, error) {
	if c.Kind == flow.EntityAdded {
		e, err := k.get(ctx, Entities, c.Subject)
		return err == nil && e != nil && store.Str(e, "status") == "active", err
	}
	before, err := k.factNow(ctx, c.Before)
	if err != nil {
		return false, err
	}
	after, err := k.factNow(ctx, c.After)
	if err != nil {
		return false, err
	}
	return stands(c, before, after), nil
}

// stands compares a change with its two facts as they are now.
func stands(c Change, before, after store.Row) bool {
	differs := c.Kind == flow.Corrected || unlike(before, after)
	switch c.Kind {
	case flow.Withdrawn:
		return before != nil && !believed(before)
	case flow.Ended:
		return believed(before) && store.Str(before, "valid_to") == c.Until
	case flow.Disputed:
		return believed(before) && differs && (waiting(after) || believed(after) && clash(before, after))
	}
	return differs && believed(after) && !over(store.Str(after, "valid_to"))
}

// unlike tells whether two facts say different things, or one of them is gone.
func unlike(a, b store.Row) bool {
	return a == nil || b == nil || valueOfFact(a) != valueOfFact(b)
}

// factNow reads a fact, following what it was merged into.
func (k *Knowledge) factNow(ctx context.Context, id string) (store.Row, error) {
	for range 10 {
		if id == "" {
			return nil, nil
		}
		r, err := k.get(ctx, Assertions, id)
		if err != nil || r == nil || store.Str(r, "status") != "merged" {
			return r, err
		}
		id = store.Str(r, "merged_into")
	}
	return nil, nil
}
