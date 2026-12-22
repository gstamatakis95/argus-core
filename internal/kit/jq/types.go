// The types an expression is checked with. A type says what a JSON value looks like: its kind, whether it may be
// missing, the fields of an object, the items of a list and, for a text, the words it can be.

package jq

import (
	"maps"
	"slices"
	"strings"
)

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
