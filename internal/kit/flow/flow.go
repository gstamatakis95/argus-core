// Package flow is what an automation is made of: the change a rule waits for, conditions that compare one value, and
// steps that wait or call a tool. It checks a rule against the ontology and the tools, matches changes against the
// published rules, and runs the steps of a rule with a journal, so that a run goes on where it stopped.
package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

// Rule is a rule on changes: one kind of change that starts it, and the steps that follow in order.
type Rule struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Trigger
	Steps []Step `json:"steps"`
}

// Trigger says which changes start a rule: the kinds of change, and the class and the property when they matter. A rule
// on a class also covers the classes below it. Every condition has to hold.
type Trigger struct {
	Kinds      []string    `json:"kinds"`
	Class      string      `json:"class"`
	Property   string      `json:"property"`
	Conditions []Condition `json:"conditions"`
}

// Condition compares one value of the change, or of an answer that was kept, such as after.value or facts.ownedBy.
type Condition struct {
	Path  string `json:"path"`
	Is    string `json:"is"`
	Value any    `json:"value"`
}

// The comparisons. A list is something when one of its items is.
const (
	Is       = "is"
	IsNot    = "is_not"
	Over     = "over"
	Under    = "under"
	Empty    = "empty"
	NotEmpty = "not_empty"
)

// comparisons lists the comparisons.
var comparisons = []string{Is, IsNot, Over, Under, Empty, NotEmpty}

// Step is a wait or, with a tool, a call. A step whose conditions do not all hold is left out.
type Step struct {
	Name       string      `json:"name"`
	Conditions []Condition `json:"conditions"`
	// Wait is a duration such as P7D or PT5M. With Before, the path of a date, the wait ends that long before the date.
	Wait   string `json:"wait"`
	Before string `json:"before"`
	Tool   string `json:"tool"`
	// With are the arguments. A value is put into a text as {subject.name}, and {change} is all a step can see.
	With map[string]any `json:"with"`
	// Keep is the name under which later steps find the answer of the call.
	Keep string `json:"keep"`
}

// Problem is one mistake in a rule, with the part it is in: /name, /when or /do/ and the number of a step.
type Problem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Problems are the mistakes of a rule.
type Problems []Problem

// Error lists the mistakes, one per line.
func (p Problems) Error() string {
	out := make([]string, len(p))
	for i, x := range p {
		out[i] = x.Message
	}
	return strings.Join(out, "\n")
}

// Error is a failed step.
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

// Fault makes an error of a type such as communication or configuration.
func Fault(kind string, status int, title, detail string) *Error {
	return &Error{Type: kind, Status: status, Title: title, Detail: detail}
}

// Values: what a rule sees is the change and the answers it kept, as one JSON object. A path leads to a value in it.

// whole is the path of everything a step can see.
const whole = "change"

// placeholder is a value in a text.
var placeholder = regexp.MustCompile(`\{([A-Za-z_]\w*(?:\.\w+)*)\}`)

// at finds the value at a path, nil when there is none.
func at(seen map[string]any, path string) any {
	if path == whole {
		return maps.Clone(seen)
	}
	var v any = seen
	for name := range strings.SplitSeq(path, ".") {
		m, _ := v.(map[string]any)
		v = m[name]
	}
	return v
}

// textOf writes a value as people read it: a thing by its name, an amount with its currency, a day without the time.
func textOf(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSuffix(x, "T00:00:00Z")
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		out := make([]string, len(x))
		for i, y := range x {
			out[i] = textOf(y)
		}
		return strings.Join(out, ", ")
	case map[string]any:
		if name, ok := x["name"].(string); ok {
			return name
		}
		if amount, ok := x["amount"]; ok {
			return strings.TrimSpace(textOf(amount) + " " + textOf(x["currency"]))
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// number reads a number, or the amount of a sum of money.
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	case map[string]any:
		return number(x["amount"])
	}
	return 0, false
}

// same tells whether a value is what a condition names. They are compared as people read them, and a thing also by its
// id.
func same(v, want any) bool {
	switch x := v.(type) {
	case []any:
		return slices.ContainsFunc(x, func(y any) bool { return same(y, want) })
	case map[string]any:
		if x["id"] != nil && x["id"] == want || x["amount"] != nil && textOf(x["amount"]) == textOf(want) {
			return true
		}
	}
	return textOf(v) == textOf(want)
}

// holds works a condition out.
func (c Condition) holds(seen map[string]any) bool {
	v := at(seen, c.Path)
	switch c.Is {
	case Is:
		return same(v, c.Value)
	case IsNot:
		return !same(v, c.Value)
	case Empty:
		return textOf(v) == ""
	case NotEmpty:
		return textOf(v) != ""
	}
	a, ok := number(v)
	b, fine := number(c.Value)
	return ok && fine && (c.Is == Over && a > b || c.Is == Under && a < b)
}

// String says what a condition asks for.
func (c Condition) String() string {
	return strings.TrimSpace(c.Path + " " + strings.ReplaceAll(c.Is, "_", " ") + " " + textOf(c.Value))
}

