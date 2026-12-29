// Contests: the same suites with other algorithms or other parameters, side by side. The first contender is what the
// others are compared with, and the committed results play no part.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
)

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
