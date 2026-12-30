// Runs: starting one, counting how far it is, reading its results, stopping it, and a person's verdict on a result.

package answertests

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"encoding/json"

	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	// JobKind is the kind of the jobs that ask one question of a run each.
	JobKind = "answertests.question"

	defaultBudget = 1.0
	defaultRuns   = 50
	quiet         = 2 * time.Minute // how long a run may stand still before its lost questions are looked for
	running       = "running"
	cancelled     = "cancelled"
)

// payload is what a job of a question carries. The job's scope is the namespace that is tested.
type payload struct {
	Run    string `json:"run"`
	Result string `json:"result"`
}

// StartRun queues every question of a dataset that the caller may see against one namespace.
func (s *Service) StartRun(ctx context.Context, sc scope.Scope, m *pb.StartRunRequest) (*pb.Run, error) {
	target, err := s.target(ctx, sc, m)
	if err != nil {
		return nil, err
	}
	qs, _, err := s.Questions(ctx, sc.Tenant, m.DatasetId)
	if err != nil {
		return nil, err
	}
	if len(qs) == 0 {
		return nil, fault.Invalid("the dataset has no questions yet")
	}
	run := &pb.Run{DatasetId: m.DatasetId, Namespace: target.Namespace, KnownAt: m.KnownAt, UseModel: m.UseModel,
		Grade: m.Grade, Models: m.Models, BudgetUsd: m.BudgetUsd, BaselineRunId: m.BaselineRunId, By: m.Author,
		Ask: m.Ask}
	if run.BudgetUsd == 0 {
		run.BudgetUsd = defaultBudget
	}
	if m.Grade {
		run.GraderModel = s.Grader.Model(scope.With(ctx, target), m.Models)
	}
	if err := s.checkBaseline(ctx, sc.Tenant, run); err != nil {
		return nil, err
	}
	hctx, st, err := s.home(ctx, sc.Tenant)
	if err != nil {
		return nil, err
	}
	rows, err := file(hctx, st, run, qs)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		id := store.Str(r, "id")
		b, _ := json.Marshal(payload{Run: run.Id, Result: id})
		if _, err := s.Jobs.Enqueue(ctx, target, jobs.Job{Kind: JobKind, Payload: b, DedupeKey: id}); err != nil {
			hctx = context.WithoutCancel(hctx)
			return nil, errors.Join(err, st.InTx(hctx, func(ctx context.Context) error {
				return dropRun(ctx, st, run.Id)
			}))
		}
	}
	return s.Run(ctx, sc.Tenant, run.Id)
}

// dropRun deletes a run with its results. A job that is still queued for it finds nothing to do.
func dropRun(ctx context.Context, st *store.Store, id string) error {
	for _, t := range []*store.Table{quotes, results} {
		if _, err := st.Delete(ctx, t, expr.Eq("run_id", id)); err != nil {
			return err
		}
	}
	_, err := st.Delete(ctx, runs, expr.Eq("id", id))
	return err
}

// target is the namespace a run tests, when the caller may ask in it and the rest of the request makes sense.
func (s *Service) target(ctx context.Context, sc scope.Scope, m *pb.StartRunRequest) (scope.Scope, error) {
	name := m.Namespace
	if name == "" {
		name = sc.Namespace
	}
	target, err := scope.New(sc.Tenant, name)
	if err != nil {
		return target, fault.Invalid("%s", err.Error())
	}
	ok, _, err := access.May(ctx, access.AskQuery, access.Resource{Tenant: target.Tenant, Namespace: target.Namespace})
	switch {
	case err != nil:
		return target, err
	case !ok:
		return target, fault.Forbidden("you may not ask in %s", name)
	case !(m.BudgetUsd >= 0) || math.IsInf(m.BudgetUsd, 1):
		return target, fault.Invalid("a budget is a number of dollars, zero or more")
	case m.KnownAt != nil && (!m.KnownAt.IsValid() || m.KnownAt.AsTime().After(time.Now())):
		return target, fault.Invalid("known_at must be in the past")
	}
	return target, s.Answerer.Check(m.Ask)
}