// failing is the first condition that does not hold.
func failing(cs []Condition, seen map[string]any) (Condition, bool) {
	i := slices.IndexFunc(cs, func(c Condition) bool { return !c.holds(seen) })
	if i < 0 {
		return Condition{}, false
	}
	return cs[i], true
}

// fill puts the values into the texts of an argument. A text that is nothing but one value becomes that value.
func fill(v any, seen map[string]any) any {
	switch x := v.(type) {
	case string:
		if m := placeholder.FindStringSubmatch(x); m != nil && m[0] == x {
			return at(seen, m[1])
		}
		return placeholder.ReplaceAllStringFunc(x, func(p string) string { return textOf(at(seen, p[1:len(p)-1])) })
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = fill(y, seen)
		}
		return out
	case map[string]any:
		return filled(x, seen)
	}
	return v
}

// filled fills every field of an object.
func filled(with, seen map[string]any) map[string]any {
	out := make(map[string]any, len(with))
	for k, v := range with {
		out[k] = fill(v, seen)
	}
	return out
}

// iso is the form of a duration.
var iso = regexp.MustCompile(`^P(?:(\d{1,4})W)?(?:(\d{1,5})D)?(?:T(?:(\d{1,6})H)?(?:(\d{1,8})M)?(?:(\d{1,9})S)?)?$`)

// Duration reads a duration such as P7D or PT5M.
func Duration(s string) (time.Duration, error) {
	m := iso.FindStringSubmatch(s)
	if m == nil || strings.Join(m[1:], "") == "" {
		return 0, fmt.Errorf("%q is not a duration, write it as P7D for seven days or PT5M for five minutes", s)
	}
	day := 24 * time.Hour
	var out time.Duration
	for i, unit := range []time.Duration{7 * day, day, time.Hour, time.Minute, time.Second} {
		n, _ := strconv.Atoi(m[i+1])
		out += time.Duration(n) * unit
	}
	return out, nil
}

// momentOf reads a date or a time.
func momentOf(v any) (time.Time, bool) {
	s, _ := v.(string)
	for _, form := range []string{time.RFC3339Nano, time.DateOnly} {
		if t, err := time.Parse(form, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// The types that a rule is checked with. A type says what a JSON value looks like: its kind, whether it may be missing,
// the fields of an object, the items of a list and, for a text, the words it can be.

// Kind is the JSON kind of a value.
type Kind int

// The kinds. Any is a value nothing is known about, which passes every check.
const (
	Any Kind = iota
	Null
	Bool
	Number
	String
	Array
	Object
)

// kindNames are the words for the kinds in messages.
var kindNames = [...]string{"anything", "nothing", "true or false", "a number", "a text", "a list", "an object"}

// String is the word for the kind.
func (k Kind) String() string {
	return kindNames[k]
}

// Type is what is known of a value.
type Type struct {
	Kind Kind
	// Maybe is set when the value can be missing.
	Maybe bool
	// Fields are the fields of an object. Open is set when it may have others.
	Fields map[string]*Type
	Open   bool
	// Item is what a list holds.
	Item *Type
	// Words are the only texts this one can be, when they are known.
	Words []string
	// Of is the class of the entity a text is the id of.
	Of string
}

// AnyType, NullType, BoolType, NumberType and StringType are the plain types.
var (
	AnyType    = &Type{Kind: Any}
	NullType   = &Type{Kind: Null}
	BoolType   = &Type{Kind: Bool}
	NumberType = &Type{Kind: Number}
	StringType = &Type{Kind: String}
)

// Record is an object with exactly these fields.
func Record(fields map[string]*Type) *Type {
	return &Type{Kind: Object, Fields: fields}
}

// OneOf is a text that is one of some words.
func OneOf(words ...string) *Type {
	return &Type{Kind: String, Words: words}
}

// Optional is the same type, that may also be missing.
func (t *Type) Optional() *Type {
	c := *t
	c.Maybe = true
	return &c
}

// at is the type of the value at a path.
func (t *Type) at(path string) (*Type, error) {
	if path == whole {
		return AnyType, nil
	}
	for name := range strings.SplitSeq(path, ".") {
		f, ok := t.Fields[name]
		switch {
		case ok:
			t = f
		case t.Kind == Any || t.Open:
			return AnyType, nil
		case t.Kind == Null:
			return nil, fmt.Errorf("there is no %s in this kind of change", path)
		default:
			return nil, unknown("value", name, slices.Sorted(maps.Keys(t.Fields)))
		}
	}
	return t, nil
}

// unknown says that a name does not exist, with the closest one.
func unknown(what, name string, names []string) error {
	if near := nearest(name, names); near != "" {
		return fmt.Errorf("there is no %s %q, did you mean %q?", what, name, near)
	}
	return fmt.Errorf("there is no %s %q", what, name)
}

// nearest is the word closest to a misspelt one, empty when none is close.
func nearest(word string, words []string) string {
	best, at := "", len(word)/2+1
	for _, w := range words {
		if d := distance(strings.ToLower(word), strings.ToLower(w)); d < at {
			best, at = w, d
		}
	}
	return best
}

// distance is the number of single letter changes between two words.
func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		prev := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := prev
			if a[i] != b[j] {
				cost++
			}
			prev = row[j+1]
			row[j+1] = min(cost, row[j]+1, prev+1)
		}
	}
	return row[len(b)]
}

