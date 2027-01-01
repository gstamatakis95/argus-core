// Entity resolution that uses more than the name. The pass runs over the whole knowledge base and weighs, for a pair of
// entities, an identifying key, the names (company suffixes dropped, acronyms, initials, close spellings), shared
// neighbours and shared company in documents, against vetoes. A pair with an equal key, or a strong name and strong
// shared context, is merged and can be undone. A weaker pair becomes a duplicate review item carrying the evidence.
// Entities a person confirmed are never merged away.

package knowledge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

var suffixes = map[string]bool{"inc": true, "incorporated": true, "corp": true, "corporation": true, "co": true,
	"company": true, "ltd": true, "limited": true, "llc": true, "plc": true, "gmbh": true, "ag": true, "sa": true,
	"bv": true, "group": true, "holdings": true, "the": true}

// numberRe finds the numbers in a name: digits anywhere, and Roman numerals at its end, as in Artemis II. The numerals
// go up to 39, since a single C, D, L or M is an initial more often than a number. It also finds the plus or # that a
// word ends with, as in Disney+.
var numberRe = regexp.MustCompile(`\d+|\b[+#]+\B|\s(?:X{1,3}(?:IX|IV|V?I{0,3})|IX|IV|VI{0,3}|I{1,3})$`)

// SameNumbers tells whether two names have the same numbers and signs in them. Artemis II and Artemis III are alike and
// are still two missions.
func SameNumbers(a, b string) bool {
	return slices.Equal(numberRe.FindAllString(a, -1), numberRe.FindAllString(b, -1))
}

// ResParams tune the resolver.
type ResParams struct {
	MergeName    float64 `json:"merge_name"`
	MergeContext float64 `json:"merge_context"`
	Suggest      float64 `json:"suggest"`
	MaxBlock     int     `json:"max_block"`
	AutoMerge    bool    `json:"-"`
}

// defaultResParams are the thresholds the resolver was tuned with.
func defaultResParams() ResParams {
	return ResParams{MergeName: 0.85, MergeContext: 0.5, Suggest: 0.55, MaxBlock: 40, AutoMerge: true}
}

// core is a name without company suffixes (the name itself when nothing else is left).
func core(name string) []string {
	var out []string
	for _, t := range textutil.NameWords(name) {
		if !suffixes[t] {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return textutil.NameWords(name)
	}
	return out
}

// nameEvidence says how strongly two names point at one thing, and why. It is symmetric. A close spelling says nothing
// when it is the numbers that differ.
func nameEvidence(a, b string) (float64, string) {
	ta, tb := core(a), core(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0, ""
	}
	if slices.Equal(ta, tb) {
		return 0.97, "same name apart from a company suffix or punctuation"
	}
	short, long := ta, tb
	if len(ta) > len(tb) {
		short, long = tb, ta
	}
	if s, why := shapeEvidence(short, long); why != "" {
		return s, why
	}
	if r := textutil.Similarity(strings.Join(ta, " "), strings.Join(tb, " ")); r >= 0.8 && SameNumbers(a, b) {
		return basic.Round(r, 2), "close spelling"
	}
	return 0, ""
}

// Alike says from 0 to 1 how much two names look like names of one thing. With other numbers in them they do not.
func Alike(a, b string) float64 {
	if !SameNumbers(a, b) {
		return 0
	}
	evidence, _ := nameEvidence(a, b)
	return max(evidence, textutil.Similarity(textutil.NormName(a), textutil.NormName(b)))
}

// shapeEvidence is the evidence of the shorter name's words against the longer's: an acronym, an initial, or one
// name inside the other.
func shapeEvidence(short, long []string) (float64, string) {
	if len(short) == 1 && len(long) >= 2 && utf8.RuneCountInString(short[0]) >= 2 && short[0] == initials(long) {
		return 0.85, "acronym"
	}
	if len(short) == len(long) && len(short) >= 2 && short[len(short)-1] == long[len(long)-1] &&
		initialsMatch(short, long) {
		return 0.85, "initial"
	}
	if len(short) < len(long) && (slices.Equal(long[:len(short)], short) || slices.Equal(long[len(long)-len(short):],
		short)) && utf8.RuneCountInString(strings.Join(short, "")) >= 4 {
		return 0.8, "one name contains the other"
	}
	if leavesOut(short, long) {
		return 0.8, "same first and last word, and one leaves out a word between them"
	}
	return 0, ""
}

// leavesOut tells whether two names of several words start and end alike, and the shorter one only lacks one or two
// words between: "Christina Koch" and "Christina Hammock Koch".
func leavesOut(short, long []string) bool {
	if n := len(long) - len(short); len(short) < 2 || n < 1 || n > 2 || short[0] != long[0] ||
		short[len(short)-1] != long[len(long)-1] {
		return false
	}
	at := 0
	for _, w := range long {
		if at < len(short) && w == short[at] {
			at++
		}
	}
	return at == len(short)
}

// initials joins the first letters of words.
func initials(ws []string) string {
	var b strings.Builder
	for _, w := range ws {
		r, _ := utf8.DecodeRuneInString(w)
		b.WriteRune(r)
	}
	return b.String()
}

// initialsMatch tells whether two word lists agree word by word, an initial standing for a word.
func initialsMatch(a, b []string) bool {
	for i := range a {
		x, y := a[i], b[i]
		if x != y && (utf8.RuneCountInString(x) != 1 || !strings.HasPrefix(y, x)) &&
			(utf8.RuneCountInString(y) != 1 || !strings.HasPrefix(x, y)) {
			return false
		}
	}
	return true
}

type neighbour struct {
	prop, dir, val string
}

// Resolver finds and acts on duplicate entities.
type Resolver struct {
	floor   float64 // the lowest score that Wider asked for, 0 for none
	k       *Knowledge
	p       ResParams
	o       Ontology
	ents    map[string]store.Row
	order   []string
	neigh   map[string]map[neighbour]bool
	single  map[string]map[string]map[string]bool
	keyval  map[string]map[string]bool
	freq    map[neighbour]int
	company map[string]*counter
	popular map[string]int
	cannot  map[[2]string]bool
}

// NewResolver makes a resolver with the given thresholds.
func (k *Knowledge) NewResolver(p ResParams) *Resolver {
	return &Resolver{k: k, p: p}
}

// counter counts keys and remembers the order they were first seen.
type counter struct {
	n     map[string]int
	order []string
}

// add counts one more of a key.
func (c *counter) add(key string) {
	if c.n == nil {
		c.n = map[string]int{}
	}
	if _, ok := c.n[key]; !ok {
		c.order = append(c.order, key)
	}
	c.n[key]++
}

// load reads what is known about each active entity.
func (r *Resolver) load(ctx context.Context) error {
	var err error
	if r.o, err = r.k.onto(ctx); err != nil {
		return err
	}
	ents, err := r.k.rows(ctx, Entities, expr.Eq("status", "active"))
	if err != nil {
		return err
	}
	r.ents, r.order = map[string]store.Row{}, nil
	for _, e := range ents {
		r.ents[store.Str(e, "id")] = e
		r.order = append(r.order, store.Str(e, "id"))
	}
	if err := r.loadFacts(ctx); err != nil {
		return err
	}
	if err := r.loadCompany(ctx); err != nil {
		return err
	}
	apart, err := r.k.KeptApart(ctx)
	if err != nil {
		return err
	}
	now, err := r.k.targets(ctx)
	if err != nil {
		return err
	}
	r.cannot = map[[2]string]bool{}
	for p := range apart {
		r.cannot[[2]string{p[0], now(p[1])}] = true
	}
	return nil
}

// loadFacts indexes the current asserted facts: neighbours, values of single-valued properties and key values.
func (r *Resolver) loadFacts(ctx context.Context) error {
	r.neigh, r.single, r.keyval, r.freq = map[string]map[neighbour]bool{}, map[string]map[string]map[string]bool{},
		map[string]map[string]bool{}, map[neighbour]int{}
	keyOf := map[string]string{}
	facts, err := r.k.rows(ctx, Assertions, expr.Eq("status", "committed"))
	if err != nil {
		return err
	}
	for _, a := range facts {
		p, ok := r.o.Property(store.Str(a, "property_id"))
		s := store.Str(a, "subject_id")
		if store.Str(a, "assertion_status") != "asserted" || store.Str(a, "valid_to") != "" || !ok || r.ents[s] == nil {
			continue
		}
		val := factValue(a)
		addTo(r.neigh, s, neighbour{p.ID, ">", val})
		if o := store.Str(a, "object_id"); o != "" && r.ents[o] != nil {
			addTo(r.neigh, o, neighbour{p.ID, "<", s})
		}
		if p.Cardinality == "one" {
			addValue(r.single, s, p.ID, val)
		}
		cls := store.Str(r.ents[s], "class_id")
		if _, ok := keyOf[cls]; !ok {
			keyOf[cls] = r.key(cls)
		}
		if keyOf[cls] == p.ID {
			addTo(r.keyval, s, val)
		}
	}
	for _, ns := range r.neigh {
		for n := range ns {
			r.freq[n]++
		}
	}
	return nil
}

// addTo adds one thing to the set of an entity.
func addTo[T comparable](m map[string]map[T]bool, id string, x T) {
	if m[id] == nil {
		m[id] = map[T]bool{}
	}
	m[id][x] = true
}

// addValue records one value of a single-valued property.
func addValue(m map[string]map[string]map[string]bool, id, prop, val string) {
	if m[id] == nil {
		m[id] = map[string]map[string]bool{}
	}
	if m[id][prop] == nil {
		m[id][prop] = map[string]bool{}
	}
	m[id][prop][val] = true
}

// loadCompany counts, for each entity, the other entities mentioned in the same documents.
func (r *Resolver) loadCompany(ctx context.Context) error {
	mentions, err := r.k.rows(ctx, Mentions, nil)
	if err != nil {
		return err
	}
	docs := map[string][]string{}
	var docOrder []string
	inDoc := map[[2]string]bool{}
	for _, m := range mentions {
		eid, did := store.Str(m, "entity_id"), store.Str(m, "doc_id")
		if r.ents[eid] == nil || inDoc[[2]string{did, eid}] {
			continue
		}
		if _, ok := docs[did]; !ok {
			docOrder = append(docOrder, did)
		}
		inDoc[[2]string{did, eid}] = true
		docs[did] = append(docs[did], eid)
	}
	r.company, r.popular = map[string]*counter{}, map[string]int{}
	for _, did := range docOrder {
		ids := docs[did]
		if len(ids) > 60 {
			continue
		}
		for _, i := range ids {
			for _, j := range ids {
				if i != j {
					if r.company[i] == nil {
						r.company[i] = &counter{}
					}
					r.company[i].add(j)
				}
			}
		}
	}
	for _, c := range r.company {
		for j := range c.n {
			r.popular[j]++
		}
	}
	return nil
}

// key is the identifying property of a class or its nearest ancestor that has one.
func (r *Resolver) key(cid string) string {
	for _, c := range append([]string{cid}, r.o.Ancestors(cid)...) {
		if cl, ok := r.o.Class(c); ok && cl.Key != "" {
			return cl.Key
		}
	}
	return ""
}

// pairKey is an unordered pair.
func pairKey(a, b string) [2]string {
	if a > b {
		a, b = b, a
	}
	return [2]string{a, b}
}

// Candidate is the evidence for one pair of entities.
type Candidate struct {
	A             string   `json:"a"`
	B             string   `json:"b"`
	Score         float64  `json:"score"`
	Name          float64  `json:"name"`
	NameReason    string   `json:"name_reason"`
	Context       float64  `json:"context"`
	KeyEqual      bool     `json:"key_equal"`
	Vetoes        []string `json:"vetoes"`
	SharedFacts   []string `json:"shared_facts"`
	SharedCompany []string `json:"shared_company"`
	Decision      string   `json:"decision,omitempty"`
}

// score weighs one pair, or returns nil when it is ruled out.
func (r *Resolver) score(a, b store.Row) *Candidate {
	aid, bid := store.Str(a, "id"), store.Str(b, "id")
	ca, cb := store.Str(a, "class_id"), store.Str(b, "class_id")
	if aid == bid || (!r.o.IsA(ca, cb) && !r.o.IsA(cb, ca)) || r.forbidden(a, b) {
		return nil
	}
	ka, kb := r.keyval[aid], r.keyval[bid]
	keyEqual := basic.Overlap(ka, kb)
	vetoes := r.vetoes(a, b, ka, kb, keyEqual)
	name, why := 0.0, ""
	for _, x := range namesOf(a) {
		for _, y := range namesOf(b) {
			if s, w := nameEvidence(x, y); s > name {
				name, why = s, w
			}
		}
	}
	if !keyEqual && name == 0 {
		return nil
	}
	shared, nscore := r.shared(aid, bid)
	friends, cscore := r.friends(aid, bid)
	ctxScore := basic.Round(math.Min(1, nscore/2+cscore/4), 3)
	total := 0.97
	if !keyEqual {
		total = basic.Round(0.6*name+0.4*ctxScore, 3)
	}
	c := &Candidate{A: aid, B: bid, Score: total, Name: name, NameReason: why, Context: ctxScore, KeyEqual: keyEqual,
		Vetoes: vetoes, SharedFacts: []string{}, SharedCompany: []string{}}
	for _, n := range shared[:min(5, len(shared))] {
		c.SharedFacts = append(c.SharedFacts, r.say(n))
	}
	for _, j := range friends[:min(5, len(friends))] {
		c.SharedCompany = append(c.SharedCompany, store.Str(r.ents[j], "name"))
	}
	return c
}

// forbidden tells whether a person said the two are not one thing.
func (r *Resolver) forbidden(a, b store.Row) bool {
	for _, pr := range [][2]store.Row{{a, b}, {b, a}} {
		for _, n := range namesOf(pr[0]) {
			if r.cannot[[2]string{textutil.EntityKey(n), store.Str(pr[1], "id")}] {
				return true
			}
		}
	}
	return false
}

// vetoes lists what speaks against a pair.
func (r *Resolver) vetoes(a, b store.Row, ka, kb map[string]bool, keyEqual bool) []string {
	vetoes := []string{}
	aid, bid := store.Str(a, "id"), store.Str(b, "id")
	if len(ka) > 0 && len(kb) > 0 && !keyEqual {
		vetoes = append(vetoes, "different values of the identifying property")
	}
	var clash []string
	for p, va := range r.single[aid] {
		if vb := r.single[bid][p]; len(vb) > 0 && !basic.Overlap(va, vb) {
			pr, _ := r.o.Property(p)
			clash = append(clash, pr.Label)
		}
	}
	if len(clash) > 0 {
		sort.Strings(clash)
		vetoes = append(vetoes, "different values of "+strings.Join(clash[:min(3, len(clash))], ", "))
	}
	if !keyEqual && !SameNumbers(store.Str(a, "name"), store.Str(b, "name")) {
		vetoes = append(vetoes, "different numbers in the names")
	}
	if r.linked(aid, bid) || r.linked(bid, aid) {
		vetoes = append(vetoes, "a fact links the two to each other")
	}
	return vetoes
}

// linked tells whether another entity is among the neighbours of one.
func (r *Resolver) linked(id, other string) bool {
	for n := range r.neigh[id] {
		if n.val == other {
			return true
		}
	}
	return false
}

// shared lists the neighbours two entities share, rarest first, and their weight.
func (r *Resolver) shared(aid, bid string) ([]neighbour, float64) {
	var out []neighbour
	for n := range r.neigh[aid] {
		if r.neigh[bid][n] {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if r.freq[out[i]] != r.freq[out[j]] {
			return r.freq[out[i]] < r.freq[out[j]]
		}
		return out[i].prop+out[i].dir+out[i].val < out[j].prop+out[j].dir+out[j].val
	})
	s := 0.0
	for _, n := range out {
		s += 1 / math.Log2(1+float64(r.freq[n]))
	}
	return out, s
}

// friends lists the entities both are mentioned with, least popular first, and their weight.
func (r *Resolver) friends(aid, bid string) ([]string, float64) {
	ca, cb := r.company[aid], r.company[bid]
	var out []string
	if ca == nil || cb == nil {
		return out, 0
	}
	s := 0.0
	for _, j := range ca.order {
		if _, ok := cb.n[j]; ok && j != aid && j != bid {
			out = append(out, j)
			s += 1 / math.Log2(2+float64(r.popular[j]))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return r.popular[out[i]] < r.popular[out[j]] })
	return out, s
}

// say words a shared neighbour.
func (r *Resolver) say(n neighbour) string {
	p, _ := r.o.Property(n.prop)
	other := n.val
	if e := r.ents[n.val]; e != nil {
		other = store.Str(e, "name")
	}
	if n.dir == ">" {
		return p.Label + " " + other
	}
	return other + " " + p.Label
}

// Candidates scores every pair that shares a blocking token, best first.
func (r *Resolver) Candidates(ctx context.Context) ([]*Candidate, error) {
	if err := r.load(ctx); err != nil {
		return nil, err
	}
	block := map[string][]string{}
	var tokOrder []string
	for _, id := range r.order {
		for _, t := range r.blockTokens(r.ents[id]) {
			if _, ok := block[t]; !ok {
				tokOrder = append(tokOrder, t)
			}
			block[t] = append(block[t], id)
		}
	}
	seen := map[[2]string]bool{}
	var out []*Candidate
	for _, tok := range tokOrder {
		ids := block[tok]
		if len(ids) <= r.p.MaxBlock || strings.HasPrefix(tok, "key:") {
			out = r.scoreBlock(ids, seen, out)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].A != out[j].A {
			return out[i].A < out[j].A
		}
		return out[i].B < out[j].B
	})
	return out, nil
}