// checkBaseline makes sure that a run can be compared with its baseline.
func (s *Service) checkBaseline(ctx context.Context, tenant string, run *pb.Run) error {
	if run.BaselineRunId == "" {
		return nil
	}
	base, err := s.Run(ctx, tenant, run.BaselineRunId)
	if err != nil {
		return err
	}
	if base.DatasetId != run.DatasetId {
		return fault.Invalid("the baseline is a run of another dataset")
	}
	return comparable(base, run)
}

// file writes a run with one open result per question.
func file(ctx context.Context, st *store.Store, run *pb.Run, qs []*pb.Question) ([]store.Row, error) {
	body, err := toJSON(run)
	if err != nil {
		return nil, err
	}
	rows := make([]store.Row, len(qs))
	err = st.InTx(ctx, func(ctx context.Context) error {
		id, err := st.Insert(ctx, runs, store.Row{"dataset_id": run.DatasetId, "target": run.Namespace,
			"state": running, "body": body})
		if err != nil {
			return err
		}
		run.Id = id
		for i, q := range qs {
			body, err := toJSON(&pb.Result{Question: q})
			if err != nil {
				return err
			}
			rows[i] = store.Row{"run_id": id, "question_id": q.Id, "position": int64(i), "about": q.About,
				"done": false, "by_model": false, "corrected": false, "spend": 0.0, "body": body}
		}
		return st.InsertMany(ctx, results, rows)
	})
	return rows, err
}

// runRow reads a run's row when the caller may see it. One they may not see does not exist for them.
func runRow(ctx context.Context, st *store.Store, v *sight, id string) (store.Row, error) {
	r, err := st.Get(ctx, runs, id)
	if err != nil {
		return nil, err
	}
	if r != nil {
		ok, err := v.may(ctx, store.Str(r, "target"))
		if err != nil {
			return nil, err
		}
		if ok {
			return r, nil
		}
	}
	return nil, fault.NotFound("there is no run %s", id)
}

// Run reads a run.
func (s *Service) Run(ctx context.Context, tenant, id string) (*pb.Run, error) {
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, err
	}
	r, err := runRow(ctx, st, sees(tenant), id)
	if err != nil {
		return nil, err
	}
	out, err := s.settled(ctx, st, tenant, []store.Row{r})
	return first(out), err
}

// settled is counted, after the lost questions of the runs that stood still for a while were closed.
func (s *Service) settled(ctx context.Context, st *store.Store, tenant string, rows []store.Row) ([]*pb.Run, error) {
	out, err := counted(ctx, st, rows)
	if err != nil {
		return nil, err
	}
	closed := 0
	for i, r := range rows {
		if out[i].State != pb.RunState_RUN_STATE_RUNNING {
			continue
		}
		n, err := s.sweep(ctx, st, tenant, r, out[i])
		if err != nil {
			return nil, err
		}
		closed += n
	}
	if closed == 0 {
		return out, nil
	}
	return counted(ctx, st, rows)
}

// first is the first run of a list, nil when it is empty.
func first(rs []*pb.Run) *pb.Run {
	if len(rs) == 0 {
		return nil
	}
	return rs[0]
}

// Runs lists the runs that the caller may see, newest first. An empty dataset means all of them.
func (s *Service) Runs(ctx context.Context, tenant, datasetID string, limit int) ([]*pb.Run, error) {
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > defaultRuns {
		limit = defaultRuns
	}
	var where expr.Expr
	if datasetID != "" {
		where = expr.Eq("dataset_id", datasetID)
	}
	rows, err := visible(ctx, st, sees(tenant), where)
	if err != nil {
		return nil, err
	}
	return s.settled(ctx, st, tenant, rows[:min(limit, len(rows))])
}

