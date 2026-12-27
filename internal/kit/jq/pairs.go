// The bound on what compares every item of one list with every item of another: contains, index and one list minus
// another. The interpreter does each of them in one step and looks at its time limit only between steps. So the check
// puts a call in front of them that counts first.

package jq

import "github.com/itchyny/gojq"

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
