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
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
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

// Running discovery: the schema view the extractor reads with, the extraction passes, one complete reading (or a
// consensus of several), and the ops handed over to be recorded.

// SchemaViewOf is the slice of an ontology shown to the extractor, with the reviewers' examples and refusals.
func SchemaViewOf(ctx context.Context, o *registry.Ontology, review knowledge.Review, closed bool,
	lexicon []string) (*SchemaView, error) {
	lab := func(id string) string {
		if c, ok := o.Classes[id]; ok && id != "" {
			return c.Label
		}
		return ""
	}
	v := &SchemaView{Closed: closed, TypeLexicon: lexicon}
	for _, c := range o.ActiveClasses() {
		parent := ""
		if c.Parent != nil {
			parent = lab(*c.Parent)
		}
		v.Classes = append(v.Classes, SchemaClass{Label: c.Label, Definition: c.Definition, Aliases: c.Aliases,
			Parent: parent, Examples: c.Examples})
	}
	for _, p := range o.ActiveProperties("") {
		rng := p.Range
		if p.Kind == "object" {
			rng = lab(p.Range)
		}
		v.Properties = append(v.Properties, SchemaProperty{Label: p.Label, Kind: p.Kind, Domain: lab(p.Domain),
			Range: rng, Definition: p.Definition, Aliases: p.Aliases, EnumValues: p.EnumValues,
			Cardinality: p.Cardinality})
	}
	if review == nil {
		return v, nil
	}
	rs, err := review.ActiveRules(ctx, "")
	if err != nil {
		return nil, err
	}
	taughtBy(v, o, rs)
	return v, nil
}

// taughtBy adds what reviewers taught to the view, in the words of the ontology. A correction about a class or property
// that is gone teaches nothing any more, and a label that was rejected and is in use again is not forbidden.
func taughtBy(v *SchemaView, o *registry.Ontology, rs []knowledge.Rule) {
	var examples []map[string]any
	for _, r := range rs {
		label, _ := r.Payload["label"].(string)
		switch r.Kind {
		case "fact_example", "type_example":
			if e := inWords(o, r.Payload); e != nil {
				examples = append(examples, e)
			}
		case "forbid_type", "forbid_term":
			if o.FindClass(label) == nil {
				v.Forbidden = append(v.Forbidden, label)
			}
		case "forbid_property":
			if o.FindProperty(label, "") == nil {
				v.ForbiddenProperties = append(v.ForbiddenProperties, label)
			}
		}
	}
	v.Examples = pickExamples(examples, 12)
}

// inWords is a correction with labels in the place of ids, nil when its class or property is not in use. Corrections
// kept before the entity was named hold its id as the object, which is left out.
func inWords(o *registry.Ontology, payload map[string]any) map[string]any {
	out := maps.Clone(payload)
	for _, field := range []string{"property", "class"} {
		id, ok := payload[field].(string)
		if !ok {
			continue
		}
		id = o.Resolve(id)
		if p, ok := o.Properties[id]; ok && p.Status == "accepted" {
			out[field] = p.Label
		} else if c, ok := o.Classes[id]; ok && c.Status == "accepted" {
			out[field] = c.Label
		} else {
			return nil
		}
	}
	if s, ok := out["object"].(string); ok && (strings.HasPrefix(s, "ent_") || s == "<nil>") {
		delete(out, "object")
	}
	return out
}

// pickExamples chooses which corrections go into the extraction prompt: round-robin over properties, the most
// corrected first, newest first within one, so a prompt of fixed size covers as many kinds of mistake as it can.
func pickExamples(payloads []map[string]any, n int) []map[string]any {
	by := map[string][]map[string]any{}
	for _, p := range payloads {
		k := fmt.Sprint(firstSet(p, "property", "label"))
		by[k] = append(by[k], p)
	}
	keys := basic.SortedKeys(by)
	sort.SliceStable(keys, func(i, j int) bool { return len(by[keys[i]]) > len(by[keys[j]]) })
	lanes := make([][]map[string]any, len(keys))
	for i, k := range keys {
		for _, v := range slices.Backward(by[k]) {
			lanes[i] = append(lanes[i], v)
		}
	}
	var out []map[string]any
	for len(out) < n {
		took := false
		for i := range lanes {
			if len(lanes[i]) > 0 && len(out) < n {
				out = append(out, lanes[i][0])
				lanes[i] = lanes[i][1:]
				took = true
			}
		}
		if !took {
			break
		}
	}
	return out
}

// firstSet is the first truthy field of a payload, empty when none is.
func firstSet(p map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := p[k]; ok && v != nil && v != "" {
			return v
		}
	}
	return ""
}

// Gather runs open, schema-aware extraction. A backend that learns type words from the corpus gets extra passes.
func (d *Discovery) Gather(ctx context.Context, be Backend, docIDs []string, o *registry.Ontology) (
	[]*DocExtraction, error) {
	var lexicon []string
	passes := 1
	if needsLexicon(be) {
		passes = d.p.MaxPasses
	}
	var dxs []*DocExtraction
	for range passes {
		view, err := SchemaViewOf(ctx, o, d.review, false, lexicon)
		if err != nil {
			return nil, err
		}
		prefetch(ctx, d.docs, be, docIDs, view, false)
		dxs = dxs[:0:0]
		for _, id := range docIDs {
			dx, err := ExtractDocument(ctx, d.docs, be, id, view)
			if err != nil {
				return nil, err
			}
			dxs = append(dxs, dx)
		}
		next := lexiconOf(dxs)
		if strings.Join(next, "\x00") == strings.Join(lexicon, "\x00") && len(next) == len(lexicon) {
			break
		}
		lexicon = next
	}
	names := classNames(o)
	tidyRefs(dxs, func(word string) bool { return names[textutil.NormLabel(word)] != "" })
	return dxs, nil
}

// lexiconOf lists the type words that two or more names (or a definition) carry.
func lexiconOf(dxs []*DocExtraction) []string {
	inst := map[string]strset{}
	add := func(k, v string) {
		if inst[k] == nil {
			inst[k] = strset{}
		}
		inst[k][v] = true
	}
	for _, dx := range dxs {
		for _, m := range dx.Mentions {
			if m.TypeLabel != "" && !m.Pronoun {
				add(textutil.NormLabel(m.TypeLabel), textutil.EntityKey(m.Text))
			}
		}
		for _, h := range dx.Hints {
			if h.Kind == "definition" {
				add(textutil.NormLabel(h.A), "#def1")
				add(textutil.NormLabel(h.A), "#def2")
			}
		}
	}
	var out []string
	for _, k := range basic.SortedKeys(inst) {
		if len(inst[k]) >= 2 {
			out = append(out, k)
		}
	}
	return out
}

// Result is what a discovery run did.
type Result struct {
	ChangesetID string
	Stats       map[string]any
}

// Run reads the documents, proposes the change set and, with auto-apply, applies it.
func (d *Discovery) Run(ctx context.Context, docIDs []string, runID, author string) (*Result, error) {
	if author == "" {
		author = "discovery"
	}
	o, err := d.reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	if err := d.loadRules(ctx); err != nil {
		return nil, err
	}
	views := d.p.Views
	vw, canView := d.backend.(Viewer)
	if views == 0 && canView {
		views = vw.DiscoveryViews()
	}
	if views <= 1 || !canView {
		dxs, err := d.Gather(ctx, d.backend, docIDs, o)
		if err != nil {
			return nil, err
		}
		d.read(ctx, dxs, o, nil)
	} else if err := d.consensus(ctx, docIDs, o, vw, views); err != nil {
		return nil, err
	}
	if d.err != nil {
		return nil, d.err
	}
	return d.proposer().propose(ctx, o, d.Ops(ctx, o), proposal{algorithm: "evidence", documents: len(docIDs),
		runID: runID, author: author, stats: d.stats()})
}

// proposer is what records this discovery's proposals.
func (d *Discovery) proposer() *proposer {
	return &proposer{reg: d.reg, review: d.review, autoApply: d.p.AutoApply}
}

// stats are the figures of the reading.
func (d *Discovery) stats() map[string]any {
	out := map[string]any{"dropped_ungrounded": d.dropped(), "facts_seen": d.factsSeen(), "backend": d.backend.Name()}
	if d.report != nil {
		out["consensus"] = d.report
	}
	return out
}

// read is one complete reading: consolidate the vocabulary, then cluster classes and properties.
func (d *Discovery) read(ctx context.Context, dxs []*DocExtraction, o *registry.Ontology, samples []int) {
	d.dxs = dxs
	d.canonicalize(ctx, dxs, samples)
	d.observe(dxs)
	d.classes(ctx, o)
	d.hierarchy(ctx)
	d.properties(ctx, o)
}

// dropped counts the facts the grounding filter dropped.
func (d *Discovery) dropped() int {
	n := 0
	for _, dx := range d.dxs {
		n += dx.Dropped
	}
	return n
}

// factsSeen counts the facts read.
func (d *Discovery) factsSeen() int {
	n := 0
	for _, dx := range d.dxs {
		n += len(dx.Facts)
	}
	return n
}

// The stages of extraction whose algorithms can be swapped: the reader that turns text into mentions and facts, the
// discovery that proposes the ontology from them, and the population that maps them to the ontology. The service and
// the benchmarks reach each one through its interface here, so another algorithm registers itself and is chosen by
// name (package algo).

// readerInput is what a reader is built from. Config holds what belongs to the run and not to the algorithm: the
// models the request chose, its budget and its id. Gen is nil when no model may be called.
type readerInput struct {
	Gen    llmgateway.Generator
	Config modelConfig
}

// readers are the algorithms that read text.
var readers = algo.NewStage[readerInput, Backend]("reader", "heuristic")

// readerParams are the parameters of the model reader.
type readerParams struct {
	Gleanings int  `json:"gleanings"`
	Readings  int  `json:"readings"`
	Workers   int  `json:"workers"`
	ValidTime bool `json:"read_valid_time"`
	Examples  int  `json:"examples"`
	Relations int  `json:"relations"`
	Questions bool `json:"questions"`
	TreeBlock int  `json:"tree_block"`
}

// Check refuses numbers that the reader cannot work with.
func (p readerParams) Check() error {
	if p.Examples < 0 || p.Relations < 0 || p.TreeBlock < 0 {
		return errors.New("examples, relations and tree_block must not be negative")
	}
	if p.TreeBlock > 0 && p.TreeBlock < 5 {
		return errors.New("tree_block must be 0 or at least 5")
	}
	return nil
}

// Discoverer proposes changes to the ontology from documents. Run records them as a change set.
type Discoverer interface {
	Run(ctx context.Context, docIDs []string, runID, author string) (*Result, error)
}

// DiscoveryInput is what a discovery is built from. With AutoApply the change set is applied at once, else it waits
// for a person.
type DiscoveryInput struct {
	Docs      Docs
	Registry  *registry.Store
	Review    knowledge.Review
	Reader    Backend
	AutoApply bool
}

// Discoveries are the algorithms that find the ontology.
var Discoveries = algo.NewStage[DiscoveryInput, Discoverer]("discovery", "evidence")

// Populator reads documents into facts on the ontology. Unmapped is what the last run had no place for.
type Populator interface {
	Run(ctx context.Context, docIDs []string, runID string) (map[string]any, error)
	Unmapped() []store.Row
}

// PopulationInput is what a population is built from. With HoldLowConfidence unsure facts wait for a person.
// Solved are the examples for the reader in place of those that people confirmed here.
type PopulationInput struct {
	Docs              Docs
	Registry          *registry.Store
	Knowledge         *knowledge.Knowledge
	Reader            Backend
	HoldLowConfidence bool
	Solved            []Solved
}

// Populations are the algorithms that map what was read to the ontology.
var Populations = algo.NewStage[PopulationInput, Populator]("population", "mapping")

// init registers the algorithms of this package.
func init() {
	algo.Register(readers, "heuristic", "Reads with patterns and word lists. Calls no model.", struct{}{},
		func(readerInput, struct{}) (Backend, error) { return NewHeuristic(), nil })
	d := defaultModelConfig()
	algo.Register(readers, "model", "Reads with a language model, several times when readings is above 1.",
		readerParams{Gleanings: d.Gleanings, Readings: d.Views, Workers: d.Workers, ValidTime: d.ValidTime}, newReader)
	algo.Register(Discoveries, "evidence", "Proposes a class or property once enough documents support it. With "+
		"several readings the majority decides.", DefaultParams(),
		func(in DiscoveryInput, p Params) (Discoverer, error) {
			p.AutoApply = in.AutoApply
			return newDiscovery(in.Docs, in.Registry, in.Review, in.Reader, p), nil
		}, algo.Label{Title: "Standard"})
	algo.Register(Discoveries, "profile", "Groups words by the relations they take part in, then reads again with "+
		"the draft ontology to catch what was missed.", DefaultProfileParams(),
		func(in DiscoveryInput, p ProfileParams) (Discoverer, error) { return newProfiler(in, p), nil },
		algo.Label{Title: "Profile", Experimental: true})
	algo.Register(Populations, "mapping", "Maps each fact to the closest class and property, scores it and keeps it "+
		"as committed or pending.", DefaultPopParams(),
		func(in PopulationInput, p PopParams) (Populator, error) {
			p.HoldLowConfidence = in.HoldLowConfidence
			pp := newPopulation(in.Docs, in.Registry, in.Knowledge, in.Reader, p)
			pp.solved = in.Solved
			return pp, nil
		})
}

// newReader makes the model reader, or the heuristic one when no model may be called.
func newReader(in readerInput, p readerParams) (Backend, error) {
	if in.Gen == nil {
		return NewHeuristic(), nil
	}
	cfg := in.Config
	cfg.Gleanings, cfg.Views, cfg.Workers, cfg.ValidTime = p.Gleanings, p.Readings, p.Workers, p.ValidTime
	cfg.Examples, cfg.Relations, cfg.Questions, cfg.TreeBlock = p.Examples, p.Relations, p.Questions, p.TreeBlock
	return newModel(in.Gen, cfg), nil
}

