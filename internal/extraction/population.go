// Instance population (population.py): closed extraction against the latest accepted ontology, grounding,
// schema mapping, entity resolution, validation and calibrated confidence, then the fact is written through the
// knowledge domain. Confident, valid, asserted facts are live at once, a low score only flags a fact for a look,
// and what breaks the schema waits for review. Nothing is silently dropped except what a human rule blocks.

package extraction

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/ontoview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// PopParams are the knobs of a population run.
type PopParams struct {
	CommitThreshold   float64 `json:"commit_threshold"`
	AuditRate         float64 `json:"audit_rate"`
	AuditRateCold     float64 `json:"audit_rate_cold"`
	EmbedMap          float64 `json:"embed_map"`
	FuzzyNames        bool    `json:"fuzzy_names"`
	UseRules          bool    `json:"use_rules"`
	Temporal          bool    `json:"temporal"`
	TimeSource        string  `json:"time_source"`
	Repair            bool    `json:"repair"`
	HoldLowConfidence bool    `json:"-"`
}

// DefaultPopParams are population.py's defaults (time read by the backend).
func DefaultPopParams() PopParams {
	return PopParams{CommitThreshold: 0.75, AuditRate: 0.02, AuditRateCold: 0.25, EmbedMap: 0.8, FuzzyNames: true,
		UseRules: true, Temporal: true, TimeSource: "backend"}
}

// propRef is an object property a predicate wording maps to, and whether the wording reads it backwards.
type propRef struct {
	id  string
	inv bool
}

// pent is an entity as population tracks it during a run.
type pent struct {
	id, name, class, status string
	aliases                 []string
	locked                  bool
	said                    map[string]int // in how many documents of this run the text itself gives it a class
}

// classVec is a class's label embedding.
type classVec struct {
	id string
	v  []float32
}

// population is one population run.
type population struct {
	docs   Docs
	reg    *registry.Store
	k      *knowledge.Knowledge
	be     Backend
	p      PopParams
	emb    *textutil.LabelEmbedder
	stats  map[string]int
	keys   []string
	o      *registry.Ontology
	clsIx  map[string]string
	objIx  map[string][]propRef
	dataIx map[string][]string
	clsVec []classVec

	ents       map[string]*pent
	entIx      map[string][]*pent
	entKeys    []string
	refIx      map[string][]*pent
	cannotLink map[[2]string]bool
	mustLink   map[string]string
	noEntity   map[string]bool
	blocked    map[[3]string]bool
	polarity   map[[2]string]string
	cal        Calibrator
	inferred   map[string]bool
	unmapped   []store.Row
	solved     []Solved           // examples given for this run
	means      map[[2]string]bool // which predicates can mean which property, by predicate and property
	failure    error              // the first question that a backend could not answer while facts were mapped
	failed     []string
	runID      string
	writes     []func(ctx context.Context) error
}

// newPopulation prepares a population run over the documents, the registry's ontology and the knowledge domain.
func newPopulation(docs Docs, reg *registry.Store, k *knowledge.Knowledge, be Backend, p PopParams) *population {
	return &population{docs: docs, reg: reg, k: k, be: be, p: p, emb: textutil.NewLabelEmbedder(1024),
		stats: map[string]int{}, means: map[[2]string]bool{}}
}

// inc adds to a counter of the run's stats, remembering the order keys first appeared.
func (pp *population) inc(k string, n int) {
	if _, ok := pp.stats[k]; !ok {
		pp.keys = append(pp.keys, k)
	}
	pp.stats[k] += n
}

// Unmapped is what the last run read that the ontology has no class or property for.
func (pp *population) Unmapped() []store.Row {
	return pp.unmapped
}

