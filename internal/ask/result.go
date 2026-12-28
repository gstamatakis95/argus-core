// The answer to a question as the API and the Ask screen read it: the text, how the question was read, the numbered
// citations and what goes with them.

package ask

import (
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
)

// The statuses of an answer.
const (
	statusAnswered  = "answered"
	statusPartial   = "partial"
	statusNone      = "none"
	statusAmbiguous = "ambiguous"
)

// The writers of an answer.
const (
	writerRules = "rules"
	writerModel = "model"
)

// Answer is the answer to one question. A model rewrites only the text, never the facts it rests on.
type Answer struct {
	Question       string         `json:"question"`
	Answer         string         `json:"answer"`
	Writer         string         `json:"writer"`
	WriterNote     string         `json:"writer_note,omitempty"`
	Model          string         `json:"model,omitempty"`
	Status         string         `json:"status"`
	Interpretation Interpretation `json:"interpretation"`
	Citations      []Citation     `json:"citations"`
	Compare        *Comparison    `json:"compare"`
	Timeline       *Timeline      `json:"timeline"`
	Ambiguous      []Choice       `json:"ambiguous"`
	Notes          []string       `json:"notes"`
	More           *More          `json:"more"`
	Followups      []string       `json:"followups"`
	Context        AnswerContext  `json:"context"`
	Stats          Stats          `json:"stats"`
	CostUSD        float64        `json:"cost_usd"`
	Statements     []Statement    `json:"statements,omitempty"`
	Rounds         int            `json:"rounds,omitempty"`
	InputTokens    int            `json:"input_tokens,omitempty"`
	OutputTokens   int            `json:"output_tokens,omitempty"`

	today string // the day the question was asked on, for the model that writes
}

// The kinds of a statement.
const (
	kindStated    = "stated"
	kindConcluded = "concluded"
	kindMissing   = "missing"
)

// Statement is one part of a reflected answer. It is stated in its sources, or concluded from them by the model, or it
// says what is missing on record, and then has no source.
type Statement struct {
	Text    string `json:"text"`
	Kind    string `json:"kind"`
	Sources []int  `json:"sources"` // the numbers of the citations it rests on
}

// Interpretation is how a question was read.
type Interpretation struct {
	Intent     string            `json:"intent"`
	Entities   []factview.Entity `json:"entities"`
	Properties []PropertyName    `json:"properties"`
	Classes    []Name            `json:"classes"`
	Filter     *Filter           `json:"filter"`
	Carried    bool              `json:"carried"`
	Valid      TimeScope         `json:"valid"`
	Known      TimeScope         `json:"known"`
	EntityList []Name            `json:"entity_list,omitempty"`
}

// Name is the id of a thing and what people call it.
type Name struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Label string `json:"label,omitempty"`
}

// PropertyName names a property. Its kind tells whether its label reads as a verb or as an attribute.
type PropertyName struct {
	ID    string     `json:"id"`
	Label string     `json:"label"`
	Kind  loose.Text `json:"kind"`
}

// Filter is a numeric condition of a question ("more than 500").
type Filter struct {
	Op    string  `json:"op"`
	N     float64 `json:"n"`
	Label string  `json:"label"`
}

// Choice is a name in a question that several things on record have.
type Choice struct {
	Text    string            `json:"text"`
	Options []factview.Entity `json:"options"`
}

// Citation is one numbered source of an answer: a fact, a passage of a document, the summary of an entity, or something
// that follows from facts by logic.
type Citation struct {
	N    int    `json:"n"`
	Kind string `json:"kind"`
	Role string `json:"role"`
	ID   string `json:"id"`
	Text string `json:"text"`
	*CitedFact
	Reason        string  `json:"reason,omitempty"` // why it follows, for what follows by logic
	Evidence      []Quote `json:"evidence"`
	EvidenceCount int     `json:"evidence_count"`

	from, to, dated string // when a passage held and was written, for the model that writes
}