// The profile discovery. It reads the documents openly once, counts in which relations and attributes each type word
// takes part, and joins and places the words by those profiles. Then it reads again with the
// draft ontology in hand, adds what the first reading missed, and builds the ontology from both. How it observes,
// names and proposes is shared with the evidence discovery, and it runs without a model.

// ProfileParams tune the profile discovery. The first ones mean what they mean in Params.
type ProfileParams struct {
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
	SameProfile     float64 `json:"same_profile"`
	AskProfile      float64 `json:"ask_profile"`
	SharedInstances float64 `json:"shared_instances"`
	MinRelations    int     `json:"min_relations"`
	MinUses         int     `json:"min_uses"`
	SplitSides      bool    `json:"split_sides"`
	SecondReading   bool    `json:"second_reading"`
	WholeTree       bool    `json:"propose_tree"`
}

// DefaultProfileParams are the tuned ones.
func DefaultProfileParams() ProfileParams {
	d := DefaultParams()
	return ProfileParams{MinInstances: d.MinInstances, MinDocs: d.MinDocs, MinPairs: d.MinPairs,
		LinkPairs: d.LinkPairs, SynContainment: d.SynContainment, CoverShare: d.CoverShare, PairOverlap: d.PairOverlap,
		FunctionalShare: d.FunctionalShare, MaxPasses: d.MaxPasses, EmbedNeighbours: d.EmbedNeighbours,
		SameProfile: 0.7, AskProfile: 0.4, SharedInstances: 0.2, MinRelations: 2, MinUses: 3, SplitSides: true,
		SecondReading: true}
}

// Check refuses the shares and counts that the algorithm cannot work with.
func (p ProfileParams) Check() error {
	if p.SameProfile <= 0 || p.SameProfile > 1 || p.AskProfile < 0 || p.AskProfile > p.SameProfile {
		return errors.New("same_profile must be above 0 and at most 1, and ask_profile between 0 and same_profile")
	}
	if p.SharedInstances < 0 || p.SharedInstances > 1 {
		return errors.New("shared_instances must be between 0 and 1")
	}
	if p.MinRelations < 1 || p.MinUses < 1 {
		return errors.New("min_relations and min_uses must be at least 1")
	}
	return nil
}

// draftSeed seeds the ids of the draft, which is thrown away, so that they do not depend on the ids of the proposal.
const draftSeed = 1

// profiler is one profile discovery over a set of documents.
type profiler struct {
	*Discovery
	pp ProfileParams
}

// newProfiler prepares a profile discovery.
func newProfiler(in DiscoveryInput, pp ProfileParams) *profiler {
	return &profiler{pp: pp, Discovery: newDiscovery(in.Docs, in.Registry, in.Review, in.Reader, Params{
		MinInstances: pp.MinInstances, MinDocs: pp.MinDocs, MinPairs: pp.MinPairs, LinkPairs: pp.LinkPairs,
		SynContainment: pp.SynContainment, CoverShare: pp.CoverShare,
		PairOverlap: pp.PairOverlap, FunctionalShare: pp.FunctionalShare,
		MaxPasses: pp.MaxPasses, EmbedNeighbours: pp.EmbedNeighbours, WholeTree: pp.WholeTree,
		AutoApply: in.AutoApply, Views: 1})}
}

// Run reads the documents twice, proposes the change set and, with auto-apply, applies it.
func (p *profiler) Run(ctx context.Context, docIDs []string, runID, author string) (*Result, error) {
	if author == "" {
		author = "discovery"
	}
	o, err := p.reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	if err := p.loadRules(ctx); err != nil {
		return nil, err
	}
	dxs, err := p.Gather(ctx, p.backend, docIDs, o)
	if err != nil {
		return nil, err
	}
	p.build(ctx, dxs, o)
	added := 0
	if p.pp.SecondReading && p.err == nil {
		if added, err = p.readAgain(ctx, dxs, docIDs, o); err != nil {
			return nil, err
		}
		if added > 0 {
			p.build(ctx, dxs, o)
		}
	}
	if p.err != nil {
		return nil, p.err
	}
	stats := p.stats()
	stats["second_reading"] = added
	return p.proposer().propose(ctx, o, p.Ops(ctx, o), proposal{algorithm: "profile", documents: len(docIDs),
		runID: runID, author: author, stats: stats})
}

// build makes the classes, their hierarchy and the properties from what was read.
func (p *profiler) build(ctx context.Context, dxs []*DocExtraction, o *registry.Ontology) {
	p.dxs, p.split = dxs, nil
	p.observe(dxs)
	p.profileClasses(ctx, o)
	p.hierarchy(ctx)
	if p.pp.SplitSides {
		p.splitSides()
		p.observe(dxs)
	}
	p.properties(ctx, o)
}

// readAgain reads the documents with the draft ontology and adds what is new to the first reading. It returns how many
// facts and mentions that was.
func (p *profiler) readAgain(ctx context.Context, dxs []*DocExtraction, docIDs []string, o *registry.Ontology) (int,
	error) {
	draft := o.Copy()
	for _, it := range p.Ops(textutil.WithIDs(ctx, draftSeed), o) {
		_, err := draft.Apply(store.Normalize(it.op).(map[string]any), "agent")
		var oe *registry.OpError
		if err != nil && !errors.As(err, &oe) {
			return 0, err
		}
	}
	view, err := SchemaViewOf(ctx, draft, p.review, false, lexiconOf(dxs))
	if err != nil {
		return 0, err
	}
	prefetch(ctx, p.docs, p.backend, docIDs, view, false)
	added := 0
	for i, id := range docIDs {
		dx, err := ExtractDocument(ctx, p.docs, p.backend, id, view)
		if err != nil {
			return 0, err
		}
		added += dxs[i].add(dx) + p.link(dxs[i])
	}
	return added, nil
}

// link gives a thing its type where the draft has a class named like the fact. When "office" is a class, "office: Graz"
// says that Graz is an office, so the fact is a relation to it and no longer a text about its subject. It returns how
// many facts it changed.
func (p *profiler) link(dx *DocExtraction) int {
	n := 0
	for i, f := range dx.Facts {
		word, name := textutil.NormLabel(f.Predicate), f.target()
		if (f.HasObject && f.ObjectType != "") || p.t2c[word] == "" || !properName(name) {
			continue
		}
		if dtype, _ := knowledge.Normalize(name, f.Datatype); dtype != "string" {
			continue
		}
		c := *f
		c.Object, c.HasObject, c.ObjectType, c.Value, c.HasValue, c.Datatype = name, true, word, "", false, ""
		dx.Facts[i] = &c
		n++
	}
	return n
}

// properName tells whether a value reads as a name: it starts with a capital letter and says more than a word in
// capitals, which is a code.
func properName(v string) bool {
	r, _ := utf8.DecodeRuneInString(v)
	return unicode.IsUpper(r) && strings.ToUpper(v) != v
}

// readKey identifies a fact of a document whichever reading it comes from: two readings may quote it differently.
type readKey struct{ subject, pred, target, status string }

// readKeyOf is a fact's key.
func readKeyOf(f *RawFact) readKey {
	return readKey{textutil.EntityKey(f.Subject), knowledge.PredKey(f.Predicate), textutil.EntityKey(f.target()),
		f.Status}
}

// add takes over the facts and mentions of another reading of the same document that this one lacks, and the types it
// gives to mentions that had none. It returns how many there were.
func (dx *DocExtraction) add(o *DocExtraction) int {
	n := 0
	facts := map[readKey]bool{}
	for _, f := range dx.Facts {
		facts[readKeyOf(f)] = true
	}
	for _, f := range o.Facts {
		if !facts[readKeyOf(f)] {
			facts[readKeyOf(f)] = true
			dx.Facts = append(dx.Facts, f)
			n++
		}
	}
	at := map[[2]int]int{}
	for i, m := range dx.Mentions {
		at[[2]int{m.Start, m.End}] = i
	}
	for _, m := range o.Mentions {
		i, ok := at[[2]int{m.Start, m.End}]
		switch {
		case !ok:
			dx.Mentions = append(dx.Mentions, m)
			n++
		case dx.Mentions[i].TypeLabel == "" && m.TypeLabel != "":
			dx.Mentions[i].TypeLabel = m.TypeLabel
			n++
		}
	}
	return n
}

// Relation profiles. A type word's profile is the set of relations and attributes its instances take part in, and on
// which side, each weighted by how much more often than chance the two go together (positive pointwise mutual
// information). The share of one word's profile that another also has (Weeds precision) says how well the first fits
// under the second. High in both directions means one class, even when the two words never name the same thing.

// profile is the weight of each relation side a type word takes part in.
type profile map[string]float64

// within is the share of a's profile that b also has, 0 for an empty profile.
func (a profile) within(b profile) float64 {
	var both, all float64
	for _, f := range basic.SortedKeys(a) {
		all += a[f]
		if b[f] > 0 {
			both += a[f]
		}
	}
	if all == 0 {
		return 0
	}
	return both / all
}

// profiles are the profiles of some type words. A side counts once an instance, and only from two instances on.
func (p *profiler) profiles(words strset) map[string]profile {
	uses := map[string]map[string]strset{}
	see := func(ek, side string) {
		et := p.entType[ek]
		if et == nil {
			return
		}
		for _, w := range et.keys {
			if !words[w] {
				continue
			}
			if uses[w] == nil {
				uses[w] = map[string]strset{}
			}
			if uses[w][side] == nil {
				uses[w][side] = strset{}
			}
			uses[w][side][ek] = true
		}
	}
	for k, o := range p.rels {
		for q := range o.anyPairs {
			see(q[0], baseKey(k)+" >")
			see(q[1], "> "+baseKey(k))
		}
	}
	for k, o := range p.atts {
		for q := range o.anyPairs {
			see(q[0], baseKey(k)+" =")
		}
	}
	return weigh(uses)
}

// weigh turns the uses of each word into its profile.
func weigh(uses map[string]map[string]strset) map[string]profile {
	byWord, bySide, all := map[string]float64{}, map[string]float64{}, 0.0
	for w, sides := range uses {
		for s, inst := range sides {
			n := float64(len(inst))
			byWord[w], bySide[s], all = byWord[w]+n, bySide[s]+n, all+n
		}
	}
	out := map[string]profile{}
	for w, sides := range uses {
		out[w] = profile{}
		for s, inst := range sides {
			n := float64(len(inst))
			if v := math.Log(n * all / (byWord[w] * bySide[s])); n >= 2 && v > 0 {
				out[w][s] = v
			}
		}
	}
	return out
}

// likePair is two type words and how alike their profiles are: the smaller of the two shares.
type likePair struct {
	a, b string
	like float64
}

// profileClasses clusters the candidate type words into classes: by what the sources state, by the instances they
// share, and by their profiles.
func (p *profiler) profileClasses(ctx context.Context, o *registry.Ontology) {
	g := p.groupWords(ctx, o)
	p.joinProfiles(ctx, g)
	g.finish(ctx)
}

// joinProfiles joins the words with like profiles, the most alike first. A group stays together only when each of its
// words is like each word of the other.
func (p *profiler) joinProfiles(ctx context.Context, g *wordGroups) {
	profs := p.profiles(g.cand)
	like := map[[2]string]float64{}
	var pairs []likePair
	words := basic.SortedKeys(profs)
	for i, a := range words {
		for _, b := range words[i+1:] {
			v := 0.0
			if !p.told(a, b) {
				if !p.comparable(a, b, profs) {
					continue
				}
				v = min(profs[a].within(profs[b]), profs[b].within(profs[a]))
			}
			like[[2]string{a, b}], like[[2]string{b, a}] = v, v
			if v >= p.pp.AskProfile && !g.hinted[[2]string{a, b}] && p.mayMerge(a, b) {
				pairs = append(pairs, likePair{a, b, v})
			}
		}
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].like > pairs[j].like })
	for _, q := range pairs {
		if !g.same(q.a, q.b) && p.linked(g, q, like) && p.one(ctx, q) {
			g.union(q.a, q.b, false)
		}
	}
}

// told tells whether two words are known to be two kinds, however alike their profiles are. "auto policy" and "home
// policy" differ in what sets them apart from other policies. And words that share a good part of their instances were
// already compared by those, so if they are still apart, one is broader than the other.
func (p *profiler) told(a, b string) bool {
	wa, wb := strings.Fields(a), strings.Fields(b)
	if len(wa) > 0 && len(wb) > 0 && wa[len(wa)-1] == wb[len(wb)-1] {
		return true
	}
	ia, ib := p.types[a].inst, p.types[b].inst
	return float64(ia.inter(ib)) > p.pp.SharedInstances*float64(min(len(ia), len(ib)))
}

// comparable tells whether two words have profiles with enough in them to be compared.
func (p *profiler) comparable(a, b string, profs map[string]profile) bool {
	return min(len(profs[a]), len(profs[b])) >= p.pp.MinRelations &&
		min(len(p.types[a].inst), len(p.types[b].inst)) >= p.pp.MinUses
}

// linked tells whether every word of a's group is like every word of b's.
func (p *profiler) linked(g *wordGroups, q likePair, like map[[2]string]float64) bool {
	for _, a := range g.membersOf(q.a) {
		for _, b := range g.membersOf(q.b) {
			if v, ok := like[[2]string{a, b}]; (ok && v < p.pp.AskProfile) || !p.mayMerge(a, b) {
				return false
			}
		}
	}
	return true
}

