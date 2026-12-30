// Shacl validates RDF data against SHACL Core shapes: every target, path and constraint of the W3C
// recommendation, with severities, messages and deactivated shapes. The W3C test suite runs against it. What goes
// beyond Core (SPARQL constraints, rules, custom components) and shapes that refer to themselves are refused with an
// error, never ignored, so a report always covers everything the shapes ask for.

package rdf

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
)

// Severities of a result.
const (
	violation = SH + "Violation"
	warning   = SH + "Warning"
	info      = SH + "Info"
)

// errShapes marks shapes that are not valid SHACL Core.
var errShapes = errors.New("shapes")

// ErrTooMuch marks a validation that was stopped because it needs too many checks.
var ErrTooMuch = fault.TooLarge("the validation needs too many checks, use fewer targets or simpler shapes")

// maxChecks bounds the constraint checks of one validation.
const maxChecks = 5_000_000

// ShapeResult is one thing that does not conform.
type ShapeResult struct {
	Focus     Term
	Path      *ShapePath
	Value     *Term
	Shape     Term
	Component string
	Severity  string
	Message   string
}

// ShapeReport is the outcome of a validation. Focused counts the pairs of a shape and a node it was checked on.
type ShapeReport struct {
	Results []ShapeResult
	Focused int
}

// Conforms tells whether nothing was found.
func (r *ShapeReport) Conforms() bool {
	return len(r.Results) == 0
}

// run is one validation.
type run struct {
	ctx    context.Context
	data   *Graph
	preds  map[Term][]Triple
	holds  map[check]bool
	checks int
}

// check is a shape on a node.
type check struct {
	shape *Shape
	node  Term
}

// ValidateShapes checks data against shapes. only, when set, limits which focus nodes are checked.
func ValidateShapes(ctx context.Context, data *Graph, shapes *Shapes, only func(Term) bool) (*ShapeReport, error) {
	v := &run{ctx: ctx, data: data, preds: map[Term][]Triple{},
		holds: map[check]bool{}}
	for _, t := range data.Triples() {
		v.preds[t.P] = append(v.preds[t.P], t)
	}
	rep := &ShapeReport{}
	for _, s := range shapes.targeted {
		for _, n := range v.targets(s) {
			if only != nil && !only(n) {
				continue
			}
			rep.Focused++
			rs, err := v.shape(s, n)
			if err != nil {
				return nil, err
			}
			rep.Results = append(rep.Results, rs...)
		}
	}
	slices.SortStableFunc(rep.Results, compareResults)
	return rep, nil
}

// compareResults orders results by focus node, path, component and value.
func compareResults(a, b ShapeResult) int {
	return cmp.Or(strings.Compare(a.Focus.Value, b.Focus.Value), strings.Compare(a.Path.String(), b.Path.String()),
		strings.Compare(a.Component, b.Component), strings.Compare(a.Message, b.Message))
}

// targets lists the focus nodes of a shape, each once.
func (v *run) targets(s *Shape) []Term {
	out := slices.Clone(s.nodes)
	for _, c := range s.classes {
		for sub := range v.below(c) {
			out = append(out, v.data.Subjects(rdfType, sub)...)
		}
	}
	for _, p := range s.subjectsOf {
		for _, t := range v.preds[p] {
			out = append(out, t.S)
		}
	}
	for _, p := range s.objectsOf {
		for _, t := range v.preds[p] {
			out = append(out, t.O)
		}
	}
	return unique(out)
}

// below is a class and everything under it by rdfs:subClassOf in the data.
func (v *run) below(c Term) map[Term]bool {
	seen := map[Term]bool{c: true}
	for todo := []Term{c}; len(todo) > 0; {
		next := todo[0]
		todo = todo[1:]
		for _, s := range v.data.Subjects(subClassOf, next) {
			if !seen[s] {
				seen[s] = true
				todo = append(todo, s)
			}
		}
	}
	return seen
}

// isInstance tells whether a node has a class, or one below it.
func (v *run) isInstance(n, c Term) bool {
	if n.Kind == Literal {
		return false
	}
	seen := map[Term]bool{}
	for todo := v.data.Objects(n, rdfType); len(todo) > 0; {
		t := todo[0]
		todo = todo[1:]
		if t == c {
			return true
		}
		if !seen[t] {
			seen[t] = true
			todo = append(todo, v.data.Objects(t, subClassOf)...)
		}
	}
	return false
}