// accepts tells why a value of one type cannot be given where another is wanted, or nothing when it can. A text takes
// whatever can be written as one.
func accepts(want, got *Type) error {
	switch {
	case want.Kind == Any || got.Kind == Any:
		return nil
	case got.Kind == Null && !want.Maybe:
		return errors.New("is missing")
	case got.Kind == Null:
		return nil
	case want.Kind != got.Kind:
		return fmt.Errorf("has to be %s, this is %s", want.Kind, got.Kind)
	}
	for _, w := range got.Words {
		if len(want.Words) > 0 && !slices.Contains(want.Words, w) {
			return fmt.Errorf("cannot be %q, it is one of %s", w, strings.Join(want.Words, ", "))
		}
	}
	if want.Kind == Array && want.Item != nil && got.Item != nil {
		return accepts(want.Item, got.Item)
	}
	if want.Kind == Object {
		return acceptsFields(want, got)
	}
	return nil
}

// acceptsFields compares two objects. A field that the wanted one does not name is refused unless it is open.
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
	for _, k := range slices.Sorted(maps.Keys(got.Fields)) {
		if _, ok := want.Fields[k]; !ok && !want.Open {
			return unknown("argument", k, slices.Collect(maps.Keys(want.Fields)))
		}
	}
	return nil
}

// Fits tells why a value cannot be given where a type is wanted, or nothing when it can. It is the check of the real
// arguments, right before a call.
func Fits(want *Type, v any) error {
	return accepts(want, typeOf(v))
}

