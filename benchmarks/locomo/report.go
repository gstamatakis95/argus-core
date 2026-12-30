// The report: the share of right answers with its margin, by kind of question, why the others went wrong, what changed
// since the last run, and how the ontology grew. Questions about something that nobody said are counted on a line of
// their own and are in no other number, so that the scores measure what they always did.

package locomo

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/public"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// answersFile keeps every answer of the last run, reportFile is what people read.
const (
	answersFile = "answers.json"
	reportFile  = "report.md"
)

// z95 is how many standard errors a 95% margin is wide on each side.
const z95 = 1.959964

// part is one conversation done.
type part struct {
	id     string
	steps  []step
	rounds [][]answer // the answers of each time that the questions were asked
}

// report is a run over some conversations.
type report struct {
	setup string
	after int
	parts []*part
}

// every are the answers of all conversations when the questions were asked for the n-th time, from 0.
func (r *report) every(n int) []answer {
	var out []answer
	for _, p := range r.parts {
		out = append(out, p.rounds[n]...)
	}
	return out
}

// round is every without the questions about something that nobody said.
func (r *report) round(n int) []answer {
	return slices.DeleteFunc(r.every(n), func(a answer) bool { return a.Kind == public.Unsaid })
}

// refused counts the questions about something that nobody said, and as right those that argus did not answer.
func (r *report) refused() tally {
	_, by := counted(r.every(0))
	if t := by[public.Unsaid]; t != nil {
		return *t
	}
	return tally{}
}

// answers are those of the first time, which the tables are about.
func (r *report) answers() []answer { return r.round(0) }

// rounds is how often the questions were asked.
func (r *report) rounds() int {
	if len(r.parts) == 0 {
		return 0
	}
	return len(r.parts[0].rounds)
}

// spread is how the score moves when nothing but chance changes.
type spread struct {
	right    []int   // the right answers of each time
	mean     float64 // the mean share of right answers
	unsteady int     // the questions that were right at times and not at others
}

// spread compares the times that the questions were asked.
func (r *report) spread() spread {
	out, n, sum := spread{}, map[[2]string]int{}, 0
	for i := range r.rounds() {
		all, _ := counted(r.round(i))
		out.right, sum = append(out.right, all.right), sum+all.right
		for _, a := range r.round(i) {
			if a.Verdict == right {
				n[[2]string{a.Conversation, a.Question}]++
			}
		}
	}
	for _, k := range n {
		if k < r.rounds() {
			out.unsteady++
		}
	}
	out.mean = basic.Round(metrics.Div(float64(sum), float64(r.rounds()*len(r.answers()))), 4)
	return out
}

// text says it in a paragraph, or nothing when the questions were asked once.
func (s spread) text() string {
	if len(s.right) < 2 {
		return ""
	}
	return fmt.Sprintf("\nAsked %d times, %s were right. That is %.1f%% on average, from %d to %d. "+
		"%d questions were not right every time but at least once. The tables are about the first time.\n",
		len(s.right),
		strings.Trim(strings.ReplaceAll(fmt.Sprint(s.right), " ", ", "), "[]"), 100*s.mean, slices.Min(s.right),
		slices.Max(s.right), s.unsteady)
}

// tally counts answers.
type tally struct{ asked, right, partly int }

// counted counts the answers in all and by kind.
func counted(as []answer) (tally, map[string]*tally) {
	all, by := tally{}, map[string]*tally{}
	for _, a := range as {
		if by[a.Kind] == nil {
			by[a.Kind] = &tally{}
		}
		for _, t := range []*tally{&all, by[a.Kind]} {
			t.asked++
			switch a.Verdict {
			case right:
				t.right++
			case partly:
				t.partly++
			}
		}
	}
	return all, by
}

// share is the share of right answers.
func (t tally) share() float64 {
	return basic.Round(metrics.Div(float64(t.right), float64(t.asked)), 4)
}

// margin is Wilson's 95% interval of a share p of n questions.
func margin(p float64, n int) (low, high float64) {
	if n == 0 {
		return 0, 1
	}
	k, zz := float64(n), z95*z95
	mid := (p + zz/(2*k)) / (1 + zz/k)
	off := z95 / (1 + zz/k) * math.Sqrt(p*(1-p)/k+zz/(4*k*k))
	return max(0, mid-off), min(1, mid+off)
}

