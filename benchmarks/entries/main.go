// Command entries is the benchmark of a large body of dated entries that end and take back each other. It invents a
// world (package world), loads it the way argus load does, asks its questions without a model, and counts the right
// answers. A stand-in reads the texts, so it costs nothing at any size. With -write it only writes the
// files: entries.jsonl, which argus load reads with real models too, and questions.jsonl with the right answers.
//
//	go run ./benchmarks/entries                       a small world in memory
//	go run ./benchmarks/entries -n 100000 -db postgres://...
//	go run ./benchmarks/entries -n 2000 -write runs/entries
package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/entries/world"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	_ "github.com/gstamatakis95/argus-knowledge-base/ports/jobs"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/providers"
)

// flags are the choices of a run.
type flags struct {
	n, ask    int
	seed      uint64
	db, write string
}

// writeLines writes one JSON value a line.
func writeLines[T any](name string, xs []T) error {
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, x := range xs {
		if err = enc.Encode(x); err != nil {
			break
		}
	}
	return errors.Join(err, w.Flush(), f.Close())
}

// run does what the flags say.
func run(ctx context.Context, f flags, out io.Writer) error {
	w := world.New(f.n, f.seed)
	if f.write != "" {
		if err := os.MkdirAll(f.write, 0o750); err != nil {
			return err
		}
		return errors.Join(writeLines(filepath.Join(f.write, "entries.jsonl"), w.Entries),
			writeLines(filepath.Join(f.write, "questions.jsonl"), w.Questions))
	}
	return score(ctx, f, w, out)
}

// main reads the flags and runs until it is done or stopped.
func main() {
	var f flags
	flag.IntVar(&f.n, "n", 2000, "entries to invent")
	flag.IntVar(&f.ask, "ask", 400, "questions to ask, spread over all")
	flag.Uint64Var(&f.seed, "seed", 7, "another seed is another world")
	flag.StringVar(&f.db, "db", "memory://entries", "database, a postgres:// URL for a large world")
	flag.StringVar(&f.write, "write", "", "only write entries.jsonl and questions.jsonl to this folder")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, f, os.Stdout)
	stop()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "entries:", err)
		os.Exit(1)
	}
}

// Loading the invented world and asking its questions.

// invented is the world as a source.
type invented []documents.Entry

// Name names it.
func (invented) Name() string { return world.Source }

// Entries yields all of them.
func (s invented) Entries(context.Context, string) iter.Seq2[documents.Entry, error] {
	return func(yield func(documents.Entry, error) bool) {
		for _, e := range s {
			if !yield(e, nil) {
				return
			}
		}
	}
}

// open opens core with the stand-in as its only model.
func open(ctx context.Context, url string) (*core.Domains, error) {
	c := config.Config{Settings: config.Settings{Settings: world.ReaderSettings()}}
	if _, err := c.Complete(); err != nil {
		return nil, err
	}
	llm, err := llmgateway.Build(ctx, llmgateway.Options{Providers: []port.Provider{providers.NewHash(0)}})
	if err != nil {
		return nil, err
	}
	llm.Gateway.Register(world.Reader{})
	return core.Open(ctx, core.Options{URL: url, Config: c, LLM: llm})
}

// fill loads a world with its ontology.
func fill(ctx context.Context, d *core.Domains, w world.World, log func(string, ...any)) (*core.LoadReport, error) {
	if _, err := registry.NewStore(d.RegStore).Change(ctx, world.Schema(), "human", "benchmark",
		"the ontology of the invented world"); err != nil {
		return nil, err
	}
	return core.LoadEntries(ctx, d, invented(w.Entries), core.LoadOptions{Log: log})
}

// asked picks questions at even distances.
func asked(qs []world.Question, n int) []world.Question {
	if n <= 0 || n >= len(qs) {
		return qs
	}
	out := make([]world.Question, n)
	for i := range out {
		out[i] = qs[i*len(qs)/n]
	}
	return out
}

// tally counts the answers to one kind of question.
type tally struct {
	Asked, Right int
	Seconds      []float64
}

// quiz asks the questions of a world one after the other, without a model, and counts by kind. Answers that are not
// right go to the log.
func quiz(ctx context.Context, d *core.Domains, qs []world.Question, log func(string, ...any)) (map[string]*tally,
	error) {
	b, err := d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	a, out := &ask.Asker{B: b}, map[string]*tally{}
	for _, q := range qs {
		today, err := time.Parse(time.DateOnly, q.Today)
		if err != nil {
			return nil, err
		}
		start := time.Now()
		got, err := a.Ask(ctx, ask.Request{Question: q.Question, Mode: "rules", Today: today})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", q.Question, err)
		}
		t := out[q.Kind]
		if t == nil {
			t = &tally{}
			out[q.Kind] = t
		}
		t.Asked++
		t.Seconds = append(t.Seconds, time.Since(start).Seconds())
		if q.Right(got.Answer, got.Status == "answered") {
			t.Right++
			continue
		}
		log("%s\n  want %s\n  got  %s", q.Question, cmp.Or(q.Expected, "that this is not on record"), got.Answer)
	}
	return out, nil
}

// score loads a world, asks its questions and prints how many answers were right.
func score(ctx context.Context, f flags, w world.World, out io.Writer) error {
	d, err := open(ctx, f.db)
	if err != nil {
		return err
	}
	defer d.Close()
	ctx = scope.With(ctx, scope.Default)
	log := func(format string, a ...any) { _, _ = fmt.Fprintf(os.Stderr, format+"\n", a...) }
	loaded, err := fill(ctx, d, w, log)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(loaded, "", "  ")
	log("%s", b)
	kinds, err := quiz(ctx, d, asked(w.Questions, f.ask), log)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "%-12s %6s %6s %12s\n", "kind", "asked", "right", "median secs")
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		t := kinds[kind]
		slices.Sort(t.Seconds)
		_, _ = fmt.Fprintf(out, "%-12s %6d %6d %12.3f\n", kind, t.Asked, t.Right, t.Seconds[len(t.Seconds)/2])
	}
	return nil
}
