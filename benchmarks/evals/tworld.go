// The world of the temporal evaluation (evals/temporal.build_world and knowable): accounts whose plan, seat count
// and features change over 2026, written up as dated calls that state a change with its date, only show the new
// value, or look back, and the timeline the calls read so far justify.

package evals

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
)

// Statement is what one call says: subject, property, value and the days it names.
type Statement struct {
	S, P, V                 string
	Period                  int
	Many, Retro             bool
	Day, Start, End, Denied string
}

// Call is one dated call of the temporal world.
type Call struct {
	Ref, Date, Text string
	St              Statement
}

// plus adds days to an ISO day.
func plus(day string, n int) string {
	t, _ := time.Parse(time.DateOnly, day)
	return t.AddDate(0, 0, n).Format(time.DateOnly)
}

// daysBetween is b minus a in days.
func daysBetween(a, b string) int {
	ta, _ := time.Parse(time.DateOnly, a)
	tb, _ := time.Parse(time.DateOnly, b)
	return int(tb.Sub(ta).Hours() / 24)
}

// say writes a day the way a call does: ISO or "12 April 2026".
func say(day string, rng *seeded.Rand) string {
	t, _ := time.Parse(time.DateOnly, day)
	return seeded.Choice(rng, []string{day, fmt.Sprintf("%d %s", t.Day(), t.Format("January 2006"))})
}

// intRange is range(a, b).
func intRange(a, b int) []int {
	out := make([]int, 0, b-a)
	for i := a; i < b; i++ {
		out = append(out, i)
	}
	return out
}

// tworld builds the calls.
type tworld struct {
	rng   *seeded.Rand
	calls []Call
}

// call adds a call.
func (w *tworld) call(day, text string, st Statement) {
	st.Day = day
	w.calls = append(w.calls, Call{Ref: fmt.Sprintf("tcall-%03d", len(w.calls)+1), Date: day, Text: text, St: st})
}

// templates are the phrasings of a single-valued timeline: now, since, until, from-to.
type templates [4]string

// fill writes a template.
func fill(tpl, a, v, d, e string) string {
	return strings.NewReplacer("{a}", a, "{v}", v, "{d}", d, "{e}", e).Replace(tpl)
}

// hasPeriod tells whether a call already speaks of this period.
func (w *tworld) hasPeriod(acc, prop string, i int) bool {
	for _, c := range w.calls {
		if c.St.S == acc && c.St.P == prop && c.St.Period == i && !c.St.Many {
			return true
		}
	}
	return false
}

// timeline writes the calls of one single-valued timeline.
func (w *tworld) timeline(acc, prop string, pool []string, tpl templates) {
	rng := w.rng
	k := rng.RandInt(1, 3)
	starts := seeded.Sample(rng, intRange(20, 230), k)
	sort.Ints(starts)
	var values []string
	if pool != nil {
		values = seeded.Sample(rng, pool, k)
	} else {
		for _, x := range seeded.Sample(rng, intRange(20, 900), k) {
			values = append(values, fmt.Sprint(x))
		}
	}
	for i := range k {
		start := plus("2026-01-01", starts[i])
		end, span := "", 40
		if i+1 < k {
			end = plus("2026-01-01", starts[i+1])
			span = daysBetween(start, end)
		}
		base := Statement{S: acc, P: prop, V: values[i], Period: i}
		if rng.Random() < 0.55 {
			day := plus(start, rng.RandInt(1, max(1, span-1)))
			st := base
			st.Start = start
			w.call(day, fill(tpl[1], acc, values[i], say(start, rng), ""), st)
		}
		if rng.Random() < 0.8 || !w.hasPeriod(acc, prop, i) {
			day := plus(start, rng.RandInt(0, max(0, span-1)))
			w.call(day, fill(tpl[0], acc, values[i], "", ""), base)
		}
		if end != "" && tpl[2] != "" && rng.Random() < 0.4 {
			w.lookBack(base, tpl, start, end)
		}
	}
}

// lookBack writes a later call that says when a period ended, and maybe when it began.
func (w *tworld) lookBack(base Statement, tpl templates, start, end string) {
	rng := w.rng
	day := plus(end, rng.RandInt(5, 60))
	st := base
	st.End, st.Retro = end, true
	if rng.Random() < 0.5 {
		w.call(day, fill(tpl[2], base.S, base.V, say(end, rng), ""), st)
		return
	}
	st.Start = start
	d := say(start, rng)
	w.call(day, fill(tpl[3], base.S, base.V, d, say(end, rng)), st)
}

