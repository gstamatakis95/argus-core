// Links between kinds. A ticket with the customer_id C-100 speaks of the customer whose own id is C-100. When records
// of both kinds are there, the field leads to that record, and not to a thing that is called C-100. A link is only
// proposed when the values bear it out: most of them have to be the ids of records of the other kind. When the name of
// the field says nothing about the kind, nearly all of them have to be, and numbers are not enough, because small
// numbers are in every list of ids.

package records

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
)

const (
	mostLinks   = 6   // links of a kind to others
	linkSample  = 200 // records of each kind that are compared
	mostProbed  = 50  // values of a field that are looked for among the ids of a kind
	fewestAlike = 3   // values that have to be found when the names say nothing
	shortestID  = 3   // characters of such a value
	mostPoint   = 500 // fields of a kind that may lead to others, those that most records have
	mostKeys    = 100 // fields of a kind that others may lead to
)

var (
	// marks are the words at the end of the name of a field that only say that it is an id.
	marks = wordsOf(strings.Join(naming, " ") + " no nr num ref reference")
	// people are words for somebody. A field called owner may hold the id of an employee.
	people = wordsOf("owner assignee reporter author manager employee contact user person member account supervisor " +
		"lead")
	// kin are the words for a field that names another record of the same kind.
	kin = wordsOf("parent manager supervisor lead predecessor previous successor next original duplicate replaces " +
		"related root blocked")
)

// pointer is a field whose values are those of a field of another kind.
type pointer struct {
	field string
	to    *kind
	by    string
	// sure tells that nearly all values were found, and told that the names agree.
	sure, told bool
	found      int
}

// finder looks for values in a field of the records of a kind. It tells how many of them it found, and whether one
// belongs to several records.
type finder func(to *kind, by string, values []string) (found int, several bool, err error)

// noun is what the name of a field speaks of, without the part that says that it is an id: customer for customer_id
// and for customer.id.
func noun(path string) string {
	for _, part := range []string{record.Last(path), record.Last(record.Parent(path))} {
		ws := strings.Fields(split(part))
		for len(ws) > 0 && marks[ws[len(ws)-1]] {
			ws = ws[:len(ws)-1]
		}
		if len(ws) > 0 {
			return strings.Join(ws, " ")
		}
	}
	return ""
}

// calls tells whether a word at the end of a text is the name of a kind.
func calls(text string, k *kind) bool {
	word, name := singular(lastWord(text)), singular(lastWord(strings.ToLower(k.name)))
	return word != "" && word == name
}

// akin tells whether a field names another record of its own kind.
func akin(path string) bool {
	return slices.ContainsFunc(strings.Fields(split(record.Last(path))), func(w string) bool { return kin[w] })
}

// identifies tells whether the name of a field says that it holds an id.
func identifies(path string) bool { return marks[lastWord(split(record.Last(path)))] }

// agree tells whether the names say that a field holds the ids of a kind.
func agree(f string, to *kind, by string) bool {
	of := noun(f)
	if name := split(record.Last(f)); name == split(record.Last(by)) && !marks[name] {
		return true
	}
	return identifies(by) && (calls(of, to) ||
		people[singular(lastWord(of))] && people[singular(lastWord(strings.ToLower(to.name)))])
}

// keys are the fields that tell the records apart: nearly all records have one, each another value. Those that are
// named like an id come first, so that they are among the ones that count when there are many.
func (v *view) keys() []*seen {
	if v.keyed != nil {
		return v.keyed
	}
	var ids, others []*seen
	for _, f := range v.sorted() {
		s := f.shape()
		switch {
		case f.listed || 20*f.in < 19*v.n || len(f.values) < min(f.in, mostValues) || f.words > 6 ||
			strings.Contains(f.path, "[]") || depth(f.path) > 1 || !f.fits() ||
			s != pb.Shape_SHAPE_TEXT && s != pb.Shape_SHAPE_NUMBER:
		case identifies(f.path):
			ids = append(ids, f)
		default:
			others = append(others, f)
		}
	}
	v.keyed = append(ids, others...)
	v.keyed = v.keyed[:min(len(v.keyed), mostKeys)]
	return v.keyed
}

// points tells whether the values of a field could be ids of other records.
func (f *seen) points() bool {
	s := f.shape()
	return f.called() && f.in >= 2 && depth(f.path) <= deepest && f.words <= 6 && f.fits() &&
		(s == pb.Shape_SHAPE_TEXT || s == pb.Shape_SHAPE_NUMBER)
}

