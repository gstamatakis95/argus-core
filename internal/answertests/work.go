// The work on one question of a run: ask it, check the answer, and grade what needs a model.

package answertests

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// maxTries is how often a question is asked when its verdict differs from the baseline's.
const maxTries = 3

// outcome is what became of asking a question.
type outcome struct {
	answer  *pb.Answer
	docs    []string
	checks  []*pb.CheckResult
	verdict pb.Verdict
	spend   float64
	tries   int32
	err     string
}

// failed is the outcome of a question that could not be asked.
func failed(why string) *outcome {
	return &outcome{verdict: pb.Verdict_VERDICT_NOT_GRADED, err: why}
}

// Handle is the handler of answertests.question jobs. It may run twice for one question, and the first result stays.
func (s *Service) Handle(ctx context.Context, j jobs.Job) (_ json.RawMessage, err error) {
	ctx, done := telemetry.Work(ctx, "answertests", "question")
	defer func() { done(err) }()
	var p payload
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		return nil, jobs.Fatal(err)
	}
	hctx, st, err := s.home(ctx, j.Scope.Tenant)
	if err != nil {
		return nil, jobs.Fatal(err)
	}
	run, err := st.Get(hctx, runs, p.Run)
	if err != nil || run == nil || store.Str(run, "state") == cancelled {
		return nil, err
	}
	r, err := st.Get(hctx, results, p.Result)
	if err != nil || r == nil || store.Bool(r, "done") {
		return nil, err
	}
	res, err := resultOf(r)
	if err != nil {
		return nil, jobs.Fatal(err)
	}
	of, err := counted(hctx, st, []store.Row{run})
	if err != nil {
		return nil, err
	}
	base, err := baseline(hctx, st, of[0], res.Question)
	if err != nil {
		return nil, err
	}
	got, err := s.settle(ctx, of[0], res.Question, base)
	if err != nil {
		if j.Attempts < j.MaxAttempts {
			return nil, errors.Join(err, charge(hctx, st, res, got.spend))
		}
		slog.ErrorContext(ctx, "an answer test could not be run", "run", p.Run, "result", p.Result, "error", err)
		spend := got.spend
		got = failed("the question could not be asked, because something failed on our side")
		got.spend = spend
	}
	return nil, closeResult(hctx, st, of[0], res, got)
}

// charge adds what a failed try cost to an open result, so that the budget of the run counts it.
func charge(ctx context.Context, st *store.Store, res *pb.Result, spend float64) error {
	if spend == 0 {
		return nil
	}
	_, err := st.Update(ctx, results, expr.And(expr.Eq("id", res.Id), expr.Eq("done", false)), "",
		store.Row{"spend": res.SpendUsd + spend})
	return err
}

// baseline is the verdict that the same question had in the run's baseline, unspecified when there is none.
func baseline(ctx context.Context, st *store.Store, run *pb.Run, q *pb.Question) (pb.Verdict, error) {
	if run.BaselineRunId == "" {
		return pb.Verdict_VERDICT_UNSPECIFIED, nil
	}
	rows, err := st.Rows(ctx, results, store.Query{Where: expr.And(expr.Eq("run_id", run.BaselineRunId),
		expr.Eq("question_id", q.Id), expr.Eq("done", true))})
	if err != nil || len(rows) == 0 {
		return pb.Verdict_VERDICT_UNSPECIFIED, err
	}
	was, err := resultOf(rows[0])
	if err != nil || !sameQuestion(was.Question, q) {
		return pb.Verdict_VERDICT_UNSPECIFIED, err
	}
	return was.Verdict, nil
}

// sameQuestion says whether two versions of a question ask and expect the same.
func sameQuestion(a, b *pb.Question) bool {
	return a.GetText() == b.GetText() && a.GetAsOf() == b.GetAsOf() && proto.Equal(a.GetChecks(), b.GetChecks())
}

// settle asks a question, and asks again when a model took part and the verdict differs from the baseline's: models
// vary, so one odd answer is not yet a change. It asks until two verdicts agree, and the most frequent one counts. With
// an error comes an outcome that only says what was spent. It is an error when the settings of the tested namespace
// cannot be read, since the answer would then be one without models that nobody asked for.
func (s *Service) settle(ctx context.Context, run *pb.Run, q *pb.Question, base pb.Verdict) (*outcome, error) {
	if err := kset.Known(ctx); err != nil {
		return &outcome{}, err
	}
	spent, tries := run.SpendUsd, []*outcome{}
	for range maxTries {
		got, err := s.once(ctx, run, q, spent)
		if err != nil {
			return &outcome{spend: spent + got.spend - run.SpendUsd}, err
		}
		tries, spent = append(tries, got), spent+got.spend
		if agreed(tries) || !worthRetry(run, tries[0], base, spent) {
			break
		}
	}
	best := most(tries)
	best.spend, best.tries = spent-run.SpendUsd, int32(len(tries))
	return best, nil
}

