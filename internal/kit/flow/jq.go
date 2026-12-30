// Jq runs the part of the jq language that rules may use, and checks an expression before it is saved. The
// check knows what the input looks like, so a misspelt field, a comparison of a text with a number or a value that may
// be missing is found while somebody is still looking at it, and not on the day the rule should have fired.
//
// What is left out is what could run for long or read anything but its input: definitions, recursion, reduce, foreach,
// environment and file access. Every expression has a bound on the work it can ask for.

package flow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itchyny/gojq"
)

// maxLength is the longest expression accepted, in bytes.
const maxLength = 2000

// jqClock is the variable that `now` reads, so that running an expression again gives the same answer.
const jqClock = "$__now"

// Vars are the variables an expression may name, with what they hold.
type Vars map[string]*Type

// Expr is a checked expression, ready to run. It is safe for use by several goroutines.
type Expr struct {
	src  string
	out  *Type
	vars []string
	code *gojq.Code
	cost cost
}

// Source is the text of the expression.
func (e *Expr) Source() string {
	return e.src
}

// Type is what the expression gives.
func (e *Expr) Type() *Type {
	return e.out
}

// Unwrap returns the expression inside `${ }`, and false for a plain text.
func Unwrap(s string) (string, bool) {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "${") || !strings.HasSuffix(t, "}") {
		return "", false
	}
	return strings.TrimSpace(t[2 : len(t)-1]), true
}

// Compile parses and checks an expression against the type of its input and of its variables.
func Compile(src string, in *Type, vars Vars) (*Expr, error) {
	if len(src) > maxLength {
		return nil, fmt.Errorf("an expression can be %d characters long at most", maxLength)
	}
	q, err := gojq.Parse(src)
	if err != nil {
		return nil, fmt.Errorf("this is not a valid jq expression: %w", err)
	}
	price, err := bounded(q)
	if err != nil {
		return nil, err
	}
	c := &checker{vars: vars}
	out, err := c.query(q, in)
	if err != nil {
		return nil, err
	}
	e := &Expr{src: src, out: out, vars: []string{jqClock}, cost: price}
	for name := range vars {
		e.vars = append(e.vars, name)
	}
	for _, put := range c.guards {
		put()
	}
	e.code, err = gojq.Compile(q, gojq.WithVariables(e.vars), gojq.WithEnvironLoader(func() []string { return nil }),
		gojq.WithFunction(meet, 1, 1, meeting), gojq.WithFunction(few, 0, 0, fewer))
	return e, err
}

// errNothing is returned when an expression gives no value, as `empty` or a select that finds nothing does.
var errNothing = errors.New("the expression gave no value")

// Run evaluates the expression on a JSON value. The time is what `now` gives.
func (e *Expr) Run(ctx context.Context, in any, vars map[string]any, now time.Time) (any, error) {
	vals := make([]any, len(e.vars))
	for i, name := range e.vars {
		vals[i] = vars[name]
	}
	vals[0] = float64(now.UnixMilli()) / 1000
	if err := e.affordable(in, vals); err != nil {
		return nil, err
	}
	for i, v := range vals {
		vals[i] = jqPlain(v)
	}
	v, ok := e.code.RunWithContext(ctx, jqPlain(in), vals...).Next()
	if !ok {
		return nil, errNothing
	}
	if err, bad := v.(error); bad {
		return nil, err
	}
	return v, TypeFits(v)
}

// True tells whether jq counts a value as true: everything but null and false.
func True(v any) bool {
	return v != nil && v != false
}

// jqPlain turns the number and list types of Go into the ones the interpreter takes.
func jqPlain(v any) any {
	switch x := v.(type) {
	case int64:
		return int(x)
	case int32:
		return int(x)
	case float32:
		return float64(x)
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = jqPlain(y)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, y := range x {
			out[k] = jqPlain(y)
		}
		return out
	}
	return v
}

// The bound on the work of an expression. It counts how many times the input can be repeated in the result: once for
// each mention of the input, multiplied along a pipe. It also counts the lists that are gone through for each item of
// another one. A rule is matched while a fact is being saved, so an expression that could grow without end is refused,
// and one that would do too much with the data at hand is not run.

const (
	// maxSize is the largest value an expression may give, about 1 MB as JSON.
	maxSize = 1 << 20
	// maxWork is how much an expression may write in all, its input times its growth.
	maxWork = 64 << 20
	// maxGrowth is the largest growth accepted.
	maxGrowth = 5000
	// maxLoops is how many lists may be gone through for each item of another one.
	maxLoops = 3
)

// errTooMuch is what an expression that repeats its input too often is refused with.
var errTooMuch = errors.New("this expression repeats its input too many times, split it into smaller steps")

// bounded refuses an expression that could do too much work.
func bounded(q *gojq.Query) (cost, error) {
	c := costOf(q)
	if c.size > maxGrowth || c.loops > maxLoops {
		return c, errTooMuch
	}
	return c, nil
}

// errTooBig is returned when a value or the work on it is too big.
var errTooBig = errors.New("this gives more data than a rule can work with, about 1 MB")