// scoreBlock scores the pairs of one block not seen yet and adds those worth a look.
func (r *Resolver) scoreBlock(ids []string, seen map[[2]string]bool, out []*Candidate) []*Candidate {
	for i, x := range ids {
		for _, y := range ids[i+1:] {
			if seen[pairKey(x, y)] {
				continue
			}
			seen[pairKey(x, y)] = true
			if ev := r.score(r.ents[x], r.ents[y]); ev != nil && (ev.Score >= r.least() || ev.KeyEqual) {
				out = append(out, ev)
			}
		}
	}
	return out
}

// least is the lowest score of a pair that is listed.
func (r *Resolver) least() float64 {
	if r.floor > 0 {
		return min(r.floor, r.p.Suggest)
	}
	return r.p.Suggest
}

// blockTokens are the tokens an entity is blocked under: its name words, its acronym and its key values.
func (r *Resolver) blockTokens(e store.Row) []string {
	toks := map[string]bool{}
	for _, n := range namesOf(e) {
		c := core(n)
		for _, t := range c {
			if utf8.RuneCountInString(t) >= 3 {
				toks[t] = true
			}
		}
		if len(c) >= 2 {
			toks[initials(c)] = true
		}
	}
	for v := range r.keyval[store.Str(e, "id")] {
		toks["key:"+v] = true
	}
	return basic.SortedKeys(toks)
}

// Wider lists the candidates of a matcher, and below them the pairs that it leaves apart, down to a score. A matcher
// that cannot tell about those lists its candidates.
func Wider(ctx context.Context, m Matcher, from float64) ([]*Candidate, error) {
	if r, ok := m.(*Resolver); ok && from > 0 {
		r.floor = from
	}
	return m.Candidates(ctx)
}

// Decision says what to do with a scored pair: merge, suggest or skip. A pair that only Wider lists is apart.
func (r *Resolver) Decision(ev *Candidate) string {
	if ev.Score < r.p.Suggest && !ev.KeyEqual {
		return "apart"
	}
	a, b := r.ents[ev.A], r.ents[ev.B]
	strong := ev.KeyEqual || (ev.Name >= r.p.MergeName && ev.Context >= r.p.MergeContext)
	if len(ev.Vetoes) > 0 {
		if ev.KeyEqual || (ev.Name >= 0.9 && ev.Context >= r.p.MergeContext) {
			return "suggest"
		}
		return "skip"
	}
	if strong && r.p.AutoMerge && (!store.Bool(a, "locked") || !store.Bool(b, "locked")) {
		return "merge"
	}
	return "suggest"
}

// Run merges the strong pairs and suggests the rest. It returns what it did.
func (r *Resolver) Run(ctx context.Context, author string) (map[string]int, error) {
	if author == "" {
		author = "resolution"
	}
	return r.k.resolve(ctx, r, author)
}

// targets returns a function from an entity's id to the id of the entity it was merged into, or its own.
func (k *Knowledge) targets(ctx context.Context) (func(string) string, error) {
	rows, err := k.rows(ctx, Entities, expr.Eq("status", "merged"))
	return followed(rows), err
}

// settledPairs returns the pairs already asked about and the pairs a person took apart. An entity that was merged
// stands for the one it was merged into.
func (k *Knowledge) settledPairs(ctx context.Context) (map[[2]string]bool, map[[2]string]bool, error) {
	now, err := k.targets(ctx)
	if err != nil {
		return nil, nil, err
	}
	items, err := k.review.Items(ctx, "duplicate")
	if err != nil {
		return nil, nil, err
	}
	known := map[[2]string]bool{}
	for _, it := range items {
		if p := store.Strings(it.Payload, "pair"); len(p) == 2 {
			known[pairKey(now(p[0]), now(p[1]))] = true
		}
	}
	merges, err := k.rows(ctx, EntityMerges, expr.Eq("status", "undone"))
	if err != nil {
		return nil, nil, err
	}
	undone := map[[2]string]bool{}
	for _, m := range merges {
		undone[pairKey(now(store.Str(m, "source_id")), now(store.Str(m, "target_id")))] = true
	}
	return known, undone, nil
}

// suggestPair opens a duplicate review item for a pair.
func (k *Knowledge) suggestPair(ctx context.Context, ev *Candidate, ents map[string]store.Row) error {
	p := pairKey(ev.A, ev.B)
	_, err := k.review.AddItem(ctx, Item{Kind: "duplicate", TargetID: ev.A, Status: "open", Confidence: ev.Score,
		Priority: basic.Round(0.4+ev.Score/2, 3), Payload: map[string]any{"pair": []any{p[0], p[1]},
			"names":    []any{store.Str(ents[ev.A], "name"), store.Str(ents[ev.B], "name")},
			"evidence": toJSONMap(ev)}})
	return err
}

// Direction picks (source, target): keep the one a person touched, then the one more is known about, then the
// longer name. Of two entities that are not both active the second is kept.
func (r *Resolver) Direction(ctx context.Context, a, b store.Row) (store.Row, store.Row, error) {
	if r.ents == nil {
		if err := r.load(ctx); err != nil {
			return nil, nil, err
		}
	}
	_, okA := r.ents[store.Str(a, "id")]
	_, okB := r.ents[store.Str(b, "id")]
	if !okA || !okB || r.rankLess(a, b) {
		return a, b, nil
	}
	return b, a, nil
}

// rankLess compares two entities by how much should be kept of them.
func (r *Resolver) rankLess(a, b store.Row) bool {
	if la, lb := store.Bool(a, "locked"), store.Bool(b, "locked"); la != lb {
		return !la
	}
	if na, nb := len(r.neigh[store.Str(a, "id")]), len(r.neigh[store.Str(b, "id")]); na != nb {
		return na < nb
	}
	if na, nb := utf8.RuneCountInString(store.Str(a, "name")), utf8.RuneCountInString(store.Str(b, "name")); na != nb {
		return na < nb
	}
	return store.Str(a, "created_at") < store.Str(b, "created_at")
}

