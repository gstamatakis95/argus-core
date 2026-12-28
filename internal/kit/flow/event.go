// The change a rule starts from, as the rule sees it: its kinds, its form and its types. A change is a CloudEvent
// with class and property as extra attributes, and the data described here.

package flow

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
)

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
func thingType(v Vocabulary, class string) *jq.Type {
	return jq.Record(map[string]*jq.Type{
		"id": {Kind: jq.String, Of: class}, "name": jq.StringType, "class": jq.OneOf(v.Classes()...),
		"classes": jq.List(jq.OneOf(v.Classes()...)),
	})
}

// valueType is the type of one value of a property.
func valueType(v Vocabulary, p Property) *jq.Type {
	switch p.Value {
	case ThingValue:
		return thingType(v, p.Range)
	case WordValue:
		if len(p.Words) > 0 {
			return jq.OneOf(p.Words...)
		}
	case NumberValue:
		return jq.NumberType
	case BoolValue:
		return jq.BoolType
	case MoneyValue:
		return jq.Record(map[string]*jq.Type{"amount": jq.NumberType, "currency": jq.StringType.Optional()})
	}
	return jq.StringType
}

// factType is the type of one side of a change of a fact.
func factType(value *jq.Type) *jq.Type {
	return jq.Record(map[string]*jq.Type{"id": jq.StringType, "value": value, "from": jq.StringType.Optional(),
		"until": jq.StringType.Optional()})
}

// FactsType is the type of the facts of a thing: a field per property, a list where there can be several.
func FactsType(v Vocabulary, class string) *jq.Type {
	out := jq.Record(map[string]*jq.Type{})
	if class == "" {
		return jq.AnyType
	}
	family := append(v.Under(class), v.Above(class)...)
	for _, p := range v.Properties() {
		if !slices.Contains(family, p.Domain) {
			continue
		}
		t := valueType(v, p)
		if p.Many {
			out.Fields[p.ID] = jq.List(t)
		} else {
			out.Fields[p.ID] = t.Optional()
		}
	}
	return out
}

// ThingsType is the type of a list of things.
func ThingsType(v Vocabulary) *jq.Type {
	return jq.List(thingType(v, ""))
}

// changeType is the type of the changes a filter lets through. It reports names the ontology does not have,
// with the field they are in.
func changeType(v Vocabulary, f *Filter) (*jq.Type, string, error) {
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
	var out *jq.Type
	for _, k := range kinds {
		if k == EntityAdded {
			if f.Property != "" {
				return nil, "property", fmt.Errorf("%s has no property", k)
			}
			out = jq.Union(out, headType(v, classes))
			continue
		}
		out = jq.Union(out, factChange(v, k, classes, props))
	}
	return out, "", nil
}

// unknown says that a name does not exist, with the closest one.
func unknown(what, name string, names []string) error {
	if near := jq.Nearest(name, names); near != "" {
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
func headType(v Vocabulary, classes []string) *jq.Type {
	class := ""
	if len(classes) == 1 {
		class = classes[0]
	}
	return jq.Record(map[string]*jq.Type{"id": jq.StringType, "kind": jq.OneOf(Kinds...), "at": jq.StringType,
		"subject": thingType(v, class)})
}

// factChange is the type of a change of a fact.
func factChange(v Vocabulary, kind string, classes []string, props []Property) *jq.Type {
	out := headType(v, classes)
	var value *jq.Type
	names := make([]string, len(props))
	for i, p := range props {
		value = jq.Union(value, valueType(v, p))
		names[i] = p.ID
	}
	if value == nil {
		value = jq.AnyType
	}
	out.Fields["property"] = jq.OneOf(names...)
	for i, side := range []string{"before", "after"} {
		out.Fields[side] = jq.NullType
		if sides[kind][i] {
			out.Fields[side] = factType(value)
		}
	}
	return out
}