// typeOf is the type of a JSON value.
func typeOf(v any) *Type {
	switch x := v.(type) {
	case nil:
		return NullType
	case bool:
		return BoolType
	case float64, int, int64:
		return NumberType
	case string:
		return OneOf(x)
	case []any:
		out := &Type{Kind: Array}
		if len(x) > 0 {
			out.Item = typeOf(x[0])
		}
		return out
	case map[string]any:
		out := Record(make(map[string]*Type, len(x)))
		for k, y := range x {
			out.Fields[k] = typeOf(y)
		}
		return out
	}
	return AnyType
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

// Sample makes a value of a type, for a trial of a rule in which nothing is sent.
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

// The change a rule starts from, as the rule sees it: its kinds and its types.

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

// sides are the kinds of change that have a value before, and after.
var sides = map[string][]string{"before": {Replaced, Ended, Disputed, Corrected, Withdrawn},
	"after": {Added, Replaced, Disputed, Corrected}}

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

// thingType is the type of an entity as it appears in a change.
func thingType(class string) *Type {
	return Record(map[string]*Type{"id": {Kind: String, Of: class}, "name": StringType, "class": StringType,
		"classes": {Kind: Array, Item: StringType}})
}

// ThingsType is the type of a list of things.
var ThingsType = &Type{Kind: Array, Item: thingType("")}

// valueType is the type of one value of a property.
func valueType(p Property) *Type {
	switch p.Value {
	case ThingValue:
		return thingType(p.Range)
	case WordValue:
		return OneOf(p.Words...)
	case NumberValue:
		return NumberType
	case BoolValue:
		return BoolType
	case MoneyValue:
		return Record(map[string]*Type{"amount": NumberType, "currency": StringType.Optional()})
	}
	return StringType
}

// FactsType is the type of the facts of a thing: a field per property, a list where there can be several.
func FactsType(v Vocabulary, class string) *Type {
	if class == "" {
		return AnyType
	}
	out := Record(map[string]*Type{})
	for _, p := range v.Properties() {
		if !fitsClass(v, p, class) {
			continue
		}
		out.Fields[p.ID] = valueType(p).Optional()
		if p.Many {
			out.Fields[p.ID] = &Type{Kind: Array, Item: valueType(p)}
		}
	}
	return out
}

// fitsClass tells whether things of a class, or of one below it, can have a property.
func fitsClass(v Vocabulary, p Property, class string) bool {
	return class == "" || slices.Contains(v.Above(class), p.Domain) || slices.Contains(v.Under(class), p.Domain)
}

// The check of a rule against the ontology and the tools.

const (
	maxSize  = 64 << 10
	maxSteps = 60
)

// nameForm is what the name of a rule looks like, and keepForm the name of an answer.
var (
	nameForm = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	keepForm = regexp.MustCompile(`^[A-Za-z_]\w*$`)
)

// Tool is what the check has to know of something a rule can call.
type Tool struct {
	Name string
	// Input is the type of its arguments. A field that may be missing need not be given.
	Input *Type
	// Output gives the type of the result from the types of the arguments given.
	Output func(with map[string]*Type) *Type
	// Repeatable is set when calling it twice does no harm.
	Repeatable bool
	// Default has the arguments of a step that gives none of its own, with values from the change as in a step.
	Default map[string]any
}

// RemoteTool is the name of a tool of a connected MCP server.
func RemoteTool(endpoint, tool string) string {
	return "mcp " + strings.TrimSuffix(endpoint, "/") + " " + tool
}

// World is what a rule is checked against.
type World struct {
	Vocabulary Vocabulary
	Tools      []Tool
}

// check is the check of one rule. seen is the type of what a step can see.
type check struct {
	w    World
	seen *Type
	out  Problems
}

// fail notes a mistake, when there is one.
func (c *check) fail(path string, err error) {
	if err != nil {
		c.out = append(c.out, Problem{Path: path, Message: err.Error()})
	}
}

// Named tells why a rule cannot be kept, even as a draft: it needs a name, and it can be too long.
func (r Rule) Named() error {
	if !nameForm.MatchString(r.Name) {
		return errors.New("give the rule a short name of small letters, digits and dashes, such as owner-changed")
	}
	if len(r.Text()) > maxSize {
		return errors.New("a rule can be 64 KB long at most")
	}
	return nil
}

// Text is the rule as it is kept.
func (r Rule) Text() string {
	b, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	return string(b)
}

// Check lists what is wrong with a rule. The list is never nil.
func Check(r Rule, w World) Problems {
	c := &check{w: w, out: Problems{}}
	c.fail("/name", r.Named())
	c.trigger(r.Trigger)
	if len(r.Steps) == 0 {
		c.fail("/name", errors.New("the rule does nothing yet, add an action"))
	}
	if len(r.Steps) > maxSteps {
		c.fail("/name", fmt.Errorf("a rule can have %d steps at most", maxSteps))
	}
	for i, s := range r.Steps {
		c.step(fmt.Sprintf("/do/%d", i), s)
	}
	return c.out
}

// trigger checks what a rule waits for, and works out what its steps see.
func (c *check) trigger(t Trigger) {
	if len(t.Kinds) == 0 {
		c.fail("/when", errors.New("choose what has to happen"))
	}
	for _, k := range t.Kinds {
		if !slices.Contains(Kinds, k) {
			c.fail("/when", unknown("kind of change", k, Kinds))
		}
	}
	class := t.Class
	if names := c.w.Vocabulary.Classes(); class != "" && !slices.Contains(names, class) {
		c.fail("/when", unknown("class", class, names))
		class = ""
	}
	value, err := c.property(t, class)
	c.fail("/when", err)
	c.seen = Record(map[string]*Type{"id": StringType, "kind": StringType, "at": StringType,
		"subject": thingType(class), "property": StringType, "before": NullType, "after": NullType})
	for side, kinds := range sides {
		if slices.ContainsFunc(t.Kinds, func(k string) bool { return slices.Contains(kinds, k) }) {
			c.seen.Fields[side] = Record(map[string]*Type{"id": StringType, "value": value,
				"from": StringType.Optional(), "until": StringType.Optional()})
		}
	}
	c.conditions("/when", t.Conditions)
}

// property finds the property of a trigger and gives the type of its value.
func (c *check) property(t Trigger, class string) (*Type, error) {
	if t.Property == "" {
		return AnyType, nil
	}
	if slices.Contains(t.Kinds, EntityAdded) {
		return AnyType, errors.New("a new thing has no property, leave the property open or wait for facts alone")
	}
	all := c.w.Vocabulary.Properties()
	names := make([]string, len(all))
	for i, p := range all {
		names[i] = p.ID
	}
	i := slices.Index(names, t.Property)
	if i < 0 {
		return AnyType, unknown("property", t.Property, names)
	}
	if !fitsClass(c.w.Vocabulary, all[i], class) {
		return AnyType, fmt.Errorf("a %s has no property %s", class, t.Property)
	}
	return valueType(all[i]), nil
}

// conditions checks conditions.
func (c *check) conditions(path string, cs []Condition) {
	for _, x := range cs {
		t, err := c.seen.at(x.Path)
		if err == nil {
			err = x.fits(t)
		}
		c.fail(path, err)
	}
}

// fits tells why a condition can never hold for a value of a type.
func (c Condition) fits(t *Type) error {
	_, amount := t.Fields["amount"]
	switch {
	case !slices.Contains(comparisons, c.Is):
		return unknown("comparison", c.Is, comparisons)
	case c.Is == Empty || c.Is == NotEmpty:
		return nil
	case c.Is == Over || c.Is == Under:
		if _, ok := number(c.Value); !ok {
			return fmt.Errorf("%s has to be compared with a number", c.Path)
		}
		if t.Kind != Any && t.Kind != Number && !amount {
			return fmt.Errorf("%s is not a number", c.Path)
		}
	case textOf(c.Value) == "":
		return fmt.Errorf("say what %s is compared with", c.Path)
	case len(t.Words) > 0 && !slices.Contains(t.Words, textOf(c.Value)):
		return fmt.Errorf("%s is never %q, it is one of %s", c.Path, textOf(c.Value), strings.Join(t.Words, ", "))
	}
	return nil
}

// step checks a step and adds the answer it keeps to what the next ones see.
func (c *check) step(path string, s Step) {
	c.conditions(path, s.Conditions)
	if s.Tool == "" {
		_, err := Duration(s.Wait)
		c.fail(path, err)
		if s.Before != "" {
			_, err := c.seen.at(s.Before)
			c.fail(path, err)
		}
		return
	}
	answer := c.call(path, s)
	switch _, taken := c.seen.Fields[s.Keep]; {
	case s.Keep == "":
	case !keepForm.MatchString(s.Keep):
		c.fail(path, fmt.Errorf("an answer cannot be kept as %q, use letters and digits", s.Keep))
	case taken || s.Keep == whole:
		c.fail(path, fmt.Errorf("the name %s is taken, keep the answer under another one", s.Keep))
	default:
		c.seen.Fields[s.Keep] = answer
	}
}

// call checks the call of a tool and gives the type of its answer.
func (c *check) call(path string, s Step) *Type {
	i := slices.IndexFunc(c.w.Tools, func(t Tool) bool { return t.Name == s.Tool })
	if i < 0 {
		c.fail(path, fmt.Errorf("%s is not connected", s.Tool))
		return AnyType
	}
	t := c.w.Tools[i]
	given := make(map[string]*Type, len(s.With))
	for _, k := range slices.Sorted(maps.Keys(s.With)) {
		got, err := c.argument(s.With[k])
		c.fail(path, err)
		if want := t.Input.Fields[k]; want != nil && want.Kind == String && err == nil && got.Words == nil {
			got = &Type{Kind: String, Of: got.Of}
		}
		given[k] = got
	}
	c.fail(path, accepts(t.Input, Record(given)))
	return t.Output(given)
}

// argument checks the values an argument uses, and gives its type.
func (c *check) argument(v any) (*Type, error) {
	switch x := v.(type) {
	case string:
		found := placeholder.FindAllStringSubmatch(x, -1)
		for _, m := range found {
			if t, err := c.seen.at(m[1]); err != nil {
				return AnyType, err
			} else if m[0] == x {
				return &Type{Kind: t.Kind, Fields: t.Fields, Open: t.Open, Item: t.Item, Of: t.Of}, nil
			}
		}
		if len(found) > 0 {
			return StringType, nil
		}
	case []any:
		for _, y := range x {
			if _, err := c.argument(y); err != nil {
				return AnyType, err
			}
		}
		return &Type{Kind: Array}, nil
	case map[string]any:
		for _, y := range x {
			if _, err := c.argument(y); err != nil {
				return AnyType, err
			}
		}
		return &Type{Kind: Object, Open: true}, nil
	}
	return typeOf(v), nil
}

// Matching a change against the published rules.

// Def is what a published rule waits for, as it is kept for matching.
type Def struct {
	Rule    string `json:"rule"`
	Version int    `json:"version"`
	Trigger
}

// Change is one change to match. Data gives what the rule sees of it, and is only asked for when a rule fits.
type Change struct {
	Kind     string
	Classes  []string
	Property string
	Data     func(ctx context.Context) (map[string]any, error)
}

// Match lists the rules a change starts.
func Match(ctx context.Context, defs []Def, c Change) ([]Def, error) {
	var out []Def
	for _, d := range defs {
		why, err := d.Misfit(ctx, c)
		if err != nil {
			return nil, err
		}
		if why == "" {
			out = append(out, d)
		}
	}
	return out, nil
}

// Misfit says why a change does not start the rule, empty when it does.
func (t Trigger) Misfit(ctx context.Context, c Change) (string, error) {
	switch {
	case !slices.Contains(t.Kinds, c.Kind):
		return "It waits for " + strings.Join(t.Kinds, " or ") + " and this is " + c.Kind + ".", nil
	case t.Property != "" && t.Property != c.Property:
		return "It waits for the property " + t.Property + ".", nil
	case t.Class != "" && !slices.Contains(c.Classes, t.Class):
		return "It waits for the class " + t.Class + ".", nil
	case len(t.Conditions) == 0:
		return "", nil
	}
	data, err := c.Data(ctx)
	if err != nil {
		return "", err
	}
	if x, ok := failing(t.Conditions, data); ok {
		return "The condition does not hold: " + x.String() + ".", nil
	}
	return "", nil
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
	// Key is the place of the step in the rule.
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
	return slices.Clone(m.entries), nil
}

// Put writes an entry over the one with the same key.
func (m *MemJournal) Put(_ context.Context, e Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := slices.IndexFunc(m.entries, func(x Entry) bool { return x.Key == e.Key }); i >= 0 {
		m.entries[i] = e
	} else {
		m.entries = append(m.entries, e)
	}
	return nil
}

// Drop forgets an entry.
func (m *MemJournal) Drop(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = slices.DeleteFunc(m.entries, func(x Entry) bool { return x.Key == key })
	return nil
}

// Running a rule. Run goes through the steps until the rule is done, has to wait, or cannot go on without a person.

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
	Until   time.Time
	// Key is the entry of the journal the run stopped at.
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
	// Tool finds a tool. One that is gone takes anything, and its call fails.
	Tool(name string) Tool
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
	now     func() time.Time
	entries map[string]Entry
	// clock is the time as the rule sees it: that of the last thing that happened. It is the same when run again.
	clock time.Time
	seen  map[string]any
}

