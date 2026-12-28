// Command benchmarks scores Argus. `make bench` runs it. Every suite runs at the same time, each in scratch tables of
// its own, and is compared with the result committed under benchmarks/results. No model is called without --model.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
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
