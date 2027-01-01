// Reading one document: every chunk through the backend and the grounding filter, offsets made document-level,
// facts deduplicated, and each fact's speaker and cited context read from the stored body.

package extraction

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"math"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"

	extractionv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Document is what extraction needs of a stored document.
type Document struct {
	ID         string
	Title      string
	SourceType string
	Body       string
	Date       string
	Period     documents.Period // when it holds, as far as that is known
	Revision   int
	Status     string
	Stamp      string // of the text in Body, empty when the store gives none
	About      string // its speakers and what else is known about it
}

// Docs reads documents and their chunks, and remembers which of them population has read.
type Docs interface {
	Document(ctx context.Context, id string) (*Document, error)
	Chunks(ctx context.Context, id string) ([]Chunk, error)
	// MarkExtracted records that the text with a stamp was read, the text as it is now when the stamp is empty.
	MarkExtracted(ctx context.Context, id, stamp string) error
	// Hold runs write, which stores what was read from the text with a stamp, while no deletion or revision of the
	// document is applied. It returns false, without running it, when the document is gone or says something else now.
	Hold(ctx context.Context, id, stamp string, write func(ctx context.Context) error) (bool, error)
	LatestDocs(ctx context.Context, onlyNew bool) ([]string, error)
}

// DocExtraction is what was read from one document, with document-level offsets. Failed counts the chunks that could
// not be read, and Stamp is the one of the text that was.
type DocExtraction struct {
	DocID      string
	SourceType string
	Date       string
	Period     documents.Period
	Revision   int
	Mentions   []Mention
	Facts      []*RawFact
	Hints      []TypeHint
	Dropped    int
	Pieces     int
	Failed     int
	Stamp      string
}

// factKey identifies a fact inside one document for deduplication.
type factKey struct {
	start         int
	subject, pred string
	target        string
}

// ExtractDocument reads every chunk of a document.
func ExtractDocument(ctx context.Context, docs Docs, be Backend, docID string, schema *SchemaView) (
	_ *DocExtraction, err error) {
	ctx, done := telemetry.Work(ctx, "extraction", "document")
	defer func() { done(err) }()
	if err := cancelled(ctx); err != nil {
		return nil, err
	}
	doc, err := docs.Document(ctx, docID)
	if err != nil {
		return nil, err
	}
	chunks, err := docs.Chunks(ctx, docID)
	if err != nil {
		return nil, err
	}
	dc := be.Prepare(ctx, chunks)
	out := &DocExtraction{DocID: docID, SourceType: doc.SourceType, Date: doc.Date, Period: doc.Period,
		Revision: doc.Revision, Stamp: doc.Stamp, Pieces: len(chunks)}
	names := knowledge.NamingOf(doc.Title, doc.Body, doc.About)
	seenF := map[factKey]bool{}
	seenM := map[[2]int]bool{}
	for _, ch := range chunks {
		raw, err := be.Extract(ctx, ch, schema, dc)
		if err != nil {
			return nil, err
		}
		if raw.Failed {
			out.Failed++
		}
		ex, dropped := ground(ch, raw)
		out.Dropped += raw.Dropped + dropped
		for _, m := range ex.Mentions {
			m.Start, m.End = m.Start+ch.Start, m.End+ch.Start
			if k := [2]int{m.Start, m.End}; !seenM[k] {
				seenM[k] = true
				m.Speaker = inLabel(doc, m.Start, m.End)
				out.Mentions = append(out.Mentions, m)
			}
		}
		for _, f := range ex.Facts {
			if k := placeFact(doc, ch, f); !seenF[k] {
				seenF[k] = true
				if !names.Has(f.Subject) {
					f.Unnamed = f.Subject
				}
				out.Facts = append(out.Facts, f)
			}
		}
		for _, h := range ex.Hints {
			h.Start, h.End = h.Start+ch.Start, h.End+ch.Start
			out.Hints = append(out.Hints, h)
		}
	}
	return out, nil
}

// placeFact moves a fact of a chunk to its place in the document, with who says it and the words around it, and returns
// what identifies it there.
func placeFact(doc *Document, ch Chunk, f *RawFact) factKey {
	f.Start, f.End = f.Start+ch.Start, f.End+ch.Start
	transcript := doc.SourceType == "transcript"
	if transcript {
		if sp := speakerAt(doc.Body, f.Start); sp != "" {
			f.Speaker = sp
		}
	}
	f.CitedContext = citeContext(doc.Body, ch, f, transcript)
	k := factKey{f.Start, textutil.EntityKey(f.Subject), f.Predicate, f.Object}
	if f.Object == "" {
		k.target = f.Value
	}
	return k
}

// about is the document as far as the time of its facts depends on it.
func (dx *DocExtraction) about() documents.Document {
	return documents.Document{ID: dx.DocID, Date: dx.Date, Period: dx.Period}
}

// evidenceOf is the evidence span of a fact read from a document.
func evidenceOf(dx *DocExtraction, f *RawFact) knowledge.Span {
	return knowledge.Span{DocID: dx.DocID, Revision: dx.Revision, Start: f.Start, End: f.End, Quote: f.Quote,
		Speaker: f.Speaker, Context: f.CitedContext}
}

// datedEvidence is the evidence span of a fact that holds from vf to vt. A start that is the document's own is not one
// that the quote states.
func datedEvidence(dx *DocExtraction, f *RawFact, vf, vt string) knowledge.Span {
	sp := evidenceOf(dx, f)
	if vf == dx.about().Start() {
		vf = ""
	}
	sp.Dated, sp.From, sp.To = true, vf, vt
	return sp
}

// prefetch warms a caching backend in parallel: every chunk's extraction and, optionally, every grounded fact's
// verification. The sequential pipeline then reads the answers from the backend's cache, so results do not
// depend on timing. A no-op for a backend with one worker or none (the heuristic one).
func prefetch(ctx context.Context, docs Docs, be Backend, docIDs []string, schema *SchemaView, verify bool,
	c *clock) {
	n := workers(be)
	if n <= 1 {
		return
	}
	type job struct {
		ch  Chunk
		dc  map[string]any
		doc string
	}
	var jobs []job
	for _, d := range docIDs {
		chunks, err := docs.Chunks(ctx, d)
		if err != nil {
			continue
		}
		dc := be.Prepare(ctx, chunks)
		for _, ch := range chunks {
			jobs = append(jobs, job{ch, dc, d})
		}
	}
	check := newVerifier(ctx, be, n, c)
	defer check.wait()
	parallel(n, len(jobs), func(i int) {
		if cancelled(ctx) != nil {
			return
		}
		start := time.Now()
		raw, err := be.Extract(ctx, jobs[i].ch, schema, jobs[i].dc)
		c.add(jobs[i].doc, stepRead, start)
		if err != nil || !verify {
			return
		}
		ex, _ := ground(jobs[i].ch, raw)
		check.add(jobs[i].doc, ex.Facts)
	})
}

// verifier has a backend verify facts on a few goroutines of its own, so that the facts of one chunk are checked while
// others are still being read. How long a model thinks about a chunk differs widely.
type verifier struct {
	ctx  context.Context
	be   Backend
	free chan struct{}
	wg   sync.WaitGroup
	c    *clock
}

// newVerifier makes a verifier that asks n times at once.
func newVerifier(ctx context.Context, be Backend, n int, c *clock) *verifier {
	return &verifier{ctx: ctx, be: be, c: c, free: make(chan struct{}, n)}
}

// add lines up facts of a document and returns at once.
func (v *verifier) add(doc string, facts []*RawFact) {
	for _, f := range facts {
		v.wg.Go(func() {
			v.free <- struct{}{}
			defer func() { <-v.free }()
			if cancelled(v.ctx) == nil {
				start := time.Now()
				_, _, _ = v.be.Verify(v.ctx, f, f.Quote)
				v.c.add(doc, stepVerify, start)
			}
		})
	}
}

// wait returns once every fact was checked.
func (v *verifier) wait() { v.wg.Wait() }