// cost is what the answers of the models are worth, the kept ones at their price.
func (r *report) cost() (loading, asking float64) {
	for _, p := range r.parts {
		for _, s := range p.steps {
			loading += s.CostUSD
		}
		for _, as := range p.rounds {
			for _, a := range as {
				asking += a.CostUSD
			}
		}
	}
	return loading, asking
}

// scores is the result without any words of the data, so that it can be committed.
func (r *report) scores() M {
	all, by := counted(r.answers())
	low, high := margin(all.share(), all.asked)
	kinds, growth := M{}, M{}
	for k, t := range by {
		kinds[k] = M{"questions": t.asked, "right": t.right, "partly": t.partly}
	}
	for _, p := range r.parts {
		growth[p.id] = p.steps
	}
	loading, asking := r.cost()
	s, no := r.spread(), r.refused()
	return M{"setup": r.setup, "headline": M{"right": s.mean}, "right_each_time": s.right, "unsteady": s.unsteady,
		"questions": all.asked, "right": all.right, "partly": all.partly,
		"worded_by_model": worded(r.answers()), "kinds": kinds,
		"refused_rightly": M{"questions": no.asked, "right": no.right},
		"margin_95":       []float64{basic.Round(low, 4), basic.Round(high, 4)}, "after_sessions": r.after,
		"growth": growth, "cost_usd": M{"loading": basic.Round(loading, 4), "asking": basic.Round(asking, 4)}}
}

// write puts the report and every answer in a folder, and compares with the answers that are there. It returns what
// changed in a line.
func (r *report) write(dir string) (string, error) {
	file := filepath.Join(filepath.Clean(dir), answersFile)
	was, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var before []answer
	if err == nil {
		if err := json.Unmarshal(was, &before); err != nil {
			return "", err
		}
	}
	var every []answer
	for i := range r.rounds() {
		every = append(every, r.every(i)...)
	}
	b, err := json.MarshalIndent(every, "", " ")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	return movedSince(before, r.answers()).news(), errors.Join(os.WriteFile(file, b, 0o600),
		os.WriteFile(filepath.Join(filepath.Clean(dir), reportFile), []byte(r.markdown(before)), 0o600))
}

// markdown writes the report.
func (r *report) markdown(before []answer) string {
	var b strings.Builder
	as := r.answers()
	all, by := counted(as)
	low, high := margin(all.share(), all.asked)
	fmt.Fprintf(&b, "# LoCoMo, answered by argus\n\n%d of %d answers are right, %.1f%% (between %.1f%% and %.1f%% "+
		"with 95%% confidence). %d more are partly right.\n", all.right, all.asked, 100*all.share(), 100*low, 100*high,
		all.partly)
	if no := r.refused(); no.asked > 0 {
		fmt.Fprintf(&b, "\nRefused rightly: %d of %d questions about something that nobody said (%.1f%%). They are in "+
			"no other number here.\n", no.right, no.asked, 100*no.share())
	}
	if r.setup == Standard {
		b.WriteString("\nSetup: standard, the prompts that argus is shipped with and no guidance.\n")
	} else {
		fmt.Fprintf(&b, "\nSetup: %s, with prompts or guidance of its own.\n", r.setup)
	}
	b.WriteString(r.spread().text())
	since := movedSince(before, as)
	if n := since.news(); n != "" {
		b.WriteString("\n" + n + "\n")
	}
	if r.after > 0 {
		fmt.Fprintf(&b, "\nAsked as argus knew it after %d sessions, and only what was said by then.\n", r.after)
	}
	fmt.Fprintf(&b, "\nA model worded %d of the answers, and rules the others.\n", worded(as))
	loading, asking := r.cost()
	fmt.Fprintf(&b, "\nThe answers of the models are worth $%.2f for loading and $%.2f for asking and "+
		"judging. What was paid is less when some of them were kept.\n\n"+
		"| Kind | Questions | Right | Partly |\n| --- | --- | --- | --- |\n", loading, asking)
	for _, k := range slices.Sorted(maps.Keys(by)) {
		fmt.Fprintf(&b, "| %s | %d | %d (%.0f%%) | %d |\n", k, by[k].asked, by[k].right, 100*by[k].share(),
			by[k].partly)
	}
	b.WriteString(causes(as) + notes(as) + since.list())
	for _, p := range r.parts {
		b.WriteString(p.growth())
	}
	return b.String()
}