// one asks the backend whether two words are one class. A clear likeness needs no yes, only no clear no.
func (p *profiler) one(ctx context.Context, q likePair) bool {
	v, c := p.same(ctx, p.card(q.a), p.card(q.b))
	if v == "same" && c >= 0.8 {
		return true
	}
	return q.like >= p.pp.SameProfile && v == "different" && c < 0.8
}

// rootOf is the topmost class over an entity's, "?" when it has none.
func (d *Discovery) rootOf(ek string) string {
	c := d.etype(ek)
	if c == "" {
		return "?"
	}
	if up := d.anc(c); len(up) > 0 {
		return up[len(up)-1]
	}
	return c
}

// sidesKey names the topmost classes a pair connects.
func (d *Discovery) sidesKey(p pair) string {
	return d.rootOf(p[0]) + ">" + d.rootOf(p[1])
}

// splitSides finds the relations that connect kinds with no common parent, such as "located in" for buildings and for
// companies. Each such pair of kinds with enough support becomes a relation of its own, and the rest stays together.
func (p *profiler) splitSides() {
	split := map[string]strset{}
	for k, o := range p.rels {
		n, docs := map[string]int{}, map[string]strset{}
		for q, ds := range o.pairs {
			s := p.sidesKey(q)
			if docs[s] == nil {
				docs[s] = strset{}
			}
			n[s]++
			docs[s].union(ds)
		}
		own := strset{}
		for s := range n {
			if !strings.Contains(s, "?") && n[s] >= p.pp.MinPairs && len(docs[s]) >= p.pp.MinDocs {
				own[s] = true
			}
		}
		if len(own) > 1 {
			split[k] = own
		}
	}
	p.split = split
}

// splitKey is the key a pair of a relation is counted under: the relation's own, or one for the kinds the pair connects
// when the relation was split and they have a part of their own.
func (d *Discovery) splitKey(key string, p pair) string {
	own := d.split[key]
	if own == nil {
		return key
	}
	if s := d.sidesKey(p); own[s] {
		return key + "#" + s
	}
	return key
}

// bindSplit ties a relation that was split by what it connects to the existing one of that name between the same
// classes, or to none. The name alone would tie all of them to one property.
func (d *Discovery) bindSplit(c *prop, o *registry.Ontology) {
	if c.kind != "object" || d.split[strings.SplitN(c.members[0], "#", 2)[0]] == nil {
		return
	}
	c.bound, c.boundInv = "", false
	dom, rng := d.cl[c.domain], d.cl[c.rng]
	if dom == nil || rng == nil || dom.bound == "" || rng.bound == "" {
		return
	}
	for _, p := range o.ActiveProperties("") {
		if p.Kind != "object" || p.Domain != dom.bound || p.Range != rng.bound {
			continue
		}
		for _, lab := range append([]string{p.Label}, p.Aliases...) {
			if knowledge.PredKey(lab) == knowledge.PredKey(c.label) {
				c.bound = p.ID
				return
			}
		}
	}
}

// The predicate pass over a long list. A model answers for every row, so an answer grows with the corpus until it no
// longer fits. A long list is therefore cut into batches of rows that connect the same kinds of things, and a second
// round compares one row per group, so that groups from different batches still meet.

// canonBatch is how many predicate wordings one request holds at most.
const canonBatch = 200

// canonLong is CanonPredicates for a list of any length. A list that fits in one request is asked as it is.
func (d *Discovery) canonLong(ctx context.Context, cons Consolidator, preds []PredWording,
	sample int) map[string]PredCanon {
	if len(preds) <= canonBatch {
		return d.canonBatches(ctx, cons, [][]PredWording{preds}, sample)
	}
	rows := slices.Clone(preds)
	slices.SortStableFunc(rows, func(a, b PredWording) int {
		return cmp.Or(cmp.Compare(a.SubjectType, b.SubjectType), cmp.Compare(a.ObjectType, b.ObjectType),
			cmp.Compare(a.Label, b.Label))
	})
	first := d.canonBatches(ctx, cons, batches(rows), sample)
	heads := groupHeads(rows, first)
	slices.SortStableFunc(heads, func(a, b PredWording) int {
		return cmp.Or(cmp.Compare(a.ObjectType, b.ObjectType), cmp.Compare(a.Label, b.Label),
			cmp.Compare(a.SubjectType, b.SubjectType))
	})
	return throughHeads(first, d.canonBatches(ctx, cons, batches(heads), sample))
}

// batches cuts rows into requests of about the same size.
func batches(rows []PredWording) [][]PredWording {
	n := (len(rows) + canonBatch - 1) / canonBatch
	out := make([][]PredWording, 0, n)
	for i := range n {
		out = append(out, rows[i*len(rows)/n:(i+1)*len(rows)/n])
	}
	return out
}

// canonBatches asks about every batch at the same time. With more than one, the canonical wording carries the number of
// its batch, because the same words from two batches were not compared.
func (d *Discovery) canonBatches(ctx context.Context, cons Consolidator, lists [][]PredWording,
	sample int) map[string]PredCanon {
	answers := make([]map[string]PredCanon, len(lists))
	parallel(len(lists), len(lists), func(i int) {
		res, err := cons.CanonPredicates(ctx, lists[i], sample)
		d.fail(err)
		answers[i] = res
	})
	if len(lists) == 1 {
		return answers[0]
	}
	out := map[string]PredCanon{}
	for i, res := range answers {
		for k, pc := range res {
			pc.Canonical = fmt.Sprintf("%s#%d", pc.Canonical, i)
			out[k] = pc
		}
	}
	return out
}

// groupHeads gives one row per group of a first round: its most frequent wording that reads in the direction of the
// group, with the facts of all.
func groupHeads(rows []PredWording, first map[string]PredCanon) []PredWording {
	best, facts := map[string]PredWording{}, map[string]int{}
	for _, p := range rows {
		pc, ok := first[p.Key]
		if !ok {
			continue
		}
		facts[pc.Canonical] += p.N
		b, seen := best[pc.Canonical]
		turned := seen && first[b.Key].Inverse
		if !seen || (turned && !pc.Inverse) || (turned == pc.Inverse && p.N > b.N) {
			best[pc.Canonical] = p
		}
	}
	out := make([]PredWording, 0, len(best))
	for _, c := range basic.SortedKeys(best) {
		out = append(out, best[c])
		out[len(out)-1].N = facts[c]
	}
	return out
}

// throughHeads joins two rounds: a wording belongs where the row that stood for its group went. A group whose row got
// no answer stays as the first round made it.
func throughHeads(first, second map[string]PredCanon) map[string]PredCanon {
	head := map[string]string{}
	for _, k := range basic.SortedKeys(second) {
		head[first[k].Canonical] = k
	}
	out := make(map[string]PredCanon, len(first))
	for k, pc := range first {
		if h, ok := head[pc.Canonical]; ok {
			to := second[h]
			pc = PredCanon{Canonical: "2:" + to.Canonical, SingleValued: to.SingleValued,
				Inverse: pc.Inverse != (first[h].Inverse != to.Inverse)}
		}
		out[k] = pc
	}
	return out
}

// Observations: which type words name which instances, which predicates connect which pairs (or carry which
// values), and the hints the sources state. With a consolidating backend the vocabulary is first consolidated in
// two global passes, and a predicate's observation key carries its type signature.

// sigType is the type of one side of a predicate's signature: "?" for none or a dropped word, "value" for a
// literal type word, else its canonical word.
func (d *Discovery) sigType(label string) string {
	k := textutil.NormLabel(label)
	if k == "" || d.droppedTypes[k] {
		return "?"
	}
	if d.literalTypes[k] {
		return "value"
	}
	if c, ok := d.typeCanon[k]; ok {
		return c
	}
	return k
}

// pkey is the observation key of a fact's predicate, empty for a type statement.
func (d *Discovery) pkey(f *RawFact) string {
	key := knowledge.PredKey(f.Predicate)
	if key == "" || typeStatement(key) {
		return ""
	}
	if strings.HasPrefix(f.Quote, "|") && f.SubjectType != "" {
		key += "@" + textutil.NormLabel(f.SubjectType)
	}
	if d.sigKeys {
		ot := f.Datatype
		if f.HasObject {
			ot = d.sigType(f.ObjectType)
		} else if ot == "" {
			ot = "value"
		}
		key += "#" + d.sigType(f.SubjectType) + ">" + ot
	}
	return key
}

// observe collects what the readings say about types, entities, predicates and hints.
func (d *Discovery) observe(dxs []*DocExtraction) {
	d.types, d.surface, d.entType = map[string]*typeObs{}, map[string]*counter[string]{}, map[string]*counter[string]{}
	d.entSaid = map[string]*counter[string]{}
	d.rels, d.atts, d.hints = map[string]*predObs{}, map[string]*predObs{}, nil
	subjects := strset{}
	for _, dx := range dxs {
		d.observeTypes(dx, subjects)
	}
	typed := strset{}
	for k := range d.entType {
		typed[k] = true
	}
	for _, dx := range dxs {
		for _, f := range dx.Facts {
			d.observeFact(dx, f, typed, subjects)
		}
	}
	for _, o := range d.rels {
		o.ev = topEvidence(o.ev)
	}
	for _, o := range d.atts {
		o.ev = topEvidence(o.ev)
	}
	for _, t := range d.types {
		t.ev = topEvidence(t.ev)
	}
}

// observeTypes records the typed mentions, the subjects and the hints of one document.
func (d *Discovery) observeTypes(dx *DocExtraction, subjects strset) {
	for _, m := range dx.Mentions {
		if m.Pronoun {
			continue
		}
		ek := textutil.EntityKey(m.Text)
		d.surf(ek).add(m.Text, 1)
		if m.TypeLabel != "" {
			d.typeEv(m.TypeLabel, ek, dx, m.Start, m.End, m.Text)
			if !m.Speaker {
				d.saidOf(ek, m.TypeLabel)
			}
		}
	}
	for _, f := range dx.Facts {
		d.observeSubject(f, subjects)
		sides := [][2]string{{f.Subject, f.SubjectType}}
		if f.HasObject {
			sides = append(sides, [2]string{f.Object, f.ObjectType})
		}
		for _, s := range sides {
			d.saidOf(textutil.EntityKey(s[0]), s[1])
			if _, seen := d.entType[textutil.EntityKey(s[0])]; s[0] != "" && s[1] != "" && !seen {
				d.typeEv(s[1], textutil.EntityKey(s[0]), dx, f.Start, f.End, f.Quote)
			}
		}
	}
	for _, h := range dx.Hints {
		ev := evRow{"doc_id": dx.DocID, "start": h.Start, "end": h.End, "quote": h.Quote}
		if h.Kind == "definition" {
			t := d.typesGet(textutil.NormLabel(h.A))
			t.labels.add(strings.ToLower(h.A), 3)
			if t.definition == "" {
				t.definition = h.B
			}
			t.docs[dx.DocID] = true
			t.ev = append(t.ev, ev)
			continue
		}
		ev["b_label"] = strings.ToLower(h.B)
		d.hints = append(d.hints, hint{h.Kind, textutil.NormLabel(h.A), textutil.NormLabel(h.B), ev})
	}
}

// observeSubject records what a fact is about, and when it was read from a table, that a row is about it.
func (d *Discovery) observeSubject(f *RawFact, subjects strset) {
	k := textutil.EntityKey(f.Subject)
	subjects[k] = true
	d.surf(k).add(f.Subject, 0)
	if tk := textutil.NormLabel(f.SubjectType); tk != "" && !d.literalTypes[tk] && strings.HasPrefix(f.Quote, "|") {
		d.typesGet(tk).rows[k] = true
	}
}

// objectOf is the key of the thing a fact relates its subject to, and whether there is one. An object that nothing else
// says anything about is a value, and a value that has a type elsewhere is a thing.
func objectOf(f *RawFact, typed, subjects strset) (string, bool) {
	if f.HasObject {
		k := textutil.EntityKey(f.Object)
		return k, typed[k] || subjects[k]
	}
	if k := textutil.EntityKey(f.Value); f.Datatype == "" && typed[k] {
		return k, true
	}
	return "", false
}

// observeFact records one fact under its predicate key, as a relation or an attribute.
func (d *Discovery) observeFact(dx *DocExtraction, f *RawFact, typed, subjects strset) {
	sk := textutil.EntityKey(f.Subject)
	ok, isRel := objectOf(f, typed, subjects)
	key := d.pkey(f)
	if key == "" {
		return
	}
	if isRel {
		key = d.splitKey(key, pair{sk, ok})
	}
	asserted := f.Status == "asserted"
	var o *predObs
	if isRel {
		o = getObs(d.rels, key)
		p := pair{sk, ok}
		o.anyPairs[p] = true
		if asserted {
			o.addPair(p, dx.DocID)
			addSD(o.bySD, pair{sk, dx.DocID}, ok)
		}
	} else {
		o = getObs(d.atts, key)
		raw := f.Value
		if f.HasObject {
			raw = f.Object
		}
		dtype, norm := knowledge.Normalize(raw, f.Datatype)
		o.dtypes.add(dtype, 1)
		p := pair{sk, norm}
		o.anyPairs[p] = true
		if asserted {
			o.addPair(p, dx.DocID)
			addSD(o.bySD, pair{sk, dx.DocID}, norm)
		}
	}
	lw := strings.ToLower(f.Predicate)
	if asserted {
		o.labels.add(lw, 1)
	} else {
		o.labels.add(lw, 0)
	}
	o.docs[dx.DocID] = true
	if asserted {
		ev := evidenceOf(dx, f)
		o.ev = append(o.ev, evRow{"doc_id": ev.DocID, "revision": ev.Revision, "start": ev.Start, "end": ev.End,
			"quote": ev.Quote, "speaker": basic.NilIfBlank(ev.Speaker), "context": ev.Context})
	}
}

// getObs returns the observation of a key, adding it when new.
func getObs(m map[string]*predObs, k string) *predObs {
	o, ok := m[k]
	if !ok {
		o = newPredObs()
		m[k] = o
	}
	return o
}

