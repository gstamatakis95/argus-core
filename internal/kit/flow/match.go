// Matching a change against the published rules. A set is made once per revision and is then only read, so matching
// takes no lock. Rules on one property are found by its name, so a change only meets the rules that may want it.

package flow

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jq"
)

// patience is how long one condition may take while a change is being saved.
const patience = 50 * time.Millisecond

// Change is one change to match. Data gives what the rule sees of it, and is only asked for when a rule fits.
type Change struct {
	Kind     string
	Classes  []string
	Property string
	At       time.Time
	Data     func(ctx context.Context) (map[string]any, error)
}

// Hit is a rule that a change starts. Fault is set when its condition could not be worked out.
type Hit struct {
	Rule    string
	Version int
	Fault   string
}

// Set is a set of published rules.
type Set struct {
	byProperty map[string][]*matcher
	others     []*matcher
}

// matcher is one filter, ready to match.
type matcher struct {
	def                   Def
	kind, class, property *regexp.Regexp
	when                  *jq.Expr
}

// NewSet makes a set of rules.
func NewSet(defs []Def) (*Set, error) {
	s := &Set{byProperty: map[string][]*matcher{}}
	for _, d := range defs {
		m := &matcher{def: d}
		var err error
		for _, x := range []struct {
			text string
			to   **regexp.Regexp
		}{{d.Type, &m.kind}, {d.Class, &m.class}, {d.Property, &m.property}} {
			if x.text == "" {
				continue
			}
			if *x.to, err = pattern(x.text); err != nil {
				return nil, fmt.Errorf("rule %s: %w", d.Rule, err)
			}
		}
		if d.When != "" {
			if m.when, err = jq.Compile(d.When, jq.AnyType, nil); err != nil {
				return nil, fmt.Errorf("rule %s: %w", d.Rule, err)
			}
		}
		if d.Property != "" && plainName(d.Property) {
			s.byProperty[d.Property] = append(s.byProperty[d.Property], m)
		} else {
			s.others = append(s.others, m)
		}
	}
	return s, nil
}

// Empty tells whether there is no rule in the set.
func (s *Set) Empty() bool {
	return s == nil || len(s.byProperty) == 0 && len(s.others) == 0
}

// Match lists the rules a change starts, each once.
func (s *Set) Match(ctx context.Context, c Change) ([]Hit, error) {
	if s == nil {
		return nil, nil
	}
	var hits []Hit
	var data map[string]any
	for _, m := range slices.Concat(s.byProperty[c.Property], s.others) {
		if !m.fits(c) || slices.ContainsFunc(hits, func(h Hit) bool { return h.Rule == m.def.Rule }) {
			continue
		}
		hit := Hit{Rule: m.def.Rule, Version: m.def.Version}
		if m.when != nil {
			if data == nil {
				var err error
				if data, err = c.Data(ctx); err != nil {
					return nil, err
				}
			}
			ok, err := m.holds(ctx, data, c.At)
			if err != nil {
				hit.Fault = err.Error()
			} else if !ok {
				continue
			}
		}
		hits = append(hits, hit)
	}
	return hits, nil
}

// fits tells whether a change is of the kind, class and property of the filter. A rule on a class also covers the
// classes below it.
func (m *matcher) fits(c Change) bool {
	return m.kind.MatchString(c.Kind) && (m.property == nil || m.property.MatchString(c.Property)) &&
		(m.class == nil || slices.ContainsFunc(c.Classes, m.class.MatchString))
}

// holds works out the condition of the filter.
func (m *matcher) holds(ctx context.Context, data map[string]any, at time.Time) (bool, error) {
	ctx, stop := context.WithTimeout(ctx, patience)
	defer stop()
	v, err := m.when.Run(ctx, data, nil, at)
	return jq.True(v), err
}

// Reason says for one filter of a rule whether a change starts it, and when not, what did not fit.
type Reason struct {
	Rule    string
	Version int
	Starts  bool
	Why     string
}

// Explain says for every filter of the set whether a change starts it.
func (s *Set) Explain(ctx context.Context, c Change) ([]Reason, error) {
	var out []Reason
	data, err := c.Data(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range s.all() {
		r := Reason{Rule: m.def.Rule, Version: m.def.Version, Why: m.misfit(c)}
		if r.Why == "" && m.when != nil {
			ok, err := m.holds(ctx, data, c.At)
			if err != nil {
				r.Why = "The condition could not be worked out: " + err.Error()
			} else if !ok {
				r.Why = "The condition does not hold: " + m.def.When
			}
		}
		r.Starts = r.Why == ""
		out = append(out, r)
	}
	return out, nil
}

// all lists the filters by rule.
func (s *Set) all() []*matcher {
	if s == nil {
		return nil
	}
	out := slices.Clone(s.others)
	for _, ms := range s.byProperty {
		out = append(out, ms...)
	}
	slices.SortStableFunc(out, func(a, b *matcher) int { return strings.Compare(a.def.Rule, b.def.Rule) })
	return out
}

// misfit says which part of the filter a change does not fit, empty when it fits.
func (m *matcher) misfit(c Change) string {
	switch {
	case !m.kind.MatchString(c.Kind):
		return "It waits for " + m.def.Type + " and this is " + c.Kind + "."
	case m.property != nil && !m.property.MatchString(c.Property):
		return "It waits for the property " + m.def.Property + "."
	case m.class != nil && !slices.ContainsFunc(c.Classes, m.class.MatchString):
		return "It waits for the class " + m.def.Class + "."
	}
	return ""
}
