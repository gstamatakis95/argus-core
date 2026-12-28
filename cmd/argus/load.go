// The load subcommand: bring a large body of entries in from lines of JSON.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/load"
	"github.com/gstamatakis95/argus-knowledge-base/ports/entries"
)

// loading are the flags of argus load.
type loading struct {
	load.Options
	source, mapping, tenant, namespace string
}

// loadEntries reads entries from a file, or from standard input when it is "-" or left out, and prints what it did.
func loadEntries(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	var l loading
	s, err := parse("load", args, func(fs *flag.FlagSet, _ *setup) {
		fs.StringVar(&l.source, "source", "entries", "name of the source, part of every document's reference")
		fs.StringVar(&l.mapping, "map", "", "a jq expression that makes an entry of a line, or @file with one in it")
		fs.StringVar(&l.tenant, "tenant", scope.Default.Tenant, "tenant to load into")
		fs.StringVar(&l.namespace, "namespace", scope.Default.Namespace, "namespace to load into")
		fs.IntVar(&l.Workers, "workers", 8, "entries stored at once")
		fs.BoolVar(&l.StoreOnly, "store-only", false, "store the entries and read no facts")
		fs.IntVar(&l.Sample, "sample", 0, "read this many entries only and tell what the rest would cost")
		fs.IntVar(&l.Discover, "discover", 40, "entries to propose classes and properties from when there are none")
		fs.Float64Var(&l.BudgetUSD, "budget", 0, "the most that reading may cost, in dollars (models.budget_usd)")
	})
	if err != nil {
		return err
	}
	if len(s.words) > 1 {
		return errors.New("load takes one file")
	}
	if len(s.words) == 1 && s.words[0] != "-" {
		f, err := os.Open(s.words[0])
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		in = f
	}
	if name, ok := strings.CutPrefix(l.mapping, "@"); ok {
		raw, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		l.mapping = string(raw)
	}
	src, err := entries.NewLines(l.source, in, l.mapping)
	if err != nil {
		return err
	}
	sc, err := scope.New(l.tenant, l.namespace)
	if err != nil {
		return err
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Search.Touch(ctx, sc); err != nil {
		return err
	}
	l.Log = func(format string, a ...any) { _, _ = fmt.Fprintf(os.Stderr, format+"\n", a...) }
	got, err := load.Run(scope.With(ctx, sc), d, src, l.Options)
	if got != nil {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		err = errors.Join(err, enc.Encode(got))
	}
	return err
}