// TypeFits refuses a value that is too big. A value can hold the same part many times over, so it stops counting early.
func TypeFits(v any) error {
	if weigh(v, maxSize) < 0 {
		return errTooBig
	}
	return nil
}

// affordable refuses to run an expression on more than it can handle.
func (e *Expr) affordable(in any, vals []any) error {
	left, items := maxWork/max(1, e.cost.size), 1
	all := left
	left -= len(e.src)
	for _, v := range append([]any{in}, vals...) {
		if left = weigh(v, left); left < 0 {
			return errTooBig
		}
		items = max(items, longest(v))
	}
	if e.cost.splits {
		items = max(items, all-left)
	}
	left = all / max(1, all-left)
	for range e.cost.loops {
		left /= items
	}
	if left == 0 {
		return errTooBig
	}
	return nil
}

// longest is the length of the longest list in a value.
func longest(v any) int {
	n := 0
	switch x := v.(type) {
	case []any:
		n = len(x)
		for _, y := range x {
			n = max(n, longest(y))
		}
	case map[string]any:
		for _, y := range x {
			n = max(n, longest(y))
		}
	}
	return n
}

// weigh takes the size of a value off what is left, and gives up below zero.
func weigh(v any, left int) int {
	left -= 8
	switch x := v.(type) {
	case string:
		left -= len(x)
	case []any:
		for _, y := range x {
			if left = weigh(y, left); left < 0 {
				break
			}
		}
	case map[string]any:
		for k, y := range x {
			if left = weigh(y, left-len(k)); left < 0 {
				break
			}
		}
	}
	return left
}

// The check of an expression. It walks the parsed expression with the type of the input in hand and works out the
// type of every part, so that each mistake is reported in the words of the person who wrote it.

// checker checks one expression.
type checker struct {
	vars   Vars
	guards []func()
}

// errNotHere is what a part of jq outside the supported language is refused with.
func errNotHere(what string) error {
	return fmt.Errorf("%s cannot be used in a rule", what)
}

// query checks a query against its input and gives the type of its result.
func (c *checker) query(q *gojq.Query, in *Type) (*Type, error) {
	switch {
	case q == nil:
		return NullType, nil
	case q.Meta != nil || len(q.Imports) > 0:
		return nil, errNotHere("import")
	case len(q.FuncDefs) > 0:
		return nil, errNotHere("def")
	case len(q.Patterns) > 0:
		return nil, errNotHere("as")
	case q.Term != nil:
		return c.term(q.Term, in)
	}
	l, err := c.query(q.Left, in)
	if err != nil {
		return nil, err
	}
	if q.Op == gojq.OpPipe {
		return c.query(q.Right, l)
	}
	r, err := c.query(q.Right, in)
	if err != nil {
		return nil, err
	}
	t, err := operate(q.Op, l, r)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", q, err)
	}
	if q.Op == gojq.OpSub && (l.Kind == Any || r.Kind == Any) {
		c.guards = append(c.guards, func() { q.Left, q.Right = guarded(few, q.Left), guarded(few, q.Right) })
	}
	return t, nil
}

// operate gives the type of two values joined by an operator.
func operate(op gojq.Operator, l, r *Type) (*Type, error) {
	switch op {
	case gojq.OpAnd, gojq.OpOr:
		return BoolType, nil
	case gojq.OpEq, gojq.OpNe:
		return BoolType, comparable(l, r)
	case gojq.OpGt, gojq.OpLt, gojq.OpGe, gojq.OpLe:
		return BoolType, ordered(l, r)
	case gojq.OpAlt:
		return Union(l.Present(), r), nil
	case gojq.OpAdd:
		return added(l, r)
	case gojq.OpSub, gojq.OpMul, gojq.OpDiv, gojq.OpMod:
		if err := numbers(l, r); err != nil {
			return nil, err
		}
		return NumberType, nil
	case gojq.OpComma:
		return nil, errors.New("a comma can only stand inside a list")
	}
	return nil, errNotHere(op.String())
}

// present refuses a value that may be missing.
func present(t *Type) error {
	if t.Maybe || t.Kind == Null {
		return errors.New("a value here may be missing, say what to use then with (value // other)")
	}
	return nil
}

// comparable refuses two values that can never be equal.
func comparable(l, r *Type) error {
	if l.Kind == Any || r.Kind == Any || l.Kind == Null || r.Kind == Null {
		return nil
	}
	if l.Kind != r.Kind {
		return fmt.Errorf("%s is never equal to %s", l.Kind, r.Kind)
	}
	if len(l.Words) == 0 || len(r.Words) == 0 {
		return nil
	}
	for _, w := range l.Words {
		if slices.Contains(r.Words, w) {
			return nil
		}
	}
	if len(l.Words) == 1 {
		return unknownWord(l.Words[0], r.Words)
	}
	return unknownWord(r.Words[0], l.Words)
}

// unknownWord says that a word is none of those possible, with the closest one.
func unknownWord(w string, words []string) error {
	if near := Nearest(w, words); near != "" {
		return fmt.Errorf("there is no %q here, did you mean %q?", w, near)
	}
	return fmt.Errorf("there is no %q here, it is one of %s", w, strings.Join(words, ", "))
}

