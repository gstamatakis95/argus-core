// Package flow reads, checks and runs rules written as Open Workflow files (https://open-workflow-specification.org,
// dsl 1.1.0). A rule says which change it waits for and which steps follow. Argus runs a strict part of the
// specification itself: the steps do, call, wait, set, switch and try. Everything else is refused when the rule is
// saved, with the line it stands on, so a rule never does less than it says.
//
// The package knows no database, queue or network. A step that reaches outside goes through Host, and what a run has
// already done is kept in a Journal, so a run that was cut short goes on from the step it was at.
package flow

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v3"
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
	expr   *Expr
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
	Input *Type
	// Output gives the type of the result from the types of the arguments given.
	Output func(with map[string]*Type) *Type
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

// Whether a value fits what a tool asks for, on types while a rule is checked and on JSON Schema for what a tool of
// another server says of itself.

// keysOf are the names of the fields of a type.
func keysOf(m map[string]*Type) iter.Seq[string] {
	return maps.Keys(m)
}

// accepts tells why a value of one type cannot be given where another is wanted, or nothing when it can.
func accepts(want, got *Type) error {
	if want.Kind == Any || got.Kind == Any {
		return nil
	}
	if (got.Maybe || got.Kind == Null) && !want.Maybe {
		return errors.New("may be missing, say what to use then with (value // other)")
	}
	if got.Kind == Null {
		return nil
	}
	if want.Kind != got.Kind {
		return fmt.Errorf("has to be %s, this is %s", want.Kind, got.Kind)
	}
	switch want.Kind {
	case String:
		return acceptsWords(want.Words, got.Words)
	case Array:
		if want.Item != nil && got.Item != nil {
			return accepts(want.Item, got.Item)
		}
	case Object:
		return acceptsFields(want, got)
	}
	return nil
}

// acceptsWords compares the words two texts can be. A text that can be anything passes.
func acceptsWords(want, got []string) error {
	for _, w := range got {
		if len(want) > 0 && !slices.Contains(want, w) {
			return fmt.Errorf("cannot be %q, it is one of %s", w, strings.Join(want, ", "))
		}
	}
	return nil
}

// acceptsFields compares two objects.
func acceptsFields(want, got *Type) error {
	for _, k := range slices.Sorted(maps.Keys(want.Fields)) {
		t, ok := got.Fields[k]
		if !ok {
			if want.Fields[k].Maybe || want.Fields[k].Kind == Any || got.Open {
				continue
			}
			return fmt.Errorf("needs %s", k)
		}
		if err := accepts(want.Fields[k], t); err != nil {
			return fmt.Errorf("%s %w", k, err)
		}
	}
	return nil
}

// FromSchema reads what a JSON Schema says of a value. What it does not understand passes every check.
func FromSchema(s map[string]any) *Type {
	kinds := map[string]Kind{"string": String, "number": Number, "integer": Number, "boolean": Bool,
		"array": Array, "object": Object, "null": Null}
	name, _ := s["type"].(string)
	kind, ok := kinds[name]
	if !ok {
		return AnyType
	}
	out := &Type{Kind: kind}
	if words, ok := s["enum"].([]any); ok && kind == String {
		for _, w := range words {
			if t, ok := w.(string); ok {
				out.Words = append(out.Words, t)
			}
		}
	}
	if items, ok := s["items"].(map[string]any); ok && kind == Array {
		out.Item = FromSchema(items)
	}
	if kind == Object {
		objectSchema(s, out)
	}
	return out
}

// objectSchema reads the fields of an object.
func objectSchema(s map[string]any, out *Type) {
	out.Fields = map[string]*Type{}
	out.Open = s["additionalProperties"] != false
	required, _ := s["required"].([]any)
	props, _ := s["properties"].(map[string]any)
	for k, v := range props {
		p, _ := v.(map[string]any)
		t := FromSchema(p)
		if !slices.Contains(required, any(k)) {
			t = t.Optional()
		}
		out.Fields[k] = t
	}
}

// Fits tells why a value cannot be given where a type is wanted, or nothing when it can. It is the check of the real
// arguments, right before a call.
func Fits(want *Type, v any) error {
	return accepts(want, typeOf(v))
}

// typeOf is the type of a JSON value.
func typeOf(v any) *Type {
	switch x := v.(type) {
	case map[string]any:
		out := Record(make(map[string]*Type, len(x)))
		for k, y := range x {
			out.Fields[k] = typeOf(y)
		}
		return out
	case []any:
		out := &Type{Kind: Array, Least: len(x)}
		for _, y := range x {
			out.Item = Union(out.Item, typeOf(y))
		}
		return out
	}
	return literal(v)
}

// The check of a rule against the ontology and the tools. It follows the rule step by step and works out what each
// step is given, so an expression is checked with the values it will really see.

// World is what a rule is checked against.
type World struct {
	Vocabulary Vocabulary
	Tools      []Tool
}

// state is what is known at a point of the rule: the input of the next step and the context.
type state struct {
	in, context *Type
}

// join is what is known when two ways meet.
func (s *state) join(o *state) *state {
	if s == nil {
		return o
	}
	if o == nil {
		return s
	}
	return &state{in: Union(s.in, o.in), context: Union(s.context, o.context)}
}

// same tells whether two states say the same.
func (s *state) same(o *state) bool {
	if s == nil || o == nil {
		return s == o
	}
	return s.in.Equal(o.in) && s.context.Equal(o.context)
}

// check is the check of one rule for one of its filters.
type check struct {
	r     *reader
	w     World
	event *Type
	// quiet is above zero while a list is gone through to find out what its steps are given.
	quiet  int
	errors map[string]*Type
}

// Check reads a rule and checks it against the ontology and the tools. The rule it returns is ready to run.
func Check(src string, w World) (*Rule, error) {
	rule, file, err := parse(src)
	if err != nil {
		return nil, err
	}
	r := &reader{}
	for _, f := range rule.On {
		event, field, err := changeType(w.Vocabulary, f)
		if err != nil {
			r.fail(f.lines[field], "/schedule/on/"+field, "%v", err)
			continue
		}
		c := &check{r: r, w: w, event: event, errors: map[string]*Type{}}
		if f.When != nil {
			c.expr(f.When, "/schedule/on", event, Vars{})
		}
		events := &Type{Kind: Array, Item: event, Least: 1}
		in := events
		if rule.From != nil {
			in = c.value(rule.From, "/input/from", events, Vars{})
		}
		c.list(rule.Do, &state{in: in, context: Record(map[string]*Type{})})
	}
	if err := r.err(); err != nil {
		return nil, err
	}
	if err := conforms(file); err != nil {
		return nil, Problems{{Line: 1, Message: "this is not a valid Open Workflow file: " + err.Error()}}
	}
	return rule, nil
}

// fail records a mistake, unless the list is only gone through to find out types.
func (c *check) fail(line int, path, format string, a ...any) {
	if c.quiet == 0 {
		c.r.fail(line, path, format, a...)
	}
}

// expr checks an expression and keeps it ready to run.
func (c *check) expr(v *Value, path string, in *Type, vars Vars) *Type {
	e, err := Compile(v.src, in, vars)
	if err != nil {
		c.fail(v.line, path, "%v", err)
		return AnyType
	}
	v.expr = e
	return e.Type()
}

// value checks a value with the expressions in it.
func (c *check) value(v *Value, path string, in *Type, vars Vars) *Type {
	switch {
	case v == nil:
		return NullType
	case v.src != "":
		return c.expr(v, path, in, vars)
	case v.fields != nil:
		out := Record(map[string]*Type{})
		for _, k := range v.keys {
			out.Fields[k] = c.value(v.fields[k], path+"/"+k, in, vars)
		}
		return out
	case v.list != nil:
		out := &Type{Kind: Array, Least: len(v.list)}
		for _, x := range v.list {
			out.Item = Union(out.Item, c.value(x, path, in, vars))
		}
		return out
	}
	return literal(v.lit)
}

// literal is the type of a plain value.
func literal(v any) *Type {
	switch x := v.(type) {
	case nil:
		return NullType
	case bool:
		return BoolType
	case string:
		return OneOf(x)
	}
	return NumberType
}

// vars are the variables an expression can use at a point of the rule.
func (c *check) vars(s *state) Vars {
	out := Vars{"$context": s.context, "$workflow": Record(map[string]*Type{"id": StringType,
		"input":     {Kind: Array, Item: c.event, Least: 1},
		"startedAt": Record(map[string]*Type{"iso8601": StringType})})}
	for name, t := range c.errors {
		out["$"+name] = t
	}
	return out
}

// with adds a variable.
func with(vars Vars, name string, t *Type) Vars {
	out := Vars{name: t}
	maps.Copy(out, vars)
	return out
}

// maxPasses is how often a list is gone through before its loops are given up on.
const maxPasses = 8

// flowOf is what a list of steps leads to: what follows it, and what each of its steps is given.
type flowOf struct {
	given []*state
	after *state
}

// list checks a list of steps and gives what is known after it. A step can be reached from several places, so the
// list is gone through until nothing new is learnt, and then once more to report the mistakes.
func (c *check) list(steps []*Step, s *state) *state {
	f := &flowOf{given: make([]*state, len(steps))}
	f.given[0] = s
	c.quiet++
	for pass := range maxPasses + 1 {
		before := slices.Clone(f.given)
		c.pass(steps, f)
		if slices.EqualFunc(before, f.given, (*state).same) {
			break
		}
		if pass == maxPasses-1 {
			f.widen()
		}
	}
	c.quiet--
	f.after = nil
	c.pass(steps, f)
	for i, st := range steps {
		if f.given[i] == nil {
			c.fail(st.line, st.Path, "the step %q is never reached", st.Name)
		}
	}
	return f.after
}

// widen gives up on what is known of the steps of a loop.
func (f *flowOf) widen() {
	for i, g := range f.given {
		if g != nil {
			f.given[i] = &state{in: AnyType, context: AnyType}
		}
	}
}

// pass goes through a list once.
func (c *check) pass(steps []*Step, f *flowOf) {
	for i, st := range steps {
		if f.given[i] != nil {
			c.step(steps, i, f, st)
		}
	}
}