// factValue is what a fact points at: its object, its normalised value or its value.
func factValue(a store.Row) string {
	if o := store.Str(a, "object_id"); o != "" {
		return o
	}
	if v := store.Str(a, "value_norm"); v != "" {
		return v
	}
	return basic.Show(a["value"])
}

// Matching inside the save. The published rules are kept next to the facts. Every transaction that changes the graph
// is matched against them before it commits, and what it matched is written with it: no change is missed, and none
// that was undone is reported. Each save reads the number of the current set, so a rule counts from the next save on.

// ruleSets and ruleMatches are not among Tables: rules belong to a namespace and not to what it knows, so a clone of
// a namespace starts without any.
var (
	ruleSets = &store.Table{Name: "rule_sets", Unversioned: true, Columns: store.Cols("id", store.Text,
		"revision", store.Integer, "defs", store.JSON)}
	ruleMatches = &store.Table{Name: "rule_matches", Unversioned: true, IDPrefix: "mat", Columns: store.Cols(
		"id", store.Text, "rule_id", store.Text, "rule_version", store.Integer, "change", store.JSON,
		"fault", store.Text, "due", store.Stamp, "created_at", store.Stamp)}
)

// RuleTables lists the tables of the rules, which are never cloned, and erased with a namespace.
func RuleTables() []*store.Table {
	return []*store.Table{ruleSets, ruleMatches}
}

// The rows of a rule set: its number, which every save reads, the rules, and the names they use.
const (
	setNumber = "number"
	setRules  = "rules"
	setNames  = "names"
	// setSince is the bookmark of the log at the last publishing: every save after it was matched against the set.
	setSince = "since"
)

// beforeAll is a bookmark of an empty log.
const beforeAll = "1970-01-01T00:00:00.000000+00:00"

// Match is a rule that a change started, as it was written with the change.
type Match struct {
	ID      string
	Rule    string
	Version int
	Change  Change
	Data    map[string]any
	Due     time.Time
	Holds   bool
}

// kept is what a match keeps of the change.
type kept struct {
	Change Change         `json:"change"`
	Data   map[string]any `json:"data"`
	// Holds is set when the change is not new: it held already when a rule was published.
	Holds bool `json:"holds,omitempty"`
}

// setCache holds the rules of each scope at their last known number.
type setCache struct {
	mu   sync.Mutex
	sets map[scope.Scope]numbered
}

// numbered is a set with its number and the names it uses.
type numbered struct {
	n     int64
	defs  []flow.Def
	names map[string]string
}

// PublishRules makes a set of rules the one every later save is matched against. It waits for the saves under way,
// which are matched against the set before, so that each save is either over when this returns and found by StartNow,
// or matched against the new set. Do not call it inside a transaction of the knowledge store. One of another store is
// fine.
func (k *Knowledge) PublishRules(ctx context.Context, defs []flow.Def) error {
	return k.st.Settled(ctx, func(ctx context.Context) error {
		got, err := k.st.Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "max", Col: "tx_from"},
			store.Agg{Fn: "max", Col: "tx_to"})
		if err != nil {
			return err
		}
		since := beforeAll
		for _, v := range got {
			at, _ := v.(string)
			since = max(since, at)
		}
		if err := k.putSet(ctx, setSince, since); err != nil {
			return err
		}
		return k.putSet(ctx, setRules, defs)
	})
}

// putSet writes a row of the set and moves the number on. The first number is the time, so that a namespace that was
// erased and made again never takes the rules that a process still holds for those of now.
func (k *Knowledge) putSet(ctx context.Context, id string, v any) error {
	n, err := k.ruleNumber(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		n = time.Now().UnixMicro()
	}
	for id, r := range map[string]store.Row{id: {"revision": n + 1, "defs": v},
		setNumber: {"revision": n + 1, "defs": nil}} {
		done, err := k.st.Update(ctx, ruleSets, expr.Eq("id", id), "", r)
		if err != nil {
			return err
		}
		if done == 0 {
			r["id"] = id
			if _, err := k.st.Insert(ctx, ruleSets, r); err != nil {
				return err
			}
		}
	}
	return nil
}

// ruleNumber is the number of the current set, 0 when none was published.
func (k *Knowledge) ruleNumber(ctx context.Context) (int64, error) {
	rows, err := k.st.Rows(ctx, ruleSets, store.Query{Where: expr.Eq("id", setNumber)})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return store.Int(rows[0], "revision"), nil
}

// published is the current set, empty when there is none.
func (k *Knowledge) published(ctx context.Context) (numbered, error) {
	n, err := k.ruleNumber(ctx)
	if err != nil || n == 0 {
		return numbered{}, err
	}
	c := k.st.Shared("rules", func() any { return &setCache{sets: map[scope.Scope]numbered{}} }).(*setCache)
	c.mu.Lock()
	have := c.sets[k.st.Scope()]
	c.mu.Unlock()
	if have.n == n {
		return have, nil
	}
	have = numbered{n: n}
	rows, err := k.st.Rows(ctx, ruleSets, store.Query{Where: expr.Eq("id", setRules)})
	if err != nil {
		return numbered{}, err
	}
	if len(rows) > 0 {
		b, err := json.Marshal(rows[0]["defs"])
		if err != nil {
			return numbered{}, err
		}
		if err := json.Unmarshal(b, &have.defs); err != nil {
			return numbered{}, err
		}
	}
	names, err := k.readNames(ctx)
	if err != nil {
		return numbered{}, err
	}
	have.names = names.of
	c.mu.Lock()
	c.sets[k.st.Scope()] = have
	c.mu.Unlock()
	return have, nil
}

// watcher matches what a transaction changed. Once it is saved, it calls matched when there was a match, and saved
// always. Either may be nil, and without matched nothing is matched.
func (k *Knowledge) watcher(matched, saved func(ctx context.Context, s scope.Scope)) store.Watcher {
	return func(ctx context.Context, st *store.Store, changed []store.Changed) (func(context.Context), error) {
		n := 0
		if matched != nil {
			b, err := k.For(ctx, st.Scope())
			if err != nil {
				return nil, err
			}
			if n, err = b.match(ctx, changed); err != nil {
				return nil, err
			}
		}
		return func(ctx context.Context) {
			if n > 0 {
				matched(ctx, st.Scope())
			}
			if saved != nil {
				saved(ctx, st.Scope())
			}
		}, nil
	}
}

// match writes a row for every rule a change starts, and says how many.
func (k *Knowledge) match(ctx context.Context, changed []store.Changed) (int, error) {
	have, err := k.published(ctx)
	if err != nil || len(have.defs) == 0 {
		return 0, err
	}
	o, err := k.onto(ctx)
	if err != nil {
		return 0, err
	}
	v, err := k.viewer(ctx, o)
	if err != nil {
		return 0, err
	}
	r := k.reading(o, changed)
	if err := r.all(ctx); err != nil {
		return 0, err
	}
	total := 0
	for _, c := range r.out {
		n, err := k.keep(ctx, v, have.defs, c, false)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// foundBefore tells whether something that holds was found by the save that brought it, because the rules were
// published by then. It was if at the last publishing it was not there yet, was another thing's or had another end.
func (k *Knowledge) foundBefore(ctx context.Context, c Change) (bool, error) {
	rows, err := k.st.Rows(ctx, ruleSets, store.Query{Where: expr.Eq("id", setSince)})
	if err != nil || len(rows) == 0 {
		return false, err
	}
	kind := Assertions.Name
	if c.Kind == flow.EntityAdded {
		kind = Entities.Name
	}
	v, err := k.st.VersionAt(ctx, kind, cmp.Or(c.After, c.Before), store.Str(rows[0], "defs"))
	if err != nil || v == nil || c.Kind == flow.EntityAdded {
		return v == nil, err
	}
	was := store.Map(v, "data")
	return !believed(was) || store.Str(was, "subject_id") != c.Subject ||
		c.Kind == flow.Ended && store.Str(was, "valid_to") != c.Until, nil
}

// keep writes a row for every rule that one change starts. What holds already is left out when the save that brought it
// was matched against the same rules, so that a rule does not start twice for one thing.
func (k *Knowledge) keep(ctx context.Context, v *viewer, defs []flow.Def, c Change, holds bool) (int, error) {
	hits, data, err := k.hits(ctx, v, defs, c)
	if err != nil {
		return 0, err
	}
	if holds && len(hits) > 0 {
		if found, err := k.foundBefore(ctx, c); err != nil || found {
			return 0, err
		}
	}
	for _, h := range hits {
		r := store.Row{"rule_id": h.Rule, "rule_version": h.Version,
			"change": kept{Change: c, Data: data, Holds: holds},
			"due":    c.Due.Format(time.RFC3339Nano), "created_at": store.Now()}
		if _, err := k.st.Insert(ctx, ruleMatches, r); err != nil {
			return 0, err
		}
	}
	return len(hits), nil
}

// hits lists the rules a change starts, with what they see of it.
func (k *Knowledge) hits(ctx context.Context, v *viewer, defs []flow.Def, c Change) ([]flow.Def, map[string]any,
	error) {
	e, err := k.Entity(ctx, c.Subject)
	if err != nil || e == nil {
		return nil, nil, err
	}
	var data map[string]any
	read := func(ctx context.Context) (map[string]any, error) {
		if data == nil {
			data, err = v.data(ctx, c)
		}
		return data, err
	}
	hits, err := flow.Match(ctx, defs, flow.Change{Kind: c.Kind, Classes: v.classes(store.Str(e, "class_id")),
		Property: v.n.call(c.Property), Data: read})
	if err != nil || len(hits) == 0 {
		return nil, nil, err
	}
	_, err = read(ctx)
	return hits, data, err
}

// Matches lists matches that were not taken yet, the oldest first.
func (k *Knowledge) Matches(ctx context.Context, limit int) ([]Match, error) {
	rows, err := k.st.Rows(ctx, ruleMatches, store.Query{Where: expr.IsNull("fault"),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")},
		Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]Match, len(rows))
	for i, r := range rows {
		b, err := json.Marshal(r["change"])
		if err != nil {
			return nil, err
		}
		var x kept
		if err := json.Unmarshal(b, &x); err != nil {
			return nil, err
		}
		due, _ := momentOf(store.Str(r, "due"))
		out[i] = Match{ID: store.Str(r, "id"), Rule: store.Str(r, "rule_id"),
			Version: int(store.Int(r, "rule_version")),
			Change:  x.Change, Data: x.Data, Due: due, Holds: x.Holds}
	}
	return out, nil
}

// TakeMatch forgets a match once a run was made of it.
func (k *Knowledge) TakeMatch(ctx context.Context, id string) error {
	_, err := k.st.Delete(ctx, ruleMatches, expr.Eq("id", id))
	return err
}

// Vocabulary gives the classes and properties as rules name them. A name that was given once stays.
func (k *Knowledge) Vocabulary(ctx context.Context) (flow.Vocabulary, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	n, err := k.keepNames(ctx, o)
	return vocabulary{o: o, n: n}, err
}

// vocabulary is an ontology in the terms of the rules.
type vocabulary struct {
	o Ontology
	n *names
}

// Classes lists the classes.
func (v vocabulary) Classes() []string {
	return slices.Sorted(slices.Values(v.n.all(v.o.Classes())))
}

// valueKinds are the kinds of value by datatype.
var valueKinds = map[string]string{"integer": flow.NumberValue, "number": flow.NumberValue, "date": flow.TimeValue,
	"money": flow.MoneyValue, "boolean": flow.BoolValue, "enum": flow.WordValue}

// Properties lists the properties.
func (v vocabulary) Properties() []flow.Property {
	var out []flow.Property
	for _, p := range v.o.Properties() {
		x := flow.Property{ID: v.n.call(p.ID), Domain: v.n.call(p.Domain), Value: flow.TextValue,
			Many: p.Cardinality != "one"}
		if p.Kind == "object" {
			x.Value, x.Range = flow.ThingValue, v.n.call(p.Range)
		} else if kind, ok := valueKinds[p.Range]; ok {
			x.Value, x.Words = kind, p.EnumValues
		}
		out = append(out, x)
	}
	return out
}

// Under lists a class and those below it.
func (v vocabulary) Under(class string) []string {
	id := v.n.find(class)
	return v.n.all(family(id, v.o.Descendants(id)))
}

// Above lists a class and those above it.
func (v vocabulary) Above(class string) []string {
	id := v.n.find(class)
	return v.n.all(family(id, v.o.Ancestors(id)))
}

// family puts a class first and leaves it out of the rest.
func family(class string, rest []string) []string {
	out := []string{class}
	for _, c := range rest {
		if c != class {
			out = append(out, c)
		}
	}
	return out
}

// The names rules use for classes and properties. Ids are not readable and labels change, so each class and property
// gets a name made of its label the first time rules ask for it, and keeps it: a rule goes on when a label is changed.

// names maps ids to the names rules use, and back.
type names struct {
	of map[string]string
	id map[string]string
}

// newNames starts from the names that were given out.
func newNames(given map[string]string) *names {
	n := &names{of: map[string]string{}, id: map[string]string{}}
	for id, name := range given {
		n.of[id], n.id[name] = name, id
	}
	return n
}

// camel writes a label as one word in camel case. A label without Latin letters gives nothing.
func camel(label string, upper bool) string {
	var b strings.Builder
	start := upper
	for _, r := range label {
		switch {
		case r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r):
			start = b.Len() > 0 || upper
			continue
		case b.Len() == 0 && unicode.IsDigit(r):
			continue
		case b.Len() == 0 && !upper:
			r = unicode.ToLower(r)
		case start:
			r = unicode.ToUpper(r)
		}
		start = false
		b.WriteRune(r)
	}
	return b.String()
}

// give names a class or property that has no name yet, and says whether it did.
func (n *names) give(id, label string, upper bool) bool {
	if _, ok := n.of[id]; ok || id == "" {
		return false
	}
	base := camel(label, upper)
	if base == "" {
		base = id
	}
	name := base
	for i := 2; n.id[name] != ""; i++ {
		name = fmt.Sprintf("%s%d", base, i)
	}
	n.of[id], n.id[name] = name, id
	return true
}

// fill names everything in the ontology, in the order of the ids, and says whether anything was new.
func (n *names) fill(o Ontology) bool {
	added := false
	for _, id := range slices.Sorted(slices.Values(o.Classes())) {
		c, _ := o.Class(id)
		added = n.give(id, c.Label, true) || added
	}
	ps := o.Properties()
	slices.SortFunc(ps, func(a, b Property) int { return strings.Compare(a.ID, b.ID) })
	for _, p := range ps {
		added = n.give(p.ID, p.Label, false) || added
	}
	return added
}

// call is the name for an id, the id itself when it has none.
func (n *names) call(id string) string {
	if name, ok := n.of[id]; ok {
		return name
	}
	return id
}

// all is the names of some ids.
func (n *names) all(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = n.call(id)
	}
	return out
}

