// What the pictures of a tree are drawn from: how many documents of each subject are about which time, which subjects
// beside each other share documents, and how much the words of a subject say.

package taxonomies

import (
	"cmp"
	"math"
	"slices"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	mostPeriods = 24  // of a picture over time
	mostShared  = 500 // the pairs of subjects that are kept
	// The length of a day as dates have it.
	dayLong = len(time.DateOnly)
)

// dayOf is the day a document is about, or the one it came in on. It is empty when neither can be read.
func dayOf(d documents.Document) string {
	for _, s := range []string{d.Date, d.CreatedAt} {
		if len(s) >= dayLong {
			if _, err := time.Parse(time.DateOnly, s[:dayLong]); err == nil {
				return s[:dayLong]
			}
		}
	}
	return ""
}

// lengths are the lengths of a period as stats hold them.
var lengths = map[string]pb.Every{"day": pb.Every_EVERY_DAY, "week": pb.Every_EVERY_WEEK,
	"month": pb.Every_EVERY_MONTH, "quarter": pb.Every_EVERY_QUARTER, "year": pb.Every_EVERY_YEAR}

// starting is the first day of the period that a day is in.
func starting(every string, t time.Time) time.Time {
	y, m, d := t.Date()
	switch every {
	case "week":
		d -= (int(t.Weekday()) + 6) % 7
	case "month":
		d = 1
	case "quarter":
		m, d = (m-1)/3*3+1, 1
	case "year":
		m, d = 1, 1
	}
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// after is the first day of the next period.
func after(every string, t time.Time) time.Time {
	switch every {
	case "week":
		return t.AddDate(0, 0, 7)
	case "month":
		return t.AddDate(0, 1, 0)
	case "quarter":
		return t.AddDate(0, 3, 0)
	case "year":
		return t.AddDate(1, 0, 0)
	}
	return t.AddDate(0, 0, 1)
}

// calendar is a time in periods of one length.
type calendar struct {
	every string
	days  []string // the first one of each period
}

// calendarOf takes the shortest periods that are few enough for the days of some documents. When even years are too
// many, the last ones are kept and what came before counts to the first of them.
func calendarOf(days map[string]int) calendar {
	first, last := "", ""
	for d := range days {
		if d != "" && (first == "" || d < first) {
			first = d
		}
		last = max(last, d)
	}
	if first == "" {
		return calendar{}
	}
	from, _ := time.Parse(time.DateOnly, first)
	to, _ := time.Parse(time.DateOnly, last)
	for _, every := range []string{"day", "week", "month", "quarter", "year"} {
		c := calendar{every: every}
		if to.Sub(from).Hours()/24 > mostPeriods*400 && every != "year" {
			continue
		}
		for t := starting(every, from); !t.After(to); t = after(every, t) {
			c.days = append(c.days, t.Format(time.DateOnly))
		}
		if len(c.days) <= mostPeriods || every == "year" {
			c.days = c.days[max(0, len(c.days)-mostPeriods):]
			return c
		}
	}
	return calendar{}
}

// starts are the first days of the periods.
func (c calendar) starts() []string { return c.days }

// count adds up the documents of each day by period. Those without a day count to none.
func (c calendar) count(days map[string]int) []int {
	out := make([]int, len(c.days))
	for day, n := range days {
		if day == "" || len(out) == 0 {
			continue
		}
		i, exact := slices.BinarySearch(c.days, day)
		if !exact {
			i--
		}
		out[max(i, 0)] += n
	}
	return out
}

// shared is two subjects with the same parent and the documents that both have.
type shared struct {
	A string `json:"a"`
	B string `json:"b"`
	N int    `json:"n"`
}

// lineage is a subject with those above it, from the top down.
func lineage(t *shape.Tree, id string) []string {
	var out []string
	for s, ok := t.Get(id); ok; s, ok = t.Get(s.Parent) {
		out = append(out, s.ID)
	}
	slices.Reverse(out)
	return out
}

// sharedIn counts the documents that subjects beside each other share. Two places of a document count where their ways
// from the top part, once for each document.
func sharedIn(t *shape.Tree, docs map[string][]string) []shared {
	in, lines := map[string][]string{}, map[string][]string{}
	for id, ds := range docs {
		if id == "" {
			continue
		}
		lines[id] = lineage(t, id)
		for _, d := range ds {
			in[d] = append(in[d], id)
		}
	}
	n := map[[2]string]int{}
	for _, ids := range in {
		pairs := map[[2]string]bool{}
		for i, a := range ids {
			for _, b := range ids[i+1:] {
				if p, ok := parting(lines[a], lines[b]); ok {
					pairs[p] = true
				}
			}
		}
		for p := range pairs {
			n[p]++
		}
	}
	out := make([]shared, 0, len(n))
	for p, k := range n {
		out = append(out, shared{p[0], p[1], k})
	}
	slices.SortFunc(out, func(a, b shared) int {
		return cmp.Or(cmp.Compare(b.N, a.N), cmp.Compare(a.A, b.A), cmp.Compare(a.B, b.B))
	})
	return out[:min(len(out), mostShared)]
}

// parting are the two subjects at which two ways from the top part, false when one is on the way to the other.
func parting(a, b []string) ([2]string, bool) {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return [2]string{min(a[i], b[i]), max(a[i], b[i])}, true
		}
	}
	return [2]string{}, false
}

// overlaps reads the pairs from stats, without those of a subject that is gone.
func overlaps(from map[string]any, there map[string]bool) []*pb.Overlap {
	var out []*pb.Overlap
	list, _ := from["shared"].([]any)
	for _, x := range list {
		r, _ := x.(map[string]any)
		a, b := store.Str(r, "a"), store.Str(r, "b")
		if there[a] && there[b] {
			out = append(out, &pb.Overlap{A: a, B: b, Documents: basic.Int32(int(store.Int(r, "n")))})
		}
	}
	return out
}

// counts reads a list of numbers from stats.
func counts(v any) []int32 {
	list, _ := v.([]any)
	out := make([]int32, len(list))
	for i, x := range list {
		out[i] = basic.Int32(int(store.Int(store.Row{"n": x}, "n")))
	}
	return out
}

// spoken are the words that say most, without those that people took away.
func spoken(p shape.Profile, without []string) []*pb.Word {
	var out []*pb.Word
	for _, w := range p.Top(shownWords + len(without)) {
		if len(out) < shownWords && !slices.Contains(without, w) {
			out = append(out, &pb.Word{Text: w, Weight: p[w]})
		}
	}
	for i := range out {
		out[len(out)-1-i].Weight = math.Round(out[len(out)-1-i].Weight/out[0].Weight*100) / 100
	}
	return out
}
