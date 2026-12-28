// Reading a rule. The YAML is read into plain values that remember their line, and then taken apart field by field. A
// field that Argus does not run is a mistake, also when the specification knows it.

package flow

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
)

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
	if near := jq.Nearest(k.Value, allowed); near != "" {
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
		if _, isExpr := jq.Unwrap(*to); isExpr || f[k].Kind != yaml.ScalarNode {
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
	if src, isExpr := jq.Unwrap(s); isExpr {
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