// find is the id behind a name.
func (n *names) find(name string) string {
	if id, ok := n.id[name]; ok {
		return id
	}
	return name
}

// readNames reads the names that were given out.
func (k *Knowledge) readNames(ctx context.Context) (*names, error) {
	rows, err := k.st.Rows(ctx, ruleSets, store.Query{Where: expr.Eq("id", setNames)})
	if err != nil || len(rows) == 0 {
		return newNames(nil), err
	}
	b, err := json.Marshal(rows[0]["defs"])
	if err != nil {
		return nil, err
	}
	given := map[string]string{}
	if err := json.Unmarshal(b, &given); err != nil {
		return nil, err
	}
	return newNames(given), nil
}

// words gives the names for the ontology as it is now, without keeping new ones.
func (k *Knowledge) words(ctx context.Context, o Ontology) (*names, error) {
	have, err := k.published(ctx)
	if err != nil {
		return nil, err
	}
	n := newNames(have.names)
	n.fill(o)
	return n, nil
}

// keepNames gives a name to everything that has none and keeps them.
func (k *Knowledge) keepNames(ctx context.Context, o Ontology) (*names, error) {
	n, err := k.readNames(ctx)
	if err != nil || !n.fill(o) {
		return n, err
	}
	err = k.st.Exclusive(ctx, "rules", func(ctx context.Context) error {
		if n, err = k.readNames(ctx); err != nil || !n.fill(o) {
			return err
		}
		return k.putSet(ctx, setNames, n.of)
	})
	return n, err
}

// Merging near-duplicate facts. The same fact reaches the store more than once: two sources word a value differently,
// an entity merge leaves two rows with the same subject, relation and object, or a value differs by a typo. Each group
// folds into one surviving fact that keeps every source. The others stay with status merged and merged_into set, and
// every step is a version.

var dedupeLive = []string{"committed", "pending", "superseded"}