// parallel runs fn over [0, n) on at most w goroutines.
func parallel(w, n int, fn func(i int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(w, max(n, 1)) {
		wg.Go(func() {
			for i := range next {
				fn(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

// Instance population: closed extraction against the latest accepted ontology, grounding,
// schema mapping, entity resolution, validation and calibrated confidence, then the fact is written through the
// knowledge domain. Confident, valid, asserted facts are live at once, a low score only flags a fact for a look,
// and what breaks the schema waits for review. Nothing is silently dropped except what a human rule blocks.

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

// DefaultPopParams are the defaults (time read by the backend).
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
	id, name, class string
	aliases         []string
	locked          bool
	said            map[string]int // in how many documents of this run the text itself gives it a class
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
	left       map[[2]string]string // the entities that lost all of their sources, by class and name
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
	clock      *clock
	doc        string // the document that is being mapped
}

// newPopulation prepares a population run over the documents, the registry's ontology and the knowledge domain.
func newPopulation(docs Docs, reg *registry.Store, k *knowledge.Knowledge, be Backend, p PopParams) *population {
	return &population{docs: docs, reg: reg, k: k, be: be, p: p, emb: textutil.NewLabelEmbedder(1024),
		stats: map[string]int{}, means: map[[2]string]bool{},
		clock: &clock{took: map[string]map[string]time.Duration{}}}
}

// The steps of reading a document whose time is kept, in order.
const (
	stepRead   = "read"
	stepVerify = "verify"
	stepMap    = "map"
	stepWrite  = "write"
)

// clock adds up how long each step took for each document. A nil clock keeps nothing.
type clock struct {
	mu   sync.Mutex
	took map[string]map[string]time.Duration
}

// add books the time since a moment.
func (c *clock) add(doc, step string, since time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.took[doc] == nil {
		c.took[doc] = map[string]time.Duration{}
	}
	c.took[doc][step] += time.Since(since)
}

// take returns the times of a document and forgets them.
func (c *clock) take(doc string) map[string]time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.took[doc]
	if out == nil {
		out = map[string]time.Duration{}
	}
	delete(c.took, doc)
	return out
}

// readingOf is what became of the facts of a document, from the counters of the run before and after it.
func (pp *population) readingOf(ctx context.Context, dx *DocExtraction, before map[string]int) *extractionv1.Reading {
	n := func(k string) int32 { return int32(pp.stats[k] - before[k]) }
	out := &extractionv1.Reading{At: store.Now(), Reader: pp.be.Name(ctx), Pieces: int32(dx.Pieces),
		Read: int32(len(dx.Facts) + dx.Dropped), NotInText: int32(dx.Dropped),
		NoPlace: n("unmapped_facts") + n("unresolved_facts"), Known: n("support_added"), Usable: n("committed"),
		Waiting: max(0, n("queued")), Flagged: max(0, n("flagged")), Refused: n("rule_blocked")}
	took := pp.clock.take(dx.DocID)
	took[stepMap] -= took[stepVerify]
	for _, step := range []string{stepRead, stepVerify, stepMap, stepWrite} {
		out.Steps = append(out.Steps, &extractionv1.StepTime{Step: step,
			TookMs: max(0, float64(took[step].Microseconds())/1000)})
	}
	return out
}

// keeper keeps what became of the facts of a document.
type keeper interface {
	KeepReading(ctx context.Context, id string, r *extractionv1.Reading) error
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
	pp.index(o.ForReading())
	ctx = knowledge.FixOntology(ctx, o)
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
	out["ontology_version"], out["backend"] = o.VersionString(), pp.be.Name(ctx)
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
			prefetch(ahead, pp.docs, pp.be, batches[i], view, true, pp.clock)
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
			start := time.Now()
			dx, err := ExtractDocument(ctx, pp.docs, pp.be, id, view)
			pp.clock.add(id, stepRead, start)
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
	start := time.Now()
	if err := pp.document(ctx, dx); err != nil {
		return err
	}
	pp.clock.add(dx.DocID, stepMap, start)
	there, err := pp.docs.Hold(ctx, dx.DocID, dx.Stamp, func(ctx context.Context) error {
		if err := pp.retimed(ctx, dx); err != nil {
			return err
		}
		start := time.Now()
		for _, write := range pp.writes {
			if err := write(ctx); err != nil {
				return err
			}
		}
		pp.clock.add(dx.DocID, stepWrite, start)
		return pp.mark(ctx, dx, stats)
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

// mark records that a document was read and what became of its facts, unless a part of it could not be read.
func (pp *population) mark(ctx context.Context, dx *DocExtraction, before map[string]int) error {
	if dx.Failed > 0 {
		return nil
	}
	if err := pp.docs.MarkExtracted(ctx, dx.DocID, dx.Stamp); err != nil {
		return err
	}
	if k, ok := pp.docs.(keeper); ok {
		return k.KeepReading(ctx, dx.DocID, pp.readingOf(ctx, dx, before))
	}
	return nil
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
	return cid == "" || pp.kin(cid, required)
}

// kin tells whether two classes are on one branch. A class that is being phased out also stands where the class that
// replaces it does, so what a text now calls by the new class is still the entity that is there under the old one.
func (pp *population) kin(a, b string) bool {
	for _, x := range []string{a, pp.o.Successor(a)} {
		for _, y := range []string{b, pp.o.Successor(b)} {
			if pp.o.IsA(x, y) || pp.o.IsA(y, x) {
				return true
			}
		}
	}
	return false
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

// loadEntities indexes the entities that a name can mean by name and alias and reads the human rules.
func (pp *population) loadEntities(ctx context.Context) error {
	pp.ents, pp.entIx, pp.entKeys = map[string]*pent{}, map[string][]*pent{}, nil
	pp.refIx = map[string][]*pent{}
	rows, err := pp.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: knowledge.Present,
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return err
	}
	for _, r := range rows {
		pp.indexEntity(&pent{id: store.Str(r, "id"), name: store.Str(r, "name"), class: store.Str(r, "class_id"),
			aliases: store.Strings(r, "aliases"), locked: store.Bool(r, "locked"),
			said: map[string]int{store.Str(r, "class_id"): 1}})
	}
	left, err := pp.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", knowledge.Orphaned),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}, Cols: []string{"id", "name", "class_id"}})
	if err != nil {
		return err
	}
	pp.left = map[[2]string]string{}
	for _, r := range left {
		pp.left[[2]string{store.Str(r, "class_id"), textutil.EntityKey(store.Str(r, "name"))}] = store.Str(r, "id")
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

// population of one document: types per name, facts mapped to the schema, entities resolved (typed mentions
// first, then names typed only through a property signature), mentions recorded, then each fact asserted.

// planned is a fact mapped to the schema, waiting for its entities.
type planned struct {
	f       *RawFact
	sk, ok  string
	pid     string
	inv     bool
	how     string
	literal string
	hasLit  bool
}

// docState is what population knows about the names of one document.
type docState struct {
	pp      *population
	types   map[string]map[string]int
	surface map[string]string
	said    map[string]bool // names whose class the text itself gives, not only the label of a speaker
}

// docType is the class a name has in the document: its most counted leaf class, else the class of a known
// entity with the name.
func (s *docState) docType(k string) string {
	c := s.types[k]
	if len(c) == 0 {
		if known := s.pp.entIx[k]; len(known) > 0 {
			return known[0].class
		}
		return ""
	}
	anc := strset{}
	for cid := range c {
		for _, a := range s.pp.o.Ancestors(cid) {
			anc[a] = true
		}
	}
	leaf := map[string]int{}
	for cid, n := range c {
		if !anc[cid] {
			leaf[cid] = n
		}
	}
	if len(leaf) == 0 {
		leaf = c
	}
	return sortedTypes(leaf)[0]
}

// tally counts a class for a name.
func tally(m map[string]map[string]int, k, cid string) {
	if m[k] == nil {
		m[k] = map[string]int{}
	}
	m[k][cid]++
}

// onBranch tells whether a class is above or below one that the text gives a name.
func (s *docState) onBranch(k, cid string) bool {
	for c := range s.types[k] {
		if s.pp.o.IsA(c, cid) || s.pp.o.IsA(cid, c) {
			return true
		}
	}
	return false
}

// setSurface remembers the first wording of a name.
func (s *docState) setSurface(k, text string) {
	if _, ok := s.surface[k]; !ok {
		s.surface[k] = text
	}
}

// unmap records something the ontology has no class or property for.
func (pp *population) unmap(docID, kind, label, context string) {
	pp.unmapped = append(pp.unmapped, store.Row{"doc_id": docID, "kind": kind, "label": label, "context": context})
}

// document plans what one document's extraction adds to the knowledge base: it asks the backend what it has to and
// lines up the writes, and writes nothing itself.
func (pp *population) document(ctx context.Context, dx *DocExtraction) error {
	sameTables([]*DocExtraction{dx}, pp.o)
	tidyRefs([]*DocExtraction{dx}, func(word string) bool { return pp.mapClass(word) != "" })
	pp.doc = dx.DocID
	s := &docState{pp: pp, types: map[string]map[string]int{}, surface: map[string]string{}, said: map[string]bool{}}
	pp.typesOf(dx, s)
	plans, inferred := pp.plan(ctx, dx, s)
	if pp.failure != nil {
		return pp.failure
	}
	entOf, err := pp.resolveAll(ctx, s, plans, inferred)
	if err != nil {
		return err
	}
	pp.inferred = map[string]bool{}
	for k := range inferred {
		if s.docType(k) == "" || len(s.types[k]) == 0 {
			pp.inferred[k] = true
		}
	}
	pp.mentions(dx, entOf)
	for _, pl := range plans {
		sid, oid, ok := pl.ends(entOf)
		if !ok {
			pp.inc("unresolved_facts", 1)
			continue
		}
		ti := pp.inferred[pl.sk] || (pl.ok != "" && pp.inferred[pl.ok])
		if err := pp.assert(ctx, dx, pl, sid, oid, ti); err != nil {
			return err
		}
	}
	return nil
}

// ends are the entities a planned fact goes from and to, false when one of them was not found.
func (pl planned) ends(entOf map[string]string) (string, string, bool) {
	sid, oid := entOf[pl.sk], ""
	if pl.ok != "" {
		oid = entOf[pl.ok]
	}
	if pl.inv {
		sid, oid = oid, sid
	}
	return sid, oid, sid != "" && (pl.ok == "" || oid != "")
}

// typesOf counts the classes each name is given in the document. What the text says of a name counts before the label
// of a speaker, which often gets a type that only says that somebody spoke. A class from a label still counts when it
// is on one branch with what the text says, since it may be the more specific one.
func (pp *population) typesOf(dx *DocExtraction, s *docState) {
	labels := map[string]map[string]int{}
	for _, m := range dx.Mentions {
		if m.Pronoun {
			continue
		}
		s.setSurface(textutil.EntityKey(m.Text), m.Text)
		if cid := pp.mapClass(m.TypeLabel); cid != "" && m.Speaker {
			tally(labels, textutil.EntityKey(m.Text), cid)
		} else if cid != "" {
			tally(s.types, textutil.EntityKey(m.Text), cid)
		} else if m.TypeLabel != "" {
			pp.unmap(dx.DocID, "class", m.TypeLabel, m.Text)
		}
	}
	for _, f := range dx.Facts {
		for _, nt := range [][2]string{{f.Subject, f.SubjectType}, {f.Object, f.ObjectType}} {
			if nt[0] == "" {
				continue
			}
			s.setSurface(textutil.EntityKey(nt[0]), nt[0])
			if cid := pp.mapClass(nt[1]); cid != "" && len(s.types[textutil.EntityKey(nt[0])]) == 0 {
				tally(s.types, textutil.EntityKey(nt[0]), cid)
			}
		}
	}
	s.addLabels(labels)
}

// addLabels adds the classes that speakers' labels give, without those that are on another branch than what the text
// says of the same name.
func (s *docState) addLabels(labels map[string]map[string]int) {
	for k := range s.types {
		s.said[k] = true
	}
	for k, read := range labels {
		for cid := range read {
			if s.said[k] && !s.onBranch(k, cid) {
				delete(read, cid)
			}
		}
		if s.types[k] == nil {
			s.types[k] = map[string]int{}
		}
		for cid, n := range read {
			s.types[k][cid] += n
		}
	}
}

// plan maps every fact to the schema and notes the classes property signatures imply for untyped names.
func (pp *population) plan(ctx context.Context, dx *DocExtraction, s *docState) ([]planned, map[string]string) {
	var out []planned
	inferred := map[string]string{}
	infer := func(k, need string) {
		if _, ok := inferred[k]; !ok {
			inferred[k] = need
		}
	}
	for _, read := range dx.Facts {
		f := pp.polarised(read)
		sk := textutil.EntityKey(f.Subject)
		sCls := s.docType(sk)
		isRel, ok := f.HasObject, ""
		if isRel {
			ok = textutil.EntityKey(f.Object)
		}
		vk := textutil.EntityKey(f.Value)
		if !isRel && f.Datatype == "" && (len(s.types[vk]) > 0 || len(pp.entIx[vk]) > 0) {
			isRel, ok = true, vk
			s.setSurface(ok, f.Value)
		}
		if isRel {
			if pl := pp.planRelation(ctx, dx, s, f, sk, ok, sCls, infer); pl != nil {
				out = append(out, *pl)
			}
			continue
		}
		dtype, _ := knowledge.Normalize(valueOf(f), f.Datatype)
		pid, how, found := pp.mapDataProp(ctx, f, sCls, dtype)
		if m := pp.repairAttribute(ctx, f, pid, sCls, dtype); m != nil {
			f, pid, how, found = m.f, m.ref.id, m.how, true
		}
		if !found {
			pp.inc("unmapped_facts", 1)
			pp.unmap(dx.DocID, "property", f.Predicate, f.Quote)
			continue
		}
		if sCls == "" {
			infer(sk, pp.o.Properties[pid].Domain)
		}
		out = append(out, planned{f: f, sk: sk, pid: pid, how: how, literal: f.Value, hasLit: f.HasValue})
	}
	return out, inferred
}

// valueOf is a fact's value, nil when it has none.
func valueOf(f *RawFact) any {
	if !f.HasValue {
		return nil
	}
	return f.Value
}

// planRelation maps a relation to an object property (or, for an untyped object, to a data property that reads
// it as a literal), nil when it maps to nothing.
func (pp *population) planRelation(ctx context.Context, dx *DocExtraction, s *docState, f *RawFact,
	sk, ok, sCls string, infer func(k, need string)) *planned {
	oCls := ""
	if ok != "" {
		oCls = s.docType(ok)
	}
	ref, how, found := pp.mapObjectProp(ctx, f, sCls, oCls)
	if !found && oCls == "" {
		if pid, dh, dok := pp.mapDataProp(ctx, f, sCls, "string"); dok {
			return &planned{f: f, sk: sk, pid: pid, how: dh, literal: f.Object, hasLit: f.HasObject}
		}
	}
	if m := pp.repairRelation(ctx, f, ref, found, sCls, oCls); m != nil {
		f, ref, how, found = m.f, m.ref, m.how, true
		sk, ok = textutil.EntityKey(f.Subject), textutil.EntityKey(f.Object)
	}
	if !found {
		pp.inc("unmapped_facts", 1)
		pp.unmap(dx.DocID, "property", f.Predicate, f.Quote)
		return nil
	}
	p := pp.o.Properties[ref.id]
	first, second := p.Domain, p.Range
	if ref.inv {
		first, second = p.Range, p.Domain
	}
	for _, kn := range [][2]string{{sk, first}, {ok, second}} {
		if s.docType(kn[0]) == "" {
			infer(kn[0], kn[1])
		}
	}
	return &planned{f: f, sk: sk, ok: ok, pid: ref.id, inv: ref.inv, how: how}
}

// resolveAll resolves every typed or used name of the document to an entity.
func (pp *population) resolveAll(ctx context.Context, s *docState, plans []planned, inferred map[string]string) (
	map[string]string, error) {
	used := strset{}
	for _, pl := range plans {
		for _, k := range []string{pl.sk, pl.ok} {
			if k != "" {
				used[k] = true
			}
		}
	}
	keys := strset{}
	keys.union(used)
	for k := range s.types {
		keys[k] = true
	}
	entOf := map[string]string{}
	for _, k := range keys.sorted() {
		cls := s.docType(k)
		need, inf := inferred[k]
		wasInferred := cls == "" && inf
		if wasInferred {
			cls = need
		}
		if cls == "" && !used[k] {
			continue
		}
		surf, ok := s.surface[k]
		if !ok {
			surf = k
		}
		id, created, err := pp.resolve(ctx, surf, cls, s.said[k])
		if err != nil {
			return nil, err
		}
		entOf[k] = id
		if created && wasInferred {
			pp.inc("types_inferred", 1)
		}
	}
	return entOf, nil
}

// mentions records where the document names each resolved entity. A document that is read again keeps the mentions that
// are the same and loses the ones that are not found any more, unless a part of it could not be read.
func (pp *population) mentions(dx *DocExtraction, entOf map[string]string) {
	var rows []store.Row
	for _, m := range dx.Mentions {
		if m.Pronoun {
			continue
		}
		if eid := entOf[textutil.EntityKey(m.Text)]; eid != "" {
			cls := ""
			if e := pp.ents[eid]; e != nil {
				cls = e.class
			}
			rows = append(rows, store.Row{"doc_id": dx.DocID, "start": m.Start, "end": m.End, "text": m.Text,
				"entity_id": eid, "class_id": cls})
		}
	}
	pp.later(func(ctx context.Context) error { return pp.rewrite(ctx, dx, rows) })
}

// rewrite brings the stored mentions of a document in line with the ones just read.
func (pp *population) rewrite(ctx context.Context, dx *DocExtraction, rows []store.Row) error {
	st := pp.k.Store()
	return st.InTx(ctx, func(ctx context.Context) error {
		had, err := st.Rows(ctx, knowledge.Mentions, store.Query{Where: expr.Eq("doc_id", dx.DocID)})
		if err != nil {
			return err
		}
		fresh, stale := changedMentions(had, rows)
		if len(stale) > 0 && dx.Failed == 0 {
			if _, err := st.Delete(ctx, knowledge.Mentions, expr.In("id", stale...)); err != nil {
				return err
			}
		}
		if len(fresh) == 0 {
			return nil
		}
		return st.InsertMany(ctx, knowledge.Mentions, fresh)
	})
}

// changedMentions compares the mentions a document had with the ones just read: the rows that are new, and the ids of
// those that are there no more.
func changedMentions(had, read []store.Row) ([]store.Row, []string) {
	key := func(r store.Row) string {
		return fmt.Sprint(store.Int(r, "start"), store.Int(r, "end"), store.Str(r, "entity_id"),
			store.Str(r, "class_id"), store.Str(r, "text"))
	}
	left := map[string][]string{}
	for _, r := range had {
		left[key(r)] = append(left[key(r)], store.Str(r, "id"))
	}
	var fresh []store.Row
	for _, r := range read {
		if ids := left[key(r)]; len(ids) > 0 {
			left[key(r)] = ids[1:]
			continue
		}
		fresh = append(fresh, r)
	}
	var stale []string
	for _, k := range basic.SortedKeys(left) {
		stale = append(stale, left[k]...)
	}
	return fresh, stale
}

// Entity resolution during population: blocking by normalised name and aliases, then class compatibility.
// near-miss names go to the backend's set clustering. Human must-link, cannot-link and forbid rules win.

// pronouns are the words a reader may give as a name though they name nobody.
var pronouns = []string{"we", "us", "our", "i", "my", "they", "them", "their", "it", "its"}

// articles are the words in front of a name that are no part of it.
var articles = []string{"the", "a", "an", "our", "their"}

// determiners are words that point at a thing and are no name of it, whatever their case.
var determiners = append([]string{"this", "that", "these", "those", "my", "your", "his", "her"}, articles...)

// fullName drops a leading article: "the Apex plan" is called "Apex plan".
func fullName(name string) string {
	words := strings.Fields(name)
	if len(words) > 1 && slices.Contains(articles, strings.ToLower(words[0])) {
		words = words[1:]
	}
	return strings.Join(words, " ")
}

// bareName drops a leading article and a trailing type word of the entity's own class branch: "the Apex plan"
// and "Nordics territory" name "Apex" and "Nordics".
func (pp *population) bareName(name, cls string) string {
	words := strings.Fields(fullName(name))
	for _, n := range []int{2, 1} {
		if len(words) <= n {
			continue
		}
		if pp.typeWord(strings.Join(words[len(words)-n:], " "), cls) && !possessive(words[len(words)-n-1]) {
			words = words[:len(words)-n]
			break
		}
	}
	if len(words) == 0 {
		return name
	}
	return strings.Join(pp.bareCode(pp.bareRole(words, cls), cls), " ")
}

// possessive tells whether a word only says whose something is. "Ann's family" is not called "Ann's".
func possessive(word string) bool {
	for _, end := range []string{"'s", "’s", "s'", "s’"} {
		if strings.HasSuffix(word, end) {
			return true
		}
	}
	return false
}

// bareRole drops the type words in front of a name: "claims handler Stefan Bianchi" names "Stefan Bianchi".
func (pp *population) bareRole(words []string, cls string) []string {
	n := slices.IndexFunc(words, func(w string) bool { return strings.ToLower(w) != w })
	if n > 0 && pp.typeWord(strings.Join(words[:n], " "), cls) {
		return words[n:]
	}
	return words
}

// bareCode drops the type words in front of a code: "auto policy AP-6377" names "AP-6377". Words that may belong to
// the name, as in "Dell server R740", are kept with it.
func (pp *population) bareCode(words []string, cls string) []string {
	n := len(words) - 1
	if n < 1 || !strings.ContainsFunc(words[n], unicode.IsDigit) || !strings.ContainsFunc(words[n], unicode.IsLetter) {
		return words
	}
	named := slices.ContainsFunc(words[:n-1], func(w string) bool { return strings.ToLower(w) != w })
	if pp.typeWord(strings.Join(words[:n], " "), cls) || !named && pp.typeWord(words[n-1], cls) {
		return words[n:]
	}
	return words
}

// typeWord tells whether a text is the label or another name of a class on the branch of cls.
func (pp *population) typeWord(text, cls string) bool {
	c, ok := pp.clsIx[textutil.NormLabel(text)]
	return ok && (cls == "" || pp.kin(cls, c))
}

// nameless tells whether a text a reader gave as a name is none: a pronoun, or the word for the kind of thing itself,
// such as "Account" for an account.
func (pp *population) nameless(name, cls string) bool {
	if utf8.RuneCountInString(name) > 1 && strings.ToUpper(name) == name {
		return false
	}
	return slices.Contains(pronouns, strings.ToLower(name)) || cls != "" && pp.typeWord(name, cls)
}

// shownName is what a new entity is called. A type word at the end stays, because without it "LGBTQ rights" and "LGBTQ
// support group" would both be "LGBTQ". One in front goes, and so does one behind a number: "claims handler Stefan
// Bianchi" is "Stefan Bianchi", "T-204 ticket" is "T-204".
func shownName(name, bare string) string {
	if full := fullName(name); refKey(bare) == "" && strings.HasPrefix(full, bare+" ") {
		return full
	}
	return bare
}

// resolve returns the entity a name of a class refers to and whether it was created. "" when the name names
// no entity (a forbidden name, a pronoun, a type word, or an untyped name nobody knows). said tells that the text
// itself gives the name its class. When documents give a name unrelated classes, the one that more of them state wins.
func (pp *population) resolve(ctx context.Context, name, cls string, said bool) (string, bool, error) {
	bare := pp.bareName(name, cls)
	shown := shownName(name, bare)
	keys := slices.Compact([]string{textutil.EntityKey(shown), textutil.EntityKey(bare)})
	if pp.nameless(name, cls) || slices.ContainsFunc(keys, func(k string) bool { return pp.noEntity[k] }) {
		return "", false, nil
	}
	if id, err := pp.forced(ctx, keys); id != "" || err != nil {
		return id, false, err
	}
	cands, err := pp.candidates(ctx, bare, keys, cls)
	if err != nil {
		return "", false, err
	}
	cands = slices.DeleteFunc(cands, func(e *pent) bool {
		return slices.ContainsFunc(keys, func(k string) bool { return pp.cannotLink[[2]string{k, e.id}] })
	})
	for _, e := range cands {
		if cls == "" || pp.kin(cls, e.class) {
			pp.join(e, shown, keys[0], cls)
			e.heard(cls, said)
			return e.id, false, nil
		}
	}
	if cls == "" {
		return "", false, nil
	}
	for _, e := range cands {
		if textutil.EntityKey(e.name) != keys[0] || pp.disjoint(cls, e.class) {
			continue
		}
		pp.disagree(e, shown, cls, said)
		return e.id, false, nil
	}
	id := pp.add(ctx, shown, bare, cls)
	pp.ents[id].heard(cls, said)
	return id, true, nil
}

// disagree settles that a name is given a class unrelated to the one its entity has: the one that more documents state
// wins, and otherwise a person is asked.
func (pp *population) disagree(e *pent, shown, cls string, said bool) {
	e.heard(cls, said)
	current := e.class
	if said && !e.locked && pp.support(e, cls) > pp.support(e, current) && !pp.joins(e, cls) {
		pp.retype(e, cls, "more sources say so")
		pp.inc("reclassed", 1)
		return
	}
	pp.later(func(ctx context.Context) error { return pp.typeConflict(ctx, e.id, shown, current, cls) })
}

// heard notes that the text of one more document gives an entity a class.
func (e *pent) heard(cls string, said bool) {
	if !said || cls == "" {
		return
	}
	if e.said == nil {
		e.said = map[string]int{}
	}
	e.said[cls]++
}

// support is how many documents give an entity a class or one on the same branch.
func (pp *population) support(e *pent, cls string) int {
	n := 0
	for c, docs := range e.said {
		if pp.o.IsA(c, cls) || pp.o.IsA(cls, c) {
			n += docs
		}
	}
	return n
}

// forced is the entity a reviewer's must-link rule ties one of the names to, "" when there is none.
func (pp *population) forced(ctx context.Context, keys []string) (string, error) {
	for _, k := range keys {
		if pp.mustLink[k] == "" {
			continue
		}
		e, err := pp.k.Entity(ctx, pp.mustLink[k])
		if id := store.Str(e, "id"); id != "" || err != nil {
			return id, err
		}
	}
	return "", nil
}

// shortName tells whether a name without its type word is a name of its own that nothing else has: "Apex" of "Apex
// plan" is, "tasty and easy" of a recipe and "Ann's family" of a trip are not.
func (pp *population) shortName(bare string) bool {
	for w := range strings.FieldsSeq(bare) {
		if r, _ := utf8.DecodeRuneInString(w); unicode.IsLower(r) || possessive(w) {
			return false
		}
	}
	return !slices.Contains(determiners, strings.ToLower(bare)) && len(pp.entIx[textutil.EntityKey(bare)]) == 0
}

// add adds a new entity and indexes it, or brings the one back that had lost all of its sources. Its name without the
// type word is another name of it when it can stand alone.
func (pp *population) add(ctx context.Context, name, bare, cls string) string {
	was := [2]string{cls, textutil.EntityKey(name)}
	id, back := pp.left[was]
	if delete(pp.left, was); !back {
		id = textutil.NewIDIn(ctx, knowledge.Entities.IDPrefix)
	}
	aliases := []string{}
	if bare != name && pp.shortName(bare) {
		aliases = append(aliases, bare)
	}
	pp.later(func(ctx context.Context) error {
		_, err := pp.k.AddEntity(ctx, knowledge.NewEntity{ID: id, ClassID: cls, Name: name, Aliases: aliases,
			Origin: "agent", Back: back})
		return err
	})
	pp.indexEntity(&pent{id: id, name: name, class: cls, aliases: slices.Clone(aliases)})
	if knowledge.Joins(knowledge.OntologyView{O: pp.o}, "", cls) != "" {
		pp.inc("entities_waiting", 1)
		return id
	}
	pp.inc("entities_created", 1)
	return id
}

// candidates are the entities with one of the keys, those with the first one first. A reference nobody has gets
// the thing of its class with the same number, and another long name the near misses the backend clusters with it.
func (pp *population) candidates(ctx context.Context, name string, keys []string, cls string) ([]*pent, error) {
	var cands []*pent
	for _, k := range keys {
		for _, e := range pp.entIx[k] {
			if !containsEnt(cands, e) {
				cands = append(cands, e)
			}
		}
	}
	if len(cands) > 0 || !pp.p.FuzzyNames {
		return cands, nil
	}
	if e := pp.sameRef(name, cls); e != nil {
		return []*pent{e}, nil
	}
	k := textutil.EntityKey(name)
	if utf8.RuneCountInString(k) < 8 {
		return nil, nil
	}
	return pp.nearMisses(ctx, name, k)
}

// nearMisses are the entities one edit away from a name that the backend clusters with it.
func (pp *population) nearMisses(ctx context.Context, name, k string) ([]*pent, error) {
	var cands []*pent
	near := pp.nearKeys(name, k)
	if len(near) == 0 {
		return nil, nil
	}
	names := []string{name}
	for _, e := range near {
		names = append(names, e.name)
	}
	groups, err := pp.be.ClusterEntities(ctx, names)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if !slices.Contains(g, 0) {
			continue
		}
		for _, i := range g {
			if i > 0 {
				cands = append(cands, near[i-1])
			}
		}
	}
	return cands, nil
}

// join links a name to an entity: a more specific class retypes it (unless a person fixed its type) and a new
// wording of its name becomes an alias.
func (pp *population) join(e *pent, name, k, cls string) {
	if cls != "" && cls != e.class && pp.o.IsA(cls, e.class) && !e.locked {
		if current := e.class; pp.joins(e, cls) {
			pp.later(func(ctx context.Context) error { return pp.typeConflict(ctx, e.id, name, current, cls) })
		} else {
			pp.retype(e, cls, "")
		}
	}
	if textutil.EntityKey(e.name) == k || slices.Contains(e.aliases, name) {
		return
	}
	e.aliases = append(e.aliases, name)
	pp.later(func(ctx context.Context) error { return pp.alias(ctx, e.id, name) })
	pp.indexEntity(e)
}

// joins tells whether an entity would come onto a fixed list with another class. Only a person can do that, so agents
// leave its class as it is.
func (pp *population) joins(e *pent, cls string) bool {
	return knowledge.Joins(knowledge.OntologyView{O: pp.o}, e.class, cls) != ""
}

// alias adds a wording to the names an entity has by now.
func (pp *population) alias(ctx context.Context, id, name string) error {
	r, err := pp.k.Store().Get(ctx, knowledge.Entities, id)
	if err != nil || r == nil {
		return err
	}
	had := store.Strings(r, "aliases")
	if slices.Contains(had, name) {
		return nil
	}
	_, err = pp.k.Store().Update(ctx, knowledge.Entities, expr.Eq("id", id), "",
		store.Row{"aliases": basic.Anys(append(had, name))})
	return err
}

// retype gives an entity a more specific class and logs it, unless a person fixed its type by then.
func (pp *population) retype(e *pent, cls, why string) {
	op := map[string]any{"op": "retype_entity", "id": e.id, "from": e.class, "to": cls}
	if why != "" {
		op["why"] = why
	}
	pp.later(func(ctx context.Context) error {
		n, err := pp.k.Store().Update(ctx, knowledge.Entities, expr.And(expr.Eq("id", e.id),
			expr.Eq("locked", false)), "", store.Row{"class_id": cls})
		if err != nil || n == 0 {
			return err
		}
		_, err = pp.k.Store().Insert(ctx, knowledge.Oplog, store.Row{"op": op,
			"author_kind": "agent", "author": "population", "version": "", "created_at": store.NowOf(ctx)})
		return err
	})
	e.class = cls
	pp.inc("retyped", 1)
}

// typeConflict notes that one name was used with two unrelated classes: one thing, with a retype for review.
func (pp *population) typeConflict(ctx context.Context, id, name, current, cls string) error {
	items, err := pp.k.Review().Items(ctx, "retype")
	if err != nil {
		return err
	}
	open := false
	for _, it := range items {
		open = open || (it.TargetID == id && it.Status == "open")
	}
	if !open {
		if _, err := pp.k.Review().AddItem(ctx, knowledge.Item{Kind: "retype", TargetID: id, Status: "open",
			Confidence: 0.5, Priority: 0.6, Payload: map[string]any{"suggested": cls, "current": current, "name": name,
				"note": "the same name was used with two unrelated classes"}}); err != nil {
			return err
		}
	}
	pp.inc("type_conflicts", 1)
	return nil
}

// disjoint tells whether two classes, or any of their ancestors, are declared disjoint.
func (pp *population) disjoint(a, b string) bool {
	ys := strset{b: true}
	for _, x := range pp.o.Ancestors(b) {
		ys[x] = true
	}
	for _, x := range append([]string{a}, pp.o.Ancestors(a)...) {
		c, ok := pp.o.Classes[x]
		if !ok {
			continue
		}
		for _, d := range c.DisjointWith {
			if ys[d] {
				return true
			}
		}
	}
	return false
}

// edit1 tells whether two strings are within one edit.
func edit1(a, b string) bool {
	if a == b {
		return true
	}
	if !oneEditApart(a, b) {
		return false
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra)-len(rb) > 1 || len(rb)-len(ra) > 1 {
		return false
	}
	if len(ra) > len(rb) {
		ra, rb = rb, ra
	}
	i := 0
	for i < len(ra) && ra[i] == rb[i] {
		i++
	}
	if string(ra[i:]) == string(rb[min(i+1, len(rb)):]) {
		return true
	}
	return len(ra) == len(rb) && string(ra[min(i+1, len(ra)):]) == string(rb[min(i+1, len(rb)):])
}

// oneEditApart tells whether two strings may be one edit apart: but for one character of at most four bytes, they start
// and end the same. Each name is compared with all others, and this rules out nearly all of them at once.
func oneEditApart(a, b string) bool {
	n, long := min(len(a), len(b)), max(len(a), len(b))
	if long-n > utf8.UTFMax {
		return false
	}
	start, end := 0, 0
	for start < n && a[start] == b[start] {
		start++
	}
	for end < n && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	return start+end >= long-utf8.UTFMax
}

// Asserting one mapped fact: learned polarity, value checks, types implied by the property, valid time, the
// calibrated score, then the write through the knowledge domain and the review items a fact earns (a flag for a
// low score, a random audit of what went live on its own).

// written are the counters of the knowledge writer that population reports as its own.
var written = []string{"conflicts", "superseded", "rule_blocked", "queued", "violations_queued"}

// literalOf is the planned literal, nil when there is none.
func (pl planned) literalOf() any {
	if !pl.hasLit {
		return nil
	}
	return pl.literal
}

// label is a class's label, its id when unknown.
func (pp *population) label(id string) string {
	if c, ok := pp.o.Classes[id]; ok {
		return c.Label
	}
	return id
}

// checkValue normalises a data value and lists its datatype and enum violations.
func checkValue(p *registry.PropertyDef, lit any) (string, []string) {
	var violations []string
	rng := p.Range
	if rng == "string" {
		rng = ""
	}
	dtype, norm := knowledge.Normalize(lit, rng)
	if p.Range == "string" && dtype != "string" {
		_, norm = knowledge.Normalize(lit, "")
	} else if !knowledge.Compatible(p.Range, dtype) {
		violations = append(violations, fmt.Sprintf("datatype: expected %s, got %s", p.Range, dtype))
	}
	if !registry.Allows(p.Range, p.EnumValues, norm) {
		violations = append(violations, fmt.Sprintf("enum: %s not in %s", basic.Quote(norm),
			basic.QuoteList(p.EnumValues)))
	}
	return norm, violations
}

// narrow gives the fact's entities the class the property requires when they hold an ancestor of it (unless a
// person fixed their type), so the fact is available instead of held, true when it did.
func (pp *population) narrow(p *registry.PropertyDef, sid, oid string) bool {
	pairs := [][2]string{{sid, p.Domain}}
	if p.Kind == "object" {
		pairs = append(pairs, [2]string{oid, p.Range})
	}
	did := false
	for _, pr := range pairs {
		e := pp.ents[pr[0]]
		if e == nil || e.locked || e.class == pr[1] || !pp.o.IsA(pr[1], e.class) || pp.joins(e, pr[1]) {
			continue
		}
		pp.retype(e, pr[1], "implied by "+p.Label)
		did = true
	}
	return did
}

// classOf is the class population knows an entity by.
func (pp *population) classOf(id string) string {
	if e := pp.ents[id]; e != nil {
		return e.class
	}
	return ""
}

// timeQualifier tells whether a date read as a date property's value only says when another fact held ("on
// Scale since 12 April 2026"), a sentence with the property's own word ("expires on ...") states the value.
func (pp *population) timeQualifier(dx *DocExtraction, f *RawFact, p *registry.PropertyDef, lit, norm string) bool {
	h := knowledge.Resolve(f.Quote, dx.Date)
	if !h.Found() {
		return false
	}
	switch strings.SplitN(h.Rule, "+", 2)[0] {
	case "since", "until", "from_to":
	default:
		return false
	}
	low := strings.ToLower(f.Quote)
	for _, lab := range append([]string{p.Label}, p.Aliases...) {
		for w := range strings.FieldsSeq(textutil.NormLabel(lab)) {
			if utf8.RuneCountInString(w) > 3 && w != "date" && strings.Contains(low, sl(w, 0, 4)) {
				return false
			}
		}
	}
	return strings.Contains(strings.ToLower(h.Phrase), strings.ToLower(lit)) ||
		(norm != "" && (norm == h.ValidFrom || norm == h.ValidTo))
}

// assert validates and scores one fact and lines it up to be written.
func (pp *population) assert(ctx context.Context, dx *DocExtraction, pl planned, sid, oid string,
	typeInferred bool) error {
	f, p := pl.f, pp.o.Properties[pl.pid]
	if learned := pp.polarity[[2]string{wordingOf(f.asRead()), pl.pid}]; learned != "" && learned != f.Status {
		f = relearned(f, learned)
		pp.inc("status_rule_applied", 1)
	}
	if p.Kind == "data" {
		pl.literal = datedValue(p.Range, pl.literal, dx.Date)
	}
	norm, violations, narrowed := pp.validate(pl, p, sid, oid)
	typeInferred = typeInferred || narrowed
	okey := oid
	if okey == "" {
		okey = norm
	}
	if p.Kind == "data" && p.Range == "date" && pp.p.Temporal && pl.literal != "" &&
		pp.timeQualifier(dx, f, p, pl.literal, norm) {
		pp.inc("time_qualifier_not_value", 1)
		return nil
	}
	if pp.blocked[[3]string{sid, pl.pid, okey}] {
		pp.inc("rule_blocked", 1)
		return nil
	}
	return pp.score(ctx, dx, pl, f, p, sid, oid, violations, typeInferred)
}

// relearned is a fact with the status a person gave its wording. A denial that starts on a day becomes a fact that
// ended on it when the sentence says that it no longer holds.
func relearned(f *RawFact, status string) *RawFact {
	cp := *f
	cp.Status = status
	if status == "asserted" && f.Status == "negated" && endedWording(f) {
		cp.ValidFrom, cp.ValidTo = "", cmp.Or(f.ValidFrom, f.ValidTo)
	}
	return &cp
}

// validate normalises the value, narrows the entities' types the property implies and lists what breaks the
// schema.
func (pp *population) validate(pl planned, p *registry.PropertyDef, sid, oid string) (string, []string, bool) {
	var violations []string
	norm := ""
	if p.Kind == "data" {
		norm, violations = checkValue(p, pl.literalOf())
	}
	narrowed := pp.narrow(p, sid, oid)
	if s := pp.classOf(sid); !pp.o.IsA(s, p.Domain) {
		violations = append(violations, fmt.Sprintf("domain: %s is not a %s", pp.label(s), pp.label(p.Domain)))
	}
	if o := pp.classOf(oid); p.Kind == "object" && !pp.o.IsA(o, p.Range) {
		violations = append(violations, fmt.Sprintf("range: %s is not a %s", pp.label(o), pp.label(p.Range)))
	}
	return norm, violations, narrowed
}

// features are the signals the calibrator scores a new fact by.
func (pp *population) features(ctx context.Context, f *RawFact, how string, violations []string, typeInferred bool,
	tinfo map[string]any) (map[string]any, error) {
	start := time.Now()
	verified, vconf, err := pp.be.Verify(ctx, f, f.Quote)
	pp.clock.add(pp.doc, stepVerify, start)
	if err != nil {
		return nil, err
	}
	vc := 0.0
	if independent(pp.be) {
		vc = basic.Round(vconf, 3)
	}
	feats := map[string]any{knowledge.ReaderSure: f.Confidence, "verified": verified, "verify_conf": vc, "support": 1,
		"mapped_by": how, "pronoun": f.Confidence < 0.75, "type_inferred": typeInferred,
		"table": strings.HasPrefix(f.Quote, "|"), "predicate": wordsOf(f.asRead()), "wording": wordingOf(f.asRead()),
		"violations": basic.Anys(violations)}
	if len(tinfo) > 0 {
		feats["temporal"] = tinfo
	}
	if f.ReadAs != "" {
		feats["read_as"] = f.ReadAs
	}
	if f.Sentence != "" {
		feats["sentence"] = f.Sentence
	}
	return feats, nil
}

// score has the backend verify the fact, scores it and lines it up to be written.
func (pp *population) score(ctx context.Context, dx *DocExtraction, pl planned, f *RawFact, p *registry.PropertyDef,
	sid, oid string, violations []string, typeInferred bool) error {
	vf, vt, tinfo := pp.validTime(dx, f, p)
	feats, err := pp.features(ctx, f, pl.how, violations, typeInferred, tinfo)
	if err != nil {
		return err
	}
	conf := pp.cal.Score(feats)
	low := conf < pp.p.CommitThreshold
	feats["flagged"] = low && len(violations) == 0 && !pp.p.HoldLowConfidence
	status, doubts := "", []string(nil)
	if f.Unnamed != "" {
		doubts = []string{knowledge.NeverNamed(f.Unnamed)}
		pp.inc("subject_unnamed", 1)
	}
	if len(violations)+len(doubts) > 0 || (low && pp.p.HoldLowConfidence) {
		status = "pending"
	}
	in := knowledge.FactIn{SubjectID: sid, PropertyID: pl.pid, ObjectID: oid, AssertionStatus: f.Status,
		ValidFrom: vf, ValidTo: vt, Confidence: conf, Status: status, Speaker: f.Speaker, Origin: "agent",
		Features: feats, RunID: pp.runID, Doubts: doubts, Evidence: []knowledge.Span{datedEvidence(dx, f, vf, vt)}}
	if p.Kind == "data" {
		in.Value = pl.literalOf()
	}
	pp.later(func(ctx context.Context) error { return pp.write(ctx, dx, f, in) })
	return nil
}

// write sends the fact to the knowledge domain and books what happened to it.
func (pp *population) write(ctx context.Context, dx *DocExtraction, f *RawFact, in knowledge.FactIn) error {
	ws := knowledge.WriteStats{}
	if dx.Period.Set() {
		src := dx.about()
		in.Source = &src
	}
	id, err := pp.k.WriteFact(ctx, in, ws)
	if err != nil {
		return err
	}
	for _, k := range written {
		if ws[k] != 0 {
			pp.inc(k, ws[k])
		}
	}
	switch {
	case ws["rule_blocked"] > 0:
		return nil
	case ws["support_added"] > 0:
		return pp.supported(ctx, id, ws["committed"] > 0)
	}
	return pp.booked(ctx, dx, f, id, in.Confidence)
}

// supported books more support for a fact already there: its score is recomputed from its features, a flag a
// confident fact no longer needs is lifted, and a waiting fact the support made live counts as committed.
func (pp *population) supported(ctx context.Context, id string, madeLive bool) error {
	pp.inc("support_added", 1)
	if madeLive {
		pp.inc("committed", 1)
		pp.inc("queued", -1)
	}
	a, err := pp.k.Store().Get(ctx, knowledge.Assertions, id)
	if err != nil || a == nil || store.Str(a, "origin") != "agent" {
		return err
	}
	feats := store.Map(a, "features")
	conf := pp.cal.Score(feats)
	upd := store.Row{}
	if conf != store.Float(a, "confidence") {
		upd["confidence"] = conf
	}
	if !madeLive && store.Str(a, "status") == "committed" && fbool(feats, "flagged", false) &&
		conf >= pp.p.CommitThreshold {
		feats["flagged"] = false
		upd["features"] = feats
		if err := pp.k.Review().SupersedeOpen(ctx, id); err != nil {
			return err
		}
		pp.inc("flagged", -1)
	}
	if len(upd) == 0 {
		return nil
	}
	_, err = pp.k.Store().Update(ctx, knowledge.Assertions, expr.Eq("id", id), "", upd)
	return err
}

// booked opens the review items a new fact earns: a flag when its score is low, an audit sample when it went
// live on its own.
func (pp *population) booked(ctx context.Context, dx *DocExtraction, f *RawFact, id string, conf float64) error {
	a, err := pp.k.Store().Get(ctx, knowledge.Assertions, id)
	if err != nil || a == nil || store.Str(a, "status") != "committed" {
		return err
	}
	pp.inc("committed", 1)
	payload := map[string]any{"quote": f.Quote, "doc_id": dx.DocID}
	if fbool(store.Map(a, "features"), "flagged", false) {
		pp.inc("flagged", 1)
		payload["available"] = true
		_, err := pp.k.Review().AddItem(ctx, knowledge.Item{Kind: "assertion", TargetID: id, Status: "open",
			Confidence: conf, Priority: basic.Round(1-math.Abs(conf-0.5), 3), Payload: payload})
		return err
	}
	rate := pp.p.AuditRateCold
	if pp.cal.W != nil {
		rate = pp.p.AuditRate
	}
	if !audited(id, rate) {
		return nil
	}
	_, err = pp.k.Review().AddItem(ctx, knowledge.Item{Kind: "audit", TargetID: id, Status: "open", Confidence: conf,
		Priority: 0.2, Payload: payload})
	return err
}

// audited tells whether a fact falls in the audit sample: its id's hash decides, so the sample is stable.
func audited(id string, rate float64) bool {
	h := sha256.Sum256([]byte(id))
	n := new(big.Int).SetBytes(h[:])
	m := new(big.Int).Mod(n, big.NewInt(10000)).Int64()
	return float64(m) < rate*10000
}

// validTime is a fact's valid interval and who read it. A fact whose sentence says that it no longer holds always ends,
// also when the backend gave no date or only a start: on the day it stopped, else on the day of the source.
func (pp *population) validTime(dx *DocExtraction, f *RawFact, p *registry.PropertyDef) (string, string,
	map[string]any) {
	vf, vt, info := pp.readTime(dx, f, p)
	if !pp.p.Temporal || p.Range == "date" || f.Status != "asserted" || vt != "" {
		return vf, vt, info
	}
	cue, ended := f.Statement().Ended(f.Quote)
	if !ended {
		return vf, vt, info
	}
	start := ""
	if info["rule"] == "backend" {
		if knowledge.EndCue(f.TimePhrase) != "" {
			return "", vf, info
		}
		start = vf
	}
	pp.inc("time_ended_by_wording", 1)
	day := cmp.Or(dx.Date, store.Now()[:10])
	h := knowledge.ResolveFact(f.Quote, day, f.Statement())
	vf, vt = cmp.Or(h.ValidFrom, start), cmp.Or(h.ValidTo, day)
	if vf >= vt {
		vf = ""
	}
	return vf, vt, map[string]any{"rule": cmp.Or(h.Rule, "ended"),
		"phrase": cmp.Or(h.Phrase, cue)}
}

// readTime is a fact's valid interval as the backend or the rules read it. A date that is the fact's own value is
// never its valid time. A backend that reads time is believed both ways: when it gives an interval and when it says
// the text gives none. The rules read the quote when the backend reads no time. Without either the fact holds from the
// day of the source. The time source "rules" ignores the backend, and "both" also asks the rules when it found none.
func (pp *population) readTime(dx *DocExtraction, f *RawFact, p *registry.PropertyDef) (string, string,
	map[string]any) {
	day := dx.Date
	start := dx.about().Start()
	if !pp.p.Temporal || p.Range == "date" {
		return start, "", nil
	}
	src, read := pp.p.TimeSource, ""
	if src != "rules" {
		read = f.TimeRead
	}
	if read == "read" || (read == "" && src != "rules" && (f.ValidFrom != "" || f.ValidTo != "")) {
		return pp.backendTime(countedFrom(f, day), start)
	}
	if read == "none" && src != "both" {
		pp.inc("time_none_by_backend", 1)
		return start, "", nil
	}
	return pp.rulesTime(f, day, start)
}

// rulesTime is the valid interval the rules read in the quote. Words such as
// "last week" count from day, and a statement without a start holds from from. A denial starts on the stated day.
func (pp *population) rulesTime(f *RawFact, day, from string) (string, string, map[string]any) {
	h := knowledge.ResolveFact(f.Quote, day, f.Statement())
	if !h.Found() {
		return from, "", nil
	}
	pp.inc("time_from_rules", 1)
	info := map[string]any{"rule": h.Rule, "phrase": h.Phrase}
	if f.Status != "asserted" {
		start, end := h.ValidFrom, h.ValidTo
		if h.Ended {
			start, end = h.ValidTo, ""
		}
		return cmp.Or(start, h.ValidFrom, from), end, info
	}
	vf := h.ValidFrom
	if vf == "" && !h.Ended {
		vf = from
	}
	if vf != "" && h.ValidTo != "" && vf >= h.ValidTo {
		vf = ""
	}
	return vf, h.ValidTo, info
}

// countedFrom is a fact with its time counted again by rules, where the words that give it are only a time such as
// "last week": every reading then has the same days for them, and Ask writes the same days beside the passage. A fact
// with both a start and an end keeps what was read.
func countedFrom(f *RawFact, day string) *RawFact {
	first := knowledge.SpokenStart(f.TimePhrase, day)
	if first == "" || (f.ValidFrom == "") == (f.ValidTo == "") {
		return f
	}
	g := *f
	if g.ValidFrom != "" {
		g.ValidFrom = first
	} else {
		g.ValidTo = first
	}
	return &g
}

// backendTime is the valid interval the backend read. A denial starts on the stated day and has no end of its own.
func (pp *population) backendTime(f *RawFact, from string) (string, string, map[string]any) {
	pp.inc("time_from_backend", 1)
	rule := "backend"
	if f.ValidTo != "" && f.Status == "asserted" {
		rule = "backend+until"
	}
	info := map[string]any{"rule": rule}
	if f.TimePhrase != "" {
		info["phrase"] = f.TimePhrase
	}
	if f.Status != "asserted" {
		return cmp.Or(f.ValidFrom, f.ValidTo, from), "", info
	}
	vf := f.ValidFrom
	if vf == "" && f.ValidTo == "" {
		vf = from
	}
	return vf, f.ValidTo, info
}

// datedValue is the value of an attribute with a time said in words, such as "last Friday", as the date it was.
func datedValue(kind, value, date string) string {
	switch kind {
	case "date":
		return knowledge.DateValue(value, date)
	case "", "string":
		return knowledge.TextValue(value, date)
	}
	return value
}

// The polarity of a wording: whether a sentence says that a fact holds, that it does not ("doesn't work for") or that
// it no longer does ("used to work for"). What a wording says is decided in knowledge. The rules read it to set a
// status, population checks a model's reading against it, and what a person teaches about a wording is kept per
// polarity.

var (
	negRx    = compile(`(\b(?:not|never|no longer|cannot|neither|nor)\b|n't\b)`, regexp2.IgnoreCase)
	negForms = strings.NewReplacer("can't", "can not", "cannot", "can not", "won't", "will not", "shan't",
		"will not", "ain't", "is not", "n't", " not")
)

// Statement is what a fact says, in the words that its sentence may have for it.
func (f *RawFact) Statement() knowledge.Statement {
	s := knowledge.Statement{Subject: f.Subject, Predicate: f.Predicate}
	for _, o := range []string{f.Object, f.Value} {
		if o != "" {
			s.Objects = append(s.Objects, o)
		}
	}
	return s
}

// endedWording tells whether a fact's sentence says that it no longer holds.
func endedWording(f *RawFact) bool {
	_, ended := f.Statement().Ended(f.Quote)
	return ended
}

// deniedWording tells whether a fact's sentence says, in the words of its predicate, that it is not so.
func deniedWording(f *RawFact) bool {
	return f.Statement().Denied(f.Quote)
}

// wordingOf is the key of a fact's wording with its polarity, so that what is learned about "works for" says nothing
// about "no longer works for".
func wordingOf(f *RawFact) string {
	k := knowledge.PredKey(f.Predicate)
	switch {
	case knowledge.EndCue(f.Predicate) != "":
		return k
	case endedWording(f):
		return "no longer " + k
	case deniedWording(f):
		return "not " + k
	}
	return k
}

// wordsOf is the key of the words of a fact's predicate whatever its polarity, so that the review learner sees one
// group of facts under "works for", "does not work for" and "no longer works for".
func wordsOf(f *RawFact) string {
	pred := f.Predicate
	if negRx.search(knowledge.Straight(pred)) != nil {
		pred = cmp.Or(plainPredicate(pred), pred)
	}
	return knowledge.PredKey(pred)
}

// plainPredicate takes the denial out of a predicate, "does not work for" becomes "work for".
func plainPredicate(pred string) string {
	low := noLongerRx.blank(negForms.Replace(strings.ToLower(knowledge.Straight(pred))))
	var out []string
	for w := range strings.FieldsSeq(low) {
		if !neg[w] {
			out = append(out, w)
		}
	}
	for len(out) > 0 && (aux[out[0]] || modal[out[0]]) {
		out = out[1:]
	}
	return strings.Join(out, " ")
}

// polarised is a fact with the denial of its sentence in its status. A reader may leave it in the predicate, or give
// the plain predicate and miss it. A property whose own name holds a denial keeps it, and a fact that the reader
// ended is right as it is.
func (pp *population) polarised(f *RawFact) *RawFact {
	pred, denied := f.Predicate, false
	if k := knowledge.PredKey(pred); negRx.search(knowledge.Straight(pred)) != nil &&
		len(pp.objIx[k])+len(pp.dataIx[k]) == 0 {
		if p := plainPredicate(pred); p != "" {
			pred, denied = p, true
		}
	} else {
		denied = deniedWording(f)
	}
	flip := denied && f.Status == "asserted" && f.ValidTo == ""
	if pred == f.Predicate && !flip {
		return f
	}
	cp := *f
	cp.Predicate = pred
	if flip {
		cp.Status = "negated"
		pp.inc("denial_from_wording", 1)
	}
	return &cp
}

// References in what was read. A name such as #incident-123 is one instance of a kind of thing: the word before its
// number says which kind, and it never becomes a class itself. A code made by a machine that nothing is said about,
// such as a trace id, is a value and no thing. Both are told from the names themselves, whatever the source is.

const (
	// refMembers and refDocs are how many references a series needs, and in how many documents, before the word they
	// share is taken for a kind of thing that no source names.
	refMembers, refDocs = 3, 2
	// refWord is how long that word must be at least. Shorter ones are mostly abbreviations.
	refWord = 4
	// refDigits is how long a number must be before it alone tells which thing of a class is meant.
	refDigits = 3
)

// refSeries is what was seen of the references that share a word.
type refSeries struct {
	members, docs strset
	labels        strset
	plain         bool
}

// refTidier gives references their kind and turns idle codes into values.
type refTidier struct {
	known  func(word string) bool
	words  strset
	series map[string]*refSeries
	idle   strset
}

// tidyRefs settles the references in what was read from some documents. known tells which words name a class already.
func tidyRefs(dxs []*DocExtraction, known func(word string) bool) {
	t := &refTidier{known: known, words: strset{}, series: map[string]*refSeries{}, idle: strset{}}
	for _, dx := range dxs {
		dx.eachName(func(name, label string) { t.see(dx.DocID, name, label) })
	}
	for _, dx := range dxs {
		dx.relabel(t.kind)
	}
	t.findIdle(dxs)
	if len(t.idle) == 0 {
		return
	}
	for _, dx := range dxs {
		dx.asValues(t.idle)
	}
}

// anyRow are the row types that say nothing: the first column of the table is only called so. See rowType.
var anyRow = []string{"name", "title"}

// tableKinds are the kinds of thing that tables can be about, by their word, each with the columns it has.
type tableKinds map[string]strset

// add notes a column of a kind.
func (t tableKinds) add(word, column string) {
	if t[word] == nil {
		t[word] = strset{}
	}
	t[word][knowledge.PredKey(column)] = true
}

// like is the kind that has most of some columns, two at least, empty when there is none. Words says which kinds count.
func (t tableKinds) like(columns strset, words func(string) bool) string {
	best, most := "", 0
	for _, word := range basic.SortedKeys(t) {
		n := 0
		for c := range columns {
			if t[word][c] {
				n++
			}
		}
		if words(word) && n >= 2 && 2*n > len(columns) && n > most {
			best, most = word, n
		}
	}
	return best
}

// ofClasses are the classes that are there, with the names of their properties and of those of the classes above.
func ofClasses(o *registry.Ontology) tableKinds {
	out := tableKinds{}
	for _, c := range o.ActiveClasses() {
		for _, p := range o.PropertyList() {
			if p.Status != "accepted" || !o.IsA(c.ID, p.Domain) {
				continue
			}
			for _, name := range append([]string{p.Label}, p.Aliases...) {
				out.add(c.Label, name)
			}
		}
	}
	return out
}

// sameTables files the rows of tables with the same columns under one kind. A table that does not say what its rows
// are takes the class that has its columns, or else the kind of another table that was read with it. And where such a
// table came first and made a class called "name", a later table that says what its rows are joins that class.
func sameTables(dxs []*DocExtraction, o *registry.Ontology) {
	classes, names, tables, here := ofClasses(o), classNames(o), make([]tableKinds, len(dxs)), tableKinds{}
	anyKind := func(word string) bool { return slices.Contains(anyRow, textutil.NormLabel(word)) }
	for i, dx := range dxs {
		tables[i] = tableKinds{}
		for _, f := range dx.Facts {
			if strings.HasPrefix(f.Quote, "|") && f.SubjectType != "" {
				tables[i].add(f.SubjectType, f.Predicate)
				here.add(f.SubjectType, f.Predicate)
			}
		}
	}
	for i, dx := range dxs {
		to := map[string]string{}
		for word, columns := range tables[i] {
			known := names[textutil.NormLabel(word)] != ""
			switch {
			case anyKind(word):
				says := func(w string) bool { return !anyKind(w) }
				to[word] = cmp.Or(classes.like(columns, says), here.like(columns, says))
			case !known:
				to[word] = classes.like(columns, anyKind)
			}
		}
		dx.relabel(func(_, label string) string { return cmp.Or(to[label], label) })
	}
}

// eachName calls fn with every name of a document and the type word it is given there, "" for none.
func (dx *DocExtraction) eachName(fn func(name, label string)) {
	for _, m := range dx.Mentions {
		if !m.Pronoun {
			fn(m.Text, m.TypeLabel)
		}
	}
	for _, f := range dx.Facts {
		fn(f.Subject, f.SubjectType)
		if f.HasObject {
			fn(f.Object, f.ObjectType)
		}
	}
}

// relabel gives every name of a document the type word that kind finds for it.
func (dx *DocExtraction) relabel(kind func(name, label string) string) {
	for i, m := range dx.Mentions {
		if !m.Pronoun {
			dx.Mentions[i].TypeLabel = kind(m.Text, m.TypeLabel)
		}
	}
	for i, f := range dx.Facts {
		s, o := kind(f.Subject, f.SubjectType), f.ObjectType
		if f.HasObject {
			o = kind(f.Object, o)
		}
		if s != f.SubjectType || o != f.ObjectType {
			c := *f
			c.SubjectType, c.ObjectType = s, o
			dx.Facts[i] = &c
		}
	}
}

// of is the series of a word, added when it is new.
func (t *refTidier) of(word string) *refSeries {
	s := t.series[word]
	if s == nil {
		s = &refSeries{members: strset{}, docs: strset{}, labels: strset{}}
		t.series[word] = s
	}
	return s
}

// see notes one name and its type word.
func (t *refTidier) see(doc, name, label string) {
	if r, ok := textutil.ParseRef(name); ok && !r.Random && r.Word != "" {
		s := t.of(r.Word)
		s.members[textutil.EntityKey(name)], s.docs[doc] = true, true
		s.plain = s.plain || !r.Capitals
	}
	if label == "" {
		return
	}
	r, ok := textutil.ParseRef(label)
	switch {
	case !ok:
		t.words[textutil.NormLabel(label)] = true
	case textutil.EntityKey(label) != textutil.EntityKey(name) && r.Word != "":
		t.of(r.Word).labels[textutil.EntityKey(label)] = true
	}
}

// kind is the type word of a name: the one it was given, unless that is a reference itself, else the word before its
// number when that names a kind of thing.
func (t *refTidier) kind(name, label string) string {
	if label != "" {
		r, ok := textutil.ParseRef(label)
		same := textutil.EntityKey(label) == textutil.EntityKey(name)
		if !ok || t.known(label) || !same && len(t.of(r.Word).labels) < refMembers {
			return label
		}
		if w := t.word(r); w != "" {
			return w
		}
	}
	if r, ok := textutil.ParseRef(name); ok {
		return t.word(r)
	}
	return ""
}

// word is the kind of thing a reference names, "" when its words do not tell. A word that the sources use for a kind,
// or that a class has, is enough. Any other must be a plain word shared by several references.
func (t *refTidier) word(r textutil.Ref) string {
	if r.Random || r.Word == "" {
		return ""
	}
	last := r.Word[strings.LastIndex(r.Word, " ")+1:]
	for _, w := range []string{r.Word, last} {
		if t.words[textutil.NormLabel(w)] || t.known(w) {
			return w
		}
	}
	s := t.of(r.Word)
	if s.plain && utf8.RuneCountInString(r.Word) >= refWord && last == r.Word && len(s.members) >= refMembers &&
		len(s.docs) >= refDocs {
		return r.Word
	}
	return ""
}

// findIdle finds the type words that no class has, whose every name is a code made by a machine and about which no
// source says anything.
func (t *refTidier) findIdle(dxs []*DocExtraction) {
	speaks := strset{}
	for _, dx := range dxs {
		dx.eachName(func(name, label string) {
			if label == "" {
				return
			}
			if r, _ := textutil.ParseRef(name); r.Random {
				t.idle[label] = true
			} else {
				speaks[label] = true
			}
		})
		for _, f := range dx.Facts {
			speaks[f.SubjectType] = true
		}
	}
	for label := range t.idle {
		if speaks[label] || t.known(label) {
			delete(t.idle, label)
		}
	}
}

// asValues turns the names with some type words into values: their mentions lose the type, and a relation to one says
// it as text.
func (dx *DocExtraction) asValues(types strset) {
	for i, m := range dx.Mentions {
		if types[m.TypeLabel] {
			dx.Mentions[i].TypeLabel = ""
		}
	}
	for i, f := range dx.Facts {
		if f.HasObject && types[f.ObjectType] {
			c := *f
			c.Object, c.HasObject, c.ObjectType, c.Value, c.HasValue = "", false, "", f.Object, true
			c.Datatype = "string"
			dx.Facts[i] = &c
		}
	}
}

// refKey is what the references to one thing share however they are written: their numbers and codes. It is empty for a
// name that holds none.
func refKey(name string) string {
	r, _ := textutil.ParseRef(name)
	return strings.Join(r.Codes, "-")
}

// sameRef finds the one entity of a class that a reference means when it is written with another word: "INC-48213" and
// "#48213" are the incident known as "incident 48213". Two that would fit mean neither.
func (pp *population) sameRef(name, cls string) *pent {
	r, ok := textutil.ParseRef(name)
	if !ok || cls == "" || utf8.RuneCountInString(strings.Join(r.Codes, "")) < refDigits {
		return nil
	}
	var found *pent
	for _, e := range pp.refIx[refKey(name)] {
		if !pp.kin(cls, e.class) {
			continue
		}
		w, _ := textutil.ParseRef(e.name)
		if !shortFor(w.Word, r.Word) && !shortFor(r.Word, w.Word) {
			continue
		}
		if found != nil {
			return nil
		}
		found = e
	}
	return found
}

// shortFor tells whether a word can be a short form of another: it starts with the same letter and leaves letters out,
// as "inc" does for "incident" and "tck" for "ticket". No word at all is short for any.
func shortFor(short, long string) bool {
	if short == "" {
		return true
	}
	s, l := []rune(short), []rune(long)
	if len(l) < len(s) || s[0] != l[0] {
		return false
	}
	at := 0
	for _, r := range l {
		if at < len(s) && r == s[at] {
			at++
		}
	}
	return at == len(s)
}

// nearKeys are the known names one edit away from a name. Numbers and codes are never an edit: a name with one is only
// compared with those that hold the same, which also spares a look at every other name.
func (pp *population) nearKeys(name, k string) []*pent {
	var near []*pent
	add := func(kk string, es []*pent) {
		if edit1(kk, k) {
			near = append(near, es...)
		}
	}
	if ref := refKey(name); ref != "" {
		for _, e := range pp.refIx[ref] {
			add(textutil.EntityKey(e.name), []*pent{e})
		}
		return near
	}
	for _, kk := range pp.entKeys {
		add(kk, pp.entIx[kk])
	}
	return slices.DeleteFunc(near, func(e *pent) bool { return !textutil.SameCodes(name, e.name) })
}

// Grounding and the context that goes with a quote: a fact survives only if its quote occurs in the chunk and names its
// arguments, and the evidence it is stored with carries the source lines that make the quote readable on its own.

var (
	pronounRx = compile(`\b(i|me|my|mine|you|your|yours|we|us|our|ours|he|him|his|she|her|hers|they|them|their|`+
		`theirs|it|its)\b`, regexp2.IgnoreCase)
	turnRx     = compile(`^([^\n:|]{1,60}):\s`, regexp2.None)
	speakersRx = compile(`^([^\n:|]{1,60}):\s`, regexp2.Multiline)
	sentStopRx = compile(`[.!?]\s+`, regexp2.None)
	sentEndRx  = compile(`[.!?](\s|$)`, regexp2.None)
)

// tableStart is where the table a line belongs to starts, the line itself when it is the first row.
func tableStart(text string, lineStart int) int {
	head := upto(text, lineStart)
	at := len(head)
	for at > 0 {
		prev := strings.LastIndexByte(head[:at-1], '\n') + 1
		if head[prev] != '|' {
			break
		}
		at = prev
	}
	return byteToRune(head, at)
}

// headerOf is the header row of the table that a position in a chunk lies in, and whether it lies in a row of one.
func headerOf(ch Chunk, start int) (string, bool) {
	a, _ := lineAt(ch.Text, start)
	if sl(ch.Text, a, a+1) != "|" {
		return "", false
	}
	pos := tableStart(ch.Text, a)
	switch {
	case pos == 0 && ch.TableHeader != "":
		return ch.TableHeader, true
	case pos < a:
		return strings.TrimSpace(sl(ch.Text, pos, find(ch.Text, "\n", pos))), true
	}
	return "", true
}

// contextOf is what a reader needs before a quote to resolve "we", "they" and a table row: the preceding text, and
// for a table row the header line of its table.
func contextOf(ch Chunk, start int) string {
	text := ch.Text
	before := sl(text, max(0, start-300), start)
	if h, _ := headerOf(ch, start); h != "" && !strings.Contains(before, h) {
		return h + "\n" + before
	}
	return before
}

// lineAt is the [start, end) of the line that holds a position.
func lineAt(text string, pos int) (int, int) {
	a := rfind(text, "\n", pos) + 1
	b := find(text, "\n", pos)
	if b < 0 {
		b = utf8.RuneCountInString(text)
	}
	return a, b
}

// sentenceAt is the sentence around [pos, end) inside its line, prefixed with the line's speaker when it has one.
func sentenceAt(text string, pos, end int) string {
	a, b := lineAt(text, pos)
	line := sl(text, a, b)
	if strings.HasPrefix(line, "|") {
		return strings.TrimSpace(line)
	}
	left := 0
	for _, m := range sentStopRx.finditer(upto(line, pos-a)) {
		left = max(left, m.end())
	}
	right := utf8.RuneCountInString(line)
	if m := sentEndRx.search(from(line, end-a)); m != nil {
		right = end - a + m.end()
	}
	s := strings.TrimSpace(sl(line, left, right))
	if sp := turnRx.match(line); sp != nil && left > 0 {
		return sp.group(1) + ": " + s
	}
	return s
}

// speakerAt is the speaker of the transcript turn that holds a position, read from the turn's own line.
func speakerAt(body string, pos int) string {
	a, b := lineAt(body, pos)
	line := sl(body, a, b)
	if m := turnRx.match(line); m != nil && !strings.HasPrefix(line, "|") {
		return strings.TrimSpace(m.group(1))
	}
	return ""
}

// inLabel tells whether a span lies in the label in front of a transcript turn.
func inLabel(doc *Document, start, end int) bool {
	if doc.SourceType != "transcript" {
		return false
	}
	body := doc.Body
	a, b := lineAt(body, start)
	line := sl(body, a, b)
	m := turnRx.match(line)
	return m != nil && !strings.HasPrefix(line, "|") && end <= a+utf8.RuneCountInString(m.group(1))
}

// citeContext lists the source lines that make a quote readable on its own, each copied verbatim: the header of
// the table a row belongs to, the speaker of the turn, and for each argument the quote does not name the nearest
// sentence that names it. The row and its header are looked for in the chunk, because a long table has many rows.
func citeContext(body string, ch Chunk, f *RawFact, transcript bool) string {
	var lines []string
	if header, row := headerOf(ch, f.Start-ch.Start); row {
		if header != "" {
			lines = append(lines, "table header: "+header)
		}
	} else if transcript {
		if sp := speakerAt(body, f.Start); sp != "" && !strings.HasPrefix(f.Quote, sp+":") {
			lines = append(lines, "speaker: "+sp)
		}
	}
	nq := textutil.NormText(f.Quote)
	names := []string{f.Subject}
	if f.HasObject {
		names = append(names, f.Object)
	}
	for _, name := range names {
		if name == "" || strings.Contains(nq, textutil.NormText(name)) ||
			utf8.RuneCountInString(textutil.NormText(name)) < 2 {
			continue
		}
		if l := nameContext(body, name, f.Start, nq, lines); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// nameContext is the sentence nearest before start (else the first) that names name, tagged earlier or later,
// or "" when there is none new.
func nameContext(body, name string, start int, nq string, lines []string) string {
	hits := compile(escape(name), regexp2.IgnoreCase).finditer(body)
	if len(hits) == 0 {
		return ""
	}
	h := hits[0].start()
	for _, m := range hits {
		if m.start() < start {
			h = m.start()
		}
	}
	s := sentenceAt(body, h, h+utf8.RuneCountInString(name))
	if s == "" || slices.Contains(lines, s) || textutil.NormText(s) == nq {
		return ""
	}
	tag := "later: "
	if h < start {
		tag = "earlier: "
	}
	return tag + upto(s, 300)
}

// EvidenceText is evidence as shown to a reviewer or a judge: the cited context lines, then the quote.
func EvidenceText(quote, context string) string {
	if c := strings.TrimSpace(context); c != "" {
		return c + "\nquote: " + quote
	}
	return quote
}

// ground keeps the facts whose quote occurs in the chunk and names their arguments, repairing spans whose offsets
// are off, and the mentions found where they say. It returns what it kept and how many facts it dropped.
func ground(ch Chunk, ex *Extraction) (*Extraction, int) {
	text := ch.Text
	out := &Extraction{Hints: ex.Hints}
	dropped := 0
	ntext := textutil.NormText(text)
	speakers := map[string]bool{}
	for _, m := range speakersRx.finditer(text) {
		speakers[strings.TrimSpace(m.group(1))] = true
	}
	for _, f := range ex.Facts {
		if !locate(text, f) || !namesTarget(f, ntext, speakers) {
			dropped++
			continue
		}
		f.Context = contextOf(ch, f.Start)
		out.Facts = append(out.Facts, f)
	}
	for _, m := range ex.Mentions {
		if m.Pronoun || sl(text, m.Start, m.End) == m.Text ||
			strings.Contains(textutil.NormText(sl(text, max(0, m.Start-5), m.End+5)), textutil.NormText(m.Text)) {
			out.Mentions = append(out.Mentions, m)
		}
	}
	return out, dropped
}

// namesTarget tells whether the quote of a fact names its object or value. An object that only the rest of the chunk
// names counts when the quote refers to it with a pronoun or it is one of the speakers. A number counts with or without
// the points between its thousands.
func namesTarget(f *RawFact, ntext string, speakers map[string]bool) bool {
	target := f.target()
	if target == "" || strings.Contains(textutil.NormText(f.Quote), textutil.NormText(target)) ||
		strings.Contains(textutil.EntityKey(f.Quote), textutil.EntityKey(target)) {
		return true
	}
	if !f.HasObject {
		return strings.Contains(textutil.EntityKey(textutil.Ungrouped(f.Quote)),
			textutil.EntityKey(textutil.Ungrouped(target)))
	}
	return strings.Contains(ntext, textutil.NormText(target)) &&
		(pronounRx.search(f.Quote) != nil || speakers[target])
}

// locate checks that a fact's quote is in the text and repairs its span, false when it is not there. A quote that
// differs from the text becomes the words of the text.
func locate(text string, f *RawFact) bool {
	if f.Quote != "" && sl(text, f.Start, f.End) == f.Quote {
		return true
	}
	start, end, ok := findQuote(text, f.Quote)
	if ok {
		f.Quote, f.Start, f.End = sl(text, start, end), start, end
	}
	return ok
}

// Finding a quote in its text. A model may copy a curly apostrophe as a straight one or a line break as a space, so
// case, spacing and punctuation may differ. The words may not: one that is missing, added or changed can turn what the
// text says around. So can the sign of a number, and the end of a sentence or of a row that the quote runs across.

// placed is a word in lower case with the [start, end) where it stands.
type placed struct {
	text       string
	start, end int
}

// findQuote is where a text says a quote, false when it does not. An exact copy is looked for first.
func findQuote(text, quote string) (int, int, bool) {
	quote = strings.TrimSpace(quote)
	if quote == "" {
		return 0, 0, false
	}
	if at := find(text, quote, 0); at >= 0 {
		return at, at + utf8.RuneCountInString(quote), true
	}
	runes, copied := []rune(text), []rune(quote)
	words, wanted := wordsIn(runes), wordsIn(copied)
	at := indexWords(runes, copied, words, wanted)
	if at < 0 {
		return 0, 0, false
	}
	start, end := withSigns(runes, words[at].start, words[at+len(wanted)-1].end, strings.HasPrefix(quote, "|"))
	return start, end, true
}

// wordsIn lists the words of a text: runs of letters, digits and underscores.
func wordsIn(runes []rune) []placed {
	var out []placed
	for i := 0; i < len(runes); i++ {
		start := i
		for i < len(runes) && isWordRune(runes[i]) {
			i++
		}
		if i > start {
			out = append(out, placed{strings.ToLower(string(runes[start:i])), start, i})
		}
	}
	return out
}

// isWordRune tells whether a code point is part of a word.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' || unicode.IsMark(r)
}

// indexWords is the place of the first run of words that says what the wanted ones say, -1 without any.
func indexWords(text, quote []rune, words, wanted []placed) int {
	if len(wanted) == 0 {
		return -1
	}
	for i := 0; i+len(wanted) <= len(words); i++ {
		same := 0
		for same < len(wanted) && words[i+same].text == wanted[same].text &&
			agrees(before(text, words, i+same), before(quote, wanted, same), same == 0, words[i+same].text) {
			same++
		}
		if same == len(wanted) {
			return i
		}
	}
	return -1
}

// before is what stands between a word and the one in front of it.
func before(text []rune, words []placed, i int) string {
	from := 0
	if i > 0 {
		from = words[i-1].end
	}
	return string(text[from:words[i].start])
}

var (
	// newBlock is the end of a paragraph or of a row of a table.
	newBlock = regexp.MustCompile(`\n\s*\n|\|\s*\n|\n\s*(\||#)`)
	// newSentence is the end of a sentence.
	newSentence = regexp.MustCompile(`[.!?]["')\]]*\s`)
)

// below tells whether what stands in front of a number ends in a minus sign, and not in the dash between two words.
func below(gap string, first bool) bool {
	rest := strings.TrimRight(gap, "-−")
	return rest != gap && (rest != "" || first)
}

// agrees tells whether what stands in front of a word means the same in a text and in a quote of it. Signs and spaces
// may differ, but a quote that says nothing of it does not run on into another sentence, paragraph or row, and a number
// keeps its sign and its decimals. Of the first word only the sign counts.
func agrees(text, quote string, first bool, word string) bool {
	digit := word[0] >= '0' && word[0] <= '9'
	if digit && below(text, first) != below(quote, first) {
		return false
	}
	if first {
		return true
	}
	if digit && (text == "." || text == "," || quote == "." || quote == ",") {
		return text == quote
	}
	return (!newBlock.MatchString(text) || strings.Contains(quote, "\n")) &&
		(!newSentence.MatchString(text) || strings.ContainsAny(quote, ".!?"))
}

// withSigns widens [start, end) by the signs that touch it, so that a question keeps its question mark and an amount
// its currency. For a table row it takes the bars around it too.
func withSigns(text []rune, start, end int, row bool) (int, int) {
	sign := func(r rune) bool { return !isWordRune(r) && !unicode.IsSpace(r) }
	if row {
		sign = func(r rune) bool { return r == '|' || r == ' ' }
	}
	for start > 0 && sign(text[start-1]) {
		start--
	}
	for end < len(text) && sign(text[end]) {
		end++
	}
	for start < end && unicode.IsSpace(text[start]) {
		start++
	}
	for end > start && unicode.IsSpace(text[end-1]) {
		end--
	}
	return start, end
}

// Text by code points: offsets count code points, a pattern search can look behind and ahead, and a pattern can be
// matched at the start, over the whole text, or anywhere. Every offset the domain stores or compares is a code-point
// offset, as ingest writes them.

// ascii tells whether a string has only one-byte code points, so byte offsets are code-point offsets.
func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// clamp keeps a slice bound inside [0, n], counting a negative bound from the end.
func clamp(i, n int) int {
	if i < 0 {
		i += n
		if i < 0 {
			return 0
		}
	}
	if i > n {
		return n
	}
	return i
}

// sl is s[a:b] in code points. Bounds are clamped, and a negative one counts from the end.
func sl(s string, a, b int) string {
	if ascii(s) {
		n := len(s)
		a, b = clamp(a, n), clamp(b, n)
		if a >= b {
			return ""
		}
		return s[a:b]
	}
	r := []rune(s)
	n := len(r)
	a, b = clamp(a, n), clamp(b, n)
	if a >= b {
		return ""
	}
	return string(r[a:b])
}

// from is s[a:] in code points.
func from(s string, a int) string {
	return sl(s, a, utf8.RuneCountInString(s))
}

// upto is s[:b] in code points.
func upto(s string, b int) string {
	return sl(s, 0, b)
}

// byteToRune turns a byte offset of s into a code-point offset.
func byteToRune(s string, b int) int {
	if b < 0 {
		return b
	}
	return utf8.RuneCountInString(s[:b])
}

// find is s.find(sub, start) in code points.
func find(s, sub string, start int) int {
	n := utf8.RuneCountInString(s)
	start = clamp(start, n)
	rest := from(s, start)
	i := strings.Index(rest, sub)
	if i < 0 {
		return -1
	}
	return start + byteToRune(rest, i)
}

// rfind is s.rfind(sub, 0, end) in code points.
func rfind(s, sub string, end int) int {
	head := upto(s, end)
	i := strings.LastIndex(head, sub)
	if i < 0 {
		return -1
	}
	return byteToRune(head, i)
}

// isSpace is str.isspace() for a non-empty string.
func isSpace(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// rx is a compiled pattern over code points.
type rx struct {
	any, start, full *regexp2.Regexp
}

// compile builds a pattern. The flags are regexp2's (IgnoreCase, Multiline).
func compile(pat string, flags regexp2.RegexOptions) *rx {
	return &rx{any: regexp2.MustCompile(pat, flags), start: regexp2.MustCompile(`\A(?:`+pat+`)`, flags),
		full: regexp2.MustCompile(`\A(?:`+pat+`)\z`, flags)}
}

// match is one match: its span and groups in code points.
type match struct {
	m *regexp2.Match
}

// search is re.search: the first match anywhere, or nil.
func (r *rx) search(s string) *match {
	m, err := r.any.FindStringMatch(s)
	if err != nil || m == nil {
		return nil
	}
	return &match{m}
}

// match is re.match: a match at the start, or nil.
func (r *rx) match(s string) *match {
	m, err := r.start.FindStringMatch(s)
	if err != nil || m == nil {
		return nil
	}
	return &match{m}
}

// fullmatch is re.fullmatch.
func (r *rx) fullmatch(s string) bool {
	ok, err := r.full.MatchString(s)
	return err == nil && ok
}

// finditer lists every non-overlapping match in order.
func (r *rx) finditer(s string) []*match {
	var out []*match
	m, err := r.any.FindStringMatch(s)
	for err == nil && m != nil {
		out = append(out, &match{m})
		m, err = r.any.FindNextMatch(m)
	}
	return out
}

// split is re.split for a pattern without groups.
func (r *rx) split(s string) []string {
	var out []string
	pos := 0
	for _, m := range r.finditer(s) {
		out = append(out, sl(s, pos, m.start()))
		pos = m.end()
	}
	return append(out, from(s, pos))
}

// blank replaces every match by a space.
func (r *rx) blank(s string) string {
	out, err := r.any.Replace(s, " ", -1, -1)
	if err != nil {
		return s
	}
	return out
}

// start is the match's first code point.
func (m *match) start() int {
	return m.m.Index
}

// end is one past the match's last code point.
func (m *match) end() int {
	return m.m.Index + m.m.Length
}

// text is the matched text.
func (m *match) text() string {
	return m.m.String()
}

// group is the text of group i, empty when it did not take part.
func (m *match) group(i int) string {
	g := m.m.GroupByNumber(i)
	if g == nil || len(g.Captures) == 0 {
		return ""
	}
	return g.String()
}

// has tells whether group i took part in the match.
func (m *match) has(i int) bool {
	g := m.m.GroupByNumber(i)
	return g != nil && len(g.Captures) > 0
}

// gend is where group i ends, -1 when it did not take part.
func (m *match) gend(i int) int {
	g := m.m.GroupByNumber(i)
	if g == nil || len(g.Captures) == 0 {
		return -1
	}
	return g.Index + g.Length
}

// escape is re.escape.
func escape(s string) string {
	return regexp2.Escape(s)
}

// The calibrator: maps pipeline signals to the probability that a reviewer would
// accept a fact. Until reviewers decided enough facts it falls back to a fixed rule. The backend's stated
// confidence is one input, the verifier's verdict and cross-document support carry weight.

// Calibrator scores facts, W is nil until it has been fitted.
type Calibrator struct {
	W []float64
}

// fbool reads a truthy feature, def when missing.
func fbool(f map[string]any, k string, def bool) bool {
	v, ok := f[k]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return basic.Number(f, k, 0) != 0
}

// prior is the fixed rule used until a calibrator is fitted.
func prior(f map[string]any) float64 {
	p := basic.Number(f, knowledge.ReaderSure, 0.8)
	if f["mapped_by"] == "signature" {
		p *= 0.7
	}
	if !fbool(f, "verified", true) {
		p *= 0.5
	} else if basic.Number(f, "verify_conf", 0) >= 0.85 {
		p = 1 - (1-p)*0.4
	}
	if fbool(f, "type_inferred", false) {
		p *= 0.9
	}
	return math.Min(0.99, 1-(1-p)*math.Pow(0.6, math.Max(1, basic.Number(f, "support", 1))-1))
}

// vector is the feature vector the fitted model reads.
func vector(f map[string]any) []float64 {
	p0 := math.Min(0.99, math.Max(0.01, prior(f)))
	return []float64{1, math.Log(p0 / (1 - p0)), basic.BitF(fbool(f, "verified", true)),
		math.Log(math.Max(1, basic.Number(f, "support", 1))), basic.BitF(f["mapped_by"] == "signature"),
		basic.BitF(fbool(f, "pronoun", false)), basic.BitF(fbool(f, "type_inferred", false)),
		basic.BitF(fbool(f, "table", false))}
}

// Score is the probability a reviewer accepts the fact.
func (c Calibrator) Score(f map[string]any) float64 {
	if c.W == nil {
		return prior(f)
	}
	return basic.Sigmoid(basic.Dot(vector(f), c.W))
}

// Labelled is one decided fact: its features and whether the reviewer accepted it.
type Labelled struct {
	Features map[string]any
	Accepted bool
}

// fitCalibrator fits a logistic model with an L2 penalty by gradient descent, fewer than 15 rows give the prior.
// Two pseudo-observations at the mean keep the fit finite when reviewers accepted (or rejected) everything.
func fitCalibrator(rows []Labelled) Calibrator {
	if len(rows) < 15 {
		return Calibrator{}
	}
	var xs [][]float64
	var ys []float64
	for _, r := range rows {
		xs = append(xs, vector(r.Features))
		ys = append(ys, basic.BitF(r.Accepted))
	}
	mean := make([]float64, len(xs[0]))
	for _, x := range xs {
		for j, v := range x {
			mean[j] += v
		}
	}
	for j := range mean {
		mean[j] /= float64(len(xs))
	}
	xs, ys = append(xs, mean, mean), append(ys, 1, 0)
	w := make([]float64, len(mean))
	w[1] = 1
	n := float64(len(ys))
	for range 800 {
		grad := make([]float64, len(w))
		for i, x := range xs {
			e := basic.Sigmoid(basic.Dot(x, w)) - ys[i]
			for j, v := range x {
				grad[j] += v * e
			}
		}
		for j := range w {
			g := grad[j] / n
			if j > 0 {
				g += w[j] / n
			}
			w[j] -= 0.5 * g
		}
	}
	return Calibrator{W: w}
}

// loadCalibrator reads the fitted weights from the knowledge store's key-value table.
func loadCalibrator(ctx context.Context, k *knowledge.Knowledge) (Calibrator, error) {
	v, err := k.Store().KVGet(ctx, "calibrator", nil)
	if err != nil {
		return Calibrator{}, err
	}
	xs, ok := v.([]any)
	if !ok || len(xs) == 0 {
		return Calibrator{}, nil
	}
	w := make([]float64, len(xs))
	for i, x := range xs {
		w[i] = basic.Number(map[string]any{"x": x}, "x", 0)
	}
	return Calibrator{W: w}, nil
}

// FitCalibratorFromReviews refits on every decided assertion review (accept is positive, reject or edit
// negative) and stores the weights when the fit took.
func FitCalibratorFromReviews(ctx context.Context, k *knowledge.Knowledge) (Calibrator, error) {
	var rows []Labelled
	for _, kind := range []string{"assertion", "audit", "conflict"} {
		items, err := k.Review().Items(ctx, kind)
		if err != nil {
			return Calibrator{}, err
		}
		for _, it := range items {
			if it.Status != "accepted" && it.Status != "rejected" && it.Status != "edited" {
				continue
			}
			a, err := k.Store().Get(ctx, knowledge.Assertions, it.TargetID)
			if err != nil {
				return Calibrator{}, err
			}
			if f := store.Map(a, "features"); len(f) > 0 {
				rows = append(rows, Labelled{Features: f, Accepted: it.Status == "accepted"})
			}
		}
	}
	c := fitCalibrator(rows)
	if c.W == nil {
		return c, nil
	}
	w := make([]any, len(c.W))
	for i, x := range c.W {
		w[i] = x
	}
	return c, k.Store().KVSet(ctx, "calibrator", w)
}

// The deterministic rule-based backend: no model calls, no domain vocabulary. It reads text with classic pattern
// families (capitalised-name detection, determiner and apposition typing, Hearst and genus definitions,
// entity-connector-entity open relations, possessive and prepositional attributes, table structure, cue-word assertion
// status, and recency coreference). It is the offline baseline and the CI backend, the model backend implements the
// same contract with prompts.

var (
	common = basic.WordSet(`The A An So Right Um Yeah Okay And Just From Hi Hello Thanks Thank Can
		Could Please Let Sorry Give
Happy That This It Its They Their We Our I My You Your Sure If Every Each What Which Who When Yes No Well OK But Or
Also Then There Here He She His Her Is Are Was Do Does Will Would As At In On For To Of With By Not All Some Any
Monday Tuesday Wednesday Thursday Friday Saturday Sunday January February March April May June July August
September October November December USD EUR GBP Summary Details Notes Terms`)
	function = basic.WordSet(`with for of to by from at in on about is are was were be been has have
		had and or but that which
who the a an our their your this these those it they we you i not no new old current same other more most very also
just still only all some any each every than then so if as us me my its his her into over under after before
between during`)
	aux        = knowledge.AuxWords
	neg        = basic.WordSet("not never neither nor")
	modal      = basic.WordSet("might may could would should can")
	adv        = basic.WordSet("currently now also just really still already actually recently probably definitely")
	hypPhrases = []string{"thinking about", "considering", "planning to", "looking to", "interested in"}
	mayVerb    = `(?<!\d )(?<!\bin )(?<!\bof )(?<!\bsince )(?<!\buntil )(?<!\bfrom )(?<!\bto )` +
		`(?<!\bearly )(?<!\blate )may(?! \d)`
	hypRx   = compile(`\b(might|`+mayVerb+`|if|thinking about|considering|would|planning to)\b`, regexp2.IgnoreCase)
	hedgeRx = compile(hedgePat, regexp2.IgnoreCase)
	reqRx   = compile(`^(?:[\w ]+, |[A-Za-z]+ ){0,2}(could you|can you|please|would you)\b`, regexp2.IgnoreCase)
	namePat = `\b[A-Z][A-Za-z0-9]*(?:-\d+)?(?: (?:of |& )?[A-Z][A-Za-z0-9]*(?:-\d+)?)*`
	nameRx  = compile(namePat, regexp2.None)
	refRx   = compile(`(?<![\w/.#-])(?:#\p{L}[\w-]*\d[\w-]*|[a-z]{2,}(?:-[a-z]+)*-\d[\w-]*|`+
		`([a-z]+) #?\d{2,}(?![\w.,%]*\d))`,
		regexp2.None)
	pronRx   = compile(`\b([Ww]e|[Oo]ur|I|[Mm]y|[Tt]hey|[Tt]heir|[Ii]t|[Ii]ts)\b`, regexp2.None)
	sentRx   = compile(`(?<=[.?!])\s+(?=[A-Z\["'])`, regexp2.None)
	prefixRx = compile(`(?:^|\s)(the|our|a|an|this|that|their|your)\s+((?:[a-z]+\s){1,3})$`, regexp2.IgnoreCase)
	glossRx  = compile(`^(?:-\s*)?([A-Z][a-z]+(?: [a-z]+){0,2}): (.+)$`, regexp2.None)
	genusRx  = compile(`^(?:An?|The) ([a-z]+(?: [a-z]+)?) (?:that|which|who|where|caused|for|on|in|of|we|or|to)\b`, 0)
	isaRx    = compile(isaPat, regexp2.IgnoreCase)
	isaPlRx  = compile(`\b([A-Z][a-z]+(?: [a-z]+){0,2}) are (?:a |an )?(?:kind|type|sort)s? of `+
		`([a-z]+(?: [a-z]+){0,2})\.`, 0)
	synRx      = compile(`\b([A-Z][a-z]+(?: [a-z]+){0,2}) are also called ([a-z]+(?: [a-z]+){0,2})\.`, regexp2.None)
	syn2Rx     = compile(syn2Pat, regexp2.IgnoreCase)
	lowWordRx  = compile(`\b[a-z]+\b`, regexp2.None)
	afterRx    = compile(` ([a-z]+)(?: ([a-z]+))?`, regexp2.None)
	theEndRx   = compile(`\bthe $`, regexp2.None)
	apposRx    = compile(`,? is (?:a|an|one of our|one of the) ([a-z]+(?: [a-z]+)?)[.,]`, regexp2.None)
	literalRx  = compile(`([\w\[\]'-]+(?: [\w'-]+){0,4}?)(?=[.,;?!]| at the moment|$)`, regexp2.None)
	possRx     = compile(`(?: [a-z]+){0,2}'s `, regexp2.None)
	spaceRx    = compile(` `, regexp2.None)
	attrIsRx   = compile(`([a-z][a-z ]{1,40}?) (?:is|was|are) (?:about |around )?`, regexp2.None)
	prepRx     = compile(`\b[Tt]he ([a-z][a-z ]{1,40}?) (?:for|of|on) $`, regexp2.None)
	isWasRx    = compile(` (?:is|was) (?:about |around )?`, regexp2.None)
	unitRx     = compile(` ([a-z]+)\b`, regexp2.None)
	stopRx     = compile(`[.;:?!]`, regexp2.None)
	askVerbRx  = compile(`\b(?:you|please) ([a-z]+) (?:the |our )?(?:[a-z]+ ){0,2}$`, regexp2.None)
	noLongerRx = compile(`\bno longer\b`, regexp2.None)
	nonWordRx  = compile(`[^a-z0-9 ]`, regexp2.None)
	trailDetRx = compile(`\b(?:the|our|a|an|their|your|his|her)((?: [a-z]+){0,3})\s*$`, regexp2.None)
	introTmpl  = `(?:this is|I am|I'm) %s (?:from|with|at) (` + namePat + `)`
	hedgePat   = `,?\s*\b(if I remember correctly|if I(?: am|'m) not mistaken|if memory serves|as far as I know|` +
		`as far as I can tell|I think|I believe|I guess)\b`
	isaPat = `\b(?:An?|Every|Each) ([a-z]+(?: [a-z]+){0,2}) is (?:a kind of|a type of|a sort of|an?) ` +
		`([a-z]+(?: [a-z]+){0,2})\.`
	syn2Pat = `\b(?:An?|The) ([a-z]+(?: [a-z]+){0,2}) is also known as (?:an? )?([a-z]+(?: [a-z]+){0,2})\.`
)

// cleanConnector turns the words between two entities into a predicate, empty when they are not one.
func cleanConnector(c string) string {
	c = strings.ReplaceAll(negForms.Replace(strings.ToLower(c)), "'s", " ")
	c = noLongerRx.blank(c)
	for _, ph := range hypPhrases {
		c = strings.ReplaceAll(c, ph, " ")
	}
	c = nonWordRx.blank(c)
	if m := trailDetRx.search(c); m != nil && !anyIn(strings.Fields(m.group(1)), function) {
		c = upto(c, m.start())
	}
	toks := contentWords(c)
	if len(toks) == 0 || len(toks) > 5 {
		return ""
	}
	return strings.Join(toks, " ")
}

// connectorLead are the words dropped from the front of a connector.
var connectorLead = map[string]bool{"that": true, "and": true, "then": true, "who": true, "which": true}

// contentWords drops auxiliaries, negations, modals and adverbs from a connector, and its leading
// conjunctions and relative pronouns.
func contentWords(c string) []string {
	var toks []string
	for t := range strings.FieldsSeq(c) {
		if !aux[t] && !neg[t] && !modal[t] && !adv[t] {
			toks = append(toks, t)
		}
	}
	for len(toks) > 0 && connectorLead[toks[0]] {
		toks = toks[1:]
	}
	return toks
}

// anyIn tells whether any word is in the set.
func anyIn(words []string, s map[string]bool) bool {
	for _, w := range words {
		if s[w] {
			return true
		}
	}
	return false
}

// findValues is knowledge.FindValues with code-point offsets.
func findValues(text string) []knowledge.Literal {
	vals := knowledge.FindValues(text)
	if ascii(text) {
		return vals
	}
	for i := range vals {
		vals[i].Start, vals[i].End = byteToRune(text, vals[i].Start), byteToRune(text, vals[i].End)
	}
	return vals
}

// Heuristic is the rule-based backend. Several documents may be read with one of them at the same time.
type Heuristic struct {
	calls atomic.Int64
}

// NewHeuristic makes the rule-based backend.
func NewHeuristic() *Heuristic {
	return &Heuristic{}
}

// Name names the backend.
func (h *Heuristic) Name(context.Context) string { return "heuristic-v1" }

// NeedsLexiconPasses is true: it learns type words from the corpus, then re-reads with them.
func (h *Heuristic) NeedsLexiconPasses() bool { return true }

// IndependentVerifier is false: verify re-reads the same span with the same rules.
func (h *Heuristic) IndependentVerifier() bool { return false }

// Workers is zero: nothing to prefetch.
func (h *Heuristic) Workers() int { return 0 }

// Usage reports the calls made.
func (h *Heuristic) Usage() Usage { return Usage{Calls: int(h.calls.Load())} }

// Prepare finds which organisation each speaker says they are from, so "we" can be resolved.
func (h *Heuristic) Prepare(_ context.Context, chunks []Chunk) map[string]any {
	we := map[string]string{}
	for _, ch := range chunks {
		for _, seg := range ch.Segments {
			sp := seg.Speaker
			if _, ok := we[sp]; sp == "" || ok {
				continue
			}
			text := sl(ch.Text, seg.Start, seg.End)
			re := compile(strings.Replace(introTmpl, "%s", escape(sp), 1), regexp2.None)
			if m := re.search(text); m != nil {
				we[sp] = m.group(1)
			}
		}
	}
	return map[string]any{"we": we}
}

// reader is the state of one chunk's reading.
type reader struct {
	lex         map[string]bool
	low         map[string]bool
	we          map[string]string
	out         *Extraction
	lastSubject string
}

// Extract reads one chunk.
func (h *Heuristic) Extract(_ context.Context, ch Chunk, schema *SchemaView, docCtx map[string]any) (*Extraction,
	error) {
	h.calls.Add(1)
	r := &reader{lex: map[string]bool{}, low: map[string]bool{}, out: &Extraction{}}
	for _, x := range schema.TypeLexicon {
		r.lex[textutil.NormLabel(x)] = true
	}
	for _, c := range schema.Classes {
		r.lex[textutil.NormLabel(c.Label)] = true
		for _, a := range c.Aliases {
			r.lex[textutil.NormLabel(a)] = true
		}
	}
	if we, ok := docCtx["we"].(map[string]string); ok {
		r.we = we
	}
	for _, m := range lowWordRx.finditer(ch.Text) {
		r.low[m.text()] = true
	}
	if len(ch.Segments) == 0 {
		r.section(ch.Text, 0)
	}
	for _, seg := range ch.Segments {
		a, b := seg.Start, seg.End
		switch seg.Kind {
		case "table":
			header := ""
			if a == 0 {
				header = ch.TableHeader
			}
			readTable(sl(ch.Text, a, b), a, header, seg.Heading, r.out)
		case "section", "paragraph", "list_item", "slide":
			r.section(sl(ch.Text, a, b), a)
		case "turn":
			r.line(sl(ch.Text, a, b), a, seg.Speaker, seg.Role)
		}
	}
	return r.out, nil
}

// section reads the lines of a section of a page that starts at pos, without headings and tables.
func (r *reader) section(text string, pos int) {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) != "" && !isHeading(line) && !strings.HasPrefix(line, "|") {
			r.line(line, pos, "", "")
		}
		pos += utf8.RuneCountInString(line) + 1
	}
}

// isHeading tells whether a line is a Markdown heading. "#incident-123 is over" is none.
func isHeading(line string) bool {
	text := strings.TrimLeft(line, "#")
	return text != line && (text == "" || text[0] == ' ')
}

// line reads one line: a glossary entry, else its sentences.
func (r *reader) line(line string, off int, speaker, role string) {
	body := line
	if strings.HasPrefix(line, "- ") {
		body = from(line, 2)
	}
	boff := off + (utf8.RuneCountInString(line) - utf8.RuneCountInString(body))
	if g := glossRx.match(body); g != nil && len(strings.Fields(g.group(2))) >= 3 {
		label, def := strings.ToLower(g.group(1)), g.group(2)
		end := boff + utf8.RuneCountInString(body)
		r.out.Hints = append(r.out.Hints, TypeHint{Kind: "definition", A: label, B: def, Quote: body, Start: boff,
			End: end})
		if gm := genusRx.match(def); gm != nil && textutil.NormLabel(gm.group(1)) != textutil.NormLabel(label) {
			r.out.Hints = append(r.out.Hints, TypeHint{Kind: "genus", A: label, B: gm.group(1), Quote: body,
				Start: boff, End: end})
		}
		return
	}
	pos := 0
	for _, sent := range sentRx.split(body) {
		start := find(body, sent, pos)
		pos = start + utf8.RuneCountInString(sent)
		r.sentence(sent, boff+start, speaker, role)
	}
}

// Define writes a definition from the card, or a template one.
func (h *Heuristic) Define(_ context.Context, card ConceptCard, usages []string) (string, error) {
	if card.Definition != "" {
		return card.Definition, nil
	}
	if card.kind() == "class" {
		ex := card.Examples
		if len(ex) > 3 {
			ex = ex[:3]
		}
		if len(ex) > 0 {
			return "A " + card.Label + " mentioned in the sources, for example " + strings.Join(ex, ", ") + ".", nil
		}
		return "A " + card.Label + " mentioned in the sources.", nil
	}
	if len(usages) > 0 {
		return "Relates things as in: " + usages[0], nil
	}
	return "The " + card.Label + " of something.", nil
}

// SameConcept compares labels: equal keys are the same, a head-noun suffix is narrower or broader.
func (h *Heuristic) SameConcept(_ context.Context, a, b ConceptCard) (string, float64, error) {
	na, nb := textutil.NormLabel(a.Label), textutil.NormLabel(b.Label)
	if a.kind() != "class" {
		na, nb = knowledge.PredKey(a.Label), knowledge.PredKey(b.Label)
	}
	if na == nb {
		return "same", 0.95, nil
	}
	ta, tb := strings.Fields(na), strings.Fields(nb)
	if a.kind() == "class" {
		if len(ta) > len(tb) && suffix(ta, tb) {
			return "narrower", 0.8, nil
		}
		if len(tb) > len(ta) && suffix(tb, ta) {
			return "broader", 0.8, nil
		}
	}
	return "different", 0.6, nil
}

// suffix tells whether a ends with the words of b (never with no words).
func suffix(a, b []string) bool {
	if len(b) == 0 || len(b) > len(a) {
		return false
	}
	for i := range b {
		if a[len(a)-len(b)+i] != b[i] {
			return false
		}
	}
	return true
}

// ChooseParent prefers a head-noun match, else trusts the ranked order.
func (h *Heuristic) ChooseParent(_ context.Context, child ConceptCard, cands []ConceptCard) (int, float64, error) {
	ct := strings.Fields(textutil.NormLabel(child.Label))
	for i, c := range cands {
		pt := strings.Fields(textutil.NormLabel(c.Label))
		if len(ct) > len(pt) && suffix(ct, pt) {
			return i, 0.85, nil
		}
	}
	if len(cands) > 0 {
		return 0, 0.6, nil
	}
	return -1, 0, nil
}

var pronWordRx = compile(`\b(we|our|i|my|they|their|it|its)\b`, regexp2.None)

// Verify checks that the span names the subject (or a pronoun) and the object or value.
func (h *Heuristic) Verify(_ context.Context, f *RawFact, span string) (bool, float64, error) {
	low := strings.ToLower(span)
	if f.Subject != "" && !strings.Contains(low, strings.ToLower(f.Subject)) && pronWordRx.search(low) == nil {
		return false, 0.9, nil
	}
	p := f.target()
	return p == "" || strings.Contains(low, strings.ToLower(p)), 0.9, nil
}

// ClusterEntities groups names by their spacing-insensitive normal form.
func (h *Heuristic) ClusterEntities(_ context.Context, names []string) ([][]int, error) {
	var groups [][]int
	for i, n := range names {
		placed := false
		for gi, g := range groups {
			if textutil.EntityKey(names[g[0]]) == textutil.EntityKey(n) {
				groups[gi] = append(groups[gi], i)
				placed = true
				break
			}
		}
		if !placed {
			groups = append(groups, []int{i})
		}
	}
	return groups, nil
}

// tableCell is one cell of a Markdown table row, stripped, with its offset in the text.
type tableCell struct {
	text string
	pos  int
}

// tableRow is one row of a Markdown table: its line, offset and cells.
type tableRow struct {
	line  string
	pos   int
	cells []tableCell
}

// tableRows splits the Markdown table rows of a text (separator rows left out) into cells.
func tableRows(text string) []tableRow {
	var rows []tableRow
	pos := 0
	for ln := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(ln, "|") && strings.Trim(ln, "|- ") != "" {
			var cells []tableCell
			p := 1
			for c := range strings.SplitSeq(strings.Trim(strings.TrimSpace(ln), "|"), "|") {
				lead := utf8.RuneCountInString(c) - utf8.RuneCountInString(strings.TrimLeftFunc(c, unicode.IsSpace))
				cells = append(cells, tableCell{strings.TrimSpace(c), pos + p + lead})
				p += utf8.RuneCountInString(c) + 1
			}
			rows = append(rows, tableRow{ln, pos, cells})
		}
		pos += utf8.RuneCountInString(ln) + 1
	}
	return rows
}

// rowType is the kind of thing the rows of a table are about, by the name of its first column: "Customer name" is a
// customer. A column that is only called "Name" takes the kind from a heading in the plural, such as "Customers".
func rowType(column, heading string) string {
	t := strings.TrimSuffix(strings.ToLower(column), " name")
	if t != "name" && t != "title" {
		return t
	}
	last := strings.ToLower(strings.TrimSpace(heading[strings.LastIndex(heading, ">")+1:]))
	if one := textutil.Singular(last); one != last && len(strings.Fields(last)) <= 2 {
		return one
	}
	return t
}

// readTable reads a Markdown table: the first column names the entity, every other cell is a fact about it. above is
// the header row when the text is a later part of the table, else the first row is the header. heading names the
// section the table is in.
func readTable(text string, off int, above, heading string, out *Extraction) {
	rows := tableRows(text)
	if above != "" {
		rows = append(tableRows(above), rows...)
	}
	if len(rows) < 2 {
		return
	}
	header := make([]string, len(rows[0].cells))
	for i, c := range rows[0].cells {
		header[i] = c.text
	}
	ht := rowType(header[0], heading)
	for _, rw := range rows[1:] {
		if len(rw.cells) == 0 || rw.cells[0].text == "" {
			continue
		}
		name, npos := rw.cells[0].text, rw.cells[0].pos
		out.Mentions = append(out.Mentions, Mention{Text: name, Start: off + npos, End: off + npos +
			utf8.RuneCountInString(name),
			TypeLabel: ht})
		for j := 1; j < len(rw.cells); j++ {
			c := rw.cells[j]
			if c.text == "" || j >= len(header) {
				continue
			}
			f := &RawFact{Subject: name, SubjectType: ht, Predicate: strings.ToLower(header[j]),
				Quote: strings.TrimSpace(rw.line), Start: off + rw.pos, End: off + rw.pos +
					utf8.RuneCountInString(rw.line),
				Confidence: 0.9,
				Status:     "asserted"}
			readCell(c, off, f, out)
			out.Facts = append(out.Facts, f)
		}
	}
}

// readCell makes a table cell the fact's value, or its object when it reads as a name.
func readCell(c tableCell, off int, f *RawFact, out *Extraction) {
	vals := findValues(c.text)
	switch {
	case len(vals) > 0 && vals[0].Start == 0 && vals[0].End == utf8.RuneCountInString(c.text):
		f.Value, f.HasValue, f.Datatype = c.text, true, vals[0].Datatype
	case nameRx.fullmatch(c.text):
		out.Mentions = append(out.Mentions, Mention{Text: c.text, Start: off + c.pos,
			End: off + c.pos + utf8.RuneCountInString(c.text)})
		f.Object, f.HasObject = c.text, true
	default:
		f.Value, f.HasValue = c.text, true
	}
}

// One sentence, read by the rules: type hints, entity mentions with their typing evidence, a subject pronoun,
// the assertion status, attributes (possessive, prepositional, verb + literal) and relations between consecutive
// entities.

// ent is an entity span in a sentence: [start, end) is the name, [bs, ae) the name with its type words.
type ent struct {
	text               string
	start, end, bs, ae int
	typ                string
	pron, poss         bool
}

// lit is a value read from the sentence: its text, datatype and end.
type lit struct {
	text, dtype string
	end         int
}

// sent is the state of one sentence's reading: s is what the patterns read, with plain apostrophes, and raw is the
// sentence as written.
type sent struct {
	r        *reader
	s, raw   string
	off      int
	speaker  string
	values   []knowledge.Literal
	ents     []*ent
	status   string
	facts    []*RawFact
	usedVals map[int]bool
	dead     map[int]bool
}

// sentence reads one sentence.
func (r *reader) sentence(s string, off int, speaker, role string) {
	if r.hint(s, off) {
		return
	}
	raw := s
	s = knowledge.Straight(s)
	st := &sent{r: r, s: s, raw: raw, off: off, speaker: speaker, values: findValues(s), usedVals: map[int]bool{},
		dead: map[int]bool{}}
	st.names()
	st.pronoun(role)
	sort.SliceStable(st.ents, func(i, j int) bool { return st.ents[i].start < st.ents[j].start })
	cue := hedgeRx.blank(s)
	switch {
	case reqRx.search(cue) != nil:
		st.status = "requested"
	case hypRx.search(cue) != nil, negRx.search(cue) != nil && asks(s):
		st.status = "hypothetical"
	case negRx.search(cue) != nil:
		st.status = "negated"
	default:
		st.status = "asserted"
	}
	st.attributes()
	live := st.live()
	st.verbAttributes(live)
	st.relations(live)
	st.remember(live)
	r.out.Facts = append(r.out.Facts, st.facts...)
	for i, x := range st.ents {
		if st.dead[i] {
			continue
		}
		m := Mention{Text: x.text, Start: off + x.start, End: off + x.end, TypeLabel: x.typ, Pronoun: x.pron}
		if x.pron {
			m.RefersTo = x.text
		}
		r.out.Mentions = append(r.out.Mentions, m)
	}
}

// asks tells whether a sentence is a question. One with a denial in it denies nothing.
func asks(s string) bool {
	return strings.HasSuffix(strings.TrimRight(s, " \"')"), "?")
}

// hint records a subclass or synonym statement, true when the sentence is one.
func (r *reader) hint(s string, off int) bool {
	for _, h := range []struct {
		re   *rx
		kind string
	}{{isaRx, "subclass"}, {isaPlRx, "subclass"}, {synRx, "synonym"}, {syn2Rx, "synonym"}} {
		m := h.re.search(s)
		if alsoSub := h.kind == "subclass" && m != nil && strings.Contains(m.text(), "also"); m != nil && !alsoSub {
			r.out.Hints = append(r.out.Hints, TypeHint{Kind: h.kind, A: strings.ToLower(m.group(1)),
				B: strings.ToLower(m.group(2)), Quote: s, Start: off, End: off + utf8.RuneCountInString(s)})
			return true
		}
	}
	return false
}

// references finds the names that start with a small letter and hold a number, such as #incident-123, and those made of
// a known type word and a number, such as "order 1002". Their digits are no values.
func (st *sent) references() {
	for _, m := range refRx.finditer(st.s) {
		if m.has(1) && m.group(1) != "" && !st.r.lex[textutil.NormLabel(m.group(1))] {
			continue
		}
		x := &ent{text: m.text(), start: m.start(), end: m.end(), bs: m.start(), ae: m.end()}
		st.values = slices.DeleteFunc(st.values, func(v knowledge.Literal) bool {
			return x.start < v.End && v.Start < x.end
		})
		st.typeOf(x)
		st.ents = append(st.ents, x)
	}
}

// overlapsName tells whether a span overlaps a name found before.
func (st *sent) overlapsName(a, e int) bool {
	return slices.ContainsFunc(st.ents, func(x *ent) bool { return a < x.end && x.start < e })
}

// names finds the capitalised names that are not literals, with the type words around them.
func (st *sent) names() {
	s := st.s
	st.references()
	for _, m := range nameRx.finditer(s) {
		words, a := strings.Split(m.text(), " "), m.start()
		for len(words) > 0 && (common[words[0]] || (a == 0 && st.r.low[strings.ToLower(words[0])] && len(words) == 1)) {
			a += utf8.RuneCountInString(words[0]) + 1
			words = words[1:]
		}
		for len(words) > 0 && (words[len(words)-1] == "of" || words[len(words)-1] == "&") {
			words = words[:len(words)-1]
		}
		if len(words) == 0 {
			continue
		}
		text := strings.Join(words, " ")
		e := a + utf8.RuneCountInString(text)
		if st.overlapsValue(a, e) || st.overlapsName(a, e) {
			continue
		}
		x := &ent{text: text, start: a, end: e, bs: a, ae: e}
		st.typeOf(x)
		st.ents = append(st.ents, x)
	}
}

// overlapsValue tells whether a span overlaps a literal.
func (st *sent) overlapsValue(a, e int) bool {
	for _, v := range st.values {
		if a < v.End && v.Start < e {
			return true
		}
	}
	return false
}

// typeOf reads an entity's type from a determiner phrase before it, a type word after it or an apposition.
func (st *sent) typeOf(x *ent) {
	s, a, e := st.s, x.start, x.end
	if pm := prefixRx.search(upto(s, a)); pm != nil && !anyIn(strings.Fields(pm.group(2)), function) {
		x.typ, x.bs = strings.TrimSpace(pm.group(2)), pm.start()
		if isSpace(sl(s, pm.start(), pm.start()+1)) {
			x.bs++
		}
	}
	if am := afterRx.match(from(s, e)); am != nil {
		st.postfixType(x, am)
		if x.ae > e && theEndRx.search(upto(s, a)) != nil {
			x.bs = a - 4
		}
	}
	if cm := apposRx.match(from(s, e)); cm != nil && !function[strings.Fields(cm.group(1))[0]] {
		x.typ = cm.group(1)
	}
}

// postfixType reads a type word that follows a name: a known one, or a new one after "the <Name>".
func (st *sent) postfixType(x *ent, am *match) {
	s, e := st.s, x.end
	g1, g2 := am.group(1), am.group(2)
	two := ""
	if g2 != "" {
		two = g1 + " " + g2
	}
	afterTwo := sl(s, e+am.end(), e+am.end()+1)
	det := strings.ToLower(sl(s, max(0, x.bs-4), x.bs)) == "the " || theEndRx.search(upto(s, x.start)) != nil
	end1 := e + am.gend(1)
	switch {
	case two != "" && st.r.lex[textutil.NormLabel(two)]:
		x.typ, x.ae = two, e+am.end()
	case st.r.lex[textutil.NormLabel(g1)] && !function[g1]:
		x.typ, x.ae = g1, end1
	case det && x.typ == "" && !function[g1]:
		if two != "" && oneOf(afterTwo, ".", ",", "?", "") && !function[g2] {
			x.typ, x.ae = two, e+am.end()
		} else if oneOf(sl(s, end1, end1+1), ".", ",", "?", "'", "") {
			x.typ, x.ae = g1, end1
		}
	}
}

// oneOf tells whether s is one of the options.
func oneOf(s string, opts ...string) bool {
	return slices.Contains(opts, s)
}

// pronoun adds the subject pronoun before the first entity or value, resolved by speaker, company or recency.
func (st *sent) pronoun(role string) {
	first := utf8.RuneCountInString(st.s)
	for _, x := range st.ents {
		first = min(first, x.bs)
	}
	for _, v := range st.values {
		first = min(first, v.Start)
	}
	var pron *match
	head := upto(st.s, first)
	for _, m := range pronRx.finditer(head) {
		if !strings.Contains(sl(st.s, m.end(), first), ",") {
			pron = m
		}
	}
	if pron == nil {
		return
	}
	w := strings.ToLower(pron.group(1))
	ref := ""
	switch w {
	case "we", "our":
		if role != "internal" {
			ref = st.r.we[st.speaker]
		}
	case "i", "my":
		ref = st.speaker
	case "they", "their", "it", "its":
		ref = st.r.lastSubject
	}
	if ref != "" {
		st.ents = append(st.ents, &ent{text: ref, start: pron.start(), end: pron.end(), bs: pron.start(),
			ae: pron.end(), pron: true, poss: w == "our" || w == "my" || w == "their" || w == "its"})
	}
}

// valueAt reads the literal that starts at p: a found value, else the words up to the end of the clause.
func (st *sent) valueAt(p int) *lit {
	for i, v := range st.values {
		if v.Start == p {
			st.usedVals[i] = true
			return &lit{sl(st.raw, v.Start, v.End), v.Datatype, v.End}
		}
	}
	m := literalRx.match(from(st.s, p))
	if m == nil || function[strings.ToLower(m.group(1))] {
		return nil
	}
	for i, x := range st.ents {
		if x.start >= p && x.end <= p+m.end() {
			st.dead[i] = true
		}
	}
	return &lit{sl(st.raw, p, p+m.end()), "", p + m.end()}
}

// fact records one fact of the sentence.
func (st *sent) fact(subj *ent, pred string, obj *ent, val *lit, conf float64) {
	f := &RawFact{Subject: subj.text, SubjectType: subj.typ, Predicate: pred, Status: st.status, Quote: st.raw,
		Start: st.off, End: st.off + utf8.RuneCountInString(st.s), Speaker: st.speaker, Confidence: conf}
	if subj.pron {
		f.Confidence = conf - 0.15
	}
	if obj != nil {
		f.Object, f.HasObject, f.ObjectType = obj.text, true, obj.typ
	}
	if val != nil {
		f.Value, f.HasValue, f.Datatype = val.text, true, val.dtype
	}
	st.facts = append(st.facts, f)
}

// attributes reads "<E>'s <attr> is <value>", "our <attr> is <value>" and "the <attr> for <E> is <value>".
func (st *sent) attributes() {
	s := st.s
	for _, x := range st.ents {
		var pm *match
		switch {
		case !x.pron:
			pm = possRx.match(from(s, x.end))
		case x.poss:
			pm = spaceRx.match(from(s, x.end))
		}
		if pm != nil {
			rest := x.end + pm.end()
			if am := attrIsRx.match(from(s, rest)); am != nil {
				if v := st.valueAt(rest + am.end()); v != nil {
					st.fact(x, strings.TrimSpace(am.group(1)), nil, v, 0.85)
					continue
				}
			}
		}
		bm := prepRx.search(upto(s, x.bs))
		am2 := isWasRx.match(from(s, x.ae))
		if bm != nil && am2 != nil && !x.pron {
			if v := st.valueAt(x.ae + am2.end()); v != nil {
				st.fact(x, strings.TrimSpace(bm.group(1)), nil, v, 0.85)
			}
		}
	}
}

// live lists the entities that are not literal values.
func (st *sent) live() []*ent {
	var out []*ent
	for i, x := range st.ents {
		if !st.dead[i] {
			out = append(out, x)
		}
	}
	return out
}

// verbAttributes reads "<E> <connector> <literal>" with no entity in between.
func (st *sent) verbAttributes(live []*ent) {
	s := st.s
	for vi, v := range st.values {
		if st.usedVals[vi] {
			continue
		}
		subj := subjectBefore(live, v.Start)
		if subj == nil {
			continue
		}
		numeric := v.Datatype == "integer" || v.Datatype == "number"
		var unit *match
		if numeric {
			unit = unitRx.match(from(s, v.End))
		}
		pred := ""
		if unit != nil && !function[unit.group(1)] {
			pred = unit.group(1)
		} else {
			pred = cleanConnector(sl(s, subj.ae, v.Start))
		}
		if fn := unit == nil && numeric && function[pred]; pred != "" && !fn {
			st.fact(subj, pred, nil, &lit{sl(st.raw, v.Start, v.End), v.Datatype, v.End}, 0.8)
		}
	}
}

// subjectBefore is the last entity ending by start, or nil when there is none or another entity lies between it
// and start.
func subjectBefore(live []*ent, start int) *ent {
	var subj *ent
	for _, x := range live {
		if x.ae <= start {
			subj = x
		}
	}
	if subj == nil {
		return nil
	}
	for _, x := range live {
		if x != subj && x.bs >= subj.ae && x.ae <= start {
			return nil
		}
	}
	return subj
}

// relations reads a relation between each two consecutive entities from the words between them.
func (st *sent) relations(live []*ent) {
	s := st.s
	var prevSubj *ent
	prevPred := ""
	for i := 0; i+1 < len(live); i++ {
		x, y := live[i], live[i+1]
		if y.pron || st.valueBetween(x.ae, y.bs) {
			continue
		}
		raw := sl(s, x.ae, y.bs)
		if stopRx.search(raw) != nil {
			continue
		}
		if oneOf(strings.ToLower(strings.Trim(raw, " ,")), "and", "or", "", "and also", "as well as") &&
			prevSubj != nil {
			st.fact(prevSubj, prevPred, y, nil, 0.7)
			continue
		}
		pred := cleanConnector(raw)
		if pred == "" {
			continue
		}
		if i == 0 && st.status == "requested" {
			head := strings.TrimRightFunc(strings.ToLower(upto(s, x.bs)), unicode.IsSpace) + " "
			if vm := askVerbRx.search(head); vm != nil && !function[vm.group(1)] {
				pred = vm.group(1) + " " + pred
			}
		}
		st.fact(x, pred, y, nil, 0.85)
		prevSubj, prevPred = x, pred
	}
}

// valueBetween tells whether a literal starts in [a, b).
func (st *sent) valueBetween(a, b int) bool {
	for _, v := range st.values {
		if a <= v.Start && v.Start < b {
			return true
		}
	}
	return false
}

// remember keeps the sentence's subject for "they" and "it" in the next one.
func (st *sent) remember(live []*ent) {
	var subj0 *ent
	for _, x := range live {
		if !x.poss {
			subj0 = x
			break
		}
	}
	if subj0 == nil && len(live) > 0 {
		subj0 = live[0]
	}
	switch {
	case len(st.facts) > 0 && subj0 != nil:
		st.r.lastSubject = subj0.text
	case len(live) > 0 && !live[0].pron:
		st.r.lastSubject = live[0].text
	}
}
