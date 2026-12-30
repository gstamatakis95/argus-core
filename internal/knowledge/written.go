// What people and programs may write into the graph by hand: names and values of a sensible length, the ways of putting
// a statement that there are, and classes and properties that are in use.

package knowledge

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
)

const (
	maxName  = 300
	maxValue = 10_000
)

// Stances are the ways a source can put a statement, the values of an assertion status.
var Stances = []string{"asserted", "negated", "hypothetical", "requested"}

// CheckNames refuses names of things that are too long or hold a character no database takes.
func CheckNames(names ...string) error {
	for _, n := range names {
		if err := checkText("name", n, maxName); err != nil {
			return err
		}
	}
	return nil
}

// checkText refuses a text that is too long or holds a zero byte.
func checkText(what, s string, most int) error {
	if utf8.RuneCountInString(s) > most {
		return fault.Invalid("a %s has at most %d characters", what, most)
	}
	if strings.ContainsRune(s, 0) {
		return fault.Invalid("a %s holds no zero byte", what)
	}
	return nil
}

// CheckValue refuses a value that is missing or too long.
func CheckValue(v any) error {
	if v == nil || v == "" {
		return fault.Invalid("a value is required")
	}
	return checkText("value", loose.Show(v), maxValue)
}

// CheckStance refuses an assertion status that does not exist.
func CheckStance(s string) error {
	if !slices.Contains(Stances, s) {
		return fault.Invalid("an assertion status is one of %s, not %q", strings.Join(Stances, ", "), s)
	}
	return nil
}

// checkInUse refuses a class or property that was retired.
func checkInUse(label, status string) error {
	if status == "deprecated" {
		return fault.Invalid("“%s” is retired, choose one that is in use", label)
	}
	return nil
}

// CheckClass refuses a class that does not exist or was retired.
func CheckClass(o Ontology, id string) error {
	c, ok := o.Class(id)
	if !ok {
		return fault.Missing(id)
	}
	return checkInUse(c.Label, c.Status)
}

// CheckProperty refuses a property that does not exist or was retired.
func CheckProperty(o Ontology, id string) error {
	p, ok := o.Property(id)
	if !ok {
		return fault.Missing(id)
	}
	return checkInUse(p.Label, p.Status)
}