// Run populates the knowledge base from documents and returns the run's stats.
func (pp *population) Run(ctx context.Context, docIDs []string, runID string) (map[string]any, error) {
	o, err := pp.reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	if len(o.ActiveClasses()) == 0 {
		return nil, ErrNoOntology
	}
	pp.runID = runID
	pp.index(o)
	ctx = ontoview.Fix(ctx, o)
	if err := pp.loadEntities(ctx); err != nil {
		return nil, err
	}
	if pp.cal, err = loadCalibrator(ctx, pp.k); err != nil {
		return nil, err
	}
	view, err := pp.view(ctx)
	if err != nil {
		return nil, err
	}
	reason := "population"
	if runID != "" {
		reason = "run " + runID
	}
	ctx = pp.k.Store().Acting(ctx, "agent", "population", reason, false)
	if err := pp.read(ctx, docIDs, view); err != nil {
		return nil, err
	}
	if pp.stats["reclassed"] > 0 {
		if _, err := pp.k.Revalidate(ctx); err != nil {
			return nil, err
		}
	}
	n, _, err := pp.k.MergeDuplicates(ctx, nil, "near-duplicate facts")
	if err != nil {
		return nil, err
	}
	pp.inc("duplicates_merged", n)
	out := map[string]any{}
	for k, v := range pp.stats {
		out[k] = v
	}
	out["ontology_version"], out["backend"] = o.VersionString(), pp.be.Name()
	if len(pp.failed) > 0 {
		out["failed_documents"] = basic.Anys(pp.failed)
	}
	return out, nil
}

// view is what the backend is shown of the ontology: with what reviewers taught when their rules are used, and with
// solved examples when the backend shows any.
func (pp *population) view(ctx context.Context) (*SchemaView, error) {
	var review knowledge.Review
	if pp.p.UseRules {
		review = pp.k.Review()
	}
	v, err := SchemaViewOf(ctx, pp.o, review, true, nil)
	if err != nil {
		return nil, err
	}
	if v.Solved = pp.solved; v.Solved == nil && pp.p.UseRules && showsExamples(pp.be) {
		v.Solved, err = approvedExamples(ctx, pp.k, pp.o)
	}
	return v, err
}

// together is how many documents a backend that asks a model reads at once, more when it asks many times at once. While
// the facts of one batch are written, the next one is being read, and the answers of a batch are let go once it is
// written, so a run may be of any length and one that is cut short loses at most two batches of answers.
const together = 256

// read reads the documents batch by batch and writes what they say, in the order given. When it fails, nothing more is
// asked for the batch that is being read ahead.
func (pp *population) read(ctx context.Context, docIDs []string, view *SchemaView) error {
	ahead, stop := context.WithCancel(ctx)
	defer stop()
	batches := slices.Collect(slices.Chunk(docIDs, max(together, 8*workers(pp.be))))
	fetch := func(i int) chan struct{} {
		done := make(chan struct{})
		if i >= len(batches) {
			close(done)
			return done
		}
		go func() {
			defer close(done)
			prefetch(ahead, pp.docs, pp.be, batches[i], view, true)
		}()
		return done
	}
	ready := fetch(0)
	for i, batch := range batches {
		<-ready
		if f, ok := pp.be.(interface{ forget() }); ok && i > 0 {
			f.forget()
		}
		ready = fetch(i + 1)
		for _, id := range batch {
			dx, err := ExtractDocument(ctx, pp.docs, pp.be, id, view)
			if err == nil {
				pp.inc("dropped_ungrounded", dx.Dropped)
				err = pp.settle(ctx, dx)
			}
			if err != nil {
				stop()
				<-ready
				return err
			}
		}
	}
	return nil
}

