// Classes: which type words are candidates, which name the same concept (stated synonyms, instance containment,
// embedding neighbours the backend confirms, the backend's own consolidation, groups that share most instances,
// reviewers' must-merge rules), and the is-a hierarchy between the clusters (stated subclasses and genus words, the
// backend's parents, the cover rule and head nouns), each parent confirmed by the backend.

package extraction

import (
	"context"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// cluster is one class candidate: type words that name one concept.
type cluster struct {
	key, head, label, bound string
	members, aliases        []string
	inst, docs              strset
	definition              string
	ev                      []evRow
	parent                  string
	stated                  bool
	parentConf              float64
	hasParentConf           bool
	readings                int
}

// card is the concept card of a type word.
func (d *Discovery) card(tk string) ConceptCard {
	t := d.typesGet(tk)
	label := tk
	if t.labels.size() > 0 {
		label, _, _ = t.labels.top()
	}
	return ConceptCard{Label: label, Definition: t.definition, Examples: d.examplesOf(t.inst)}
}

// candidates are the type words with enough support (or a definition, or an existing class).
func (d *Discovery) candidates(existing map[string]string) strset {
	cand := strset{}
	for k, t := range d.types {
		_, known := existing[k]
		if d.forbidType[k] || (!known && d.droppedTypes[k]) {
			continue
		}
		if known || t.definition != "" || d.enough(t.inst, t.docs, t.rows) {
			cand[k] = true
		}
	}
	return cand
}

// enough tells whether a kind of thing has the support to become a class: instances in several documents, or a table
// whose rows are about it. A spreadsheet is one document, and its first column names a kind on purpose.
func (d *Discovery) enough(inst, docs, rows strset) bool {
	return len(inst) >= d.p.MinInstances && (len(docs) >= d.p.MinDocs || len(rows) >= d.p.MinPairs)
}

// wordGroups is the grouping of the candidate type words while it is being made. existing maps the words of the classes
// that are there to their ids, and hinted holds the pairs that the sources say are a kind of one another.
type wordGroups struct {
	*groups[string]
	d        *Discovery
	cand     strset
	existing map[string]string
	hinted   map[[2]string]bool
}

// classes clusters the candidate type words into classes.
func (d *Discovery) classes(ctx context.Context, o *registry.Ontology) {
	d.groupWords(ctx, o).finish(ctx)
}

// classNames maps every label and alias of the active classes to the id of its class. The label of a class wins over
// the same word as an alias of another, whatever their order.
func classNames(o *registry.Ontology) map[string]string {
	names := map[string]string{}
	add := func(word, id string) {
		if k := textutil.NormLabel(word); names[k] == "" {
			names[k] = id
		}
	}
	active := o.ActiveClasses()
	for _, c := range active {
		add(c.Label, c.ID)
	}
	for _, c := range active {
		for _, a := range c.Aliases {
			add(a, c.ID)
		}
	}
	return names
}

// groupWords groups the candidate type words by what the sources state, the instances they share, their wording and the
// backend's consolidation.
func (d *Discovery) groupWords(ctx context.Context, o *registry.Ontology) *wordGroups {
	existing := classNames(o)
	cand := d.candidates(existing)
	g := newGroups[string]()
	for _, k := range cand.sorted() {
		g.add(k)
	}
	hinted := map[[2]string]bool{}
	for _, h := range d.hints {
		if h.kind == "subclass" || h.kind == "genus" {
			hinted[[2]string{h.a, h.b}], hinted[[2]string{h.b, h.a}] = true, true
		}
	}
	d.statedSynonyms(cand, g)
	d.containment(ctx, cand, g, hinted)
	d.neighbours(ctx, cand, g)
	d.canonUnions(cand, g, hinted)
	w := &wordGroups{groups: g, d: d, cand: cand, existing: existing, hinted: hinted}
	w.joinSharing(ctx)
	return w
}

// joinSharing compares the finished groups by the instances of all their words. One word alone may be read on too few
// of the things its group names, so two groups for the same people can miss each other word by word. Groups that share
// half of the smaller one are asked about directly, with their definitions and the names they share, and only a clear
// yes joins them, the surest first. A label that only the reader used proves less, so nearly all instances have to be
// shared then, and with fewer the answer can only keep groups apart.
func (g *wordGroups) joinSharing(ctx context.Context) {
	near := g.sharing(ctx)
	cards := make([][2]ConceptCard, len(near))
	for i, p := range near {
		cards[i] = p.cards
	}
	g.d.sameAhead(ctx, cards)
	var one, apart []groupPair
	for _, p := range near {
		var verdict string
		verdict, p.sure = g.d.same(ctx, p.cards[0], p.cards[1])
		switch {
		case p.sure < 0.6:
		case verdict == "same":
			if !p.weak {
				one = append(one, p)
			}
		default:
			apart = append(apart, p)
		}
	}
	sort.SliceStable(one, func(i, j int) bool { return one[i].sure > one[j].sure })
	for _, p := range one {
		if !g.settled(p.a, p.b) && !g.against(p, apart) {
			g.union(p.b, p.a, false)
		}
	}
}

// groupPair is two groups that share instances, the smaller one first, as a question shows them and how sure its
// answer is. A weak pair shares too little for a yes to count.
type groupPair struct {
	a, b  string
	cards [2]ConceptCard
	sure  float64
	weak  bool
}

// sharing lists the pairs of groups that share enough instances to ask whether they are one.
func (g *wordGroups) sharing(ctx context.Context) []groupPair {
	roots := g.roots()
	inst := map[string]strset{}
	for _, r := range roots {
		inst[r] = strset{}
		for _, m := range g.membersOf(r) {
			inst[r].union(g.d.types[m].inst)
		}
	}
	sort.SliceStable(roots, func(i, j int) bool {
		if a, b := len(inst[roots[i]]), len(inst[roots[j]]); a != b {
			return a < b
		}
		return roots[i] < roots[j]
	})
	var out []groupPair
	for i, a := range roots {
		for _, b := range roots[i+1:] {
			shared := inst[a].and(inst[b])
			if len(shared) < 2 || 2*len(shared) < len(inst[a]) || g.settled(a, b) {
				continue
			}
			cards := [2]ConceptCard{g.card(ctx, a, shared), g.card(ctx, b, shared)}
			few := float64(len(shared)) < g.d.p.SynContainment*float64(len(inst[a]))
			out = append(out, groupPair{a: a, b: b, cards: cards,
				weak: few && (cards[0].madeUp() || cards[1].madeUp())})
		}
	}
	return out
}

// against tells whether joining two groups would put together a pair that was answered to be two concepts. One word
// that fits two groups must not join them when they differ from each other.
func (g *wordGroups) against(p groupPair, apart []groupPair) bool {
	return slices.ContainsFunc(apart, func(q groupPair) bool {
		return g.same(p.a, q.a) && g.same(p.b, q.b) || g.same(p.a, q.b) && g.same(p.b, q.a)
	})
}

// madeUp tells whether a card is about a word that no document uses.
func (c ConceptCard) madeUp() bool {
	return len(c.Quotes) == 1 && c.Quotes[0] == madeUp
}

// settled tells whether nothing is left to ask about two groups: they are one already, a rule or a source keeps some of
// their words apart, or the sources define both.
func (g *wordGroups) settled(a, b string) bool {
	if g.same(a, b) {
		return true
	}
	for _, x := range g.membersOf(a) {
		for _, y := range g.membersOf(b) {
			if !g.d.mayMerge(x, y) || g.hinted[[2]string{x, y}] {
				return true
			}
		}
	}
	return g.definition(a) != "" && g.definition(b) != ""
}

// definition is what the sources say a group is, empty when they do not.
func (g *wordGroups) definition(k string) string {
	for _, m := range g.membersOf(k) {
		if def := g.d.types[m].definition; def != "" {
			return def
		}
	}
	return ""
}

// card is the concept card of a group: its most used word and its other names, what the sources say it is, instances
// both sides have, and lines of the documents that use the word.
func (g *wordGroups) card(ctx context.Context, k string, shared strset) ConceptCard {
	head := k
	for _, m := range g.membersOf(k) {
		if n, most := len(g.d.types[m].inst), len(g.d.types[head].inst); n > most || (n == most && m < head) {
			head = m
		}
	}
	c := g.d.card(head)
	c.Definition, c.Examples = g.definition(k), g.d.examplesOf(shared)
	for _, m := range g.membersOf(k) {
		if m != head {
			c.Others = append(c.Others, g.d.card(m).Label)
		}
	}
	slices.Sort(c.Others)
	c.Quotes = g.d.linesOf(ctx, head)
	return c
}

// madeUp is what a question says in place of quotes about a type word that its documents never use.
const madeUp = "no document uses this word, it is a label that was given while reading"

// linesOf lists up to three lines that use a type word, each cut to 200 characters, from the first 20 documents it was
// read in. It says so when none of them uses it, since a label the reader chose says less than a word of the sources.
// It is empty when no document can be read.
func (d *Discovery) linesOf(ctx context.Context, word string) []string {
	if d.docs == nil {
		return nil
	}
	var out []string
	read := false
	label := strings.ToLower(d.card(word).Label)
	for i, id := range d.types[word].docs.sorted() {
		if i == 20 || len(out) == 3 {
			break
		}
		doc, err := d.docs.Document(ctx, id)
		if err != nil || doc == nil {
			continue
		}
		read = true
		if line := lineWith(doc.Body, label); line != "" && !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	if read && len(out) == 0 {
		return []string{madeUp}
	}
	return out
}

// wordAt is where a text holds a word that does not start inside another, -1 when it does not. Up to two more letters
// may follow, so a plural counts.
func wordAt(text, word string) int {
	for from := 0; word != "" && from < len(text); {
		at := strings.Index(text[from:], word)
		if at < 0 {
			return -1
		}
		at += from
		from = at + len(word)
		rest := text[from:]
		more := len(rest) - len(strings.TrimLeftFunc(rest, unicode.IsLetter))
		if before, _ := utf8.DecodeLastRuneInString(text[:at]); !unicode.IsLetter(before) && more <= 2 {
			return at
		}
	}
	return -1
}

// lineWith is the first line of a text that holds a word, cut to 200 characters around it.
func lineWith(body, word string) string {
	for line := range strings.Lines(body) {
		at := wordAt(strings.ToLower(line), word)
		if at < 0 {
			continue
		}
		rs := []rune(strings.TrimSpace(line))
		from := max(0, min(len([]rune(line[:min(at, len(line))]))-100, len(rs)-200))
		return string(rs[from:min(len(rs), from+200)])
	}
	return ""
}

// membersOf lists the words grouped with one.
func (g *wordGroups) membersOf(k string) []string {
	return g.mem[g.root[k]].keys
}

// finish joins what the reviewers' rules say is one, and turns the groups into classes.
func (g *wordGroups) finish(ctx context.Context) {
	for _, m := range g.d.must {
		if g.cand[m[0]] && g.cand[m[1]] {
			g.union(m[0], m[1], false)
		}
	}
	g.d.summarizeClasses(ctx, g.groups, g.existing)
}

// canonUnions joins the type words the backend's canonical pass grouped, unless a hint says one is a kind of
// the other.
func (d *Discovery) canonUnions(cand strset, g *groups[string], hinted map[[2]string]bool) {
	for _, a := range basic.SortedKeys(d.typeCanon) {
		b := d.typeCanon[a]
		_, ha := d.types[a]
		_, hb := d.types[b]
		if ha && hb && (cand[a] || cand[b]) && d.mayMerge(a, b) && !d.forbidType[a] && !d.forbidType[b] &&
			!hinted[[2]string{a, b}] {
			for _, k := range []string{a, b} {
				if !cand[k] {
					cand[k] = true
					g.add(k)
				}
			}
			g.union(a, b, false)
		}
	}
}

// statedSynonyms joins the aliases the sources state ("X are also called Y"), even without instances.
func (d *Discovery) statedSynonyms(cand strset, g *groups[string]) {
	for _, h := range d.hints {
		a, b := h.a, h.b
		if h.kind != "synonym" || !cand[a] || d.forbidType[b] || !d.mayMerge(a, b) {
			continue
		}
		if !cand[b] {
			cand[b] = true
			g.add(b)
			d.typesGet(b).labels.setDefault(b)
		}
		if d.typesGet(a).definition == "" || d.typesGet(b).definition == "" {
			g.union(a, b, false)
		}
	}
}

// containment joins a type word to the one whose instances nearly all of its own also carry.
func (d *Discovery) containment(ctx context.Context, cand strset, g *groups[string], hinted map[[2]string]bool) {
	order := cand.sorted()
	sort.SliceStable(order, func(i, j int) bool { return len(d.types[order[i]].inst) < len(d.types[order[j]].inst) })
	for i, a := range order {
		ia := d.types[a].inst
		if len(ia) < d.p.MinInstances {
			continue
		}
		others := append(append([]string(nil), order[i+1:]...), order[:i]...)
		if best := d.container(ctx, a, others, g, hinted); best != "" {
			g.union(best, a, false)
		}
	}
}

// keepsApart tells whether a verdict outweighs that two type words name mostly the same things. One kind inside another
// has to be more likely than not, since then most instances are shared too. To be told that the words mean different
// things takes more, because the shared instances speak against it.
func keepsApart(verdict string, sure float64) bool {
	return (verdict == "narrower" || verdict == "broader") && sure >= 0.5 || verdict == "different" && sure >= 0.8
}

// container is the type word among others whose instances contain most of a's, when the backend does not
// call them different or nested.
func (d *Discovery) container(ctx context.Context, a string, others []string, g *groups[string],
	hinted map[[2]string]bool) string {
	var pairs [][2]ConceptCard
	for _, b := range others {
		if _, ok := d.contains(a, b, g, hinted); ok {
			pairs = append(pairs, [2]ConceptCard{d.card(a), d.card(b)})
		}
	}
	d.sameAhead(ctx, pairs)
	bestN, best := 0, ""
	for _, b := range others {
		inter, ok := d.contains(a, b, g, hinted)
		if !ok {
			continue
		}
		v, c := d.same(ctx, d.card(a), d.card(b))
		if keepsApart(v, c) {
			continue
		}
		if best == "" || inter > bestN {
			bestN, best = inter, b
		}
	}
	return best
}

// contains tells whether b's instances hold enough of a's for b to absorb a, and how many they share.
func (d *Discovery) contains(a, b string, g *groups[string], hinted map[[2]string]bool) (int, bool) {
	ia, ib := d.types[a].inst, d.types[b].inst
	if a == b || len(ib) < len(ia) || g.same(a, b) || !d.mayMerge(a, b) {
		return 0, false
	}
	inter := ia.inter(ib)
	if inter < 2 || float64(inter)/float64(len(ia)) < d.p.SynContainment {
		return 0, false
	}
	if hinted[[2]string{a, b}] || (d.types[a].definition != "" && d.types[b].definition != "") {
		return 0, false
	}
	return inter, true
}

// neighbours joins type words whose embeddings are close when the backend says they are the same.
func (d *Discovery) neighbours(ctx context.Context, cand strset, g *groups[string]) {
	keys := cand.sorted()
	vecs := make([][]float32, len(keys))
	for i, k := range keys {
		vecs[i] = d.embedder.Embed(d.card(k).Label + ". " + d.types[k].definition)
	}
	var near []question
	for i, a := range keys {
		for j := i + 1; j < len(keys); j++ {
			b := keys[j]
			if g.same(a, b) || !d.mayMerge(a, b) || textutil.Cosine(vecs[i], vecs[j]) < d.p.EmbedNeighbours {
				continue
			}
			near = append(near, question{a: a, b: b, cards: [2]ConceptCard{d.card(a), d.card(b)}})
		}
	}
	d.join(ctx, g, near, func(v string, sure float64) bool { return v == "same" && sure >= 0.8 })
}

// summarizeClasses turns each group into a cluster, unless it lacks support.
func (d *Discovery) summarizeClasses(ctx context.Context, g *groups[string], existing map[string]string) {
	d.cl, d.clOrder, d.t2c = map[string]*cluster{}, nil, map[string]string{}
	heads := strset{}
	for _, v := range d.typeCanon {
		heads[v] = true
	}
	for _, root := range g.roots() {
		ms := append([]string(nil), g.mem[root].keys...)
		sort.Strings(ms)
		c := d.clusterOf(root, ms, existing, heads)
		if c == nil {
			continue
		}
		d.cl[root] = c
		d.clOrder = append(d.clOrder, root)
		for _, m := range ms {
			d.t2c[m] = root
		}
	}
	var open []undefined
	for _, k := range d.clOrder {
		if c := d.cl[k]; c.definition == "" {
			open = append(open, undefined{ConceptCard{Label: c.label, Examples: d.examplesOf(c.inst)}, quotes(c.ev),
				&c.definition})
		}
	}
	d.defineAll(ctx, open)
}

// clusterOf builds the cluster of one group of type words, or nil when it lacks support.
func (d *Discovery) clusterOf(root string, ms []string, existing map[string]string, heads strset) *cluster {
	c, rows := &cluster{key: root, members: ms, inst: strset{}, docs: strset{}}, strset{}
	var defined, canonHeads []string
	for _, m := range ms {
		if b, ok := existing[m]; ok && c.bound == "" {
			c.bound = b
		}
		if d.types[m].definition != "" {
			defined = append(defined, m)
		}
		if heads[m] {
			canonHeads = append(canonHeads, m)
		}
		c.inst.union(d.types[m].inst)
		c.docs.union(d.types[m].docs)
		rows.union(d.types[m].rows)
	}
	if c.bound == "" && len(defined) == 0 && !d.enough(c.inst, c.docs, rows) {
		return nil
	}
	c.head = d.headOf(ms, defined, canonHeads)
	d.nameCluster(c, ms)
	if len(defined) > 0 {
		c.definition, c.stated = d.types[defined[0]].definition, true
	}
	for _, m := range ms {
		c.ev = append(c.ev, d.types[m].ev...)
	}
	if len(c.ev) > 3 {
		c.ev = c.ev[:3]
	}
	return c
}

// nameCluster sets a cluster's label (its head's most common wording) and the other members' wordings as aliases,
// without the ones that are rather names of single things.
func (d *Discovery) nameCluster(c *cluster, ms []string) {
	labels := map[string]string{}
	for _, m := range ms {
		labels[m] = m
		if t := d.types[m]; t.labels.size() > 0 {
			labels[m], _, _ = t.labels.top()
		}
	}
	c.label = labels[c.head]
	al := strset{}
	for _, m := range ms {
		if m != c.head && !d.ratherName(m) {
			al[labels[m]] = true
		}
	}
	c.aliases = al.sorted()
}

// ratherName tells whether a type word is read more often as the name of a thing than as a type, such as a product a
// reader once gave as the type of itself.
func (d *Discovery) ratherName(word string) bool {
	named := d.surface[textutil.EntityKey(word)]
	return named != nil && named.total() > d.types[word].labels.total()
}

// headOf picks the word that names a cluster: a defined one, else the backend's canonical one, else the one with
// the most instances.
func (d *Discovery) headOf(ms, defined, canonHeads []string) string {
	if len(defined) > 0 {
		return defined[0]
	}
	if len(canonHeads) > 0 {
		return canonHeads[0]
	}
	best := ms[0]
	for _, m := range ms[1:] {
		if len(d.types[m].inst) > len(d.types[best].inst) {
			best = m
		}
	}
	return best
}

// quotes lists the quotes of evidence rows.
func quotes(ev []evRow) []string {
	out := make([]string, len(ev))
	for i, e := range ev {
		out[i], _ = e["quote"].(string)
	}
	return out
}

// hierarchy picks a parent for each cluster among the candidates the signals give, confirmed by the backend.
func (d *Discovery) hierarchy(ctx context.Context) {
	cands := map[string]*counter[string]{}
	get := func(k string) *counter[string] {
		if cands[k] == nil {
			cands[k] = newCounter[string]()
		}
		return cands[k]
	}
	for _, h := range d.hints {
		ca, cb := d.t2c[h.a], d.t2c[h.b]
		if (h.kind == "subclass" || h.kind == "genus") && ca != "" && cb != "" && ca != cb {
			w := 0.7
			if h.kind == "subclass" {
				w = 1.0
			}
			get(ca).add(cb, w)
		}
	}
	for _, a := range basic.SortedKeys(d.typeParent) {
		ca, cb := d.t2c[a], d.t2c[d.typeParent[a]]
		if ca != "" && cb != "" && ca != cb {
			get(ca).add(cb, 0.9)
		}
	}
	d.coverRule(get)
	d.headRule(get)
	d.proposedTree(ctx, get)
	d.pickParents(ctx, get)
}

// headRule: a class whose label ends in another class's label ("enterprise plan", "plan") is under it.
func (d *Discovery) headRule(get func(string) *counter[string]) {
	keys := basic.SortedKeys(d.cl)
	for _, a := range keys {
		ta := strings.Fields(textutil.NormLabel(d.cl[a].label))
		for _, b := range keys {
			tb := strings.Fields(textutil.NormLabel(d.cl[b].label))
			if a != b && len(ta) > len(tb) && len(tb) > 0 && suffix(ta, tb) {
				get(a).add(b, 0.75)
			}
		}
	}
}

// coverRule: a type word spanning several mostly disjoint types is their parent.
func (d *Discovery) coverRule(get func(string) *counter[string]) {
	keys := basic.SortedKeys(d.cl)
	for _, t := range keys {
		it := d.cl[t].inst
		if len(it) < 2 {
			continue
		}
		var over []string
		covered := strset{}
		for _, c := range keys {
			if x := d.cl[c].inst.and(it); c != t && len(x) > 0 {
				over = append(over, c)
				covered.union(x)
			}
		}
		if len(over) < 2 || !d.disjoint(over) || float64(len(covered))/float64(len(it)) < d.p.CoverShare {
			continue
		}
		for _, c := range over {
			ic := d.cl[c].inst
			if !ic.subset(it) || len(ic) <= len(it) {
				get(c).add(t, 0.6+0.2*min(1.0, float64(ic.inter(it))/3))
			}
		}
	}
}

// disjoint tells whether clusters share few of their instances, any two of them.
func (d *Discovery) disjoint(keys []string) bool {
	for i, a := range keys {
		for _, b := range keys[i+1:] {
			ia, ib := d.cl[a].inst, d.cl[b].inst
			if float64(ia.inter(ib)) > 0.2*float64(min(len(ia), len(ib))) {
				return false
			}
		}
	}
	return true
}

// chooseParent asks the backend which of the ranked clusters is the parent of one, unless its definition says so.
func (d *Discovery) chooseParent(ctx context.Context, child string, ranked []string) (int, float64, error) {
	cards := make([]ConceptCard, len(ranked))
	for i, k := range ranked {
		cards[i] = ConceptCard{Label: d.cl[k].label, Definition: d.cl[k].definition}
	}
	c := d.cl[child]
	if i := genus(c.definition, cards); i >= 0 {
		return i, genusSure, nil
	}
	return d.backend.ChooseParent(ctx, ConceptCard{Label: c.label, Definition: c.definition}, cards)
}

// parentsAhead asks ahead for the parents of clusters among all their candidates. Only a cluster that loses a candidate
// later, because that one would close a cycle, is asked about again.
func (d *Discovery) parentsAhead(ctx context.Context, order []string, get func(string) *counter[string]) {
	var open []string
	var ranks [][]string
	for _, k := range order {
		if ranked := byCount(get(k)); len(ranked) > 0 && d.forceParent[textutil.NormLabel(d.cl[k].label)] == "" {
			open, ranks = append(open, k), append(ranks, ranked)
		}
	}
	d.ahead(len(open), func(i int) { _, _, _ = d.chooseParent(ctx, open[i], ranks[i]) })
}

// pickParents asks the backend to choose each cluster's parent, largest clusters first, never making a cycle.
func (d *Discovery) pickParents(ctx context.Context, get func(string) *counter[string]) {
	parent := map[string]string{}
	cycle := func(child, par string) bool {
		for cur := par; cur != ""; cur = parent[cur] {
			if cur == child {
				return true
			}
		}
		return false
	}
	order := basic.SortedKeys(d.cl)
	sort.SliceStable(order, func(i, j int) bool { return len(d.cl[order[i]].inst) > len(d.cl[order[j]].inst) })
	d.parentsAhead(ctx, order, get)
	for _, child := range order {
		c := d.cl[child]
		if forced := d.forceParent[textutil.NormLabel(c.label)]; forced != "" && d.t2c[forced] != "" {
			parent[child] = d.t2c[forced]
			c.parentConf, c.hasParentConf = 1.0, true
			continue
		}
		cs := get(child)
		var ranked []string
		for _, k := range byCount(cs) {
			if !cycle(child, k) {
				ranked = append(ranked, k)
			}
		}
		if len(ranked) == 0 {
			continue
		}
		idx, conf, err := d.chooseParent(ctx, child, ranked)
		d.fail(err)
		if err == nil && idx >= 0 && idx < len(ranked) {
			parent[child] = ranked[idx]
			c.parentConf, c.hasParentConf = min(0.95, max(conf, min(1.0, cs.get(ranked[idx]))*0.9)), true
		}
	}
	for k, v := range parent {
		d.cl[k].parent = v
	}
	d.parent = parent
}

// anc lists a cluster's ancestors.
func (d *Discovery) anc(c string) []string {
	var out []string
	for cur := d.parent[c]; cur != "" && !slices.Contains(out, cur); cur = d.parent[cur] {
		out = append(out, cur)
	}
	return out
}

// etype is the most specific supported type cluster of an entity. Among several, those that the text itself gives count
// before those that only stand on the label of a speaker.
func (d *Discovery) etype(ek string) string {
	counts := newCounter[string]()
	if et := d.entType[ek]; et != nil {
		for _, tk := range et.keys {
			if c, ok := d.t2c[tk]; ok {
				counts.add(c, et.n[tk])
			}
		}
	}
	if counts.size() == 0 {
		return ""
	}
	ancestors := strset{}
	for _, c := range counts.keys {
		for _, a := range d.anc(c) {
			ancestors[a] = true
		}
	}
	leaf := newCounter[string]()
	for _, c := range counts.keys {
		if !ancestors[c] {
			leaf.add(c, counts.n[c])
		}
	}
	if leaf.size() == 0 {
		leaf = counts
	}
	if text := d.fromText(ek, leaf); text.size() > 0 {
		leaf = text
	}
	return byCount(leaf)[0]
}

// fromText counts how often the text itself gives an entity each of some clusters.
func (d *Discovery) fromText(ek string, among *counter[string]) *counter[string] {
	out := newCounter[string]()
	said := d.entSaid[ek]
	if said == nil {
		return out
	}
	for _, tk := range said.keys {
		if c := d.t2c[tk]; among.n[c] > 0 {
			out.add(c, said.n[tk])
		}
	}
	return out
}

// lca is the class that covers the types observed on one side of a property.
func (d *Discovery) lca(counts *counter[string]) string {
	total := counts.total()
	var keep []string
	for _, c := range counts.keys {
		if counts.n[c]/total >= 0.1 {
			keep = append(keep, c)
		}
	}
	if len(keep) == 0 {
		return ""
	}
	return covering(keep, counts, func(c string) []string { return append([]string{c}, d.anc(c)...) })
}

// under tells whether two clusters sit on one branch.
func (d *Discovery) under(a, b string) bool {
	return a != "" && b != "" && (a == b || slices.Contains(d.anc(a), b) || slices.Contains(d.anc(b), a))
}
