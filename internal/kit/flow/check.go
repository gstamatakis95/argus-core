// The check of a rule against the ontology and the tools. It follows the rule step by step and works out what each
// step is given, so an expression is checked with the values it will really see.

package flow

import (
	"errors"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/jq"
)

// World is what a rule is checked against.
type World struct {
	Vocabulary Vocabulary
	Tools      []Tool
}

// state is what is known at a point of the rule: the input of the next step and the context.
type state struct {
	in, context *jq.Type
}

// join is what is known when two ways meet.
func (s *state) join(o *state) *state {
	if s == nil {
		return o
	}
	if o == nil {
		return s
	}
	return &state{in: jq.Union(s.in, o.in), context: jq.Union(s.context, o.context)}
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
	event *jq.Type
	// quiet is above zero while a list is gone through to find out what its steps are given.
	quiet  int
	errors map[string]*jq.Type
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
		c := &check{r: r, w: w, event: event, errors: map[string]*jq.Type{}}
		if f.When != nil {
			c.expr(f.When, "/schedule/on", event, jq.Vars{})
		}
		events := &jq.Type{Kind: jq.Array, Item: event, Least: 1}
		in := events
		if rule.From != nil {
			in = c.value(rule.From, "/input/from", events, jq.Vars{})
		}
		c.list(rule.Do, &state{in: in, context: jq.Record(map[string]*jq.Type{})})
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
func (c *check) expr(v *Value, path string, in *jq.Type, vars jq.Vars) *jq.Type {
	e, err := jq.Compile(v.src, in, vars)
	if err != nil {
		c.fail(v.line, path, "%v", err)
		return jq.AnyType
	}
	v.expr = e
	return e.Type()
}

// value checks a value with the expressions in it.
func (c *check) value(v *Value, path string, in *jq.Type, vars jq.Vars) *jq.Type {
	switch {
	case v == nil:
		return jq.NullType
	case v.src != "":
		return c.expr(v, path, in, vars)
	case v.fields != nil:
		out := jq.Record(map[string]*jq.Type{})
		for _, k := range v.keys {
			out.Fields[k] = c.value(v.fields[k], path+"/"+k, in, vars)
		}
		return out
	case v.list != nil:
		out := &jq.Type{Kind: jq.Array, Least: len(v.list)}
		for _, x := range v.list {
			out.Item = jq.Union(out.Item, c.value(x, path, in, vars))
		}
		return out
	}
	return literal(v.lit)
}

// literal is the type of a plain value.
func literal(v any) *jq.Type {
	switch x := v.(type) {
	case nil:
		return jq.NullType
	case bool:
		return jq.BoolType
	case string:
		return jq.OneOf(x)
	}
	return jq.NumberType
}

// vars are the variables an expression can use at a point of the rule.
func (c *check) vars(s *state) jq.Vars {
	out := jq.Vars{"$context": s.context, "$workflow": jq.Record(map[string]*jq.Type{"id": jq.StringType,
		"input":     {Kind: jq.Array, Item: c.event, Least: 1},
		"startedAt": jq.Record(map[string]*jq.Type{"iso8601": jq.StringType})})}
	for name, t := range c.errors {
		out["$"+name] = t
	}
	return out
}

// with adds a variable.
func with(vars jq.Vars, name string, t *jq.Type) jq.Vars {
	out := jq.Vars{name: t}
	for k, v := range vars {
		out[k] = v
	}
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
			f.given[i] = &state{in: jq.AnyType, context: jq.AnyType}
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
func (c *check) after(st *Step, in *jq.Type, s *state) *state {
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
func (c *check) work(st *Step, s *state, vars jq.Vars) *state {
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
func (c *check) wait(v *Value, path string, in *jq.Type, vars jq.Vars) {
	t := c.value(v, path, in, vars)
	if v.src != "" {
		if t.Kind != jq.String && t.Kind != jq.Any || t.Maybe {
			c.fail(v.line, path, "a wait needs a duration such as \"PT5M\", this gives %s", t)
		}
		return
	}
	lit, err := v.resolve(func(*jq.Expr) (any, error) {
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
func (c *check) cases(steps []*Step, i int, f *flowOf, st *Step, s *state, vars jq.Vars) {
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
var errorType = jq.Record(map[string]*jq.Type{"type": jq.StringType, "status": jq.NumberType, "title": jq.StringType,
	"detail": jq.StringType, "instance": jq.StringType})

// try checks steps that may fail, and what follows then.
func (c *check) try(steps []*Step, i int, f *flowOf, st *Step, s *state) {
	if out := c.list(st.Try.Do, s); out != nil {
		f.goes(steps, i, st.Then, c.after(st, s.in, out))
	}
	t := st.Try
	was, shadows := c.errors[t.As]
	c.errors[t.As] = errorType
	failed := &state{in: s.in, context: jq.Union(s.context, c.exported(t.Do, s.context))}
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
func (c *check) exported(steps []*Step, context *jq.Type) *jq.Type {
	out := context
	eachStep(steps, func(s *Step) {
		if s.Export != nil {
			out = jq.AnyType
		}
	})
	return out
}

// call checks the call of a tool and gives the type of its result.
func (c *check) call(st *Step, in *jq.Type, vars jq.Vars) *jq.Type {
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
		return jq.AnyType
	}
	t := c.w.Tools[i]
	given := map[string]*jq.Type{}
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
		if _, ok := given[k]; !ok && !t.Input.Fields[k].Maybe && t.Input.Fields[k].Kind != jq.Any {
			c.fail(st.line, st.Path, "%s needs %s", t.Name, k)
		}
	}
	if t.Output == nil {
		return jq.AnyType
	}
	return t.Output(given)
}
