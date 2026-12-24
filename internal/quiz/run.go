// Asking the questions: every variant of the settings answers every question, several at once, and each answer is
// scored and judged.

package quiz

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	pb "github.com/gstamatakis95/argus-core/gen/go/argus/answertests/v1"
	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/answertests"
	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/core"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/ports/documents"
)

// numbersRe finds the source numbers of an answer.
var numbersRe = regexp.MustCompile(`\[\d+\]`)

// Variant is one way of answering: a name and the settings laid over those of the namespace.
type Variant struct {
	Name     string
	Settings *settingsv1.Settings
}

// Options say how to run.
type Options struct {
	Variants []Variant
	Mode     string           // rules or model
	Judge    bool             // have a model judge the answers (step grade)
	Second   *commonv1.Models // the model of a second judge, nil for none
	Workers  int              // questions asked at once (8)
	Budget   float64          // the most that one variant may spend in dollars, 0 for the gateway's own cap
	Log      func(format string, args ...any)
}

// Answer is one question answered.
type Answer struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind,omitempty"`
	Question     string   `json:"question"`
	Expected     string   `json:"expected,omitempty"`
	Text         string   `json:"answer"`
	Status       string   `json:"status"`
	Writer       string   `json:"writer"`
	Note         string   `json:"note,omitempty"`
	Sources      []string `json:"sources"` // references of the documents it cites
	ItemF1       *float64 `json:"item_f1,omitempty"`
	WordF1       *float64 `json:"word_f1,omitempty"`
	SourceRecall *float64 `json:"source_recall,omitempty"`
	Said         []string `json:"said_wrong,omitempty"` // the items it should not have had
	Rule         string   `json:"by_rule"`
	Judge        string   `json:"judge,omitempty"` // right, partly or wrong
	Why          string   `json:"why,omitempty"`
	Second       string   `json:"second_judge,omitempty"`
	Person       string   `json:"person,omitempty"`
	Seconds      float64  `json:"seconds"`
	Error        string   `json:"error,omitempty"`
}

// quizzer is one run.
type quizzer struct {
	d  *core.Domains
	o  Options
	qs []Question
}

