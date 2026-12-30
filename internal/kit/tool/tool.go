// Package tool is what the agent tools of the domains have in common. A domain embeds its tools' names, descriptions
// and input schemas as JSON and implements Set, the MCP server and AskService offer the tools of every domain.
package tool

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Tool is one agent tool as agents see it.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Action      string         `json:"action"` // the right it needs (ports/access)
	InputSchema map[string]any `json:"input_schema"`
	Writes      bool           `json:"writes,omitempty"` // it leaves something for a person to decide
	Edits       bool           `json:"edits,omitempty"`  // it changes things at once, and may delete some
}

// ErrRefused marks a call to a tool that the caller has no right to.
var ErrRefused = fault.Forbidden("not allowed")

// ErrNoTool marks a call to a tool that does not exist.
var ErrNoTool = fault.NotFound("no such tool")

// Set is the tools of one domain. Call runs a tool with its JSON arguments in the context's scope. A tool that cannot
// answer as asked returns {"error": ...}, and a name that is not in the set gives ErrNoTool.
type Set interface {
	Tools() []Tool
	Call(ctx context.Context, name string, args []byte) (any, error)
}

// Parse reads tools from their embedded JSON, sorted by name.
func Parse(b []byte) []Tool {
	var out []Tool
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return sorted(out)
}

// sorted orders tools by name.
func sorted(ts []Tool) []Tool {
	slices.SortFunc(ts, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	return ts
}

// Unknown is the error of a call to a tool that does not exist.
func Unknown(name string) error {
	return fmt.Errorf("%w: %s", ErrNoTool, name)
}

// Answer is what an agent gets of a tool: the answer, or the message of a refusal, so that the agent can ask again.
func Answer(out any, err error) (any, error) {
	if k := fault.KindOf(err); k != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	return out, err
}

// All lists some tools and those of the sets, sorted by name.
func All(own []Tool, sets []Set) []Tool {
	out := slices.Clone(own)
	for _, s := range sets {
		out = append(out, s.Tools()...)
	}
	return sorted(out)
}

// Allow asks whether the caller of ctx may run one of some tools. A tool that names no right is refused to everybody,
// and one that does not exist is left to whoever runs it.
func Allow(ctx context.Context, tools []Tool, name string) error {
	i := slices.IndexFunc(tools, func(t Tool) bool { return t.Name == name })
	if i < 0 {
		return nil
	}
	if tools[i].Action == "" {
		return fmt.Errorf("%w: nobody said which right %s needs", ErrRefused, name)
	}
	s := scope.Of(ctx)
	ok, why, err := access.May(ctx, tools[i].Action, access.Resource{Tenant: s.Tenant, Namespace: s.Namespace})
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrRefused, why)
	}
	return nil
}

// CallIn runs a tool of the first set that has it.
func CallIn(ctx context.Context, sets []Set, name string, args []byte) (any, error) {
	for _, s := range sets {
		out, err := s.Call(ctx, name, args)
		if !errors.Is(err, ErrNoTool) {
			return out, err
		}
	}
	return nil, Unknown(name)
}

// Checking the arguments of a tool against its schema, with an answer that says how to put them right.

// Check says what is wrong with the arguments of a call and what to pass instead, empty when they fit. An agent may
// give its name to every tool, also to those that have no use for it.
func (t Tool) Check(raw []byte) string {
	in := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return "The arguments must be a JSON object. " + t.takes()
		}
	}
	props, _ := t.InputSchema["properties"].(map[string]any)
	for _, name := range basic.SortedKeys(in) {
		p, ok := props[name].(map[string]any)
		if !ok && name == "agent" {
			continue
		}
		if !ok {
			hint := cmp.Or(textutil.Meant(name, textutil.Names(basic.SortedKeys(props))), t.takes())
			return fmt.Sprintf("%s has no argument %q. %s", t.Name, name, hint)
		}
		if want := misfit(p, in[name]); want != "" {
			return fmt.Sprintf("%s of %s must be %s.", name, t.Name, want)
		}
	}
	for _, name := range t.required() {
		if in[name] == nil || in[name] == "" {
			about := ""
			if p, _ := props[name].(map[string]any); p["description"] != nil {
				about = fmt.Sprintf(" %s: %v", name, p["description"])
			}
			return fmt.Sprintf("%s needs %q.%s", t.Name, name, about)
		}
	}
	return ""
}