// ordered refuses two values that have no order between them.
func ordered(l, r *Type) error {
	if err := errors.Join(present(l), present(r)); err != nil {
		return present(&Type{Maybe: true})
	}
	if l.Kind == Any || r.Kind == Any {
		return nil
	}
	if l.Kind != r.Kind {
		return fmt.Errorf("%s cannot be compared with %s", l.Kind, r.Kind)
	}
	if l.Kind != Number && l.Kind != String {
		return fmt.Errorf("%s has no order", l.Kind)
	}
	return nil
}

// numbers refuses anything but two numbers.
func numbers(ts ...*Type) error {
	for _, t := range ts {
		if err := present(t); err != nil {
			return err
		}
		if t.Kind != Number && t.Kind != Any {
			return fmt.Errorf("a number is needed here, this is %s", t.Kind)
		}
	}
	return nil
}

// added is the type of a sum: of numbers, texts, lists or objects.
func added(l, r *Type) (*Type, error) {
	switch {
	case l.Kind == Any || r.Kind == Any:
		return AnyType, nil
	case l.Kind != r.Kind:
		return nil, fmt.Errorf("%s cannot be added to %s", r.Kind, l.Kind)
	case l.Kind == Object:
		out := &Type{Kind: Object, Open: l.Open || r.Open, Fields: map[string]*Type{}}
		maps.Copy(out.Fields, l.Fields)
		maps.Copy(out.Fields, r.Fields)
		return out, nil
	case l.Kind == Array:
		return List(Union(l.Item, r.Item)), nil
	case l.Kind == Bool:
		return nil, errors.New("true and false cannot be added")
	}
	if err := errors.Join(present(l), present(r)); err != nil {
		return nil, present(&Type{Maybe: true})
	}
	return &Type{Kind: l.Kind}, nil
}

// term checks a term with everything that follows it.
func (c *checker) term(t *gojq.Term, in *Type) (*Type, error) {
	out, err := c.base(t, in)
	for _, s := range t.SuffixList {
		if err != nil {
			return nil, err
		}
		switch {
		case s.Optional:
			return nil, errNotHere("?")
		case s.Iter:
			out, err = item(out)
		default:
			out, err = c.index(s.Index, out, in)
		}
	}
	return out, err
}

// item is what a list holds.
func item(t *Type) (*Type, error) {
	if t.Kind == Any {
		return AnyType, nil
	}
	if t.Kind != Array {
		return nil, fmt.Errorf("[] goes through a list, this is %s", t.Kind)
	}
	if err := present(t); err != nil {
		return nil, err
	}
	if t.Item == nil {
		return AnyType, nil
	}
	return t.Item, nil
}

// base checks a term without what follows it.
func (c *checker) base(t *gojq.Term, in *Type) (*Type, error) {
	switch t.Type {
	case gojq.TermTypeIdentity:
		return in, nil
	case gojq.TermTypeNull:
		return NullType, nil
	case gojq.TermTypeTrue, gojq.TermTypeFalse:
		return BoolType, nil
	case gojq.TermTypeNumber:
		return NumberType, nil
	case gojq.TermTypeIndex:
		return c.index(t.Index, in, in)
	case gojq.TermTypeQuery:
		return c.query(t.Query, in)
	case gojq.TermTypeString:
		return c.text(t.Str, in)
	case gojq.TermTypeArray:
		return c.list(t.Array.Query, in)
	case gojq.TermTypeObject:
		return c.object(t.Object, in)
	case gojq.TermTypeIf:
		return c.choice(t.If, in)
	case gojq.TermTypeUnary:
		out, err := c.term(t.Unary.Term, in)
		if err != nil {
			return nil, err
		}
		return NumberType, numbers(out)
	case gojq.TermTypeFunc:
		return c.call(t, in)
	}
	return nil, errNotHere(strings.TrimSpace(t.String()))
}

// index checks the reading of a field, of a place in a list or of a slice.
func (c *checker) index(x *gojq.Index, of, in *Type) (*Type, error) {
	name := x.Name
	if x.Str != nil {
		if x.Str.Queries != nil {
			return nil, errNotHere("a computed field name")
		}
		name = x.Str.Str
	}
	if name != "" {
		return field(of, name)
	}
	if x.IsSlice {
		return c.slice(x, of, in)
	}
	at, err := c.query(x.Start, in)
	if err != nil {
		return nil, err
	}
	switch {
	case of.Kind == Any:
		return AnyType, nil
	case at.Kind == String && len(at.Words) == 1:
		return field(of, at.Words[0])
	case at.Kind == Number && of.Kind == Array:
		return place(of, x.Start), nil
	}
	return nil, fmt.Errorf("[%s] cannot be read from %s", x.Start, of.Kind)
}

// place is what stands at a place of a list. It may be missing unless the list is known to be long enough.
func place(of *Type, at *gojq.Query) *Type {
	if of.Item == nil {
		return AnyType
	}
	if n, err := strconv.Atoi(at.String()); err == nil && n >= 0 && n < of.Least && !of.Maybe {
		return of.Item
	}
	return of.Item.Optional()
}