// Run takes a checked rule as far as it goes.
func Run(ctx context.Context, rule Rule, s Start, j Journal, h Host, now func() time.Time) (Result, error) {
	es, err := j.Entries(ctx)
	if err != nil {
		return Result{}, err
	}
	r := &run{id: s.ID, host: h, journal: j, now: now, clock: s.At, seen: maps.Clone(s.Event),
		entries: make(map[string]Entry, len(es))}
	for _, e := range es {
		r.entries[e.Key] = e
	}
	for i, x := range rule.Steps {
		if _, no := failing(x.Conditions, r.seen); no {
			continue
		}
		do, key := r.call, fmt.Sprintf("/do/%d/%s", i, x.Name)
		if x.Tool == "" {
			do, key = r.wait, key+"/wait"
		}
		if res, err := do(ctx, key, x); err != nil || res.Outcome != Finished {
			return res, err
		}
	}
	return Result{Outcome: Finished}, nil
}

// tick moves the clock of the rule on.
func (r *run) tick(t time.Time) {
	if t.After(r.clock) {
		r.clock = t
	}
}

// wait stops the run until its time has come.
func (r *run) wait(ctx context.Context, key string, s Step) (Result, error) {
	e, ok := r.entries[key]
	if !ok {
		until, fault := r.until(s)
		if fault != nil {
			return Result{Outcome: Broken, Key: key, Fault: fault}, nil
		}
		e = Entry{Key: key, Status: Waiting, Until: until, At: r.now()}
		if err := r.journal.Put(ctx, e); err != nil {
			return Result{}, err
		}
	}
	if r.now().Before(e.Until) {
		return Result{Outcome: Asleep, Until: e.Until, Key: key}, nil
	}
	r.tick(e.Until)
	return Result{Outcome: Finished}, nil
}

