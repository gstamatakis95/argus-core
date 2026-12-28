// Loading the invented world and asking its questions.

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/entries/world"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/adapters" // the databases a URL can name
	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/internal/load"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/entries"
)

// invented is the world as a source.
type invented []entries.Entry

// Name names it.
func (invented) Name() string { return world.Source }

// Entries yields all of them.
func (s invented) Entries(context.Context, string) iter.Seq2[entries.Entry, error] {
	return func(yield func(entries.Entry, error) bool) {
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
	llm, err := llmgateway.Build(ctx, llmgateway.Options{})
	if err != nil {
		return nil, err
	}
	llm.Gateway.Register(world.Reader{})
	return core.Open(ctx, core.Options{URL: url, Config: c, LLM: llm})
}

// fill loads a world with its ontology.
func fill(ctx context.Context, d *core.Domains, w world.World, log func(string, ...any)) (*load.Report, error) {
	if _, err := registry.NewStore(d.RegStore).Change(ctx, world.Schema(), "human", "benchmark",
		"the ontology of the invented world"); err != nil {
		return nil, err
	}
	return load.Run(ctx, d, invented(w.Entries), load.Options{Log: log})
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
