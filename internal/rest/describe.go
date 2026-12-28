// One plain sentence for each op of the TBox and ABox logs (describe_op), as the history and the change set
// screens show them.

package rest

import (
	"regexp"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
)

// labeler names an id.
type labeler func(any) string

// templates word the simple op kinds: {t} is the target's label, {x} a field, {@x} the label of a field.
var templates = map[string]string{
	"rename":           "Renamed “{t}” to “{label}”",
	"set_definition":   "Rewrote the definition of “{t}”",
	"add_alias":        "Added alias “{alias}” to “{t}”",
	"remove_alias":     "Removed alias “{alias}” from “{t}”",
	"merge":            "Merged “{@source}” into “{@target}”",
	"deprecate":        "Retired “{t}”",
	"set_domain_range": "Changed what “{t}” connects",
	"set_disjoint":     "Declared “{@a}” and “{@b}” mutually exclusive",
	"set_key":          "Set the identifying property of “{t}”",
	"lock":             "Locked “{t}”",
	"unlock":           "Unlocked “{t}”",
	"_restore":         "Undid an earlier change",
	"add_entity":       "Added entity “{name}”",
	"merge_entities":   "Merged entity “{@source}” into “{@target}”",
	"retype_entity":    "Changed the class of “{t}” from “{@from}” to “{@to}”",
	"rename_entity":    "Renamed entity “{from}” to “{to}”",
	"set_aliases":      "Changed the aliases of “{t}”",
	"approve":          "Accepted a fact",
	"supersede":        "Replaced an older value with a newer one",
}

// describers word the op kinds whose sentence depends on their fields.
var describers = map[string]func(op map[string]any, t string, lab labeler) string{
	"add_class":       describeAddClass,
	"add_property":    describeAddProperty,
	"set_parent":      describeSetParent,
	"split":           describeSplit,
	"set_cardinality": describeCardinality,
	"assert":          describeAssert,
	"retract":         describeRetract,
}

var placeholder = regexp.MustCompile(`\{(@?)([a-z]+)\}`)

// fillTemplate writes a template for an op.
func fillTemplate(tpl string, op map[string]any, t string, lab labeler) string {
	return placeholder.ReplaceAllStringFunc(tpl, func(m string) string {
		p := placeholder.FindStringSubmatch(m)
		switch {
		case p[2] == "t" && p[1] == "":
			return t
		case p[1] == "@":
			return lab(op[p[2]])
		}
		return g(op, p[2])
	})
}

// describeOp is the sentence of one op.
func describeOp(op map[string]any, lab labeler) string {
	k := loose.String(op["op"])
	t := lab(firstOf(op, "target", "id", "source"))
	if f, ok := describers[k]; ok {
		return f(op, t, lab)
	}
	if tpl, ok := templates[k]; ok {
		return fillTemplate(tpl, op, t, lab)
	}
	s := strings.ReplaceAll(k, "_", " ")
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
}

// firstOf is the first truthy value of the keys, else nil.
func firstOf(op map[string]any, keys ...string) any {
	for _, k := range keys {
		if v := op[k]; v != nil && v != "" {
			return v
		}
	}
	return nil
}

// g reads a field as a person reads it.
func g(op map[string]any, k string) string {
	return loose.Show(op[k])
}

// describeAddClass words add_class.
func describeAddClass(op map[string]any, _ string, lab labeler) string {
	s := "Added class “" + g(op, "label") + "”"
	if p := op["parent"]; p != nil && p != "" {
		s += " under “" + lab(p) + "”"
	}
	return s
}

// describeAddProperty words add_property.
func describeAddProperty(op map[string]any, _ string, lab labeler) string {
	rng := g(op, "range")
	if k, ok := op["kind"]; !ok || k == "object" {
		rng = lab(op["range"])
	}
	return "Added property “" + g(op, "label") + "” from “" + lab(op["domain"]) + "” to " + rng
}

// describeSetParent words set_parent.
func describeSetParent(op map[string]any, t string, lab labeler) string {
	if p := op["parent"]; p != nil && p != "" {
		return "Moved “" + t + "” under “" + lab(p) + "”"
	}
	return "Made “" + t + "” a top-level class"
}

// describeSplit words split.
func describeSplit(op map[string]any, _ string, lab labeler) string {
	var parts []string
	into, _ := op["into"].([]any)
	for _, p := range into {
		m, _ := p.(map[string]any)
		parts = append(parts, "“"+loose.Show(m["label"])+"”")
	}
	return "Split “" + lab(op["source"]) + "” into " + strings.Join(parts, ", ")
}

// describeCardinality words set_cardinality.
func describeCardinality(op map[string]any, t string, _ labeler) string {
	if op["cardinality"] == "one" {
		return "Set “" + t + "” to hold one value"
	}
	return "Set “" + t + "” to hold many values"
}

// describeAssert words assert.
func describeAssert(op map[string]any, _ string, _ labeler) string {
	if c := op["corrects"]; c != nil && c != "" && c != false {
		return "Corrected a fact"
	}
	return "Recorded a fact"
}

// describeRetract words retract.
func describeRetract(op map[string]any, _ string, _ labeler) string {
	r := op["reason"]
	if r == nil || r == "other" {
		return "Rejected a fact"
	}
	return "Rejected a fact (" + strings.ReplaceAll(loose.Show(r), "_", " ") + ")"
}