// goes sends what is known after a step to where the rule goes next.
func (f *flowOf) goes(steps []*Step, i int, then string, s *state) {
	switch then {
	case thenEnd:
		return
	case thenExit:
		f.after = f.after.join(s)
		return
	case "", thenContinue:
		i++
	default:
		i = slices.IndexFunc(steps, func(x *Step) bool { return x.Name == then })
	}
	if i == len(steps) {
		f.after = f.after.join(s)
		return
	}
	f.given[i] = f.given[i].join(s)
}

// step checks one step and passes on what is known after it.
func (c *check) step(steps []*Step, i int, f *flowOf, st *Step) {
	s := f.given[i]
	vars := c.vars(s)
	if st.If != nil {
		c.expr(st.If, st.Path+"/if", s.in, vars)
		f.goes(steps, i, "", s)
	}
	in := s.in
	if st.In != nil {
		in = c.value(st.In, st.Path+"/input", s.in, vars)
	}
	vars = with(vars, "$input", in)
	if st.Switch != nil {
		c.cases(steps, i, f, st, &state{in: in, context: s.context}, vars)
		return
	}
	if st.Try != nil {
		c.try(steps, i, f, st, &state{in: in, context: s.context})
		return
	}
	if out := c.work(st, &state{in: in, context: s.context}, vars); out != nil {
		f.goes(steps, i, st.Then, c.after(st, in, out))
	}
}

// after is what is known once the output and the context of a step are formed.
func (c *check) after(st *Step, in *Type, s *state) *state {
	vars := with(c.vars(s), "$input", in)
	out := s.in
	if st.Out != nil {
		out = c.value(st.Out, st.Path+"/output", s.in, vars)
	}
	next := &state{in: out, context: s.context}
	if st.Export != nil {
		next.context = c.value(st.Export, st.Path+"/export", out, with(vars, "$output", out))
	}
	return next
}

// work checks what a step does. It gives nothing when the rule never comes back from it.
func (c *check) work(st *Step, s *state, vars Vars) *state {
	switch {
	case st.Wait != nil:
		c.wait(st.Wait, st.Path+"/wait", s.in, vars)
		return s
	case st.Set != nil:
		return &state{in: c.value(st.Set, st.Path+"/set", s.in, vars), context: s.context}
	case st.Do != nil:
		return c.list(st.Do, s)
	}
	return &state{in: c.call(st, s.in, vars), context: s.context}
}

// wait checks how long a step waits.
func (c *check) wait(v *Value, path string, in *Type, vars Vars) {
	t := c.value(v, path, in, vars)
	if v.src != "" {
		if t.Kind != String && t.Kind != Any || t.Maybe {
			c.fail(v.line, path, "a wait needs a duration such as \"PT5M\", this gives %s", t)
		}
		return
	}
	lit, err := v.resolve(func(*Expr) (any, error) {
		return nil, errors.New("write the whole wait as one expression that gives a duration such as \"PT5M\"")
	})
	if err == nil {
		_, err = spanOf(lit)
	}
	if err != nil {
		c.fail(v.line, path, "%v", err)
	}
}

// cases checks the ways out of a switch.
func (c *check) cases(steps []*Step, i int, f *flowOf, st *Step, s *state, vars Vars) {
	next := c.after(st, s.in, s)
	open := true
	for _, x := range st.Switch {
		if x.When != nil {
			c.expr(x.When, st.Path+"/switch", s.in, vars)
		} else {
			open = false
		}
		f.goes(steps, i, x.Then, next)
	}
	if open {
		f.goes(steps, i, st.Then, next)
	}
}

// errorType is the type of an error in a catch.
var errorType = Record(map[string]*Type{"type": StringType, "status": NumberType, "title": StringType,
	"detail": StringType, "instance": StringType})

// try checks steps that may fail, and what follows then.
func (c *check) try(steps []*Step, i int, f *flowOf, st *Step, s *state) {
	if out := c.list(st.Try.Do, s); out != nil {
		f.goes(steps, i, st.Then, c.after(st, s.in, out))
	}
	t := st.Try
	was, shadows := c.errors[t.As]
	c.errors[t.As] = errorType
	failed := &state{in: s.in, context: Union(s.context, c.exported(t.Do, s.context))}
	vars := c.vars(failed)
	for _, v := range []*Value{t.When, t.Except} {
		if v != nil {
			c.expr(v, st.Path+"/catch", s.in, vars)
		}
	}
	if t.Retry != nil && t.Retry.Delay != nil {
		c.wait(t.Retry.Delay, st.Path+"/catch/retry", s.in, vars)
	}
	out := failed
	if t.Catch != nil {
		out = c.list(t.Catch, failed)
	}
	delete(c.errors, t.As)
	if shadows {
		c.errors[t.As] = was
	}
	then := t.Then
	if then == "" {
		then = st.Then
	}
	if out != nil {
		f.goes(steps, i, then, c.after(st, s.in, out))
	}
}

// exported is what the context can be when a list of steps is left half way.
func (c *check) exported(steps []*Step, context *Type) *Type {
	out := context
	eachStep(steps, func(s *Step) {
		if s.Export != nil {
			out = AnyType
		}
	})
	return out
}

// call checks the call of a tool and gives the type of its result.
func (c *check) call(st *Step, in *Type, vars Vars) *Type {
	i := slices.IndexFunc(c.w.Tools, func(t Tool) bool { return t.Name == st.Call.Tool })
	if i < 0 {
		names := make([]string, len(c.w.Tools))
		for j, t := range c.w.Tools {
			names[j] = t.Name
		}
		if j := slices.IndexFunc(names, func(n string) bool { return strings.HasPrefix(n, st.Call.Tool+":") }); j >= 0 {
			c.fail(st.line, st.Path, "a tool is called with its version, write %s", names[j])
		} else {
			c.fail(st.line, st.Path, "%v", unknown("tool", st.Call.Tool, names))
		}
		return AnyType
	}
	t := c.w.Tools[i]
	given := map[string]*Type{}
	if w := st.Call.With; w != nil {
		for _, k := range w.keys {
			given[k] = c.value(w.fields[k], st.Path+"/with/"+k, in, vars)
			want, ok := t.Input.Field(k)
			if !ok {
				names := slices.Sorted(keysOf(t.Input.Fields))
				c.fail(w.fields[k].line, st.Path, "%s: %v", t.Name, unknown("argument", k, names))
			} else if err := accepts(want, given[k]); err != nil {
				c.fail(w.fields[k].line, st.Path, "%s: %s %v", t.Name, k, err)
			}
		}
	}
	for _, k := range slices.Sorted(keysOf(t.Input.Fields)) {
		if _, ok := given[k]; !ok && !t.Input.Fields[k].Maybe && t.Input.Fields[k].Kind != Any {
			c.fail(st.line, st.Path, "%s needs %s", t.Name, k)
		}
	}
	if t.Output == nil {
		return AnyType
	}
	return t.Output(given)
}

// Durations: ISO 8601 texts such as P7D or PT5M, and the object form with days, hours, minutes and seconds.