// slice checks the reading of a part of a list or text.
func (c *checker) slice(x *gojq.Index, of, in *Type) (*Type, error) {
	for _, q := range []*gojq.Query{x.Start, x.End} {
		if q == nil {
			continue
		}
		t, err := c.query(q, in)
		if err != nil {
			return nil, err
		}
		if err := numbers(t); err != nil {
			return nil, err
		}
	}
	if of.Kind != Array && of.Kind != String && of.Kind != Any {
		return nil, fmt.Errorf("a part can only be taken of a list or a text, this is %s", of.Kind)
	}
	return &Type{Kind: of.Kind, Item: of.Item, Maybe: of.Maybe}, nil
}

// field reads a field by name.
func field(of *Type, name string) (*Type, error) {
	switch of.Kind {
	case Any:
		return AnyType, nil
	case Null:
		return nil, fmt.Errorf(".%s cannot be read, there is never a value here", name)
	case Object:
		if t, ok := of.Field(name); ok {
			return t, nil
		}
		if near := Nearest(name, of.names()); near != "" {
			return nil, fmt.Errorf("there is no field .%s, did you mean .%s?", name, near)
		}
		if len(of.Fields) == 0 {
			return nil, fmt.Errorf("there is no field .%s, nothing has been put here yet", name)
		}
		return nil, fmt.Errorf("there is no field .%s, the fields are %s", name, strings.Join(of.names(), ", "))
	}
	return nil, fmt.Errorf(".%s cannot be read from %s", name, of.Kind)
}

// text checks a text and the values put into it.
func (c *checker) text(s *gojq.String, in *Type) (*Type, error) {
	if s.Queries == nil {
		return OneOf(s.Str), nil
	}
	for _, q := range s.Queries {
		t, err := c.query(q, in)
		if err != nil {
			return nil, err
		}
		if err := present(t); err != nil {
			return nil, fmt.Errorf("%s: %w", q, err)
		}
		if t.Kind == Object {
			return nil, fmt.Errorf("%s is an object and would be written as JSON, name one of its fields: %s", q,
				strings.Join(t.names(), ", "))
		}
	}
	return StringType, nil
}

// list checks the items of a list, which commas may separate, also at the end of a pipe.
func (c *checker) list(q *gojq.Query, in *Type) (*Type, error) {
	if q == nil {
		return List(nil), nil
	}
	if q.Op == gojq.OpPipe && q.Term == nil {
		l, err := c.query(q.Left, in)
		if err != nil {
			return nil, err
		}
		return c.list(q.Right, l)
	}
	if q.Op == gojq.OpComma && q.Term == nil {
		l, err := c.list(q.Left, in)
		if err != nil {
			return nil, err
		}
		r, err := c.list(q.Right, in)
		if err != nil {
			return nil, err
		}
		return &Type{Kind: Array, Item: Union(l.Item, r.Item), Least: l.Least + r.Least}, nil
	}
	t, err := c.query(q, in)
	if err != nil {
		return nil, err
	}
	out := List(t)
	if single(q) {
		out.Least = 1
	}
	return out, nil
}

// single tells whether a query surely gives a value, so that a list made of it is not empty.
func single(q *gojq.Query) bool {
	if q.Term == nil {
		return single(q.Left) && single(q.Right)
	}
	for _, s := range q.Term.SuffixList {
		if s.Iter {
			return false
		}
	}
	switch q.Term.Type {
	case gojq.TermTypeFunc:
		return q.Term.Func.Name != "select"
	case gojq.TermTypeQuery:
		return single(q.Term.Query)
	case gojq.TermTypeIf:
		return false
	}
	return true
}

// object checks the fields of an object that is written out.
func (c *checker) object(o *gojq.Object, in *Type) (*Type, error) {
	out := Record(map[string]*Type{})
	for _, kv := range o.KeyVals {
		key := kv.Key
		if kv.KeyString != nil && kv.KeyString.Queries == nil {
			key = kv.KeyString.Str
		}
		if key == "" {
			return nil, errNotHere("a computed field name")
		}
		var t *Type
		var err error
		switch {
		case kv.Val != nil:
			t, err = c.query(kv.Val, in)
		case strings.HasPrefix(key, "$"):
			t, err = c.variable(key)
			key = key[1:]
		default:
			t, err = field(in, key)
		}
		if err != nil {
			return nil, err
		}
		out.Fields[key] = t
	}
	return out, nil
}

// choice checks an if with its branches.
func (c *checker) choice(i *gojq.If, in *Type) (*Type, error) {
	if _, err := c.query(i.Cond, in); err != nil {
		return nil, err
	}
	out, err := c.query(i.Then, in)
	if err != nil {
		return nil, err
	}
	for _, e := range i.Elif {
		if _, err := c.query(e.Cond, in); err != nil {
			return nil, err
		}
		t, err := c.query(e.Then, in)
		if err != nil {
			return nil, err
		}
		out = Union(out, t)
	}
	if i.Else == nil {
		return Union(out, in), nil
	}
	t, err := c.query(i.Else, in)
	if err != nil {
		return nil, err
	}
	return Union(out, t), nil
}

