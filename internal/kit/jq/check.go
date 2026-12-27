// The check of an expression. It walks the parsed expression with the type of the input in hand and works out the
// type of every part, so that each mistake is reported in the words of the person who wrote it.

package jq

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/itchyny/gojq"
)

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
		t.Func = &gojq.Func{Name: clock}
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
