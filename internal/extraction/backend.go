// Package extraction is the agents: a backend reads chunks of a document into mentions, facts and type hints. The
// grounding filter keeps what the text supports. Discovery turns what was read into a change set for the registry, and
// population maps it to the ontology and writes facts to the knowledge domain.
//
// The pipeline is a deterministic workflow of narrow steps. A backend supplies the judgement in each step (read a
// chunk, define a term, compare two concepts, pick a parent, verify a fact, cluster entity records). Everything
// else is shared code, so the rule-based backend and the model backend are scored by the same harness.
package extraction

import "context"

// Mention is one entity mention. Offsets are relative to the chunk until the document gathers them.
type Mention struct {
	Text      string `json:"text"`
	Start     int    `json:"start"`
	End       int    `json:"end"`
	TypeLabel string `json:"type_label,omitempty"`
	Pronoun   bool   `json:"pronoun"`
	RefersTo  string `json:"refers_to,omitempty"`
	Speaker   bool   `json:"-"` // it is the label in front of a turn, which says who speaks and not what was said
}

// RawFact is one fact as a backend read it, before mapping to the ontology. Object is set for a relation and Value for
// an attribute. HasObject tells the two apart.
type RawFact struct {
	Subject      string  `json:"subject"`
	SubjectType  string  `json:"subject_type,omitempty"`
	Predicate    string  `json:"predicate"`
	Object       string  `json:"object,omitempty"`
	HasObject    bool    `json:"-"`
	ObjectType   string  `json:"object_type,omitempty"`
	Value        string  `json:"value,omitempty"`
	HasValue     bool    `json:"-"`
	Datatype     string  `json:"datatype,omitempty"`
	Status       string  `json:"status"`
	Quote        string  `json:"quote"`
	Sentence     string  `json:"sentence,omitempty"` // the fact as told to a reader who does not have the text
	Start        int     `json:"start"`
	End          int     `json:"end"`
	Speaker      string  `json:"speaker,omitempty"`
	Confidence   float64 `json:"confidence"`
	Context      string  `json:"context"`
	ValidFrom    string  `json:"valid_from,omitempty"`
	ValidTo      string  `json:"valid_to,omitempty"`
	TimePhrase   string  `json:"time_phrase,omitempty"`
	TimeRead     string  `json:"time_read,omitempty"`
	CitedContext string  `json:"cited_context"`
	Unnamed      string  `json:"-"` // the subject as it was read, when the document never names it
	ReadAs       string  `json:"-"` // the predicate as it was read, when a repair put another in its place
}

// target is the object, else the value: what the fact says about its subject.
func (f *RawFact) target() string {
	if f.HasObject {
		return f.Object
	}
	return f.Value
}

// asRead is the fact with the predicate that was read, which is what reviewers teach about.
func (f *RawFact) asRead() *RawFact {
	if f.ReadAs == "" {
		return f
	}
	g := *f
	g.Predicate = f.ReadAs
	return &g
}

// TypeHint is schema knowledge a text states: subclass, synonym, definition or genus.
type TypeHint struct {
	Kind  string `json:"kind"`
	A     string `json:"a"`
	B     string `json:"b"`
	Quote string `json:"quote"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// Extraction is what a backend read from one chunk. Failed says that it gave no usable answer, which is not the same
// as a chunk that says nothing. Dropped counts the facts left out because their quote is not in the chunk.
type Extraction struct {
	Failed   bool
	Dropped  int
	Mentions []Mention
	Facts    []*RawFact
	Hints    []TypeHint
}

// SchemaClass is a class as the extractor sees it.
type SchemaClass struct {
	Label      string
	Definition string
	Aliases    []string
	Parent     string
	Examples   []string
}

// SchemaProperty is a property as the extractor sees it.
type SchemaProperty struct {
	Label       string
	Kind        string
	Domain      string
	Range       string
	Definition  string
	Aliases     []string
	EnumValues  []string
	Cardinality string
}

// SchemaView is the slice of the ontology shown to the extractor.
type SchemaView struct {
	Classes             []SchemaClass
	Properties          []SchemaProperty
	Examples            []map[string]any
	Forbidden           []string // classes that people rejected
	ForbiddenProperties []string
	Closed              bool
	TypeLexicon         []string
	Solved              []Solved // texts whose facts people confirmed
	near                nearView
}

// ConceptCard describes a candidate class or property to a judgement step.
type ConceptCard struct {
	Label      string
	Definition string
	Examples   []string
	Kind       string
	Others     []string // other names it goes by, set only when two groups of names are compared
	Quotes     []string // lines that use the label, set with Others
}

// kind is the card's kind, class when unset.
func (c ConceptCard) kind() string {
	if c.Kind == "" {
		return "class"
	}
	return c.Kind
}

// Repeater is a backend that can be asked again: with a new salt its model answers afresh.
type Repeater interface {
	Again(salt string) Backend
}

// Judge is a backend that can grade facts against their evidence with a stronger model than the extractor.
type Judge interface {
	JudgeEntailment(ctx context.Context, f *RawFact, evidence string) (bool, string, error)
	JudgeModel() string
}

// Usage counts a backend's calls and spend.
type Usage struct {
	Calls        int     `json:"calls"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	CacheHits    int     `json:"cache_hits"`
}

