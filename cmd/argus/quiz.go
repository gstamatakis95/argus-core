// The quiz subcommand: ask a list of questions with known answers and write a report with the scores.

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

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/answertests"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/quiz"
)

// quizzing are the flags of argus quiz.
type quizzing struct {
	quiz.Options
	try                               []string
	model                             bool
	second, split, out, against, note string
	tenant, namespace                 string
	n                                 int
}

// flags declares them.
func (z *quizzing) flags(fs *flag.FlagSet, _ *setup) {
	fs.BoolVar(&z.model, "model", false, "have a model write the answers from facts and passages (costs money)")
	fs.BoolVar(&z.Judge, "judge", false, "have a model judge the answers, step grade (costs money)")
	fs.StringVar(&z.second, "second-judge", "", "provider/model of a second judge, to see how far judges agree")
	fs.Func("try", "answer with these settings too, as name:path=value,path=value (repeatable)", func(v string) error {
		z.try = append(z.try, v)
		return nil
	})
	fs.StringVar(&z.split, "split", quiz.Dev, "dev to work on, holdout to check, or all")
	fs.IntVar(&z.n, "n", 0, "ask only the first n questions of the split")
	fs.IntVar(&z.Workers, "workers", 8, "questions asked at once")
	fs.Float64Var(&z.Budget, "budget", 0, "the most that one set of settings may spend, in dollars")
	fs.StringVar(&z.out, "out", "runs/quiz", "folder for report.md and report.json")
	fs.StringVar(&z.against, "against", "", "a report.json to compare with")
	fs.StringVar(&z.note, "note", "", "what you changed, for the report")
	fs.StringVar(&z.tenant, "tenant", scope.Default.Tenant, "tenant to ask")
	fs.StringVar(&z.namespace, "namespace", scope.Default.Namespace, "namespace to ask")
}

// variants are the settings to answer with: those of the file, then each --try over them.
func (z *quizzing) variants() error {
	z.Variants = []quiz.Variant{{Name: "as set"}}
	for _, t := range z.try {
		name, sets, ok := strings.Cut(t, ":")
		if !ok || name == "" {
			return fmt.Errorf("--try is name:path=value,path=value, not %q", t)
		}
		var c config.Settings
		if err := config.Put(strings.Split(sets, ","), &c); err != nil {
			return fmt.Errorf("--try %s: %w", name, err)
		}
		z.Variants = append(z.Variants, quiz.Variant{Name: name, Settings: c.Settings})
	}
	return nil
}

// questions reads the file and picks the split.
func (z *quizzing) questions(words []string) ([]quiz.Question, error) {
	if len(words) != 1 {
		return nil, errors.New("quiz takes one file of questions")
	}
	f, err := os.Open(words[0])
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	qs, err := quiz.Read(f)
	if err != nil {
		return nil, err
	}
	if qs, err = quiz.Split(qs, z.split); err == nil && z.n > 0 {
		qs = qs[:min(z.n, len(qs))]
	}
	return qs, err
}

// earlier reads the report to compare with, nil for none.
func (z *quizzing) earlier() (*quiz.Report, error) {
	if z.against == "" {
		return nil, nil
	}
	b, err := os.ReadFile(z.against)
	if err != nil {
		return nil, err
	}
	var r quiz.Report
	return &r, json.Unmarshal(b, &r)
}

// askAll runs the quiz, writes the report and prints it.
func askAll(ctx context.Context, args []string, out io.Writer) error {
	var z quizzing
	s, err := parse("quiz", args, z.flags)
	if err != nil {
		return err
	}
	before, err := z.earlier()
	if err != nil {
		return err
	}
	qs, err := z.questions(s.words)
	if err != nil {
		return err
	}
	if err := z.variants(); err != nil {
		return err
	}
	if z.model {
		z.Mode = "model"
	}
	if provider, model, ok := strings.Cut(z.second, "/"); ok {
		z.Second = &commonv1.Models{Steps: map[string]*commonv1.ModelSpec{
			answertests.Step: {Provider: provider, Model: model}}}
	} else if z.second != "" {
		return errors.New("--second-judge is provider/model")
	}
	sc, err := scope.New(z.tenant, z.namespace)
	if err != nil {
		return err
	}
	d, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	z.Log = func(format string, a ...any) { _, _ = fmt.Fprintf(os.Stderr, format+"\n", a...) }
	r, err := quiz.Run(scope.With(ctx, sc), d, qs, z.Options)
	if err != nil {
		return err
	}
	r.Split, r.Note = z.split, z.note
	return r.Write(before, z.out, out)
}