// Run asks every question with every variant in the scope of the context. A question that fails is a wrong answer with
// an error, and does not end the run.
func Run(ctx context.Context, d *core.Domains, qs []Question, o Options) (*Report, error) {
	if len(qs) == 0 {
		return nil, errors.New("there are no questions")
	}
	o.Workers, o.Mode = cmp.Or(o.Workers, 8), cmp.Or(o.Mode, "rules")
	if len(o.Variants) == 0 {
		o.Variants = []Variant{{Name: "as set"}}
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	z := &quizzer{d: d, o: o, qs: qs}
	out := &Report{At: time.Now().UTC(), Mode: o.Mode, Questions: len(qs)}
	for _, v := range o.Variants {
		o.Log("asking %d questions with %s", len(qs), v.Name)
		s, err := z.variant(ctx, v)
		if err != nil {
			return out, err
		}
		out.Sets = append(out.Sets, s)
	}
	return out, nil
}

// variant answers all questions one way.
func (z *quizzer) variant(ctx context.Context, v Variant) (*Set, error) {
	if v.Settings != nil {
		ctx = kset.WithOverrides(ctx, v.Settings)
	}
	run, start := textutil.NewID("quiz"), time.Now()
	out := &Set{Name: v.Name, Answers: make([]*Answer, len(z.qs))}
	next := make(chan int)
	var wg sync.WaitGroup
	for range z.o.Workers {
		wg.Go(func() {
			for i := range next {
				out.Answers[i] = z.one(ctx, z.qs[i], run)
			}
		})
	}
	for i := range z.qs {
		next <- i
	}
	close(next)
	wg.Wait()
	out.Seconds = time.Since(start).Seconds()
	if z.d.LLM != nil {
		spent, err := z.d.LLM.Ledger.Spend(ctx, run)
		if err != nil {
			return nil, err
		}
		out.CostUSD, out.CostByStep = spent.GetTotalUsd(), spent.GetByStep()
	}
	out.sum()
	return out, ctx.Err()
}

// one asks, scores and judges one question.
func (z *quizzer) one(ctx context.Context, q Question, run string) *Answer {
	a := &Answer{ID: q.ID, Kind: q.Kind, Question: q.Question, Expected: q.Expected, Rule: Wrong}
	start := time.Now()
	if err := z.ask(ctx, q, run, a); err != nil {
		a.Error = err.Error()
		return a
	}
	a.Seconds = time.Since(start).Seconds()
	a.Score(q)
	if q.Answered == a.Text {
		a.Person = q.Verdict
	}
	if !z.o.Judge {
		return a
	}
	var err error
	if a.Judge, a.Why, err = z.judge(ctx, q, a, run, nil); err == nil && z.o.Second != nil {
		a.Second, _, err = z.judge(ctx, q, a, run, z.o.Second)
	}
	if err != nil {
		a.Error = "the judge: " + err.Error()
	}
	return a
}

// ask fills in the answer.
func (z *quizzer) ask(ctx context.Context, q Question, run string, a *Answer) error {
	b, err := z.d.Search.For(ctx)
	if err != nil {
		return err
	}
	req := ask.Request{Question: q.Question, Mode: z.o.Mode, RunID: run, BudgetUSD: z.o.Budget}
	if q.Today != "" {
		if req.Today, err = time.Parse(time.DateOnly, q.Today); err != nil {
			return fmt.Errorf("today: %w", err)
		}
	}
	got, err := (&ask.Asker{B: b, Gen: z.d.Gen}).Ask(ctx, req)
	if err != nil {
		return err
	}
	a.Text, a.Status, a.Writer, a.Note = got.Answer, got.Status, got.Writer, got.WriterNote
	a.Sources, err = z.sources(ctx, got)
	return err
}

// sources are the references of the documents an answer cites.
func (z *quizzer) sources(ctx context.Context, got *ask.Answer) ([]string, error) {
	var ids []string
	for _, c := range got.Citations {
		for _, e := range c.Evidence {
			if !slices.Contains(ids, e.DocID) {
				ids = append(ids, e.DocID)
			}
		}
	}
	out := []string{}
	if len(ids) == 0 {
		return out, nil
	}
	docs, err := z.d.Docs.List(store.Live(ctx), documents.Query{IDs: ids})
	for _, d := range docs {
		out = append(out, d.SourceRef)
	}
	slices.Sort(out)
	return out, err
}

// noAnswer is what a judge is told to expect when nothing is on record.
const noAnswer = "This is not on record. An answer is right when it says so, and wrong when it gives one."

// judge has a model compare an answer with the expected one.
func (z *quizzer) judge(ctx context.Context, q Question, a *Answer, run string, m *commonv1.Models) (string, string,
	error) {
	g, ok := z.d.Tests.Grader.(answertests.ModelGrader)
	if !ok || g.Model(ctx, m) == "" {
		return "", "", errors.New("no model may be used for the step " + answertests.Step)
	}
	expected := q.Expected
	switch {
	case q.Open():
		expected = noAnswer
	case expected == "":
		expected = fmt.Sprintf("The answer names %q", q.Items)
	}
	marks, err := g.Grade(ctx, answertests.Sheet{Run: run, Question: q.Question, Answer: a.Text, Expected: expected,
		Models: m, BudgetUSD: z.o.Budget})
	if err != nil {
		return "", "", err
	}
	v, ok := map[pb.Verdict]string{pb.Verdict_VERDICT_RIGHT: Right, pb.Verdict_VERDICT_PARTLY: Partly,
		pb.Verdict_VERDICT_WRONG: Wrong}[marks.Answer.GetVerdict()]
	if !ok {
		return "", "", errors.New(marks.Answer.GetReason())
	}
	return v, marks.Answer.GetReason(), nil
}