// required are the names of the arguments that must be there.
func (t Tool) required() []string {
	list, _ := t.InputSchema["required"].([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// takes lists the arguments of a tool, the ones that must be there first.
func (t Tool) takes() string {
	props, _ := t.InputSchema["properties"].(map[string]any)
	if len(props) == 0 {
		return "It takes no arguments."
	}
	must := t.required()
	names := slices.Clone(must)
	for _, n := range basic.SortedKeys(props) {
		if !slices.Contains(must, n) {
			names = append(names, n+" (optional)")
		}
	}
	return "It takes " + strings.Join(names, ", ") + "."
}

// kinds are the types of a schema, in words.
var kinds = map[string]string{"string": "a text", "integer": "a whole number", "number": "a number",
	"boolean": "true or false", "array": "a list", "object": "an object"}

// misfit says what a value should be, empty when it fits or the schema does not say. Null counts as left out.
func misfit(p map[string]any, v any) string {
	if v == nil {
		return ""
	}
	if list, ok := p["enum"].([]any); ok && !slices.Contains(list, v) {
		words := make([]string, 0, len(list))
		for _, x := range list {
			words = append(words, fmt.Sprint(x))
		}
		return "one of " + strings.Join(words, ", ")
	}
	var types []string
	switch x := p["type"].(type) {
	case string:
		types = []string{x}
	case []any:
		for _, one := range x {
			types = append(types, fmt.Sprint(one))
		}
	default:
		return ""
	}
	words := make([]string, 0, len(types))
	for _, one := range types {
		if isA(one, v) {
			return ""
		}
		if kinds[one] != "" {
			words = append(words, kinds[one])
		}
	}
	return strings.Join(words, " or ")
}

// isA tells whether a JSON value has a type of a schema.
func isA(kind string, v any) bool {
	switch x := v.(type) {
	case string:
		return kind == "string"
	case bool:
		return kind == "boolean"
	case float64:
		return kind == "number" || kind == "integer" && x == float64(int64(x))
	case []any:
		return kind == "array"
	case map[string]any:
		return kind == "object"
	}
	return true
}

// Short answers: what an agent needs of an answer, without the numbers and ids that only argus needs, without empty
// fields and with long lists cut. An agent that wants all of it asks for detail "full".

const (
	// Full is the detail that leaves nothing out.
	Full = "full"
	// shortRows is how many entries of a list are shown, and shortText how much of a text in a list.
	shortRows, shortText = 25, 800
)

// inner are fields that say how an answer was found, or say again what another field says.
var inner = []string{"explain", "by_kind", "anchors", "recipe", "score", "vid", "prev_vid"}

// source are the fields of a piece of evidence that an agent needs.
var source = []string{"quote", "doc_id", "doc_title", "speaker", "url"}

// shortening is the state of one answer being cut.
type shortening struct {
	rows int
	cuts []string
}

// Short is an answer cut to what an agent needs, and what was cut from it, one line for each. rows is how many entries
// of a list the agent asked for, 0 when it did not say.
func Short(answer any, rows int) (any, []string, error) {
	b, err := json.Marshal(answer)
	if err != nil {
		return nil, nil, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, nil, err
	}
	s := &shortening{rows: max(rows, shortRows)}
	return s.value(v, "", 0), s.cuts, nil
}

// value cuts one value. listed says how many lists it is in.
func (s *shortening) value(v any, name string, listed int) any {
	switch x := v.(type) {
	case map[string]any:
		return s.object(x, name, listed)
	case []any:
		if len(x) > s.rows {
			s.cuts = append(s.cuts, fmt.Sprintf("%s: %d of %d are shown", orList(name), s.rows, len(x)))
			x = x[:s.rows]
		}
		for i := range x {
			x[i] = s.value(x[i], name, listed+1)
		}
		return x
	case string:
		if listed > 0 && len(x) > shortText {
			end := shortText
			for !utf8.RuneStart(x[end]) {
				end--
			}
			return x[:end] + " …"
		}
	}
	return v
}

// orList is the name of a list, which the answer itself does not have.
func orList(name string) string {
	if name == "" {
		return "the list"
	}
	return name
}

// object cuts the fields of an object. Empty fields go when it is one of several, since they say little there.
func (s *shortening) object(m map[string]any, name string, listed int) any {
	_, quoted := m["quote"]
	_, version := m["vid"]
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch {
		case slices.Contains(inner, k), listed > 0 && empty(v), quoted && listed > 0 && !slices.Contains(source, k),
			version && k == "fact" && m["label"] != nil, k == "text" && v == m["label"]:
			continue
		}
		path := k
		if name != "" && listed == 0 {
			path = name + "." + k
		}
		out[k] = s.value(v, path, listed)
	}
	return out
}

// empty tells whether a value says nothing. False and zero say something.
func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}
