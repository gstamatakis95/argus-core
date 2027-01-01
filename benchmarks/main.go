// Command benchmarks scores Argus. `make bench` runs it. Every suite runs at the same time, each in scratch tables of
// its own, and is compared with the result committed under benchmarks/results. No model is called without --model.
package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/agents"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/labelling"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/locomo"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/public"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/retrieval"
	testsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	models "github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	_ "github.com/gstamatakis95/argus-knowledge-base/ports/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// usage is printed for -h and for a command line that makes no sense.
const usage = `usage: go run ./benchmarks [command] [suite ...] [flags]

commands:
  run       run suites and compare them with the committed results (the default command)
  list      list the suites
  history   list the last runs on this machine
  audit     have the judge model read a sample of a public run's mistakes: audit <file under runs/bench/public-full>

suites: "offline" (the default) is every suite that needs no download, "public" is every public benchmark.

flags:
`

// errUsage is a command line that makes no sense.
var errUsage = errors.New("see go run ./benchmarks -h")

// options are the flags.
type options struct {
	db, out, results, answers string
	split, setting, note, ask string
	n, times                  int
	budget                    float64
	quick, model, save, all   bool
	ablations, verbose        bool
	algos                     []string
	config                    string
	set                       []string
	pace                      replay.Pace
}

// rulesReader is how the committed files name the reader that asks no model.
const rulesReader = "heuristic"

// reader names what reads the documents, as the committed files do.
func (o *options) reader() string {
	if o.model {
		return "claude"
	}
	return rulesReader
}

// publicSplit is the split of the public benchmarks: test only when it was asked for, since that is the reported one.
func (o *options) publicSplit() string {
	if o.split == "public-test" {
		return "test"
	}
	return "dev"
}

// flags declares the flags.
func (o *options) flags(w io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("benchmarks", flag.ContinueOnError)
	fs.SetOutput(w)
	fs.Usage = func() {
		_, _ = fmt.Fprint(w, usage)
		fs.PrintDefaults()
	}
	fs.BoolVar(&o.quick, "quick", false,
		"the inner loop: the fast suites, and only the extraction scores of saas and insurance")
	fs.BoolVar(&o.model, "model", false, "read with the configured model instead of the rules (costs money)")
	fs.StringVar(&o.config, "config", "", "for --model: read this file instead of argus.yaml")
	fs.Func("set", "for --model: set one value of the file, such as\n"+
		"settings.llm.models.steps.extract.model=my-model", func(s string) error {
		o.set = append(o.set, s)
		return nil
	})
	fs.Float64Var(&o.budget, "budget", 1, "dollars a --model run may spend, answers kept on disk are free")
	o.pace = replay.Pace{}
	fs.Func("rpm", "most requests a minute to one model, model=20, for a provider that limits them (repeatable)",
		o.pace.Set)
	fs.Func("algo", "score other algorithms or parameters, such as resolution=weighted:merge_name=0.95.\n"+
		"Once compares with the standard ones. Several times compares with the first, and \"standard\" names\n"+
		"the standard ones", func(s string) error {
		o.algos = append(o.algos, s)
		return nil
	})
	fs.StringVar(&o.note, "note", "", "what you changed, kept in the history")
	fs.BoolVar(&o.save, "save", false, "make this run's results the committed ones")
	fs.BoolVar(&o.all, "all", false, "print every score, not only the ones that fail or moved")
	fs.StringVar(&o.split, "split", "test",
		"test or holdout for the gold sets, public-test for the reported public split")
	fs.StringVar(&o.setting, "setting", "", "setting of a public benchmark, by default its first")
	fs.StringVar(&o.ask, "ask", "", "for locomo-answers: how questions are asked, reflect or any options as JSON,\n"+
		`such as {"mode": "ANSWER_MODE_REFLECT", "limits": {"tokens": 20000}}`)
	fs.IntVar(&o.times, "times", 1, "for locomo-answers: how often every question is asked, to see what is chance")
	fs.IntVar(&o.n, "n", 0, "documents of a public benchmark, by default its own number")
	fs.BoolVar(&o.ablations, "ablations", false, "also score saas and insurance with one thing changed at a time")
	fs.BoolVar(&o.verbose, "v", false, "print progress")
	fs.StringVar(&o.db, "db", "memory://", "database for the scratch tables, a postgres:// URL to test on Postgres")
	fs.StringVar(&o.out, "out", "runs/bench", "folder for full results and the history (not committed)")
	fs.StringVar(&o.results, "results", "benchmarks/results", "folder of the committed results")
	fs.StringVar(&o.answers, "answers", ".argus/answers", "folder of the kept model answers")
	return fs
}