// iso is the form of a duration. Only seconds may have a fraction.
var iso = regexp.MustCompile(`^P(?:(\d+)Y)?(?:(\d+)M)?(?:(\d+)W)?(?:(\d+)D)?` +
	`(T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)

// span is a duration. Years and months have no fixed length, so they are kept apart.
type span struct {
	years, months, days int
	rest                time.Duration
}

// maxDays is the longest duration, 100 years. A longer one overflows, or ends in a year that JSON cannot hold.
const maxDays = 36525

// after is the moment a duration after another.
func (d span) after(t time.Time) time.Time {
	return t.AddDate(d.years, d.months, d.days).Add(d.rest)
}

// checkLength refuses a duration that is too long. The numbers may be larger than a whole number can hold.
func checkLength(v any, days, milliseconds float64) error {
	if days+milliseconds/(24*60*60*1000) > maxDays {
		return fmt.Errorf("%v is too long, 100 years is the most", v)
	}
	return nil
}

// parseSpan reads a duration.
func parseSpan(s string) (span, error) {
	m := iso.FindStringSubmatch(s)
	if m == nil || s == "P" || s[len(s)-1] == 'T' {
		return span{}, fmt.Errorf("%q is not a duration, write for example PT5M for 5 minutes or P7D for 7 days", s)
	}
	var n [9]float64
	for i, x := range m[1:] {
		if x == "" || i == 4 {
			continue
		}
		v, err := strconv.ParseFloat(x, 64)
		if err != nil {
			return span{}, fmt.Errorf("%q is too long", s)
		}
		n[i] = v
	}
	days, seconds := 7*n[2]+n[3], n[5]*3600+n[6]*60+n[7]
	if err := checkLength(s, n[0]*365.25+n[1]*30.4375+days, seconds*1000); err != nil {
		return span{}, err
	}
	return span{years: int(n[0]), months: int(n[1]), days: int(days),
		rest: time.Duration(seconds * float64(time.Second))}, nil
}

// spanOf reads a duration in either form.
func spanOf(v any) (span, error) {
	switch x := v.(type) {
	case string:
		return parseSpan(x)
	case map[string]any:
		return spanParts(x)
	}
	return span{}, fmt.Errorf("%v is not a duration", v)
}

// spanParts reads the object form.
func spanParts(m map[string]any) (span, error) {
	units := map[string]time.Duration{"hours": time.Hour, "minutes": time.Minute, "seconds": time.Second,
		"milliseconds": time.Millisecond}
	var days, rest float64
	for k, v := range m {
		n, ok := number(v)
		if !ok || n < 0 || n != math.Trunc(n) {
			return span{}, fmt.Errorf("%s needs a whole number", k)
		}
		unit, known := units[k]
		switch {
		case k == "days":
			days = n
		case known:
			rest += n * float64(unit.Milliseconds())
		default:
			return span{}, fmt.Errorf("there is no %s in a duration, use days, hours, minutes, seconds or milliseconds",
				k)
		}
	}
	if err := checkLength(m, days, rest); err != nil {
		return span{}, err
	}
	return span{days: int(days), rest: time.Duration(rest) * time.Millisecond}, nil
}

// number reads a JSON number.
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// The change a rule starts from, as the rule sees it: its kinds, its form and its types. A change is a CloudEvent
// with class and property as extra attributes, and the data described here.

// The kinds of change.
const (
	Added       = "argus.fact.added"
	Replaced    = "argus.fact.replaced"
	Ended       = "argus.fact.ended"
	Disputed    = "argus.fact.disputed"
	Corrected   = "argus.fact.corrected"
	Withdrawn   = "argus.fact.withdrawn"
	EntityAdded = "argus.entity.added"
)

// Kinds lists the kinds of change.
var Kinds = []string{Added, Replaced, Ended, Disputed, Corrected, Withdrawn, EntityAdded}

// sides tells which of before and after a kind of change has.
var sides = map[string][2]bool{Added: {false, true}, Replaced: {true, true}, Ended: {true, false},
	Disputed: {true, true}, Corrected: {true, true}, Withdrawn: {true, false}}

// The kinds of value a property can have.
const (
	ThingValue  = "thing"
	TextValue   = "text"
	WordValue   = "word"
	NumberValue = "number"
	BoolValue   = "bool"
	TimeValue   = "time"
	MoneyValue  = "money"
)

// Property is what the check has to know of a property of the ontology.
type Property struct {
	ID string `json:"id"`
	// Domain is the class whose things have the property, and Range the class it leads to.
	Domain string   `json:"domain"`
	Range  string   `json:"range"`
	Value  string   `json:"value"`
	Words  []string `json:"words"`
	// Many is set when a thing can have several values at once.
	Many bool `json:"many"`
}

// Vocabulary is what the check has to know of the ontology.
type Vocabulary interface {
	Classes() []string
	Properties() []Property
	// Under lists a class and the classes below it.
	Under(class string) []string
	// Above lists a class and the classes above it.
	Above(class string) []string
}

// pattern reads a pattern that has to fit a whole name.
func pattern(p string) (*regexp.Regexp, error) {
	return regexp.Compile("^(?:" + p + ")$")
}

// plainName tells whether a pattern is just a name.
func plainName(p string) bool {
	return p == regexp.QuoteMeta(p) || !strings.ContainsAny(p, `\|()[]{}*+?^$`)
}

// fits lists the names a pattern fits.
func fits(p string, names []string) []string {
	if slices.Contains(names, p) {
		return []string{p}
	}
	re, err := pattern(p)
	if err != nil {
		return nil
	}
	var out []string
	for _, n := range names {
		if re.MatchString(n) {
			out = append(out, n)
		}
	}
	return out
}

// thingType is the type of an entity as it appears in a change.
func thingType(v Vocabulary, class string) *Type {
	return Record(map[string]*Type{
		"id": {Kind: String, Of: class}, "name": StringType, "class": OneOf(v.Classes()...),
		"classes": List(OneOf(v.Classes()...)),
	})
}

// valueType is the type of one value of a property.
func valueType(v Vocabulary, p Property) *Type {
	switch p.Value {
	case ThingValue:
		return thingType(v, p.Range)
	case WordValue:
		if len(p.Words) > 0 {
			return OneOf(p.Words...)
		}
	case NumberValue:
		return NumberType
	case BoolValue:
		return BoolType
	case MoneyValue:
		return Record(map[string]*Type{"amount": NumberType, "currency": StringType.Optional()})
	}
	return StringType
}

// factType is the type of one side of a change of a fact.
func factType(value *Type) *Type {
	return Record(map[string]*Type{"id": StringType, "value": value, "from": StringType.Optional(),
		"until": StringType.Optional()})
}

// FactsType is the type of the facts of a thing: a field per property, a list where there can be several.
func FactsType(v Vocabulary, class string) *Type {
	out := Record(map[string]*Type{})
	if class == "" {
		return AnyType
	}
	family := append(v.Under(class), v.Above(class)...)
	for _, p := range v.Properties() {
		if !slices.Contains(family, p.Domain) {
			continue
		}
		t := valueType(v, p)
		if p.Many {
			out.Fields[p.ID] = List(t)
		} else {
			out.Fields[p.ID] = t.Optional()
		}
	}
	return out
}

// ThingsType is the type of a list of things.
func ThingsType(v Vocabulary) *Type {
	return List(thingType(v, ""))
}

// changeType is the type of the changes a filter lets through. It reports names the ontology does not have,
// with the field they are in.
func changeType(v Vocabulary, f *Filter) (*Type, string, error) {
	kinds := fits(f.Type, Kinds)
	if len(kinds) == 0 {
		return nil, "type", unknown("kind of change", f.Type, Kinds)
	}
	classes := []string{""}
	if f.Class != "" {
		if classes = fits(f.Class, v.Classes()); len(classes) == 0 {
			return nil, "class", unknown("class", f.Class, v.Classes())
		}
	}
	props, err := filterProperties(v, f, classes)
	if err != nil {
		return nil, "property", err
	}
	var out *Type
	for _, k := range kinds {
		if k == EntityAdded {
			if f.Property != "" {
				return nil, "property", fmt.Errorf("%s has no property", k)
			}
			out = Union(out, headType(v, classes))
			continue
		}
		out = Union(out, factChange(v, k, classes, props))
	}
	return out, "", nil
}

// unknown says that a name does not exist, with the closest one.
func unknown(what, name string, names []string) error {
	if near := Nearest(name, names); near != "" {
		return fmt.Errorf("there is no %s %q, did you mean %q?", what, name, near)
	}
	return fmt.Errorf("there is no %s %q", what, name)
}

// filterProperties lists the properties a filter fits, of the classes it fits.
func filterProperties(v Vocabulary, f *Filter, classes []string) ([]Property, error) {
	all := v.Properties()
	names := make([]string, len(all))
	for i, p := range all {
		names[i] = p.ID
	}
	if f.Property != "" {
		found := fits(f.Property, names)
		if len(found) == 0 {
			return nil, unknown("property", f.Property, names)
		}
		names = found
	}
	var out []Property
	for _, p := range all {
		if slices.Contains(names, p.ID) && onClass(v, p, classes) {
			out = append(out, p)
		}
	}
	if len(out) == 0 && f.Property != "" {
		return nil, fmt.Errorf("a %s has no property %s", f.Class, f.Property)
	}
	return out, nil
}

// onClass tells whether things of one of the classes can have a property.
func onClass(v Vocabulary, p Property, classes []string) bool {
	return slices.ContainsFunc(classes, func(c string) bool {
		return c == "" || slices.Contains(v.Above(c), p.Domain) || slices.Contains(v.Under(c), p.Domain)
	})
}

// headType is the type of what every change has.
func headType(v Vocabulary, classes []string) *Type {
	class := ""
	if len(classes) == 1 {
		class = classes[0]
	}
	return Record(map[string]*Type{"id": StringType, "kind": OneOf(Kinds...), "at": StringType,
		"subject": thingType(v, class)})
}

// factChange is the type of a change of a fact.
func factChange(v Vocabulary, kind string, classes []string, props []Property) *Type {
	out := headType(v, classes)
	var value *Type
	names := make([]string, len(props))
	for i, p := range props {
		value = Union(value, valueType(v, p))
		names[i] = p.ID
	}
	if value == nil {
		value = AnyType
	}
	out.Fields["property"] = OneOf(names...)
	for i, side := range []string{"before", "after"} {
		out.Fields[side] = NullType
		if sides[kind][i] {
			out.Fields[side] = factType(value)
		}
	}
	return out
}

// A rule as a form: one change, and a list of waits and calls. A form can be written as a file, and a file can be read
// back as a form as long as it says nothing that the form cannot show. Screens use it, so that people who do not want
// to write YAML never have to, and the file stays the only thing that is kept.

// Form is a rule as a screen shows it. Namespace and Version are carried along, a form does not show them.
type Form struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Title     string `json:"title"`
	Summary   string `json:"summary"`
	// Kinds are the kinds of change that start the rule.
	Kinds    []string `json:"kinds"`
	Class    string   `json:"class"`
	Property string   `json:"property"`
	// When is a condition on the change, a jq expression without its ${ }.
	When  string     `json:"when"`
	Steps []FormStep `json:"steps"`
}

// FormStep is a wait or a call. If is a condition without its ${ }, and Keep the name under which later steps find the
// answer of the call. With holds plain values, and texts that may be expressions in their ${ }.
type FormStep struct {
	Name string         `json:"name"`
	Wait string         `json:"wait"`
	Tool string         `json:"tool"`
	If   string         `json:"if"`
	Keep string         `json:"keep"`
	With map[string]any `json:"with"`
}

// first is the input of every rule a form writes: the change itself, not the list of one that the specification gives.
const first = "${ .[0] }"

// keeps finds the name under which a step keeps its answer.
var keeps = regexp.MustCompile(`^\$input \+ \{ (\w+): \. \}$`)

// pair is one field of an object, in the order it is to be written.
type pair struct {
	key string
	val any
}

// object makes a YAML object of the fields that have a value.
func object(ps ...pair) (*yaml.Node, error) {
	out := &yaml.Node{Kind: yaml.MappingNode}
	for _, p := range ps {
		if p.val == nil || p.val == "" {
			continue
		}
		v, ok := p.val.(*yaml.Node)
		if !ok {
			v = &yaml.Node{}
			if err := v.Encode(p.val); err != nil {
				return nil, err
			}
		}
		out.Content = append(out.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: p.key}, v)
	}
	return out, nil
}

// nested makes objects inside each other, the outermost key first. The keys are nodes, since the encoder would put the
// word on in quotes.
func nested(v any, keys ...string) any {
	for _, k := range slices.Backward(keys) {
		out, err := object(pair{k, v})
		if err != nil {
			return v
		}
		v = out
	}
	return v
}

// wrap writes an expression in its ${ }.
func wrap(src string) string {
	if strings.TrimSpace(src) == "" {
		return ""
	}
	return "${ " + strings.TrimSpace(src) + " }"
}

// or gives a text, or another when it is empty.
func or(s, other string) string {
	if strings.TrimSpace(s) == "" {
		return other
	}
	return s
}

// WriteForm writes a form as a file. What it writes may still have mistakes, Check finds them.
func WriteForm(f Form) (string, error) {
	doc, err := object(pair{"dsl", dsl}, pair{"namespace", or(f.Namespace, "default")}, pair{"name", f.Name},
		pair{"version", or(f.Version, "1.0.0")}, pair{"title", f.Title}, pair{"summary", f.Summary})
	if err != nil {
		return "", err
	}
	change, err := object(pair{"type", typesOf(f.Kinds)}, pair{"class", f.Class}, pair{"property", f.Property},
		pair{"data", wrap(f.When)})
	if err != nil {
		return "", err
	}
	steps := &yaml.Node{Kind: yaml.SequenceNode}
	for _, s := range f.Steps {
		body, err := s.write()
		if err != nil {
			return "", err
		}
		steps.Content = append(steps.Content, &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Value: s.Name}, body}})
	}
	all, err := object(pair{"document", doc}, pair{"schedule", nested(change, "on", "one", "with")},
		pair{"input", nested(first, "from")}, pair{"do", steps})
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	err = enc.Encode(all)
	return out.String(), err
}

// write writes what a step does.
func (s FormStep) write() (*yaml.Node, error) {
	if s.Tool == "" {
		return object(pair{"if", wrap(s.If)}, pair{"wait", or(s.Wait, "PT0S")})
	}
	call, with := s.Tool, any(s.With)
	if len(s.With) == 0 {
		with = nil
	}
	if at, tool, ok := remoteParts(s.Tool); ok {
		args := s.With
		if args == nil {
			args = map[string]any{}
		}
		call, with = "mcp", map[string]any{"method": "tools/call",
			"parameters": map[string]any{"name": tool, "arguments": args},
			"transport":  nested(at, "http", "endpoint")}
	}
	var keep any
	if s.Keep != "" {
		keep = nested("${ $input + { "+s.Keep+": . } }", "as")
	}
	return object(pair{"if", wrap(s.If)}, pair{"call", call}, pair{"with", with}, pair{"output", keep})
}

// remoteParts takes the name of a tool of an MCP server apart.
func remoteParts(name string) (endpoint, tool string, ok bool) {
	p := strings.SplitN(name, " ", 3)
	if len(p) != 3 || p[0] != "mcp" {
		return "", "", false
	}
	return p[1], p[2], true
}

// typesOf writes kinds of change as one pattern, in the order of Kinds.
func typesOf(kinds []string) string {
	kinds = slices.DeleteFunc(slices.Clone(Kinds), func(k string) bool { return !slices.Contains(kinds, k) })
	if len(kinds) < 2 {
		return strings.Join(kinds, "")
	}
	head := "argus.fact."
	for _, k := range kinds {
		if !strings.HasPrefix(k, head) {
			head = "argus."
		}
	}
	for i := range kinds {
		kinds[i] = strings.TrimPrefix(kinds[i], head)
	}
	return head + "(" + strings.Join(kinds, "|") + ")"
}

// kindsOf lists the kinds of change that fit a pattern.
func kindsOf(form string) []string {
	p, err := pattern(form)
	if err != nil {
		return []string{}
	}
	return slices.DeleteFunc(slices.Clone(Kinds), func(k string) bool { return !p.MatchString(k) })
}

// ReadForm reads a file as a form. It gives nil for a file with mistakes in its structure, and for one that says more
// than a form can show: writing the form again would lose something.
func ReadForm(src string) *Form {
	rule, file, err := parse(src)
	if err != nil || len(rule.On) != 1 || commented(file) {
		return nil
	}
	on := rule.On[0]
	out := &Form{Namespace: rule.Namespace, Name: rule.Name, Version: rule.Version, Title: rule.Title,
		Summary: rule.Summary, Kinds: kindsOf(on.Type), Class: on.Class, Property: on.Property, When: on.When.code(),
		Steps: []FormStep{}}
	for _, s := range rule.Do {
		step, ok := s.form()
		if !ok {
			return nil
		}
		out.Steps = append(out.Steps, step)
	}
	again, err := WriteForm(*out)
	if err != nil || !same(src, again) {
		return nil
	}
	return out
}

// code is the source of an expression, empty when there is none.
func (v *Value) code() string {
	if v == nil {
		return ""
	}
	return v.src
}

// form reads a step as a line of a form.
func (s *Step) form() (FormStep, bool) {
	out := FormStep{Name: s.Name, If: s.If.code(), With: map[string]any{}}
	if s.Out != nil {
		m := keeps.FindStringSubmatch(s.Out.src)
		if m == nil {
			return out, false
		}
		out.Keep = m[1]
	}
	switch {
	case s.Wait != nil:
		text, ok := s.Wait.lit.(string)
		out.Wait = text
		return out, ok
	case s.Call == nil:
		return out, false
	}
	out.Tool = s.Call.Tool
	if s.Call.With == nil {
		return out, true
	}
	for k, v := range s.Call.With.fields {
		if v.fields != nil || v.list != nil {
			return out, false
		}
		out.With[k] = v.lit
	}
	return out, true
}

// commented tells whether a file has comments, which a form cannot keep.
func commented(n *yaml.Node) bool {
	return n.HeadComment+n.LineComment+n.FootComment != "" || slices.ContainsFunc(n.Content, commented)
}

// same tells whether two files say the same. The kinds of change are compared by what they stand for.
func same(a, b string) bool {
	var sides [2]any
	for i, src := range []string{a, b} {
		_, file, err := parse(src)
		if err != nil {
			return false
		}
		v, err := plain(file)
		if err != nil {
			return false
		}
		sides[i] = tidy(v, "")
	}
	return reflect.DeepEqual(sides[0], sides[1])
}

// tidy writes what can be written in several ways in one.
func tidy(v any, key string) any {
	switch x := v.(type) {
	case map[string]any:
		for k := range x {
			x[k] = tidy(x[k], k)
		}
	case []any:
		for i := range x {
			x[i] = tidy(x[i], "")
		}
	case string:
		if src, ok := Unwrap(x); ok {
			return wrap(src)
		}
		if key == "type" && strings.HasPrefix(x, "argus.") {
			return strings.Join(kindsOf(x), " ")
		}
	}
	return v
}

// The journal of a run: what each call gave and when each wait ends. A run is not kept in memory. It is run again from
// its start every time, and every call and wait that the journal already holds is answered from it, so a run goes on
// where it stopped, on any machine.

// Status says how far an entry of the journal is.
type Status string

// The states of an entry. A call that must not happen twice is written down as started before it is made. One that is
// still started when the run goes on may have happened, and only a person can tell.
const (
	Started Status = "started"
	Done    Status = "done"
	Failed  Status = "failed"
	Waiting Status = "waiting"
)

// Entry is what a run knows of one call or wait.
type Entry struct {
	// Key is the path of the step with the number of the visit.
	Key    string    `json:"key"`
	Tool   string    `json:"tool,omitempty"`
	Status Status    `json:"status"`
	With   any       `json:"with,omitempty"`
	Output any       `json:"output,omitempty"`
	Fault  *Error    `json:"fault,omitempty"`
	Until  time.Time `json:"until,omitzero"`
	At     time.Time `json:"at"`
}

// Journal keeps the entries of one run.
type Journal interface {
	Entries(ctx context.Context) ([]Entry, error)
	Put(ctx context.Context, e Entry) error
	Drop(ctx context.Context, key string) error
}

// MemJournal is a journal in memory.
type MemJournal struct {
	mu      sync.Mutex
	entries []Entry
}

var _ Journal = (*MemJournal)(nil)

// Entries lists the entries in the order they were first written.
func (m *MemJournal) Entries(context.Context) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Entry{}, m.entries...), nil
}

// Put writes an entry over the one with the same key.
func (m *MemJournal) Put(_ context.Context, e Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.entries {
		if m.entries[i].Key == e.Key {
			m.entries[i] = e
			return nil
		}
	}
	m.entries = append(m.entries, e)
	return nil
}

// Drop forgets an entry.
func (m *MemJournal) Drop(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.entries {
		if m.entries[i].Key == key {
			m.entries = append(m.entries[:i], m.entries[i+1:]...)
			return nil
		}
	}
	return nil
}

// Matching a change against the published rules. A set is made once per revision and is then only read, so matching
// takes no lock. Rules on one property are found by its name, so a change only meets the rules that may want it.

// patience is how long one condition may take while a change is being saved.
const patience = 50 * time.Millisecond

// Change is one change to match. Data gives what the rule sees of it, and is only asked for when a rule fits.
type Change struct {
	Kind     string
	Classes  []string
	Property string
	At       time.Time
	Data     func(ctx context.Context) (map[string]any, error)
}

// Hit is a rule that a change starts. Fault is set when its condition could not be worked out.
type Hit struct {
	Rule    string
	Version int
	Fault   string
}

// Set is a set of published rules.
type Set struct {
	byProperty map[string][]*matcher
	others     []*matcher
}

// matcher is one filter, ready to match.
type matcher struct {
	def                   Def
	kind, class, property *regexp.Regexp
	when                  *Expr
}

// NewSet makes a set of rules.
func NewSet(defs []Def) (*Set, error) {
	s := &Set{byProperty: map[string][]*matcher{}}
	for _, d := range defs {
		m := &matcher{def: d}
		var err error
		for _, x := range []struct {
			text string
			to   **regexp.Regexp
		}{{d.Type, &m.kind}, {d.Class, &m.class}, {d.Property, &m.property}} {
			if x.text == "" {
				continue
			}
			if *x.to, err = pattern(x.text); err != nil {
				return nil, fmt.Errorf("rule %s: %w", d.Rule, err)
			}
		}
		if d.When != "" {
			if m.when, err = Compile(d.When, AnyType, nil); err != nil {
				return nil, fmt.Errorf("rule %s: %w", d.Rule, err)
			}
		}
		if d.Property != "" && plainName(d.Property) {
			s.byProperty[d.Property] = append(s.byProperty[d.Property], m)
		} else {
			s.others = append(s.others, m)
		}
	}
	return s, nil
}

// Empty tells whether there is no rule in the set.
func (s *Set) Empty() bool {
	return s == nil || len(s.byProperty) == 0 && len(s.others) == 0
}

// Match lists the rules a change starts, each once.
func (s *Set) Match(ctx context.Context, c Change) ([]Hit, error) {
	if s == nil {
		return nil, nil
	}
	var hits []Hit
	var data map[string]any
	for _, m := range slices.Concat(s.byProperty[c.Property], s.others) {
		if !m.fits(c) || slices.ContainsFunc(hits, func(h Hit) bool { return h.Rule == m.def.Rule }) {
			continue
		}
		hit := Hit{Rule: m.def.Rule, Version: m.def.Version}
		if m.when != nil {
			if data == nil {
				var err error
				if data, err = c.Data(ctx); err != nil {
					return nil, err
				}
			}
			ok, err := m.holds(ctx, data, c.At)
			if err != nil {
				hit.Fault = err.Error()
			} else if !ok {
				continue
			}
		}
		hits = append(hits, hit)
	}
	return hits, nil
}

// fits tells whether a change is of the kind, class and property of the filter. A rule on a class also covers the
// classes below it.
func (m *matcher) fits(c Change) bool {
	return m.kind.MatchString(c.Kind) && (m.property == nil || m.property.MatchString(c.Property)) &&
		(m.class == nil || slices.ContainsFunc(c.Classes, m.class.MatchString))
}

// holds works out the condition of the filter.
func (m *matcher) holds(ctx context.Context, data map[string]any, at time.Time) (bool, error) {
	ctx, stop := context.WithTimeout(ctx, patience)
	defer stop()
	v, err := m.when.Run(ctx, data, nil, at)
	return True(v), err
}

// Reason says for one filter of a rule whether a change starts it, and when not, what did not fit.
type Reason struct {
	Rule    string
	Version int
	Starts  bool
	Why     string
}

// Explain says for every filter of the set whether a change starts it.
func (s *Set) Explain(ctx context.Context, c Change) ([]Reason, error) {
	var out []Reason
	data, err := c.Data(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range s.all() {
		r := Reason{Rule: m.def.Rule, Version: m.def.Version, Why: m.misfit(c)}
		if r.Why == "" && m.when != nil {
			ok, err := m.holds(ctx, data, c.At)
			if err != nil {
				r.Why = "The condition could not be worked out: " + err.Error()
			} else if !ok {
				r.Why = "The condition does not hold: " + m.def.When
			}
		}
		r.Starts = r.Why == ""
		out = append(out, r)
	}
	return out, nil
}

// all lists the filters by rule.
func (s *Set) all() []*matcher {
	if s == nil {
		return nil
	}
	out := slices.Clone(s.others)
	for _, ms := range s.byProperty {
		out = append(out, ms...)
	}
	slices.SortStableFunc(out, func(a, b *matcher) int { return strings.Compare(a.def.Rule, b.def.Rule) })
	return out
}

// misfit says which part of the filter a change does not fit, empty when it fits.
func (m *matcher) misfit(c Change) string {
	switch {
	case !m.kind.MatchString(c.Kind):
		return "It waits for " + m.def.Type + " and this is " + c.Kind + "."
	case m.property != nil && !m.property.MatchString(c.Property):
		return "It waits for the property " + m.def.Property + "."
	case m.class != nil && !slices.ContainsFunc(c.Classes, m.class.MatchString):
		return "It waits for the class " + m.def.Class + "."
	}
	return ""
}

// Reading a rule. The YAML is read into plain values that remember their line, and then taken apart field by field. A
// field that Argus does not run is a mistake, also when the specification knows it.

// reader collects the mistakes found while a rule is read.
type reader struct {
	problems Problems
	steps    int
}

// fail records a mistake.
func (r *reader) fail(line int, path, format string, a ...any) {
	r.problems = append(r.problems, Problem{Line: line, Path: path, Message: fmt.Sprintf(format, a...)})
}

// err returns the mistakes, in the order of the file.
func (r *reader) err() error {
	if len(r.problems) == 0 {
		return nil
	}
	slices.SortStableFunc(r.problems, func(a, b Problem) int { return a.Line - b.Line })
	return slices.CompactFunc(r.problems, func(a, b Problem) bool { return a == b })
}

// parse reads a rule and refuses what Argus does not run. It also gives the file, for the check against the schema.
func parse(src string) (*Rule, *yaml.Node, error) {
	if len(src) > maxSource {
		return nil, nil, Problems{{Line: 1, Message: "a rule can be 64 KB long at most"}}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		return nil, nil, Problems{{Line: yamlLine(err), Message: "this is not valid YAML: " + err.Error()}}
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, Problems{{Line: 1, Message: "a rule starts with document, schedule and do"}}
	}
	r := &reader{}
	rule := r.rule(node{doc.Content[0], ""})
	return rule, doc.Content[0], r.err()
}

// nameForm is what the name of a rule looks like.
var nameForm = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// Head reads only what a rule is called, so that a text with mistakes in the rest can be kept. A text without a usable
// name is refused.
func Head(src string) (*Rule, error) {
	rule, _, err := parse(src)
	if rule == nil {
		return nil, err
	}
	if !nameForm.MatchString(rule.Name) {
		return nil, Problems{{Line: 1, Path: "/document/name", Message: "give the rule a name in document, such as " +
			"name: owner-changed"}}
	}
	return rule, nil
}

// yamlLine finds the line in an error of the YAML reader.
func yamlLine(err error) int {
	n := 1
	if _, rest, ok := strings.Cut(err.Error(), "line "); ok {
		_, _ = fmt.Sscanf(rest, "%d", &n)
	}
	return n
}

// node is a place in the file.
type node struct {
	*yaml.Node
	path string
}

// text is the value of a plain text, a number or a truth value as it is written.
func (n node) text() string {
	return n.Value
}

// has tells whether there is anything at this place.
func (n node) has() bool {
	return n.Node != nil
}

// fields takes an object apart. Fields that are not in the list are mistakes.
func (r *reader) fields(n node, allowed ...string) map[string]node {
	out := map[string]node{}
	if !n.has() {
		return out
	}
	if n.Kind != yaml.MappingNode {
		r.fail(n.Line, n.path, "%s needs fields: %s", last(n.path), strings.Join(allowed, ", "))
		return out
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if v.Kind == yaml.AliasNode {
			r.fail(k.Line, n.path, "YAML aliases cannot be used in a rule")
			continue
		}
		if !slices.Contains(allowed, k.Value) {
			r.unknown(k, n.path, allowed)
			continue
		}
		out[k.Value] = node{v, n.path + "/" + k.Value}
	}
	return out
}

// notRun are the parts of the specification that Argus does not run, with what to do instead.
var notRun = map[string]string{
	"fork": "give each branch its own rule", "for": "use an expression over the list, such as map",
	"listen": "write a second rule for the second change", "emit": "call the webhook tool",
	"run": "call a tool instead", "raise": "use switch and end the rule", "timeout": "wait and look again instead",
	"every": "a rule starts from a change", "cron": "a rule starts from a change", "after": "use a wait step",
	"all": "wait for one change and read the rest from the graph", "until": "use one or any",
	"output": "a rule has no result of its own",
}

// unknown reports a field that is not known here.
func (r *reader) unknown(k *yaml.Node, path string, allowed []string) {
	hint, ok := notRun[k.Value]
	if k.Value == "secrets" {
		hint, ok = "keys are kept with the connection", true
	}
	if ok {
		r.fail(k.Line, path, "Argus does not run %q: %s", k.Value, hint)
		return
	}
	if near := Nearest(k.Value, allowed); near != "" {
		r.fail(k.Line, path, "there is no field %q here, did you mean %q?", k.Value, near)
		return
	}
	r.fail(k.Line, path, "there is no field %q here, the fields are %s", k.Value, strings.Join(allowed, ", "))
}

// last is the last part of a path.
func last(path string) string {
	return path[strings.LastIndex(path, "/")+1:]
}

// rule reads the whole file.
func (r *reader) rule(n node) *Rule {
	f := r.fields(n, "document", "evaluate", "schedule", "input", "do")
	out := &Rule{}
	r.document(f["document"], n, out)
	r.evaluate(f["evaluate"])
	if in := r.fields(f["input"], "from"); in["from"].has() {
		out.From = r.value(in["from"])
	}
	if s := f["schedule"]; s.has() {
		out.On = r.schedule(s)
	} else {
		r.fail(n.Line, "", "a rule needs schedule, which says what change starts it")
	}
	if d := f["do"]; d.has() {
		out.Do = r.list(d, 0)
	} else {
		r.fail(n.Line, "", "a rule needs do, the steps that follow the change")
	}
	return out
}

// document reads the head of the file.
func (r *reader) document(d, top node, out *Rule) {
	if !d.has() {
		r.fail(top.Line, "", "a rule needs document with dsl, namespace, name and version")
		return
	}
	f := r.fields(d, "dsl", "namespace", "name", "version", "title", "summary", "tags", "metadata")
	for _, k := range []string{"dsl", "namespace", "name", "version"} {
		if f[k].has() && f[k].text() != "" {
			continue
		}
		r.fail(d.Line, d.path, "document needs %s", k)
	}
	if v := f["dsl"]; v.has() && v.text() != dsl {
		r.fail(v.Line, v.path, "Argus reads version %s of the specification, this file is in %s", dsl, v.text())
	}
	read := func(k string) string {
		if f[k].has() {
			return f[k].text()
		}
		return ""
	}
	out.Namespace, out.Name, out.Version = read("namespace"), read("name"), read("version")
	out.Title, out.Summary = read("title"), read("summary")
}

// evaluate accepts the defaults of the specification and nothing else.
func (r *reader) evaluate(n node) {
	f := r.fields(n, "language", "mode")
	if v := f["language"]; v.has() && v.text() != "jq" {
		r.fail(v.Line, v.path, "expressions are written in jq")
	}
	if v := f["mode"]; v.has() && v.text() != "strict" {
		r.fail(v.Line, v.path, "expressions are written in ${ }, which is the mode strict")
	}
}

// schedule reads what starts the rule.
func (r *reader) schedule(n node) []*Filter {
	f := r.fields(n, "on", "read")
	if v := f["read"]; v.has() && v.text() != "data" {
		r.fail(v.Line, v.path, "a rule reads the data of the change, which is the default")
	}
	if !f["on"].has() {
		r.fail(n.Line, n.path, "schedule needs on, which says what change starts the rule")
		return nil
	}
	on := r.fields(f["on"], "one", "any")
	if one := on["one"]; one.has() {
		if on["any"].has() {
			r.fail(one.Line, one.path, "use either one or any")
		}
		return []*Filter{r.filter(one)}
	}
	var out []*Filter
	for _, x := range r.items(on["any"]) {
		out = append(out, r.filter(x))
	}
	if len(out) == 0 {
		r.fail(f["on"].Line, f["on"].path, "on needs one, with the change that starts the rule")
	}
	return out
}

// items are the items of a list.
func (r *reader) items(n node) []node {
	if !n.has() {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		r.fail(n.Line, n.path, "%s needs a list", last(n.path))
		return nil
	}
	out := make([]node, len(n.Content))
	for i, c := range n.Content {
		out[i] = node{c, fmt.Sprintf("%s/%d", n.path, i)}
	}
	return out
}

// filter reads one change that starts the rule.
func (r *reader) filter(n node) *Filter {
	w := r.fields(n, "with")["with"]
	f := r.fields(w, "type", "class", "property", "data")
	out := &Filter{lines: map[string]int{}}
	for k, to := range map[string]*string{"type": &out.Type, "class": &out.Class, "property": &out.Property} {
		if !f[k].has() {
			continue
		}
		*to, out.lines[k] = f[k].text(), f[k].Line
		if _, isExpr := Unwrap(*to); isExpr || f[k].Kind != yaml.ScalarNode {
			r.fail(f[k].Line, f[k].path, "%s is a name or a pattern of names", k)
		} else if _, err := pattern(*to); err != nil {
			r.fail(f[k].Line, f[k].path, "%s: %v", k, err)
		}
	}
	if out.Type == "" {
		r.fail(n.Line, n.path, "the change needs a type, such as %s", Replaced)
	}
	if d := f["data"]; d.has() {
		out.When = r.condition(d)
	}
	return out
}

// condition reads a value that has to be an expression.
func (r *reader) condition(n node) *Value {
	v := r.value(n)
	if v.src == "" {
		r.fail(n.Line, n.path, "%s is a condition, write it as ${ ... }", last(n.path))
	}
	return v
}

// value reads a JSON value with its expressions.
func (r *reader) value(n node) *Value {
	out := &Value{line: n.Line}
	switch n.Kind {
	case yaml.MappingNode:
		out.fields = map[string]*Value{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			out.keys = append(out.keys, k)
			out.fields[k] = r.value(node{n.Content[i+1], n.path + "/" + k})
		}
	case yaml.SequenceNode:
		out.list = []*Value{}
		for _, x := range r.items(n) {
			out.list = append(out.list, r.value(x))
		}
	case yaml.ScalarNode:
		r.scalar(n, out)
	default:
		r.fail(n.Line, n.path, "YAML aliases cannot be used in a rule")
	}
	return out
}

// scalar reads a plain value, which is an expression when it is written `${ ... }`.
func (r *reader) scalar(n node, out *Value) {
	if err := n.Decode(&out.lit); err != nil {
		r.fail(n.Line, n.path, "%v", err)
	}
	if _, isTime := out.lit.(fmt.Stringer); isTime {
		out.lit = n.Value
	}
	s, ok := out.lit.(string)
	if !ok {
		return
	}
	if src, isExpr := Unwrap(s); isExpr {
		out.src = src
		if src == "" {
			r.fail(n.Line, n.path, "the expression is empty")
		}
	} else if strings.Contains(s, "${") {
		r.fail(n.Line, n.path, "an expression has to be the whole value, write ${ \"text \\(.field)\" }")
	}
}

// errNoJSON is returned for a file that has no JSON form.
var errNoJSON = errors.New("it holds something JSON cannot say")

// plain turns the file into the values JSON knows. Dates stay the text they were written as.
func plain(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.MappingNode:
		out := map[string]any{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			v, err := plain(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			out[n.Content[i].Value] = v
		}
		return out, nil
	case yaml.SequenceNode:
		out := []any{}
		for _, c := range n.Content {
			v, err := plain(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.ScalarNode:
		var v any
		if n.Tag == "!!timestamp" {
			return n.Value, nil
		}
		err := n.Decode(&v)
		return v, err
	}
	return nil, errNoJSON
}

// Running a rule. Run goes through the steps until the rule is done, has to wait, or cannot go on without a person.

// maxVisits is how many steps one run can take, so that a rule that goes in circles ends.
const maxVisits = 300

// Outcome says how a run stands.
type Outcome string

// The outcomes. Asleep runs go on at Until, Later ones when the queue tries again.
const (
	Finished Outcome = "finished"
	Asleep   Outcome = "asleep"
	Later    Outcome = "later"
	Asks     Outcome = "asks"
	Broken   Outcome = "failed"
)

// Result is how a run stands after Run.
type Result struct {
	Outcome Outcome
	Output  any
	Until   time.Time
	// Key is the entry of the journal the run stopped at, when it asks, failed or tries again later.
	Key   string
	Fault *Error
}

// Request is one call of a tool. Key is the same each time the same call is made again, so the other side can tell.
type Request struct {
	Run  string
	Key  string
	Tool string
	With map[string]any
}

// Host makes the calls of a run. A failed call is an *Error. Any other error stops the run where it is, and it goes on
// from there the next time.
type Host interface {
	Repeatable(tool string) bool
	// Ready is asked right before a call, and its error stops the run before anything is written or sent.
	Ready(ctx context.Context) error
	Call(ctx context.Context, r Request) (any, error)
}

// Start is what a run starts from.
type Start struct {
	ID    string
	At    time.Time
	Event map[string]any
}

// run is one run of a rule.
type run struct {
	id      string
	host    Host
	journal Journal
	now     Clock
	entries map[string]Entry
	visits  map[string]int
	count   int
	// clock is the time as the rule sees it: that of the last thing that happened. It is the same when run again.
	clock   time.Time
	context any
	flow    map[string]any
	errors  map[string]any
}

// asleep stops a run until a moment.
type asleep struct {
	key   string
	until time.Time
}

// Error says until when the run waits.
func (a *asleep) Error() string {
	return "waits until " + a.until.Format(time.RFC3339)
}

// asks stops a run until a person has answered.
type asks struct {
	key   string
	fault *Error
}

// Error says what is asked.
func (a *asks) Error() string {
	return "nobody knows whether this call was carried out"
}

// failure is a failed step with the entry it failed at.
type failure struct {
	fault *Error
	key   string
}

// Error says what failed.
func (f *failure) Error() string {
	return f.fault.Error()
}

// Run takes a checked rule as far as it goes.
func Run(ctx context.Context, rule *Rule, s Start, j Journal, h Host, now Clock) (Result, error) {
	es, err := j.Entries(ctx)
	if err != nil {
		return Result{}, err
	}
	input := []any{s.Event}
	r := &run{id: s.ID, host: h, journal: j, now: now, entries: map[string]Entry{}, visits: map[string]int{},
		clock: s.At, context: map[string]any{}, errors: map[string]any{}, flow: map[string]any{"id": s.ID,
			"input": input, "startedAt": map[string]any{"iso8601": s.At.UTC().Format(time.RFC3339)}}}
	for _, e := range es {
		r.entries[e.Key] = e
	}
	in, err := r.from(ctx, rule, input)
	if err != nil {
		return r.stopped(ctx, err)
	}
	out, _, err := r.list(ctx, rule.Do, in)
	if err != nil {
		return r.stopped(ctx, err)
	}
	return Result{Outcome: Finished, Output: out}, nil
}

// from forms the input of the first step.
func (r *run) from(ctx context.Context, rule *Rule, input []any) (any, error) {
	if rule.From == nil {
		return input, nil
	}
	return r.value(ctx, rule.From, "/input/from", input, nil)
}

// stopped says how a run stands that did not reach its end.
func (r *run) stopped(ctx context.Context, err error) (Result, error) {
	var sleep *asleep
	var ask *asks
	var fail *failure
	switch {
	case errors.As(err, &sleep):
		return Result{Outcome: Asleep, Until: sleep.until, Key: sleep.key}, nil
	case errors.As(err, &ask):
		return Result{Outcome: Asks, Key: ask.key, Fault: ask.fault}, nil
	case errors.As(err, &fail):
		if fail.fault.Later {
			return Result{Outcome: Later, Key: fail.key, Fault: fail.fault}, r.journal.Drop(ctx, fail.key)
		}
		return Result{Outcome: Broken, Key: fail.key, Fault: fail.fault}, nil
	}
	return Result{}, err
}

// value works out a value with its expressions.
func (r *run) value(ctx context.Context, v *Value, path string, in any, more map[string]any) (any, error) {
	vars := map[string]any{"$context": r.context, "$workflow": r.flow}
	for k, x := range r.errors {
		vars["$"+k] = x
	}
	maps.Copy(vars, more)
	out, err := v.resolve(func(e *Expr) (any, error) { return e.Run(ctx, in, vars, r.clock) })
	if err == nil {
		err = TypeFits(out)
	}
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	f := expressionFault(err)
	f.Instance = path
	return nil, &failure{fault: f}
}

// resolve builds the value, with every expression worked out.
func (v *Value) resolve(eval func(*Expr) (any, error)) (any, error) {
	switch {
	case v.src != "":
		if v.expr == nil {
			return nil, errors.New("the rule was not checked")
		}
		return eval(v.expr)
	case v.fields != nil:
		out := make(map[string]any, len(v.fields))
		for k, x := range v.fields {
			y, err := x.resolve(eval)
			if err != nil {
				return nil, err
			}
			out[k] = y
		}
		return out, nil
	case v.list != nil:
		out := make([]any, len(v.list))
		for i, x := range v.list {
			y, err := x.resolve(eval)
			if err != nil {
				return nil, err
			}
			out[i] = y
		}
		return out, nil
	}
	return v.lit, nil
}

// true works out a condition.
func (r *run) true(ctx context.Context, v *Value, path string, in any, more map[string]any) (bool, error) {
	out, err := r.value(ctx, v, path, in, more)
	return True(out), err
}

// list runs a list of steps. It returns end when the whole rule ends here.
func (r *run) list(ctx context.Context, steps []*Step, in any) (any, bool, error) {
	for i := 0; i < len(steps); {
		out, then, err := r.step(ctx, steps[i], in)
		if err != nil {
			return nil, false, err
		}
		in = out
		switch then {
		case thenEnd:
			return in, true, nil
		case thenExit:
			return in, false, nil
		case "", thenContinue:
			i++
		default:
			i = slices.IndexFunc(steps, func(s *Step) bool { return s.Name == then })
		}
	}
	return in, false, nil
}

// step runs one step and says where the rule goes next.
func (r *run) step(ctx context.Context, s *Step, raw any) (any, string, error) {
	if r.count++; r.count > maxVisits {
		f := Fault("runtime", 500, "The rule goes in circles", fmt.Sprintf("it took more than %d steps", maxVisits))
		return nil, "", &failure{fault: f}
	}
	if s.If != nil {
		if ok, err := r.true(ctx, s.If, s.Path+"/if", raw, nil); err != nil || !ok {
			return raw, "", err
		}
	}
	in := raw
	if s.In != nil {
		var err error
		if in, err = r.value(ctx, s.In, s.Path+"/input", raw, nil); err != nil {
			return nil, "", err
		}
	}
	out, then, err := r.work(ctx, s, in)
	if err != nil || then == thenEnd {
		return out, then, err
	}
	out, err = r.after(ctx, s, in, out)
	return out, then, err
}

// after forms the output and the context a step leaves.
func (r *run) after(ctx context.Context, s *Step, in, out any) (any, error) {
	var err error
	more := map[string]any{"$input": in}
	if s.Out != nil {
		if out, err = r.value(ctx, s.Out, s.Path+"/output", out, more); err != nil {
			return nil, err
		}
	}
	if s.Export != nil {
		more["$output"] = out
		if r.context, err = r.value(ctx, s.Export, s.Path+"/export", out, more); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// work does what a step is for.
func (r *run) work(ctx context.Context, s *Step, in any) (any, string, error) {
	more := map[string]any{"$input": in}
	switch {
	case s.Wait != nil:
		return in, s.Then, r.wait(ctx, s.Wait, s.Path+"/wait", in, more)
	case s.Set != nil:
		out, err := r.value(ctx, s.Set, s.Path+"/set", in, more)
		return out, s.Then, err
	case s.Switch != nil:
		then, err := r.choose(ctx, s, in, more)
		return in, then, err
	case s.Do != nil:
		out, end, err := r.list(ctx, s.Do, in)
		return out, ends(end, s.Then), err
	case s.Try != nil:
		return r.try(ctx, s, in)
	}
	out, err := r.call(ctx, s, in, more)
	return out, s.Then, err
}

// ends is where a rule goes after inner steps.
func ends(end bool, then string) string {
	if end {
		return thenEnd
	}
	return then
}

// choose picks the way out of a switch.
func (r *run) choose(ctx context.Context, s *Step, in any, more map[string]any) (string, error) {
	other := s.Then
	for _, c := range s.Switch {
		if c.When == nil {
			other = c.Then
			continue
		}
		if ok, err := r.true(ctx, c.When, s.Path+"/switch", in, more); err != nil || ok {
			return c.Then, err
		}
	}
	return other, nil
}

// visit names this visit of a place in the rule.
func (r *run) visit(path string) string {
	r.visits[path]++
	if n := r.visits[path]; n > 1 {
		return fmt.Sprintf("%s#%d", path, n)
	}
	return path
}

// tick moves the clock of the rule on.
func (r *run) tick(t time.Time) {
	if t.After(r.clock) {
		r.clock = t
	}
}

// wait stops the run until a duration is over.
func (r *run) wait(ctx context.Context, v *Value, path string, in any, more map[string]any) error {
	key := r.visit(path)
	e, ok := r.entries[key]
	if !ok {
		d, err := r.value(ctx, v, path, in, more)
		if err != nil {
			return err
		}
		length, err := spanOf(d)
		if err != nil {
			f := expressionFault(err)
			f.Instance = path
			return &failure{fault: f, key: key}
		}
		return r.sleep(ctx, key, length.after(r.clock))
	}
	return r.sleep(ctx, key, e.Until)
}

// sleep stops the run until a moment, unless it has passed.
func (r *run) sleep(ctx context.Context, key string, until time.Time) error {
	if _, ok := r.entries[key]; !ok {
		e := Entry{Key: key, Status: Waiting, Until: until, At: r.now()}
		if err := r.journal.Put(ctx, e); err != nil {
			return err
		}
		r.entries[key] = e
	}
	if r.now().Before(until) {
		return &asleep{key: key, until: until}
	}
	r.tick(until)
	return nil
}

// call calls a tool, or answers from the journal when it was called before.
func (r *run) call(ctx context.Context, s *Step, in any, more map[string]any) (any, error) {
	key := r.visit(s.Path)
	twice := r.host.Repeatable(s.Call.Tool)
	if e, ok := r.entries[key]; ok {
		r.tick(e.At)
		switch e.Status {
		case Done:
			return e.Output, nil
		case Failed:
			return nil, &failure{fault: e.Fault, key: key}
		}
		if !twice {
			return nil, &asks{key: key, fault: e.Fault}
		}
	}
	given := map[string]any{}
	if s.Call.With != nil {
		v, err := r.value(ctx, s.Call.With, s.Path+"/with", in, more)
		if err != nil {
			return nil, err
		}
		given, _ = v.(map[string]any)
	}
	if err := r.host.Ready(ctx); err != nil {
		return nil, err
	}
	e := Entry{Key: key, Tool: s.Call.Tool, Status: Started, With: given, At: r.now()}
	if !twice {
		if err := r.journal.Put(ctx, e); err != nil {
			return nil, err
		}
	}
	out, err := r.host.Call(ctx, Request{Run: r.id, Key: key, Tool: s.Call.Tool, With: given})
	return r.answered(ctx, e, out, err, twice)
}

// answered writes down how a call ended.
func (r *run) answered(ctx context.Context, e Entry, out any, err error, twice bool) (any, error) {
	e.At = r.now()
	var fault *Error
	switch {
	case err == nil:
		e.Status, e.Output = Done, out
	case errors.As(err, &fault):
		f := *fault
		f.Instance = e.Key
		if f.Unsure && twice {
			f.Unsure, f.Later = false, true
		}
		e.Fault = &f
		if !f.Unsure {
			e.Status = Failed
		}
	default:
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	if err := r.journal.Put(ctx, e); err != nil {
		return nil, err
	}
	r.entries[e.Key] = e
	r.tick(e.At)
	switch e.Status {
	case Done:
		return e.Output, nil
	case Failed:
		return nil, &failure{fault: e.Fault, key: e.Key}
	}
	return nil, &asks{key: e.Key, fault: e.Fault}
}

// try runs steps that may fail, again when the rule says so, and what the rule has for the failure.
func (r *run) try(ctx context.Context, s *Step, in any) (any, string, error) {
	t := s.Try
	for attempt := 1; ; attempt++ {
		out, end, err := r.list(ctx, t.Do, in)
		var fail *failure
		if !errors.As(err, &fail) {
			return out, ends(end, s.Then), err
		}
		was, shadows := r.errors[t.As]
		r.errors[t.As] = map[string]any{"type": fail.fault.Type, "status": fail.fault.Status, "title": fail.fault.Title,
			"detail": fail.fault.Detail, "instance": fail.fault.Instance}
		out, then, again, err := r.caught(ctx, s, in, fail, attempt)
		delete(r.errors, t.As)
		if shadows {
			r.errors[t.As] = was
		}
		if !again {
			return out, then, err
		}
	}
}

// caught handles a failure inside try. It returns again when the steps are to be run once more.
func (r *run) caught(ctx context.Context, s *Step, in any, fail *failure, attempt int) (any, string, bool, error) {
	t := s.Try
	ok, err := r.catches(ctx, s, in, fail)
	if err != nil {
		return nil, "", false, err
	}
	if !ok {
		return nil, "", false, fail
	}
	if t.Retry != nil && attempt <= t.Retry.Times {
		if err := r.pause(ctx, s, in, attempt); err != nil {
			return nil, "", false, err
		}
		return nil, "", true, nil
	}
	then := s.Then
	if t.Then != "" {
		then = t.Then
	}
	if t.Catch == nil {
		return in, then, false, nil
	}
	out, end, err := r.list(ctx, t.Catch, in)
	return out, ends(end, then), false, err
}

// catches tells whether a try is meant for a failure.
func (r *run) catches(ctx context.Context, s *Step, in any, fail *failure) (bool, error) {
	t := s.Try
	if t.Type != "" && t.Type != fail.fault.Type || t.Status != 0 && t.Status != fail.fault.Status {
		return false, nil
	}
	if t.When != nil {
		if ok, err := r.true(ctx, t.When, s.Path+"/catch/when", in, nil); err != nil || !ok {
			return false, err
		}
	}
	if t.Except != nil {
		if ok, err := r.true(ctx, t.Except, s.Path+"/catch/exceptWhen", in, nil); err != nil || ok {
			return false, err
		}
	}
	return true, nil
}

// pause waits before the steps of a try are run again.
func (r *run) pause(ctx context.Context, s *Step, in any, attempt int) error {
	t := s.Try.Retry
	if t.Delay == nil {
		return nil
	}
	path := s.Path + "/retry"
	d, err := r.value(ctx, t.Delay, path, in, nil)
	if err != nil {
		return err
	}
	length, err := spanOf(d)
	if err != nil {
		f := expressionFault(err)
		f.Instance = path
		return &failure{fault: f}
	}
	times := 1
	switch t.Backoff {
	case "linear":
		times = attempt
	case "exponential":
		times = 1 << (attempt - 1)
	}
	until, last := r.clock, r.clock.AddDate(0, 0, maxDays)
	for range min(times, 1000) {
		if until = length.after(until); until.After(last) {
			until = last
			break
		}
	}
	return r.sleep(ctx, r.visit(path), until)
}

// Examples of values, for a trial of a rule in which nothing is sent.

// Sample makes a value of a type.
func Sample(t *Type) any {
	if t == nil {
		return nil
	}
	switch t.Kind {
	case Bool:
		return false
	case Number:
		return float64(1)
	case String:
		if len(t.Words) > 0 {
			return t.Words[0]
		}
		return "example"
	case Array:
		return []any{Sample(t.Item)}
	case Object:
		out := map[string]any{}
		for k, f := range t.Fields {
			out[k] = Sample(f)
		}
		return out
	}
	return nil
}

// The official JSON Schema of the specification. Every rule is checked against it, so that a rule kept here is a file
// other Open Workflow tools can read too. workflow.schema.json is the published schema of dsl 1.1.0. The three patterns
// that need a look ahead, which Go does not have, are simpler here: the reader checks durations and addresses itself.

//go:embed workflow.schema.json
var schemaJSON []byte

// schema is the official schema, read once.
var schema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	var s jsonschema.Schema
	if err := json.Unmarshal(schemaJSON, &s); err != nil {
		return nil, err
	}
	return s.Resolve(nil)
})

// conforms checks a file against the official schema.
func conforms(n *yaml.Node) error {
	s, err := schema()
	if err != nil {
		return err
	}
	v, err := plain(n)
	if err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var x any
	if err := json.Unmarshal(b, &x); err != nil {
		return err
	}
	return shorter(s.Validate(x))
}

// complaint is a mistake found by the schema, in short.
type complaint string

// Error is the mistake.
func (c complaint) Error() string {
	return string(c)
}

// shorter keeps the end of a long message of the schema, which is where the mistake is.
func shorter(err error) error {
	if err == nil {
		return nil
	}
	parts := strings.Split(err.Error(), ": ")
	return complaint(strings.Join(parts[max(0, len(parts)-3):], ": "))
}

// Reading the steps of a rule.

// The words that say where a rule goes after a step. Any other word names a step of the same list.
const (
	thenContinue = "continue"
	thenExit     = "exit"
	thenEnd      = "end"
)

// kinds are the kinds of step that Argus runs.
var kinds = []string{"call", "do", "set", "switch", "try", "wait"}

// common are the fields every step may have.
var common = []string{"if", "input", "output", "export", "then", "metadata"}

// list reads a list of steps.
func (r *reader) list(n node, depth int) []*Step {
	if depth > maxDepth {
		r.fail(n.Line, n.path, "steps can be nested %d deep at most", maxDepth)
		return nil
	}
	var out []*Step
	var names []string
	for _, x := range r.items(n) {
		if x.Kind != yaml.MappingNode || len(x.Content) != 2 {
			r.fail(x.Line, x.path, "a step is written as its name, and under it what it does")
			continue
		}
		name := x.Content[0].Value
		if slices.Contains(names, name) {
			r.fail(x.Line, x.path, "there are two steps called %q in this list", name)
		}
		if name == thenContinue || name == thenExit || name == thenEnd {
			r.fail(x.Line, x.path, "a step cannot be called %q, the word has a meaning after then", name)
		}
		names = append(names, name)
		out = append(out, r.step(name, node{x.Content[1], x.path + "/" + name}, depth))
	}
	if len(out) == 0 && n.Kind == yaml.SequenceNode {
		r.fail(n.Line, n.path, "%s needs at least one step", last(n.path))
	}
	r.directives(out, names)
	return out
}

// directives checks that every then names a step of the list.
func (r *reader) directives(steps []*Step, names []string) {
	check := func(then string, line int, path string) {
		switch then {
		case "", thenContinue, thenExit, thenEnd:
			return
		}
		if !slices.Contains(names, then) {
			r.fail(line, path, "then goes to %q, there is no such step in this list. The steps are %s", then,
				strings.Join(names, ", "))
		}
	}
	for _, s := range steps {
		check(s.Then, s.line, s.Path)
		for _, c := range s.Switch {
			check(c.Then, c.line, s.Path)
		}
		if s.Try != nil {
			check(s.Try.Then, s.line, s.Path)
		}
	}
}

// step reads one step.
func (r *reader) step(name string, n node, depth int) *Step {
	out := &Step{Name: name, Path: n.path, line: n.Line}
	if r.steps++; r.steps == maxSteps+1 {
		r.fail(n.Line, n.path, "a rule can have %d steps at most", maxSteps)
	}
	allowed := append(append([]string{}, kinds...), common...)
	f := r.fields(n, append(allowed, "with", "catch")...)
	kind := ""
	for _, k := range kinds {
		if !f[k].has() {
			continue
		}
		if kind != "" {
			r.fail(n.Line, n.path, "the step %q does two things, %s and %s. Make it two steps", name, kind, k)
		}
		kind = k
	}
	r.commonFields(f, out)
	r.belongs(f, "with", kind, "call")
	r.belongs(f, "catch", kind, "try")
	r.kind(kind, f, out, n, depth)
	return out
}

// belongs reports a field that needs another kind of step.
func (r *reader) belongs(f map[string]node, field, kind, needs string) {
	if f[field].has() && kind != needs {
		r.fail(f[field].Line, f[field].path, "%s only goes with %s", field, needs)
	}
}

// kind reads what a step does.
func (r *reader) kind(kind string, f map[string]node, out *Step, n node, depth int) {
	switch kind {
	case "wait":
		out.Wait = r.value(f["wait"])
	case "call":
		out.Call = r.call(f["call"], f["with"])
	case "set":
		out.Set = r.value(f["set"])
	case "switch":
		out.Switch = r.cases(f["switch"])
	case "do":
		out.Do = r.list(f["do"], depth+1)
	case "try":
		out.Try = r.try(f["try"], f["catch"], n, depth)
	default:
		r.fail(n.Line, n.path, "the step %q does nothing, give it one of %s", out.Name, strings.Join(kinds, ", "))
	}
}

// commonFields reads the fields every step may have.
func (r *reader) commonFields(f map[string]node, out *Step) {
	if f["if"].has() {
		out.If = r.condition(f["if"])
	}
	if v := r.fields(f["input"], "from")["from"]; v.has() {
		out.In = r.value(v)
	}
	if v := r.fields(f["output"], "as")["as"]; v.has() {
		out.Out = r.value(v)
	}
	if v := r.fields(f["export"], "as")["as"]; v.has() {
		out.Export = r.value(v)
	}
	if f["then"].has() {
		out.Then = f["then"].text()
	}
}

// call reads the call of a tool.
func (r *reader) call(name, with node) *Call {
	out := &Call{Tool: name.text()}
	switch out.Tool {
	case "mcp":
		return r.remote(name, with)
	case "http", "openapi", "grpc", "asyncapi", "a2a":
		r.fail(name.Line, name.path, "Argus does not run %q calls, use the webhook tool or a connected MCP server",
			out.Tool)
	}
	if with.has() {
		if with.Kind != yaml.MappingNode {
			r.fail(with.Line, with.path, "with needs the arguments of the tool, by name")
		}
		out.With = r.value(with)
	}
	return out
}

// RemoteTool is the name of a tool of a connected MCP server.
func RemoteTool(endpoint, tool string) string {
	return "mcp " + strings.TrimSuffix(endpoint, "/") + " " + tool
}

// remote reads the call of a tool of an MCP server.
func (r *reader) remote(name, with node) *Call {
	out := &Call{}
	f := r.fields(with, "method", "parameters", "transport")
	if m := f["method"]; !m.has() || m.text() != "tools/call" {
		r.fail(name.Line, name.path, "an mcp step calls a tool, write method: tools/call")
	}
	p := r.fields(f["parameters"], "name", "arguments")
	http := r.fields(r.fields(f["transport"], "http")["http"], "endpoint")
	if !p["name"].has() || !http["endpoint"].has() {
		r.fail(name.Line, name.path, "an mcp step needs parameters with the name of the tool, and transport with http "+
			"and the endpoint of the server")
		return out
	}
	at := http["endpoint"]
	if at.Kind == yaml.MappingNode {
		at = r.fields(at, "uri")["uri"]
	}
	if !at.has() || strings.Contains(at.text()+p["name"].text(), "${") {
		r.fail(name.Line, name.path, "the server and the tool are written out, so that they can be checked")
		return out
	}
	out.Tool = RemoteTool(at.text(), p["name"].text())
	if a := p["arguments"]; a.has() {
		out.With = r.value(a)
	}
	return out
}

// cases reads the ways out of a switch.
func (r *reader) cases(n node) []*Case {
	var out []*Case
	for _, x := range r.items(n) {
		if x.Kind != yaml.MappingNode || len(x.Content) != 2 {
			r.fail(x.Line, x.path, "a case is written as its name, and under it when and then")
			continue
		}
		c := &Case{Name: x.Content[0].Value, line: x.Line}
		f := r.fields(node{x.Content[1], x.path + "/" + c.Name}, "when", "then")
		if f["when"].has() {
			c.When = r.condition(f["when"])
		}
		if !f["then"].has() {
			r.fail(x.Line, x.path, "the case %q needs then, which says where to go", c.Name)
		} else {
			c.Then = f["then"].text()
		}
		out = append(out, c)
	}
	return out
}

// try reads steps with what happens when one fails.
func (r *reader) try(steps, catch, n node, depth int) *Try {
	out := &Try{Do: r.list(steps, depth+1), As: "error"}
	if !catch.has() {
		r.fail(n.Line, n.path, "try needs catch, which says what to do when a step fails")
		return out
	}
	f := r.fields(catch, "errors", "as", "when", "exceptWhen", "retry", "do", "then")
	with := r.fields(r.fields(f["errors"], "with")["with"], "type", "status")
	if with["type"].has() {
		out.Type = with["type"].text()
	}
	if with["status"].has() {
		out.Status = r.whole(with["status"], 100, 599)
	}
	if f["as"].has() {
		out.As = strings.TrimPrefix(f["as"].text(), "$")
	}
	if f["when"].has() {
		out.When = r.condition(f["when"])
	}
	if f["exceptWhen"].has() {
		out.Except = r.condition(f["exceptWhen"])
	}
	if f["retry"].has() {
		out.Retry = r.retry(f["retry"])
	}
	if f["do"].has() {
		out.Catch = r.list(f["do"], depth+1)
	}
	if f["then"].has() {
		out.Then = f["then"].text()
	}
	return out
}

// whole reads a whole number within bounds.
func (r *reader) whole(n node, low, high int) int {
	v, err := strconv.Atoi(n.text())
	if err != nil || v < low || v > high {
		r.fail(n.Line, n.path, "%s is a whole number from %d to %d", last(n.path), low, high)
	}
	return v
}

// maxRetries is how often steps can be tried again.
const maxRetries = 20

// retry reads how failed steps are tried again.
func (r *reader) retry(n node) *Retry {
	f := r.fields(n, "delay", "backoff", "limit")
	out := &Retry{Backoff: "constant", Times: 3}
	if f["delay"].has() {
		out.Delay = r.value(f["delay"])
	}
	if b := f["backoff"]; b.has() {
		kinds := []string{"constant", "linear", "exponential"}
		for k := range r.fields(b, kinds...) {
			out.Backoff = k
		}
	}
	attempt := r.fields(r.fields(f["limit"], "attempt")["attempt"], "count")
	if attempt["count"].has() {
		out.Times = r.whole(attempt["count"], 1, maxRetries)
	}
	return out
}