// settle writes what was read from one document and marks it as read, unless it was deleted or changed since. One with
// a chunk that could not be read is not marked, so that a later run reads it again. Everything that may ask a model is
// done before the document is held, because a deletion and every other writer wait while it is.
func (pp *population) settle(ctx context.Context, dx *DocExtraction) error {
	if err := cancelled(ctx); err != nil {
		return err
	}
	stats, keys, unmapped := maps.Clone(pp.stats), slices.Clone(pp.keys), len(pp.unmapped)
	pp.writes = nil
	if err := pp.document(ctx, dx); err != nil {
		return err
	}
	there, err := pp.docs.Hold(ctx, dx.DocID, dx.Stamp, func(ctx context.Context) error {
		if err := pp.retimed(ctx, dx); err != nil {
			return err
		}
		for _, write := range pp.writes {
			if err := write(ctx); err != nil {
				return err
			}
		}
		if dx.Failed > 0 {
			return nil
		}
		return pp.docs.MarkExtracted(ctx, dx.DocID, dx.Stamp)
	})
	switch {
	case err != nil:
		return err
	case !there:
		pp.stats, pp.keys, pp.unmapped = stats, keys, pp.unmapped[:unmapped]
		pp.inc("documents_changed_since", 1)
		return pp.loadEntities(ctx)
	case dx.Failed > 0:
		pp.inc("chunks_failed", dx.Failed)
		pp.failed = append(pp.failed, dx.DocID)
	}
	return nil
}

// retimed takes over the period that the document has now that it is held, which may be another one than when it was
// read. A change that comes later finds the facts written.
func (pp *population) retimed(ctx context.Context, dx *DocExtraction) error {
	d, ok := pp.docs.(StoredDocs)
	if !ok {
		return nil
	}
	about, err := d.R.Documents(ctx, []string{dx.DocID})
	if err == nil {
		dx.Period = about[dx.DocID].Period
	}
	return err
}

// later keeps a write for when the document is held. What was planned is known to the run at once.
func (pp *population) later(write func(ctx context.Context) error) {
	pp.writes = append(pp.writes, write)
}

// index builds the label indexes of the ontology's active classes and properties.
func (pp *population) index(o *registry.Ontology) {
	pp.o = o
	pp.clsIx, pp.objIx, pp.dataIx, pp.clsVec = classNames(o), map[string][]propRef{}, map[string][]string{}, nil
	for _, c := range o.ActiveClasses() {
		pp.clsVec = append(pp.clsVec, classVec{id: c.ID, v: pp.emb.Embed(c.Label)})
	}
	for _, p := range o.ActiveProperties("") {
		for _, lab := range append([]string{p.Label}, p.Aliases...) {
			switch k := knowledge.PredKey(lab); {
			case k == "":
			case p.Kind == "object":
				pp.objIx[k] = append(pp.objIx[k], propRef{id: p.ID, inv: lab[0] == '~'})
			default:
				pp.dataIx[k] = append(pp.dataIx[k], p.ID)
			}
		}
	}
}

// trimTilde drops leading inverse markers.
func trimTilde(s string) string {
	for len(s) > 0 && s[0] == '~' {
		s = s[1:]
	}
	return s
}

// mapClass maps a type word to a class: by label or alias, else by label embedding.
func (pp *population) mapClass(label string) string {
	if label == "" {
		return ""
	}
	k := textutil.NormLabel(label)
	if id, ok := pp.clsIx[k]; ok {
		return id
	}
	v := pp.emb.Embed(label)
	best, score := "", 0.0
	for i, c := range pp.clsVec {
		if s := textutil.Cosine(v, c.v); i == 0 || s > score {
			best, score = c.id, s
		}
	}
	if best != "" && score >= pp.p.EmbedMap {
		pp.clsIx[k] = best
		return best
	}
	return ""
}

// compatible tells whether a class satisfies a domain or range: it sits on the same branch.
func (pp *population) compatible(cid, required string) bool {
	return cid == "" || pp.o.IsA(cid, required) || pp.o.IsA(required, cid)
}

// mapObjectProp maps a predicate between two classes to an object property: by label (fitting the signature
// when the classes are known), else the only property between the two classes. A property that is called like the
// predicate but was set up for other classes still takes the fact. What it breaks is noted when it is written, so that
// a person sees that the property is too narrow, and what was said is not lost.
func (pp *population) mapObjectProp(ctx context.Context, f *RawFact, s, o string) (propRef, string, bool) {
	cands := pp.objIx[knowledge.PredKey(f.Predicate)]
	for _, c := range cands {
		if a, b := pp.sides(c, s, o); a && b {
			return c, "label", true
		}
	}
	if len(cands) > 0 && (s == "" || o == "") {
		return cands[0], "label", true
	}
	if s == "" || o == "" {
		return propRef{}, "", false
	}
	if c, ok := pp.namesake(f.Predicate, cands, s, o); ok {
		return c, "label", true
	}
	return pp.bySignature(ctx, f, s, o)
}

