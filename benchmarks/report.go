// What a run says: each suite's gates and scores against the committed result, the changes that matter, and one line
// per run in the history.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/gstamatakis95/argus-core/benchmarks/evals"
)

// moved is the smallest move worth reporting: runs of the same code give the same scores. slack is how far a score may
// move the wrong way before the run fails.
const moved, slack = 0.001, 0.01

// score is one figure of a suite: a gate when it has a threshold, else a headline number. NoValue is a gate that could
// not be measured, which fails. LeftOut is one that a quick run does not measure on purpose, which does not.
type score struct {
	Name      string   `json:"name"`
	Value     float64  `json:"value"`
	Baseline  *float64 `json:"baseline,omitempty"`
	Op        string   `json:"op,omitempty"`
	Threshold float64  `json:"threshold,omitempty"`
	Passed    bool     `json:"passed"`
	Hard      bool     `json:"hard,omitempty"`
	KnownFail bool     `json:"known_fail,omitempty"`
	NoValue   bool     `json:"no_value,omitempty"`
	LeftOut   bool     `json:"left_out,omitempty"`
	Change    string   `json:"change,omitempty"`
}

// outcome is one suite's result.
type outcome struct {
	Suite    string  `json:"suite"`
	OK       bool    `json:"ok"`
	Error    string  `json:"error,omitempty"`
	Seconds  float64 `json:"seconds"`
	Baseline string  `json:"baseline,omitempty"`
	Scores   []score `json:"scores"`
	raw      M
}

// record is one run of the runner.
type record struct {
	At         time.Time  `json:"at"`
	Commit     string     `json:"commit"`
	Note       string     `json:"note,omitempty"`
	Reader     string     `json:"reader"`
	Algorithms string     `json:"algorithms,omitempty"`
	Quick      bool       `json:"quick,omitempty"`
	OK         bool       `json:"ok"`
	Seconds    float64    `json:"seconds"`
	CostUSD    float64    `json:"cost_usd,omitempty"`
	Replayed   int        `json:"replayed,omitempty"`
	Suites     []*outcome `json:"suites"`
}

// scoresOf reads the gates of a plain result, or its headline numbers when it has none, and how many answers of a
// model could not be used.
func scoresOf(raw M) []score {
	var out []score
	for _, g := range evals.ReadGates(raw) {
		name := g.GetId()
		if m := g.GetMetric(); m != "" && len(name) < 4 {
			name += " " + m
		}
		out = append(out, score{Name: name, Value: g.GetValue(), Op: g.GetOp(), Threshold: g.GetThreshold(),
			Passed: g.GetPassed(), Hard: g.GetHard(), NoValue: g.NoValue, LeftOut: g.LeftOut})
	}
	if h, ok := raw["headline"].(M); ok && out == nil {
		out = headline("", h)
	}
	if sets, ok := raw["results"].([]any); ok && out == nil {
		out = accuracies(sets)
	}
	if n, ok := raw["failure_count"].(float64); ok {
		out = append(out, score{Name: "Unusable model answers", Value: n, Op: "<=", Passed: n == 0})
	}
	return out
}

// accuracies lists how well each set of dated snippets was read by the model, and by what population does. Accuracy is
// over the statements a fact was read for, so the share of those among all statements is a score of its own.
func accuracies(sets []any) []score {
	var out []score
	for _, x := range sets {
		set, _ := x.(M)
		readers, _ := set["readers"].(M)
		scored, _ := set["scored"].(float64)
		if n, _ := set["statements"].(float64); n > 0 {
			out = append(out, score{
				Name: fmt.Sprintf("%v coverage, statements with a fact", set["set"]), Value: scored / n, Op: ">=",
				Passed: true,
			})
		}
		for _, r := range []string{"model", "pipeline_default"} {
			if of, ok := readers[r].(M); ok {
				v, _ := of["accuracy"].(float64)
				out = append(out, score{
					Name: fmt.Sprintf("%v accuracy, %s", set["set"], r), Value: v, Op: ">=", Passed: true,
				})
			}
		}
	}
	return out
}

