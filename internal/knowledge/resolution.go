// Entity resolution that uses more than the name. The pass runs over the whole knowledge base and weighs, for a pair of
// entities, an identifying key, the names (company suffixes dropped, acronyms, initials, close spellings), shared
// neighbours and shared company in documents, against vetoes. A pair with an equal key, or a strong name and strong
// shared context, is merged and can be undone. A weaker pair becomes a duplicate review item carrying the evidence.
// Entities a person confirmed are never merged away.

package knowledge

import (
	"context"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

var suffixes = map[string]bool{"inc": true, "incorporated": true, "corp": true, "corporation": true, "co": true,
	"company": true, "ltd": true, "limited": true, "llc": true, "plc": true, "gmbh": true, "ag": true, "sa": true,
	"bv": true, "group": true, "holdings": true, "the": true}

// numberRe finds the numbers in a name: digits anywhere, and Roman numerals at its end, as in Artemis II. The numerals
// go up to 39, since a single C, D, L or M is an initial more often than a number.
var numberRe = regexp.MustCompile(`\d+|\s(?:X{1,3}(?:IX|IV|V?I{0,3})|IX|IV|VI{0,3}|I{1,3})$`)

// SameNumbers tells whether two names have the same numbers in them. Artemis II and Artemis III are alike and are still
// two missions.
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

// nameKey is the blocking key of a name: case, punctuation and spacing insensitive.
func nameKey(name string) string {
	return strings.ReplaceAll(textutil.NormName(name), " ", "")
}

// nameTokens are the folded words of a name.
func nameTokens(name string) []string {
	return textutil.Words(name)
}

// core is a name without company suffixes (the name itself when nothing else is left).
func core(name string) []string {
	var out []string
	for _, t := range nameTokens(name) {
		if !suffixes[t] {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nameTokens(name)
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
	return 0, ""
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
	rules, err := r.k.review.ActiveRules(ctx, "cannot_link")
	if err != nil {
		return err
	}
	now, err := r.k.targets(ctx)
	if err != nil {
		return err
	}
	r.cannot = map[[2]string]bool{}
	for _, ru := range rules {
		r.cannot[pairKey(now(store.Str(ru.Payload, "a")), now(store.Str(ru.Payload, "b")))] = true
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
		addNeighbour(r.neigh, s, neighbour{p.ID, ">", val})
		if o := store.Str(a, "object_id"); o != "" && r.ents[o] != nil {
			addNeighbour(r.neigh, o, neighbour{p.ID, "<", s})
		}
		if p.Cardinality == "one" {
			addValue(r.single, s, p.ID, val)
		}
		cls := store.Str(r.ents[s], "class_id")
		if _, ok := keyOf[cls]; !ok {
			keyOf[cls] = r.key(cls)
		}
		if keyOf[cls] == p.ID {
			if r.keyval[s] == nil {
				r.keyval[s] = map[string]bool{}
			}
			r.keyval[s][val] = true
		}
	}
	for _, ns := range r.neigh {
		for n := range ns {
			r.freq[n]++
		}
	}
	return nil
}

// addNeighbour records one neighbour of an entity.
func addNeighbour(m map[string]map[neighbour]bool, id string, n neighbour) {
	if m[id] == nil {
		m[id] = map[neighbour]bool{}
	}
	m[id][n] = true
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
	keyEqual := intersects(ka, kb)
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
			if r.cannot[pairKey(nameKey(n), store.Str(pr[1], "id"))] {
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
		if vb := r.single[bid][p]; len(vb) > 0 && !intersects(va, vb) {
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
	linked := false
	for n := range r.neigh[aid] {
		linked = linked || n.val == bid
	}
	for n := range r.neigh[bid] {
		linked = linked || n.val == aid
	}
	if linked {
		vetoes = append(vetoes, "a fact links the two to each other")
	}
	return vetoes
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

// intersects tells whether two sets share a member.
func intersects(a, b map[string]bool) bool {
	for x := range a {
		if b[x] {
			return true
		}
	}
	return false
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
			if ev := r.score(r.ents[x], r.ents[y]); ev != nil && (ev.Score >= r.p.Suggest || ev.KeyEqual) {
				out = append(out, ev)
			}
		}
	}
	return out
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
	return sortedStrings(toks)
}

// Decision says what to do with a scored pair: merge, suggest or skip.
func (r *Resolver) Decision(ev *Candidate) string {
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
	return loose.Show(a["value"])
}