// sides tells whether the classes of a subject and an object fit the ends of a property.
func (pp *population) sides(c propRef, s, o string) (bool, bool) {
	p := pp.o.Properties[c.id]
	if c.inv {
		s, o = o, s
	}
	return pp.compatible(s, p.Domain), pp.compatible(o, p.Range)
}

// namesake is the property whose own label, not another name of it, is the predicate, one with a fitting end first.
func (pp *population) namesake(pred string, cands []propRef, s, o string) (propRef, bool) {
	var found propRef
	for _, c := range cands {
		if c.inv || knowledge.PredKey(pp.o.Properties[c.id].Label) != knowledge.PredKey(pred) {
			continue
		}
		if a, b := pp.sides(c, s, o); a || b {
			return c, true
		}
		if found.id == "" {
			found = c
		}
	}
	return found, found.id != ""
}

// bySignature is the only object property between two classes, in either direction, when it can mean the predicate.
func (pp *population) bySignature(ctx context.Context, f *RawFact, s, o string) (propRef, string, bool) {
	var sig []propRef
	for _, p := range pp.o.ActiveProperties("object") {
		if pp.o.IsA(s, p.Domain) && pp.o.IsA(o, p.Range) {
			sig = append(sig, propRef{id: p.ID})
		} else if pp.o.IsA(o, p.Domain) && pp.o.IsA(s, p.Range) {
			sig = append(sig, propRef{id: p.ID, inv: true})
		}
	}
	if len(sig) == 1 && pp.canMean(ctx, f, sig[0].id) {
		return sig[0], "signature", true
	}
	return propRef{}, "", false
}

// canMean asks a backend that knows words whether a predicate can be another wording of a property. "Attend" is none
// of "upset", although both join a person and an event. Each pair is asked once. A backend that works by rules cannot
// tell, and the signature decides.
func (pp *population) canMean(ctx context.Context, f *RawFact, id string) bool {
	if _, ok := pp.be.(Consolidator); !ok {
		return true
	}
	key := [2]string{knowledge.PredKey(f.Predicate), id}
	if can, ok := pp.means[key]; ok {
		return can
	}
	p := pp.o.Properties[id]
	ends := "attribute of " + pp.label(p.Domain)
	if p.Kind == "object" {
		ends = "relates " + pp.label(p.Domain) + " to " + pp.label(p.Range)
	}
	verdict, _, err := pp.be.SameConcept(ctx,
		ConceptCard{Label: f.Predicate, Kind: "property", Definition: ends, Examples: []string{upto(f.Quote, 140)}},
		ConceptCard{Label: p.Label, Kind: "property", Definition: cmp.Or(p.Definition, ends)})
	if err != nil {
		pp.failure = cmp.Or(pp.failure, err)
		return false
	}
	pp.means[key] = verdict != "different"
	return pp.means[key]
}

// mapDataProp maps a predicate of a class to a data property: by label (preferring a fitting datatype), else
// the only property of the class with a datatype that fits a typed value.
func (pp *population) mapDataProp(ctx context.Context, f *RawFact, s, dtype string) (string, string, bool) {
	if id := pp.attributeCalled(f.Predicate, s, dtype); id != "" {
		return id, "label", true
	}
	if s == "" || (dtype != "date" && dtype != "money" && dtype != "integer" && dtype != "number") {
		return "", "", false
	}
	var sig []string
	for _, p := range pp.o.ActiveProperties("data") {
		if pp.o.IsA(s, p.Domain) && knowledge.Compatible(p.Range, dtype) {
			sig = append(sig, p.ID)
		}
	}
	if len(sig) == 1 && pp.canMean(ctx, f, sig[0]) {
		return sig[0], "signature", true
	}
	return "", "", false
}