// addSD adds a value to a subject-document set.
func addSD(m map[pair]strset, k pair, v string) {
	if m[k] == nil {
		m[k] = strset{}
	}
	m[k][v] = true
}

// topEvidence keeps the three shortest quotes, so the evidence is the same in any document order.
func topEvidence(ev []evRow) []evRow {
	sort.SliceStable(ev, func(i, j int) bool {
		qi, qj := ev[i]["quote"].(string), ev[j]["quote"].(string)
		if utf8.RuneCountInString(qi) != utf8.RuneCountInString(qj) {
			return utf8.RuneCountInString(qi) < utf8.RuneCountInString(qj)
		}
		if qi != qj {
			return qi < qj
		}
		return ev[i]["start"].(int) < ev[j]["start"].(int)
	})
	if len(ev) > 3 {
		return ev[:3]
	}
	return ev
}

// saidOf counts a type word that the text itself gives an entity.
func (d *Discovery) saidOf(ek, label string) {
	if ek == "" || label == "" {
		return
	}
	if d.entSaid[ek] == nil {
		d.entSaid[ek] = newCounter[string]()
	}
	d.entSaid[ek].add(textutil.NormLabel(label), 1)
}

// typeEv records that an entity carries a type word.
func (d *Discovery) typeEv(label, ek string, dx *DocExtraction, start, end int, quote string) {
	tk := textutil.NormLabel(label)
	if tk == "" || d.literalTypes[tk] {
		return
	}
	t := d.typesGet(tk)
	t.labels.add(strings.ToLower(label), 1)
	t.inst[ek] = true
	t.docs[dx.DocID] = true
	c, ok := d.entType[ek]
	if !ok {
		c = newCounter[string]()
		d.entType[ek] = c
	}
	c.add(tk, 1)
	t.ev = append(t.ev, evRow{"doc_id": dx.DocID, "start": start, "end": end, "quote": quote})
}

// canonicalize asks a consolidating backend, in two global passes, which type words and which predicate wordings
// mean the same thing. The answers add merge edges, parent hints and literal-valued type words, evidence
// thresholds still apply.
func (d *Discovery) canonicalize(ctx context.Context, dxs []*DocExtraction, samples []int) {
	d.typeCanon, d.typeParent = map[string]string{}, map[string]string{}
	d.literalTypes, d.droppedTypes = strset{}, strset{}
	d.predCanon, d.predSingle = map[string]predCanon{}, map[string]bool{}
	cons, ok := d.backend.(Consolidator)
	d.sigKeys = ok
	if !ok {
		return
	}
	idx := samples
	if idx == nil {
		for i := range max(1, cons.ConsensusSamples()) {
			idx = append(idx, i)
		}
	}
	need := len(idx)/2 + 1
	d.canonTypes(ctx, cons, dxs, idx, need)
	d.canonPreds(ctx, cons, dxs, idx, need)
}

// The two global consolidation passes of a model backend: every type word (class, literal value or noise, its
// canonical word and parent) and every predicate wording by type signature (its canonical wording, direction and
// whether it is single-valued). With several samples a majority decides.

// typeVocabulary lists every type word with its instances, labels and examples.
func typeVocabulary(dxs []*DocExtraction) (map[string]strset, []TypeWord) {
	tinst := map[string]strset{}
	tlab := map[string]*counter[string]{}
	tex := map[string]*counter[string]{}
	see := func(label, name string) {
		k := textutil.NormLabel(label)
		if k == "" || name == "" {
			return
		}
		if tinst[k] == nil {
			tinst[k], tlab[k], tex[k] = strset{}, newCounter[string](), newCounter[string]()
		}
		tinst[k][textutil.EntityKey(name)] = true
		tlab[k].add(strings.ToLower(label), 1)
		tex[k].add(name, 1)
	}
	for _, dx := range dxs {
		for _, m := range dx.Mentions {
			if !m.Pronoun {
				see(m.TypeLabel, m.Text)
			}
		}
		for _, f := range dx.Facts {
			see(f.SubjectType, f.Subject)
			if f.HasObject {
				see(f.ObjectType, f.Object)
			}
		}
	}
	var types []TypeWord
	for _, k := range basic.SortedKeys(tinst) {
		ex := byCount(tex[k])
		if len(ex) > 4 {
			ex = ex[:4]
		}
		types = append(types, TypeWord{Label: byCount(tlab[k])[0], Key: k, N: len(tinst[k]), Examples: ex})
	}
	return tinst, types
}

