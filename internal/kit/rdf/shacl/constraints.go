// The constraint components of SHACL Core. Each one reads its parameter once and gives a check that is run on the
// value nodes of a focus node.

package shacl

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

// finding is what a check found wrong.
type finding struct {
	value   *rdf.Term
	path    *Path
	message string
}

// checker runs a constraint on a focus node and its value nodes.
type checker func(v *run, focus rdf.Term, values []rdf.Term) ([]finding, error)

// constraint is a constraint with its parameter filled in.
type constraint struct {
	name  string
	check checker
}

// component is a constraint component, by its main parameter: its name, whether the parameter may be given more than
// once, whether it needs a path, and how it is read.
type component struct {
	component  string
	many, path bool
	read       func(p *parser, s *Shape, param rdf.Term) (checker, error)
}

// helpers are the parameters that belong to another one.
var helpers = []string{"flags", "ignoredProperties", "qualifiedMinCount", "qualifiedMaxCount",
	"qualifiedValueShapesDisjoint"}

// components are all components of SHACL Core, and componentNames their parameters in order.
var (
	components     map[string]component
	componentNames []string
)

// init fills the table, which refers to functions that read shapes again.
func init() {
	components = map[string]component{
		"class":               {"Class", true, false, readClass},
		"datatype":            {"Datatype", false, false, readDatatype},
		"nodeKind":            {"NodeKind", false, false, readNodeKind},
		"minCount":            {"MinCount", false, true, readMinCount},
		"maxCount":            {"MaxCount", false, true, readMaxCount},
		"minExclusive":        {"MinExclusive", false, false, bound("more than", func(c int) bool { return c > 0 })},
		"minInclusive":        {"MinInclusive", false, false, bound("at least", func(c int) bool { return c >= 0 })},
		"maxExclusive":        {"MaxExclusive", false, false, bound("less than", func(c int) bool { return c < 0 })},
		"maxInclusive":        {"MaxInclusive", false, false, bound("at most", func(c int) bool { return c <= 0 })},
		"minLength":           {"MinLength", false, false, readMinLength},
		"maxLength":           {"MaxLength", false, false, readMaxLength},
		"pattern":             {"Pattern", false, false, readPattern},
		"languageIn":          {"LanguageIn", false, false, readLanguageIn},
		"uniqueLang":          {"UniqueLang", false, true, readUniqueLang},
		"equals":              {"Equals", true, false, readEquals},
		"disjoint":            {"Disjoint", true, false, readDisjoint},
		"lessThan":            {"LessThan", true, true, ordered("less than", func(c int) bool { return c < 0 })},
		"lessThanOrEquals":    {"LessThanOrEquals", true, true, ordered("at most", func(c int) bool { return c <= 0 })},
		"not":                 {"Not", true, false, readNot},
		"and":                 {"And", true, false, logic("all", func(n, of int) bool { return n == of })},
		"or":                  {"Or", true, false, logic("any", func(n, _ int) bool { return n > 0 })},
		"xone":                {"Xone", true, false, logic("exactly one", func(n, _ int) bool { return n == 1 })},
		"node":                {"Node", true, false, readNode},
		"qualifiedValueShape": {"Qualified", false, true, readQualified},
		"closed":              {"Closed", false, false, readClosed},
		"hasValue":            {"HasValue", true, false, readHasValue},
		"in":                  {"In", false, false, readIn},
	}
	componentNames = slices.Sorted(maps.Keys(components))
}

// each makes a check that looks at one value at a time, ok says whether a value is right.
func each(message string, ok func(v *run, n rdf.Term) (bool, error)) checker {
	return func(v *run, _ rdf.Term, values []rdf.Term) ([]finding, error) {
		var out []finding
		for _, n := range values {
			good, err := ok(v, n)
			if err != nil {
				return nil, err
			}
			if !good {
				out = append(out, finding{value: &n, message: message})
			}
		}
		return out, nil
	}
}

// count reads a parameter that is a whole number.
func count(s *Shape, param rdf.Term, what string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(param.Value, "+"))
	if err != nil || n < 0 || param.Kind != rdf.Literal || !valid(param) || kinds[param.Datatype] != number {
		return 0, problem("sh:%s of %s has to be a whole number", what, name(s.ID))
	}
	return n, nil
}