// valueKey is what two duplicate facts share: the object entity, the number, or the text of a value.
func valueKey(a store.Row) string {
	if o := store.Str(a, "object_id"); o != "" {
		return "e:" + o
	}
	v := ""
	if a["value_norm"] != nil {
		v = basic.Show(a["value_norm"])
	} else if a["value"] != nil {
		v = basic.Show(a["value"])
	}
	if f, ok := parseNumber(strings.ReplaceAll(v, ",", "")); ok {
		return "n:" + strconv.FormatFloat(f, 'g', -1, 64)
	}
	return "s:" + textutil.ValueKey(v)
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
	ka := []int{basic.Bit(!store.Bool(a, "locked")), basic.Bit(store.Str(a, "origin") != "human"),
		basic.Bit(store.Str(a, "status") == "pending")}
	kb := []int{basic.Bit(!store.Bool(b, "locked")), basic.Bit(store.Str(b, "origin") != "human"),
		basic.Bit(store.Str(b, "status") == "pending")}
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
	err = k.logABox(ctx, map[string]any{"op": "merge_facts", "id": survivorID, "merged": basic.Anys(ids),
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
	feats["merged_from"] = basic.Anys(basic.SortedKeys(from))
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
	vals["valid_from"], vals["valid_to"], vals["confidence"] = basic.NilIfBlank(vf), basic.NilIfBlank(vt), conf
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
func (k *Knowledge) MergeDuplicates(ctx context.Context, entityIDs []string, reason string) (
	_ int, _ []FactMerge, err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "duplicates")
	defer func() { done(err) }()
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

// Merging entities. A merge re-points the source's mentions and facts to the target, keeps the source as merged (so
// its id still resolves), folds the facts that became duplicates, and records exactly which rows it moved and which
// facts it folded, so that undoing it restores the state.

// lockMerges is the name merges and undos take turns under. Two of them at once would each go by what the entities
// were before the other: a pair merged both ways would be gone, and a merge taken back twice would come apart twice.
const lockMerges = "merges"

// mergeable reads the two entities of a merge, following the target through earlier merges. It returns nil for both
// when there is nothing to merge: one does not exist, or the source is part of the target already. An entity that was
// merged into another one, rejected or set aside cannot be merged.
func (k *Knowledge) mergeable(ctx context.Context, src, dst string) (store.Row, store.Row, error) {
	s, err := k.get(ctx, Entities, src)
	if err != nil {
		return nil, nil, err
	}
	d, err := k.Entity(ctx, dst)
	if err != nil || s == nil || d == nil {
		return nil, nil, err
	}
	at, err := k.Entity(ctx, src)
	if err != nil || store.Str(at, "id") == store.Str(d, "id") {
		return nil, nil, err
	}
	if store.Str(s, "status") == "merged" {
		return nil, nil, fault.Invalid("%s was already merged into %s: merge that entity, or undo that merge first",
			store.Str(s, "name"), cmp.Or(store.Str(at, "name"), "another entity"))
	}
	for _, e := range []store.Row{s, d} {
		if st := store.Str(e, "status"); st == "rejected" || st == "orphaned" {
			return nil, nil, fault.Invalid("%s is %s and cannot be merged", store.Str(e, "name"), st)
		}
	}
	if store.Str(d, "status") == Waiting && access.ByAgent(ctx) {
		return nil, nil, fault.Invalid("%s is not on the fixed list of its class, and only a person puts it there",
			store.Str(d, "name"))
	}
	return s, d, nil
}

// MergeEntities merges src into dst in one transaction time: aliases, mentions and facts move to dst.
func (k *Knowledge) MergeEntities(ctx context.Context, src, dst, kind, author string) error {
	return k.st.Exclusive(ctx, lockMerges, func(ctx context.Context) error {
		s, d, err := k.mergeable(ctx, src, dst)
		if err != nil || s == nil {
			return err
		}
		_, err = k.repoint(ctx, s, d, kind, author)
		return err
	})
}

// repoint does the work of MergeEntities on the two rows and returns the facts it folded. A target that waited is on
// its list from then on, because only a person merges into one.
func (k *Knowledge) repoint(ctx context.Context, s, d store.Row, kind, author string) ([]FactMerge, error) {
	src, dst := store.Str(s, "id"), store.Str(d, "id")
	ctx = k.acting(ctx, kind, author, fmt.Sprintf("merge entity %s into %s", src, dst), true)
	var aliases []string
	for _, a := range append(aliasesOf(d), namesOf(s)...) {
		same := textutil.NormName(a) == store.Str(d, "norm") &&
			textutil.EntityKey(a) == textutil.EntityKey(store.Str(d, "name"))
		if !slices.Contains(aliases, a) && !same {
			aliases = append(aliases, a)
		}
	}
	status := store.Str(d, "status")
	if status == Waiting {
		status = "active"
	}
	steps := []struct {
		t     *store.Table
		where expr.Expr
		vals  store.Row
	}{
		{Entities, expr.Eq("id", dst), store.Row{"aliases": basic.Anys(aliases), "status": status,
			"locked": store.Bool(d, "locked") || kind == "human"}},
		{Entities, expr.Eq("id", src), store.Row{"status": "merged", "merged_into": dst}},
		{Mentions, expr.Eq("entity_id", src), store.Row{"entity_id": dst}},
		{Assertions, expr.Eq("subject_id", src), store.Row{"subject_id": dst}},
		{Assertions, expr.Eq("object_id", src), store.Row{"object_id": dst}},
	}
	for _, st := range steps {
		if _, err := k.update(ctx, st.t, st.where, st.vals); err != nil {
			return nil, err
		}
	}
	if err := k.logABox(ctx, map[string]any{"op": "merge_entities", "source": src, "target": dst}, kind,
		author); err != nil {
		return nil, err
	}
	_, folds, err := k.MergeDuplicates(ctx, []string{dst}, fmt.Sprintf("entity merge %s into %s", src, dst))
	return folds, err
}

// merge merges and records which rows were re-pointed and which facts were folded, so the merge can be taken back. It
// returns the merge id, empty when there was nothing to merge.
func (k *Knowledge) merge(ctx context.Context, src, dst, kind, author string, ev *Candidate) (string, error) {
	var id string
	err := k.st.Exclusive(ctx, lockMerges, func(ctx context.Context) error {
		s, d, err := k.mergeable(ctx, src, dst)
		if err != nil || s == nil {
			return err
		}
		id, err = k.recorded(ctx, s, d, kind, author, ev)
		return err
	})
	return id, err
}

// recorded merges two entities and writes the record of it.
func (k *Knowledge) recorded(ctx context.Context, s, d store.Row, kind, author string, ev *Candidate) (string, error) {
	src := store.Str(s, "id")
	moved := map[string]any{"target_aliases": basic.Anys(aliasesOf(d)), "target_locked": store.Bool(d, "locked"),
		"source_status": s["status"]}
	for key, q := range map[string][2]any{"mentions": {Mentions, "entity_id"}, "subjects": {Assertions, "subject_id"},
		"objects": {Assertions, "object_id"}} {
		rows, err := k.rows(ctx, q[0].(*store.Table), expr.Eq(q[1].(string), src))
		if err != nil {
			return "", err
		}
		moved[key] = basic.Anys(idsOf(rows))
	}
	done, err := k.repoint(ctx, s, d, kind, author)
	if err != nil {
		return "", err
	}
	folds := make([]any, len(done))
	for i, f := range done {
		folds[i] = f.fold
	}
	moved["folds"] = folds
	r := store.Row{"source_id": src, "target_id": d["id"], "evidence": map[string]any{}, "moved": moved,
		"status": "applied", "author_kind": kind, "author": author}
	if ev != nil {
		r["score"], r["evidence"] = ev.Score, toJSONMap(ev)
	}
	return k.insert(ctx, EntityMerges, r)
}

// MergeResult is what a person's merge did.
type MergeResult struct {
	MergeIDs   []string
	Survivor   store.Row
	FactsMoved int
}

// MergeByPerson merges entities into a survivor on a person's word: the survivor is tagged REVIEWED and the
// merged names are kept linked to it. An entity that is part of the survivor already is skipped, and one that was
// merged into another entity is refused before anything is merged. So is a merge into an entity that somebody else has
// just merged into one of the others.
func (k *Knowledge) MergeByPerson(ctx context.Context, survivor string, merged []string,
	reviewer string) (*MergeResult, error) {
	var out *MergeResult
	err := k.st.Exclusive(ctx, lockMerges, func(ctx context.Context) error {
		dst, err := k.Entity(ctx, survivor)
		if err != nil {
			return err
		}
		if dst == nil {
			return fault.Missing(survivor)
		}
		if id := store.Str(dst, "id"); id != survivor && slices.Contains(merged, id) {
			return fault.Conflict("it is already merged the other way: “%s” is the name that was kept. Undo that "+
				"merge first to keep the other name", store.Str(dst, "name"))
		}
		out, err = k.mergeInto(ctx, dst, merged, reviewer)
		return err
	})
	return out, err
}

// mergeInto does the work of MergeByPerson.
func (k *Knowledge) mergeInto(ctx context.Context, dst store.Row, merged []string, reviewer string) (*MergeResult,
	error) {
	var err error
	out := &MergeResult{}
	srcs := make([]store.Row, len(merged))
	for i, m := range merged {
		if srcs[i], err = k.get(ctx, Entities, m); err != nil {
			return nil, err
		}
		if srcs[i] == nil {
			return nil, fault.Missing(m)
		}
		if _, _, err := k.mergeable(ctx, m, store.Str(dst, "id")); err != nil {
			return nil, err
		}
		if err := k.mayMerge(ctx, srcs[i], dst); err != nil {
			return nil, err
		}
	}
	for _, src := range srcs {
		n, err := k.mergeOne(ctx, src, store.Str(dst, "id"), reviewer, out)
		if err != nil {
			return nil, err
		}
		out.FactsMoved += n
	}
	out.Survivor, err = k.get(ctx, Entities, store.Str(dst, "id"))
	return out, err
}

// mergeOne merges one entity on a person's word and returns how many facts moved.
func (k *Knowledge) mergeOne(ctx context.Context, src store.Row, dst, reviewer string, out *MergeResult) (int, error) {
	id, err := k.merge(ctx, store.Str(src, "id"), dst, access.Hand(ctx), reviewer, nil)
	if err != nil || id == "" {
		return 0, err
	}
	out.MergeIDs = append(out.MergeIDs, id)
	if err := k.review.SetTag(ctx, "entity", dst, "REVIEWED", reviewer); err != nil {
		return 0, err
	}
	for _, n := range namesOf(src) {
		if _, err := k.review.AddRule(ctx, "must_link", map[string]any{"name": n, "entity_id": dst}, reviewer,
			"review"); err != nil {
			return 0, err
		}
	}
	m, err := k.get(ctx, EntityMerges, id)
	if err != nil {
		return 0, err
	}
	mv := store.Map(m, "moved")
	return len(store.List(mv, "subjects")) + len(store.List(mv, "objects")), nil
}

// Merges lists the merges, optionally of one status, oldest first.
func (k *Knowledge) Merges(ctx context.Context, status string) ([]store.Row, error) {
	var w expr.Expr
	if status != "" {
		w = expr.Eq("status", status)
	}
	return k.rows(ctx, EntityMerges, w)
}

// toJSONMap turns a value into a JSON object.
func toJSONMap(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	out := map[string]any{}
	_ = json.Unmarshal(b, &out)
	return out
}

// Taking an entity merge back. The source returns with its own mentions and facts, the facts the merge folded are
// taken apart again, and the target loses only the names and the lock this merge gave it. What others did to the
// target or its facts since then stays.

// UndoMerge takes a merge back: the source returns with its mentions and facts, and the two are kept apart from
// then on. Of two people who take the same merge back at once, the second is told that it is undone already.
func (k *Knowledge) UndoMerge(ctx context.Context, mergeID, reviewer string) (string, string, error) {
	var src, dst string
	err := k.st.Exclusive(ctx, lockMerges, func(ctx context.Context) error {
		m, s, err := k.undoable(ctx, mergeID)
		if err != nil {
			return err
		}
		if store.Str(m, "author_kind") == "human" && access.ByAgent(ctx) {
			return fault.Invalid("%s", access.Yields)
		}
		src, dst = store.Str(m, "source_id"), store.Str(m, "target_id")
		ctx = k.acting(ctx, "human", reviewer, "undo the merge of "+src+" into "+dst, true)
		if err := k.restore(ctx, m, s); err != nil {
			return err
		}
		if _, err := k.update(ctx, EntityMerges, expr.Eq("id", mergeID), store.Row{"status": "undone",
			"undone_by": reviewer, "undone_at": store.Now()}); err != nil {
			return err
		}
		op := map[string]any{"op": "unmerge_entities", "source": src, "target": dst, "merge": mergeID}
		if err := k.logABox(ctx, op, "human", reviewer); err != nil {
			return err
		}
		return k.keepApart(ctx, s, dst, reviewer)
	})
	if err != nil {
		return "", "", err
	}
	return src, dst, nil
}

// undoable reads a merge that can be taken back, and its source as it is now.
func (k *Knowledge) undoable(ctx context.Context, mergeID string) (store.Row, store.Row, error) {
	m, err := k.get(ctx, EntityMerges, mergeID)
	if err != nil {
		return nil, nil, err
	}
	if m == nil {
		return nil, nil, fault.Missing(mergeID)
	}
	if st := store.Str(m, "status"); st != "applied" {
		return nil, nil, fault.Invalid("merge is already %s", st)
	}
	later, err := k.rows(ctx, EntityMerges, expr.And(expr.Eq("source_id", m["target_id"]),
		expr.Eq("status", "applied")))
	if err != nil {
		return nil, nil, err
	}
	if len(later) > 0 {
		return nil, nil, fault.Invalid("the entity this was merged into has itself been merged since: undo that " +
			"merge first")
	}
	s, err := k.get(ctx, Entities, store.Str(m, "source_id"))
	return m, s, err
}

// restore gives the source back what a merge moved. s is the source as it is now.
func (k *Knowledge) restore(ctx context.Context, m, s store.Row) error {
	src, dst, mv := store.Str(m, "source_id"), store.Str(m, "target_id"), store.Map(m, "moved")
	merges, err := k.rows(ctx, EntityMerges, nil)
	if err != nil {
		return err
	}
	if err := k.unfold(ctx, m); err != nil {
		return err
	}
	if _, err := k.update(ctx, Entities, expr.Eq("id", src), store.Row{"merged_into": nil,
		"status": cmp.Or(store.Str(mv, "source_status"), "active")}); err != nil {
		return err
	}
	if err := k.restoreTarget(ctx, m, s, merges); err != nil {
		return err
	}
	for _, step := range []struct {
		t        *store.Table
		col, key string
	}{{Mentions, "entity_id", "mentions"}, {Assertions, "subject_id", "subjects"},
		{Assertions, "object_id", "objects"}} {
		ids := store.Strings(mv, step.key)
		if len(ids) == 0 {
			continue
		}
		if _, err := k.update(ctx, step.t, expr.And(expr.In("id", ids...), expr.Eq(step.col, dst)),
			store.Row{step.col: src}); err != nil {
			return err
		}
	}
	return nil
}

// restoreTarget takes from the target the names and the lock that only this merge gave it.
func (k *Knowledge) restoreTarget(ctx context.Context, m, s store.Row, merges []store.Row) error {
	d, err := k.get(ctx, Entities, store.Str(m, "target_id"))
	if err != nil || d == nil {
		return err
	}
	kept, lockedByOther, err := k.keptBy(ctx, m, merges)
	if err != nil {
		return err
	}
	mine := namesOf(s)
	names := slices.DeleteFunc(aliasesOf(d), func(n string) bool { return slices.Contains(mine, n) && !kept[n] })
	vals := store.Row{"aliases": basic.Anys(names)}
	if store.Str(m, "author_kind") == "human" && !store.Bool(store.Map(m, "moved"), "target_locked") && !lockedByOther {
		keep, err := k.lockedSince(ctx, m)
		if err != nil {
			return err
		}
		vals["locked"] = keep
	}
	_, err = k.update(ctx, Entities, expr.Eq("id", d["id"]), vals)
	return err
}

// keptBy lists the names the target of a merge has without that merge: those it had before, and those that the other
// merges into it brought. It also tells whether a person made one of these.
func (k *Knowledge) keptBy(ctx context.Context, m store.Row, merges []store.Row) (map[string]bool, bool, error) {
	kept, byPerson := map[string]bool{}, false
	for _, n := range store.Strings(store.Map(m, "moved"), "target_aliases") {
		kept[n] = true
	}
	var brought []string
	for _, o := range merges {
		if o["id"] == m["id"] || o["target_id"] != m["target_id"] {
			continue
		}
		e, err := k.get(ctx, Entities, store.Str(o, "source_id"))
		if err != nil {
			return nil, false, err
		}
		if store.Str(o, "status") == "applied" {
			byPerson = byPerson || store.Str(o, "author_kind") == "human"
			brought = append(brought, namesOf(e)...)
			continue
		}
		before := store.Strings(store.Map(o, "moved"), "target_aliases")
		for _, n := range namesOf(e) {
			if !slices.Contains(before, n) {
				delete(kept, n)
			}
		}
	}
	for _, n := range brought {
		kept[n] = true
	}
	return kept, byPerson, nil
}

// lockedSince tells whether a person locked the target of a merge in another way than by merging: they accepted the
// entity, or gave it another class after the merge.
func (k *Knowledge) lockedSince(ctx context.Context, m store.Row) (bool, error) {
	dst := store.Str(m, "target_id")
	tags, err := k.review.Tags(ctx)
	if err != nil || tags[dst] == "ACCEPTED" {
		return err == nil, err
	}
	n, err := k.st.Count(ctx, Oplog, expr.And(expr.InField("op", "id", dst), expr.InField("op", "op", "retype_entity"),
		expr.Ge("created_at", m["created_at"])))
	return n > 0, err
}

// foldState is what a fold can change on the surviving fact, in parts that are restored on their own.
func foldState(a store.Row) map[string]any {
	f := store.Map(a, "features")
	return map[string]any{
		"period": map[string]any{"valid_from": a["valid_from"], "valid_to": a["valid_to"], "status": a["status"],
			"end_source": f["end_source"], "kept_end": f["kept_end"]},
		"confidence": map[string]any{"confidence": a["confidence"]},
		"support":    map[string]any{"support": f["support"]},
	}
}

// unfold takes apart the facts that this merge folded, and those that anything folded since across the line between
// the source's facts and the target's: a later merge, or the duplicate pass.
func (k *Knowledge) unfold(ctx context.Context, m store.Row) error {
	mv, dst := store.Map(m, "moved"), store.Str(m, "target_id")
	mine := map[string]bool{}
	for _, id := range append(store.Strings(mv, "subjects"), store.Strings(mv, "objects")...) {
		mine[id] = true
	}
	facts, err := k.rows(ctx, Assertions, expr.Or(expr.Eq("subject_id", dst), expr.Eq("object_id", dst)))
	if err != nil || len(facts) == 0 {
		return err
	}
	folds, err := k.st.Rows(ctx, factFolds, store.Query{Where: expr.In("survivor_id", idsOf(facts)...),
		Order: []expr.Order{expr.Desc("seq")}})
	if err != nil {
		return err
	}
	made := store.Strings(mv, "folds")
	for _, f := range folds {
		own, survivor := slices.Contains(made, fmt.Sprint(store.Int(f, "seq"))), store.Str(f, "survivor_id")
		if err := k.unfoldOne(ctx, store.Map(f, "undo"), func(loser string) bool {
			return own || mine[loser] != mine[survivor]
		}); err != nil {
			return err
		}
	}
	return nil
}

// unfoldOne takes the wanted losers out of a surviving fact again, each with its status and evidence. When none is
// left in it, the survivor gets back the period, confidence and support it had, unless they changed since.
func (k *Knowledge) unfoldOne(ctx context.Context, f map[string]any, wanted func(string) bool) error {
	all, out := true, map[string]bool{}
	for _, x := range store.List(f, "losers") {
		l, _ := x.(map[string]any)
		id := store.Str(l, "id")
		a, err := k.get(ctx, Assertions, id)
		if err != nil {
			return err
		}
		if a == nil || store.Str(a, "status") != "merged" || store.Str(a, "merged_into") != store.Str(f, "survivor") {
			continue
		}
		if !wanted(id) {
			all = false
			continue
		}
		if err := k.bringBack(ctx, l); err != nil {
			return err
		}
		out[id] = true
	}
	if len(out) == 0 {
		return nil
	}
	return k.restoreSurvivor(ctx, f, out, all)
}

// bringBack makes a folded fact its own again.
func (k *Knowledge) bringBack(ctx context.Context, l map[string]any) error {
	id, status := store.Str(l, "id"), store.Str(l, "status")
	holder, err := k.factNow(ctx, id)
	if err != nil {
		return err
	}
	for _, x := range store.List(l, "evidence") {
		e, _ := x.(map[string]any)
		if err := k.evidenceBack(ctx, id, store.Str(holder, "id"), e); err != nil {
			return err
		}
	}
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), store.Row{"status": status,
		"merged_into": nil}); err != nil {
		return err
	}
	gone, err := k.sourceGone(ctx, id, len(store.List(l, "evidence")))
	if err != nil || gone || status != "pending" {
		return err
	}
	return k.askAgain(ctx, id)
}

// evidenceBack gives a fact back a piece of its evidence from the fact that holds it now. Evidence that was dropped,
// because the survivor had the same passage, is made again with the words of that passage. When its source was deleted
// since, nothing comes back, and what went back to another fact already stays there.
func (k *Knowledge) evidenceBack(ctx context.Context, id, holder string, x map[string]any) error {
	now, err := k.get(ctx, Evidence, store.Str(x, "id"))
	if err != nil {
		return err
	}
	if now != nil {
		_, err := k.update(ctx, Evidence, expr.And(expr.Eq("id", x["id"]), expr.Eq("target_id", holder)),
			store.Row{"target_id": id})
		return err
	}
	same, err := k.rows(ctx, Evidence, expr.And(expr.Eq("doc_id", x["doc_id"]), expr.Eq("start", x["start"]),
		expr.Eq("end", x["end"])))
	if err != nil || len(same) == 0 {
		return err
	}
	e := store.Row{"id": x["id"], "target_id": id}
	for _, c := range []string{"target_kind", "doc_id", "revision", "start", "end", "quote", "speaker", "context"} {
		e[c] = same[0][c]
	}
	_, err = k.insert(ctx, Evidence, e)
	return err
}

// sourceGone retracts a fact taken out of a fold that had evidence and has none now, because its source was deleted
// in the meantime. It tells whether it did.
func (k *Knowledge) sourceGone(ctx context.Context, id string, had int) (bool, error) {
	if had == 0 {
		return false, nil
	}
	left, err := k.st.Count(ctx, Evidence, expr.Eq("target_id", id))
	if err != nil || left > 0 {
		return false, err
	}
	n, err := k.update(ctx, Assertions, expr.And(expr.Eq("id", id), expr.Eq("locked", false),
		expr.In("status", dedupeLive...)), store.Row{"status": "retracted"})
	return n > 0, err
}

// askAgain opens the last review item of a fact that waits again, which the fold had closed.
func (k *Knowledge) askAgain(ctx context.Context, id string) error {
	items, err := k.review.Items(ctx, "")
	if err != nil {
		return err
	}
	var last *Item
	for i, it := range items {
		if it.TargetID != id || it.Kind == "contradiction" {
			continue
		}
		if it.Status == "open" {
			return nil
		}
		last = &items[i]
	}
	if last == nil || last.Status != "superseded" {
		return nil
	}
	_, err = k.review.AddItem(ctx, Item{Kind: last.Kind, TargetID: id, Payload: last.Payload, Status: "open",
		Priority: last.Priority, Confidence: last.Confidence})
	return err
}

// restoreSurvivor updates a surviving fact after facts left it. all says that none is left in it.
func (k *Knowledge) restoreSurvivor(ctx context.Context, f map[string]any, out map[string]bool, all bool) error {
	id := store.Str(f, "survivor")
	a, err := k.get(ctx, Assertions, id)
	if err != nil || a == nil {
		return err
	}
	feats := store.MapCopy(a, "features")
	from := slices.DeleteFunc(store.Strings(feats, "merged_from"), func(x string) bool { return out[x] })
	feats["merged_from"] = basic.Anys(from)
	if len(from) == 0 {
		delete(feats, "merged_from")
	}
	evs, err := k.EvidenceFor(ctx, id)
	if err != nil {
		return err
	}
	vals := store.Row{"features": feats}
	putBack(foldState(a), f, all, vals)
	if all && vals["support"] != nil {
		feats["support"] = vals["support"]
	} else if len(evs) > 0 {
		feats["support"] = len(evs)
	}
	delete(vals, "support")
	if _, err := k.update(ctx, Assertions, expr.Eq("id", id), vals); err != nil {
		return err
	}
	_, err = k.sourceGone(ctx, id, int(store.Int(f, "own_evidence")))
	return err
}

// keepApart writes the cannot-link rules of an undone merge and turns off a must-link that would join them again.
func (k *Knowledge) keepApart(ctx context.Context, s store.Row, dst, reviewer string) error {
	d, err := k.get(ctx, Entities, dst)
	if err != nil || s == nil || d == nil {
		return err
	}
	src := store.Str(s, "id")
	for _, p := range [][2]string{{store.Str(s, "name"), dst}, {store.Str(d, "name"), src}} {
		if _, err := k.review.AddRule(ctx, "cannot_link", map[string]any{"a": textutil.EntityKey(p[0]), "b": p[1]},
			reviewer, "review"); err != nil {
			return err
		}
	}
	rules, err := k.review.ActiveRules(ctx, "must_link")
	if err != nil {
		return err
	}
	keys := map[string]bool{}
	for _, n := range namesOf(s) {
		keys[textutil.EntityKey(n)] = true
	}
	for _, r := range rules {
		if store.Str(r.Payload, "entity_id") == dst && keys[textutil.EntityKey(store.Str(r.Payload, "name"))] {
			if err := k.review.DeactivateRule(ctx, r.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// putBack sets in vals the parts of a survivor that are still as the fold left them to what they were before it.
func putBack(now store.Row, f map[string]any, all bool, vals store.Row) {
	before, after := store.Map(f, "before"), store.Map(f, "after")
	feats := store.Map(vals, "features")
	for _, part := range []string{"period", "confidence", "support"} {
		if !all || !reflect.DeepEqual(store.Normalize(now[part]), store.Normalize(after[part])) {
			continue
		}
		for c, v := range store.Map(before, part) {
			switch {
			case c != "end_source" && c != "kept_end":
				vals[c] = v
			case v == nil:
				delete(feats, c)
			default:
				feats[c] = v
			}
		}
	}
}

// Which entities people said are not one. A rule keeps the key of one name and the id of the other entity, and there is
// a rule for each side.

// KeptApart is every pair of the key of a name (textutil.EntityKey) and the id of the entity that the name never means.
func (k *Knowledge) KeptApart(ctx context.Context) (map[[2]string]bool, error) {
	rules, err := k.review.ActiveRules(ctx, "cannot_link")
	if err != nil || len(rules) == 0 {
		return nil, err
	}
	ids := make([]string, len(rules))
	for i, r := range rules {
		ids[i] = store.Str(r.Payload, "b")
	}
	rows, err := k.rows(ctx, Entities, expr.In("id", ids...))
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, e := range rows {
		names[store.Str(e, "id")] = store.Str(e, "name")
	}
	return ApartIn(rules, func(id string) string { return names[id] }), nil
}

// ApartIn is KeptApart for some cannot_link rules and the names of the entities by id. Rules from before signs counted
// in names have a key without them. The rule of the other side says which entity such a key was made for, so its name
// gives the key of today.
func ApartIn(rules []Rule, name func(id string) string) map[[2]string]bool {
	out, others := map[[2]string]bool{}, map[string][]string{}
	for _, r := range rules {
		a, b := store.Str(r.Payload, "a"), store.Str(r.Payload, "b")
		out[[2]string{a, b}] = true
		others[unsigned(a)] = append(others[unsigned(a)], b)
	}
	for _, r := range rules {
		a, b := store.Str(r.Payload, "a"), store.Str(r.Payload, "b")
		for _, id := range others[unsigned(name(b))] {
			if n := name(id); n != "" && unsigned(n) == unsigned(a) {
				out[[2]string{textutil.EntityKey(n), b}] = true
			}
		}
	}
	return out
}

// unsigned is the key of a name as it was before signs counted.
func unsigned(name string) string {
	return strings.ReplaceAll(textutil.NormName(name), " ", "")
}

// How the graph takes an agent's changes. They count at once, and they are an agent's: unreviewed, open to later
// corrections, without a rule for extraction, and never against what a person made or confirmed.

// AgentConfidence is how sure the graph is of a fact an agent states by hand. A person's fact has 1.
const AgentConfidence = 0.9

// SureOf is the confidence of a fact that the caller states by hand.
func SureOf(ctx context.Context) float64 {
	if access.ByAgent(ctx) {
		return AgentConfidence
	}
	return 1
}

// Yields refuses an agent's change of rows that a person made or confirmed. Everybody else may change them.
func Yields(ctx context.Context, rows ...store.Row) error {
	if !access.ByAgent(ctx) {
		return nil
	}
	for _, r := range rows {
		if store.Bool(r, "locked") {
			return fault.Invalid("%s", access.Yields)
		}
	}
	return nil
}

// OnlyPerson refuses a confirmation by an agent.
func OnlyPerson(ctx context.Context) error {
	if access.ByAgent(ctx) {
		return fault.Invalid("%s", access.OnlyPerson)
	}
	return nil
}

// mayMerge refuses an agent's merge of an entity that a person made or confirmed into another, and of two that somebody
// said are not the same.
func (k *Knowledge) mayMerge(ctx context.Context, s, d store.Row) error {
	if !access.ByAgent(ctx) {
		return nil
	}
	if err := Yields(ctx, s); err != nil {
		return err
	}
	apart, err := k.KeptApart(ctx)
	if err != nil {
		return err
	}
	for _, p := range [][2]store.Row{{s, d}, {d, s}} {
		for _, n := range namesOf(p[0]) {
			if apart[[2]string{textutil.EntityKey(n), store.Str(p[1], "id")}] {
				return fault.Invalid("%s and %s were kept apart before. %s", store.Str(s, "name"), store.Str(d, "name"),
					access.Yields)
			}
		}
	}
	return nil
}

// The model steps of the knowledge passes: does a newer fact end an older one, and the sentences of a summary.
// llmJudge asks them of the LLM port with structured output. Every call resolves its model from the request's
// Models for its step (contradict, summarize), so a caller can pick, say, Opus with effort high.

// Judge is a backend for the model steps.
type Judge interface {
	Name() string
	Contradicts(ctx context.Context, models *commonv1.Models, newF, oldF FactCard) (string, float64, error)
	Summarize(ctx context.Context, models *commonv1.Models, entity map[string]any,
		facts []map[string]any) ([]Drafted, error)
}

// Drafted is one sentence a backend wrote, with the ids of the facts it restates.
type Drafted struct {
	Text    string   `json:"text"`
	FactIDs []string `json:"fact_ids"`
}

// llmJudge asks the LLM port.
type llmJudge struct {
	Gen llmgateway.Generator
}

// Name names the backend in summaries it wrote.
func (j llmJudge) Name() string {
	return "llm"
}

// StepPrompt is the prompt of a model step of this package, with what people say about it.
func StepPrompt(ctx context.Context, step string) guidance.Prompt {
	switch step {
	case "contradict":
		return guidance.Prompt{System: guidance.Add(ctx, prompts.Fill("knowledge/contradict", "changes",
			guidance.Standard(ctx, guidance.Changes)), guidance.Changes),
			Message: prompts.Form("knowledge/contradict_message")}
	case "summarize":
		return guidance.Prompt{System: guidance.Add(ctx, prompts.Fill("knowledge/summarize", "summaries",
			guidance.Standard(ctx, guidance.Summaries)), guidance.Summaries),
			Message: prompts.Form("knowledge/summarize_message")}
	case reportStep:
		return guidance.Prompt{System: prompts.Text("knowledge/theme_report"),
			Message: prompts.Form("knowledge/theme_report_message")}
	}
	return guidance.Prompt{}
}

// Contradicts asks whether the newer fact ends the older one.
func (j llmJudge) Contradicts(ctx context.Context, models *commonv1.Models, newF, oldF FactCard) (string, float64,
	error) {
	show := func(f FactCard) string {
		return promptObject([]kv{{"subject", f.Subject}, {"property", f.Property}, {"value", f.Value},
			{"date", basic.OrNil(f.Date)}, {"quotes", basic.Anys(f.Quotes)}})
	}
	schema := objSchema(map[string]any{"verdict": map[string]any{"type": "string",
		"enum": []any{"contradicts", "compatible"}}, "confidence": map[string]any{"type": "number"}},
		"verdict", "confidence")
	out, err := j.call(ctx, models, "contradict", StepPrompt(ctx, "contradict").System,
		prompts.Fill("knowledge/contradict_message", "newer", show(newF), "older", show(oldF)), schema)
	if err != nil || out == nil {
		return "compatible", 0, err
	}
	v, _ := out["verdict"].(string)
	c, _ := out["confidence"].(float64)
	return v, c, nil
}

// Summarize asks for the sentences of a summary.
func (j llmJudge) Summarize(ctx context.Context, models *commonv1.Models, entity map[string]any,
	facts []map[string]any) ([]Drafted, error) {
	lines := make([]string, len(facts))
	for i, f := range facts {
		lines[i] = promptObject([]kv{{"id", f["id"]}, {"property", f["property"]}, {"direction", f["direction"]},
			{"other", f["other"]}, {"assertion_status", f["assertion_status"]}, {"ended", f["ended"]},
			{"valid_from", f["valid_from"]}, {"valid_to", f["valid_to"]}, {"quotes", f["quotes"]}})
	}
	sentence := objSchema(map[string]any{"text": map[string]any{"type": "string"},
		"fact_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}, "text", "fact_ids")
	schema := objSchema(map[string]any{"sentences": map[string]any{"type": "array", "items": sentence}}, "sentences")
	user := prompts.Fill("knowledge/summarize_message", "name", basic.Show(entity["name"]), "class",
		basic.Show(entity["class"]), "facts", strings.Join(lines, "\n"))
	out, err := j.call(ctx, models, "summarize", StepPrompt(ctx, "summarize").System, user, schema)
	if err != nil || out == nil {
		return nil, err
	}
	b, err := json.Marshal(out["sentences"])
	if err != nil {
		return nil, err
	}
	var ds []Drafted
	return ds, json.Unmarshal(b, &ds)
}

// call makes one structured request for a step, with the model the request's Models resolve to.
func (j llmJudge) call(ctx context.Context, models *commonv1.Models, step, system, user string,
	schema map[string]any) (map[string]any, error) {
	out, _, err := j.ask(ctx, models, step, system, user, schema)
	return out, err
}

// ask is call, and says which model answered.
func (j llmJudge) ask(ctx context.Context, models *commonv1.Models, step, system, user string,
	schema map[string]any) (map[string]any, string, error) {
	st, err := structpb.NewStruct(schema)
	if err != nil {
		return nil, "", err
	}
	cc := &gatewayv1.CallContext{Step: step}
	if s, ok := scope.From(ctx); ok {
		cc.Scope = &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}
	}
	spec := llmgateway.Resolve(ctx, step, models)
	resp, err := j.Gen.Generate(ctx, &gatewayv1.GenerateRequest{Context: cc, Model: spec, System: system,
		MaxTokens: spec.GetMaxTokens(), OutputSchema: st, Messages: []*gatewayv1.Message{{Role: "user",
			Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_Text{Text: user}}}}}})
	if err != nil {
		return nil, "", err
	}
	model := cmp.Or(resp.GetModel(), spec.GetModel())
	if resp.GetStructured() != nil {
		return resp.GetStructured().AsMap(), model, nil
	}
	for _, p := range resp.GetContent() {
		var out map[string]any
		if t := p.GetText(); t != "" && json.Unmarshal([]byte(t), &out) == nil {
			return out, model, nil
		}
	}
	return nil, model, nil
}

// objSchema is a closed JSON Schema object whose listed properties are all required.
func objSchema(props map[string]any, required ...string) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": basic.Anys(required),
		"additionalProperties": false}
}

type kv struct {
	k string
	v any
}

// promptObject writes a JSON object for a prompt, its keys in the given order.
func promptObject(pairs []kv) string {
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = promptJSON(p.k) + ": " + promptJSON(p.v)
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// promptJSON writes one value as JSON for a prompt, with a space after each colon and comma. Kept answers of a model
// are found by their prompt, so the text must not change.
func promptJSON(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = promptJSON(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []string:
		return promptJSON(basic.Anys(x))
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatFloat(x, 'f', 1, 64)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "null"
	}
	return strings.TrimRight(b.String(), "\n")
}

// Whether a document names a thing. A quote often says "they" or "the company", which is fine as long as the document
// says somewhere who that is. The answer is generous: only a name of which nothing at all is in the document counts as
// not named, since a wrong no would hold back a fact that is right.

// Naming is a document as far as the names in it matter.
type Naming struct {
	words    map[string]bool
	starts   map[string]bool // what the words start with, up to longStart letters
	proper   map[string]bool // starts of the words that are written like names, all of them in a text without capitals
	key      string          // the whole text without spaces
	initials string          // the first letters of its words
	latin    int             // how many more of its letters are Latin than are not
}

// How many letters a word needs to tell a name apart, and up to how many the starts of words are kept.
const wordLetters, longStart = 3, 12

// NamingOf reads what a document names, from its text and from everything else that is known about it.
func NamingOf(texts ...string) *Naming {
	all := strings.Join(texts, "\n")
	n := &Naming{words: map[string]bool{}, starts: map[string]bool{}, proper: map[string]bool{},
		key: textutil.EntityKey(all)}
	plain := strings.ToLower(all) == all
	apart := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }
	for w := range strings.FieldsFuncSeq(all, apart) {
		if r, _ := utf8.DecodeRuneInString(w); plain || !unicode.IsLower(r) || strings.ToLower(w) != w {
			for _, part := range textutil.Words(w) {
				beginnings(part, n.proper)
			}
		}
	}
	var first strings.Builder
	for _, w := range textutil.Words(all) {
		r, _ := utf8.DecodeRuneInString(w)
		first.WriteRune(r)
		if n.words[w] {
			continue
		}
		n.words[w] = true
		beginnings(w, n.starts)
	}
	n.initials, n.latin = first.String(), latinOf(all)
	return n
}

// beginnings notes what a word starts with.
func beginnings(w string, in map[string]bool) {
	rs := []rune(w)
	for i := wordLetters; i <= min(len(rs), longStart); i++ {
		in[string(rs[:i])] = true
	}
}

// AboutDocument is what is known about a document besides its text: its title, where it came from, who speaks in it and
// what its source says about it.
func AboutDocument(d *documents.Document) string {
	out := []string{d.Title, d.SourceRef}
	for _, s := range d.Segments {
		out = append(out, s.Speaker)
	}
	for _, v := range d.Meta {
		out = append(out, basic.String(v))
		if xs, ok := v.([]any); ok {
			for _, x := range xs {
				out = append(out, basic.String(x))
			}
		}
	}
	return strings.Join(out, "\n")
}

// latinOf counts the Latin letters of a text and takes off the others.
func latinOf(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Latin, r):
			n++
		case unicode.IsLetter(r):
			n--
		}
	}
	return n
}

