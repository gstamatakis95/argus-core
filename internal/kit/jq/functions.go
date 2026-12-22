// The functions of jq that rules may use, each with the check of what it is given and the type of what it gives.

package jq

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/itchyny/gojq"
)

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
		"todate/0": on(Number, StringType), "startswith/1": words(BoolType), "endswith/1": words(BoolType),
		"ltrimstr/1": words(StringType), "rtrimstr/1": words(StringType), "split/1": words(List(StringType)),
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

// words is a function of a text that takes another text.
func words(out *Type) function {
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