// visible reads the rows of the runs that the caller may see, newest first.
func visible(ctx context.Context, st *store.Store, v *sight, where expr.Expr) ([]store.Row, error) {
	rows, err := st.Rows(ctx, runs, store.Query{Where: where,
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	var out []store.Row
	for _, r := range rows {
		ok, err := v.may(ctx, store.Str(r, "target"))
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// lastRuns is the newest run per dataset that the caller may see.
func (s *Service) lastRuns(ctx context.Context, st *store.Store, tenant string) (map[string]*pb.Run, error) {
	rows, err := visible(ctx, st, sees(tenant), nil)
	if err != nil {
		return nil, err
	}
	seen, newest := map[string]bool{}, []store.Row{}
	for _, r := range rows {
		if id := store.Str(r, "dataset_id"); !seen[id] {
			seen[id], newest = true, append(newest, r)
		}
	}
	got, err := s.settled(ctx, st, tenant, newest)
	out := map[string]*pb.Run{}
	for _, r := range got {
		out[r.DatasetId] = r
	}
	return out, err
}

// counted reads run rows and counts their results. The state of a run follows from them, so no question has to be the
// one that closes it.
func counted(ctx context.Context, st *store.Store, rows []store.Row) ([]*pb.Run, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	ids, sets := make([]string, len(rows)), make([]string, len(rows))
	for i, r := range rows {
		ids[i], sets[i] = store.Str(r, "id"), store.Str(r, "dataset_id")
	}
	names := map[string]string{}
	ds, err := st.Rows(ctx, datasets, store.Query{Where: expr.In("id", sets...), Cols: []string{"id", "name"}})
	if err != nil {
		return nil, err
	}
	for _, d := range ds {
		names[store.Str(d, "id")] = store.Str(d, "name")
	}
	rs, err := st.Rows(ctx, results, store.Query{Where: expr.In("run_id", ids...), Cols: []string{"run_id", "done",
		"verdict", "by_model", "corrected", "spend", "finished_at"}})
	if err != nil {
		return nil, err
	}
	of := map[string][]store.Row{}
	for _, r := range rs {
		of[store.Str(r, "run_id")] = append(of[store.Str(r, "run_id")], r)
	}
	out := make([]*pb.Run, len(rows))
	for i, r := range rows {
		run := &pb.Run{}
		if err := fromJSON(r["body"], run); err != nil {
			return nil, err
		}
		run.Id, run.DatasetName, run.StartedAt = ids[i], names[sets[i]], stamp(r["created_at"])
		tally(run, of[ids[i]])
		switch {
		case store.Str(r, "state") == cancelled:
			run.State = pb.RunState_RUN_STATE_CANCELLED
		case run.Totals.Done == run.Totals.Questions:
			run.State = pb.RunState_RUN_STATE_DONE
		default:
			run.State, run.FinishedAt = pb.RunState_RUN_STATE_RUNNING, nil
		}
		out[i] = run
	}
	return out, nil
}

// tally counts the results of a run into it, with what they cost and when the last one came.
func tally(run *pb.Run, rows []store.Row) {
	t := &pb.Totals{Questions: int32(len(rows))}
	counts := map[pb.Verdict]*int32{pb.Verdict_VERDICT_RIGHT: &t.Right, pb.Verdict_VERDICT_PARTLY: &t.Partly,
		pb.Verdict_VERDICT_WRONG: &t.Wrong, pb.Verdict_VERDICT_NOT_GRADED: &t.NotGraded}
	for _, r := range rows {
		run.SpendUsd += store.Float(r, "spend")
		if !store.Bool(r, "done") {
			continue
		}
		t.Done++
		if n := counts[verdictOf(store.Str(r, "verdict"))]; n != nil {
			*n++
		}
		if store.Bool(r, "by_model") {
			t.ByModel++
			if store.Bool(r, "corrected") {
				t.Corrected++
			}
		}
		if at := stamp(r["finished_at"]); at != nil && at.AsTime().After(run.FinishedAt.AsTime()) {
			run.FinishedAt = at
		}
	}
	run.Totals = t
}

// verdictOf reads a stored verdict.
func verdictOf(s string) pb.Verdict { return pb.Verdict(pb.Verdict_value[s]) }

// resultOf reads a result row.
func resultOf(r store.Row) (*pb.Result, error) {
	out := &pb.Result{}
	if err := fromJSON(r["body"], out); err != nil {
		return nil, err
	}
	out.Id, out.RunId, out.Done = store.Str(r, "id"), store.Str(r, "run_id"), store.Bool(r, "done")
	out.SpendUsd, out.FinishedAt = store.Float(r, "spend"), stamp(r["finished_at"])
	if out.Verdict = out.Graded; out.Correction != nil {
		out.Verdict = out.Correction.Verdict
	}
	return out, nil
}

// Results lists the results of a run in the order of its questions, and counts those about a namespace the caller may
// not ask in.
func (s *Service) Results(ctx context.Context, tenant, runID string) (out []*pb.Result, hidden int, err error) {
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, 0, err
	}
	v := sees(tenant)
	if _, err := runRow(ctx, st, v, runID); err != nil {
		return nil, 0, err
	}
	rows, err := st.Rows(ctx, results, store.Query{Where: expr.Eq("run_id", runID),
		Order: []expr.Order{expr.Asc("position")}})
	if err != nil {
		return nil, 0, err
	}
	for _, r := range rows {
		ok, err := v.may(ctx, store.Str(r, "about"))
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			hidden++
			continue
		}
		x, err := resultOf(r)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, x)
	}
	return out, hidden, nil
}

// Cancel stops a run. The question being asked right now still gets its result.
func (s *Service) Cancel(ctx context.Context, tenant, id string) (*pb.Run, error) {
	run, err := s.Run(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	if err := decides(ctx, tenant, run.Namespace); err != nil || run.State != pb.RunState_RUN_STATE_RUNNING {
		return run, err
	}
	hctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, err
	}
	if _, err := st.Update(hctx, runs, expr.Eq("id", id), "", store.Row{"state": cancelled}); err != nil {
		return nil, err
	}
	return s.Run(ctx, tenant, id)
}

// Correct puts a person's verdict on a result, or takes it back when it is unspecified.
func (s *Service) Correct(ctx context.Context, tenant string, m *pb.CorrectVerdictRequest) (*pb.Result, error) {
	if utf8.RuneCountInString(m.Note) > maxExpected {
		return nil, fault.Invalid("a note has at most %d characters", maxExpected)
	}
	if _, ok := pb.Verdict_name[int32(m.Verdict)]; !ok || m.Verdict == pb.Verdict_VERDICT_NOT_GRADED {
		return nil, fault.Invalid("a verdict is right, partly or wrong")
	}
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, err
	}
	var out *pb.Result
	err = st.Exclusive(ctx, "result "+m.ResultId, func(ctx context.Context) error {
		run, res, err := seen(ctx, st, sees(tenant), m.ResultId)
		if err != nil {
			return err
		}
		if err := decides(ctx, tenant, store.Str(run, "target")); err != nil {
			return err
		}
		out = res
		if !out.Done {
			return fault.Invalid("the question has no result yet")
		}
		out.Correction, out.Verdict = nil, out.Graded
		if m.Verdict != pb.Verdict_VERDICT_UNSPECIFIED {
			out.Correction = &pb.Correction{Verdict: m.Verdict, Note: strings.TrimSpace(m.Note), By: m.Author,
				At: timestamppb.Now()}
			out.Verdict = m.Verdict
		}
		body, err := toJSON(out)
		if err != nil {
			return err
		}
		_, err = st.Update(ctx, results, expr.Eq("id", out.Id), "", store.Row{"body": body,
			"verdict": out.Verdict.String(), "corrected": out.Correction != nil && out.Verdict != out.Graded})
		return err
	})
	return out, err
}

