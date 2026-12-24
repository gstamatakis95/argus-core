// The report: the scores of each variant, in all and by kind of question, what changed since an earlier report, and
// the questions that went wrong, which is where the next improvement is.

package quiz

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Report is one run.
type Report struct {
	At        time.Time `json:"at"`
	Note      string    `json:"note,omitempty"`
	Split     string    `json:"split,omitempty"`
	Mode      string    `json:"mode"`
	Questions int       `json:"questions"`
	Sets      []*Set    `json:"variants"`
}

// Set is one variant with its answers.
type Set struct {
	Name       string             `json:"name"`
	Total      Scores             `json:"total"`
	Kinds      map[string]Scores  `json:"by_kind"`
	Agreement  []*Agreement       `json:"agreement"`
	CostUSD    float64            `json:"cost_usd"`
	CostByStep map[string]float64 `json:"cost_by_step,omitempty"`
	Seconds    float64            `json:"seconds"`
	Slow       float64            `json:"p95_seconds"` // 95 of 100 answers came faster
	Answers    []*Answer          `json:"answers"`
}

// Scores are means over questions. One that no question measures is nil.
type Scores struct {
	N            int      `json:"n"`
	Right        *float64 `json:"right"`       // share that the judge calls right
	Judged       *float64 `json:"judge_score"` // a partly right answer counts half
	Rule         *float64 `json:"right_by_rule"`
	ItemF1       *float64 `json:"item_f1"`
	WordF1       *float64 `json:"word_f1"`
	SourceRecall *float64 `json:"source_recall"`
	Stale        *float64 `json:"said_wrong"` // share of answers with something in it that must not be there
	Failed       int      `json:"failed"`
}

// columns are the scores in the order of a table.
var columns = []struct {
	name string
	of   func(Scores) *float64
}{
	{"Right", func(s Scores) *float64 { return s.Right }},
	{"Judge score", func(s Scores) *float64 { return s.Judged }},
	{"Right by rule", func(s Scores) *float64 { return s.Rule }},
	{"Item F1", func(s Scores) *float64 { return s.ItemF1 }},
	{"Word F1", func(s Scores) *float64 { return s.WordF1 }},
	{"Sources found", func(s Scores) *float64 { return s.SourceRecall }},
	{"Said something wrong", func(s Scores) *float64 { return s.Stale }},
}

// mean is the mean of what a function gives, leaving out nil. Nil when nothing is left.
func mean(as []*Answer, of func(*Answer) *float64) *float64 {
	sum, n := 0.0, 0
	for _, a := range as {
		if v := of(a); v != nil {
			sum, n = sum+*v, n+1
		}
	}
	if n == 0 {
		return nil
	}
	sum /= float64(n)
	return &sum
}

// points is what a verdict is worth, nil for none.
func points(verdict string, partly float64) *float64 {
	v, ok := map[string]float64{Right: 1, Partly: partly, Wrong: 0}[verdict]
	if !ok {
		return nil
	}
	return &v
}

// scoresOf sums up some answers. A question that could not be asked counts as wrong for the judge too.
func scoresOf(as []*Answer, judged bool) Scores {
	verdict := func(a *Answer) string {
		if judged && a.Judge == "" && a.Text == "" {
			return Wrong
		}
		return a.Judge
	}
	out := Scores{N: len(as),
		Right:        mean(as, func(a *Answer) *float64 { return points(verdict(a), 0) }),
		Judged:       mean(as, func(a *Answer) *float64 { return points(verdict(a), 0.5) }),
		Rule:         mean(as, func(a *Answer) *float64 { return points(a.Rule, 0) }),
		ItemF1:       mean(as, func(a *Answer) *float64 { return a.ItemF1 }),
		WordF1:       mean(as, func(a *Answer) *float64 { return a.WordF1 }),
		SourceRecall: mean(as, func(a *Answer) *float64 { return a.SourceRecall }),
		Stale: mean(as, func(a *Answer) *float64 {
			v := float64(min(1, len(a.Said)))
			return &v
		})}
	for _, a := range as {
		if a.Error != "" {
			out.Failed++
		}
	}
	return out
}

// sum fills in the scores of a variant from its answers.
func (s *Set) sum() {
	judged := slices.ContainsFunc(s.Answers, func(a *Answer) bool { return a.Judge != "" })
	s.Total = scoresOf(s.Answers, judged)
	kinds := map[string][]*Answer{}
	var rule, second, person [][2]string
	var took []float64
	for _, a := range s.Answers {
		kinds[a.Kind] = append(kinds[a.Kind], a)
		rule = append(rule, [2]string{a.Judge, a.Rule})
		second = append(second, [2]string{a.Judge, a.Second})
		person = append(person, [2]string{a.Judge, a.Person})
		took = append(took, a.Seconds)
	}
	s.Kinds = map[string]Scores{}
	for k, as := range kinds {
		s.Kinds[k] = scoresOf(as, judged)
	}
	for _, x := range []*Agreement{agree("judge and rule", rule), agree("judge and second judge", second),
		agree("judge and person", person)} {
		if x != nil {
			s.Agreement = append(s.Agreement, x)
		}
	}
	slices.Sort(took)
	if len(took) > 0 {
		s.Slow = took[(len(took)-1)*95/100]
	}
}

// percent writes a share, a dash for none.
func percent(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", 100**v)
}