// readClass reads sh:class.
func readClass(_ *parser, _ *Shape, c rdf.Term) (checker, error) {
	return each("the value is not in the class "+name(c), func(v *run, n rdf.Term) (bool, error) {
		return v.isInstance(n, c), nil
	}), nil
}

// readDatatype reads sh:datatype. A literal whose text does not fit its datatype is wrong too.
func readDatatype(_ *parser, _ *Shape, d rdf.Term) (checker, error) {
	return each("the value is not a valid "+name(d), func(_ *run, n rdf.Term) (bool, error) {
		return n.Kind == rdf.Literal && datatypeOf(n) == d.Value && valid(n), nil
	}), nil
}

// nodeKinds say which kinds of terms each sh:nodeKind takes.
var nodeKinds = map[string][]rdf.TermKind{"IRI": {rdf.IRI}, "BlankNode": {rdf.BNode}, "Literal": {rdf.Literal},
	"BlankNodeOrIRI": {rdf.BNode, rdf.IRI}, "BlankNodeOrLiteral": {rdf.BNode, rdf.Literal},
	"IRIOrLiteral": {rdf.IRI, rdf.Literal}}

// readNodeKind reads sh:nodeKind.
func readNodeKind(_ *parser, s *Shape, k rdf.Term) (checker, error) {
	allowed, ok := nodeKinds[strings.TrimPrefix(k.Value, rdf.SH)]
	if !ok {
		return nil, problem("%s of %s is not a node kind", name(k), name(s.ID))
	}
	return each("the value is not of the kind "+name(k), func(_ *run, n rdf.Term) (bool, error) {
		return slices.Contains(allowed, n.Kind), nil
	}), nil
}

// readMinCount reads sh:minCount.
func readMinCount(_ *parser, s *Shape, param rdf.Term) (checker, error) {
	least, err := count(s, param, "minCount")
	return func(_ *run, _ rdf.Term, values []rdf.Term) ([]finding, error) {
		if len(values) >= least {
			return nil, nil
		}
		message := fmt.Sprintf("there are %d values, and at least %d are needed", len(values), least)
		return []finding{{message: message}}, nil
	}, err
}

// readMaxCount reads sh:maxCount.
func readMaxCount(_ *parser, s *Shape, param rdf.Term) (checker, error) {
	most, err := count(s, param, "maxCount")
	return func(_ *run, _ rdf.Term, values []rdf.Term) ([]finding, error) {
		if len(values) <= most {
			return nil, nil
		}
		message := fmt.Sprintf("there are %d values, and at most %d are allowed", len(values), most)
		return []finding{{message: message}}, nil
	}, err
}

// bound reads the four components that compare a value with a limit.
func bound(words string, ok func(int) bool) func(*parser, *Shape, rdf.Term) (checker, error) {
	return func(_ *parser, s *Shape, limit rdf.Term) (checker, error) {
		if _, comparable := compare(limit, limit); !comparable {
			return nil, problem("the limit %s of %s cannot be compared", name(limit), name(s.ID))
		}
		return each("the value has to be "+words+" "+name(limit), func(_ *run, n rdf.Term) (bool, error) {
			c, comparable := compare(n, limit)
			return comparable && ok(c), nil
		}), nil
	}
}

// readMinLength reads sh:minLength.
func readMinLength(_ *parser, s *Shape, param rdf.Term) (checker, error) {
	least, err := count(s, param, "minLength")
	return each("the value has to be at least "+param.Value+" characters long", func(_ *run, n rdf.Term) (bool, error) {
		return n.Kind != rdf.BNode && utf8.RuneCountInString(n.Value) >= least, nil
	}), err
}

// readMaxLength reads sh:maxLength.
func readMaxLength(_ *parser, s *Shape, param rdf.Term) (checker, error) {
	most, err := count(s, param, "maxLength")
	return each("the value has to be at most "+param.Value+" characters long", func(_ *run, n rdf.Term) (bool, error) {
		return n.Kind != rdf.BNode && utf8.RuneCountInString(n.Value) <= most, nil
	}), err
}

