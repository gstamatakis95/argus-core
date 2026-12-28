// A rule as a form: one change, and a list of waits and calls. A form can be written as a file, and a file can be read
// back as a form as long as it says nothing that the form cannot show. Screens use it, so that people who do not want
// to write YAML never have to, and the file stays the only thing that is kept.

package flow

import (
	"bytes"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
)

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
		if src, ok := jq.Unwrap(x); ok {
			return wrap(src)
		}
		if key == "type" && strings.HasPrefix(x, "argus.") {
			return strings.Join(kindsOf(x), " ")
		}
	}
	return v
}