// seen reads one result with the row of its run when the caller may see it.
func seen(ctx context.Context, st *store.Store, v *sight, id string) (store.Row, *pb.Result, error) {
	missing := fault.NotFound("there is no result %s", id)
	r, err := st.Get(ctx, results, id)
	if err != nil || r == nil {
		return nil, nil, errors.Join(err, missing)
	}
	run, err := runRow(ctx, st, v, store.Str(r, "run_id"))
	if errors.Is(err, fault.ErrNotFound) {
		return nil, nil, missing
	}
	if err != nil {
		return nil, nil, err
	}
	if ok, err := v.may(ctx, store.Str(r, "about")); err != nil || !ok {
		return nil, nil, errors.Join(err, missing)
	}
	out, err := resultOf(r)
	return run, out, err
}

// sweep closes the open questions of a run whose job died or is gone, once the run stood still for a while. A crashed
// worker leaves such questions, and without this the run would never end.
func (s *Service) sweep(ctx context.Context, st *store.Store, tenant string, run store.Row, now *pb.Run) (
	int, error) {
	id := store.Str(run, "id")
	last, err := st.Aggregate(ctx, results, expr.Eq("run_id", id), store.Agg{Fn: "max", Col: "finished_at"})
	if err != nil {
		return 0, err
	}
	at := stamp(run["created_at"])
	if t := stamp(last[0]); t != nil {
		at = t
	}
	if time.Since(at.AsTime()) < quiet || !s.due(id, time.Now()) {
		return 0, nil
	}
	open, err := st.Rows(ctx, results, store.Query{Where: expr.And(expr.Eq("run_id", id), expr.Eq("done", false))})
	if err != nil {
		return 0, err
	}
	target, n := scope.Scope{Tenant: tenant, Namespace: store.Str(run, "target")}, 0
	for _, r := range open {
		lost, err := s.lost(ctx, target, store.Str(r, "id"))
		if err != nil {
			return n, err
		}
		if !lost {
			continue
		}
		res, err := resultOf(r)
		if err != nil {
			return n, err
		}
		gone := failed("the work on this question was lost")
		if err := closeResult(ctx, st, now, res, gone); err != nil {
			return n, err
		}
		n++
	}
	if n > 0 {
		slog.Warn("closed lost questions of an answer test run", "run", id, "questions", n)
	}
	return n, nil
}