// Has tells whether the document may name a thing by one of its names. A name in another script than the document is
// written in cannot be told, and counts as named.
func (n *Naming) Has(names ...string) bool {
	asked := false
	for _, name := range names {
		if strings.TrimSpace(name) == "" {
			continue
		}
		asked = true
		if n.has(name) || latinOf(name) > 0 && n.latin < 0 || latinOf(name) < 0 && n.latin > 0 {
			return true
		}
	}
	return !asked
}

// has tells whether the document holds a name: all of it, a word that tells it apart, or its initials. The first word
// of a name tells it apart, and another one only when the document writes it like a name. So "the prices for next year"
// does not name Zorblax for Health.
func (n *Naming) has(name string) bool {
	words := textutil.Words(name)
	if n.whole(name) || n.told(words) {
		return true
	}
	all := len(words) > 0
	var first strings.Builder
	for _, w := range words {
		all = all && n.words[w]
		r, _ := utf8.DecodeRuneInString(w)
		first.WriteRune(r)
	}
	if all || len(words) > 1 && n.words[first.String()] {
		return true
	}
	return len(words) == 1 && utf8.RuneCountInString(words[0]) >= wordLetters && isShort(name) &&
		strings.Contains(n.initials, words[0])
}

// whole tells whether the document has all of a name that is long enough to stand for itself.
func (n *Naming) whole(name string) bool {
	key := textutil.EntityKey(name)
	return utf8.RuneCountInString(key) > wordLetters && strings.Contains(n.key, key)
}

