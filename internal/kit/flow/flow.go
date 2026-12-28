// Package flow reads, checks and runs rules written as Open Workflow files (https://open-workflow-specification.org,
// dsl 1.1.0). A rule says which change it waits for and which steps follow. Argus runs a strict part of the
// specification itself: the steps do, call, wait, set, switch and try. Everything else is refused when the rule is
// saved, with the line it stands on, so a rule never does less than it says.
//
// The package knows no database, queue or network. A step that reaches outside goes through Host, and what a run has
// already done is kept in a Journal, so a run that was cut short goes on from the step it was at.
package flow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
)

// dsl is the version of the specification that rules are written in.
const dsl = "1.1.0"

const (
	maxSource = 64 << 10
	maxSteps  = 60
	maxDepth  = 8
)

// Rule is a rule that was read, and checked when Check returned it.
type Rule struct {
	Namespace string
	Name      string
	Version   string
	Title     string
	Summary   string
	On        []*Filter
	From      *Value
	Do        []*Step
}

// Filter says which changes start the rule: the kinds of change, and the class and property when they matter. Each
// is a pattern that has to fit whole. When is an expression on the change.
type Filter struct {
	Type     string
	Class    string
	Property string
	When     *Value
	// lines are the lines of the fields.
	lines map[string]int
}

// Value is a JSON value in which some texts are expressions, written `${ ... }`.
type Value struct {
	lit    any
	src    string
	expr   *jq.Expr
	list   []*Value
	fields map[string]*Value
	keys   []string
	line   int
}

// Step is one step of a rule. Exactly one of Wait, Call, Set, Switch, Do and Try is set.
type Step struct {
	Name   string
	Path   string
	If     *Value
	In     *Value
	Out    *Value
	Export *Value
	Then   string
	Wait   *Value
	Call   *Call
	Set    *Value
	Switch []*Case
	Do     []*Step
	Try    *Try
	line   int
}

// Call is a call of a tool.
type Call struct {
	// Tool names the tool, as Tools lists it.
	Tool string
	With *Value
}

// Case is one way out of a switch. Without a condition it is taken when no other fits.
type Case struct {
	Name string
	When *Value
	Then string
	line int
}

// Try runs steps and says what happens when one fails.
type Try struct {
	Do     []*Step
	Type   string
	Status int
	As     string
	When   *Value
	Except *Value
	Retry  *Retry
	Catch  []*Step
	Then   string
}

// Retry says how often and how fast failed steps are tried again.
type Retry struct {
	Delay   *Value
	Backoff string
	Times   int
}

// Def is a filter as it is kept with the published rules, ready to be matched without reading the rule again.
type Def struct {
	Rule     string `json:"rule"`
	Version  int    `json:"version"`
	Type     string `json:"type"`
	Class    string `json:"class,omitempty"`
	Property string `json:"property,omitempty"`
	When     string `json:"when,omitempty"`
}

// Defs are the filters of the rule, under the id and version it is kept by.
func (r *Rule) Defs(id string, version int) []Def {
	out := make([]Def, len(r.On))
	for i, f := range r.On {
		out[i] = Def{Rule: id, Version: version, Type: f.Type, Class: f.Class, Property: f.Property}
		if f.When != nil {
			out[i].When = f.When.src
		}
	}
	return out
}

// Tools lists the tools the rule calls, each once, in order.
func (r *Rule) Tools() []string {
	var out []string
	eachStep(r.Do, func(s *Step) {
		if s.Call != nil && !slices.Contains(out, s.Call.Tool) {
			out = append(out, s.Call.Tool)
		}
	})
	slices.Sort(out)
	return out
}

// eachStep visits every step, inner ones too.
func eachStep(steps []*Step, fn func(*Step)) {
	for _, s := range steps {
		fn(s)
		eachStep(s.Do, fn)
		if s.Try != nil {
			eachStep(s.Try.Do, fn)
			eachStep(s.Try.Catch, fn)
		}
	}
}

// Problem is one mistake in a rule, with the line it stands on.
type Problem struct {
	Line    int    `json:"line"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Problems are the mistakes of a rule. It is an error.
type Problems []Problem

// Error lists the mistakes, one per line.
func (p Problems) Error() string {
	out := make([]string, len(p))
	for i, x := range p {
		out[i] = fmt.Sprintf("line %d: %s", x.Line, x.Message)
	}
	return strings.Join(out, "\n")
}

// Tool is what the check has to know of something a rule can call.
type Tool struct {
	// Name is how a rule calls it: `name:version@default` for a built-in tool.
	Name string
	// Input is the type of its arguments. A field that may be missing need not be given.
	Input *jq.Type
	// Output gives the type of the result from the types of the arguments given.
	Output func(with map[string]*jq.Type) *jq.Type
	// Repeatable is set when calling it twice does no harm.
	Repeatable bool
}

// errorBase is where the types of error of the specification live.
const errorBase = "https://open-workflow-specification.org/spec/1.0.0/errors/"

// Error is a failed step, as a `catch` sees it.
type Error struct {
	Type     string `json:"type"`
	Status   int    `json:"status"`
	Title    string `json:"title"`
	Detail   string `json:"detail,omitempty"`
	Instance string `json:"instance,omitempty"`
	// Unsure is set when nobody knows whether the call was carried out, as after a lost connection.
	Unsure bool `json:"unsure,omitempty"`
	// Later is set when the call was not carried out and the same call may work later.
	Later bool `json:"later,omitempty"`
}

// Error says what failed.
func (e *Error) Error() string {
	if e.Detail == "" {
		return e.Title
	}
	return e.Title + ": " + e.Detail
}

// Fault makes an error of one of the types of the specification.
func Fault(kind string, status int, title, detail string) *Error {
	return &Error{Type: errorBase + kind, Status: status, Title: title, Detail: detail}
}

// expressionFault is the error of an expression that could not be worked out.
func expressionFault(err error) *Error {
	return Fault("expression", 400, "An expression could not be worked out", err.Error())
}

// Clock gives the time.
type Clock func() time.Time
