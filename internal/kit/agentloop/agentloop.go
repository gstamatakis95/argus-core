// Package agentloop is a model that works with tools until it can answer: it is asked, calls tools, reads what they
// found and is asked again, until it calls the tool that finishes the work. A step that needs such a loop describes
// it as a Task and gives it to a Runner. Loop is the Runner of core, and another one can take its place. The model is
// always reached through the LLM Gateway.
package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
)

// ErrNoAnswer is the end of a loop whose model never gave its answer in the form asked for.
var ErrNoAnswer = errors.New("the model did not give an answer in the form asked for")

// ErrBudget is the end of a loop that used up its sum before the model answered.
var ErrBudget = errors.New("the budget of this question is used up")

// Runner runs loops. The outcome is there with an error too, so that what was paid is known.
type Runner interface {
	Run(ctx context.Context, t Task) (*Outcome, error)
}

// Task is one loop. The model may use Tools for as many rounds as the limits allow, and ends the loop by calling
// Finish.
type Task struct {
	Step   string // whose model settings count, and what the calls are booked on
	RunID  string // the run the calls are booked on, empty for the scope's month
	System string
	Prompt string
	Tools  []Tool
	Finish Tool
	Limits Limits
	Models *commonv1.Models
	// OnCall, when set, is told of every call of a tool as soon as it ends, in the order the calls ran.
	OnCall func(c Call)
	// OnRound, when set, is told of every round once the model has replied, before its calls run.
	OnRound func(r Round)
}

// Limits bound a loop. A limit of 0 is none, except for the rounds, of which there is at least one.
type Limits struct {
	Rounds        int     // how often the model may use tools before it has to finish
	ContextTokens int     // how much text the tools may add before the model has to finish
	Tokens        int     // the most tokens of all rounds together, read and written
	BudgetUSD     float64 // the model has to finish when another round could cost more than is left of this sum
}

// Tool is something the model may call. An error that Run returns ends the loop. What the model can put right, such as
// a wrong argument, is a Result that has Failed set.
type Tool struct {
	Name        string
	Description string
	Input       map[string]any // the JSON Schema of the arguments
	Run         func(ctx context.Context, args json.RawMessage) (Result, error)
}

// Result is what a call gives the model to read.
type Result struct {
	Text   string
	Failed bool
	Detail any // for the record of the call only, the model does not see it
}

// Call is one call of a tool as it went.
type Call struct {
	Round  int             `json:"round"`
	Tool   string          `json:"tool"`
	Args   json.RawMessage `json:"args"`
	Text   string          `json:"text"`
	Failed bool            `json:"failed,omitempty"`
	MS     float64         `json:"ms"`
	Detail any             `json:"detail,omitempty"`
}

// Round is one time the model was asked, with what it said and called.
type Round struct {
	N            int     `json:"round"`
	Model        string  `json:"model"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	MS           float64 `json:"ms"`
	Text         string  `json:"text,omitempty"`
	Calls        []Call  `json:"calls"`
}

// Outcome is the full record of a loop.
type Outcome struct {
	Rounds []Round `json:"rounds"`
}

// InputTokens is what the model read, all rounds together.
func (o *Outcome) InputTokens() int {
	n := 0
	for _, r := range o.Rounds {
		n += r.InputTokens
	}
	return n
}

// OutputTokens is what the model wrote, all rounds together.
func (o *Outcome) OutputTokens() int {
	n := 0
	for _, r := range o.Rounds {
		n += r.OutputTokens
	}
	return n
}

// CostUSD is what the loop cost.
func (o *Outcome) CostUSD() float64 {
	usd := 0.0
	for _, r := range o.Rounds {
		usd += r.CostUSD
	}
	return usd
}

// Model is the model that was asked last.
func (o *Outcome) Model() string {
	if len(o.Rounds) == 0 {
		return ""
	}
	return o.Rounds[len(o.Rounds)-1].Model
}

// Tokens is about how many tokens a text is, at four characters each.
func Tokens(text string) int {
	return (utf8.RuneCountInString(text) + 3) / 4
}