// told tells whether the document has a word that tells a name apart from others.
func (n *Naming) told(words []string) bool {
	leads := true
	for _, w := range words {
		if !suffixes[w] && (n.proper[trunk(w)] || leads && n.starts[trunk(w)]) {
			return true
		}
		leads = leads && suffixes[w]
	}
	return false
}

// isShort tells whether a name is written as initials are, all capitals.
func isShort(name string) bool {
	return strings.ToUpper(name) == name
}

// trunk is a word without the ending that many languages change, up to the length that is kept. A word that is too
// short to tell anything apart has none.
func trunk(w string) string {
	rs := []rune(w)
	if len(rs) < wordLetters {
		return "-"
	}
	if len(rs) > 5 {
		rs = rs[:len(rs)-2]
	}
	return string(rs[:min(len(rs), longStart)])
}

// NeverNamed is the doubt that a document never names the subject of a fact read in it.
func NeverNamed(name string) string {
	return doubtPrefix + "the document never names " + name
}

// The stages of knowledge upkeep whose algorithms can be swapped: which entities are one thing (resolution), which
// fact ended another (contradiction), which facts say the same (dedupe) and how a summary is written (summaries). An
// algorithm only decides. Writing the decision down, with its versions, review items and undo, is the same shared code
// for all of them, so a new one cannot break the history. Each is chosen by name (package algo).