// variable is the type of a variable.
func (c *checker) variable(name string) (*Type, error) {
	if t, ok := c.vars[name]; ok {
		return t, nil
	}
	known := make([]string, 0, len(c.vars))
	for v := range c.vars {
		known = append(known, v)
	}
	if near := Nearest(name, known); near != "" {
		return nil, fmt.Errorf("there is no %s here, did you mean %s?", name, near)
	}
	return nil, fmt.Errorf("there is no %s here", name)
}

// call checks a function or a variable. `now` becomes the clock variable, so that a run can be repeated.
func (c *checker) call(t *gojq.Term, in *Type) (*Type, error) {
	f := t.Func
	if strings.HasPrefix(f.Name, "$") {
		return c.variable(f.Name)
	}
	if f.Name == "now" && len(f.Args) == 0 {
		t.Func = &gojq.Func{Name: jqClock}
		return NumberType, nil
	}
	fn, ok := functions[fmt.Sprintf("%s/%d", f.Name, len(f.Args))]
	if !ok {
		return nil, unknownFunction(f)
	}
	out, err := fn(c, in, f.Args)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f, err)
	}
	if (f.Name == "contains" || f.Name == "index") && in.Kind != String {
		c.guards = append(c.guards, func() { f.Args[0] = guarded(meet, f.Args[0]) })
	}
	return out, nil
}

// What an expression costs, read off its text: how often it repeats what it is given, and how many lists it goes
// through inside each other.

const (
	// perList is what going through a list counts for.
	perList = 4
	// perText is what writing a value as a text counts for, since each quote in it gets a backslash.
	perText = 2
)

// perItem are the functions that work out their argument once for each item.
var perItem = []string{"map", "any", "all", "sort_by", "unique_by", "min_by", "max_by"}

// cost is what an expression costs.
type cost struct {
	size   int  // how often the result can repeat the input
	loops  int  // how many lists are gone through for each item of another
	many   bool // it can give several values
	data   bool // it reads something, and is not only written out
	vars   bool // it reads a variable, which is the same for every item
	splits bool // it makes lists out of texts
}

// capped keeps a count from overflowing.
func capped(n int) int {
	return min(n, maxGrowth+1)
}

// with is the cost of two values made side by side, one for each pair when there are several.
func (c cost) with(d cost) cost {
	out := cost{size: capped(c.size + d.size), loops: max(c.loops, d.loops), many: c.many || d.many,
		data: c.data || d.data, vars: c.vars || d.vars, splits: c.splits || d.splits}
	if c.many && d.data || d.many && c.data {
		out.loops = c.loops + d.loops + 1
	}
	return out
}

// then is the cost of a pipe.
func (c cost) then(d cost) cost {
	out := c.with(d)
	out.size = capped(max(1, c.size) * max(1, d.size))
	out.loops = (c.loops+1)*(d.loops+1) - 1
	if c.many && d.vars {
		out.loops++
	}
	return out
}

// times is the cost of something that counts more than once.
func (c cost) times(n int) cost {
	c.size = capped(c.size * n)
	return c
}

// costOf works out what a query costs.
func costOf(q *gojq.Query) cost {
	switch {
	case q == nil:
		return cost{}
	case q.Term != nil:
		return termCost(q.Term)
	case q.Op == gojq.OpPipe:
		return costOf(q.Left).then(costOf(q.Right))
	case q.Op == gojq.OpComma:
		l, r := costOf(q.Left), costOf(q.Right)
		out := l.with(r)
		out.loops, out.many = max(l.loops, r.loops), true
		return out
	}
	return costOf(q.Left).with(costOf(q.Right))
}

// termCost works out what a term costs with everything that follows it.
func termCost(t *gojq.Term) cost {
	c := baseCost(t)
	for _, s := range t.SuffixList {
		switch {
		case s.Iter:
			c = c.times(perList)
			c.many = true
		case s.Index != nil:
			c = indexCost(c, s.Index)
		}
	}
	return c
}

// indexCost adds what it costs to work out a place.
func indexCost(c cost, x *gojq.Index) cost {
	for _, q := range []*gojq.Query{x.Start, x.End} {
		if q != nil {
			c = c.with(costOf(q))
		}
	}
	return c
}

// baseCost works out what a term costs without what follows it.
func baseCost(t *gojq.Term) cost {
	one := cost{size: 1}
	switch t.Type {
	case gojq.TermTypeFunc:
		return callCost(t.Func)
	case gojq.TermTypeIndex:
		one.data = true
		return indexCost(one, t.Index)
	case gojq.TermTypeIdentity:
		one.data = true
	case gojq.TermTypeObject:
		for _, kv := range t.Object.KeyVals {
			one = one.with(fieldCost(kv))
		}
	case gojq.TermTypeArray:
		one = one.with(costOf(t.Array.Query))
		one.many = false
	case gojq.TermTypeQuery:
		return costOf(t.Query)
	case gojq.TermTypeUnary:
		return termCost(t.Unary.Term)
	case gojq.TermTypeString:
		for _, q := range t.Str.Queries {
			if x := costOf(q); x.data {
				one = one.with(x.times(perText))
			}
		}
	case gojq.TermTypeIf:
		return choiceCost(t.If)
	}
	return one
}