// parse splits a command line into flags and words, which may come in any order.
func parse(args []string, w io.Writer) (*options, []string, error) {
	o := &options{}
	fs := o.flags(w)
	var words []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, nil, err
		}
		if fs.NArg() == 0 {
			return o, words, nil
		}
		words, args = append(words, fs.Arg(0)), fs.Args()[1:]
	}
}

// pickSuites resolves suite names and groups.
func pickSuites(names []string, o *options) ([]*suite, error) {
	if len(names) == 0 {
		names = []string{"offline"}
	}
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	var out []*suite
	for _, s := range suites {
		if want[s.name] || want[s.group()] && s.fits(o) {
			out = append(out, s)
		}
		if want[s.name] && o.model && !s.model {
			return nil, fmt.Errorf("suite %s never reads with a model", s.name)
		}
		delete(want, s.name)
	}
	delete(want, "public")
	delete(want, "offline")
	for n := range want {
		return nil, fmt.Errorf("no suite %q: %w", n, errUsage)
	}
	return out, nil
}

// group is the name that picks the suite together with others of its kind.
func (s *suite) group() string {
	if s.public {
		return "public"
	}
	return "offline"
}

// fits reports whether a group run with these options includes the suite.
func (s *suite) fits(o *options) bool {
	return (!o.quick || s.quick) && (!o.model || s.model) && (o.model || !s.only)
}

// list prints the suites.
func list(w io.Writer) {
	for _, s := range suites {
		_, _ = fmt.Fprintf(w, "  %-11s %s\n", s.name, s.about)
	}
}

// command runs one command line.
func command(ctx context.Context, args []string, out, progress io.Writer) error {
	o, words, err := parse(args, progress)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	verb := "run"
	if len(words) > 0 && strings.Contains(" run list history audit ", " "+words[0]+" ") {
		verb, words = words[0], words[1:]
	}
	switch verb {
	case "list":
		list(out)
		return nil
	case "history":
		rs, err := readHistory(o.out, 20)
		if err == nil {
			printHistory(out, rs)
		}
		return err
	case "audit":
		return audit(ctx, o, words, out)
	}
	picked, err := pickSuites(words, o)
	if err != nil {
		return err
	}
	return run(ctx, o, picked, out, progress)
}

// main runs the command line until it returns or the process is told to stop. Runs are short and allocate a lot, so the
// garbage collector runs less often than Go's default unless GOGC says otherwise.
func main() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(400)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := command(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if errors.Is(err, errWorse) {
		os.Exit(1)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "benchmarks:", err)
		os.Exit(2)
	}
}

// Contests: the same suites with other algorithms or other parameters, side by side. The first contender is what the
// others are compared with, and the committed results play no part.

// standard is how --algo names the standard algorithms with their defaults.
const standard = "standard"

// readAlgo reads the value of one --algo flag and refuses what no suite can run.
func (o *options) readAlgo(text string) (algo.Choices, error) {
	if text == standard {
		text = ""
	}
	c, err := algo.Parse(text)
	if err != nil {
		return nil, err
	}
	for stage, spec := range c {
		if spec.Name != "model" {
			continue
		}
		if stage != "reader" && !strings.HasPrefix(stage, "taxonomy_") {
			return nil, fmt.Errorf("no suite asks a model for %s", stage)
		}
		if !o.model {
			return nil, fmt.Errorf("%s=model costs money, so it also needs --model", stage)
		}
	}
	return c, nil
}