// agreed says whether the last verdict was given before.
func agreed(tries []*outcome) bool {
	last := len(tries) - 1
	return slices.ContainsFunc(tries[:last], func(o *outcome) bool { return o.verdict == tries[last].verdict })
}

// worthRetry says whether a question should be asked again after its first answer.
func worthRetry(run *pb.Run, got *outcome, base pb.Verdict, spent float64) bool {
	model := got.answer.GetWriter() == "model"
	for _, c := range got.checks {
		model = model || c.ByModel
	}
	return model && spent < run.BudgetUsd && rank(base) >= 0 && rank(got.verdict) >= 0 && got.verdict != base
}

// most is the outcome with the most frequent verdict, the first of them. When all differ it is the middle one.
func most(tries []*outcome) *outcome {
	n := map[pb.Verdict]int{}
	for _, t := range tries {
		n[t.verdict]++
	}
	best := tries[0]
	for _, t := range tries {
		if n[t.verdict] > n[best.verdict] || (len(n) == maxTries && t.verdict == pb.Verdict_VERDICT_PARTLY) {
			best = t
		}
	}
	return best
}

// once asks a question one time and grades the answer. When the budget is spent the answer is worded by rules, which is
// free and cites the same facts, so the checks without a model go on. With an error comes what was spent until then.
func (s *Service) once(ctx context.Context, run *pb.Run, q *pb.Question, spent float64) (*outcome, error) {
	out, broke := &outcome{}, spent >= run.BudgetUsd
	if asks(q.Checks) {
		in := Asked{Text: q.Text, AsOf: q.AsOf, UseModel: run.UseModel && !broke, Models: run.Models,
			KnownAt: knownAt(run), Run: run.Id, Budget: run.BudgetUsd, Options: run.Ask}
		r, err := s.Answerer.Answer(ctx, in)
		if errors.Is(err, fault.ErrInvalid) {
			return failed(err.Error()), nil
		}
		if err != nil {
			return out, err
		}
		out.answer, out.docs, out.spend = r.Answer, r.Docs, r.SpendUSD
		out.checks = append(out.checks, plainChecks(q.Checks, r.Answer)...)
		if err := s.byModel(ctx, run, q, out, spent+r.SpendUSD); err != nil {
			return out, err
		}
	}
	if q.Checks.GetSparql() != nil {
		c, err := s.sparql(ctx, run, q)
		if err != nil {
			return out, err
		}
		out.checks = append(out.checks, c)
	}
	out.verdict = overall(out.checks)
	return out, nil
}

// knownAt is the moment whose knowledge a run asks, empty for now.
func knownAt(run *pb.Run) string {
	if run.KnownAt == nil {
		return ""
	}
	return bitemporal.Micros(run.KnownAt.AsTime().Truncate(time.Microsecond))
}

// byModel adds the checks that need a model: graded by one, or marked as not graded with the reason.
func (s *Service) byModel(ctx context.Context, run *pb.Run, q *pb.Question, out *outcome, spent float64) error {
	c := q.Checks
	if c.Answer == "" && len(c.Statements) == 0 {
		return nil
	}
	why := ""
	switch {
	case out.answer.Status == statusNone:
		out.checks = append(out.checks, wordChecks(c, pb.Verdict_VERDICT_WRONG, "argus gave no answer")...)
		return nil
	case !run.Grade:
		why = "grading with a model is off for this run"
	case run.GraderModel == "":
		why = "no model is set up to grade"
	case spent >= run.BudgetUsd:
		why = "the budget of the run was spent"
	}
	if why != "" {
		out.checks = append(out.checks, wordChecks(c, pb.Verdict_VERDICT_NOT_GRADED, why)...)
		return nil
	}
	m, err := s.Grader.Grade(ctx, Sheet{Run: run.Id, Question: q.Text, Answer: out.answer.Text, Expected: c.Answer,
		Statements: c.Statements, Models: run.Models, BudgetUSD: run.BudgetUsd})
	if errors.Is(err, port.ErrBudget) {
		out.checks = append(out.checks, wordChecks(c, pb.Verdict_VERDICT_NOT_GRADED, "the LLM budget is spent")...)
		return nil
	}
	if err != nil {
		return err
	}
	if m.Answer != nil {
		out.checks = append(out.checks, m.Answer)
	}
	out.checks, out.spend = append(out.checks, m.Statements...), out.spend+m.SpendUSD
	return nil
}