// fieldCost works out what a field of an object costs. Without a value it reads the field or variable of that name.
func fieldCost(kv *gojq.ObjectKeyVal) cost {
	if kv.Val != nil {
		return costOf(kv.Val)
	}
	return cost{size: 1, data: true, vars: true}
}

// callCost works out what a function or variable costs.
func callCost(f *gojq.Func) cost {
	c := cost{size: 1, data: true, vars: f.Name[0] == '$', splits: f.Name == "split"}
	if f.Name == "tostring" || f.Name == "join" {
		c.size = perText
	}
	for _, a := range f.Args {
		x := costOf(a)
		if slices.Contains(perItem, f.Name) && x.vars || f.Name == "join" && x.data {
			x.loops++
		}
		c = c.with(x)
	}
	if len(f.Args) > 0 {
		c = c.times(perList)
	}
	c.many = c.many && !slices.Contains(perItem, f.Name)
	return c
}

// choiceCost works out what a choice costs.
func choiceCost(i *gojq.If) cost {
	c := costOf(i.Cond).with(costOf(i.Then)).with(costOf(i.Else))
	for _, e := range i.Elif {
		c = c.with(costOf(e.Cond)).with(costOf(e.Then))
	}
	return c
}

// The functions of jq that rules may use, each with the check of what it is given and the type of what it gives.

// function checks one call and gives the type of its result.
type function func(c *checker, in *Type, args []*gojq.Query) (*Type, error)

// functions lists the functions by name and number of arguments. It is filled at start, since the checks of some
// functions check expressions themselves.
var functions map[string]function

// init fills the list of functions.
func init() {
	functions = map[string]function{
		"not/0": gives(BoolType), "tostring/0": gives(StringType), "type/0": gives(StringType),
		"length/0": length, "floor/0": on(Number, NumberType), "ceil/0": on(Number, NumberType),
		"round/0": on(Number, NumberType), "abs/0": on(Number, NumberType), "tonumber/0": on(String, NumberType),
		"ascii_downcase/0": on(String, StringType), "ascii_upcase/0": on(String, StringType),
		"trim/0": on(String, StringType), "fromdateiso8601/0": on(String, NumberType),
		"fromdate/0": on(String, NumberType), "todateiso8601/0": on(Number, StringType),
		"todate/0": on(Number, StringType), "startswith/1": jqWords(BoolType), "endswith/1": jqWords(BoolType),
		"ltrimstr/1": jqWords(StringType), "rtrimstr/1": jqWords(StringType), "split/1": jqWords(List(StringType)),
		"join/1": join, "test/1": test, "any/0": overList(BoolType), "all/0": overList(BoolType),
		"any/1": each(boolOf), "all/1": each(boolOf), "map/1": each(List), "select/1": sel,
		"index/1": within(NumberType.Optional()), "contains/1": within(BoolType), "has/1": has,
		"first/0": listItem, "last/0": listItem, "min/0": listItem, "max/0": listItem, "add/0": listItem,
		"sort/0": sameList, "unique/0": sameList, "reverse/0": sameList, "sort_by/1": by, "unique_by/1": by,
		"min_by/1": itemBy, "max_by/1": itemBy,
	}
}

// unknownFunction says that a function does not exist or is not supported.
func unknownFunction(f *gojq.Func) error {
	names := map[string]bool{"now": true}
	for k := range functions {
		name, _, _ := strings.Cut(k, "/")
		names[name] = true
	}
	if names[f.Name] {
		return fmt.Errorf("%s takes another number of arguments", f.Name)
	}
	known := slices.Sorted(maps.Keys(names))
	if near := Nearest(f.Name, known); near != "" {
		return fmt.Errorf("there is no function %s here, did you mean %s?", f.Name, near)
	}
	return fmt.Errorf("there is no function %s here, the functions are %s", f.Name, strings.Join(known, ", "))
}

// gives is a function that takes anything.
func gives(out *Type) function {
	return func(*checker, *Type, []*gojq.Query) (*Type, error) { return out, nil }
}

// needs refuses an input of another kind or one that may be missing.
func needs(in *Type, k Kind) error {
	if in.Kind == Any {
		return nil
	}
	if err := present(in); err != nil {
		return err
	}
	if in.Kind != k {
		return fmt.Errorf("needs %s, this is %s", k, in.Kind)
	}
	return nil
}

// on is a function of one kind of input and no arguments.
func on(k Kind, out *Type) function {
	return func(_ *checker, in *Type, _ []*gojq.Query) (*Type, error) { return out, needs(in, k) }
}

// jqWords is a function of a text that takes another text.
func jqWords(out *Type) function {
	return func(c *checker, in *Type, args []*gojq.Query) (*Type, error) {
		if err := needs(in, String); err != nil {
			return nil, err
		}
		a, err := c.query(args[0], in)
		if err != nil {
			return nil, err
		}
		return out, needs(a, String)
	}
}

// length counts the letters of a text, the items of a list or the fields of an object. Of nothing it is 0.
func length(_ *checker, in *Type, _ []*gojq.Query) (*Type, error) {
	if in.Kind == Bool || in.Kind == Number {
		return nil, fmt.Errorf("needs a list or a text, this is %s", in.Kind)
	}
	return NumberType, nil
}