// alikeIn is how many values two fields share, those apart that are too short to mean anything.
func (f *seen) alikeIn(g *seen) int {
	n := 0
	for v := range f.values {
		if g.values[v] > 0 && utf8.RuneCountInString(v) >= shortestID {
			n++
		}
	}
	return n
}

// probe is some values of a field, the same ones each time.
func (f *seen) probe() []string {
	vs := slices.Sorted(maps.Keys(f.values))
	step := max(1, len(vs)/mostProbed)
	var out []string
	for i := 0; i < len(vs) && len(out) < mostProbed; i += step {
		out = append(out, vs[i])
	}
	return out
}

// links finds the fields of a kind that lead to records of the kinds in views.
func (v *view) links(from *kind, to []*kind, views map[*kind]*view, find finder) ([]pointer, error) {
	var out []pointer
	fields := v.sorted()
	for _, f := range fields[:min(len(fields), mostPoint)] {
		if !f.points() || calls(noun(f.path), from) && !akin(f.path) {
			continue
		}
		var best pointer
		for _, k := range to {
			l, err := f.leads(from, k, views[k], find)
			if err != nil {
				return nil, err
			}
			if l.to != nil && (best.to == nil || l.told && !best.told || l.told == best.told && l.found > best.found) {
				best = l
			}
		}
		if best.to != nil {
			out = append(out, best)
		}
	}
	return out[:min(len(out), mostLinks)], nil
}

// may tells whether it is worth looking for the values of f in a field of a kind, and whether their names agree.
func (f *seen) may(from, to *kind, g *seen) (told, worth bool) {
	if from == to {
		told = akin(f.path) && f.path != g.path && identifies(g.path)
		return told, told
	}
	if agree(f.path, to, g.path) {
		return true, true
	}
	return false, identifies(g.path) && f.shape() != pb.Shape_SHAPE_NUMBER && f.alikeIn(g) >= fewestAlike
}

// leads finds the field of a kind that has the values of f. The pointer has no kind when there is none.
func (f *seen) leads(from, to *kind, v *view, find finder) (pointer, error) {
	var best pointer
	for _, g := range v.keys() {
		told, worth := f.may(from, to, g)
		if !worth {
			continue
		}
		values := f.probe()
		n, several, err := find(to, g.path, values)
		if err != nil {
			return best, err
		}
		l := pointer{field: f.path, to: to, by: g.path, told: told, found: n, sure: 10*n >= 9*len(values)}
		if !several && n > best.found && (l.sure || told && 2*n >= len(values)) {
			best = l
		}
	}
	return best, nil
}

// linked puts links in the place of the rules for the same fields. Where another field of the same thing has its name,
// the link takes over when nearly all of its records are there, because the others would lose that name.
func (v *view) linked(rules []Rule, links []pointer) []Rule {
	out := slices.Clone(rules)
	for _, l := range links {
		r := Rule{Field: l.field, Goes: thing, Name: l.to.name, Of: l.to.id, By: l.by}
		at := slices.IndexFunc(out, func(o Rule) bool { return o.Thing() && v.group(o.Field) == v.group(l.field) })
		if at >= 0 && out[at].Field != l.field {
			if out[at].Of != "" || !l.sure {
				continue
			}
			for i := range out {
				if out[i].About == out[at].Field {
					out[i].About = l.field
				}
			}
			out[at].Field = l.field
		}
		if at = slices.IndexFunc(out, func(o Rule) bool { return o.Thing() && o.Field == l.field }); at >= 0 {
			out[at] = r
			out = slices.DeleteFunc(out, func(o Rule) bool { return !o.Thing() && o.Field == l.field })
			continue
		}
		out = slices.DeleteFunc(out, func(o Rule) bool { return o.Field == l.field })
		out = append([]Rule{r}, out...)
	}
	return out
}

// group is the thing that a field names, the same for customer_id and customer_name.
func (v *view) group(path string) string {
	if f := v.fields[path]; f != nil {
		if c, ok := v.names(f); ok {
			return c.of
		}
	}
	return path
}

// signature tells which kinds there are and from how many records argus last proposed the rules of each.
func signature(ks []*kind) string {
	var b strings.Builder
	for _, k := range ks {
		fmt.Fprintln(&b, k.id, k.name, k.active, k.proposed(), k.learned)
	}
	return b.String()
}