// headline lists the scores of a public benchmark's headline, leaving out its counts.
func headline(prefix string, h M) []score {
	var out []score
	for k, v := range h {
		switch x := v.(type) {
		case M:
			out = append(out, headline(prefix+k+" ", x)...)
		case float64:
			if k == "docs" || k == "sentences" {
				continue
			}
			op := ">="
			if strings.Contains(k, "hallucination") {
				op = "<="
			}
			out = append(out, score{Name: prefix + k, Value: x, Op: op, Passed: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// floored gives the scores of a suite without a committed result the only floor there is for them: a figure that should
// be high and has no threshold of its own fails at zero.
func floored(scores []score) []score {
	for i := range scores {
		if s := &scores[i]; s.Op == ">=" && s.Threshold == 0 && s.Value <= 0 && !s.LeftOut {
			s.Op, s.Passed = ">", false
		}
	}
	return scores
}

// compare marks each score as better or worse than the baseline's, and a failure the baseline has too as known. A score
// of the baseline that the run lacks is added without a value. It tells whether nothing got worse by more than the
// slack, no new gate fails and nothing that was measured before went missing.
func compare(got, base []score) ([]score, bool) {
	was, seen := map[string]score{}, map[string]bool{}
	for _, b := range base {
		was[b.Name] = b
	}
	ok := true
	for i := range got {
		g := &got[i]
		seen[g.Name] = true
		if g.LeftOut {
			continue
		}
		b, had := was[g.Name]
		ok = g.judge(b, had) && ok
	}
	for _, b := range base {
		if !seen[b.Name] && !b.LeftOut {
			lost := score{Name: b.Name, Op: b.Op, Threshold: b.Threshold, Hard: b.Hard, NoValue: true}
			ok = lost.judge(b, true) && ok
			got = append(got, lost)
		}
	}
	return got, ok
}

// judge compares one score with the baseline's, if that had it, and tells whether the run may pass with it. A gate that
// lost its value is never a known failure.
func (s *score) judge(b score, had bool) bool {
	kept := true
	if had {
		kept = s.move(b)
	}
	s.KnownFail = !s.Passed && !s.Hard && had && !b.Passed && (!s.NoValue || b.NoValue)
	return kept && (s.Passed || s.KnownFail)
}

// move notes the baseline's value and which way this one went from it, and tells whether it did not get worse by more
// than the slack.
func (s *score) move(b score) bool {
	if !b.NoValue {
		s.Baseline = &b.Value
	}
	switch {
	case s.NoValue && b.NoValue:
	case s.NoValue:
		s.Change = "worse"
	case b.NoValue:
		s.Change = "better"
	default:
		by := gain(s.Op, s.Value, b.Value)
		s.Change = word(by)
		return by >= -slack
	}
	return !s.NoValue || b.NoValue
}

// gain is how far a value moved the right way, given which side of a threshold is good, as a share of the old value
// when that is above one.
func gain(op string, v, was float64) float64 {
	d := (v - was) / math.Max(1, math.Abs(was))
	if strings.HasPrefix(op, "<") {
		return -d
	}
	return d
}

// word names a move that is worth reporting.
func word(gain float64) string {
	switch {
	case gain < -moved:
		return "worse"
	case gain > moved:
		return "better"
	}
	return ""
}

// num prints a figure briefly.
func num(v float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", v), "0"), ".")
}

// figure prints the value, or says that there is none.
func (s *score) figure() string {
	if s.NoValue {
		return "no value"
	}
	return num(s.Value)
}

// line describes one score that moved or fails.
func (s *score) line() string {
	out := s.figure()
	if s.Baseline != nil {
		out += ", baseline " + num(*s.Baseline)
	}
	if !s.Passed && s.Op != "" {
		out += fmt.Sprintf(", needs %s %s", s.Op, num(s.Threshold))
	}
	return s.Name + ": " + out
}

// moves counts the scores that got better and worse.
func (o *outcome) moves() (better, worse int) {
	for _, s := range o.Scores {
		switch s.Change {
		case "better":
			better++
		case "worse":
			worse++
		}
	}
	return better, worse
}

// leftOut names the gates a quick run did not measure.
func (o *outcome) leftOut() []string {
	var out []string
	for _, s := range o.Scores {
		if s.LeftOut {
			out = append(out, s.Name)
		}
	}
	return out
}

// tally is the counts of one suite's row.
func (o *outcome) tally() (string, string) {
	pass := 0
	for _, s := range o.Scores {
		if s.Passed && !s.LeftOut {
			pass++
		}
	}
	better, worse := o.moves()
	against := "no baseline"
	if o.Baseline != "" {
		against = "same"
		if better+worse > 0 {
			against = fmt.Sprintf("%d better, %d worse", better, worse)
		}
	}
	return fmt.Sprintf("%d of %d", pass, len(o.Scores)-len(o.leftOut())), against
}

// print writes the report: a table, then only the scores that fail or moved.
func (r *record) print(w io.Writer, all bool) {
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(tw, "SUITE\tRESULT\tPASS\tAGAINST BASELINE\tTIME")
	for _, o := range r.Suites {
		word := map[bool]string{true: "ok", false: "FAIL"}[o.OK]
		pass, against := o.tally()
		if o.Error != "" {
			pass, against = "-", "error: "+firstLine(o.Error)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%.1fs\n", o.Suite, word, pass, against, o.Seconds)
	}
	_ = tw.Flush()
	for _, o := range r.Suites {
		o.printScores(w, all)
	}
	_, _ = fmt.Fprintf(w, "\n%s in %.1fs", map[bool]string{true: "OK", false: "FAILED"}[r.OK], r.Seconds)
	if r.Reader != rulesReader {
		_, _ = fmt.Fprintf(w, ", $%.2f spent, %d answers from disk", r.CostUSD, r.Replayed)
	}
	_, _ = fmt.Fprintln(w)
}

// printScores writes the scores of one suite that fail or moved, or all of them, and names the gates left out.
func (o *outcome) printScores(w io.Writer, all bool) {
	for _, s := range o.Scores {
		word := s.Change
		switch {
		case s.LeftOut:
			word = ""
		case s.KnownFail:
			word = strings.TrimSpace("known failure " + word)
		case !s.Passed:
			word = strings.TrimSpace("FAIL " + word)
		case word == "" && all:
			word = "same"
		}
		if word != "" {
			_, _ = fmt.Fprintf(w, "  %s %s: %s\n", word, o.Suite, s.line())
		}
	}
	if names := o.leftOut(); len(names) > 0 {
		_, _ = fmt.Fprintf(w, "  not measured by a quick run %s: %s\n", o.Suite, strings.Join(names, " | "))
	}
}

// firstLine cuts a message at its first line.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// keep writes the run and each suite's full result to a folder.
func (r *record) keep(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	for _, o := range r.Suites {
		if o.raw == nil {
			continue
		}
		if err := writeJSON(filepath.Join(dir, o.Suite+".json"), o.raw); err != nil {
			return err
		}
	}
	return writeJSON(filepath.Join(dir, "last.json"), r)
}

// log adds the run to the history of a folder.
func (r *record) log(dir string) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	p := filepath.Join(filepath.Clean(dir), "history.jsonl")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// writeJSON writes a value as an indented file, making its folder.
func writeJSON(file string, v any) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(b, '\n'), 0o600)
}

// readHistory reads the last n runs, oldest first.
func readHistory(dir string, n int) ([]record, error) {
	b, err := os.ReadFile(filepath.Join(filepath.Clean(dir), "history.jsonl"))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var out []record
	for _, l := range lines[max(0, len(lines)-n):] {
		var r record
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// printHistory writes one line per run with what moved in each suite.
func printHistory(w io.Writer, rs []record) {
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(tw, "WHEN\tCOMMIT\tREADER\tRESULT\tTIME\tSUITES\tALGORITHMS\tNOTE")
	for _, r := range rs {
		var cells []string
		for _, o := range r.Suites {
			pass, against := o.tally()
			cells = append(cells, fmt.Sprintf("%s %s (%s)", o.Suite, pass, against))
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%.0fs\t%s\t%s\t%s\n",
			r.At.Local().Format("Jan 2 15:04"), r.Commit, r.Reader,
			map[bool]string{true: "ok", false: "FAIL"}[r.OK], r.Seconds, strings.Join(cells, ", "),
			r.Algorithms, r.Note)
	}
	_ = tw.Flush()
}