// Chunk is one chunk of a document as a backend reads it. Segment offsets are relative to the chunk. TableHeader is the
// header row of the table that the chunk starts in the middle of, empty when it does not.
type Chunk struct {
	ID          string
	DocID       string
	Idx         int
	Start       int
	End         int
	Text        string
	TableHeader string
	SourceType  string
	Segments    []Segment
	DocMeta     map[string]any
}

// Segment is a turn, section or table inside a chunk.
type Segment struct {
	Start   int
	End     int
	Kind    string
	Speaker string
	Role    string
	Heading string
}

// Backend is the contract between the pipeline and a reader: the same narrow steps for rules or a model.
type Backend interface {
	Name() string
	Prepare(ctx context.Context, chunks []Chunk) map[string]any
	Extract(ctx context.Context, ch Chunk, schema *SchemaView, docCtx map[string]any) (*Extraction, error)
	Define(ctx context.Context, card ConceptCard, usages []string) (string, error)
	SameConcept(ctx context.Context, a, b ConceptCard) (string, float64, error)
	ChooseParent(ctx context.Context, child ConceptCard, cands []ConceptCard) (int, float64, error)
	Verify(ctx context.Context, f *RawFact, span string) (bool, float64, error)
	ClusterEntities(ctx context.Context, names []string) ([][]int, error)
	Usage() Usage
}

// TypeCanon is a consolidating backend's reading of one type word.
type TypeCanon struct {
	Canonical, Kind, Parent string
}

// PredCanon is a consolidating backend's reading of one predicate wording.
type PredCanon struct {
	Canonical    string
	Inverse      bool
	SingleValued bool
}

// TypeWord is one type word shown to a consolidating backend.
type TypeWord struct {
	Label    string
	Key      string
	N        int
	Examples []string
}

// PredWording is one predicate wording, by type signature, shown to a consolidating backend.
type PredWording struct {
	Key         string
	Label       string
	N           int
	Example     string
	SubjectType string
	ObjectType  string
}

// Consolidator is a backend that also consolidates the whole vocabulary in two global passes.
type Consolidator interface {
	CanonTypes(ctx context.Context, types []TypeWord, sample int) (map[string]TypeCanon, error)
	CanonPredicates(ctx context.Context, preds []PredWording, sample int) (map[string]PredCanon, error)
	ConsensusSamples() int
}

// Viewer is a backend that draws independent readings of the corpus for consensus.
type Viewer interface {
	DiscoveryViews() int
	ForView(i int) Backend
}

// traits are the optional behaviours a backend has.
type traits interface {
	NeedsLexiconPasses() bool
	IndependentVerifier() bool
	Workers() int
}

// needsLexicon tells whether a backend learns type words from the corpus.
func needsLexicon(b Backend) bool {
	t, ok := b.(traits)
	return ok && t.NeedsLexiconPasses()
}

// independent tells whether a backend's verify is a second reading of its own.
func independent(b Backend) bool {
	t, ok := b.(traits)
	return ok && t.IndependentVerifier()
}

// workers is how many requests a backend may run at once when prefetching.
func workers(b Backend) int {
	t, ok := b.(traits)
	if !ok {
		return 0
	}
	return t.Workers()
}