// Matcher finds entities that are one thing. Candidates scores the pairs worth a look, best first. Decision says what
// to do with one of them: merge, suggest or skip. Direction picks which of two entities is merged into the other.
type Matcher interface {
	Candidates(ctx context.Context) ([]*Candidate, error)
	Decision(c *Candidate) string
	Direction(ctx context.Context, a, b store.Row) (source, target store.Row, err error)
}

// matcherInput is what a matcher is built from. Without AutoMerge it may only suggest.
type matcherInput struct {
	Knowledge *Knowledge
	AutoMerge bool
}

// matchers are the algorithms of entity resolution.
var matchers = algo.NewStage[matcherInput, Matcher]("resolution", "weighted")

// verdict is what a contradiction judge says about two facts: whether the newer one ended the older, how sure it is,
// the wording that decided and how many model calls it took.
type verdict struct {
	Ended      bool
	Confidence float64
	Wording    string
	ModelCalls int
}

// contradictor judges whether a newer fact ended an older one of the same subject and property.
type contradictor interface {
	Judge(ctx context.Context, newer, older FactCard) (verdict, error)
}

// modelInput is what an algorithm that may ask a model is built from. Judge is nil when no model may be called.
type modelInput struct {
	Judge  Judge
	Models *commonv1.Models
}

// contradictors are the algorithms of the contradiction pass.
var contradictors = algo.NewStage[modelInput, contradictor]("contradiction", "rules")

// grouper finds the facts that say the same. It is given the live facts of one subject, property and status, and
// returns the groups to fold, the surviving fact first.
type grouper interface {
	Group(facts []store.Row) [][]store.Row
}

// groupers are the algorithms that find duplicate facts.
var groupers = algo.NewStage[struct{}, grouper]("dedupe", "near")

// Written is a drafted summary and how many model calls it took.
type Written struct {
	Sentences  []Drafted
	ModelCalls int
}

// Writer drafts the summary of an entity from its facts. Sentences that cite no fact are dropped afterwards. Name is
// recorded as the summary's author.
type Writer interface {
	Name() string
	Write(ctx context.Context, entity map[string]any, facts []*SumFact) (Written, error)
}

// writers are the algorithms that write summaries.
var writers = algo.NewStage[modelInput, Writer]("summaries", "template")

// modelContradictionParams are the parameters of the model contradiction judge.
type modelContradictionParams struct {
	MinConfidence float64 `json:"min_confidence"`
}

// nearParams are the parameters of the near-duplicate grouper: whether one typo is forgiven, and in values of at
// least how many letters.
type nearParams struct {
	Typos     bool `json:"typos"`
	MinLength int  `json:"min_length"`
}

// defaultNearParams forgives one typo in values of eight letters and more.
func defaultNearParams() nearParams { return nearParams{Typos: true, MinLength: 8} }

// init registers the algorithms of this package.
func init() {
	algo.Register(matchers, "weighted", "Scores pairs by their names, the facts and the company they share. Merges "+
		"the strong ones and suggests the rest.", defaultResParams(),
		func(in matcherInput, p ResParams) (Matcher, error) {
			p.AutoMerge = in.AutoMerge
			return in.Knowledge.NewResolver(p), nil
		})
	algo.Register(contradictors, "rules", "Looks for wording such as \"moved from\" or \"no longer uses\". Calls no "+
		"model.", struct{}{}, func(modelInput, struct{}) (contradictor, error) { return wordingJudge{}, nil })
	algo.Register(contradictors, "model", "Asks a language model when the wording hints at a change and the rules "+
		"cannot tell.", modelContradictionParams{MinConfidence: 0.7},
		func(in modelInput, p modelContradictionParams) (contradictor, error) {
			return modelJudge{in: in, p: p}, nil
		})
	algo.Register(groupers, "near", "Same entity, number or text, apart from case, punctuation and one typo.",
		defaultNearParams(), func(_ struct{}, p nearParams) (grouper, error) { return p, nil })
	algo.Register(writers, "template", "Puts the facts into fixed sentences. Calls no model.", struct{}{},
		func(modelInput, struct{}) (Writer, error) { return templateWriter{}, nil })
	algo.Register(writers, "model", "Has a language model write the sentences, each citing its facts.", struct{}{},
		func(in modelInput, _ struct{}) (Writer, error) { return modelWriter{in: in}, nil })
}

// choice is the algorithm of a pass that may ask a model: the one the settings name, else the one the pass's mode
// means. plain takes the place of the model one when no model may be called.
func (k *Knowledge) choice(ctx context.Context, stage, mode, step, plain string) algo.Spec {
	spec := kset.Algorithm(ctx, stage)
	off := k.judge == nil
	if spec.Name == "" && mode == "off" {
		return algo.Spec{Name: plain}
	}
	if spec.Name == "" {
		spec.Name = mode
	} else {
		off = off || !kset.LLMOn(ctx, step)
	}
	if spec.Name == "model" && off {
		return algo.Spec{Name: plain}
	}
	return spec
}

// Matcher is the entity matcher the settings choose.
func (k *Knowledge) Matcher(ctx context.Context) (Matcher, error) {
	return matchers.Build(matcherInput{Knowledge: k, AutoMerge: k.modesFor(ctx).Resolution == "auto"},
		kset.Algorithm(ctx, matchers.Name()), nil)
}

// Resolve runs entity resolution with the chosen matcher: it merges the strong pairs, suggests the rest and returns
// what it did.
func (k *Knowledge) Resolve(ctx context.Context) (_ map[string]int, err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "resolve")
	defer func() { done(err) }()
	m, err := k.Matcher(ctx)
	if err != nil {
		return nil, err
	}
	return k.resolve(ctx, m, "resolution")
}

// resolve acts on a matcher's decisions. It merges in rounds: a merge changes what is known about the survivor, so the
// other pairs of both entities wait until the matcher has looked at the merged graph again. Otherwise two entities
// that must stay apart could meet in a third one. What is left when nothing more merges is suggested. A pair a person
// took apart is not merged again, and a pair already asked about is not asked about twice.
func (k *Knowledge) resolve(ctx context.Context, m Matcher, author string) (map[string]int, error) {
	stats := map[string]int{}
	for {
		cands, err := m.Candidates(ctx)
		if err != nil {
			return nil, err
		}
		known, undone, err := k.settledPairs(ctx)
		if err != nil {
			return nil, err
		}
		rows, err := k.rows(ctx, Entities, expr.Eq("status", "active"))
		if err != nil {
			return nil, err
		}
		ents := map[string]store.Row{}
		for _, e := range rows {
			ents[store.Str(e, "id")] = e
		}
		cands = slices.DeleteFunc(cands, func(ev *Candidate) bool { return ents[ev.A] == nil || ents[ev.B] == nil })
		n, err := k.mergeRound(ctx, m, cands, ents, undone, author)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return stats, k.suggestRest(ctx, m, cands, ents, known, stats)
		}
		stats["merged"] += n
	}
}

// mergeRound merges the strong pairs whose entities no earlier merge of the round touched, and returns how many.
// A pair that somebody else merged or rejected in the meantime is passed over.
func (k *Knowledge) mergeRound(ctx context.Context, m Matcher, cands []*Candidate, ents map[string]store.Row,
	undone map[[2]string]bool, author string) (int, error) {
	n, touched := 0, map[string]bool{}
	for _, ev := range cands {
		if touched[ev.A] || touched[ev.B] || undone[pairKey(ev.A, ev.B)] || m.Decision(ev) != "merge" {
			continue
		}
		src, dst, err := m.Direction(ctx, ents[ev.A], ents[ev.B])
		if err != nil {
			return 0, err
		}
		id, err := k.merge(ctx, store.Str(src, "id"), store.Str(dst, "id"), "agent", author, ev)
		if errors.Is(err, fault.ErrInvalid) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if id != "" {
			touched[ev.A], touched[ev.B] = true, true
			n++
		}
	}
	return n, nil
}

// suggestRest asks a person about the pairs that were not merged and not skipped.
func (k *Knowledge) suggestRest(ctx context.Context, m Matcher, cands []*Candidate, ents map[string]store.Row,
	known map[[2]string]bool, stats map[string]int) error {
	for _, ev := range cands {
		if known[pairKey(ev.A, ev.B)] || m.Decision(ev) == "skip" {
			continue
		}
		if err := k.suggestPair(ctx, ev, ents); err != nil {
			return err
		}
		stats["suggested"]++
	}
	return nil
}

// wordingJudge is the rules algorithm of the contradiction pass.
type wordingJudge struct{}

// Judge looks for wording that says the older value ended.
func (wordingJudge) Judge(_ context.Context, newer, older FactCard) (verdict, error) {
	v, conf, wording := ruleContradicts(newer, older)
	return verdict{Ended: v == "contradicts", Confidence: conf, Wording: wording}, nil
}

// modelJudge is the model algorithm of the contradiction pass.
type modelJudge struct {
	in modelInput
	p  modelContradictionParams
}

// Judge asks the rules first, and the model about pairs whose wording signals a change.
func (j modelJudge) Judge(ctx context.Context, newer, older FactCard) (verdict, error) {
	v, err := wordingJudge{}.Judge(ctx, newer, older)
	if err != nil || v.Ended || j.in.Judge == nil {
		return v, err
	}
	cue := false
	for _, q := range newer.Quotes {
		cue = cue || anyCue.MatchString(q)
	}
	if !cue {
		return v, nil
	}
	answer, conf, err := j.in.Judge.Contradicts(ctx, j.in.Models, newer, older)
	if err != nil {
		return verdict{ModelCalls: 1}, err
	}
	v = verdict{Confidence: conf, ModelCalls: 1}
	if answer == "contradicts" && conf >= j.p.MinConfidence {
		v.Ended, v.Wording = true, "model"
	}
	return v, nil
}

// templateWriter is the template algorithm of the summaries.
type templateWriter struct{}

// Name is the author recorded on template summaries.
func (templateWriter) Name() string { return "template" }

// Write puts the facts into fixed sentences.
func (templateWriter) Write(_ context.Context, entity map[string]any, facts []*SumFact) (Written, error) {
	return Written{Sentences: compose(basic.Show(entity["name"]), facts)}, nil
}

// modelWriter is the model algorithm of the summaries.
type modelWriter struct{ in modelInput }

// Name is the model that wrote the summary, or the template when no model may be called.
func (w modelWriter) Name() string {
	if w.in.Judge == nil {
		return templateWriter{}.Name()
	}
	return w.in.Judge.Name()
}

// Write asks the model for the sentences, and falls back to the template when it returns none.
func (w modelWriter) Write(ctx context.Context, entity map[string]any, facts []*SumFact) (Written, error) {
	if w.in.Judge == nil {
		return templateWriter{}.Write(ctx, entity, facts)
	}
	out, err := w.in.Judge.Summarize(ctx, w.in.Models, entity, slim(facts))
	if err != nil {
		return Written{}, err
	}
	if len(out) == 0 {
		out = compose(basic.Show(entity["name"]), facts)
	}
	return Written{Sentences: out, ModelCalls: 1}, nil
}
