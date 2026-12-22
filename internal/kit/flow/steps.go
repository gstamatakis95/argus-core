// Reading the steps of a rule.

package flow

import (
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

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
