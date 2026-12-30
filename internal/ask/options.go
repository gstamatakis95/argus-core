// The options of a question: how much work goes into it, what the answer may rest on, how much of it, and how searches
// rank. Nobody has to set any. A question without options is answered as the mode and the settings say.

package ask

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

const (
	mostFacts    = 200
	mostPassages = 100
	mostRounds   = 20
)

// Options are the choices of one question. What is nil, zero or empty keeps the standard.
type Options struct {
	Reflect        bool    // a model searches several times before it answers
	Facts          *bool   // facts stated in a source
	Passages       *bool   // passages of the sources
	Summaries      *bool   // what is known about each entity, in sentences
	Inferred       *bool   // what follows from the facts by logic
	Documents      *bool   // sections of live documents
	Pending        *bool   // facts held for review
	ReviewedOnly   bool    // only facts a person stands behind
	MinConfidence  float64 // only facts with at least this confidence
	MaxFacts       int
	MaxPassages    int
	Tokens         int // the most tokens the model may use for the question, read and written
	EvidenceTokens int // the most text a model is given as evidence
	Rounds         int // how often a model may search before it has to answer
	Recipe         string
	Reranker       string
}

// Check refuses options that make no sense.
func (o Options) Check() error {
	for _, x := range []struct {
		name    string
		n, most int
	}{{"facts", o.MaxFacts, mostFacts}, {"passages", o.MaxPassages, mostPassages}, {"rounds", o.Rounds, mostRounds}} {
		if x.n < 0 || x.n > x.most {
			return fault.Invalid("the limit of %s goes up to %d", x.name, x.most)
		}
	}
	if o.EvidenceTokens < 0 || o.Tokens < 0 {
		return fault.Invalid("a limit of tokens cannot be below 0")
	}
	if !(o.MinConfidence >= 0 && o.MinConfidence <= 1) {
		return fault.Invalid("the lowest confidence is between 0 and 1")
	}
	if !yes(o.Facts, true) && !yes(o.Passages, true) && !yes(o.Summaries, o.Reflect) && !yes(o.Inferred, o.Reflect) &&
		!yes(o.Documents, o.Reflect) {
		return fault.Invalid("an answer needs something to rest on: facts, passages, summaries, inferred facts or " +
			"documents")
	}
	return search.CheckRanking(o.Recipe, o.Reranker)
}

// yes is a choice, or the standard when it was not made.
func yes(v *bool, standard bool) bool {
	if v == nil {
		return standard
	}
	return *v
}

// keeps tells whether an answer may rest on a fact.
func (o Options) keeps(f Fact) bool {
	return (f.State != "pending" || yes(o.Pending, true)) && (!o.ReviewedOnly || reviewed(f.Review)) &&
		f.Confidence >= o.MinConfidence
}

// narrows tells whether the options rule out any fact.
func (o Options) narrows() bool {
	return o.ReviewedOnly || o.MinConfidence > 0 || !yes(o.Pending, true)
}

// atMost is a limit of a question, or the standard when it sets none.
func atMost(limit, standard int) int {
	if limit > 0 {
		return limit
	}
	return standard
}

// Inferrer says what follows about an entity by logic, without what is stated. The reasoner is behind it.
type Inferrer interface {
	Inferred(ctx context.Context, entityID string, at bitemporal.Point, limit int) ([]Inference, error)
}

// Inference is something that follows from facts.
type Inference struct {
	ID      string
	Text    string
	Reason  string
	FactIDs []string
}

// Choose sets kinds of sources by name: what the answer may rest on, or what it has to do without.
func (o *Options) Choose(kinds []string, on bool) error {
	for _, k := range kinds {
		switch k {
		case "facts":
			o.Facts = &on
		case "passages":
			o.Passages = &on
		case "summaries":
			o.Summaries = &on
		case "inferred":
			o.Inferred = &on
		case "documents":
			o.Documents = &on
		case "pending":
			o.Pending = &on
		default:
			return fault.Invalid("unknown source '%s' (facts, passages, summaries, inferred, documents, pending)", k)
		}
	}
	return nil
}

// ReadMode sets who answers: rules, model (also claude), or reflect.
func (r *Request) ReadMode(mode string) error {
	switch mode {
	case "rules", "reflect":
		r.Mode, r.Reflect = "rules", mode == "reflect"
	case "model", "claude":
		r.Mode = "model"
	default:
		return fault.Invalid("mode is rules, model or reflect")
	}
	return nil
}
