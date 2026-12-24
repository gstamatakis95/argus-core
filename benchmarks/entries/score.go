// Loading the invented world and asking its questions.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"os"

	"github.com/gstamatakis95/argus-core/benchmarks/entries/world"
	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	_ "github.com/gstamatakis95/argus-core/internal/adapters" // the databases a URL can name
	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/llmgateway"
	"github.com/gstamatakis95/argus-core/internal/load"
	"github.com/gstamatakis95/argus-core/internal/quiz"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/ports/entries"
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
func asked(qs []quiz.Question, n int) []quiz.Question {
	if n <= 0 || n >= len(qs) {
		return qs
	}
	out := make([]quiz.Question, n)
	for i := range out {
		out[i] = qs[i*len(qs)/n]
	}
	return out
}

// rerankers are the ways of ordering that are compared.
func rerankers() []quiz.Variant {
	var out []quiz.Variant
	for _, name := range []string{"words", "none"} {
		out = append(out, quiz.Variant{Name: name, Settings: &settingsv1.Settings{
			Search: &settingsv1.Search{Reranker: &name}}})
	}
	return out
}

// score loads a world, asks its questions and writes the report.
func score(ctx context.Context, f flags, w world.World, out io.Writer) error {
	var before *quiz.Report
	if f.against != "" {
		b, err := os.ReadFile(f.against)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &before); err != nil {
			return err
		}
	}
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
	r, err := quiz.Run(ctx, d, asked(w.Questions, f.ask), quiz.Options{Variants: rerankers(), Log: log})
	if err != nil {
		return err
	}
	return r.Write(before, f.out, out)
}