// join puts the items of a list into one text.
func join(c *checker, in *Type, args []*gojq.Query) (*Type, error) {
	it, err := item(in)
	if err != nil {
		return nil, err
	}
	if it.Kind == Object || it.Kind == Array {
		return nil, fmt.Errorf("needs a list of texts, this one holds %s", it.Kind)
	}
	a, err := c.query(args[0], in)
	if err != nil {
		return nil, err
	}
	return StringType, needs(a, String)
}

// test looks for a pattern in a text. The pattern is written out, so that it is checked here.
func test(c *checker, in *Type, args []*gojq.Query) (*Type, error) {
	if err := needs(in, String); err != nil {
		return nil, err
	}
	a, err := c.query(args[0], in)
	if err != nil {
		return nil, err
	}
	if a.Kind != String || len(a.Words) != 1 {
		return nil, errors.New("the pattern has to be written out")
	}
	_, err = regexp.Compile(a.Words[0])
	return BoolType, err
}

// overList is a function of a list.
func overList(out *Type) function {
	return func(_ *checker, in *Type, _ []*gojq.Query) (*Type, error) {
		_, err := item(in)
		return out, err
	}
}

// boolOf is the result of a test of every item.
func boolOf(*Type) *Type {
	return BoolType
}

// each is a function that runs an expression on every item of a list.
func each(out func(*Type) *Type) function {
	return func(c *checker, in *Type, args []*gojq.Query) (*Type, error) {
		it, err := item(in)
		if err != nil {
			return nil, err
		}
		t, err := c.query(args[0], it)
		if err != nil {
			return nil, err
		}
		return out(t), nil
	}
}

// sel keeps its input when a condition holds.
func sel(c *checker, in *Type, args []*gojq.Query) (*Type, error) {
	_, err := c.query(args[0], in)
	return in, err
}

// within looks for a value in a list or for a text in a text.
func within(out *Type) function {
	return func(c *checker, in *Type, args []*gojq.Query) (*Type, error) {
		a, err := c.query(args[0], in)
		if err != nil {
			return nil, err
		}
		if err := present(in); err != nil {
			return nil, err
		}
		switch in.Kind {
		case Any, Object:
			return out, nil
		case String:
			return out, needs(a, String)
		case Array:
			if in.Item == nil {
				return out, nil
			}
			if a.Kind == Array && a.Item != nil {
				a = a.Item
			}
			return out, comparable(a, in.Item)
		}
		return nil, fmt.Errorf("needs a list or a text, this is %s", in.Kind)
	}
}

// has tells whether an object has a field.
func has(c *checker, in *Type, args []*gojq.Query) (*Type, error) {
	a, err := c.query(args[0], in)
	if err != nil {
		return nil, err
	}
	if in.Kind == Object && len(a.Words) == 1 {
		if _, err := field(in, a.Words[0]); err != nil {
			return nil, err
		}
	}
	return BoolType, nil
}

// listItem gives one item of a list, or nothing when the list is empty.
func listItem(_ *checker, in *Type, _ []*gojq.Query) (*Type, error) {
	it, err := item(in)
	if err != nil {
		return nil, err
	}
	if it.Kind == String {
		it = StringType
	}
	if in.Least > 0 {
		return it, nil
	}
	return it.Optional(), nil
}

// sameList gives a list of the same items.
func sameList(_ *checker, in *Type, _ []*gojq.Query) (*Type, error) {
	_, err := item(in)
	return in, err
}

// by gives a list of the same items, ordered by an expression.
func by(c *checker, in *Type, args []*gojq.Query) (*Type, error) {
	_, err := each(List)(c, in, args)
	return in, err
}

// itemBy gives the item an expression picks.
func itemBy(c *checker, in *Type, args []*gojq.Query) (*Type, error) {
	if _, err := by(c, in, args); err != nil {
		return nil, err
	}
	return listItem(c, in, nil)
}

// The bound on what compares every item of one list with every item of another: contains, index and one list minus
// another. The interpreter does each of them in one step and looks at its time limit only between steps. So the check
// puts a call in front of them that counts first.

const (
	// maxSide is how many values each side may hold when only one side can be seen.
	maxSide = 2000
	// maxPairs is how many pairs of values may be compared in one step, some milliseconds of work.
	maxPairs = maxSide * maxSide
	// perValue is how many letters of a text count as one more value.
	perValue = 64
	// meet is the call around what contains and index look for.
	meet = "_meet"
	// few is the call behind each side of a minus.
	few = "_few"
)

// guarded puts a call around a query: around what it gives for meet, behind it for few.
func guarded(name string, q *gojq.Query) *gojq.Query {
	in := &gojq.Query{Term: &gojq.Term{Type: gojq.TermTypeQuery, Query: q}}
	f := &gojq.Func{Name: name}
	call := &gojq.Query{Term: &gojq.Term{Type: gojq.TermTypeFunc, Func: f}}
	if name == meet {
		f.Args = []*gojq.Query{in}
		return call
	}
	return &gojq.Query{Term: &gojq.Term{Type: gojq.TermTypeQuery,
		Query: &gojq.Query{Left: in, Op: gojq.OpPipe, Right: call}}}
}