// worded counts the answers that a model wrote. Rules write when argus finds nothing or the model fails.
func worded(as []answer) int {
	n := 0
	for _, a := range as {
		if a.Writer == "model" {
			n++
		}
	}
	return n
}

// causes counts why answers are not right.
func causes(as []answer) string {
	n := map[string]int{}
	for _, a := range as {
		n[a.Cause]++
	}
	var b strings.Builder
	b.WriteString("\n## Why the others are not right\n\n| Reason | Answers |\n| --- | --- |\n")
	for _, c := range []string{askedBack, neverRead, notFound, misread, unknown} {
		fmt.Fprintf(&b, "| %s | %d |\n", c, n[c])
	}
	return b.String()
}

// notes counts why rules wrote answers that a model was asked for, the most frequent reason first.
func notes(as []answer) string {
	n := map[string]int{}
	for _, a := range as {
		if a.Note != "" {
			n[a.Note]++
		}
	}
	if len(n) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Why rules wrote an answer and not the model\n\n| Reason | Answers |\n| --- | --- |\n")
	for _, k := range slices.SortedFunc(maps.Keys(n), func(x, y string) int {
		return cmp.Or(cmp.Compare(n[y], n[x]), cmp.Compare(x, y))
	}) {
		fmt.Fprintf(&b, "| %s | %d |\n", k, n[k])
	}
	return b.String()
}

// moved are the questions of the last run that got another verdict.
type moved struct {
	asked         int // how many were asked in both runs
	better, worse []string
}

// movedSince compares the answers with those of the last run, each the first time it was asked.
func movedSince(before, now []answer) moved {
	was, out := map[[2]string]string{}, moved{}
	for _, a := range before {
		if a.Again == 0 {
			was[[2]string{a.Conversation, a.Question}] = a.Verdict
		}
	}
	for _, a := range now {
		old, ok := was[[2]string{a.Conversation, a.Question}]
		if ok {
			out.asked++
		}
		switch {
		case !ok || (old == right) == (a.Verdict == right):
		case a.Verdict == right:
			out.better = append(out.better, a.Question)
		default:
			out.worse = append(out.worse, a.Question)
		}
	}
	return out
}

// news says in a line how many answers changed sides, and whether that is more than chance. When both runs are equally
// good, an answer that changes goes either way. This is McNemar's test at 95%, corrected for small counts.
func (m moved) news() string {
	up, down := len(m.better), len(m.worse)
	if m.asked == 0 {
		return ""
	}
	if up+down == 0 {
		return "No answer changed sides since the last run."
	}
	word := "That can be chance"
	if diff := math.Abs(float64(up-down)) - 1; up != down && diff*diff > z95*z95*float64(up+down) {
		word = "That is more than chance"
	}
	return fmt.Sprintf("Since the last run %d of %d answers changed sides: %d are now right, %d no longer. %s.",
		up+down, m.asked, up, down, word)
}

// list names the questions that changed sides.
func (m moved) list() string {
	if len(m.better)+len(m.worse) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Since the last run\n")
	for _, x := range []struct {
		title string
		qs    []string
	}{{"No longer right", m.worse}, {"Now right", m.better}} {
		fmt.Fprintf(&b, "\n%s: %d\n\n", x.title, len(x.qs))
		for _, q := range x.qs {
			fmt.Fprintf(&b, "- %s\n", q)
		}
	}
	return b.String()
}

// growth writes how the ontology of a conversation grew, session by session.
func (p *part) growth() string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n## How the ontology of %s grew\n\n| Session | Day | Classes | Properties | Entities | Facts | "+
		"New | Gone |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n", p.id)
	for _, s := range p.steps {
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %s | %s |\n", s.Session, s.Day, s.Classes, s.Properties,
			s.Entities, s.Facts, strings.Join(s.added, ", "), strings.Join(s.gone, ", "))
	}
	return b.String()
}