// due says whether it is time to look for the lost questions of a run, and notes that it is done now. A run that only
// waits in the queue also stands still, and looking up each of its jobs on every page would be slow.
func (s *Service) due(run string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.swept[run]) < quiet {
		return false
	}
	maps.DeleteFunc(s.swept, func(_ string, at time.Time) bool { return now.Sub(at) >= quiet })
	if s.swept == nil {
		s.swept = map[string]time.Time{}
	}
	s.swept[run] = now
	return true
}

// lost says whether the job of a result will never finish it.
func (s *Service) lost(ctx context.Context, target scope.Scope, result string) (bool, error) {
	id, err := s.Jobs.Find(ctx, target, JobKind, result)
	if errors.Is(err, jobs.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	j, err := s.Jobs.Get(ctx, target.Tenant, id)
	return j.State == jobs.Dead || j.State == jobs.Done, err
}

// closeResult writes what became of a question, once: a result that is already done stays as it is. An answer that
// quotes a deleted source is written without its words.
func closeResult(ctx context.Context, st *store.Store, run *pb.Run, res *pb.Result, got *outcome) error {
	res.Answer, res.Checks, res.Graded, res.Tries = got.answer, got.checks, got.verdict, got.tries
	res.Error = got.err
	byModel := false
	for _, c := range got.checks {
		byModel = byModel || c.ByModel
	}
	closed := false
	err := st.Exclusive(ctx, "sources "+run.Namespace, func(ctx context.Context) error {
		late, err := deleted(ctx, st, run, got.docs)
		if err != nil {
			return err
		}
		if late {
			wordless(res)
			got.docs = nil
		}
		body, err := toJSON(res)
		if err != nil {
			return err
		}
		n, err := st.Update(ctx, results, expr.And(expr.Eq("id", res.Id), expr.Eq("done", false)), "", store.Row{
			"done": true, "verdict": got.verdict.String(), "by_model": byModel, "spend": res.SpendUsd + got.spend,
			"body": body, "finished_at": bitemporal.Today()})
		if err != nil || n == 0 {
			return err
		}
		rows := make([]store.Row, len(got.docs))
		for i, d := range got.docs {
			rows[i] = store.Row{"result_id": res.Id, "run_id": res.RunId, "target": run.Namespace, "doc_id": d}
		}
		closed = true
		return st.InsertMany(ctx, quotes, rows)
	})
	if err == nil && closed {
		telemetry.Count("argus.answertests.questions", 1, map[string]string{"verdict": verdictWord(got.verdict)})
	}
	return err
}

// verdictWord is a verdict in small letters, such as not_graded.
func verdictWord(v pb.Verdict) string {
	return strings.ToLower(strings.TrimPrefix(v.String(), "VERDICT_"))
}

// deleted says whether one of the sources of an answer is deleted. The question may have been asked before that, and a
// run over what was known earlier, or a search that is behind, still finds a source that is long gone.
func deleted(ctx context.Context, st *store.Store, run *pb.Run, docs []string) (bool, error) {
	if len(docs) == 0 {
		return false, nil
	}
	rows, err := st.Rows(ctx, removed, store.Query{Limit: 1, Where: expr.And(expr.Eq("target", run.Namespace),
		expr.In("doc_id", docs...))})
	return len(rows) > 0, err
}

// wordless takes the words of an answer out of a result, and the reasons of a model that may repeat them.
func wordless(res *pb.Result) {
	res.Answer = &pb.Answer{Status: res.Answer.GetStatus(), Writer: res.Answer.GetWriter(), Erased: true}
	for _, c := range res.Checks {
		if c.ByModel {
			c.Reason = ""
		}
	}
}

// Returned forgets that sources of a namespace were deleted, because they are there again.
func (s *Service) Returned(ctx context.Context, sc scope.Scope, docs []string) error {
	ctx, st, err := s.home(ctx, sc.Tenant)
	if err != nil || len(docs) == 0 {
		return err
	}
	_, err = st.Delete(ctx, removed, expr.And(expr.Eq("target", sc.Namespace), expr.In("doc_id", docs...)))
	return err
}

// Erase removes the words of the answers that quote deleted sources of a namespace. Their verdicts stay. It also
// remembers the sources, for the answers that are under way.
func (s *Service) Erase(ctx context.Context, sc scope.Scope, docs []string) error {
	ctx, st, err := s.home(ctx, sc.Tenant)
	if err != nil || len(docs) == 0 {
		return err
	}
	where := expr.And(expr.Eq("target", sc.Namespace), expr.In("doc_id", docs...))
	var rows []store.Row
	err = st.Exclusive(ctx, "sources "+sc.Namespace, func(ctx context.Context) error {
		if _, err := st.Delete(ctx, removed, where); err != nil {
			return err
		}
		gone := make([]store.Row, len(docs))
		for i, d := range docs {
			gone[i] = store.Row{"target": sc.Namespace, "doc_id": d}
		}
		if err := st.InsertMany(ctx, removed, gone); err != nil {
			return err
		}
		rows, err = st.Rows(ctx, quotes, store.Query{Where: where})
		return err
	})
	if err != nil {
		return err
	}
	for _, q := range rows {
		if err := eraseResult(ctx, st, store.Str(q, "result_id")); err != nil {
			return err
		}
		if _, err := st.Delete(ctx, quotes, expr.Eq("id", q["id"])); err != nil {
			return err
		}
	}
	return nil
}

// eraseResult takes the words out of a stored result.
func eraseResult(ctx context.Context, st *store.Store, id string) error {
	return st.Exclusive(ctx, "result "+id, func(ctx context.Context) error {
		r, err := st.Get(ctx, results, id)
		if err != nil || r == nil {
			return err
		}
		res, err := resultOf(r)
		if err != nil {
			return err
		}
		wordless(res)
		body, err := toJSON(res)
		if err != nil {
			return err
		}
		_, err = st.Update(ctx, results, expr.Eq("id", id), "", store.Row{"body": body})
		return err
	})
}

// author is who a message names, a person when it does not say.
func author(by *commonv1.Author, fallback string) *commonv1.Author {
	if by.GetId() != "" {
		return by
	}
	return &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: fallback}
}