// contenders are the choices to compare. A single one runs against the standard algorithms.
func (o *options) contenders() ([]algo.Choices, error) {
	if o.save {
		return nil, errors.New("--save commits the results of the standard algorithms, run it without --algo")
	}
	texts := o.algos
	if len(texts) == 1 {
		texts = []string{standard, texts[0]}
	}
	var out []algo.Choices
	for _, text := range texts {
		c, err := o.readAlgo(text)
		if err != nil {
			return nil, fmt.Errorf("--algo %s: %w", text, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// label is how the report names choices.
func label(c algo.Choices) string {
	if len(c) == 0 {
		return standard
	}
	return c.String()
}

// contest runs the suites once per contender, all at the same time, and prints where they differ.
func contest(ctx context.Context, o *options, picked []*suite, st *replay.Store, url string,
	out, progress io.Writer,
) error {
	cs, err := o.contenders()
	if err != nil {
		return err
	}
	runs := make([]*record, len(cs))
	errs := make([]error, len(cs))
	var wg sync.WaitGroup
	for i, c := range cs {
		wg.Go(func() { runs[i], errs[i] = contend(ctx, o, picked, st, url, c, progress) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for i, r := range runs {
		r.against(runs[0])
		if err := r.keep(filepath.Join(o.out, fmt.Sprintf("algo-%d", i+1))); err != nil {
			return err
		}
		if err := r.log(o.out); err != nil {
			return err
		}
	}
	printContest(out, runs, o.all)
	return broken(runs)
}

// contend runs the suites with one contender's algorithms, in scratch tables of its own.
func contend(ctx context.Context, o *options, picked []*suite, st *replay.Store, url string, c algo.Choices,
	progress io.Writer,
) (*record, error) {
	env, err := pipeline.OpenEnv(ctx, url)
	if err != nil {
		return nil, err
	}
	defer env.Close()
	env.Algorithms = c
	return scoreAll(ctx, o, picked, env, st, progress), nil
}

// against compares a run's scores with those of another run of the same suites.
func (r *record) against(base *record) {
	r.OK = true
	for i, x := range r.Suites {
		x.Baseline = base.Algorithms
		ok := false
		if x.Error == "" {
			x.Scores, ok = compare(x.Scores, base.Suites[i].Scores)
		}
		x.OK = ok
		r.OK = r.OK && x.OK
	}
}

// broken is an error that names the suites which did not finish.
func broken(runs []*record) error {
	var errs []error
	for _, r := range runs {
		for _, x := range r.Suites {
			if x.Error != "" {
				errs = append(errs, fmt.Errorf("%s with %s: %s", x.Suite, r.Algorithms, firstLine(x.Error)))
			}
		}
	}
	return errors.Join(errs...)
}

// find is the score with a name.
func (o *outcome) find(name string) *score {
	for i := range o.Scores {
		if o.Scores[i].Name == name {
			return &o.Scores[i]
		}
	}
	return nil
}

// cell is one figure of the table: the value, how it moved, and whether it fails its gate.
func cell(s *score) string {
	if s == nil {
		return "-"
	}
	out := s.figure()
	if s.Change != "" {
		out += " " + s.Change
	}
	if !s.Passed {
		out += " (fails)"
	}
	return out
}

// printContest writes one column per contender and one row per score that differs, or per score with all.
func printContest(w io.Writer, runs []*record, all bool) {
	head := []string{"SUITE", "SCORE"}
	for i, r := range runs {
		_, _ = fmt.Fprintf(w, "%d  %s\n", i+1, r.Algorithms)
		head = append(head, fmt.Sprint(i+1))
	}
	_, _ = fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(tw, strings.Join(head, "\t"))
	total, differ := 0, 0
	for i, x := range runs[0].Suites {
		for _, s := range x.Scores {
			if s.LeftOut {
				continue
			}
			row, moved := []string{x.Suite, s.Name}, false
			for _, r := range runs {
				o := r.Suites[i].find(s.Name)
				row, moved = append(row, cell(o)), moved || o == nil || o.Change != ""
			}
			total++
			if moved {
				differ++
			}
			if moved || all {
				_, _ = fmt.Fprintln(tw, strings.Join(row, "\t"))
			}
		}
	}
	_ = tw.Flush()
	_, _ = fmt.Fprintf(w, "\n%d of %d scores differ\n", differ, total)
	for i, r := range runs[1:] {
		better, worse := 0, 0
		for _, x := range r.Suites {
			b, l := x.moves()
			better, worse = better+b, worse+l
		}
		_, _ = fmt.Fprintf(w, "%d against 1: %d better, %d worse\n", i+2, better, worse)
	}
}

// What a run says: each suite's gates and scores against the committed result, the changes that matter, and one line
// per run in the history.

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
	for _, g := range evals.Gates(raw) {
		name := g.ID
		if g.Metric != "" && len(name) < 4 {
			name += " " + g.Metric
		}
		out = append(out, score{Name: name, Value: g.Value, Op: g.Op, Threshold: g.Threshold, Passed: g.Passed,
			Hard: g.Hard, NoValue: g.NoValue, LeftOut: g.LeftOut})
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

// Running suites: one database, one store of model answers, every suite at the same time.

// errWorse is a run in which a gate newly fails, a score got worse or a suite broke. The report says which.
var errWorse = errors.New("worse than the committed results")

// scratchURL is the database URL with settings that suit scratch tables: commits do not wait for the disk, and each
// domain has enough connections for suites that run at the same time. Other databases need nothing.
func scratchURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(u.Scheme, "postgres") {
		return s, nil
	}
	q := u.Query()
	for k, v := range map[string]string{"synchronous_commit": "off", "pool_max_conns": "16"} {
		if !q.Has(k) {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// openAnswers opens the kept answers over the model that argus.yaml configures, and puts the settings of that file
// under the whole run.
func openAnswers(ctx context.Context, o *options) (*replay.Store, error) {
	c, _, err := config.Load(o.config, o.set)
	if err != nil {
		return nil, err
	}
	if err := kset.CheckDeployment(c.Settings.Settings); err != nil {
		return nil, err
	}
	d, err := models.Build(ctx, models.Options{Models: c.Models})
	if err != nil {
		return nil, err
	}
	kset.Install(&kset.Resolver{Deployment: c.Settings.Settings})
	kset.InstallLLM(d.Gateway)
	return replay.Open(o.answers, o.pace.Over(d.Gateway), o.budget)
}

// backendOf makes what reads the documents of one suite: the reader the environment chooses, else the one of the flags.
func backendOf(ctx context.Context, o *options, env *pipeline.Env, st *replay.Store) (pipeline.BackendFactory, error) {
	if st == nil || env.Algorithms["reader"].Name == "heuristic" {
		return evals.Rules, nil
	}
	ctx, err := env.Choose(ctx)
	if err != nil {
		return nil, err
	}
	m, err := evals.ModelBackend(ctx, st.Session(), o.budget)
	if err != nil {
		return nil, err
	}
	return func() extraction.Backend { return m.Again("") }, nil
}

// commit is the version a run was made on, with a plus when files differ from it.
func commit(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "git", "describe", "--always", "--dirty=+", "--exclude=*").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// run runs suites at the same time, prints the report and fails when something got worse.
func run(ctx context.Context, o *options, picked []*suite, out, progress io.Writer) error {
	u, err := scratchURL(o.db)
	if err != nil {
		return err
	}
	var st *replay.Store
	if o.model {
		if st, err = openAnswers(ctx, o); err != nil {
			return err
		}
	}
	if len(o.algos) > 0 {
		return contest(ctx, o, picked, st, u, out, progress)
	}
	env, err := pipeline.OpenEnv(ctx, u)
	if err != nil {
		return fmt.Errorf("%w (`make db` starts a Postgres)", err)
	}
	defer env.Close()
	r := scoreAll(ctx, o, picked, env, st, progress)
	if st != nil {
		used, hits := st.Used()
		r.CostUSD, r.Replayed = used.CostUSD, hits
	}
	r.print(out, o.all)
	if err := errors.Join(r.keep(o.out), r.log(o.out)); err != nil {
		return err
	}
	if o.save {
		return saveBaselines(o, picked, r, out)
	}
	if !r.OK {
		return errWorse
	}
	return nil
}

// scoreAll runs suites at the same time in one environment.
func scoreAll(ctx context.Context, o *options, picked []*suite, env *pipeline.Env, st *replay.Store,
	progress io.Writer,
) *record {
	t0 := time.Now()
	r := &record{At: t0.UTC(), Commit: commit(ctx), Note: o.note, Reader: o.reader(), Quick: o.quick, OK: true,
		Algorithms: label(env.Algorithms), Suites: make([]*outcome, len(picked))}
	var wg sync.WaitGroup
	for i, s := range picked {
		wg.Go(func() { r.Suites[i] = runOne(ctx, o, s, env, st, progress) })
	}
	wg.Wait()
	for _, x := range r.Suites {
		r.OK = r.OK && x.OK
	}
	r.Seconds = time.Since(t0).Seconds()
	return r
}

// runOne runs one suite and compares it with its baseline.
func runOne(ctx context.Context, o *options, s *suite, env *pipeline.Env, st *replay.Store,
	progress io.Writer,
) *outcome {
	t0 := time.Now()
	x := &outcome{Suite: s.name}
	log := func(string) {}
	if o.verbose {
		log = func(l string) { _, _ = fmt.Fprintf(progress, "[%6.1fs] %s: %s\n", time.Since(t0).Seconds(), s.name, l) }
	}
	be, err := backendOf(ctx, o, env, st)
	if err == nil {
		var res M
		j := &job{opt: o, env: env, backend: be, log: log}
		if st != nil {
			j.gen = st.Session()
			j.view = func() llmgateway.Generator { return st.Session() }
		}
		if res, err = s.run(ctx, j); err == nil {
			x.raw, err = evals.Plain(res)
		}
	}
	x.Seconds = time.Since(t0).Seconds()
	if err != nil {
		x.Error = err.Error()
		return x
	}
	if x.Scores = scoresOf(x.raw); len(x.Scores) == 0 {
		x.Error = "nothing was measured: the result has no gate and no headline number"
		return x
	}
	base, had, err := committed(filepath.Join(o.results, s.baseline(o)))
	if err != nil {
		x.Error = err.Error()
		return x
	}
	if had {
		x.Baseline = s.baseline(o)
	} else {
		x.Scores = floored(x.Scores)
	}
	x.Scores, x.OK = compare(x.Scores, base)
	return x
}

// committed reads the scores of a committed result, and tells whether there is one. A file that is there and cannot be
// read is an error: without it nothing would be compared.
func committed(file string) ([]score, bool, error) {
	b, err := evals.Load(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("the committed result %s cannot be read, restore or delete it: %w", file, err)
	}
	return scoresOf(b), true, nil
}

// saveBaselines makes a run's results the committed ones. A quick or a failed suite has no full result to commit.
func saveBaselines(o *options, picked []*suite, r *record, out io.Writer) error {
	if o.quick {
		return errors.New("--save needs a full run, without --quick")
	}
	for i, s := range picked {
		x := r.Suites[i]
		if x.Error != "" {
			return fmt.Errorf("%s did not finish, nothing saved for it: %s", s.name, x.Error)
		}
		file := filepath.Join(o.results, s.baseline(o))
		if err := writeJSON(file, kept(x.raw)); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, "saved", file)
	}
	return nil
}

// details are the parts of a result that no later run is compared with: single answers, worlds, trees and tables.
var details = map[string]bool{"end_to_end": true, "gate_inputs": true, "gold_schema": true, "jobs": true,
	"labels": true, "review_sim": true, "rows": true, "runs": true, "scores": true, "stability": true, "trees": true,
	"worlds": true}

// kept is a result without its details, which is all that is committed. The whole result stays in the run's folder.
func kept(raw M) M {
	out := M{}
	for k, v := range raw {
		if details[k] {
			continue
		}
		if sets, ok := v.([]any); ok && k == "results" {
			slim := make([]any, len(sets))
			for i, set := range sets {
				slim[i] = kept(set.(M))
			}
			v = slim
		}
		out[k] = v
	}
	return out
}

// audit has the judge model read a sample of a public run's false positives and of its cited evidence.
func audit(ctx context.Context, o *options, files []string, out io.Writer) error {
	if len(files) != 1 {
		return errUsage
	}
	if _, err := os.Stat(files[0]); err != nil {
		return err
	}
	st, err := openAnswers(ctx, o)
	if err != nil {
		return err
	}
	judge, err := evals.ModelBackend(ctx, st.Session(), o.budget)
	if err != nil {
		return err
	}
	n := o.n
	if n == 0 {
		n = 25
	}
	res, file, err := public.Audit(ctx, files[0], judge, n, 13, filepath.Join(o.out, "audit"),
		filepath.Join(o.out, "audit-full"))
	if err != nil {
		return err
	}
	fp, ev := res["false_positives"].(M), res["evidence"].(M)
	used, _ := st.Used()
	_, _ = fmt.Fprintf(out, "false positives the source supports: %v of %v\n"+
		"facts their cited evidence supports: %v of %v\n"+
		"$%.2f spent, verdicts in %s\n", fp["supported_by_source"], fp["judged"], ev["entailed_by_cited_evidence"],
		ev["judged"], used.CostUSD, file)
	return nil
}

// The suites: what each measures, how it runs, and the committed result it is compared with.

// M is a JSON object.
type M = map[string]any

// job is what a suite gets to run with.
type job struct {
	opt     *options
	env     *pipeline.Env
	backend pipeline.BackendFactory
	// gen is the model of a --model run, nil without one.
	gen llmgateway.Generator
	// view opens the kept answers from the start again, nil without a model.
	view func() llmgateway.Generator
	log  func(string)
}

// harness is the evaluation harness of a job.
func (j *job) harness(ctx context.Context) *pipeline.Harness {
	cfg := pipeline.DefaultConfig()
	cfg.Split = j.opt.split
	if j.opt.quick {
		cfg.JudgeN = 0
	}
	return &pipeline.Harness{Env: j.env, Ctx: ctx, Backend: j.backend, Cfg: cfg}
}

// suite is one benchmark.
type suite struct {
	name, about string
	// quick suites run with --quick, and model suites can read with a model.
	quick, model bool
	// only is a suite that says nothing without a model.
	only   bool
	public bool
	run    func(ctx context.Context, j *job) (M, error)
	// baseline names the committed result under benchmarks/results for a split and a reader.
	baseline func(o *options) string
}

// suites are all suites, in the order of the report.
var suites = append([]*suite{
	{name: "saas", about: "support calls and pages: schema, facts, grounding, stability, review effort", quick: true,
		model: true, run: goldSuite("saas_support"), baseline: goldFile("saas_support")},
	{name: "insurance", about: "insurance calls and pages, the same measures", quick: true, model: true,
		run: goldSuite("insurance_claims"), baseline: goldFile("insurance_claims")},
	{name: "knowledge", about: "merging duplicates, retiring contradicted facts, summaries", quick: true,
		run: runKnowledge, baseline: fixed("knowledge-scenario.json")},
	{name: "references", about: "ids and codes in a chat: kinds as classes, one entity for each thing, no clutter",
		quick: true, run: runReferences, baseline: fixed("references.json")},
	{name: "clusters", about: "reports of one error and notes on one subject end up together, without a model",
		quick: true, run: runClusters, baseline: fixed("clusters.json")},
	{name: "taxonomies",
		about: "a tree of subjects is drafted, new documents are filed and a new subject is found, without a model",
		quick: true, run: runTaxonomies, baseline: fixed("taxonomies.json")},
	{name: "subjects", about: "public texts that people sorted: a tree drafted from some, the others filed under it " +
		"(licences: " + public.SubjectsLicense + ")", public: true, model: true, run: runSubjects,
		baseline: func(o *options) string {
			return filepath.Join("bench", fmt.Sprintf("subjects-%s.json", o.reader()))
		}},
	{name: "labels", about: "public texts that people sorted: do the topics agree, by words, by meaning and by the " +
		"labels of a model (licences: " + public.SubjectsLicense + ")", public: true, model: true, run: runLabels,
		baseline: func(o *options) string {
			return filepath.Join("bench", fmt.Sprintf("labels-%s.json", o.reader()))
		}},
	{name: "overviews", about: "questions about everything in a large pile of public texts: how many kinds of things " +
		"Ask finds, by itself and with an overview (licences: " + public.SubjectsLicense + ")", public: true,
		run: runOverviews, baseline: fixed(filepath.Join("bench", "overviews.json"))},
	{name: "records", about: "JSON records of several kinds: sorted by their fields, and which fields go to the graph",
		quick: true, run: runRecords, baseline: fixed("records.json")},
	{name: "search", about: "what answers a question is at the top, with and without a reranker", quick: true,
		run: runSearch, baseline: fixed("search.json")},
	{name: "temporal", about: "both time axes: what was true when, and what was believed when", model: true,
		run: runTemporal, baseline: func(o *options) string { return "temporal-" + o.reader() + ".json" }},
	{name: "dates", about: "when a fact held, as the model reads it from talk (--model only)", quick: true, model: true,
		only: true, run: runDates, baseline: func(o *options) string { return "valid-time-" + o.reader() + ".json" }},
	{name: "agents", about: "an agent does everyday jobs over MCP: right, with sources, in few calls and tokens",
		quick: true, model: true, run: runAgents,
		baseline: func(o *options) string { return "agents-" + o.reader() + ".json" }},
	{name: "review", about: "how fast the review queue finds wrong facts", run: runReview,
		baseline: fixed("active-test.json")},
	{name: "locomo-answers", about: "questions about long conversations, which argus reads in and answers itself " +
		"(licence: " + public.LoCoMoLicense + ", --model only)", model: true, only: true, public: true,
		run: runLoCoMoAnswers, baseline: locomoFile},
}, publicSuites()...)

// fixed is a baseline that does not depend on the options.
func fixed(name string) func(*options) string {
	return func(*options) string { return name }
}

// goldFile names the committed results of a gold set.
func goldFile(domain string) func(*options) string {
	return func(o *options) string { return fmt.Sprintf("%s-%s-%s.json", domain, o.split, o.reader()) }
}

// goldSuite runs the gold-set evaluation of a domain.
func goldSuite(domain string) func(context.Context, *job) (M, error) {
	return func(ctx context.Context, j *job) (M, error) {
		g, err := evals.LoadGold(domain, "")
		if err != nil {
			return nil, err
		}
		return evals.RunAll(j.harness(ctx), g,
			evals.Options{Quick: j.opt.quick, Ablations: j.opt.ablations, Log: j.log})
	}
}

// runKnowledge runs the planted scenario.
func runKnowledge(ctx context.Context, j *job) (M, error) {
	return evals.RunKnowledge(ctx, j.env)
}

// runReferences loads the invented chat.
func runReferences(ctx context.Context, j *job) (M, error) {
	return evals.RunReferences(ctx, j.env)
}

// runClusters groups the invented reports and notes.
func runClusters(ctx context.Context, j *job) (M, error) {
	return evals.RunClusters(ctx, j.env)
}

// runTaxonomies drafts a tree from invented notes and files others under it.
func runTaxonomies(ctx context.Context, j *job) (M, error) {
	return evals.RunTaxonomies(ctx, j.env)
}

// runSubjects drafts trees from public texts, with the model of a --model run where the chosen algorithms ask one.
func runSubjects(ctx context.Context, j *job) (M, error) {
	tools := taxonomies.Tools{Group: core.TextGroups(nil)}
	if j.gen != nil {
		tools.Ask = taxonomies.AskerOf(j.gen)
	}
	return public.RunSubjects(ctx, j.env, tools,
		public.Options{N: j.opt.n, Seed: 13, Setting: j.opt.setting, Log: j.log})
}

// runLabels groups the public texts in every way there is.
func runLabels(ctx context.Context, j *job) (M, error) {
	c, _, err := config.Load(j.opt.config, j.opt.set)
	if err != nil {
		return nil, err
	}
	if ctx, err = j.env.Choose(ctx); err != nil {
		return nil, err
	}
	return labelling.Run(ctx, labelling.Options{Config: c, Model: j.view, N: j.opt.n, Set: j.opt.setting, Log: j.log})
}

// runOverviews asks for all kinds of a thing.
func runOverviews(ctx context.Context, j *job) (M, error) {
	c, _, err := config.Load(j.opt.config, j.opt.set)
	if err != nil {
		return nil, err
	}
	return labelling.RunOverviews(ctx, labelling.Options{Config: c, N: j.opt.n, Log: j.log, URL: j.opt.db})
}

// runRecords sorts invented records.
func runRecords(_ context.Context, _ *job) (M, error) {
	return evals.RunRecords()
}

// runSearch asks the questions of both gold sets.
func runSearch(ctx context.Context, j *job) (M, error) {
	return retrieval.Run(ctx, j.env, j.log)
}

// runTemporal runs the temporal gates.
func runTemporal(ctx context.Context, j *job) (M, error) {
	h := j.harness(ctx)
	h.Cfg = pipeline.DefaultConfig()
	return evals.RunTemporal(j.env, h, 11, 4, j.log)
}

// runDates reads dated snippets, in the words of a call and in plain sentences.
func runDates(ctx context.Context, j *job) (M, error) {
	be := j.backend()
	unusable := &pipeline.Unusable{}
	unusable.Watch(be)
	var results []any
	for _, set := range []string{"natural", "plain"} {
		r, err := evals.RunValidTime(ctx, j.env, be, set, j.log)
		if err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	res := M{"backend": be.Name(ctx), "results": results}
	unusable.Into(res)
	return res, nil
}

// runAgents gives the jobs to the script, or to the model of a --model run.
func runAgents(ctx context.Context, j *job) (M, error) {
	res, err := agents.Run(ctx, j.gen, j.opt.budget, j.log)
	if err != nil {
		return nil, err
	}
	return evals.Plain(res)
}

// runReview runs the review-order experiment.
func runReview(ctx context.Context, j *job) (M, error) {
	res, err := evals.RunActive(ctx, j.env, evals.TestSeeds, j.log)
	if err == nil {
		res["split"] = "test"
	}
	return res, err
}

// locomoTalks is how many conversations a run reads: what the flags say, else one, since each costs money.
func locomoTalks(o *options) int { return cmp.Or(o.n, 1) }

// locomoSetup names the settings of a run. A file that cannot be read is an error once the suite runs.
func locomoSetup(o *options) string {
	c, _, err := config.Load(o.config, o.set)
	if err != nil {
		return locomo.Standard
	}
	return locomo.SetupOf(c, o.config)
}

// locomoFile names the committed result for a number of conversations and a way to load and ask.
func locomoFile(o *options) string {
	name := cmp.Or(o.setting, "in_turn")
	if s := locomoSetup(o); s != locomo.Standard {
		name = s + "-" + name
	}
	if o.ask != "" {
		sum := sha256.Sum256([]byte(o.ask))
		name += "-" + hex.EncodeToString(sum[:4])
	}
	return filepath.Join("bench", fmt.Sprintf("locomo-answers-%s-%d-%s.json", name, locomoTalks(o), o.reader()))
}

// askOptions reads how questions are asked: nothing, reflect, or any options as JSON.
func askOptions(s string) (*testsv1.AskOptions, error) {
	switch s {
	case "":
		return nil, nil
	case "reflect":
		return &testsv1.AskOptions{Mode: askv1.AnswerMode_ANSWER_MODE_REFLECT}, nil
	}
	o := &testsv1.AskOptions{}
	if err := protojson.Unmarshal([]byte(s), o); err != nil {
		return nil, fmt.Errorf("--ask is reflect or the options of a question as JSON: %w", err)
	}
	return o, nil
}

// runLoCoMoAnswers has argus read conversations and answer the questions about them, with the settings of argus.yaml.
func runLoCoMoAnswers(ctx context.Context, j *job) (M, error) {
	way, err := locomo.ReadWay(j.opt.setting)
	if err != nil {
		return nil, err
	}
	how, err := askOptions(j.opt.ask)
	if err != nil {
		return nil, err
	}
	c, _, err := config.Load(j.opt.config, j.opt.set)
	if err != nil {
		return nil, err
	}
	setup, dir := locomoSetup(j.opt), "locomo-answers"
	if setup != locomo.Standard {
		dir += "-" + setup
	}
	return locomo.Run(ctx, locomo.Options{Config: c, Setup: setup, Model: j.view, N: locomoTalks(j.opt), Way: way,
		Ask:   how,
		Again: max(0, j.opt.times-1),
		Dir:   filepath.Join(j.opt.out, dir), Log: j.log})
}

// publicSuites are the public benchmarks, one suite each.
func publicSuites() []*suite {
	var out []*suite
	for _, b := range public.Benchmarks {
		out = append(out, &suite{
			name: b.Name, about: b.Task + " (licence: " + b.License + ")", public: true, model: true,
			run: publicSuite(b), baseline: func(o *options) string {
				return filepath.Join("bench", fmt.Sprintf("%s-%s-%s-%s.json", b.Name, settingOf(b, o), o.publicSplit(),
					o.reader()))
			}})
	}
	return out
}

// settingOf is the setting asked for when the benchmark has it, else its first.
func settingOf(b *public.Benchmark, o *options) string {
	for _, s := range b.Settings {
		if s == o.setting {
			return s
		}
	}
	return b.Settings[0]
}

// publicSuite runs one public benchmark. Its data is downloaded once, to a cache outside the repository.
func publicSuite(b *public.Benchmark) func(context.Context, *job) (M, error) {
	return func(ctx context.Context, j *job) (M, error) {
		n := j.opt.n
		if n == 0 {
			n = b.DefaultN[j.opt.publicSplit()]
		}
		be := j.backend()
		res, _, err := public.Run(ctx, j.env, b.Name, func() extraction.Backend { return be }, j.opt.reader(),
			public.Options{Split: j.opt.publicSplit(), N: n, Seed: 13, Setting: settingOf(b, j.opt), Log: j.log},
			filepath.Join(j.opt.out, "public"), filepath.Join(j.opt.out, "public-full"), "")
		return res, err
	}
}