// readPattern reads sh:pattern with its sh:flags.
func readPattern(p *parser, s *Shape, param rdf.Term) (checker, error) {
	flags, err := p.one(s.ID, "flags")
	if err != nil {
		return nil, err
	}
	pattern, set := param.Value, ""
	if flags != nil {
		for _, f := range flags.Value {
			switch f {
			case 'i', 's', 'm':
				set += string(f)
			case 'q':
				pattern = regexp.QuoteMeta(pattern)
			case 'x':
				pattern = strings.Join(strings.Fields(pattern), "")
			default:
				return nil, problem("the flag %q of %s is not known", f, name(s.ID))
			}
		}
	}
	if set != "" {
		pattern = "(?" + set + ")" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, problem("the pattern of %s: %w", name(s.ID), err)
	}
	return each("the value does not match "+strconv.Quote(param.Value), func(_ *run, n rdf.Term) (bool, error) {
		return n.Kind != rdf.BNode && re.MatchString(n.Value), nil
	}), nil
}

// readLanguageIn reads sh:languageIn.
func readLanguageIn(p *parser, _ *Shape, head rdf.Term) (checker, error) {
	langs, err := readList(p.g, head)
	if err != nil {
		return nil, err
	}
	words := make([]string, len(langs))
	for i, l := range langs {
		words[i] = strings.ToLower(l.Value)
	}
	return each("the language is not one of "+strings.Join(words, ", "), func(_ *run, n rdf.Term) (bool, error) {
		return n.Lang != "" && slices.ContainsFunc(words, func(w string) bool {
			return strings.EqualFold(n.Lang, w) || strings.HasPrefix(strings.ToLower(n.Lang), w+"-")
		}), nil
	}), nil
}

// readUniqueLang reads sh:uniqueLang, which the recommendation switches on only when it is written "true".
func readUniqueLang(p *parser, s *Shape, param rdf.Term) (checker, error) {
	if _, err := p.flag(s.ID, "uniqueLang"); err != nil || param.Value != "true" {
		return nil, err
	}
	return func(_ *run, _ rdf.Term, values []rdf.Term) ([]finding, error) {
		seen := map[string]int{}
		for _, n := range values {
			if n.Lang != "" {
				seen[strings.ToLower(n.Lang)]++
			}
		}
		var out []finding
		for _, l := range slices.Sorted(maps.Keys(seen)) {
			if seen[l] > 1 {
				out = append(out, finding{message: "more than one value is in the language " + l})
			}
		}
		return out, nil
	}, nil
}

// readEquals reads sh:equals.
func readEquals(_ *parser, _ *Shape, prop rdf.Term) (checker, error) {
	return func(v *run, focus rdf.Term, values []rdf.Term) ([]finding, error) {
		other := v.data.Objects(focus, prop)
		var out []finding
		for _, n := range values {
			if !slices.Contains(other, n) {
				out = append(out, finding{value: &n, message: "the value is not also a value of " + name(prop)})
			}
		}
		for _, n := range other {
			if !slices.Contains(values, n) {
				out = append(out, finding{value: &n, message: "a value of " + name(prop) + " is missing here"})
			}
		}
		return out, nil
	}, nil
}

// readDisjoint reads sh:disjoint.
func readDisjoint(_ *parser, _ *Shape, prop rdf.Term) (checker, error) {
	return func(v *run, focus rdf.Term, values []rdf.Term) ([]finding, error) {
		var out []finding
		for _, n := range values {
			if v.data.Has(focus, prop, n) {
				out = append(out, finding{value: &n, message: "the value is also a value of " + name(prop)})
			}
		}
		return out, nil
	}, nil
}

// ordered reads the components that compare every value with every value of another property.
func ordered(words string, ok func(int) bool) func(*parser, *Shape, rdf.Term) (checker, error) {
	return func(_ *parser, _ *Shape, prop rdf.Term) (checker, error) {
		return func(v *run, focus rdf.Term, values []rdf.Term) ([]finding, error) {
			var out []finding
			for _, n := range values {
				for _, m := range v.data.Objects(focus, prop) {
					if c, comparable := compare(n, m); !comparable || !ok(c) {
						out = append(out, finding{value: &n,
							message: "the value has to be " + words + " " + name(m) + ", a value of " + name(prop)})
					}
				}
			}
			return out, nil
		}, nil
	}
}