// byCount lists a counter's keys by count, then text.
func byCount(c *counter[string]) []string {
	keys := append([]string(nil), c.keys...)
	sort.SliceStable(keys, func(i, j int) bool {
		if c.n[keys[i]] != c.n[keys[j]] {
			return c.n[keys[i]] > c.n[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// majority is the value with the most votes when it has at least need of them.
func majority(c *counter[string], need int) (string, bool) {
	k, n, ok := c.top()
	return k, ok && int(n) >= need
}

// typeVotes are the votes of the samples on the type words.
type typeVotes struct {
	kind, parent map[string]*counter[string]
	head         *counter[string]
	co           map[[2]string]int
}

// vote adds one sample's answer.
func (v *typeVotes) vote(res map[string]TypeCanon, byLabel map[string]string, tinst map[string]strset) {
	grp := map[string][]string{}
	for _, lab := range basic.SortedKeys(res) {
		tc := res[lab]
		k, ok := byLabel[lab]
		if !ok {
			continue
		}
		ck, pk := textutil.NormLabel(tc.Canonical), textutil.NormLabel(tc.Parent)
		if v.kind[k] == nil {
			v.kind[k] = newCounter[string]()
		}
		v.kind[k].add(tc.Kind, 1)
		if tc.Kind != "class" {
			continue
		}
		h := k
		if _, ok := tinst[ck]; ok {
			h = ck
		}
		grp[h] = append(grp[h], k)
		v.head.add(h, 1)
		if _, ok := tinst[pk]; ok && pk != "" {
			if v.parent[k] == nil {
				v.parent[k] = newCounter[string]()
			}
			v.parent[k].add(pk, 1)
		}
	}
	for _, ms := range grp {
		for _, x := range ms {
			for _, y := range ms {
				if x < y {
					v.co[[2]string{x, y}]++
				}
			}
		}
	}
}

// canonTypes runs the type pass and keeps what a majority agrees on.
func (d *Discovery) canonTypes(ctx context.Context, cons Consolidator, dxs []*DocExtraction, idx []int, need int) {
	tinst, types := typeVocabulary(dxs)
	if len(types) == 0 {
		return
	}
	byLabel := map[string]string{}
	for _, t := range types {
		byLabel[t.Label] = t.Key
	}
	v := &typeVotes{kind: map[string]*counter[string]{}, parent: map[string]*counter[string]{},
		head: newCounter[string](), co: map[[2]string]int{}}
	for _, res := range samplesOf(idx, func(i int) map[string]TypeCanon {
		r, err := cons.CanonTypes(ctx, types, i)
		d.fail(err)
		return r
	}) {
		v.vote(res, byLabel, tinst)
	}
	kindOf := map[string]string{}
	for k, c := range v.kind {
		if w, ok := majority(c, need); ok {
			kindOf[k] = w
			switch w {
			case "drop":
				d.droppedTypes[k] = true
			case "value":
				d.literalTypes[k] = true
			}
		}
	}
	headOf := d.typeHeads(tinst, v, kindOf, need)
	for _, k := range basic.SortedKeys(v.parent) {
		par, ok := majority(v.parent[k], need)
		if ok && kindOf[k] == "class" && orSelf(headOf, par) != orSelf(headOf, k) {
			d.typeParent[k] = par
		}
	}
}

// typeHeads groups the type words a majority puts together and names each group by its most voted word.
func (d *Discovery) typeHeads(tinst map[string]strset, v *typeVotes, kindOf map[string]string,
	need int) map[string]string {
	tg := newGroups[string]()
	for _, k := range basic.SortedKeys(tinst) {
		tg.add(k)
	}
	pairs := make([][2]string, 0, len(v.co))
	for p := range v.co {
		pairs = append(pairs, p)
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	for _, p := range pairs {
		if v.co[p] >= need && kindOf[p[0]] == "class" && kindOf[p[1]] == "class" {
			tg.union(p[0], p[1], false)
		}
	}
	headOf := map[string]string{}
	for _, g := range tg.each() {
		ms := append([]string(nil), g.keys...)
		sort.SliceStable(ms, func(i, j int) bool {
			hi, hj := v.head.get(ms[i]), v.head.get(ms[j])
			if hi != hj {
				return hi > hj
			}
			if len(tinst[ms[i]]) != len(tinst[ms[j]]) {
				return len(tinst[ms[i]]) > len(tinst[ms[j]])
			}
			return ms[i] < ms[j]
		})
		for _, m := range g.keys {
			headOf[m] = ms[0]
			if m != ms[0] {
				d.typeCanon[m] = ms[0]
			}
		}
	}
	return headOf
}

// orSelf is m[k], k itself when absent.
func orSelf(m map[string]string, k string) string {
	if v, ok := m[k]; ok {
		return v
	}
	return k
}

// samplesOf runs one consolidation pass per sample at the same time and returns the answers in order.
func samplesOf[T any](idx []int, fn func(i int) T) []T {
	out := make([]T, len(idx))
	parallel(len(idx), len(idx), func(j int) { out[j] = fn(idx[j]) })
	return out
}

// predVocabulary lists every predicate wording by its signature key.
func (d *Discovery) predVocabulary(dxs []*DocExtraction) []PredWording {
	type acc struct {
		w      PredWording
		labels *counter[string]
	}
	preds := map[string]*acc{}
	for _, dx := range dxs {
		for _, f := range dx.Facts {
			k := d.pkey(f)
			if k == "" {
				continue
			}
			a, ok := preds[k]
			if !ok {
				sig := strings.SplitN(strings.SplitN(k, "#", 2)[1], ">", 2)
				a = &acc{w: PredWording{Key: k, Example: f.Quote, SubjectType: sig[0], ObjectType: sig[1]},
					labels: newCounter[string]()}
				preds[k] = a
			}
			a.labels.add(strings.ToLower(f.Predicate), 1)
			a.w.N++
			if q := f.Quote; utf8.RuneCountInString(q) < utf8.RuneCountInString(a.w.Example) ||
				(utf8.RuneCountInString(q) == utf8.RuneCountInString(a.w.Example) && q < a.w.Example) {
				a.w.Example = q
			}
		}
	}
	var out []PredWording
	for _, k := range basic.SortedKeys(preds) {
		a := preds[k]
		a.w.Label = byCount(a.labels)[0]
		out = append(out, a.w)
	}
	return out
}

// predMember is one predicate of a reading's group and whether the reading inverts it.
type predMember struct {
	k   string
	inv bool
}

// canonPreds runs the predicate pass and keeps the groups and directions a majority agrees on.
func (d *Discovery) canonPreds(ctx context.Context, cons Consolidator, dxs []*DocExtraction, idx []int, need int) {
	plist := d.predVocabulary(dxs)
	if len(plist) == 0 {
		return
	}
	pco := map[[2]string]*[2]int{}
	single := map[string]*[2]int{}
	for _, res := range samplesOf(idx, func(i int) map[string]PredCanon {
		return d.canonLong(ctx, cons, plist, i)
	}) {
		countPredReading(res, pco, single)
	}
	pg := newGroups[string]()
	for _, p := range plist {
		pg.add(p.Key)
	}
	unionPreds(pg, pco, need)
	for _, root := range pg.roots() {
		g := pg.mem[root]
		for _, m := range g.keys {
			d.predCanon[m] = predCanon{root, g.flip[m]}
		}
	}
	for k, v := range single {
		d.predSingle[k] = v[1] >= need
	}
}

// countPredReading adds one reading's co-grouped predicate pairs (by relative direction) and its
// single-valued votes to the tallies.
func countPredReading(res map[string]PredCanon, pco map[[2]string]*[2]int, single map[string]*[2]int) {
	grp := map[string][]predMember{}
	for _, k := range basic.SortedKeys(res) {
		pc := res[k]
		grp[pc.Canonical] = append(grp[pc.Canonical], predMember{k, pc.Inverse})
		if single[k] == nil {
			single[k] = &[2]int{}
		}
		single[k][basic.Bit(pc.SingleValued)]++
	}
	for _, ms := range grp {
		for _, x := range ms {
			for _, y := range ms {
				if x.k < y.k {
					p := [2]string{x.k, y.k}
					if pco[p] == nil {
						pco[p] = &[2]int{}
					}
					pco[p][basic.Bit(x.inv != y.inv)]++
				}
			}
		}
	}
}

// unionPreds joins the predicate pairs enough readings grouped, in the direction most of them chose.
func unionPreds(pg *groups[string], pco map[[2]string]*[2]int, need int) {
	keys := make([][2]string, 0, len(pco))
	for p := range pco {
		keys = append(keys, p)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	for _, p := range keys {
		v := pco[p]
		flip, n := false, v[0]
		if v[1] > v[0] {
			flip, n = true, v[1]
		}
		if v[0]+v[1] >= need && n >= need {
			pg.union(p[0], p[1], flip)
		}
	}
}

// Classes: which type words are candidates, which name the same concept (stated synonyms, instance containment,
// embedding neighbours the backend confirms, the backend's own consolidation, groups that share most instances,
// reviewers' must-merge rules), and the is-a hierarchy between the clusters (stated subclasses and genus words, the
// backend's parents, the cover rule and head nouns), each parent confirmed by the backend.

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

// Properties: predicate wordings clustered by the pairs they connect (in either direction for relations) and by
// the backend's consolidation, summarised with their signature, bound to existing properties, merged when they
// have the same signature and mean the same, and finished with cardinality, aliases, datatype and definition.

// prop is one property candidate.
type prop struct {
	kind, label, bound, domain, rng, cardinality, datatype, definition string
	members                                                            []string
	flip                                                               map[string]bool
	labels                                                             map[string]string
	pairs                                                              map[pair]strset
	pairKeys                                                           []pair
	docs                                                               strset
	sigS, sigO, dtypes                                                 *counter[string]
	bySD                                                               map[pair]strset
	forms                                                              map[string]*counter[string]
	ev                                                                 []evRow
	boundInv, isKey                                                    bool
	aliases, extraAliases, enumValues                                  []string
	readings                                                           int
	pairVotes                                                          *counter[pair]
}

// addPair records a pair with the documents that state it.
func (c *prop) addPair(p pair, docs strset) {
	if _, ok := c.pairs[p]; !ok {
		c.pairs[p] = strset{}
		c.pairKeys = append(c.pairKeys, p)
	}
	c.pairs[p].union(docs)
}

// subjects lists the distinct subjects of a property's pairs.
func (c *prop) subjects() strset {
	out := strset{}
	for p := range c.pairs {
		out[p[0]] = true
	}
	return out
}

// baseKey is a predicate key without its signature and table tag.
func baseKey(k string) string {
	return strings.SplitN(strings.SplitN(k, "#", 2)[0], "@", 2)[0]
}

// labelCount is the number of asserted uses of a wording.
func labelCount(o *predObs) float64 {
	return o.labels.total()
}

// scoredPair is a candidate merge of two wordings.
type scoredPair struct {
	ratio float64
	agree int
	a, b  string
	flip  bool
}

// less orders candidate merges by each of their parts in turn.
func (s scoredPair) less(o scoredPair) bool {
	if s.ratio != o.ratio {
		return s.ratio < o.ratio
	}
	if s.agree != o.agree {
		return s.agree < o.agree
	}
	if s.a != o.a {
		return s.a < o.a
	}
	if s.b != o.b {
		return s.b < o.b
	}
	return !s.flip && o.flip
}

// clusterPreds groups the wordings that connect the same pairs, and the backend's consolidated groups.
func (d *Discovery) clusterPreds(ctx context.Context, obs map[string]*predObs, inverse bool) *groups[string] {
	g := newGroups[string]()
	var keys []string
	for _, k := range basic.SortedKeys(obs) {
		if !d.forbidProp[baseKey(k)] {
			keys = append(keys, k)
			g.add(k)
		}
	}
	var scored []scoredPair
	for i, a := range keys {
		if len(obs[a].pairs) == 0 {
			continue
		}
		for _, b := range keys[i+1:] {
			if len(obs[b].pairs) == 0 {
				continue
			}
			if best, ok := d.pairScore(obs[a], obs[b], a, b, inverse); ok {
				scored = append(scored, best)
			}
		}
	}
	d.unionCanon(g, keys, inverse)
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].less(scored[j]) })
	qs := make([]question, len(scored))
	for i, s := range scored {
		la, _, _ := obs[s.a].labels.top()
		lb, _, _ := obs[s.b].labels.top()
		qs[i] = question{a: s.a, b: s.b, flip: s.flip,
			cards: [2]ConceptCard{{Label: la, Kind: "property"}, {Label: lb, Kind: "property"}}}
	}
	d.join(ctx, g, qs, func(v string, sure float64) bool { return v != "different" || sure < 0.8 })
	return g
}

// pairScore scores two wordings by how often the subjects they share lead to the same objects.
func (d *Discovery) pairScore(oa, ob *predObs, a, b string, inverse bool) (scoredPair, bool) {
	var best scoredPair
	found := false
	flips := []bool{false}
	if inverse {
		flips = append(flips, true)
	}
	for _, flip := range flips {
		qb := map[pair]bool{}
		for p := range ob.pairs {
			if flip {
				p = pair{p[1], p[0]}
			}
			qb[p] = true
		}
		sa, sb := strset{}, strset{}
		agree := strset{}
		for p := range oa.pairs {
			sa[p[0]] = true
			if qb[p] {
				agree[p[0]] = true
			}
		}
		for p := range qb {
			sb[p[0]] = true
		}
		shared := sa.inter(sb)
		if len(agree) >= 2 && float64(len(agree))/float64(shared) >= d.p.PairOverlap {
			c := scoredPair{-float64(len(agree)) / float64(shared), -len(agree), a, b, flip}
			if !found || c.less(best) {
				best, found = c, true
			}
		}
	}
	return best, found
}

// unionCanon joins the wordings the backend put in one group, with their orientation.
func (d *Discovery) unionCanon(g *groups[string], keys []string, inverse bool) {
	type member struct {
		k    string
		flip bool
	}
	by := map[string][]member{}
	for _, k := range keys {
		if c, ok := d.predCanon[k]; ok {
			by[c.root] = append(by[c.root], member{k, c.flip && inverse})
		}
	}
	for _, root := range basic.SortedKeys(by) {
		ms := by[root]
		for _, m := range ms[1:] {
			g.union(ms[0].k, m.k, ms[0].flip != m.flip)
		}
	}
}

// propCard is the concept card of a property. With a consolidating backend it carries signature and usage.
func (d *Discovery) propCard(c *prop) ConceptCard {
	if !d.sigKeys {
		return ConceptCard{Label: c.label, Kind: "property"}
	}
	lab := func(k string) string {
		if cl, ok := d.cl[k]; ok {
			return cl.label
		}
		if k == "" {
			return "?"
		}
		return k
	}
	sig := "attribute of " + lab(c.domain)
	if c.kind == "object" {
		sig = "relates " + lab(c.domain) + " to " + lab(c.rng)
	}
	var ex []string
	for i, e := range c.ev {
		if i == 3 {
			break
		}
		q, _ := e["quote"].(string)
		ex = append(ex, upto(q, 140))
	}
	return ConceptCard{Label: c.label, Kind: "property", Definition: sig, Examples: ex}
}

// summarise turns each group of wordings into a property candidate.
func (d *Discovery) summarise(obs map[string]*predObs, g *groups[string], kind string) []*prop {
	var out []*prop
	for _, gm := range g.each() {
		ms := append([]string(nil), gm.keys...)
		sort.Strings(ms)
		canon := mostUsed(obs, ms)
		if d.sigKeys {
			var worded []string
			for _, m := range ms {
				if !strings.Contains(strings.SplitN(m, "#", 2)[0], "@") && labelCount(obs[m]) >= 2 {
					worded = append(worded, m)
				}
			}
			if len(worded) > 0 {
				canon = mostUsed(obs, worded)
			}
		}
		out = append(out, d.summariseOne(obs, gm, ms, canon, kind))
	}
	return out
}

// mostUsed is the wording used most, then the first in order.
func mostUsed(obs map[string]*predObs, ms []string) string {
	best := ms[0]
	for _, m := range ms[1:] {
		if labelCount(obs[m]) > labelCount(obs[best]) {
			best = m
		}
	}
	return best
}

// summariseOne builds one property candidate from its group.
func (d *Discovery) summariseOne(obs map[string]*predObs, gm *members[string], ms []string, canon,
	kind string) *prop {
	flip0 := gm.flip[canon]
	c := &prop{kind: kind, members: ms, flip: map[string]bool{}, labels: map[string]string{},
		pairs: map[pair]strset{}, docs: strset{}, sigS: newCounter[string](), sigO: newCounter[string](),
		dtypes: newCounter[string](), bySD: map[pair]strset{}, forms: map[string]*counter[string]{}}
	anyp := map[pair]bool{}
	for _, m := range ms {
		o := obs[m]
		fl := gm.flip[m] != flip0
		for _, p := range o.pairKeys {
			c.addPair(orient(p, fl), o.pairs[p])
		}
		for p := range o.anyPairs {
			anyp[orient(p, fl)] = true
		}
		if !fl {
			for k, v := range o.bySD {
				if c.bySD[k] == nil {
					c.bySD[k] = strset{}
				}
				c.bySD[k].union(v)
			}
		}
		c.docs.union(o.docs)
		c.dtypes.plus(o.dtypes)
		c.flip[m] = fl
		c.labels[m] = canonicalWording(o.labels)
		c.forms[m] = o.labels.clone()
		c.ev = append(c.ev, o.ev...)
	}
	for _, p := range sortedPairs(anyp) {
		if ts := d.etype(p[0]); ts != "" {
			c.sigS.add(ts, 1)
		}
		if kind == "object" {
			if to := d.etype(p[1]); to != "" {
				c.sigO.add(to, 1)
			}
		}
	}
	c.label = c.labels[canon]
	if len(c.ev) > 3 {
		c.ev = c.ev[:3]
	}
	return c
}

// orient swaps a pair when flipped.
func orient(p pair, flip bool) pair {
	if flip {
		return pair{p[1], p[0]}
	}
	return p
}

// sortedPairs lists a set of pairs in order.
func sortedPairs(m map[pair]bool) []pair {
	out := make([]pair, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	return out
}

// propIndex maps the labels and aliases of the existing properties to their ids.
type propIndex struct {
	obj  map[string]predCanon
	data map[string]string
}

// indexProps indexes the existing properties by predicate key (an alias starting with ~ is an inverse wording).
func indexProps(o *registry.Ontology) propIndex {
	ix := propIndex{obj: map[string]predCanon{}, data: map[string]string{}}
	for _, p := range o.ActiveProperties("") {
		for _, lab := range append([]string{p.Label}, p.Aliases...) {
			inv := strings.HasPrefix(lab, "~")
			if p.Kind == "object" {
				k := knowledge.PredKey(strings.TrimLeft(lab, "~"))
				if _, ok := ix.obj[k]; !ok {
					ix.obj[k] = predCanon{p.ID, inv}
				}
			} else if k := knowledge.PredKey(lab); ix.data[k] == "" {
				ix.data[k] = p.ID
			}
		}
	}
	return ix
}

// bind ties a candidate to an existing property one of its wordings names.
func (ix propIndex) bind(c *prop) {
	c.bound, c.boundInv = "", false
	for _, m := range c.members {
		mk := baseKey(m)
		if b, ok := ix.obj[mk]; c.kind == "object" && ok {
			c.bound, c.boundInv = b.root, b.flip != c.flip[m]
			return
		}
		if b, ok := ix.data[mk]; c.kind == "data" && ok {
			c.bound = b
			return
		}
	}
}

// properties builds the property candidates and keeps the supported ones.
func (d *Discovery) properties(ctx context.Context, o *registry.Ontology) {
	ix := indexProps(o)
	rel := d.summarise(d.rels, d.clusterPreds(ctx, d.rels, true), "object")
	att := d.summarise(d.atts, d.clusterPreds(ctx, d.atts, false), "data")
	var strong, weak []*prop
	for _, c := range append(rel, att...) {
		ix.bind(c)
		if c.sigS.size() > 0 {
			c.domain = d.lca(c.sigS)
		}
		if c.kind == "object" && c.sigO.size() > 0 {
			c.rng = d.lca(c.sigO)
		}
		d.bindSplit(c, o)
		if d.supported(c) || c.bound != "" {
			strong = append(strong, c)
		} else {
			weak = append(weak, c)
		}
	}
	strong = d.mergeSame(ctx, strong)
	strong, weak = d.newLinks(ctx, strong, weak)
	d.fallback(ctx, strong, weak)
	d.props = nil
	var open []undefined
	for _, c := range strong {
		d.finish(c)
		d.props = append(d.props, c)
		open = append(open, undefined{ConceptCard{Label: c.label, Kind: "property"}, quotes(c.ev), &c.definition})
	}
	d.defineAll(ctx, open)
}

// supported tells whether a candidate has enough pairs, documents and a signature.
func (d *Discovery) supported(c *prop) bool {
	tabular := false
	for _, m := range c.members {
		if strings.Contains(strings.SplitN(m, "#", 2)[0], "@") {
			tabular = true
		}
	}
	ok := len(c.pairs) >= d.p.MinPairs && (len(c.docs) >= d.p.MinDocs || tabular) && c.domain != "" &&
		(c.kind == "data" || c.rng != "")
	if c.kind == "data" {
		vals := strset{}
		for p := range c.pairs {
			vals[p[1]] = true
		}
		if len(c.subjects()) < d.p.MinPairs || len(vals) < 2 {
			return false
		}
	}
	return ok
}

// newLinks takes in relations that were stated rarely when they are the only link between two kinds of things. Without
// them no question about that link can be asked, while a rare wording for a link that is there says little new. Rare
// wordings of one link count together, and the one stated most often gives the name.
func (d *Discovery) newLinks(ctx context.Context, strong, weak []*prop) ([]*prop, []*prop) {
	left := slices.Clone(weak)
	slices.SortStableFunc(left, func(a, b *prop) int { return cmp.Compare(len(b.pairs), len(a.pairs)) })
	var rest []*prop
	for len(left) > 0 {
		w := left[0]
		left = left[1:]
		if w.kind != "object" || w.domain == "" || w.rng == "" || d.linked(w, strong) {
			rest = append(rest, w)
			continue
		}
		var others, like []*prop
		var cards [][2]ConceptCard
		for _, o := range left {
			if d.alignable(w, o) {
				like, cards = append(like, o), append(cards, [2]ConceptCard{d.propCard(w), d.propCard(o)})
			}
		}
		d.sameAhead(ctx, cards)
		pairs := maps.Clone(w.pairs)
		for _, o := range like {
			if !d.different(ctx, w, o) {
				others = append(others, o)
				maps.Copy(pairs, o.pairs)
			}
		}
		if len(pairs) < d.p.LinkPairs {
			rest = append(rest, w)
			continue
		}
		for _, o := range others {
			absorb(w, o)
		}
		left = slices.DeleteFunc(left, func(o *prop) bool { return slices.Contains(others, o) })
		strong = append(strong, w)
	}
	return strong, rest
}

// different tells whether the backend is sure that two relations are not the same.
func (d *Discovery) different(ctx context.Context, a, b *prop) bool {
	v, conf := d.same(ctx, d.propCard(a), d.propCard(b))
	return v == "different" && conf >= 0.8
}

// linked tells whether a relation already connects the two classes of a candidate, either way round.
func (d *Discovery) linked(w *prop, strong []*prop) bool {
	for _, s := range strong {
		if s.kind != "object" {
			continue
		}
		if d.under(w.domain, s.domain) && d.under(w.rng, s.rng) ||
			d.under(w.domain, s.rng) && d.under(w.rng, s.domain) {
			return true
		}
	}
	return false
}

// mergeSame merges candidates with the same signature that the backend (or their pairs) say are the same.
func (d *Discovery) mergeSame(ctx context.Context, strong []*prop) []*prop {
	merged, apart := map[int]bool{}, map[[2]int]bool{}
	for i, a := range strong {
		if merged[i] {
			continue
		}
		d.sameAhead(ctx, d.surePairs(strong, merged, apart))
		for j := i + 1; j < len(strong); j++ {
			b := strong[j]
			if merged[j] || !d.alignable(a, b) {
				continue
			}
			if d.sameProp(ctx, a, b) {
				absorb(a, b)
				merged[j] = true
			} else {
				apart[[2]int{i, j}] = true
			}
		}
	}
	var out []*prop
	for i, c := range strong {
		if !merged[i] {
			out = append(out, c)
		}
	}
	return out
}

// surePairs are the pairs that mergeSame will ask about whatever the answers to the open ones before them are. A
// candidate that may be merged by then is left out, and so is a second bound one for a candidate that is not bound.
func (d *Discovery) surePairs(strong []*prop, merged map[int]bool, apart map[[2]int]bool) [][2]ConceptCard {
	var out [][2]ConceptCard
	gone := maps.Clone(merged)
	for i, a := range strong {
		for j := i + 1; j < len(strong); j++ {
			b := strong[j]
			if gone[i] || gone[j] || apart[[2]int{i, j}] || !d.alignable(a, b) {
				continue
			}
			if gone[j] = true; a.bound != "" || b.bound == "" {
				out = append(out, [2]ConceptCard{d.propCard(a), d.propCard(b)})
			}
		}
	}
	return out
}

// alignable tells whether two candidates have one kind, not both a bound, and b's types under a's.
func (d *Discovery) alignable(a, b *prop) bool {
	if a.kind != b.kind || (a.bound != "" && b.bound != "") {
		return false
	}
	return d.under(a.domain, b.domain) && (a.kind == "data" || d.under(a.rng, b.rng))
}

// sameProp asks the backend whether two candidates are one property, falling back to their pairs.
func (d *Discovery) sameProp(ctx context.Context, a, b *prop) bool {
	v, conf := d.same(ctx, d.propCard(a), d.propCard(b))
	if v == "different" && conf >= 0.8 {
		return false
	}
	nested := d.sigKeys && (v == "narrower" || v == "broader") && conf >= 0.8
	return (v == "same" && conf >= 0.8) || nested || d.compatible(a, b)
}

// compatible is the extensional test: both look functional, share subjects and never disagree on one.
func (d *Discovery) compatible(a, b *prop) bool {
	va, vb := valuesBySubject(a), valuesBySubject(b)
	for _, v := range va {
		if len(v) != 1 {
			return false
		}
	}
	for _, v := range vb {
		if len(v) != 1 {
			return false
		}
	}
	shared := 0
	for s, v := range va {
		w, ok := vb[s]
		if !ok {
			continue
		}
		shared++
		if len(v) != len(w) || v.inter(w) != len(v) {
			return false
		}
	}
	return shared >= 1 && min(len(va), len(vb)) >= d.p.MinPairs
}

// valuesBySubject groups a property's objects by subject.
func valuesBySubject(c *prop) map[string]strset {
	out := map[string]strset{}
	for p := range c.pairs {
		if out[p[0]] == nil {
			out[p[0]] = strset{}
		}
		out[p[0]][p[1]] = true
	}
	return out
}

// absorb merges b into a.
func absorb(a, b *prop) {
	for _, m := range b.members {
		a.members = append(a.members, m)
		a.flip[m], a.labels[m], a.forms[m] = b.flip[m], b.labels[m], b.forms[m]
	}
	for _, p := range b.pairKeys {
		a.addPair(p, b.pairs[p])
	}
	for k, v := range b.bySD {
		if a.bySD[k] == nil {
			a.bySD[k] = strset{}
		}
		a.bySD[k].union(v)
	}
	a.docs.union(b.docs)
	a.dtypes.plus(b.dtypes)
	if a.bound == "" {
		a.bound = b.bound
	}
	a.boundInv = a.boundInv || b.boundInv
}

// fallbackHit is a strong property a weak one could join, and whether it joins reversed.
type fallbackHit struct {
	s   *prop
	inv bool
}

// fallbackFor is the only kept relation or attribute whose types fit a rare one, false when there is none or several.
func (d *Discovery) fallbackFor(w *prop, strong []*prop) (fallbackHit, bool) {
	ds, _, ok := w.sigS.top()
	if !ok {
		return fallbackHit{}, false
	}
	hits := d.dataHits
	if w.kind == "object" {
		hits = d.objectHits
	}
	found := hits(w, ds, strong)
	if len(found) != 1 {
		return fallbackHit{}, false
	}
	return found[0], true
}

// fallback: a rare predicate between the same types joins the only strong match as an alias, unless a model says that
// it means something else. "Seeks" is no other word for "wears", although both lead from a person to a dress.
func (d *Discovery) fallback(ctx context.Context, strong, weak []*prop) {
	var rare []*prop
	var hits []fallbackHit
	var cards [][2]ConceptCard
	for _, w := range weak {
		if hit, ok := d.fallbackFor(w, strong); ok {
			rare, hits = append(rare, w), append(hits, hit)
			cards = append(cards, [2]ConceptCard{d.propCard(w), d.propCard(hit.s)})
		}
	}
	if d.sigKeys {
		d.sameAhead(ctx, cards)
	}
	for i, w := range rare {
		if d.sigKeys {
			if v, _ := d.same(ctx, cards[i][0], cards[i][1]); v == "different" {
				continue
			}
		}
		for _, m := range w.members {
			pre := ""
			if hits[i].inv != w.flip[m] {
				pre = "~"
			}
			hits[i].s.extraAliases = append(hits[i].s.extraAliases, pre+w.labels[m])
		}
	}
}

// objectHits lists the strong relations whose types fit a weak relation's, either way round.
func (d *Discovery) objectHits(w *prop, ds string, strong []*prop) []fallbackHit {
	var hits []fallbackHit
	do, _, _ := w.sigO.top()
	for _, s := range strong {
		if s.kind == "object" && d.under(ds, s.domain) && d.under(do, s.rng) {
			hits = append(hits, fallbackHit{s, false})
		}
	}
	for _, s := range strong {
		if s.kind == "object" && d.under(ds, s.rng) && d.under(do, s.domain) {
			hits = append(hits, fallbackHit{s, true})
		}
	}
	return hits
}

// dataHits lists the strong attributes with a weak attribute's domain and its (non-string) datatype.
func (d *Discovery) dataHits(w *prop, ds string, strong []*prop) []fallbackHit {
	var hits []fallbackHit
	dt, _, ok := w.dtypes.top()
	if !ok {
		dt = "string"
	}
	for _, s := range strong {
		if s.kind != "data" || !d.under(ds, s.domain) {
			continue
		}
		if st, _, _ := s.dtypes.top(); st == dt && dt != "string" {
			hits = append(hits, fallbackHit{s, false})
		}
	}
	return hits
}

// finish sets cardinality, aliases, datatype and key.
func (d *Discovery) finish(c *prop) {
	subjects := c.subjects()
	c.cardinality = d.cardinality(c, len(subjects))
	al := strset{}
	for _, m := range c.members {
		if c.labels[m] != c.label {
			pre := ""
			if c.flip[m] {
				pre = "~"
			}
			al[pre+c.labels[m]] = true
		}
	}
	for _, x := range c.extraAliases {
		al[x] = true
	}
	delete(al, c.label)
	c.aliases = al.sorted()
	if c.kind == "data" {
		d.finishData(c, subjects)
	}
}

// cardinality decides whether a property is functional ("one") or not ("many") from its pairs and, when the
// backend voted on its predicates, from those votes.
func (d *Discovery) cardinality(c *prop, subjects int) string {
	single := 0
	for _, v := range c.bySD {
		if len(v) == 1 {
			single++
		}
	}
	share := float64(single) / float64(max(1, len(c.bySD)))
	perSubject := float64(len(c.pairs)) / float64(max(1, subjects))
	votes, yes := 0, 0
	for _, m := range c.members {
		if v, ok := d.predSingle[m]; ok {
			votes++
			yes += basic.Bit(v)
		}
	}
	if votes > 0 {
		return oneIf(yes*2 > votes && share >= 0.8)
	}
	return oneIf(share >= d.p.FunctionalShare && perSubject <= 1.5 && subjects >= 4)
}

// oneIf names a functional cardinality when ok holds, else a multi-valued one.
func oneIf(ok bool) string {
	if ok {
		return "one"
	}
	return "many"
}

// finishData sets an attribute's datatype, enum values and whether it is a key.
func (d *Discovery) finishData(c *prop, subjects strset) {
	dt, _, ok := c.dtypes.top()
	if !ok {
		dt = "string"
	}
	distinct := strset{}
	for p := range c.pairs {
		distinct[p[1]] = true
	}
	c.enumValues = []string{}
	if (dt == "string" || dt == "enum") && len(distinct) <= 8 && len(c.pairs) >= 2*len(distinct) {
		dt, c.enumValues = "enum", distinct.sorted()
	}
	c.datatype = dt
	byVal := map[string]strset{}
	for p := range c.pairs {
		if byVal[p[1]] == nil {
			byVal[p[1]] = strset{}
		}
		byVal[p[1]][p[0]] = true
	}
	c.isKey = dt == "string" && len(subjects) >= 5 && len(byVal) >= len(subjects) && uniqueCodes(byVal)
}

// uniqueCodes tells whether every value belongs to one subject and looks like a code.
func uniqueCodes(byVal map[string]strset) bool {
	for v, ss := range byVal {
		if len(ss) != 1 || !strings.ContainsFunc(v, func(r rune) bool {
			return unicode.IsDigit(r) || r == '@' ||
				r == '['
		}) {
			return false
		}
	}
	return true
}

// The proposal as ops: new classes (parents first) or aliases and parents for existing ones, new properties or
// aliases for existing ones, keys, and disjointness between well-supported siblings that share no instance.

// opConf is the confidence of a proposal from its support.
func opConf(n int, defined bool, base float64) float64 {
	c := base + 0.1*math.Log2(1+float64(n))
	if defined {
		c += 0.2
	}
	return min(0.97, c)
}

// opsBuilder collects the ops of a proposal.
type opsBuilder struct {
	ops []proposed
}

// emit adds one op with its confidence, support and first three pieces of evidence.
func (b *opsBuilder) emit(op registry.Op, c float64, support int, ev []evRow) {
	if len(ev) > 3 {
		ev = ev[:3]
	}
	b.ops = append(b.ops, proposed{op: op, confidence: c, support: support, evidence: ev})
}

// Ops turns the clusters and properties into ops against the ontology.
func (d *Discovery) Ops(ctx context.Context, o *registry.Ontology) []proposed {
	b := &opsBuilder{}
	ids := map[string]string{}
	for _, k := range d.clOrder {
		if c := d.cl[k]; c.bound != "" {
			ids[k] = c.bound
		} else {
			ids[k] = textutil.NewIDIn(ctx, "cls")
		}
	}
	order := append([]string(nil), d.clOrder...)
	sort.SliceStable(order, func(i, j int) bool {
		ai, aj := len(d.anc(order[i])), len(d.anc(order[j]))
		if ai != aj {
			return ai < aj
		}
		return d.cl[order[i]].label < d.cl[order[j]].label
	})
	for _, k := range order {
		d.classOps(b, o, k, ids)
	}
	props := append([]*prop(nil), d.props...)
	sort.SliceStable(props, func(i, j int) bool {
		if props[i].kind != props[j].kind {
			return props[i].kind < props[j].kind
		}
		return props[i].label < props[j].label
	})
	for _, p := range props {
		d.propOps(ctx, b, o, p, ids)
	}
	d.disjointOps(b, o, ids)
	return b.ops
}

// freeAliases lists the words of a cluster that may become aliases: all but those that name another class, in the
// ontology or in this proposal. With such an alias a word would mean two classes, and facts would land on the wrong
// one. The label of a cluster that is bound to a class counts as one of its words.
func (d *Discovery) freeAliases(o *registry.Ontology, k string) []string {
	c := d.cl[k]
	taken := strset{}
	for word, id := range classNames(o) {
		if id != c.bound {
			taken[word] = true
		}
	}
	for other, x := range d.cl {
		if other != k && x.bound == "" {
			taken[textutil.NormLabel(x.label)] = true
		}
	}
	words := c.aliases
	if c.bound != "" {
		words = append([]string{c.label}, c.aliases...)
	}
	var out []string
	for _, w := range words {
		if !taken[textutil.NormLabel(w)] {
			out = append(out, w)
		}
	}
	return out
}

// classOps proposes one class, or aliases and a parent for the class it is bound to.
func (d *Discovery) classOps(b *opsBuilder, o *registry.Ontology, k string, ids map[string]string) {
	c, par := d.cl[k], d.parent[k]
	n := len(c.inst)
	names := d.freeAliases(o, k)
	if c.bound == "" {
		var parent any
		if par != "" {
			parent = ids[par]
		}
		defined := c.definition != "" && !strings.Contains(c.definition, "mentioned in the sources")
		b.emit(registry.Op{"op": "add_class", "id": ids[k], "label": c.label, "definition": c.definition,
			"aliases": basic.Anys(names), "parent": parent, "examples": basic.Anys(d.examplesOf(c.inst))},
			opConf(n, defined, 0.45), n, c.ev)
		return
	}
	cur := o.Classes[c.bound]
	known := strset{}
	for _, x := range append([]string{cur.Label}, cur.Aliases...) {
		known[textutil.NormLabel(x)] = true
	}
	for _, al := range names {
		if !known[textutil.NormLabel(al)] {
			b.emit(registry.Op{"op": "add_alias", "target": cur.ID, "alias": al}, opConf(n, false, 0.4), n, c.ev)
		}
	}
	if par != "" && cur.Parent == nil && ids[par] != cur.ID {
		conf := 0.6
		if c.hasParentConf {
			conf = c.parentConf
		}
		b.emit(registry.Op{"op": "set_parent", "target": cur.ID, "parent": ids[par]}, conf, n, c.ev)
	}
}

// propOps proposes one property, or aliases for the property it is bound to.
func (d *Discovery) propOps(ctx context.Context, b *opsBuilder, o *registry.Ontology, p *prop, ids map[string]string) {
	n := len(p.pairs)
	if p.bound != "" {
		cur := o.Properties[p.bound]
		known := strset{}
		for _, x := range append([]string{cur.Label}, cur.Aliases...) {
			known[knowledge.PredKey(strings.TrimLeft(x, "~"))] = true
		}
		for _, al := range append([]string{p.label}, p.aliases...) {
			k := knowledge.PredKey(strings.TrimLeft(al, "~"))
			if known[k] {
				continue
			}
			al2 := al
			if p.boundInv {
				if strings.HasPrefix(al, "~") {
					al2 = strings.TrimLeft(al, "~")
				} else {
					al2 = "~" + strings.TrimLeft(al, "~")
				}
			}
			b.emit(registry.Op{"op": "add_alias", "target": cur.ID, "alias": al2}, opConf(n, false, 0.4), n, p.ev)
			known[k] = true
		}
		return
	}
	dom, okD := ids[p.domain]
	rng, okR := ids[p.rng]
	if !okD || (p.kind == "object" && !okR) {
		return
	}
	pid := textutil.NewIDIn(ctx, "prp")
	op := registry.Op{"op": "add_property", "id": pid, "kind": p.kind, "label": p.label, "definition": p.definition,
		"aliases": basic.Anys(p.aliases), "domain": dom, "cardinality": p.cardinality, "range": p.datatype}
	if p.kind == "object" {
		op["range"] = rng
	} else {
		op["enum_values"] = basic.Anys(p.enumValues)
	}
	b.emit(op, opConf(n, false, 0.45), n, p.ev)
	if p.kind == "data" && p.isKey {
		b.emit(registry.Op{"op": "set_key", "target": dom, "property": pid}, 0.6, n, p.ev)
	}
}

// disjointOps proposes disjointness between siblings with three or more instances each and none in common.
func (d *Discovery) disjointOps(b *opsBuilder, o *registry.Ontology, ids map[string]string) {
	byParent := map[string][]string{}
	var parents []string
	for _, k := range d.clOrder {
		if p := d.parent[k]; p != "" {
			if _, ok := byParent[p]; !ok {
				parents = append(parents, p)
			}
			byParent[p] = append(byParent[p], k)
		}
	}
	for _, p := range parents {
		sibs := byParent[p]
		sort.SliceStable(sibs, func(i, j int) bool { return d.cl[sibs[i]].label < d.cl[sibs[j]].label })
		for i, a := range sibs {
			for _, c := range sibs[i+1:] {
				ia, ic := d.cl[a].inst, d.cl[c].inst
				ca := o.Classes[ids[a]]
				if min(len(ia), len(ic)) < 3 || ia.inter(ic) > 0 ||
					(ca != nil && slices.Contains(ca.DisjointWith, ids[c])) {
					continue
				}
				ev := append(append([]evRow(nil), first(d.cl[a].ev)...), first(d.cl[c].ev)...)
				b.emit(registry.Op{"op": "set_disjoint", "a": ids[a], "b": ids[c], "value": true}, 0.6,
					min(len(ia), len(ic)), ev)
			}
		}
	}
}

// first is the first evidence row, if any.
func first(ev []evRow) []evRow {
	if len(ev) > 1 {
		return ev[:1]
	}
	return ev
}

// The genus of a definition: "a vendor that repairs vehicles" says itself that the class is a kind of vendor.

// genusRe takes the first noun phrase of a definition, up to the word that starts what sets the class apart.
var genusRe = regexp.MustCompile(`(?i)^\s*(?:an?|any|the|one)\s+(?:(?:type|kind|sort|form)s?\s+of\s+(?:an?\s+)?)?` +
	`([\pL\pN' -]+?)\s+(?:that|who|which|whose|where|used|made|offered|provided|` +
	`sold|hired|for|with|by|from|to|in|on)\b`)

// genusSure is how sure a parent is that the definition names.
const genusSure = 0.9

// genus is the index of the candidate that a definition names as what its class is, the one with the longest name when
// several fit, -1 for none. Only the end of the phrase counts: "a home policy that" names policy, and "a policy
// document that" does not.
func genus(definition string, cands []ConceptCard) int {
	m := genusRe.FindStringSubmatch(definition)
	if m == nil {
		return -1
	}
	phrase, best, longest := strings.Fields(textutil.NormLabel(m[1])), -1, 0
	for i, c := range cands {
		name := strings.Fields(textutil.NormLabel(c.Label))
		if n := len(name); n > longest && n <= len(phrase) && slices.Equal(phrase[len(phrase)-n:], name) {
			best, longest = i, n
		}
	}
	return best
}

// The hierarchy of a long list of classes, built in blocks: related names go into one block, each block is arranged by
// itself, and the trees are then joined two by two, with the way from the top to every class in view. No question holds
// more than a few blocks, however long the list is.

// treeProposer is a backend that can arrange a bare list of classes under each other.
type treeProposer interface {
	ProposeParents(ctx context.Context, types []string, sample int) (map[string][]string, error)
}

// classTree is some classes and the parents they have so far, without a cycle.
type classTree struct {
	names   []string
	parents map[string][]string
}

// newTree makes a tree of classes from answered parents, leaving out those that would close a cycle.
func newTree(names []string, answered map[string][]string) *classTree {
	t := &classTree{names: names, parents: map[string][]string{}}
	for _, n := range names {
		for _, p := range answered[n] {
			t.put(n, p)
		}
	}
	return t
}

// put places a class under a parent, unless it is there already or above it.
func (t *classTree) put(child, parent string) {
	if child != parent && !slices.Contains(t.parents[child], parent) && !t.under(parent, child, map[string]bool{}) {
		t.parents[child] = append(t.parents[child], parent)
	}
}

// under tells whether a class is another one or somewhere below it.
func (t *classTree) under(class, top string, seen map[string]bool) bool {
	if class == top {
		return true
	}
	if seen[class] {
		return false
	}
	seen[class] = true
	return slices.ContainsFunc(t.parents[class], func(p string) bool { return t.under(p, top, seen) })
}

// tops are the classes without a parent.
func (t *classTree) tops() []string {
	var out []string
	for _, n := range t.names {
		if len(t.parents[n]) == 0 {
			out = append(out, n)
		}
	}
	return out
}

// path is the way from the top to a class, through the first parent of each.
func (t *classTree) path(class string) string {
	out := []string{class}
	for len(t.parents[class]) > 0 {
		class = t.parents[class][0]
		out = append(out, class)
	}
	slices.Reverse(out)
	return strings.Join(out, " > ")
}

// joined is two trees next to each other.
func joined(a, b *classTree) *classTree {
	out := &classTree{names: slices.Concat(a.names, b.names), parents: map[string][]string{}}
	for _, t := range []*classTree{a, b} {
		for n, ps := range t.parents {
			out.parents[n] = slices.Clone(ps)
		}
	}
	return out
}

// newWord finds where a word written in one piece starts anew, as in LocalBusiness.
var newWord = regexp.MustCompile(`([\p{Ll}\p{Nd}])(\p{Lu})`)

// blocksOf cuts a list into blocks of at most size names. Names that end alike, such as "gas station" and "bus
// station", stand next to each other, since the last word mostly says what kind of thing it is.
func blocksOf(names []string, size int) [][]string {
	key := func(n string) string {
		ws := strings.Fields(textutil.NormLabel(apart([]string{n})[0]))
		slices.Reverse(ws)
		return strings.Join(ws, " ")
	}
	sorted := slices.Clone(names)
	slices.SortStableFunc(sorted, func(a, b string) int {
		if c := strings.Compare(key(a), key(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return slices.Collect(slices.Chunk(sorted, size))
}

// inBlocks arranges a long list of classes block by block and joins the trees.
func (b *Model) inBlocks(ctx context.Context, types []string, sample int) (map[string][]string, error) {
	blocks := blocksOf(types, b.cfg.TreeBlock)
	trees, err := each(b.cfg.Workers, len(blocks), func(i int) (*classTree, error) {
		got, err := b.arrange(ctx, blocks[i], sample)
		return newTree(blocks[i], got), err
	})
	for err == nil && len(trees) > 1 {
		trees, err = each(b.cfg.Workers, (len(trees)+1)/2, func(i int) (*classTree, error) {
			if 2*i+1 == len(trees) {
				return trees[2*i], nil
			}
			return b.graft(ctx, joined(trees[2*i], trees[2*i+1]), sample)
		})
	}
	if err != nil || len(trees) == 0 {
		return nil, err
	}
	return trees[0].parents, nil
}

// each makes n things at once on a few goroutines and returns them in order, or the first error.
func each[T any](workers, n int, mk func(i int) (T, error)) ([]T, error) {
	out, errs := make([]T, n), make([]error, n)
	parallel(max(1, workers), n, func(i int) { out[i], errs[i] = mk(i) })
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// graft has the model place the top classes of two trees that stand next to each other, a block of them at a time.
func (b *Model) graft(ctx context.Context, t *classTree, sample int) (*classTree, error) {
	near := NewNearest(ctx, nil, apart(t.names))
	for some := range slices.Chunk(t.tops(), b.cfg.TreeBlock) {
		shown := t.inView(ctx, near, some, 3*b.cfg.TreeBlock)
		lines, ids := make([]string, len(shown)), []string{}
		for i, n := range shown {
			lines[i] = fmt.Sprintf("T%d | %s", i, t.path(n))
			if slices.Contains(some, n) {
				ids = append(ids, fmt.Sprintf("T%d", i))
			}
		}
		data, err := b.call(ctx, "taxonomy", stepPrompt(ctx, "graft").System, prompts.Fill("extraction/graft_message",
			"classes", strings.Join(lines, "\n"), "tops", strings.Join(ids, ", ")), sample, parentsSchema())
		if err != nil {
			return nil, err
		}
		got := parentsIn(data, shown)
		for _, n := range some {
			for _, p := range got[n] {
				t.put(n, p)
			}
		}
	}
	return t, nil
}

// apart writes names with a space where a word written in one piece starts anew.
func apart(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = newWord.ReplaceAllString(n, "$1 $2")
	}
	return out
}

// inView are the classes that a question about some of the tops shows: all of a small tree, else these tops, the
// classes whose names are closest to theirs with what is above them, and the broadest of the others, up to most.
func (t *classTree) inView(ctx context.Context, near *Nearest, tops []string, most int) []string {
	if len(t.names) <= most {
		return t.names
	}
	in := strset{}
	for _, n := range tops {
		in[n] = true
	}
	add := func(n string) {
		if len(in) < most {
			in[n] = true
		}
	}
	for _, n := range apart(tops) {
		order := near.Order(ctx, n)
		for _, i := range order[:min(4, len(order))] {
			add(t.names[i])
			for up := t.parents[t.names[i]]; len(up) > 0; up = t.parents[up[0]] {
				add(up[0])
			}
		}
	}
	above := newCounter[string]()
	for _, n := range t.names {
		for _, p := range t.parents[n] {
			above.add(p, 1)
		}
	}
	for _, n := range byCount(above) {
		add(n)
	}
	return slices.DeleteFunc(slices.Clone(t.names), func(n string) bool { return !in[n] })
}

// proposedTree adds the parents that a backend proposes for all classes at once to the candidates for each. The backend
// still confirms every parent by itself.
func (d *Discovery) proposedTree(ctx context.Context, get func(string) *counter[string]) {
	tp, ok := d.backend.(treeProposer)
	if !d.p.WholeTree || !ok || len(d.cl) < 3 {
		return
	}
	var names []string
	at := map[string]string{}
	for _, k := range sortedClusters(d.cl) {
		if l := d.cl[k].label; at[l] == "" {
			at[l] = k
			names = append(names, l)
		}
	}
	got, err := tp.ProposeParents(ctx, names, 0)
	d.fail(err)
	for _, n := range names {
		for _, p := range got[n] {
			if at[p] != "" && at[p] != at[n] {
				get(at[n]).add(at[p], proposedWeight)
			}
		}
	}
}

// proposedWeight is how much a parent from the proposed hierarchy counts, a little less than one that the documents
// state.
const proposedWeight = 0.85

// sortedClusters lists the keys of clusters in order.
func sortedClusters(cl map[string]*cluster) []string {
	ks := strset{}
	for k := range cl {
		ks[k] = true
	}
	return ks.sorted()
}

// Which of many texts are closest to one: the solved examples and the properties that a prompt shows for a passage.
// With an embedding model they are compared by meaning, else by the words they share, rare words first.

// stemRunes is how much of a word counts when texts are compared by words, so that "located" is "location".
const stemRunes = 5

// Nearest ranks a fixed list of texts by how close they are to another text.
type Nearest struct {
	emb  docs.Embedder
	vecs [][]float32
	bags []map[string]float64
	idf  map[string]float64
	mu   sync.Mutex
	kept [2]map[[sha256.Size]byte][]int // the orders of the newest texts asked about, and of those before them
	// missed, when set, hears of each text that was compared by words because the embedding model did not answer.
	missed func()
}

// NewNearest prepares the texts. With no embedder, or one that fails, they are compared by words.
func NewNearest(ctx context.Context, emb docs.Embedder, texts []string) *Nearest {
	n := &Nearest{idf: map[string]float64{}}
	bags := make([]map[string]float64, len(texts))
	for i, t := range texts {
		bags[i] = bagOf(t)
		for w := range bags[i] {
			n.idf[w]++
		}
	}
	for w, in := range n.idf {
		n.idf[w] = math.Log(1 + float64(len(texts))/in)
	}
	for _, b := range bags {
		n.bags = append(n.bags, n.weighed(b))
	}
	if emb != nil && len(texts) > 0 {
		if vs, err := emb.Embed(ctx, texts); err == nil && len(vs) == len(texts) {
			n.emb = emb
			for _, v := range vs {
				n.vecs = append(n.vecs, unit(v))
			}
		}
	}
	return n
}

// bagOf counts the words of a text by how they start. Words such as "of" and "by" count too: a property is often told
// by them, and without them the suite `picks` finds fewer of the right ones.
func bagOf(text string) map[string]float64 {
	out := map[string]float64{}
	for _, w := range textutil.Words(text) {
		out[sl(w, 0, min(stemRunes, utf8.RuneCountInString(w)))]++
	}
	return out
}

// weighed gives each word its weight, over the length of the whole. Words that none of the texts has are left out.
func (n *Nearest) weighed(bag map[string]float64) map[string]float64 {
	out, sum := map[string]float64{}, 0.0
	for _, w := range basic.SortedKeys(bag) {
		if v := (1 + math.Log(bag[w])) * n.idf[w]; v > 0 {
			out[w] = v
			sum += v * v
		}
	}
	for w := range out {
		out[w] /= math.Sqrt(sum)
	}
	return out
}

// Order lists the places of the texts, the closest first. By words, those that share none are left out. The order for a
// text is kept for a while, so that asking again gives the same prompt whatever became of the embedding model.
func (n *Nearest) Order(ctx context.Context, text string) []int {
	key := sha256.Sum256([]byte(text))
	if got, ok := n.known(key); ok {
		return slices.Clone(got)
	}
	return slices.Clone(n.keep(key, n.rank(ctx, text)))
}

// known is the order that was given for a text.
func (n *Nearest) known(key [sha256.Size]byte) ([]int, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, m := range n.kept {
		if got, ok := m[key]; ok {
			return got, true
		}
	}
	return nil, false
}

// mostOrders is how many orders are kept before the oldest go. A run asks for each text twice, soon after each other.
const mostOrders = 20000

// keep remembers the order for a text and returns it, or the one that somebody else kept in the meantime.
func (n *Nearest) keep(key [sha256.Size]byte, order []int) []int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if first, ok := n.kept[0][key]; ok {
		return first
	}
	if n.kept[0] == nil || len(n.kept[0]) >= mostOrders {
		n.kept[0], n.kept[1] = map[[sha256.Size]byte][]int{}, n.kept[0]
	}
	n.kept[0][key] = order
	return order
}

// mostKept is how many of the closest texts are remembered for a text.
const mostKept = 200

// rank scores every text once.
func (n *Nearest) rank(ctx context.Context, text string) []int {
	score, all := n.byMeaning(ctx, text)
	if score == nil {
		if n.missed != nil {
			n.missed()
		}
		score = n.byWords(text)
	}
	var out []int
	for i := range score {
		if all || score[i] > 0 {
			out = append(out, i)
		}
	}
	slices.SortStableFunc(out, func(a, b int) int {
		switch {
		case score[a] > score[b]:
			return -1
		case score[a] < score[b]:
			return 1
		}
		return 0
	})
	return slices.Clone(out[:min(mostKept, len(out))])
}

// byMeaning compares vectors, nil when there is no model for them or it does not answer.
func (n *Nearest) byMeaning(ctx context.Context, text string) ([]float64, bool) {
	if n.emb == nil {
		return nil, false
	}
	v, err := n.emb.Embed(ctx, []string{text})
	if err != nil || len(v) != 1 {
		return nil, false
	}
	q, out := unit(v[0]), make([]float64, len(n.vecs))
	for i, x := range n.vecs {
		if len(x) == len(q) {
			out[i] = textutil.Cosine(q, x)
		}
	}
	return out, true
}

// unit is a vector of length one in the same direction. Not every model gives such vectors.
func unit(v []float32) []float32 {
	sum := 0.0
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return v
	}
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / math.Sqrt(sum))
	}
	return out
}

// byWords compares the words that the texts share.
func (n *Nearest) byWords(text string) []float64 {
	q := n.weighed(bagOf(text))
	words := basic.SortedKeys(q)
	out := make([]float64, len(n.bags))
	for i, b := range n.bags {
		for _, w := range words {
			out[i] += q[w] * b[w]
		}
	}
	return out
}

// Proposals: what every discovery algorithm shares once it has decided. It hands over a list of ops, and this code
// leaves out what a reviewer rejected, validates the rest on a copy of the ontology, asks a person about what is locked
// or planned, records the change set in the registry and, with auto-apply, applies it.

// proposer records proposals. review may be nil: nothing was rejected then, and nobody is asked.
type proposer struct {
	reg       *registry.Store
	review    knowledge.Review
	autoApply bool
}

// proposed is one op with what backs it.
type proposed struct {
	op         registry.Op
	confidence float64
	support    int
	evidence   []evRow
	err        string
}

// dropRejected leaves out what a reviewer already rejected.
func (p *proposer) dropRejected(ctx context.Context, o *registry.Ontology, ops []proposed) ([]proposed, error) {
	if p.review == nil {
		return ops, nil
	}
	rs, err := p.review.ActiveRules(ctx, "rejected_op")
	if err != nil || len(rs) == 0 {
		return ops, err
	}
	rejected := strset{}
	for _, r := range rs {
		s, _ := r.Payload["signature"].(string)
		rejected[s] = true
	}
	preview := o.Copy()
	for _, it := range ops {
		_, _ = preview.Apply(store.Normalize(it.op).(map[string]any), "seed")
	}
	var out []proposed
	for _, it := range ops {
		if !rejected[opSignature(it.op, preview)] {
			out = append(out, it)
		}
	}
	return out, nil
}

// opSignature is the label-based identity of a proposal, stable across runs (ids of new elements are not).
func opSignature(op registry.Op, o *registry.Ontology) string {
	lab := func(x any) string { return sigLabel(o, x) }
	str := func(k string) string { s, _ := op[k].(string); return s }
	switch k := str("op"); k {
	case "add_class":
		return "add_class|" + textutil.NormLabel(str("label"))
	case "add_property":
		kind := str("kind")
		if kind == "" {
			kind = "object"
		}
		return "add_property|" + kind + "|" + textutil.NormLabel(str("label")) + "|" + lab(op["domain"])
	case "add_alias":
		return "add_alias|" + lab(op["target"]) + "|" + textutil.NormLabel(strings.TrimLeft(str("alias"), "~"))
	case "set_parent":
		return "set_parent|" + lab(op["target"]) + "|" + lab(op["parent"])
	case "set_disjoint":
		ab := []string{lab(op["a"]), lab(op["b"])}
		sort.Strings(ab)
		return "set_disjoint|" + strings.Join(ab, "|")
	default:
		var parts []string
		for _, f := range []string{"target", "source", "property"} {
			if v, ok := op[f]; ok && v != nil && v != "" {
				parts = append(parts, lab(v))
			}
		}
		return k + "|" + strings.Join(parts, "|")
	}
}

// sigLabel is the normalised label of the element an op field names, or of the field's own text.
func sigLabel(o *registry.Ontology, x any) string {
	s, _ := x.(string)
	if el := o.Get(s); el != nil && s != "" {
		if c, ok := el.(*registry.ClassDef); ok {
			return textutil.NormLabel(c.Label)
		}
		if p, ok := el.(*registry.PropertyDef); ok {
			return textutil.NormLabel(p.Label)
		}
	}
	if x == nil {
		return ""
	}
	return textutil.NormLabel(fmt.Sprint(x))
}

// proposal is what a discovery hands over to be recorded: the algorithm and the author that made it, over how many
// documents, and its figures.
type proposal struct {
	algorithm     string
	documents     int
	runID, author string
	stats         map[string]any
}

// propose leaves out what a reviewer already rejected, validates the other ops on a copy, records the change set and
// applies it when auto-apply is on.
func (p *proposer) propose(ctx context.Context, o *registry.Ontology, ops []proposed, by proposal) (*Result, error) {
	ops, err := p.dropRejected(ctx, o, ops)
	if err != nil {
		return nil, err
	}
	sim := o.Copy()
	var good, locks, invalid []proposed
	for _, it := range ops {
		op := store.Normalize(it.op).(map[string]any)
		_, err := sim.Apply(op, "agent")
		var oe *registry.OpError
		switch {
		case err == nil:
			good = append(good, proposed{op: op, confidence: it.confidence, support: it.support,
				evidence: it.evidence})
		case errors.As(err, &oe) && oe.Code == "locked":
			it.err = err.Error()
			locks = append(locks, it)
		case errors.As(err, &oe):
			it.err = err.Error()
			invalid = append(invalid, it)
		default:
			return nil, err
		}
	}
	if err := p.askAbout(ctx, "lock_conflict", locks); err != nil {
		return nil, err
	}
	stats := map[string]any{"algorithm": by.algorithm, "documents": by.documents, "ops": len(good),
		"lock_conflicts": len(locks), "invalid": len(invalid)}
	maps.Copy(stats, by.stats)
	if len(good) == 0 {
		return &Result{Stats: stats}, nil
	}
	cs, err := p.record(ctx, o, good, by, stats)
	if err != nil {
		return nil, err
	}
	if p.autoApply {
		applied, version, err := p.apply(ctx, cs, good, by.author)
		if err != nil {
			return nil, err
		}
		stats["applied"], stats["version"] = applied, version
	}
	return &Result{ChangesetID: cs, Stats: stats}, nil
}

// askAbout opens a review item for each refused op: a lock_conflict would change what a person locked, and a
// planned_conflict clashes with a change planned for a later day.
func (p *proposer) askAbout(ctx context.Context, kind string, refused []proposed) error {
	if p.review == nil {
		return nil
	}
	for _, lc := range refused {
		target, _ := lc.op["target"].(string)
		it := knowledge.Item{Kind: kind, TargetID: target, Status: "open", Priority: 0.9,
			Confidence: lc.confidence, Payload: map[string]any{"op": lc.op, "error": lc.err}}
		if _, err := p.review.AddItem(ctx, it); err != nil {
			return err
		}
	}
	return nil
}

// record writes the proposed change set and its ops.
func (p *proposer) record(ctx context.Context, o *registry.Ontology, good []proposed, by proposal,
	stats map[string]any) (string, error) {
	st := p.reg.St
	cs, err := st.Insert(ctx, registry.ChangeSets, store.Row{"status": "proposed", "kind": "discovery",
		"author": by.author, "base_version": o.VersionString(), "rationale": fmt.Sprintf("Discovery over %d documents",
			by.documents), "run_id": basic.NilIfBlank(by.runID), "stats": stats})
	if err != nil {
		return "", err
	}
	rows := make([]store.Row, len(good))
	for i, it := range good {
		ev := make([]any, len(it.evidence))
		for j, e := range it.evidence {
			ev[j] = e
		}
		rows[i] = store.Row{"changeset_id": cs, "idx": i, "op": it.op, "status": "proposed",
			"confidence": basic.Round(it.confidence, 3), "support": it.support, "evidence": ev}
	}
	return cs, st.InsertMany(ctx, registry.ChangeOps, rows)
}

// apply applies a proposed agent change set at once. Its ops stay applied until a person looks at them.
func (p *proposer) apply(ctx context.Context, cs string, good []proposed, author string) (int, string, error) {
	st := p.reg.St
	ops := make([]registry.Op, len(good))
	for i, it := range good {
		ops[i] = it.op
	}
	applied, failed, version, err := p.reg.ApplyOps(ctx, ops, "agent", author, cs)
	if err != nil {
		return 0, "", err
	}
	bad := map[int]string{}
	var clashes []proposed
	for _, f := range failed {
		bad[f.Index] = f.Err
		if f.Code == "planned" {
			c := good[f.Index]
			c.err = f.Err
			clashes = append(clashes, c)
		}
	}
	if err := p.askAbout(ctx, "planned_conflict", clashes); err != nil {
		return 0, "", err
	}
	for i := range good {
		vals := store.Row{"status": "applied", "note": nil}
		if msg, ok := bad[i]; ok {
			vals = store.Row{"status": "skipped", "note": msg}
		}
		where := expr.And(expr.Eq("changeset_id", cs), expr.Eq("idx", i))
		if _, err := st.Update(ctx, registry.ChangeOps, where, "", vals); err != nil {
			return 0, "", err
		}
	}
	vals := store.Row{"status": "rejected", "decided_at": store.Now(), "version_after": nil}
	if len(applied) > 0 {
		vals = store.Row{"status": "applied", "decided_at": store.Now(), "version_after": version}
	}
	if _, err := st.Update(ctx, registry.ChangeSets, expr.Eq("id", cs), "", vals); err != nil {
		return 0, "", err
	}
	return len(applied), version, nil
}