// attributeCalled is the data property with a name, empty when there is none: one of the class whose datatype fits,
// else one of the class. One that was set up for another class takes the value only from a backend that knows words.
// When rules read such a value, they mostly took the wrong thing for "its".
func (pp *population) attributeCalled(pred, s, dtype string) string {
	_, knows := pp.be.(Consolidator)
	fits, named := "", ""
	for _, id := range pp.dataIx[knowledge.PredKey(pred)] {
		p := pp.o.Properties[id]
		typed := knowledge.Compatible(p.Range, dtype)
		switch ofClass := pp.compatible(s, p.Domain); {
		case ofClass && typed:
			return id
		case ofClass:
			fits = cmp.Or(fits, id)
		case knows && typed && knowledge.PredKey(p.Label) == knowledge.PredKey(pred):
			named = cmp.Or(named, id)
		}
	}
	return cmp.Or(fits, named)
}

// loadEntities indexes the active entities by name and alias and reads the human rules.
func (pp *population) loadEntities(ctx context.Context) error {
	pp.ents, pp.entIx, pp.entKeys = map[string]*pent{}, map[string][]*pent{}, nil
	pp.refIx = map[string][]*pent{}
	rows, err := pp.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return err
	}
	for _, r := range rows {
		pp.indexEntity(&pent{id: store.Str(r, "id"), name: store.Str(r, "name"), class: store.Str(r, "class_id"),
			status: store.Str(r, "status"), aliases: store.Strings(r, "aliases"), locked: store.Bool(r, "locked"),
			said: map[string]int{store.Str(r, "class_id"): 1}})
	}
	pp.cannotLink, pp.mustLink, pp.noEntity = map[[2]string]bool{}, map[string]string{}, map[string]bool{}
	pp.blocked, pp.polarity = map[[3]string]bool{}, map[[2]string]string{}
	if !pp.p.UseRules {
		return nil
	}
	rules, err := pp.k.Review().ActiveRules(ctx, "")
	if err != nil {
		return err
	}
	for _, r := range rules {
		pp.rule(r)
	}
	pp.cannotLink, err = pp.k.KeptApart(ctx)
	return err
}

// rule reads one human rule.
func (pp *population) rule(r knowledge.Rule) {
	s := func(k string) string { return fmt.Sprint(r.Payload[k]) }
	switch r.Kind {
	case "must_link":
		pp.mustLink[textutil.EntityKey(s("name"))] = s("entity_id")
	case "forbid_entity":
		pp.noEntity[textutil.EntityKey(s("name"))] = true
	case "block_fact":
		pp.blocked[[3]string{s("subject"), s("property"), s("object")}] = true
	case "predicate_status":
		pp.polarity[[2]string{s("predicate"), s("property")}] = s("status")
	}
}

// indexEntity adds an entity to the name index under its name and aliases.
func (pp *population) indexEntity(e *pent) {
	pp.ents[e.id] = e
	for _, n := range append([]string{e.name}, e.aliases...) {
		k := textutil.EntityKey(n)
		if _, ok := pp.entIx[k]; !ok {
			pp.entKeys = append(pp.entKeys, k)
		}
		if !containsEnt(pp.entIx[k], e) {
			pp.entIx[k] = append(pp.entIx[k], e)
		}
		if ref := refKey(n); ref != "" && !containsEnt(pp.refIx[ref], e) {
			pp.refIx[ref] = append(pp.refIx[ref], e)
		}
	}
}

// containsEnt tells whether a list holds an entity.
func containsEnt(es []*pent, e *pent) bool {
	for _, x := range es {
		if x.id == e.id {
			return true
		}
	}
	return false
}

// sortedTypes lists the classes counted for a name, most counted first, ties by id.
func sortedTypes(c map[string]int) []string {
	out := make([]string, 0, len(c))
	for k := range c {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if c[out[i]] != c[out[j]] {
			return c[out[i]] > c[out[j]]
		}
		return out[i] < out[j]
	})
	return out
}