// unique drops repeated terms, keeping the first.
func unique(in []Term) []Term {
	seen := make(map[Term]bool, len(in))
	out := in[:0:0]
	for _, t := range in {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// shape checks one focus node against a shape.
func (v *run) shape(s *Shape, focus Term) ([]ShapeResult, error) {
	if s.Deactivated {
		return nil, nil
	}
	values := []Term{focus}
	if s.Path != nil {
		values = s.Path.values(v, focus)
	}
	var out []ShapeResult
	for _, c := range s.constraints {
		v.checks += 1 + len(values)
		if v.checks > maxChecks {
			return nil, ErrTooMuch
		}
		if err := v.ctx.Err(); err != nil {
			return nil, err
		}
		found, err := c.check(v, focus, values)
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			out = append(out, s.result(focus, c, f))
		}
	}
	for _, p := range s.properties {
		for _, n := range values {
			rs, err := v.shape(p, n)
			if err != nil {
				return nil, err
			}
			out = append(out, rs...)
		}
	}
	return out, nil
}

// result writes a finding as a result of the shape.
func (s *Shape) result(focus Term, c constraint, f finding) ShapeResult {
	r := ShapeResult{Focus: focus, Path: s.Path, Value: f.value, Shape: s.ID, Severity: s.Severity, Message: s.Message,
		Component: SH + c.name + "ConstraintComponent"}
	if f.path != nil {
		r.Path = f.path
	}
	if r.Message == "" {
		r.Message = f.message
	}
	return r
}

// conforms tells whether a node conforms to a shape, remembering the answer.
func (v *run) conforms(s *Shape, n Term) (bool, error) {
	key := check{s, n}
	if ok, known := v.holds[key]; known {
		return ok, nil
	}
	rs, err := v.shape(s, n)
	if err != nil {
		return false, err
	}
	v.holds[key] = len(rs) == 0
	return len(rs) == 0, nil
}

// problem is an error in the shapes.
func problem(format string, args ...any) error {
	return fmt.Errorf("%w: %w", errShapes, fmt.Errorf(format, args...))
}

// The constraint components of SHACL Core. Each one reads its parameter once and gives a check that is run on the
// value nodes of a focus node.

// finding is what a check found wrong.
type finding struct {
	value   *Term
	path    *ShapePath
	message string
}

// checker runs a constraint on a focus node and its value nodes.
type checker func(v *run, focus Term, values []Term) ([]finding, error)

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
	read       func(p *parser, s *Shape, param Term) (checker, error)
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
func each(message string, ok func(v *run, n Term) (bool, error)) checker {
	return func(v *run, _ Term, values []Term) ([]finding, error) {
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
func count(s *Shape, param Term, what string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(param.Value, "+"))
	if err != nil || n < 0 || param.Kind != Literal || !valid(param) || kinds[param.Datatype] != number {
		return 0, problem("sh:%s of %s has to be a whole number", what, name(s.ID))
	}
	return n, nil
}

// readClass reads sh:class.
func readClass(_ *parser, _ *Shape, c Term) (checker, error) {
	return each("the value is not in the class "+name(c), func(v *run, n Term) (bool, error) {
		return v.isInstance(n, c), nil
	}), nil
}

// readDatatype reads sh:datatype. A literal whose text does not fit its datatype is wrong too.
func readDatatype(_ *parser, _ *Shape, d Term) (checker, error) {
	return each("the value is not a valid "+name(d), func(_ *run, n Term) (bool, error) {
		return n.Kind == Literal && datatypeOf(n) == d.Value && valid(n), nil
	}), nil
}

// nodeKinds say which kinds of terms each sh:nodeKind takes.
var nodeKinds = map[string][]TermKind{"IRI": {IRI}, "BlankNode": {BNode}, "Literal": {Literal},
	"BlankNodeOrIRI": {BNode, IRI}, "BlankNodeOrLiteral": {BNode, Literal},
	"IRIOrLiteral": {IRI, Literal}}

// readNodeKind reads sh:nodeKind.
func readNodeKind(_ *parser, s *Shape, k Term) (checker, error) {
	allowed, ok := nodeKinds[strings.TrimPrefix(k.Value, SH)]
	if !ok {
		return nil, problem("%s of %s is not a node kind", name(k), name(s.ID))
	}
	return each("the value is not of the kind "+name(k), func(_ *run, n Term) (bool, error) {
		return slices.Contains(allowed, n.Kind), nil
	}), nil
}

// readMinCount reads sh:minCount.
func readMinCount(_ *parser, s *Shape, param Term) (checker, error) {
	least, err := count(s, param, "minCount")
	return func(_ *run, _ Term, values []Term) ([]finding, error) {
		if len(values) >= least {
			return nil, nil
		}
		message := fmt.Sprintf("there are %d values, and at least %d are needed", len(values), least)
		return []finding{{message: message}}, nil
	}, err
}

// readMaxCount reads sh:maxCount.
func readMaxCount(_ *parser, s *Shape, param Term) (checker, error) {
	most, err := count(s, param, "maxCount")
	return func(_ *run, _ Term, values []Term) ([]finding, error) {
		if len(values) <= most {
			return nil, nil
		}
		message := fmt.Sprintf("there are %d values, and at most %d are allowed", len(values), most)
		return []finding{{message: message}}, nil
	}, err
}

// bound reads the four components that compare a value with a limit.
func bound(words string, ok func(int) bool) func(*parser, *Shape, Term) (checker, error) {
	return func(_ *parser, s *Shape, limit Term) (checker, error) {
		if _, comparable := compare(limit, limit); !comparable {
			return nil, problem("the limit %s of %s cannot be compared", name(limit), name(s.ID))
		}
		return each("the value has to be "+words+" "+name(limit), func(_ *run, n Term) (bool, error) {
			c, comparable := compare(n, limit)
			return comparable && ok(c), nil
		}), nil
	}
}

// readMinLength reads sh:minLength.
func readMinLength(_ *parser, s *Shape, param Term) (checker, error) {
	least, err := count(s, param, "minLength")
	return each("the value has to be at least "+param.Value+" characters long", func(_ *run, n Term) (bool, error) {
		return n.Kind != BNode && utf8.RuneCountInString(n.Value) >= least, nil
	}), err
}

// readMaxLength reads sh:maxLength.
func readMaxLength(_ *parser, s *Shape, param Term) (checker, error) {
	most, err := count(s, param, "maxLength")
	return each("the value has to be at most "+param.Value+" characters long", func(_ *run, n Term) (bool, error) {
		return n.Kind != BNode && utf8.RuneCountInString(n.Value) <= most, nil
	}), err
}

// readPattern reads sh:pattern with its sh:flags.
func readPattern(p *parser, s *Shape, param Term) (checker, error) {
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
	return each("the value does not match "+strconv.Quote(param.Value), func(_ *run, n Term) (bool, error) {
		return n.Kind != BNode && re.MatchString(n.Value), nil
	}), nil
}

// readLanguageIn reads sh:languageIn.
func readLanguageIn(p *parser, _ *Shape, head Term) (checker, error) {
	langs, err := readList(p.g, head)
	if err != nil {
		return nil, err
	}
	words := make([]string, len(langs))
	for i, l := range langs {
		words[i] = strings.ToLower(l.Value)
	}
	return each("the language is not one of "+strings.Join(words, ", "), func(_ *run, n Term) (bool, error) {
		return n.Lang != "" && slices.ContainsFunc(words, func(w string) bool {
			return strings.EqualFold(n.Lang, w) || strings.HasPrefix(strings.ToLower(n.Lang), w+"-")
		}), nil
	}), nil
}

// readUniqueLang reads sh:uniqueLang, which the recommendation switches on only when it is written "true".
func readUniqueLang(p *parser, s *Shape, param Term) (checker, error) {
	if _, err := p.flag(s.ID, "uniqueLang"); err != nil || param.Value != "true" {
		return nil, err
	}
	return func(_ *run, _ Term, values []Term) ([]finding, error) {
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
func readEquals(_ *parser, _ *Shape, prop Term) (checker, error) {
	return func(v *run, focus Term, values []Term) ([]finding, error) {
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
func readDisjoint(_ *parser, _ *Shape, prop Term) (checker, error) {
	return func(v *run, focus Term, values []Term) ([]finding, error) {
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
func ordered(words string, ok func(int) bool) func(*parser, *Shape, Term) (checker, error) {
	return func(_ *parser, _ *Shape, prop Term) (checker, error) {
		return func(v *run, focus Term, values []Term) ([]finding, error) {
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
func readNot(p *parser, _ *Shape, id Term) (checker, error) {
	q, err := p.shape(id)
	return each("the value conforms to a shape it must not conform to: "+name(id),
		func(v *run, n Term) (bool, error) {
			ok, err := v.conforms(q, n)
			return !ok, err
		}), err
}

// readNode reads sh:node.
func readNode(p *parser, _ *Shape, id Term) (checker, error) {
	q, err := p.shape(id)
	return each("the value does not conform to the shape "+name(id), func(v *run, n Term) (bool, error) {
		return v.conforms(q, n)
	}), err
}

// logic reads the components over a list of shapes, ok says how many of them a value has to conform to.
func logic(words string, ok func(n, of int) bool) func(*parser, *Shape, Term) (checker, error) {
	return func(p *parser, _ *Shape, head Term) (checker, error) {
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
		return each(message, func(v *run, n Term) (bool, error) {
			got, err := v.matching(shapes, n)
			return ok(got, len(shapes)), err
		}), nil
	}
}

// matching counts the shapes a node conforms to.
func (v *run) matching(shapes []*Shape, n Term) (int, error) {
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
func readClosed(p *parser, s *Shape, _ Term) (checker, error) {
	on, err := p.flag(s.ID, "closed")
	if err != nil || !on {
		return nil, err
	}
	allowed := map[Term]bool{}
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
	return func(v *run, _ Term, values []Term) ([]finding, error) {
		var out []finding
		for _, n := range values {
			for _, t := range v.data.About(n) {
				if !allowed[t.P] {
					out = append(out, finding{value: &t.O, path: &ShapePath{IRI: t.P},
						message: "the property " + name(t.P) + " is not allowed here"})
				}
			}
		}
		return out, nil
	}, nil
}

// readHasValue reads sh:hasValue.
func readHasValue(_ *parser, _ *Shape, want Term) (checker, error) {
	return func(_ *run, _ Term, values []Term) ([]finding, error) {
		if slices.Contains(values, want) {
			return nil, nil
		}
		return []finding{{message: "the value " + name(want) + " is missing"}}, nil
	}, nil
}

// readIn reads sh:in.
func readIn(p *parser, _ *Shape, head Term) (checker, error) {
	list, err := readList(p.g, head)
	words := make([]string, len(list))
	for i, t := range list {
		words[i] = name(t)
	}
	return each("the value is not one of "+strings.Join(words, ", "), func(_ *run, n Term) (bool, error) {
		return slices.Contains(list, n), nil
	}), err
}

// Literals: whether their text fits their datatype, and how two of them compare.

// kind groups datatypes that compare with each other.
type kind int

// The kinds. Zero is for datatypes without an order here.
const (
	_ kind = iota
	number
	float
	text
	truth
	moment
	day
	clock
)

// kinds gives the kind of every datatype that has an order.
var kinds = map[string]kind{"": text, XSD + "string": text, XSD + "decimal": number, XSD + "float": float,
	XSD + "double": float, XSD + "boolean": truth, XSD + "dateTime": moment,
	XSD + "dateTimeStamp": moment, XSD + "date": day, XSD + "time": clock}

// forms are the texts of the datatypes that a pattern describes.
var forms = map[string]*regexp.Regexp{
	"decimal":    XSDDecimal,
	"float":      XSDFloat,
	"double":     XSDFloat,
	"boolean":    regexp.MustCompile(`^(true|false|1|0)$`),
	"gYear":      regexp.MustCompile(`^-?([1-9]\d{3,}|0\d{3})` + XSDZone),
	"gYearMonth": regexp.MustCompile(`^-?([1-9]\d{3,}|0\d{3})-(0[1-9]|1[0-2])` + XSDZone),
	"gMonth":     regexp.MustCompile(`^--(0[1-9]|1[0-2])` + XSDZone),
	"gDay":       regexp.MustCompile(`^---(0[1-9]|[12]\d|3[01])` + XSDZone),
	"gMonthDay":  regexp.MustCompile(`^--(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])` + XSDZone),
	"duration": regexp.MustCompile(
		`^-?P((\d+Y)?(\d+M)?(\d+D)?)(T(\d+H)?(\d+M)?(\d+(\.\d+)?S)?)?$`),
	"hexBinary":     regexp.MustCompile(`^([0-9a-fA-F]{2})*$`),
	"dateTimeStamp": regexp.MustCompile(`(Z|[+-]\d\d:\d\d)$`),
	"language":      XSDLanguage,
}

// init adds the whole-number datatypes to the kinds.
func init() {
	for n := range XSDIntegers {
		kinds[XSD+n] = number
	}
}

// datatypeOf is the datatype of a literal, also when it is implied.
func datatypeOf(t Term) string {
	switch {
	case t.Lang != "":
		return RDF + "langString"
	case t.Datatype == "":
		return XSD + "string"
	}
	return t.Datatype
}

// boolean reads a literal as true or false.
func boolean(t Term) (value, ok bool) {
	if t.Datatype != XSD+"boolean" {
		return false, false
	}
	return t.Value == "true" || t.Value == "1", forms["boolean"].MatchString(t.Value)
}

// valid tells whether a literal's text fits its datatype. Datatypes that are not known are not checked.
func valid(t Term) bool {
	n, ok := strings.CutPrefix(t.Datatype, XSD)
	if !ok {
		return true
	}
	if limits, whole := XSDIntegers[n]; whole {
		v, ok := new(big.Int).SetString(strings.TrimPrefix(t.Value, "+"), 10)
		return ok && XSDWhole.MatchString(t.Value) && inside(v, limits)
	}
	if re, ok := forms[n]; ok && !re.MatchString(t.Value) {
		return false
	}
	if n == "duration" {
		return !strings.HasSuffix(t.Value, "P") && !strings.HasSuffix(t.Value, "T")
	}
	if k := kinds[t.Datatype]; k == moment || k == day || k == clock {
		_, _, ok := timeOf(t)
		return ok
	}
	return true
}

// inside tells whether a whole number is within the limits of its datatype.
func inside(v *big.Int, limits [2]string) bool {
	for i, l := range limits {
		if l == "" {
			continue
		}
		limit, _ := new(big.Int).SetString(l, 10)
		if c := v.Cmp(limit); i == 0 && c < 0 || i == 1 && c > 0 {
			return false
		}
	}
	return true
}

// timeOf reads a date or time, and tells whether it has a zone.
func timeOf(t Term) (at *big.Rat, zoned, ok bool) {
	return XSDTime(strings.TrimPrefix(t.Datatype, XSD), t.Value)
}

// compare orders two literals. They are not comparable when their datatypes do not go together, when the text of one
// does not fit, or when only one of two times has a zone.
func compare(a, b Term) (int, bool) {
	for _, t := range []Term{a, b} {
		if t.Kind != Literal || t.Lang != "" || !valid(t) {
			return 0, false
		}
	}
	ka, kb := kinds[a.Datatype], kinds[b.Datatype]
	if (ka == number || ka == float) && (kb == number || kb == float) {
		return compareNumbers(a, b, ka == float || kb == float)
	}
	if ka != kb {
		return 0, false
	}
	switch ka {
	case text:
		return strings.Compare(a.Value, b.Value), true
	case truth:
		x, _ := boolean(a)
		y, _ := boolean(b)
		return strings.Compare(strconv.FormatBool(x), strconv.FormatBool(y)), true
	case moment, day, clock:
		x, zx, _ := timeOf(a)
		y, zy, _ := timeOf(b)
		return x.Cmp(y), zx == zy
	}
	return 0, false
}

// compareNumbers orders two numbers: exactly, or as floats when one of them is a float.
func compareNumbers(a, b Term, floats bool) (int, bool) {
	if !floats {
		x, okX := new(big.Rat).SetString(a.Value)
		y, okY := new(big.Rat).SetString(b.Value)
		if !okX || !okY {
			return 0, false
		}
		return x.Cmp(y), true
	}
	x, errX := strconv.ParseFloat(a.Value, 64)
	y, errY := strconv.ParseFloat(b.Value, 64)
	if errX != nil && math.Abs(x) != math.Inf(1) || errY != nil && math.Abs(y) != math.Inf(1) ||
		math.IsNaN(x) || math.IsNaN(y) {
		return 0, false
	}
	switch {
	case x < y:
		return -1, true
	case x > y:
		return 1, true
	}
	return 0, true
}

// Property paths: reading them from a shapes graph, following them and writing them in SPARQL's notation.

// maxNesting bounds paths inside paths and shapes inside shapes.
const maxNesting = 100

// ShapePath is a property path. Op is empty for a single predicate, else one of ^ / | * + ?.
type ShapePath struct {
	Op    string
	IRI   Term
	Parts []*ShapePath
}

// pathOps are the predicates that make a path of one other path.
var pathOps = map[string]string{"inversePath": "^", "zeroOrMorePath": "*", "oneOrMorePath": "+", "zeroOrOnePath": "?"}

// readPath reads a path node.
func readPath(g *Graph, n Term, depth int) (*ShapePath, error) {
	if depth > maxNesting {
		return nil, problem("a path is nested too deep or contains itself")
	}
	if n.Kind == IRI && n != rdfNil {
		return &ShapePath{IRI: n}, nil
	}
	if _, ok := g.Value(n, I(RDF+"first")); ok {
		return readParts(g, n, "/", depth)
	}
	if alt, ok := g.Value(n, sh("alternativePath")); ok {
		return readParts(g, alt, "|", depth)
	}
	for name, op := range pathOps {
		if inner, ok := g.Value(n, sh(name)); ok {
			p, err := readPath(g, inner, depth+1)
			return &ShapePath{Op: op, Parts: []*ShapePath{p}}, err
		}
	}
	return nil, problem("%s is not a path", name(n))
}

// readParts reads the paths of a sequence or an alternative.
func readParts(g *Graph, head Term, op string, depth int) (*ShapePath, error) {
	items, err := readList(g, head)
	if err != nil {
		return nil, err
	}
	if len(items) < 2 {
		return nil, problem("a sequence or alternative path needs two members")
	}
	out := &ShapePath{Op: op}
	for _, i := range items {
		p, err := readPath(g, i, depth+1)
		if err != nil {
			return nil, err
		}
		out.Parts = append(out.Parts, p)
	}
	return out, nil
}

// readList reads an RDF list that has to be well formed.
func readList(g *Graph, head Term) ([]Term, error) {
	var out []Term
	seen := map[Term]bool{}
	for n := head; n != rdfNil; {
		first, rest := g.Objects(n, I(RDF+"first")), g.Objects(n, I(RDF+"rest"))
		if len(first) != 1 || len(rest) != 1 || seen[n] {
			return nil, problem("%s is not a list", name(head))
		}
		seen[n] = true
		out = append(out, first[0])
		n = rest[0]
	}
	return out, nil
}

// values lists the nodes a path leads to, each once.
func (p *ShapePath) values(v *run, from Term) []Term {
	switch p.Op {
	case "":
		return v.data.Objects(from, p.IRI)
	case "^":
		return p.Parts[0].back(v, from)
	}
	return p.follow(from, func(q *ShapePath, n Term) []Term { return q.values(v, n) }, false)
}

// back lists the nodes a path leads from to reach a node.
func (p *ShapePath) back(v *run, to Term) []Term {
	switch p.Op {
	case "":
		return v.data.Subjects(p.IRI, to)
	case "^":
		return p.Parts[0].values(v, to)
	}
	return p.follow(to, func(q *ShapePath, n Term) []Term { return q.back(v, n) }, true)
}

// follow walks a composed path with one step function, from the last part to the first when reversed.
func (p *ShapePath) follow(from Term, step func(*ShapePath, Term) []Term, reversed bool) []Term {
	at := []Term{from}
	switch p.Op {
	case "/":
		for i := range p.Parts {
			q := p.Parts[i]
			if reversed {
				q = p.Parts[len(p.Parts)-1-i]
			}
			var next []Term
			for _, n := range at {
				next = append(next, step(q, n)...)
			}
			at = unique(next)
		}
		return at
	case "|":
		var out []Term
		for _, q := range p.Parts {
			out = append(out, step(q, from)...)
		}
		return unique(out)
	case "?":
		return unique(append(at, step(p.Parts[0], from)...))
	case "+":
		at = step(p.Parts[0], from)
	}
	seen := map[Term]bool{}
	var out []Term
	for len(at) > 0 {
		n := at[0]
		at = at[1:]
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
			at = append(at, step(p.Parts[0], n)...)
		}
	}
	return out
}

// String writes the path in SPARQL's notation, with full IRIs.
func (p *ShapePath) String() string {
	return p.Words(func(t Term) string { return "<" + t.Value + ">" })
}

// Words writes the path in SPARQL's notation, with a name for every predicate.
func (p *ShapePath) Words(name func(Term) string) string {
	if p == nil {
		return ""
	}
	if p.Op == "" {
		return name(p.IRI)
	}
	parts := make([]string, len(p.Parts))
	for i, q := range p.Parts {
		parts[i] = q.Words(name)
		if len(q.Parts) > 0 {
			parts[i] = "(" + parts[i] + ")"
		}
	}
	switch p.Op {
	case "^":
		return "^" + parts[0]
	case "/", "|":
		return strings.Join(parts, p.Op)
	}
	return parts[0] + p.Op
}

// Qualified value shapes: how many values have to conform to a shape.

// qualified is a qualified value shape. A limit that is not given is negative.
type qualified struct {
	shape    *Shape
	siblings []*Shape
	min, max int
}

// readQualified reads sh:qualifiedValueShape with its counts. Its two counts are components of their own, so the
// constraints are added to the shape here.
func readQualified(p *parser, s *Shape, id Term) (checker, error) {
	q := &qualified{}
	var err error
	if q.shape, err = p.shape(id); err != nil {
		return nil, err
	}
	if q.min, err = p.limit(s, "qualifiedMinCount"); err != nil {
		return nil, err
	}
	if q.max, err = p.limit(s, "qualifiedMaxCount"); err != nil {
		return nil, err
	}
	if q.min < 0 && q.max < 0 {
		return nil, problem("sh:qualifiedValueShape of %s has no count", name(s.ID))
	}
	apart, err := p.flag(s.ID, "qualifiedValueShapesDisjoint")
	if err != nil {
		return nil, err
	}
	if apart {
		if q.siblings, err = p.siblings(s, id); err != nil {
			return nil, err
		}
	}
	if q.min >= 0 {
		s.constraints = append(s.constraints, constraint{name: "QualifiedMinCount", check: q.least})
	}
	if q.max >= 0 {
		s.constraints = append(s.constraints, constraint{name: "QualifiedMaxCount", check: q.most})
	}
	return nil, nil
}

// limit reads a count that may be missing, and is negative then.
func (p *parser) limit(s *Shape, param string) (int, error) {
	t, err := p.one(s.ID, param)
	if t == nil || err != nil {
		return -1, err
	}
	return count(s, *t, param)
}

// siblings are the other qualified value shapes of the property shapes next to this one.
func (p *parser) siblings(s *Shape, own Term) ([]*Shape, error) {
	var ids []Term
	for _, parent := range p.g.Subjects(sh("property"), s.ID) {
		for _, q := range p.g.Objects(parent, sh("property")) {
			ids = append(ids, p.g.Objects(q, sh("qualifiedValueShape"))...)
		}
	}
	var out []*Shape
	for _, id := range unique(ids) {
		if id == own {
			continue
		}
		q, err := p.shape(id)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, nil
}

// matching counts the values that conform to the shape and to none of its siblings.
func (q *qualified) matching(v *run, values []Term) (int, error) {
	n := 0
	for _, x := range values {
		ok, err := v.conforms(q.shape, x)
		if err != nil {
			return 0, err
		}
		if !ok {
			continue
		}
		others, err := v.matching(q.siblings, x)
		if err != nil {
			return 0, err
		}
		if others == 0 {
			n++
		}
	}
	return n, nil
}

// least checks sh:qualifiedMinCount.
func (q *qualified) least(v *run, _ Term, values []Term) ([]finding, error) {
	n, err := q.matching(v, values)
	if err != nil || n >= q.min {
		return nil, err
	}
	return []finding{{message: fmt.Sprintf("%d values conform to %s, and at least %d have to", n,
		name(q.shape.ID), q.min)}}, nil
}

// most checks sh:qualifiedMaxCount.
func (q *qualified) most(v *run, _ Term, values []Term) ([]finding, error) {
	n, err := q.matching(v, values)
	if err != nil || n <= q.max {
		return nil, err
	}
	return []finding{{message: fmt.Sprintf("%d values conform to %s, and at most %d may", n, name(q.shape.ID),
		q.max)}}, nil
}

// Reading shapes from a graph. A shape is read with everything it refers to, and anything that is not SHACL Core or
// not well formed is an error.

// terms used all over.
var (
	rdfType    = I(RDF + "type")
	rdfNil     = I(RDF + "nil")
	subClassOf = I(RDFS + "subClassOf")
)

// sh is a term of the SHACL vocabulary.
func sh(n string) Term {
	return I(SH + n)
}

// name shows a term in a message: the last part of an IRI, a literal in quotes.
func name(t Term) string {
	switch t.Kind {
	case Literal:
		return strconv.Quote(t.Value)
	case BNode:
		return "a blank node"
	}
	return "<" + t.Value + ">"
}

// Shape is a node shape, or a property shape when it has a path.
type Shape struct {
	ID          Term
	Path        *ShapePath
	Severity    string
	Message     string
	Deactivated bool

	nodes, classes        []Term
	subjectsOf, objectsOf []Term
	constraints           []constraint
	properties            []*Shape
}

// Shapes are the shapes of a graph.
type Shapes struct {
	targeted []*Shape
}

// Len is how many shapes have a target.
func (s *Shapes) Len() int {
	return len(s.targeted)
}

// parser reads the shapes of a graph, each once.
type parser struct {
	g     *Graph
	done  map[Term]*Shape
	open  map[Term]bool
	depth int
}

// plain are the predicates of a shape that ask for nothing.
var plain = []string{"path", "name", "description", "order", "group", "defaultValue", "message", "severity",
	"deactivated", "property", "targetNode", "targetClass", "targetSubjectsOf", "targetObjectsOf"}

// ParseShapes reads the shapes of a graph.
func ParseShapes(g *Graph) (*Shapes, error) {
	if err := beyondCore(g); err != nil {
		return nil, err
	}
	p := &parser{g: g, done: map[Term]*Shape{}, open: map[Term]bool{}}
	out := &Shapes{}
	for _, id := range p.roots() {
		s, err := p.shape(id)
		if err != nil {
			return nil, err
		}
		if len(s.nodes)+len(s.classes)+len(s.subjectsOf)+len(s.objectsOf) > 0 {
			out.targeted = append(out.targeted, s)
		}
	}
	return out, nil
}

// beyondCore refuses a graph that defines its own constraints, targets or entailment.
func beyondCore(g *Graph) error {
	for _, c := range []string{"ConstraintComponent", "SPARQLTargetType", "JSTargetType", "Function"} {
		if s := g.Subjects(rdfType, sh(c)); len(s) > 0 {
			return problem("%s is a sh:%s, which is beyond SHACL Core", name(s[0]), c)
		}
	}
	for _, t := range g.Triples() {
		if t.P == sh("entailment") {
			return problem("sh:entailment is not supported, what the ontology says is always taken into account")
		}
	}
	return nil
}

// roots lists the nodes that say they are shapes or have a target.
func (p *parser) roots() []Term {
	var out []Term
	for _, t := range p.g.Triples() {
		typed := t.P == rdfType && (t.O == sh("NodeShape") || t.O == sh("PropertyShape"))
		target := strings.HasPrefix(t.P.Value, SH+"target")
		if typed || target {
			out = append(out, t.S)
		}
	}
	return unique(out)
}

// shape reads one shape and everything it refers to.
func (p *parser) shape(id Term) (*Shape, error) {
	if s, ok := p.done[id]; ok {
		return s, nil
	}
	if p.open[id] || p.depth > maxNesting {
		return nil, problem("%s refers to itself, which SHACL leaves undefined", name(id))
	}
	if id.Kind == Literal {
		return nil, problem("%s is not a shape", name(id))
	}
	p.open[id] = true
	p.depth++
	defer func() {
		delete(p.open, id)
		p.depth--
	}()
	s := &Shape{ID: id, Severity: violation}
	for _, read := range []func(*Shape) error{p.known, p.header, p.targets, p.constraints, p.properties} {
		if err := read(s); err != nil {
			return nil, err
		}
	}
	p.done[id] = s
	return s, nil
}

// known refuses predicates of the SHACL vocabulary that this validator does not know on a shape.
func (p *parser) known(s *Shape) error {
	for _, t := range p.g.About(s.ID) {
		n, ours := strings.CutPrefix(t.P.Value, SH)
		if !ours || slices.Contains(plain, n) || slices.Contains(helpers, n) {
			continue
		}
		if _, ok := components[n]; !ok {
			return problem("sh:%s of %s is not part of SHACL Core", n, name(s.ID))
		}
	}
	return nil
}

// one reads a parameter that may be given once.
func (p *parser) one(id Term, param string) (*Term, error) {
	got := p.g.Objects(id, sh(param))
	if len(got) > 1 {
		return nil, problem("%s has more than one sh:%s", name(id), param)
	}
	if len(got) == 0 {
		return nil, nil
	}
	return &got[0], nil
}

// flag reads a parameter that is true or false, false when it is not there.
func (p *parser) flag(id Term, param string) (bool, error) {
	t, err := p.one(id, param)
	if t == nil || err != nil {
		return false, err
	}
	b, ok := boolean(*t)
	if !ok {
		return false, problem("sh:%s of %s has to be true or false", param, name(id))
	}
	return b, nil
}

// header reads the path, severity, message and whether the shape is deactivated.
func (p *parser) header(s *Shape) error {
	path, err := p.one(s.ID, "path")
	if err != nil {
		return err
	}
	if path != nil {
		if s.Path, err = readPath(p.g, *path, 0); err != nil {
			return err
		}
	} else if p.g.Has(s.ID, rdfType, sh("PropertyShape")) {
		return problem("the property shape %s has no sh:path", name(s.ID))
	}
	severity, err := p.one(s.ID, "severity")
	if err != nil {
		return err
	}
	if severity != nil {
		if severity.Kind != IRI {
			return problem("the severity of %s is not an IRI", name(s.ID))
		}
		s.Severity = severity.Value
	}
	s.Message = p.message(s.ID)
	s.Deactivated, err = p.flag(s.ID, "deactivated")
	return err
}

// message picks the message of a shape: the one without a language or in English first.
func (p *parser) message(id Term) string {
	all := p.g.Objects(id, sh("message"))
	for _, m := range all {
		if m.Lang == "" || m.Lang == "en" || strings.HasPrefix(m.Lang, "en-") {
			return m.Value
		}
	}
	if len(all) > 0 {
		return all[0].Value
	}
	return ""
}

// targets reads what a shape is checked on. A shape that is also a class is checked on its instances.
func (p *parser) targets(s *Shape) error {
	s.nodes = p.g.Objects(s.ID, sh("targetNode"))
	s.classes = p.g.Objects(s.ID, sh("targetClass"))
	s.subjectsOf = p.g.Objects(s.ID, sh("targetSubjectsOf"))
	s.objectsOf = p.g.Objects(s.ID, sh("targetObjectsOf"))
	for _, t := range slices.Concat(s.classes, s.subjectsOf, s.objectsOf) {
		if t.Kind != IRI {
			return problem("a target of %s is not an IRI", name(s.ID))
		}
	}
	shape := p.g.Has(s.ID, rdfType, sh("NodeShape")) || p.g.Has(s.ID, rdfType, sh("PropertyShape"))
	class := p.g.Has(s.ID, rdfType, I(RDFS+"Class")) || p.g.Has(s.ID, rdfType, I(OWL+"Class"))
	if shape && class && s.ID.Kind == IRI {
		s.classes = append(s.classes, s.ID)
	}
	return nil
}

// constraints reads the constraints of a shape, in the order of their names.
func (p *parser) constraints(s *Shape) error {
	for _, n := range componentNames {
		c := components[n]
		params := p.g.Objects(s.ID, sh(n))
		if len(params) == 0 {
			continue
		}
		if len(params) > 1 && !c.many {
			return problem("%s has more than one sh:%s", name(s.ID), n)
		}
		if c.path && s.Path == nil {
			return problem("sh:%s of %s needs a sh:path", n, name(s.ID))
		}
		for _, param := range params {
			got, err := c.read(p, s, param)
			if err != nil {
				return err
			}
			if got != nil {
				s.constraints = append(s.constraints, constraint{name: c.component, check: got})
			}
		}
	}
	return nil
}

// properties reads the property shapes of a shape.
func (p *parser) properties(s *Shape) error {
	for _, id := range p.g.Objects(s.ID, sh("property")) {
		q, err := p.shape(id)
		if err != nil {
			return err
		}
		if q.Path == nil {
			return problem("the property shape %s has no sh:path", name(id))
		}
		s.properties = append(s.properties, q)
	}
	return nil
}