// until is when a wait ends.
func (r *run) until(s Step) (time.Time, *Error) {
	d, err := Duration(s.Wait)
	if err != nil {
		return time.Time{}, Fault("validation", 400, "The wait has no length", err.Error())
	}
	if s.Before == "" {
		return r.clock.Add(d), nil
	}
	v := at(r.seen, s.Before)
	t, ok := momentOf(v)
	if !ok {
		return t, Fault("validation", 400, "The rule waits for a date, and there is none", s.Before+": "+textOf(v))
	}
	return t.Add(-d), nil
}

// call calls a tool, or answers from the journal when it was called before.
func (r *run) call(ctx context.Context, key string, s Step) (Result, error) {
	tool := r.host.Tool(s.Tool)
	if e, ok := r.entries[key]; ok && (e.Status != Started || !tool.Repeatable) {
		return r.ended(ctx, s, e)
	}
	with := r.arguments(s, tool)
	if err := r.host.Ready(ctx); err != nil {
		return Result{}, err
	}
	e := Entry{Key: key, Tool: s.Tool, Status: Started, With: with, At: r.now()}
	if !tool.Repeatable {
		if err := r.journal.Put(ctx, e); err != nil {
			return Result{}, err
		}
	}
	out, err := r.host.Call(ctx, Request{Run: r.id, Key: key, Tool: s.Tool, With: with})
	e.At = r.now()
	var fault *Error
	switch {
	case err == nil:
		e.Status, e.Output = Done, out
	case errors.As(err, &fault):
		e = refused(e, *fault, tool.Repeatable)
	default:
		return Result{}, err
	}
	ctx = context.WithoutCancel(ctx)
	if err := r.journal.Put(ctx, e); err != nil {
		return Result{}, err
	}
	return r.ended(ctx, s, e)
}

// arguments are the filled arguments of a step, each as text where the tool wants a text.
func (r *run) arguments(s Step, tool Tool) map[string]any {
	with := filled(tool.Default, r.seen)
	maps.Copy(with, filled(s.With, r.seen))
	for k, v := range with {
		if want := tool.Input.Fields[k]; want != nil && want.Kind == String && (v != nil || !want.Maybe) {
			with[k] = written(v)
		}
	}
	return with
}

// written is a value where a tool wants a text. A text stays as it is.
func written(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return textOf(v)
}

// refused is the entry of a call that failed. One that may be repeated is made again when nobody knows how it ended.
func refused(e Entry, f Error, twice bool) Entry {
	f.Instance = e.Key
	if f.Unsure && twice {
		f.Unsure, f.Later = false, true
	}
	e.Fault = &f
	if !f.Unsure {
		e.Status = Failed
	}
	return e
}