// readNot reads sh:not.
func readNot(p *parser, _ *Shape, id rdf.Term) (checker, error) {
	q, err := p.shape(id)
	return each("the value conforms to a shape it must not conform to: "+name(id),
		func(v *run, n rdf.Term) (bool, error) {
			ok, err := v.conforms(q, n)
			return !ok, err
		}), err
}

// readNode reads sh:node.
func readNode(p *parser, _ *Shape, id rdf.Term) (checker, error) {
	q, err := p.shape(id)
	return each("the value does not conform to the shape "+name(id), func(v *run, n rdf.Term) (bool, error) {
		return v.conforms(q, n)
	}), err
}

// logic reads the components over a list of shapes, ok says how many of them a value has to conform to.
func logic(words string, ok func(n, of int) bool) func(*parser, *Shape, rdf.Term) (checker, error) {
	return func(p *parser, _ *Shape, head rdf.Term) (checker, error) {
		ids, err := readList(p.g, head)
		if err != nil {
			return nil, err
		}
		shapes := make([]*Shape, len(ids))
		for i, id := range ids {
			if shapes[i], err = p.shape(id); err != nil {
				return nil, err
			}
		}
		message := fmt.Sprintf("the value has to conform to %s of %d shapes", words, len(shapes))
		return each(message, func(v *run, n rdf.Term) (bool, error) {
			got, err := v.matching(shapes, n)
			return ok(got, len(shapes)), err
		}), nil
	}
}

// matching counts the shapes a node conforms to.
func (v *run) matching(shapes []*Shape, n rdf.Term) (int, error) {
	got := 0
	for _, s := range shapes {
		ok, err := v.conforms(s, n)
		if err != nil {
			return 0, err
		}
		if ok {
			got++
		}
	}
	return got, nil
}

// readClosed reads sh:closed with its sh:ignoredProperties.
func readClosed(p *parser, s *Shape, _ rdf.Term) (checker, error) {
	on, err := p.flag(s.ID, "closed")
	if err != nil || !on {
		return nil, err
	}
	allowed := map[rdf.Term]bool{}
	ignored, err := p.one(s.ID, "ignoredProperties")
	if err != nil {
		return nil, err
	}
	if ignored != nil {
		list, err := readList(p.g, *ignored)
		if err != nil {
			return nil, err
		}
		for _, t := range list {
			allowed[t] = true
		}
	}
	for _, q := range p.g.Objects(s.ID, sh("property")) {
		for _, path := range p.g.Objects(q, sh("path")) {
			allowed[path] = true
		}
	}
	return func(v *run, _ rdf.Term, values []rdf.Term) ([]finding, error) {
		var out []finding
		for _, n := range values {
			for _, t := range v.data.About(n) {
				if !allowed[t.P] {
					out = append(out, finding{value: &t.O, path: &Path{IRI: t.P},
						message: "the property " + name(t.P) + " is not allowed here"})
				}
			}
		}
		return out, nil
	}, nil
}

// readHasValue reads sh:hasValue.
func readHasValue(_ *parser, _ *Shape, want rdf.Term) (checker, error) {
	return func(_ *run, _ rdf.Term, values []rdf.Term) ([]finding, error) {
		if slices.Contains(values, want) {
			return nil, nil
		}
		return []finding{{message: "the value " + name(want) + " is missing"}}, nil
	}, nil
}

// readIn reads sh:in.
func readIn(p *parser, _ *Shape, head rdf.Term) (checker, error) {
	list, err := readList(p.g, head)
	words := make([]string, len(list))
	for i, t := range list {
		words[i] = name(t)
	}
	return each("the value is not one of "+strings.Join(words, ", "), func(_ *run, n rdf.Term) (bool, error) {
		return slices.Contains(list, n), nil
	}), err
}