// meeting gives back what is looked for, unless it and the value it is looked for in hold too many pairs.
func meeting(in any, args []any) any {
	if _, text := in.(string); text {
		return args[0]
	}
	if values(in)*values(args[0]) > maxPairs {
		return errTooBig
	}
	return args[0]
}

// fewer gives back its input, unless that is a list of too many values.
func fewer(in any, _ []any) any {
	if _, list := in.([]any); list && values(in) > maxSide {
		return errTooBig
	}
	return in
}

// values counts the values in a value. A long text counts as several, since comparing it takes longer.
func values(v any) int {
	n := 1
	switch x := v.(type) {
	case string:
		n += len(x) / perValue
	case []any:
		for _, y := range x {
			n += values(y)
		}
	case map[string]any:
		for _, y := range x {
			n += values(y)
		}
	}
	return n
}

// The types an expression is checked with. A type says what a JSON value looks like: its kind, whether it may be
// missing, the fields of an object, the items of a list and, for a text, the words it can be.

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
	// Maybe is set when the value can be missing (null).
	Maybe bool
	// Fields are the fields of an object. Open is set when it may have others.
	Fields map[string]*Type
	Open   bool
	// Item is what a list holds, and Least how many items it has at least.
	Item  *Type
	Least int
	// Words are the only texts this one can be, when they are known.
	Words []string
	// Of is the class of the entity a text is the id of.
	Of string
}

// AnyType, BoolType, NumberType, StringType and NullType are the plain types.
var (
	AnyType    = &Type{Kind: Any}
	NullType   = &Type{Kind: Null}
	BoolType   = &Type{Kind: Bool}
	NumberType = &Type{Kind: Number}
	StringType = &Type{Kind: String}
)

// List is a list of items of one type.
func List(item *Type) *Type {
	return &Type{Kind: Array, Item: item}
}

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
	if t.Maybe || t.Kind == Any || t.Kind == Null {
		return t
	}
	c := *t
	c.Maybe = true
	return &c
}

// Present is the same type, known to be there.
func (t *Type) Present() *Type {
	if !t.Maybe {
		return t
	}
	c := *t
	c.Maybe = false
	return &c
}

// Equal tells whether two types say the same.
func (t *Type) Equal(o *Type) bool {
	if t == o {
		return true
	}
	if t == nil || o == nil {
		return false
	}
	return t.Kind == o.Kind && t.Maybe == o.Maybe && t.Open == o.Open && t.Of == o.Of && t.Least == o.Least &&
		slices.Equal(t.Words, o.Words) && t.Item.Equal(o.Item) && maps.EqualFunc(t.Fields, o.Fields, (*Type).Equal)
}

// Union is what is known of a value that has one of two types.
func Union(a, b *Type) *Type {
	switch {
	case a == nil:
		return b
	case b == nil || a.Equal(b):
		return a
	case a.Kind == Null:
		return b.Optional()
	case b.Kind == Null:
		return a.Optional()
	case a.Kind != b.Kind:
		return AnyType
	}
	out := &Type{Kind: a.Kind, Maybe: a.Maybe || b.Maybe, Open: a.Open || b.Open, Least: min(a.Least, b.Least)}
	if a.Of == b.Of {
		out.Of = a.Of
	}
	if len(a.Words) > 0 && len(b.Words) > 0 {
		out.Words = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(a.Words), b.Words...))))
	}
	if a.Kind == Array {
		out.Item = Union(a.Item, b.Item)
	}
	if a.Kind == Object {
		out.Fields = unionFields(a, b)
	}
	return out
}

// unionFields joins the fields of two objects. A field that only one of them has may be missing.
func unionFields(a, b *Type) map[string]*Type {
	out := make(map[string]*Type, len(a.Fields)+len(b.Fields))
	for k, t := range a.Fields {
		if u, ok := b.Fields[k]; ok {
			out[k] = Union(t, u)
		} else {
			out[k] = lone(t, b)
		}
	}
	for k, t := range b.Fields {
		if _, ok := a.Fields[k]; !ok {
			out[k] = lone(t, a)
		}
	}
	return out
}

// lone is the type of a field that the other object does not name.
func lone(t, other *Type) *Type {
	if other.Open {
		return AnyType
	}
	return t.Optional()
}

// Field is the type of a field of an object, and false when the object cannot have it.
func (t *Type) Field(name string) (*Type, bool) {
	if f, ok := t.Fields[name]; ok {
		if t.Maybe {
			return f.Optional(), true
		}
		return f, true
	}
	return AnyType, t.Open || t.Kind == Any
}

// names lists the fields of an object in order.
func (t *Type) names() []string {
	return slices.Sorted(maps.Keys(t.Fields))
}

// String describes the type in words.
func (t *Type) String() string {
	s := t.Kind.String()
	if t.Kind == Array && t.Item != nil && t.Item.Kind != Any {
		s = "a list of " + strings.TrimPrefix(strings.TrimPrefix(t.Item.Kind.String(), "a "), "an ") + "s"
	}
	if t.Maybe {
		s += " that may be missing"
	}
	return s
}

// Nearest is the word closest to a misspelt one, empty when none is close.
func Nearest(word string, words []string) string {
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
