// Command entries is the benchmark of a large body of dated entries that end and take back each other. It invents a
// world (package world), loads it the way argus load does, asks its questions the way argus quiz does, and writes the
// same report. A stand-in reads the texts, so it costs nothing at any size. With -write it only writes the files, which
// argus load and argus quiz then run with real models.
//
//	go run ./benchmarks/entries                       a small world in memory
//	go run ./benchmarks/entries -n 100000 -db postgres://...
//	go run ./benchmarks/entries -n 2000 -write runs/entries
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/gstamatakis95/argus-core/benchmarks/entries/world"
)

// flags are the choices of a run.
type flags struct {
	n, ask         int
	seed           uint64
	db, out, write string
	against        string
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
		if err := os.MkdirAll(f.write, 0o755); err != nil {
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
	flag.StringVar(&f.out, "out", "runs/entries", "folder for the report")
	flag.StringVar(&f.against, "against", "", "a report.json to compare with")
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
