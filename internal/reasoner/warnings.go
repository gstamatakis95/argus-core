// Warnings about rules that do not go together. Each rule is fine by itself and nothing contradicts yet, but using the
// property as intended would make different things one, or contradict itself.

package reasoner

import (
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

const (
	transitive  = reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE
	symmetric   = reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC
	asymmetric  = reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC
	irreflexive = reasonerv1.Characteristic_CHARACTERISTIC_IRREFLEXIVE
	oneTarget   = reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL
	oneSource   = reasonerv1.Characteristic_CHARACTERISTIC_INVERSE_FUNCTIONAL
)

// clash is a set of characteristics that do not go together, and what comes of them, said after the property.
type clash struct {
	of   []reasonerv1.Characteristic
	text string
}

// clashes are the sets of characteristics that no property should have.
var clashes = []clash{
	{[]reasonerv1.Characteristic{symmetric, asymmetric},
		" goes both ways and never goes both ways, so any use of it is a contradiction"},
	{[]reasonerv1.Characteristic{transitive, oneTarget}, " can be followed step by step but leads to one thing at " +
		"most, so whatever comes after the first step counts as the same thing"},
	{[]reasonerv1.Characteristic{transitive, oneSource}, " can be followed step by step but starts from one thing " +
		"at most, so whatever comes before the last step counts as the same thing"},
	{[]reasonerv1.Characteristic{symmetric, transitive, irreflexive}, " goes both ways and can be followed step by " +
		"step, which links a thing to itself, but it never does that, so any use of it is a contradiction"},
}

// warnings lists the properties of the view whose characteristics do not go together, in the order they came up.
func (v *view) warnings() []*reasonerv1.Warning {
	at := map[string]map[reasonerv1.Characteristic]int{}
	var order []string
	for i, st := range v.sts {
		c := st.GetCharacteristic()
		if c == nil {
			continue
		}
		p := c.GetProperty()
		if at[p] == nil {
			at[p] = map[reasonerv1.Characteristic]int{}
			order = append(order, p)
		}
		if _, ok := at[p][c.GetCharacteristic()]; !ok {
			at[p][c.GetCharacteristic()] = i
		}
	}
	var out []*reasonerv1.Warning
	for _, p := range order {
		for _, c := range clashes {
			if because := c.among(at[p]); because != nil {
				words := []engine.Word{{Text: `"`}, {Kind: engine.Property, Text: p}, {Text: `"` + c.text}}
				out = append(out, &reasonerv1.Warning{Subject: p, Text: v.names.say(words), Because: v.told(because)})
			}
		}
	}
	return out
}

// among gives the positions of the statements that make up the clash, nil when one is missing.
func (c clash) among(have map[reasonerv1.Characteristic]int) []int {
	var out []int
	for _, want := range c.of {
		i, ok := have[want]
		if !ok {
			return nil
		}
		out = append(out, i)
	}
	return out
}

// newWarnings adds the warnings of a view that neither were there before nor are listed already.
func newWarnings(listed, before, now []*reasonerv1.Warning) []*reasonerv1.Warning {
	had := map[string]bool{}
	for _, l := range [][]*reasonerv1.Warning{listed, before} {
		for _, w := range l {
			had[w.GetSubject()+w.GetText()] = true
		}
	}
	for _, w := range now {
		if !had[w.GetSubject()+w.GetText()] {
			listed = append(listed, w)
		}
	}
	return listed
}
