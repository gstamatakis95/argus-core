// Contradiction handling for any fact. Population retires the old value of a single-valued property when a newer one
// arrives. This pass covers what that leaves current although the sources say it has ended: a statement both asserted
// and denied (the later one wins), a single-valued property left with two dated values (an entity merge can do that),
// and a many-valued property whose newer fact's wording says it replaces an older one. Nothing is deleted: the retired
// fact gets valid_to and the status superseded, and a fact_links row records which fact ended it and why. A fact a
// person confirmed is never retired by the agent, and a pair that cannot be ordered in time opens a contradiction
// review item instead.

package knowledge

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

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
			names = []string{loose.Show(a["value"]), store.Str(a, "value_norm")}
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
		"ended_at": loose.NilIfBlank(when), "status": "applied", "author_kind": kind, "author": author})
	return err
}

// ask opens a contradiction review item that proposes the change.
func (c *contradictions) ask(ctx context.Context, newF, oldF store.Row, reason, detail string, conf float64,
	why string) error {
	_, err := c.k.review.AddItem(ctx, Item{Kind: "contradiction", TargetID: store.Str(oldF, "id"), Status: "open",
		Confidence: conf, Priority: 0.7, Payload: map[string]any{"pair": []any{store.Str(newF, "id"),
			store.Str(oldF, "id")}, "reason": reason, "detail": detail, "note": why,
			"valid_to": loose.NilIfBlank(store.Str(newF, "valid_from")), "available": true}})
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
