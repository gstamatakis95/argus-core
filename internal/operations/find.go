// Looking operations up: every area with the names in it, the ones that match some words, or all about a few.

package operations

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/operations"
)

// found is an operation as a search shows it. The arguments are there when the agent named it, or when few match.
type found struct {
	Name      string         `json:"name"`
	Area      string         `json:"area"`
	Does      string         `json:"does"`
	Run       string         `json:"run_with"`
	Undo      string         `json:"undo,omitempty"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

// few is how many matches are shown with their arguments.
const few = 3

// find answers find_operations.
func (s *Set) find(a in) map[string]any {
	if len(a.Names) > 0 {
		return s.named(a.Names)
	}
	words := strings.Fields(strings.ToLower(strings.ReplaceAll(a.Query, "_", " ")))
	if len(words) == 0 && a.Area == "" {
		return s.overview()
	}
	type hit struct {
		o     *operations.Operation
		area  string
		score int
	}
	var hits []hit
	known := false
	for _, ar := range s.areas {
		if a.Area != "" && !strings.EqualFold(a.Area, ar.Name) {
			continue
		}
		known = true
		for _, o := range ar.Operations {
			if n := score(o, ar, words); n > 0 || len(words) == 0 {
				hits = append(hits, hit{o, ar.Name, n})
			}
		}
	}
	if !known {
		return failed(s.unknownArea(a.Area))
	}
	slices.SortStableFunc(hits, func(x, y hit) int { return cmp.Compare(y.score, x.score) })
	out, limit := []found{}, len(hits)
	if len(words) > 0 {
		limit = min(limit, maxFound)
	}
	for i, h := range hits[:limit] {
		out = append(out, shown(h.o, h.area, len(words) > 0 && i < few))
	}
	return map[string]any{"total": len(hits), "operations": out}
}

// overview is every area with the names of its operations.
func (s *Set) overview() map[string]any {
	areas := []map[string]any{}
	for _, a := range s.areas {
		names := []string{}
		for _, o := range a.Operations {
			names = append(names, o.Name)
		}
		areas = append(areas, map[string]any{"area": a.Name, "about": a.About, "operations": names})
	}
	return map[string]any{"areas": areas}
}

// named is all about some operations.
func (s *Set) named(names []string) map[string]any {
	out, missing := []found{}, []string{}
	for _, n := range names {
		if s.by[n] == nil {
			missing = append(missing, n)
		}
	}
	for _, a := range s.areas {
		for _, o := range a.Operations {
			if slices.Contains(names, o.Name) {
				out = append(out, shown(o, a.Name, true))
			}
		}
	}
	if len(out) == 0 {
		return failed(s.unknown(missing[0]))
	}
	res := map[string]any{"operations": out}
	if len(missing) > 0 {
		res["unknown"] = missing
	}
	return res
}

// unknown says that there is no operation of a name, and which ones are like it.
func (s *Set) unknown(name string) string {
	hint := textutil.Offer(name, textutil.Names(basic.SortedKeys(s.by)))
	if hint == "" {
		hint = findTool + " finds operations by what they do."
	}
	return fmt.Sprintf("There is no operation %q. %s", name, hint)
}

// unknownArea says that there is no area of a name, and which there are.
func (s *Set) unknownArea(name string) string {
	names := make([]string, len(s.areas))
	for i, a := range s.areas {
		names[i] = a.Name
	}
	return fmt.Sprintf("There is no area %q. The areas are %s.", name, strings.Join(names, ", "))
}

// shown is one operation, with its arguments when asked.
func shown(o *operations.Operation, area string, arguments bool) found {
	f := found{Name: o.Name, Area: area, Does: o.Does, Run: changeTool}
	if o.Reads {
		f.Run = readTool
	}
	if arguments {
		f.Arguments, f.Undo = o.Input, undoing(o)
	}
	return f
}

// score says how well an operation fits some words: a word in the name counts most, then one in the area, then one in
// the description.
func score(o *operations.Operation, a *operations.Area, words []string) int {
	n := 0
	for _, w := range words {
		if len(w) > 3 {
			w = strings.TrimSuffix(w, "s")
		}
		switch {
		case strings.Contains(o.Name, w):
			n += 5
		case strings.Contains(a.Name, w):
			n += 3
		case strings.Contains(strings.ToLower(o.Does), w):
			n += 2
		}
	}
	return n
}