// ended says how the run stands after a call that the journal holds. A call that may work later is forgotten, so that
// it is made again.
func (r *run) ended(ctx context.Context, s Step, e Entry) (Result, error) {
	r.tick(e.At)
	switch {
	case e.Status == Done:
		if s.Keep != "" {
			r.seen[s.Keep] = e.Output
		}
		return Result{Outcome: Finished}, nil
	case e.Status == Failed && e.Fault.Later:
		return Result{Outcome: Later, Key: e.Key, Fault: e.Fault}, r.journal.Drop(ctx, e.Key)
	case e.Status == Failed:
		return Result{Outcome: Broken, Key: e.Key, Fault: e.Fault}, nil
	}
	return Result{Outcome: Asks, Key: e.Key, Fault: e.Fault}, nil
}

// Rules that were kept by version 0.3.0. They were Open Workflow files, in YAML with jq in it. A file that only says
// what a rule can say today is read as one. Any other is refused, and the rule has to be written again.

// ErrOld is the error of a text in the old language that says more than a rule can say today.
var ErrOld = errors.New("this automation was written in the workflow language, which argus no longer runs, " +
	"and it does more than can be carried over. Write it again")

// oldRule is a file of the old language with all that can be read. A field that is not here makes a file unreadable.
type oldRule struct {
	Document struct{ DSL, Namespace, Name, Version, Title, Summary string }
	Schedule struct {
		On struct {
			One struct {
				With struct{ Type, Class, Property, Data string }
			}
		}
	}
	Input struct{ From string }
	Do    []map[string]oldStep
}

// oldStep is a step of the old language.
type oldStep struct {
	If, Wait, Call string
	With           map[string]any
	Output         struct{ As string }
}

// The expressions of the old language that have a form today.
var (
	oldWrap    = regexp.MustCompile(`^\$\{\s*([\s\S]*?)\s*\}$`)
	oldPath    = regexp.MustCompile(`^\.([A-Za-z_]\w*(?:\.\w+)*)$`)
	oldInside  = regexp.MustCompile(`\\\(\s*\.([A-Za-z_]\w*(?:\.\w+)*)(?:\[:10\])?\s*\)`)
	oldKeep    = regexp.MustCompile(`^\$\{\s*\$input \+ \{ (\w+): \. \}\s*\}$`)
	oldCompare = regexp.MustCompile(`^\.([\w.]+) (==|!=|>|<) (null|true|false|-?[\d.]+|"(?:[^"\\]|\\.)*")$`)
	oldIndex   = regexp.MustCompile(`^\.([\w.]+) \| index\("([^"\\]+)"\)$`)
	oldLength  = regexp.MustCompile(`^\.([\w.]+) \| length > 0$`)
	oldBefore  = regexp.MustCompile(`^"PT\\\(\[\(\.([\w.]+) \| fromdateiso8601\) - (\d+) \* 86400 - now ` +
		`\| floor, 0\] \| max\)S"$`)
)

// Read reads a rule as it is kept, also one that version 0.3.0 kept.
func Read(text string) (Rule, error) {
	var out Rule
	if json.Unmarshal([]byte(text), &out) == nil {
		return out, nil
	}
	var old oldRule
	dec := yaml.NewDecoder(bytes.NewReader([]byte(text)))
	dec.KnownFields(true)
	if dec.Decode(&old) != nil || old.Input.From != "${ .[0] }" {
		return Rule{}, ErrOld
	}
	return old.rule()
}

// rule is the rule of today that does what the file did.
func (o oldRule) rule() (Rule, error) {
	d, w := o.Document, o.Schedule.On.One.With
	out := Rule{Name: d.Name, Title: d.Title, Summary: d.Summary, Trigger: Trigger{Class: w.Class,
		Property: w.Property}}
	kinds, err := regexp.Compile("^(?:" + w.Type + ")$")
	if err != nil || regexp.QuoteMeta(w.Class+w.Property) != w.Class+w.Property {
		return Rule{}, ErrOld
	}
	for _, k := range Kinds {
		if kinds.MatchString(k) {
			out.Kinds = append(out.Kinds, k)
		}
	}
	if out.Conditions, err = oldConditions(w.Data); err != nil {
		return Rule{}, err
	}
	lost := false
	for _, one := range o.Do {
		for name, s := range one {
			step, err := s.step(name)
			if err != nil || lost && step.uses() {
				return Rule{}, ErrOld
			}
			lost = lost || step.Tool != "" && step.Keep == ""
			out.Steps = append(out.Steps, step)
		}
	}
	return out, nil
}

// uses tells whether a step looks at a value. After a call whose answer was not kept, the old language looked at the
// answer, so such a rule cannot be carried over.
func (s Step) uses() bool {
	b, err := json.Marshal(s.With)
	return err != nil || len(s.Conditions) > 0 || s.Before != "" || placeholder.Match(b)
}

