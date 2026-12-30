// Looking at some records together: for each field, how many of them have it, what its values look like and how often
// they come again. What argus proposes for a kind, and the list of fields that people choose filters from, are both
// made from it.

package records

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// mostValues is how many different values of a field are told apart.
const mostValues = 1000

// seen is what is known of a field in some records.
type seen struct {
	path   string
	in     int            // records that have it
	values map[string]int // how many records have each value
	shapes [6]int         // how many values have each shape
	words  int            // of the longest value
	listed bool           // some record has it more than once
}

// view is some records looked at together.
type view struct {
	n      int
	fields map[string]*seen
	some   []store.Row
	keyed  []*seen // what keys found
}

// look looks at records.
func look(some []store.Row) *view {
	v := &view{n: len(some), fields: map[string]*seen{}, some: some}
	for _, r := range some {
		for path, texts := range store.Map(r, "fields") {
			f := v.fields[path]
			if f == nil {
				f = &seen{path: path, values: map[string]int{}}
				v.fields[path] = f
			}
			f.add(textsOf(texts))
		}
	}
	return v
}

// textsOf are the texts that a row has under a path.
func textsOf(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// add counts the values that one record has.
func (f *seen) add(texts []string) {
	f.in++
	f.listed = f.listed || len(texts) > 1
	once := map[string]bool{}
	for _, t := range texts {
		f.shapes[shapeOf(t)]++
		f.words = max(f.words, len(strings.Fields(t)))
		if _, known := f.values[t]; !once[t] && (known || len(f.values) < mostValues) {
			f.values[t]++
		}
		once[t] = true
	}
}

// shapeOf is what one value looks like.
func shapeOf(v string) pb.Shape {
	switch {
	case expr.IsNumber(v):
		return pb.Shape_SHAPE_NUMBER
	case v == "true" || v == "false":
		return pb.Shape_SHAPE_YES_NO
	case expr.IsDate(v) && len(v) <= len("2006-01-02T15:04:05.000000000-07:00"):
		return pb.Shape_SHAPE_DATE
	case record.IsProse(v):
		return pb.Shape_SHAPE_PROSE
	}
	return pb.Shape_SHAPE_TEXT
}

// shape is what the values look like: the shape they all have, else text, or prose when many of them are.
func (f *seen) shape() pb.Shape {
	all := 0
	for _, n := range f.shapes {
		all += n
	}
	for s, n := range f.shapes {
		if n == all {
			return pb.Shape(s) //nolint:gosec // one of six
		}
	}
	if 4*f.shapes[pb.Shape_SHAPE_PROSE] >= all {
		return pb.Shape_SHAPE_PROSE
	}
	return pb.Shape_SHAPE_TEXT
}

// repeats is how many records there are for each different value.
func (f *seen) repeats() float64 { return float64(f.in) / float64(max(1, len(f.values))) }

// often are the most frequent values.
func (f *seen) often(n int) []*pb.Often {
	vs := slices.SortedFunc(maps.Keys(f.values), func(a, b string) int {
		return cmp.Or(cmp.Compare(f.values[b], f.values[a]), cmp.Compare(a, b))
	})
	var out []*pb.Often
	for _, v := range vs[:min(n, len(vs))] {
		out = append(out, &pb.Often{Value: shortened(v), Records: count(f.values[v])})
	}
	return out
}

// sorted are the fields in the order that a person looks for them: those that most records have first, and of those the
// ones that lie less deep.
func (v *view) sorted() []*seen {
	return slices.SortedFunc(maps.Values(v.fields), func(a, b *seen) int {
		return cmp.Or(cmp.Compare(b.in, a.in), cmp.Compare(depth(a.path), depth(b.path)), cmp.Compare(a.path, b.path))
	})
}

// depth is how deep a field lies.
func depth(path string) int { return strings.Count(path, ".") + strings.Count(path, "[]") }

// mostShown is how many characters of a value a list shows.
const mostShown = 200

// shortened is a value as a list shows it.
func shortened(v string) string {
	if r := []rune(v); len(r) > mostShown {
		return string(r[:mostShown]) + "…"
	}
	return v
}

// count is a number for a message.
func count(n int) int32 { return int32(min(n, 1<<31-1)) } //nolint:gosec // capped