// features writes the many-valued feature calls of an account: switched on, some switched off again.
func (w *tworld) features(acc string, feats []string) {
	rng := w.rng
	for _, f := range seeded.Sample(rng, feats, 2) {
		start := plus("2026-01-01", rng.RandInt(10, 120))
		base := Statement{S: acc, P: "uses", V: f, Many: true}
		if rng.Random() < 0.5 {
			day := plus(start, rng.RandInt(1, 30))
			st := base
			st.Start = start
			w.call(day, fmt.Sprintf("%s uses %s since %s.", acc, f, say(start, rng)), st)
		} else {
			w.call(start, fmt.Sprintf("%s uses %s.", acc, f), base)
		}
		if rng.Random() < 0.5 {
			end := plus(start, rng.RandInt(45, 150))
			day := plus(end, rng.RandInt(0, 20))
			st := base
			st.Denied = end
			text := fmt.Sprintf("%s does not use %s.", acc, f)
			if day != end {
				text = fmt.Sprintf("%s does not use %s as of %s.", acc, f, say(end, rng))
			}
			w.call(day, text, st)
		}
	}
}

// BuildTemporalWorld makes the calls of the temporal world, and the accounts they are about.
func BuildTemporalWorld(seed, nAccounts int) ([]Call, []string, error) {
	g, err := LoadGold("saas_support", "")
	if err != nil {
		return nil, nil, err
	}
	names := map[string][]string{}
	for _, e := range g.Data.Entities {
		names[e.Cls] = append(names[e.Cls], e.Name)
	}
	if n := len(names["Feature"]); n < 2 {
		return nil, nil, fmt.Errorf("the temporal world needs two features for each account, the gold set has %d", n)
	}
	accounts := names["Account"][:min(nAccounts, len(names["Account"]))]
	w := &tworld{rng: seeded.New(uint64(seed))}
	for _, acc := range accounts {
		w.timeline(acc, "subscribesTo", names["Plan"], templates{"{a} is on {v}.", "{a} has been on {v} since {d}.",
			"{a} was on {v} until {d}.", "{a} was on {v} from {d} to {e}."})
		w.timeline(acc, "seatCount", nil, templates{"{a} has {v} seats.", "{a} has {v} seats as of {d}.", "", ""})
		w.features(acc, names["Feature"])
	}
	return w.calls, accounts, nil
}

// Interval is one value of a timeline and the days it held.
type Interval struct {
	S, P, V  string
	From, To string
	Many     bool
}

// Knowable is the timeline the given calls justify, per subject and property, sorted by start.
func Knowable(calls []Call) map[[2]string][]*Interval {
	per, order := knownIntervals(calls)
	for _, c := range calls {
		st := c.St
		if st.Denied == "" {
			continue
		}
		if x := per[st.S+"\x00"+st.P+"\x00"+st.V]; x != nil && x.From < st.Denied && (x.To == "" || st.Denied < x.To) {
			x.To = st.Denied
		}
	}
	out := map[[2]string][]*Interval{}
	for _, k := range order {
		x := per[k]
		out[[2]string{x.S, x.P}] = append(out[[2]string{x.S, x.P}], x)
	}
	for _, xs := range out {
		closeTimeline(xs)
	}
	return out
}

// knownIntervals are the values the calls show, each with the earliest start and end they state.
func knownIntervals(calls []Call) (map[string]*Interval, []string) {
	per := map[string]*Interval{}
	var order []string
	for _, c := range calls {
		st := c.St
		if st.Denied != "" {
			continue
		}
		k := st.S + "\x00" + st.P + "\x00" + st.V
		if !st.Many {
			k = fmt.Sprintf("%s#%d", k, st.Period)
		}
		x, ok := per[k]
		if !ok {
			x = &Interval{S: st.S, P: st.P, V: st.V, Many: st.Many}
			per[k] = x
			order = append(order, k)
		}
		start := st.Start
		if start == "" && !st.Retro {
			start = st.Day
		}
		if start != "" && (x.From == "" || start < x.From) {
			x.From = start
		}
		if st.End != "" && (x.To == "" || st.End < x.To) {
			x.To = st.End
		}
	}
	return per, order
}

// closeTimeline sorts a timeline by start and ends each single value where the next known one starts.
func closeTimeline(xs []*Interval) {
	sort.SliceStable(xs, func(i, j int) bool { return xs[i].From < xs[j].From })
	if xs[0].Many {
		return
	}
	for i, x := range xs {
		for _, y := range xs[i+1:] {
			if y.From != "" && y.From > x.From {
				if x.To == "" || y.From < x.To {
					x.To = y.From
				}
				break
			}
		}
	}
}

// valueAt is the set of values a timeline holds on a day.
func valueAt(tl []*Interval, day string) map[string]bool {
	out := map[string]bool{}
	for _, x := range tl {
		if (x.From != "" || x.To != "") && (x.From == "" || x.From <= day) && (x.To == "" || day < x.To) {
			out[x.V] = true
		}
	}
	return out
}