// Markdown writes the report for people. before is an earlier report to compare with, nil for none.
func (r *Report) Markdown(before *Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Quiz of %s\n\n%d questions, written by %s", r.At.Format("2 Jan 2006 15:04 MST"), r.Questions,
		r.Mode)
	if r.Split != "" {
		fmt.Fprintf(&b, ", split %s", r.Split)
	}
	if r.Note != "" {
		fmt.Fprintf(&b, ". %s", r.Note)
	}
	b.WriteString(".\n\n## Scores\n\n| Score |")
	for _, s := range r.Sets {
		fmt.Fprintf(&b, " %s |", s.Name)
	}
	b.WriteString("\n| --- |" + strings.Repeat(" --- |", len(r.Sets)) + "\n")
	for _, c := range columns {
		row(&b, c.name, r.Sets, func(s *Set) string {
			return percent(c.of(s.Total)) + moved(c.of(s.Total), before.set(s.Name), c.of)
		})
	}
	row(&b, "Failed", r.Sets, func(s *Set) string { return fmt.Sprint(s.Total.Failed) })
	row(&b, "Cost", r.Sets, func(s *Set) string { return fmt.Sprintf("$%.4f", s.CostUSD) })
	row(&b, "Slowest 5% take over", r.Sets, func(s *Set) string { return fmt.Sprintf("%.2f s", s.Slow) })
	for _, s := range r.Sets {
		s.details(&b, before.set(s.Name))
	}
	return b.String()
}

// Write keeps the report in a folder, as report.md for people and report.json for a later run to compare with, and
// prints the one for people.
func (r *Report) Write(before *Report, dir string, out io.Writer) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	text := r.Markdown(before)
	_, printed := io.WriteString(out, text)
	return errors.Join(printed, os.WriteFile(filepath.Join(dir, "report.json"), b, 0o644),
		os.WriteFile(filepath.Join(dir, "report.md"), []byte(text), 0o644))
}

// row writes one row of the table of variants.
func row(b *strings.Builder, name string, sets []*Set, of func(*Set) string) {
	fmt.Fprintf(b, "| %s |", name)
	for _, s := range sets {
		fmt.Fprintf(b, " %s |", of(s))
	}
	b.WriteString("\n")
}

// moved is how far a score went since before.
func moved(now *float64, before *Set, of func(Scores) *float64) string {
	if before == nil || now == nil || of(before.Total) == nil {
		return ""
	}
	return fmt.Sprintf(" (%+.1f)", 100*(*now-*of(before.Total)))
}

// set finds a variant by name.
func (r *Report) set(name string) *Set {
	if r != nil {
		for _, s := range r.Sets {
			if s.Name == name {
				return s
			}
		}
	}
	return nil
}

// mostShown is how many wrong answers a report writes out for each variant. The JSON report has them all.
const mostShown = 25

// details writes the kinds, the agreement, what flipped and what is wrong.
func (s *Set) details(b *strings.Builder, before *Set) {
	fmt.Fprintf(b, "\n## %s\n\n| Kind | Questions |", s.Name)
	for _, c := range columns {
		fmt.Fprintf(b, " %s |", c.name)
	}
	b.WriteString("\n| --- | --- |" + strings.Repeat(" --- |", len(columns)) + "\n")
	for _, k := range slices.Sorted(maps.Keys(s.Kinds)) {
		fmt.Fprintf(b, "| %s | %d |", cmp.Or(k, "other"), s.Kinds[k].N)
		for _, c := range columns {
			fmt.Fprintf(b, " %s |", percent(c.of(s.Kinds[k])))
		}
		b.WriteString("\n")
	}
	for _, x := range s.Agreement {
		kappa := "no kappa, since they gave one verdict only"
		if x.Kappa != nil {
			kappa = fmt.Sprintf("Cohen's kappa %.2f", *x.Kappa)
		}
		fmt.Fprintf(b, "\nAgreement of %s: %.1f%% of %d, %s.\n", x.Between, 100*x.Share, x.N, kappa)
	}
	if before != nil {
		s.flips(b, before)
	}
	s.mistakes(b)
}

// Verdict is the judge's verdict, or the one of the rules where no judge was asked.
func (a *Answer) Verdict() string { return cmp.Or(a.Judge, a.Rule) }

// flips names the questions that were right before and are not now, and the other way round.
func (s *Set) flips(b *strings.Builder, before *Set) {
	was := map[string]string{}
	for _, a := range before.Answers {
		was[a.ID] = a.Verdict()
	}
	var better, worse []string
	for _, a := range s.Answers {
		switch old, now := was[a.ID], a.Verdict(); {
		case old == "" || (old == Right) == (now == Right):
		case now == Right:
			better = append(better, a.ID)
		default:
			worse = append(worse, a.ID)
		}
	}
	fmt.Fprintf(b, "\nSince the report before, %d became right (%s) and %d stopped being right (%s).\n", len(better),
		cmp.Or(strings.Join(better, ", "), "none"), len(worse), cmp.Or(strings.Join(worse, ", "), "none"))
}

// mistakes writes out answers that are not right.
func (s *Set) mistakes(b *strings.Builder) {
	bad := slices.DeleteFunc(slices.Clone(s.Answers), func(a *Answer) bool { return a.Verdict() == Right })
	if len(bad) == 0 {
		return
	}
	fmt.Fprintf(b, "\n### Not right: %d\n", len(bad))
	for _, a := range bad[:min(mostShown, len(bad))] {
		fmt.Fprintf(b, "\n- **%s** (%s, %s) %s\n  - Expected: %s\n  - Answer: %s\n", a.ID, cmp.Or(a.Kind, "other"),
			a.Verdict(), a.Question, cmp.Or(a.Expected, "nothing on record"),
			strings.Join(strings.Fields(cmp.Or(a.Text, a.Error)), " "))
		if a.Why != "" {
			fmt.Fprintf(b, "  - Judge: %s\n", a.Why)
		}
	}
}
