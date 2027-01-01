// Tests of the domain with fakes for Ask, the graph and the grader: datasets and files, the
// checks, runs with budgets and baselines, comparisons, corrections, erasing, and who sees what.

package answertests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	_ "github.com/gstamatakis95/argus-knowledge-base/ports/jobs"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// fakes answer, query and grade from what a test sets.
type fakes struct {
	reply  func(q Asked) (*Reply, error)
	rows   []string
	grade  func(s Sheet) (*Marks, error)
	model  string
	asked  []Asked
	spaces []string
	graded int
}

// Check refuses rounds below zero.
func (f *fakes) Check(_ context.Context, _ scope.Scope, o *pb.AskOptions) error {
	if o.GetLimits().GetRounds() < 0 {
		return fault.ErrInvalid
	}
	return nil
}

// Answer records the question and the namespace it came in.
func (f *fakes) Answer(ctx context.Context, q Asked) (*Reply, error) {
	sc, _ := scope.From(ctx)
	f.asked, f.spaces = append(f.asked, q), append(f.spaces, sc.Namespace)
	return f.reply(q)
}

// Rows returns the set rows, and refuses the query "broken".
func (f *fakes) Rows(_ context.Context, query, _, _ string) ([]string, error) {
	if query == "broken" {
		return nil, fault.Invalid("no such verb")
	}
	return f.rows, nil
}

// Model is the set model.
func (f *fakes) Model(context.Context, *commonv1.Models) string { return f.model }

// Grade grades as set.
func (f *fakes) Grade(_ context.Context, s Sheet) (*Marks, error) {
	f.graded++
	return f.grade(s)
}

// only is an authorizer that allows ask.query in some namespaces and everything else.
type only []string

// Check allows what the list holds.
func (o only) Check(_ context.Context, _ access.Principal, action string, r access.Resource) (bool, string, error) {
	return action != access.AskQuery || slices.Contains(o, r.Namespace), "", nil
}

// lab is the service over memory, with its fakes.
type lab struct {
	*testing.T
	s   *Service
	f   *fakes
	ctx context.Context
}

// summit is an answer that cites one fact.
func summit(Asked) (*Reply, error) {
	return &Reply{Docs: []string{"doc_1"}, Answer: &pb.Answer{Text: "Acme Corp is on Summit [1].", Status: "answered",
		Writer: "rules", Citations: []*pb.Citation{{Kind: "fact", Id: "f1", Text: "Acme Corp subscribes to Summit",
			Quote: "we took Summit", Subject: "Acme Corp", Property: "subscribes to", PropertyId: "prop_1",
			Value: "Summit"}}}}, nil
}

// verdicts grades every check with one verdict at a cost.
func verdicts(v pb.Verdict, cost float64) func(Sheet) (*Marks, error) {
	return func(s Sheet) (*Marks, error) {
		m := &Marks{SpendUSD: cost}
		if s.Expected != "" {
			m.Answer = &pb.CheckResult{Check: checkAnswer, Verdict: v, Reason: "it quotes a source", ByModel: true}
		}
		for range s.Statements {
			m.Statements = append(m.Statements, &pb.CheckResult{Check: checkStatement, Verdict: v, ByModel: true})
		}
		return m, nil
	}
}

