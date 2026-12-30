// Schema discovery: extract, define, canonicalize, induce hierarchy and constraints, propose. The output is one change
// set (a diff against the accepted version) whose ops carry support, confidence and evidence. With auto-apply it is
// live at once and stays open to review.
//
// Canonicalisation combines three signals, in the EDC spirit of "define, then match": lexical (normalised
// labels, aliases, head nouns, embedding neighbours confirmed by the backend), definitional (glossary
// definitions, "X is a kind of Y" and "also called" statements) and extensional (which instances carry a type
// word, and which subject-object pairs a predicate connects).

package extraction

import (
	"context"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// Params tune discovery, DefaultParams are the tuned ones.
type Params struct {
	MinInstances    int     `json:"min_instances"`
	MinDocs         int     `json:"min_docs"`
	MinPairs        int     `json:"min_pairs"`
	LinkPairs       int     `json:"link_pairs"`
	SynContainment  float64 `json:"syn_containment"`
	CoverShare      float64 `json:"cover_share"`
	PairOverlap     float64 `json:"pair_overlap"`
	FunctionalShare float64 `json:"functional_share"`
	MaxPasses       int     `json:"max_passes"`
	EmbedNeighbours float64 `json:"embed_neighbours"`
	WholeTree       bool    `json:"propose_tree"`
	AutoApply       bool    `json:"-"`
	Views           int     `json:"readings"`
}

// DefaultParams are discovery's defaults.
func DefaultParams() Params {
	return Params{MinInstances: 2, MinDocs: 2, MinPairs: 3, LinkPairs: 2, SynContainment: 0.8,
		CoverShare: 0.8, PairOverlap: 0.5,
		FunctionalShare: 0.95, MaxPasses: 3, EmbedNeighbours: 0.7, AutoApply: true}
}

// evRow is one evidence entry of an observation or an op.
type evRow = map[string]any

// typeObs is what was seen of one type word.
type typeObs struct {
	labels     *counter[string]
	inst, docs strset
	rows       strset // what the rows of tables are about whose first column has this name
	ev         []evRow
	definition string
}

// pair is a subject and an object (or value) key.
type pair [2]string

// predObs is what was seen of one predicate wording.
type predObs struct {
	labels   *counter[string]
	pairs    map[pair]strset
	pairKeys []pair
	anyPairs map[pair]bool
	bySD     map[pair]strset
	docs     strset
	ev       []evRow
	dtypes   *counter[string]
}

// newPredObs makes an empty predicate observation.
func newPredObs() *predObs {
	return &predObs{labels: newCounter[string](), pairs: map[pair]strset{}, anyPairs: map[pair]bool{},
		bySD: map[pair]strset{}, docs: strset{}, dtypes: newCounter[string]()}
}

// addPair records that a pair was asserted in a document.
func (o *predObs) addPair(p pair, doc string) {
	if _, ok := o.pairs[p]; !ok {
		o.pairs[p] = strset{}
		o.pairKeys = append(o.pairKeys, p)
	}
	o.pairs[p][doc] = true
}

// hint is a subclass, synonym or genus statement found in a source.
type hint struct {
	kind, a, b string
	ev         evRow
}

// rules are the reviewers' rules discovery follows.
type rules struct {
	forbidType, forbidProp strset
	cannot                 map[[2]string]bool
	must                   [][2]string
	forceParent            map[string]string
}

// Discovery is one discovery over a set of documents.
type Discovery struct {
	docs     Docs
	reg      *registry.Store
	review   knowledge.Review
	backend  Backend
	p        Params
	embedder *textutil.LabelEmbedder
	errMu    sync.Mutex
	err      error
	readings []*Discovery

	rules
	sigKeys      bool
	typeCanon    map[string]string
	typeParent   map[string]string
	literalTypes strset
	droppedTypes strset
	predCanon    map[string]predCanon
	predSingle   map[string]bool
	split        map[string]strset

	types   map[string]*typeObs
	surface map[string]*counter[string]
	entType map[string]*counter[string]
	entSaid map[string]*counter[string] // the part of entType that the text gives, and not the label of a speaker
	rels    map[string]*predObs
	atts    map[string]*predObs
	hints   []hint

	cl      map[string]*cluster
	clOrder []string
	t2c     map[string]string
	parent  map[string]string
	props   []*prop
	report  map[string]any
	dxs     []*DocExtraction
}

// predCanon is a wording's canonical group and its orientation in it.
type predCanon struct {
	root string
	flip bool
}

// newDiscovery prepares a discovery, review may be nil (no rules, no review items).
func newDiscovery(docs Docs, reg *registry.Store, review knowledge.Review, be Backend, p Params) *Discovery {
	return &Discovery{docs: docs, reg: reg, review: review, backend: be, p: p,
		embedder: textutil.NewLabelEmbedder(1024)}
}

// fail keeps the first error a backend step returned. Samples are drawn side by side, so several may fail at once.
func (d *Discovery) fail(err error) {
	d.errMu.Lock()
	defer d.errMu.Unlock()
	if err != nil && d.err == nil {
		d.err = err
	}
}

// same asks the backend whether two cards are one concept.
func (d *Discovery) same(ctx context.Context, a, b ConceptCard) (string, float64) {
	v, c, err := d.backend.SameConcept(ctx, a, b)
	d.fail(err)
	if err != nil {
		return "different", 0
	}
	return v, c
}

// ahead asks questions side by side whose answers are needed one after the other later. A backend that asks a model
// keeps its answers, so what is decided is the same and only the waiting is shorter. A backend that works by rules has
// nothing to wait for.
func (d *Discovery) ahead(n int, ask func(i int)) {
	if w := workers(d.backend); w > 1 && n > 1 {
		parallel(w, n, ask)
	}
}

// question asks whether two keys belong in one group, flip when they read in opposite directions.
type question struct {
	a, b  string
	flip  bool
	cards [2]ConceptCard
}

// join asks about pairs of keys, the most telling first, and joins the groups of those that yes accepts. A pair whose
// keys are in one group by then is not asked about. Each round asks side by side only what no answer to an earlier
// question can make needless, so there are no more questions than one after the other would take.
func (d *Discovery) join(ctx context.Context, g *groups[string], qs []question, yes func(v string, sure float64) bool) {
	answers := map[int]bool{}
	for {
		round := pending(g, qs, answers)
		if len(round) == 0 {
			break
		}
		said := make([]bool, len(round))
		parallel(max(1, workers(d.backend)), len(round), func(i int) {
			q := qs[round[i]]
			said[i] = yes(d.same(ctx, q.cards[0], q.cards[1]))
		})
		for i, at := range round {
			answers[at] = said[i]
		}
	}
	for i, q := range qs {
		if answers[i] && !g.same(q.a, q.b) {
			g.union(q.a, q.b, q.flip)
		}
	}
}

// pending lists the questions without an answer that have to be asked whatever the open ones before them bring.
func pending(g *groups[string], qs []question, answers map[int]bool) []int {
	maybe := newGroups[string]()
	for k, root := range g.root {
		maybe.add(root)
		maybe.add(k)
		maybe.union(root, k, false)
	}
	var out []int
	for i, q := range qs {
		if maybe.same(q.a, q.b) {
			continue
		}
		yes, known := answers[i]
		if !known {
			out = append(out, i)
		}
		if yes || !known {
			maybe.union(q.a, q.b, false)
		}
	}
	return out
}

// sameAhead asks ahead whether pairs of cards are one concept. Every one of them has to be needed later.
func (d *Discovery) sameAhead(ctx context.Context, pairs [][2]ConceptCard) {
	d.ahead(len(pairs), func(i int) { _, _, _ = d.backend.SameConcept(ctx, pairs[i][0], pairs[i][1]) })
}

// undefined is a class or property that needs a definition.
type undefined struct {
	card   ConceptCard
	usages []string
	into   *string
}

// defineAll writes the definitions of several concepts, which do not depend on each other.
func (d *Discovery) defineAll(ctx context.Context, all []undefined) {
	parallel(max(1, workers(d.backend)), len(all), func(i int) {
		*all[i].into = d.define(ctx, all[i].card, all[i].usages)
	})
}

// define asks the backend for a definition.
func (d *Discovery) define(ctx context.Context, card ConceptCard, usages []string) string {
	s, err := d.backend.Define(ctx, card, usages)
	d.fail(err)
	return s
}

// typesGet returns the observation of a type word, adding it when new (a defaultdict access).
func (d *Discovery) typesGet(k string) *typeObs {
	t, ok := d.types[k]
	if !ok {
		t = &typeObs{labels: newCounter[string](), inst: strset{}, docs: strset{}, rows: strset{}}
		d.types[k] = t
	}
	return t
}

// surf returns the surface forms of an entity key, adding it when new.
func (d *Discovery) surf(k string) *counter[string] {
	c, ok := d.surface[k]
	if !ok {
		c = newCounter[string]()
		d.surface[k] = c
	}
	return c
}

// examplesOf lists the most common surface forms of the first three instances.
func (d *Discovery) examplesOf(inst strset) []string {
	var out []string
	for i, e := range inst.sorted() {
		if i == 3 {
			break
		}
		if s := d.surf(e); s.size() > 0 {
			k, _, _ := s.top()
			out = append(out, k)
		}
	}
	return out
}

// loadRules reads the reviewers' rules.
func (d *Discovery) loadRules(ctx context.Context) error {
	d.rules = rules{forbidType: strset{}, forbidProp: strset{}, cannot: map[[2]string]bool{},
		forceParent: map[string]string{}}
	if d.review == nil {
		return nil
	}
	rs, err := d.review.ActiveRules(ctx, "")
	if err != nil {
		return err
	}
	for _, r := range rs {
		p := r.Payload
		s := func(k string) string { v, _ := p[k].(string); return v }
		switch r.Kind {
		case "forbid_type", "forbid_term":
			d.forbidType[textutil.NormLabel(s("label"))] = true
		case "forbid_property":
			d.forbidProp[knowledge.PredKey(s("label"))] = true
		case "cannot_merge":
			if s("kind") == "property" {
				continue
			}
			a, b := textutil.NormLabel(s("a")), textutil.NormLabel(s("b"))
			d.cannot[[2]string{a, b}], d.cannot[[2]string{b, a}] = true, true
		case "must_merge":
			d.must = append(d.must, [2]string{textutil.NormLabel(s("a")), textutil.NormLabel(s("b"))})
		case "force_parent":
			d.forceParent[textutil.NormLabel(s("child"))] = textutil.NormLabel(s("parent"))
		}
	}
	return nil
}

// mayMerge tells whether a rule keeps two type words apart.
func (d *Discovery) mayMerge(a, b string) bool {
	return !d.cannot[[2]string{a, b}]
}

// typeStatement tells whether a predicate key says what kind of thing something is ("X is a Y"): evidence for a
// class, never a property of its own.
func typeStatement(k string) bool {
	switch k {
	case "a", "an", "kind of", "typ of", "a kind of", "a typ of", "instanc of", "an instanc of", "exampl of",
		"an exampl of":
		return true
	}
	return false
}

// canonicalWording is the label of a predicate, chosen from its surface forms by a rule that does not depend on
// sampling noise: among the forms used at least half as often as the most frequent one, the shortest, then the
// first in alphabetical order.
func canonicalWording(forms *counter[string]) string {
	top := 0.0
	for _, k := range forms.keys {
		top = max(top, forms.n[k])
	}
	best := ""
	for _, f := range forms.keys {
		if 2*forms.n[f] < top {
			continue
		}
		if best == "" || wordingLess(f, best) {
			best = f
		}
	}
	return best
}

// wordingLess orders wordings by word count, length, then text.
func wordingLess(a, b string) bool {
	la, lb := len(strings.Fields(a)), len(strings.Fields(b))
	if la != lb {
		return la < lb
	}
	if utf8.RuneCountInString(a) != utf8.RuneCountInString(b) {
		return utf8.RuneCountInString(a) < utf8.RuneCountInString(b)
	}
	return a < b
}