// CitedFact is what a citation says about its fact.
type CitedFact struct {
	Subject    *EntityName  `json:"subject"`
	Property   PropertyName `json:"property"`
	Object     *EntityName  `json:"object"`
	Value      string       `json:"value"`
	Stance     string       `json:"stance"`
	State      string       `json:"state"`
	Review     string       `json:"review"`
	Confidence float64      `json:"confidence"`
	Locked     bool         `json:"locked"`
	ValidFrom  loose.Text   `json:"valid_from"`
	ValidTo    loose.Text   `json:"valid_to"`
	LearnedAt  loose.Text   `json:"learned_at"`

	sentence  string // the fact as told to a reader without the source, for the model that writes
	unusual   bool   // it waits for review only because its ends are of other kinds than its property was made for
	timeSaid  string // the words of the source that give the start, for the model that writes
	sourceDay bool   // the start is only the day of the source, for the model that writes
}

// EntityName names an end of a cited fact.
type EntityName struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Class loose.Text `json:"class"`
}

// Quote is the words of a source and where they are.
type Quote struct {
	Quote    string     `json:"quote"`
	DocID    string     `json:"doc_id"`
	DocTitle loose.Text `json:"doc_title"`
	Start    int        `json:"start"`
	End      int        `json:"end"`
	Speaker  loose.Text `json:"speaker"`
	Context  loose.Text `json:"context"`
}

// Comparison says how an answer about another time differs from today.
type Comparison struct {
	Same bool   `json:"same"`
	Text string `json:"text"`
}

// Timeline draws the values of the properties an answer is about along the days of the world.
type Timeline struct {
	Lanes   []TimelineLane `json:"lanes"`
	At      loose.Text     `json:"at"`
	Today   string         `json:"today"`
	KnownAt loose.Text     `json:"known_at"`
}

// TimelineLane is one property of the subject.
type TimelineLane struct {
	Subject  loose.Text    `json:"subject"`
	Property string        `json:"property"`
	Bars     []TimelineBar `json:"bars"`
}

// TimelineBar is one value and when it held.
type TimelineBar struct {
	ID        string     `json:"id"`
	Value     string     `json:"value"`
	ValidFrom loose.Text `json:"valid_from"`
	ValidTo   loose.Text `json:"valid_to"`
	Stance    string     `json:"stance"`
	State     string     `json:"state"`
	Cited     bool       `json:"cited"`
}

// More says how many facts match beyond those shown, and where to see them.
type More struct {
	Count      int        `json:"count"`
	EntityID   loose.Text `json:"entity_id"`
	PropertyID loose.Text `json:"property_id"`
}

// AnswerContext is what the next question may refer to.
type AnswerContext struct {
	EntityIDs   []string `json:"entity_ids"`
	PropertyIDs []string `json:"property_ids"`
}

// Stats counts what an answer rests on and the reads that found it.
type Stats struct {
	Facts    int     `json:"facts"`
	Quotes   int     `json:"quotes"`
	Sources  int     `json:"sources"`
	Reviewed int     `json:"reviewed"`
	Engine   string  `json:"engine"`
	Reads    []Read  `json:"reads"`
	TookMS   float64 `json:"took_ms"`
}

// Read is one step of retrieval with its filters and what it found, for a person who wants to see how an answer came
// to be. Each kind of step has its own fields.
type Read = map[string]any

// Suggestions are starter questions, and how far both time axes reach.
type Suggestions struct {
	Questions []Suggestion `json:"questions"`
	Axes      Axes         `json:"axes"`
}

// Suggestion is one starter question under its heading.
type Suggestion struct {
	Group string `json:"group"`
	Q     string `json:"q"`
}

// Axes is the extent of what was believed and of when it held.
type Axes struct {
	Tx    Extent `json:"tx"`
	Valid Extent `json:"valid"`
}

// Extent is the first and the last moment on a time axis, nil when nothing is on it.
type Extent struct {
	Min any `json:"min"`
	Max any `json:"max"`
}