// step reads a step of the old language.
func (o oldStep) step(name string) (Step, error) {
	out := Step{Name: name, Wait: o.Wait}
	var err error
	if out.Conditions, err = oldConditions(o.If); err != nil {
		return out, err
	}
	if m := oldKeep.FindStringSubmatch(o.Output.As); m != nil {
		out.Keep = m[1]
	} else if o.Output.As != "" {
		return out, ErrOld
	}
	if o.Call == "" {
		return out.oldWait()
	}
	out.Tool = strings.TrimSuffix(o.Call, ":1.0.0@default")
	with := o.With
	if o.Call == "mcp" {
		if out.Tool, with, err = oldRemote(o.With); err != nil {
			return out, err
		}
	}
	v, err := oldValue(with)
	out.With, _ = v.(map[string]any)
	return out, err
}

// oldWait reads the length of a wait, which could be worked out from a date.
func (s Step) oldWait() (Step, error) {
	src := oldWrap.FindStringSubmatch(s.Wait)
	if src == nil {
		return s, nil
	}
	m := oldBefore.FindStringSubmatch(src[1])
	if m == nil {
		return s, ErrOld
	}
	s.Before, s.Wait = m[1], "P"+m[2]+"D"
	return s, nil
}

// oldRemote reads the call of a tool of an MCP server.
func oldRemote(with map[string]any) (string, map[string]any, error) {
	b, err := json.Marshal(with)
	if err != nil {
		return "", nil, ErrOld
	}
	var x struct {
		Parameters struct {
			Name      string
			Arguments map[string]any
		}
		Transport struct{ HTTP struct{ Endpoint string } }
	}
	if json.Unmarshal(b, &x) != nil {
		return "", nil, ErrOld
	}
	return RemoteTool(x.Transport.HTTP.Endpoint, x.Parameters.Name), x.Parameters.Arguments, nil
}

// oldConditions reads a condition of the old language.
func oldConditions(src string) ([]Condition, error) {
	if src == "" {
		return nil, nil
	}
	m := oldWrap.FindStringSubmatch(src)
	if m == nil {
		return nil, ErrOld
	}
	var out []Condition
	for part := range strings.SplitSeq(m[1], " and ") {
		c, ok := oldCondition(strings.Trim(part, "() "), part)
		if !ok {
			return nil, ErrOld
		}
		out = append(out, c)
	}
	return out, nil
}

// oldCondition reads one comparison. bare is without the brackets around it, and part as it was written.
func oldCondition(bare, part string) (Condition, bool) {
	if m := oldIndex.FindStringSubmatch(strings.TrimSuffix(strings.TrimPrefix(part, "("), "))") + ")"); m != nil {
		return Condition{Path: m[1], Is: Is, Value: m[2]}, true
	}
	if m := oldLength.FindStringSubmatch(bare); m != nil {
		return Condition{Path: m[1], Is: NotEmpty}, true
	}
	if m := oldPath.FindStringSubmatch(bare); m != nil && strings.HasSuffix(m[1], ".unsure") {
		return Condition{Path: m[1], Is: Is, Value: true}, true
	}
	m := oldCompare.FindStringSubmatch(bare)
	if m == nil {
		return Condition{}, false
	}
	c := Condition{Path: m[1], Is: map[string]string{"==": Is, "!=": IsNot, ">": Over, "<": Under}[m[2]]}
	if err := json.Unmarshal([]byte(m[3]), &c.Value); err != nil {
		return c, false
	}
	if c.Value == nil {
		c.Is = map[string]string{Is: Empty, IsNot: NotEmpty}[c.Is]
	}
	return c, c.Is != ""
}

// oldValue reads an argument of the old language.
func oldValue(v any) (any, error) {
	switch x := v.(type) {
	case string:
		return oldText(x)
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			var err error
			if out[i], err = oldValue(y); err != nil {
				return nil, err
			}
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, y := range x {
			var err error
			if out[k], err = oldValue(y); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return v, nil
}

// oldText reads a text, which was an expression when it was written in ${ }.
func oldText(s string) (any, error) {
	m := oldWrap.FindStringSubmatch(s)
	switch {
	case placeholder.MatchString(s):
		return nil, ErrOld
	case m == nil:
		return s, nil
	case m[1] == "." || m[1] == "{ before, after }":
		return "{" + whole + "}", nil
	}
	if p := oldPath.FindStringSubmatch(m[1]); p != nil {
		return "{" + p[1] + "}", nil
	}
	var out string
	if json.Unmarshal([]byte(oldInside.ReplaceAllString(m[1], "{$1}")), &out) != nil {
		return nil, ErrOld
	}
	return out, nil
}

// Def is what the rule waits for, once it is published as a version.
func (r Rule) Def(version int) Def {
	return Def{Rule: r.Name, Version: version, Trigger: r.Trigger}
}

// Tools lists the tools the rule calls, each once, in order.
func (r Rule) Tools() []string {
	var out []string
	for _, s := range r.Steps {
		if s.Tool != "" {
			out = append(out, s.Tool)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
