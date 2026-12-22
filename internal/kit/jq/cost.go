// What an expression costs, read off its text: how often it repeats what it is given, and how many lists it goes
// through inside each other.

package jq

import (
	"slices"

	"github.com/itchyny/gojq"
)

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