// newLab opens a fresh service.
func newLab(t *testing.T) *lab {
	t.Helper()
	ctx := t.Context()
	st, err := store.Open(ctx, dbtest.Schema(t, Migrations()...), scope.Default, Tables...)
	if err != nil {
		t.Fatal(err)
	}
	q, err := jobs.Open(ctx, "memory://"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakes{reply: summit, model: "judge-1", grade: verdicts(pb.Verdict_VERDICT_RIGHT, 0.1)}
	return &lab{T: t, s: &Service{Home: st, Jobs: q, Answerer: f, Querier: f, Grader: f}, f: f, ctx: ctx}
}

// ok fails the test on an error and passes the value on.
func ok[T any](l *lab) func(v T, err error) T {
	return func(v T, err error) T {
		l.Helper()
		if err != nil {
			l.Fatal(err)
		}
		return v
	}
}

// is fails the test unless an error is of a kind.
func (l *lab) is(err, kind error) {
	l.Helper()
	if !errors.Is(err, kind) {
		l.Fatalf("got %v, want %v", err, kind)
	}
}

// dataset makes a dataset with questions.
func (l *lab) dataset(qs ...*pb.Question) string {
	l.Helper()
	d := ok[*pb.Dataset](l)(l.s.PutDataset(l.ctx, "default", &pb.Dataset{Name: "Plans",
		By: &commonv1.Author{Id: "Dana"}}))
	ok[[]*pb.Question](l)(l.s.PutQuestions(l.ctx, "default", d.Id, qs, nil))
	return d.Id
}

// work runs every waiting job.
func (l *lab) work() {
	l.Helper()
	w := &jobs.Worker{Store: l.s.Jobs, Kinds: []string{JobKind}, Handler: l.s.Handle,
		Backoff: func(int) time.Duration { return 0 }}
	for range 100 {
		if n, err := w.RunOnce(l.ctx); err != nil {
			l.Fatal(err)
		} else if n == 0 {
			return
		}
	}
	l.Fatal("the queue never empties")
}

// run starts a run, works it off and reads it with its results.
func (l *lab) run(m *pb.StartRunRequest) (*pb.Run, []*pb.Result) {
	l.Helper()
	r := ok[*pb.Run](l)(l.s.StartRun(l.ctx, scope.Default, m))
	l.work()
	r = ok[*pb.Run](l)(l.s.Run(l.ctx, "default", r.Id))
	rs, _, err := l.s.Results(l.ctx, "default", r.Id)
	return r, ok[[]*pb.Result](l)(rs, err)
}

// expects is a question with an expected answer.
func expects(text string) *pb.Question {
	return &pb.Question{Text: text, Checks: &pb.Checks{Answer: "Summit"}}
}

// TestADatasetOfOneNamespace is listed there alone and leaves with it, unlike one that all share.
func TestADatasetOfOneNamespace(t *testing.T) {
	l := newLab(t)
	mine, theirs := scope.Scope{Tenant: "default", Namespace: "mine"}, scope.Scope{Tenant: "default", Namespace: "x"}
	own := ok[*pb.Dataset](l)(l.s.PutDataset(l.ctx, "default", &pb.Dataset{Name: "Own", OnlyIn: "mine"}))
	ok[[]*pb.Question](l)(l.s.PutQuestions(l.ctx, "default", own.Id, []*pb.Question{expects("one")}, nil))
	l.dataset(expects("one"))
	count := func(sc scope.Scope) int { return len(ok[[]*pb.Dataset](l)(l.s.Datasets(l.ctx, sc))) }
	if a, b := count(mine), count(theirs); a != 2 || b != 1 {
		t.Fatalf("%d datasets in the namespace, %d beside it", a, b)
	}
	if err := errors.Join(l.s.Leave(l.ctx, theirs), l.s.Leave(l.ctx, mine)); err != nil {
		t.Fatal(err)
	}
	if n := count(mine); n != 1 {
		t.Errorf("%d datasets are left", n)
	}
}

// TestDatasets covers renaming, replacing, deleting and what is refused. A question keeps the text it was written with.
func TestDatasets(t *testing.T) {
	l := newLab(t)
	id := l.dataset(expects("one"), expects("two"))
	qs, _, err := l.s.Questions(l.ctx, "default", id)
	ok[[]*pb.Question](l)(qs, err)
	qs[0].Text = " first "
	ok[[]*pb.Question](l)(l.s.PutQuestions(l.ctx, "default", id, []*pb.Question{qs[0], expects("three")}, nil))
	qs, _, _ = l.s.Questions(l.ctx, "default", id)
	if len(qs) != 3 || qs[0].Text != " first " || qs[2].Text != "three" || qs[0].CreatedAt == nil {
		t.Fatalf("questions %v", qs)
	}
	ok[*pb.Dataset](l)(l.s.PutDataset(l.ctx, "default", &pb.Dataset{Id: id, Name: "Renamed"}))
	ds := ok[[]*pb.Dataset](l)(l.s.Datasets(l.ctx, scope.Scope{Tenant: "default", Namespace: "default"}))
	if len(ds) != 1 || ds[0].Name != "Renamed" || ds[0].Questions != 3 || ds[0].By.Id != "Dana" {
		t.Fatalf("datasets %v", ds)
	}
	acme := scope.Scope{Tenant: "acme", Namespace: "default"}
	if other := ok[[]*pb.Dataset](l)(l.s.Datasets(l.ctx, acme)); len(other) != 0 {
		t.Fatal("another tenant sees the dataset")
	}
	if n := ok[int](l)(l.s.DeleteQuestions(l.ctx, "default", id, []string{qs[1].Id}, nil)); n != 1 {
		t.Fatalf("deleted %d", n)
	}
	l.refusesBad(id)
	l.run(&pb.StartRunRequest{DatasetId: id})
	n, runs, err := l.s.DeleteDataset(l.ctx, "default", id, nil)
	if err != nil || n != 2 || runs != 1 {
		t.Fatalf("deleted %d questions, %d runs, %v", n, runs, err)
	}
	_, _, err = l.s.Questions(l.ctx, "default", id)
	l.is(err, fault.ErrNotFound)
}

// refusesBad puts questions into a dataset that it must not take.
func (l *lab) refusesBad(id string) {
	l.Helper()
	for _, bad := range []*pb.Question{{Text: "no check"}, {Text: "", Checks: &pb.Checks{Unknown: true}},
		{Text: "both", Checks: &pb.Checks{Unknown: true, Answer: "x"}}, {Text: "when", AsOf: "May", Checks: &pb.Checks{
			Answer: "x"}}, {Text: "fact", Checks: &pb.Checks{Facts: []*pb.Fact{{Subject: "x"}}}},
		{Text: strings.Repeat("x", 601), Checks: &pb.Checks{Answer: "x"}}} {
		_, err := l.s.PutQuestions(l.ctx, "default", id, []*pb.Question{expects("good"), bad}, nil)
		l.is(err, fault.ErrInvalid)
	}
	_, err := l.s.PutQuestions(l.ctx, "default", id, []*pb.Question{{Id: "aqu_nope", Text: "x",
		Checks: &pb.Checks{Answer: "x"}}}, nil)
	l.is(err, fault.ErrNotFound)
}

// TestParse covers both kinds of file and what is refused.
func TestParse(t *testing.T) {
	l := &lab{T: t}
	qs := ok[[]*pb.Question](l)(parse("q.CSV", []byte("\xef\xbb\xbfQuestion,Expected answer,facts,unknown,statements\n"+
		"Who?,Acme,\"Acme | plan | Summit\n | | 3\",,\"a\nb\"\n,,,,\nWhat?,,,yes,\n")))
	if len(qs) != 2 || len(qs[0].Checks.Facts) != 2 || !qs[1].Checks.Unknown {
		t.Fatalf("csv %v", qs)
	}
	for _, q := range qs {
		if err := tidy(q); err != nil {
			t.Fatal(err)
		}
	}
	if c := qs[0].Checks; c.Facts[0].Property != "plan" || len(c.Statements) != 2 || c.Answer != "Acme" {
		t.Fatalf("tidied %v", c)
	}
	const list = `[{"id": "x", "text": "Who?", "asOf": "2026-01-01", "checks": {"answer": "Acme"}}]`
	for _, data := range []string{list, `{"questions": ` + list + `}`} {
		qs := ok[[]*pb.Question](l)(parse("q.json", []byte(data)))
		if len(qs) != 1 || qs[0].Id != "" || qs[0].AsOf != "2026-01-01" {
			t.Fatalf("json %v", qs)
		}
	}
	for name, data := range map[string]string{"a.txt": "", "a.csv": "", "b.csv": "answer\nx",
		"c.csv": "question,mood\nx,y",
		"d.csv": "question,unknown\nx,maybe", "e.csv": "question,facts\nx,Acme", "f.json": "{",
		"g.json": `[{"txt": 1}]`} {
		_, err := parse(name, []byte(data))
		l.is(err, fault.ErrInvalid)
	}
}

// TestBudget covers a run that stops spending: the free checks go on and the rest is not graded.
func TestBudget(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	l := newLab(t)
	both := func() *pb.Question {
		return &pb.Question{Text: "q", Checks: &pb.Checks{Answer: "Summit", Facts: []*pb.Fact{{Value: "Summit"}}}}
	}
	id := l.dataset(both(), both(), both())
	run, rs := l.run(&pb.StartRunRequest{DatasetId: id, Grade: true, BudgetUsd: 0.15})
	if l.f.graded != 2 || run.Totals.Right != 2 || run.Totals.NotGraded != 1 || run.Totals.ByModel != 2 {
		t.Fatalf("graded %d, %v", l.f.graded, run)
	}
	for verdict, want := range map[string]float64{"right": 2, "not_graded": 1} {
		if n := mem.Total("argus.answertests.questions", map[string]string{"verdict": verdict}); n != want {
			t.Errorf("counted %v questions %s, want %v", n, verdict, want)
		}
	}
	last := rs[slices.IndexFunc(rs, func(r *pb.Result) bool { return r.Verdict == pb.Verdict_VERDICT_NOT_GRADED })]
	if last.Checks[0].Verdict != pb.Verdict_VERDICT_RIGHT || !strings.Contains(last.Checks[1].Reason, "budget") {
		t.Fatalf("last %v", last)
	}
	l.f.model = ""
	run, rs = l.run(&pb.StartRunRequest{DatasetId: id, Grade: true})
	if run.GraderModel != "" || !strings.Contains(rs[0].Checks[1].Reason, "no model") {
		t.Fatalf("without a model %v %v", run, rs[0])
	}
}

// TestBaseline covers asking again when the verdict moved, and the comparison of the two runs.
func TestBaseline(t *testing.T) {
	l := newLab(t)
	id := l.dataset(expects("steady"), expects("shaky"), expects("worse"))
	base, _ := l.run(&pb.StartRunRequest{DatasetId: id, Grade: true})
	n := map[string]int{}
	l.f.grade = func(s Sheet) (*Marks, error) {
		n[s.Question]++
		wrong := s.Question == "worse" || s.Question == "shaky" && n["shaky"] == 1
		return verdicts(passed(!wrong), 0.01)(s)
	}
	after, rs := l.run(&pb.StartRunRequest{DatasetId: id, Grade: true, BaselineRunId: base.Id})
	if n["steady"] != 1 || n["shaky"] != 3 || rs[1].Verdict != pb.Verdict_VERDICT_RIGHT || rs[1].Tries != 3 {
		t.Fatalf("asked %v, %v", n, rs)
	}
	if n["worse"] != 2 || rs[2].Tries != 2 || rs[2].Verdict != pb.Verdict_VERDICT_WRONG {
		t.Fatalf("worse %v", rs[2])
	}
	qs, _, _ := l.s.Questions(l.ctx, "default", id)
	c := ok[*pb.CompareRunsResponse](l)(l.s.Compare(l.ctx, "default", base.Id, after.Id))
	if len(c.Worse) != 1 || c.Worse[0].After.Question.Id != qs[2].Id || len(c.Same) != 2 || len(c.Better) != 0 {
		t.Fatalf("compared %v", c)
	}
	l.f.model = "judge-2"
	_, err := l.s.StartRun(l.ctx, scope.Default, &pb.StartRunRequest{DatasetId: id, Grade: true,
		BaselineRunId: base.Id})
	l.is(err, fault.ErrInvalid)
}

// TestFailures covers a question that keeps failing, one that cannot be asked, a lost job and a cancelled run.
func TestFailures(t *testing.T) {
	l := newLab(t)
	id := l.dataset(expects("q"))
	l.f.reply = func(Asked) (*Reply, error) { return nil, errors.New("secret host is down") }
	run, rs := l.run(&pb.StartRunRequest{DatasetId: id})
	if run.State != pb.RunState_RUN_STATE_DONE || rs[0].Verdict != pb.Verdict_VERDICT_NOT_GRADED ||
		rs[0].Error == "" || strings.Contains(rs[0].Error, "secret") || len(l.f.asked) != 5 {
		t.Fatalf("failed %v after %d", rs[0], len(l.f.asked))
	}
	l.f.reply = func(Asked) (*Reply, error) { return nil, fault.Invalid("too vague") }
	if _, rs = l.run(&pb.StartRunRequest{DatasetId: id}); rs[0].Error != "too vague" {
		t.Fatalf("refused %v", rs[0])
	}
	l.f.reply = summit
	r := ok[*pb.Run](l)(l.s.StartRun(l.ctx, scope.Default, &pb.StartRunRequest{DatasetId: id}))
	r = ok[*pb.Run](l)(l.s.Cancel(l.ctx, "default", r.Id))
	asked := len(l.f.asked)
	l.work()
	if r.State != pb.RunState_RUN_STATE_CANCELLED || len(l.f.asked) != asked {
		t.Fatalf("cancelled %v", r)
	}
	lost := ok[*pb.Run](l)(l.s.StartRun(l.ctx, scope.Default, &pb.StartRunRequest{DatasetId: id}))
	w := &jobs.Worker{Store: l.s.Jobs, Kinds: []string{JobKind}, Handler: func(context.Context, jobs.Job) (
		json.RawMessage, error) {
		return nil, jobs.Fatal(errors.New("crashed"))
	}}
	ok[int](l)(w.RunOnce(l.ctx))
	if got := ok[*pb.Run](l)(l.s.Run(l.ctx, "default", lost.Id)); got.State != pb.RunState_RUN_STATE_RUNNING {
		t.Fatalf("closed too early %v", got)
	}
	ok[int](l)(l.s.Home.Update(l.ctx, runs, expr.Eq("id", lost.Id), "",
		store.Row{"created_at": "2026-01-01T00:00:00.000000+00:00"}))
	if got := ok[[]*pb.Run](l)(l.s.Runs(l.ctx, "default", id, 0)); got[len(got)-1].State != pb.RunState_RUN_STATE_DONE {
		t.Fatalf("never closed %v", got)
	}
}

// TestAFailedTryIsSaid reads a run whose model is down between two tries, and after the last one.
func TestAFailedTryIsSaid(t *testing.T) {
	l := newLab(t)
	id := l.dataset(expects("q"))
	l.f.reply = func(Asked) (*Reply, error) {
		return nil, fmt.Errorf("ask: %w", &port.Transient{Err: errors.New("dial tcp 10.0.0.7:8852: refused")})
	}
	r := ok[*pb.Run](l)(l.s.StartRun(l.ctx, scope.Default, &pb.StartRunRequest{DatasetId: id}))
	w := &jobs.Worker{Store: l.s.Jobs, Kinds: []string{JobKind}, Handler: l.s.Handle,
		Backoff: func(int) time.Duration { return 0 }}
	ok[int](l)(w.RunOnce(l.ctx))
	rs, _, err := l.s.Results(l.ctx, "default", r.Id)
	if err != nil || rs[0].Done ||
		rs[0].Error != "the last try did not work, because the language model did not answer" {
		t.Fatalf("while it is tried again: %v %v", rs, err)
	}
	l.work()
	rs, _, err = l.s.Results(l.ctx, "default", r.Id)
	if err != nil || !rs[0].Done ||
		rs[0].Error != "the question could not be asked, because the language model did not answer" {
		t.Fatalf("after the last try: %v %v", rs, err)
	}
	l.f.reply = summit
	r = ok[*pb.Run](l)(l.s.StartRun(l.ctx, scope.Default, &pb.StartRunRequest{DatasetId: id}))
	l.work()
	if rs, _, err = l.s.Results(l.ctx, "default", r.Id); err != nil || rs[0].Error != "" {
		t.Fatalf("after one that worked: %v %v", rs, err)
	}
}

// TestCorrect covers a person's verdict, its agreement count and taking it back.
func TestCorrect(t *testing.T) {
	l := newLab(t)
	run, rs := l.run(&pb.StartRunRequest{DatasetId: l.dataset(expects("q")), Grade: true})
	fix := &pb.CorrectVerdictRequest{ResultId: rs[0].Id, Verdict: pb.Verdict_VERDICT_WRONG, Note: "old plan",
		Author: &commonv1.Author{Id: "Dana"}}
	got := ok[*pb.Result](l)(l.s.Correct(l.ctx, "default", fix))
	run = ok[*pb.Run](l)(l.s.Run(l.ctx, "default", run.Id))
	if got.Verdict != fix.Verdict || got.Graded != pb.Verdict_VERDICT_RIGHT || got.Correction.By.Id != "Dana" ||
		run.Totals.Wrong != 1 || run.Totals.Corrected != 1 {
		t.Fatalf("corrected %v %v", got, run)
	}
	fix.Verdict = pb.Verdict_VERDICT_UNSPECIFIED
	ok[*pb.Result](l)(l.s.Correct(l.ctx, "default", fix))
	if run = ok[*pb.Run](l)(l.s.Run(l.ctx, "default", run.Id)); run.Totals.Right != 1 || run.Totals.Corrected != 0 {
		t.Fatalf("taken back %v", run)
	}
	fix.Verdict = pb.Verdict_VERDICT_NOT_GRADED
	_, err := l.s.Correct(l.ctx, "default", fix)
	l.is(err, fault.ErrInvalid)
}

// TestErase covers that the words of a deleted source leave the results of its namespace, and only those.
func TestErase(t *testing.T) {
	l := newLab(t)
	id := l.dataset(expects("q"))
	here, _ := l.run(&pb.StartRunRequest{DatasetId: id, Grade: true})
	there, _ := l.run(&pb.StartRunRequest{DatasetId: id, Grade: true, Namespace: "sales"})
	if err := l.s.Erase(l.ctx, scope.Default, []string{"doc_1", "doc_2"}); err != nil {
		t.Fatal(err)
	}
	rs, _, _ := l.s.Results(l.ctx, "default", here.Id)
	if a := rs[0].Answer; !a.Erased || a.Text != "" || len(a.Citations) != 0 || rs[0].Checks[0].Reason != "" ||
		rs[0].Verdict != pb.Verdict_VERDICT_RIGHT {
		t.Fatalf("erased %v", rs[0])
	}
	rs, _, _ = l.s.Results(l.ctx, "default", there.Id)
	if rs[0].Answer.Erased || rs[0].Answer.Text == "" {
		t.Fatalf("the clone lost its words %v", rs[0])
	}
}

// TestSight covers who sees what in a dataset that the whole tenant shares.
func TestSight(t *testing.T) {
	l := newLab(t)
	secret := expects("about the deal")
	secret.About = "deals"
	id := l.dataset(expects("open"), secret)
	run, rs := l.run(&pb.StartRunRequest{DatasetId: id})
	deals, _ := l.run(&pb.StartRunRequest{DatasetId: id, Namespace: "deals"})
	ctx := access.WithAuthorizer(l.ctx, only{"default"})

	qs, hidden, err := l.s.Questions(ctx, "default", id)
	if err != nil || len(qs) != 1 || hidden != 1 || qs[0].Text != "open" {
		t.Fatalf("questions %v, %d hidden, %v", qs, hidden, err)
	}
	got, hidden, err := l.s.Results(ctx, "default", run.Id)
	if err != nil || len(got) != 1 || hidden != 1 {
		t.Fatalf("results %v, %d hidden, %v", got, hidden, err)
	}
	for _, err := range []error{second(l.s.Run(ctx, "default", deals.Id)), second(l.s.Cancel(ctx, "default", deals.Id)),
		second(l.s.Compare(ctx, "default", run.Id, deals.Id)),
		second(l.s.Correct(ctx, "default", &pb.CorrectVerdictRequest{ResultId: rs[1].Id, Verdict: 1})),
		second(l.s.PutQuestions(ctx, "default", id, []*pb.Question{{Id: rs[1].Question.Id, Text: "x",
			Checks: &pb.Checks{Answer: "x"}}}, nil)),
		second(l.s.DeleteQuestions(ctx, "default", id, []string{rs[1].Question.Id}, nil))} {
		l.is(err, fault.ErrNotFound)
	}
	_, _, err = l.s.DeleteDataset(ctx, "default", id, nil)
	l.is(err, fault.ErrForbidden)
	l.is(second(l.s.StartRun(ctx, scope.Default, &pb.StartRunRequest{DatasetId: id, Namespace: "deals"})),
		fault.ErrForbidden)
	l.is(second(l.s.PutQuestions(ctx, "default", id, []*pb.Question{{Text: "x", About: "deals",
		Checks: &pb.Checks{Answer: "x"}}}, nil)), fault.ErrForbidden)
	rows := ok[[]*pb.Run](l)(l.s.Runs(ctx, "default", id, 0))
	ds := ok[[]*pb.Dataset](l)(l.s.Datasets(ctx, scope.Scope{Tenant: "default", Namespace: "default"}))
	if len(rows) != 1 || rows[0].Id != run.Id || ds[0].LastRun.GetId() != run.Id || ds[0].Questions != 2 {
		t.Fatalf("runs %v, datasets %v", rows, ds)
	}
	mine := ok[*pb.Run](l)(l.s.StartRun(ctx, scope.Default, &pb.StartRunRequest{DatasetId: id}))
	if mine.Totals.Questions != 1 {
		t.Fatalf("the run asks hidden questions %v", mine)
	}
}

// second is the error of a pair.
func second[T any](_ T, err error) error { return err }

// TestEraseUnderWay covers a source that is deleted while a question that quotes it is being answered.
func TestEraseUnderWay(t *testing.T) {
	l := newLab(t)
	l.f.reply = func(q Asked) (*Reply, error) {
		if err := l.s.Erase(l.ctx, scope.Default, []string{"doc_1"}); err != nil {
			return nil, err
		}
		return summit(q)
	}
	id := l.dataset(expects("q"))
	_, rs := l.run(&pb.StartRunRequest{DatasetId: id, Grade: true})
	if a := rs[0].Answer; !a.Erased || a.Text != "" || len(a.Citations) != 0 || rs[0].Checks[0].Reason != "" ||
		rs[0].Verdict != pb.Verdict_VERDICT_RIGHT {
		t.Fatalf("kept %v", rs[0])
	}
	l.f.reply = summit
	if _, rs = l.run(&pb.StartRunRequest{DatasetId: id, Namespace: "sales"}); rs[0].Answer.Erased {
		t.Fatal("another namespace lost its words")
	}
	past := &pb.StartRunRequest{DatasetId: id, KnownAt: timestamppb.New(time.Now().Add(-time.Hour))}
	for _, m := range []*pb.StartRunRequest{{DatasetId: id}, past} {
		if _, rs = l.run(m); !rs[0].Answer.Erased {
			t.Fatal("a later run brought back a deleted source")
		}
	}
	if err := l.s.Returned(l.ctx, scope.Default, []string{"doc_1"}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*pb.StartRunRequest{{DatasetId: id}, past} {
		if _, rs = l.run(m); rs[0].Answer.Erased {
			t.Fatal("a source that came back is still erased")
		}
	}
}

// TestHiddenResult covers a dataset whose only hidden part is an old result.
func TestHiddenResult(t *testing.T) {
	l := newLab(t)
	secret := expects("about the deal")
	secret.About = "deals"
	id := l.dataset(expects("open"), secret)
	_, rs := l.run(&pb.StartRunRequest{DatasetId: id})
	ok[int](l)(l.s.DeleteQuestions(l.ctx, "default", id, []string{rs[1].Question.Id}, nil))
	_, _, err := l.s.DeleteDataset(access.WithAuthorizer(l.ctx, only{"default"}), "default", id, nil)
	l.is(err, fault.ErrForbidden)
	if _, _, err := l.s.DeleteDataset(l.ctx, "default", id, nil); err != nil {
		t.Fatal(err)
	}
}

// reader is an authorizer that lets nobody review in the namespace it names.
type reader string

// Check refuses review.decide in the namespace.
func (n reader) Check(_ context.Context, _ access.Principal, action string, r access.Resource) (bool, string, error) {
	return action != access.ReviewDecide || r.Namespace != string(n), "", nil
}

// TestReviewers covers that stopping and correcting need the right to review where the run asked.
func TestReviewers(t *testing.T) {
	l := newLab(t)
	run, rs := l.run(&pb.StartRunRequest{DatasetId: l.dataset(expects("q")), Namespace: "sales"})
	ctx := access.WithAuthorizer(l.ctx, reader("sales"))
	l.is(second(l.s.Cancel(ctx, "default", run.Id)), fault.ErrForbidden)
	l.is(second(l.s.Correct(ctx, "default", &pb.CorrectVerdictRequest{ResultId: rs[0].Id,
		Verdict: pb.Verdict_VERDICT_RIGHT})), fault.ErrForbidden)
	ok[*pb.Run](l)(l.s.Run(ctx, "default", run.Id))
}

// Tests of the grader that asks a model, with a fake model.

// fakeModel answers every call with one JSON object and keeps the last request.
type fakeModel struct {
	port.Generator
	says map[string]any
	last *gatewayv1.GenerateRequest
}

// Generate returns what the model says at a cost of a cent.
func (m *fakeModel) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	m.last = r
	st, err := structpb.NewStruct(m.says)
	return &gatewayv1.GenerateResponse{Structured: st, Usage: &gatewayv1.Usage{CostUsd: 0.01}}, err
}

// TestGrade covers a full set of verdicts, one that is missing, and what the model is sent.
func TestGrade(t *testing.T) {
	good := map[string]any{"verdict": "right", "reason": "same plan"}
	m := &fakeModel{says: map[string]any{"expected": good, "statements": []any{
		map[string]any{"verdict": "wrong", "reason": "no date"}}}}
	g := ModelGrader{Gen: m, Ready: func(context.Context) bool { return true }}
	s := Sheet{Run: "aru_1", Question: "Which plan?", Answer: "Summit", Expected: "Summit",
		Statements: []string{"It names the date"}, BudgetUSD: 2}
	got, err := g.Grade(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer.Verdict != pb.Verdict_VERDICT_RIGHT || got.Statements[0].Verdict != pb.Verdict_VERDICT_WRONG ||
		!got.Answer.ByModel || got.SpendUSD != 0.01 {
		t.Fatalf("marks %v", got)
	}
	c := m.last.Context
	if c.Step != Step || c.RunId != "aru_1" || c.BudgetUsd != 2 ||
		!strings.Contains(m.last.Messages[0].Content[0].GetText(), "It names the date") {
		t.Fatalf("request %v", m.last)
	}
	m.says["statements"] = []any{}
	if got, err = g.Grade(t.Context(), s); err != nil || got.Answer.Verdict != pb.Verdict_VERDICT_NOT_GRADED ||
		len(got.Statements) != 1 || got.SpendUSD != 0.01 {
		t.Fatalf("a missing verdict %v %v", got, err)
	}
}

// shelves is a searcher with one order of results for each preset.
type shelves map[string][]*Found

// order is the key of the results in a context.
type order struct{}

// With picks the results of a preset.
func (h shelves) With(ctx context.Context, preset string) (context.Context, *pb.PresetTried, error) {
	got, ok := h[preset]
	if !ok {
		return ctx, nil, fault.NotFound("no preset %s", preset)
	}
	return context.WithValue(ctx, order{}, got), &pb.PresetTried{Passages: 1, Facts: 1}, nil
}

// Find lists the picked results of a kind.
func (h shelves) Find(ctx context.Context, _, _, kind string) ([]*Found, error) {
	var out []*Found
	for _, x := range ctx.Value(order{}).([]*Found) {
		if x.Kind == kind {
			out = append(out, x)
		}
	}
	return out, nil
}

// TestPresetsAreCompared finds the place of the right source with each preset, and says what it cannot compare.
func TestPresetsAreCompared(t *testing.T) {
	l := newLab(t)
	leak := &Found{Kind: "passage", Text: "Engineers found a\n  helium leak."}
	other := &Found{Kind: "passage", Text: "The weather was fine."}
	l.s.Searcher = shelves{"": {other, leak}, "Near": {leak, other}, "Lost": {other}}
	id := l.dataset(&pb.Question{Text: "Why the delay?", Checks: &pb.Checks{Source: "a Helium leak"}},
		expects("Summit"))
	got := ok[*pb.TryPresetsResponse](l)(l.s.TryPresets(l.ctx,
		&pb.TryPresetsRequest{DatasetId: id, Presets: []string{"", "Near", "Lost"}}))
	if len(got.Questions) != 1 || !slices.Equal(got.Questions[0].Places, []int32{2, 1, 0}) || got.WithoutSource != 1 {
		t.Fatalf("questions %v", got)
	}
	for i, want := range []*pb.PresetTried{{Found: 1, MeanPlace: 2}, {Given: 1, Found: 1, MeanPlace: 1}, {}} {
		if p := got.Presets[i]; p.Given != want.Given || p.Found != want.Found || p.MeanPlace != want.MeanPlace {
			t.Errorf("preset %d: %v", i, p)
		}
	}
	l.is(second(l.s.TryPresets(l.ctx, &pb.TryPresetsRequest{DatasetId: id})), fault.ErrInvalid)
	l.is(second(l.s.TryPresets(l.ctx, &pb.TryPresetsRequest{DatasetId: id, Presets: []string{"Nobody's"}})),
		fault.ErrNotFound)
}

// TestAnAnswerQuotesTheSource checks that an answer rests on the passage that says it.
func TestAnAnswerQuotesTheSource(t *testing.T) {
	l := newLab(t)
	id := l.dataset(&pb.Question{Text: "On which plan?", Checks: &pb.Checks{Source: "we took summit"}},
		&pb.Question{Text: "On which plan is Acme?", Checks: &pb.Checks{Source: "we took Base"}})
	run, _ := l.run(&pb.StartRunRequest{DatasetId: id})
	if run.Totals.Right != 1 || run.Totals.Wrong != 1 {
		t.Fatalf("totals %v", run.Totals)
	}
}
