// Package answertests is the answer tests domain: datasets of questions with what a right answer looks like, runs of a
// dataset against a namespace, and comparisons of two runs.
//
// A dataset belongs to a tenant, so everything is kept in the tenant's default namespace. A run names the namespace it
// tests. It files one job per question in that namespace. A worker asks the question (Answerer), checks the answer
// without a model, and lets a model grade what is left (Grader). The three are ports, so each has a fake in the tests
// and another way to answer or grade can take the place of core's.
package answertests

import (
	"bytes"
	"context"
	"embed"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1/answertestsv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Asked is one question put to a namespace, which is the scope of the call's context. AsOf is a day and KnownAt an
// instant, each empty for now.
type Asked struct {
	Text     string
	AsOf     string
	KnownAt  string
	UseModel bool
	Models   *commonv1.Models
	Run      string  // the run whose budget pays for a model
	Budget   float64 // in dollars
	Options  *pb.AskOptions
}

// Reply is an answer, the documents it quotes and what it cost.
type Reply struct {
	Answer   *pb.Answer
	Docs     []string
	SpendUSD float64
}

// Answerer answers questions the way a user of the namespace gets them answered.
type Answerer interface {
	Answer(ctx context.Context, q Asked) (*Reply, error)
	// Check refuses a namespace that does not exist with fault.ErrNotFound, and options that no question can be asked
	// with, which is fault.ErrInvalid.
	Check(ctx context.Context, target scope.Scope, o *pb.AskOptions) error
}

// Found is one result of a search: a passage with its text, or a fact.
type Found = pb.Citation

// Searcher searches the way Ask looks for what it answers from.
type Searcher interface {
	// With returns a context in which the namespace has the settings of a preset, and what a question is then searched
	// with and given. An empty preset is the settings of now.
	With(ctx context.Context, preset string) (context.Context, *pb.PresetTried, error)
	// Find lists the results of one kind, fact or passage, the best first.
	Find(ctx context.Context, text, asOf, kind string) ([]*Found, error)
}

// Querier runs a SPARQL query over the graph of the context's scope and returns its rows as text, sorted. A query that
// does not parse is fault.ErrInvalid.
type Querier interface {
	Rows(ctx context.Context, query, asOf, knownAt string) ([]string, error)
}

// Sheet is what a grader reads: the question, the answer, and what is expected of it.
type Sheet struct {
	Run        string
	Question   string
	Answer     string
	Expected   string
	Statements []string
	Models     *commonv1.Models
	BudgetUSD  float64
}

// Marks are a grader's verdicts: one for the expected answer, when there is one, and one per statement.
type Marks struct {
	Answer     *pb.CheckResult
	Statements []*pb.CheckResult
	SpendUSD   float64
}

// Grader grades answers with a model.
type Grader interface {
	// Model names the model that would grade in the context's scope, empty when none may.
	Model(ctx context.Context, models *commonv1.Models) string
	Grade(ctx context.Context, s Sheet) (*Marks, error)
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home     *store.Store
	Jobs     jobs.Store
	Answerer Answerer
	Querier  Querier
	Grader   Grader
	Searcher Searcher

	mu    sync.Mutex
	swept map[string]time.Time // when lost questions of a run were last looked for
}

// home is the store that holds a tenant's tests, and a context that reads the present.
func (s *Service) home(ctx context.Context, tenant string) (context.Context, *store.Store, error) {
	sc, err := scope.New(tenant, scope.DefaultNamespace)
	if err != nil {
		return ctx, nil, fault.Invalid("%s", err.Error())
	}
	st, err := s.Home.For(ctx, sc)
	return store.Live(ctx), st, err
}

// acting is ctx with who writes.
func acting(ctx context.Context, st *store.Store, by *commonv1.Author) context.Context {
	kind := "human"
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		kind = "agent"
	}
	return st.Acting(ctx, kind, by.GetId(), "answer tests", false)
}

// sight answers which namespaces of a tenant the caller may ask in, once per namespace.
type sight struct {
	tenant string
	known  map[string]bool
}

// sees makes the sight of a call.
func sees(tenant string) *sight {
	return &sight{tenant: tenant, known: map[string]bool{"": true}}
}

// may says whether the caller may ask in a namespace. The empty one stands for everybody in the tenant.
func (v *sight) may(ctx context.Context, namespace string) (bool, error) {
	if ok, hit := v.known[namespace]; hit {
		return ok, nil
	}
	ok, _, err := access.May(ctx, access.AskQuery, access.Resource{Tenant: v.tenant, Namespace: namespace})
	if err == nil {
		v.known[namespace] = ok
	}
	return ok, err
}

// decides refuses a caller who may not review in the namespace of a run.
func decides(ctx context.Context, tenant, namespace string) error {
	ok, _, err := access.May(ctx, access.ReviewDecide, access.Resource{Tenant: tenant, Namespace: namespace})
	if err == nil && !ok {
		err = fault.Forbidden("you may not review in %s, where this run asked its questions", namespace)
	}
	return err
}

// The checks that need no model, and how the checks of a question add up to its verdict.

// The names of the checks, and the status of an answer that says it has none.
const (
	checkAnswer    = "answer"
	checkStatement = "statement"
	checkFact      = "fact"
	checkUnknown   = "unknown"
	checkSparql    = "sparql"
	checkSource    = "source"
	statusNone     = "none"
)

// asks says whether a question is put to Ask: one that has only a query is not.
func asks(c *pb.Checks) bool {
	return c.GetUnknown() || c.GetAnswer() != "" || len(c.GetStatements()) > 0 || len(c.GetFacts()) > 0 ||
		c.GetSource() != ""
}

// rank orders the verdicts from good to bad, -1 for what is none.
func rank(v pb.Verdict) int {
	return slices.Index([]pb.Verdict{pb.Verdict_VERDICT_RIGHT, pb.Verdict_VERDICT_PARTLY, pb.Verdict_VERDICT_WRONG}, v)
}

// overall is the worst verdict of the checks. A question is only right when every check was graded.
func overall(checks []*pb.CheckResult) pb.Verdict {
	worst, open := 0, len(checks) == 0
	for _, c := range checks {
		worst, open = max(worst, rank(c.Verdict)), open || rank(c.Verdict) < 0
	}
	if worst == 0 && open {
		return pb.Verdict_VERDICT_NOT_GRADED
	}
	return pb.Verdict_VERDICT_RIGHT + pb.Verdict(worst)
}

// passed is right or wrong.
func passed(ok bool) pb.Verdict {
	if ok {
		return pb.Verdict_VERDICT_RIGHT
	}
	return pb.Verdict_VERDICT_WRONG
}

// plainChecks runs the checks that read the answer without a model.
func plainChecks(c *pb.Checks, a *pb.Answer) []*pb.CheckResult {
	var out []*pb.CheckResult
	if c.Unknown {
		ok := a.Status == statusNone
		why := "argus gave an answer"
		if ok {
			why = "argus said it does not know"
		}
		out = append(out, &pb.CheckResult{Check: checkUnknown, Expected: "argus does not know", Verdict: passed(ok),
			Reason: why})
	}
	for _, f := range c.Facts {
		at := slices.IndexFunc(a.Citations, func(x *pb.Citation) bool { return cites(x, f) })
		why := "the answer does not cite it"
		if at >= 0 {
			why = "the answer cites it"
		}
		out = append(out, &pb.CheckResult{Check: checkFact, Expected: factText(f), Verdict: passed(at >= 0),
			Reason: why})
	}
	if c.Source != "" {
		ok := slices.ContainsFunc(a.Citations, func(x *pb.Citation) bool { return says(x.Text+" "+x.Quote, c.Source) })
		why := "no source that the answer quotes says it"
		if ok {
			why = "a source that the answer quotes says it"
		}
		out = append(out, &pb.CheckResult{Check: checkSource, Expected: c.Source, Verdict: passed(ok), Reason: why})
	}
	return out
}

// says tells whether a text holds some words as they stand, whatever its spaces and capitals.
func says(text, words string) bool {
	return strings.Contains(textutil.Fold(strings.Join(strings.Fields(text), " ")),
		textutil.Fold(strings.Join(strings.Fields(words), " ")))
}

// wordChecks gives one verdict to every check that needs a model.
func wordChecks(c *pb.Checks, v pb.Verdict, why string) []*pb.CheckResult {
	var out []*pb.CheckResult
	if c.Answer != "" {
		out = append(out, &pb.CheckResult{Check: checkAnswer, Expected: c.Answer, Verdict: v, Reason: why})
	}
	for _, x := range c.Statements {
		out = append(out, &pb.CheckResult{Check: checkStatement, Expected: x, Verdict: v, Reason: why})
	}
	return out
}

// factText writes an expected fact, with "any" for what it leaves open.
func factText(f *pb.Fact) string {
	parts := []string{f.Subject, f.Property, f.Value}
	for i, p := range parts {
		if p == "" {
			parts[i] = "any"
		}
	}
	return strings.Join(parts, " | ")
}

// cites says whether a citation is an expected fact.
func cites(c *pb.Citation, f *pb.Fact) bool {
	property := f.Property == "" || plain(f.Property) == plain(c.Property) || plain(f.Property) == plain(c.PropertyId)
	return c.Kind == checkFact && !c.Denied && property && textutil.ValueKey(f.Value) == textutil.ValueKey(c.Value) &&
		(f.Subject == "" || plain(f.Subject) == plain(c.Subject))
}

// plain reduces a name to its letters and digits in lower case, so that writing it a little differently does not
// matter. A plus or a hash after a letter stays, as in C++ and C#.
func plain(s string) string {
	var b strings.Builder
	last := ' '
	for _, r := range strings.ToLower(s) {
		sign := (r == '+' || r == '#') && (unicode.IsLetter(last) || last == r)
		if unicode.IsLetter(r) || unicode.IsDigit(r) || sign {
			b.WriteRune(r)
		}
		last = r
	}
	return b.String()
}

// sparql runs the query of a question and compares its rows. The rows that came back are not kept, because nothing
// says which sources they rest on when one is deleted later.
func (s *Service) sparql(ctx context.Context, run *pb.Run, q *pb.Question) (*pb.CheckResult, error) {
	want := spaced(q.Checks.Sparql.Rows)
	out := &pb.CheckResult{Check: checkSparql, Expected: strings.Join(want, "\n")}
	got, err := s.Querier.Rows(ctx, q.Checks.Sparql.Query, q.AsOf, knownAt(run))
	if errors.Is(err, fault.ErrInvalid) {
		out.Verdict, out.Reason = pb.Verdict_VERDICT_NOT_GRADED, "the query cannot be run: "+err.Error()
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	got = spaced(got)
	hit := 0
	for _, w := range want {
		if slices.Contains(got, w) {
			hit++
		}
	}
	out.Verdict = passed(hit == len(want) && len(got) == len(want))
	out.Reason = fmt.Sprintf("%d of %d expected rows came back, and %d others", hit, len(want), len(got)-hit)
	return out, nil
}

// spaced is rows with the values of each joined by " | ", however a person spaced them, sorted and without doubles.
func spaced(rows []string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		cells := strings.Split(r, "|")
		for j, c := range cells {
			cells[j] = strings.TrimSpace(c)
		}
		out[i] = strings.Join(cells, " | ")
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Comparing two runs of a dataset: which answers got worse, which better.

// comparable refuses two runs whose verdicts do not mean the same, because different models graded them.
func comparable(a, b *pb.Run) error {
	if a.GraderModel != "" && b.GraderModel != "" && a.GraderModel != b.GraderModel {
		return fault.Invalid("the runs were graded by different models (%s and %s), so their verdicts cannot be "+
			"compared", a.GraderModel, b.GraderModel)
	}
	return nil
}

// Compare pairs the results of two runs by question.
func (s *Service) Compare(ctx context.Context, tenant, beforeID, afterID string) (*pb.CompareRunsResponse, error) {
	out := &pb.CompareRunsResponse{}
	var err error
	if out.Before, err = s.Run(ctx, tenant, beforeID); err != nil {
		return nil, err
	}
	if out.After, err = s.Run(ctx, tenant, afterID); err != nil {
		return nil, err
	}
	if out.Before.DatasetId != out.After.DatasetId {
		return nil, fault.Invalid("the runs are of different datasets")
	}
	if err := comparable(out.Before, out.After); err != nil {
		return nil, err
	}
	before, _, err := s.Results(ctx, tenant, beforeID)
	if err != nil {
		return nil, err
	}
	after, hidden, err := s.Results(ctx, tenant, afterID)
	if err != nil {
		return nil, err
	}
	out.Hidden = int32(hidden)
	was := map[string]*pb.Result{}
	for _, r := range before {
		was[r.Question.Id] = r
	}
	for _, r := range after {
		b := was[r.Question.Id]
		if b == nil {
			out.OnlyAfter++
			continue
		}
		delete(was, r.Question.Id)
		place(out, &pb.Pair{Before: b, After: r})
	}
	out.OnlyBefore = int32(len(was))
	return out, nil
}

// place puts a pair where it belongs.
func place(out *pb.CompareRunsResponse, p *pb.Pair) {
	b, a := rank(p.Before.Verdict), rank(p.After.Verdict)
	switch {
	case a < 0 || b < 0 || !sameQuestion(p.Before.Question, p.After.Question):
		out.Unclear = append(out.Unclear, p)
	case a > b:
		out.Worse = append(out.Worse, p)
	case a < b:
		out.Better = append(out.Better, p)
	default:
		out.Same = append(out.Same, p)
	}
}

// Datasets and their questions: writing, listing and checking them.

// The limits of a dataset. The text limit is the one of Ask.
const (
	maxQuestions  = 1000
	maxName       = 200
	maxText       = 600
	maxExpected   = 4000
	maxStatements = 20
	maxFacts      = 20
	maxTags       = 10
	maxQuery      = 4000
	maxRows       = 20000 // characters in all
)

// datasetOf reads a dataset row.
func datasetOf(r store.Row) *pb.Dataset {
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if store.Str(r, "author_kind") == "agent" {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &pb.Dataset{Id: store.Str(r, "id"), Name: store.Str(r, "name"), Description: store.Str(r, "description"),
		CreatedAt: bitemporal.Stamp(r["created_at"]), By: &commonv1.Author{Kind: kind, Id: store.Str(r, "author")},
		OnlyIn: store.Str(r, "only_in")}
}

// dataset reads a dataset's row, or fault.ErrNotFound.
func dataset(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	r, err := st.Get(ctx, datasets, id)
	if err == nil && r == nil {
		err = fault.NotFound("there is no dataset %s", id)
	}
	return r, err
}

// PutDataset creates a dataset, or renames and describes the one with the id.
func (s *Service) PutDataset(ctx context.Context, tenant string, d *pb.Dataset) (*pb.Dataset, error) {
	name, about := strings.TrimSpace(d.GetName()), strings.TrimSpace(d.GetDescription())
	if name == "" || utf8.RuneCountInString(name) > maxName || utf8.RuneCountInString(about) > maxExpected {
		return nil, fault.Invalid("a dataset needs a name of at most %d characters", maxName)
	}
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, err
	}
	ctx, id := acting(ctx, st, d.GetBy()), d.GetId()
	vals := store.Row{"name": name, "description": about}
	if id != "" {
		n, err := st.Update(ctx, datasets, expr.Eq("id", id), "", vals)
		if err == nil && n == 0 {
			err = fault.NotFound("there is no dataset %s", id)
		}
		if err != nil {
			return nil, err
		}
	} else {
		kind := "human"
		if d.GetBy().GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
			kind = "agent"
		}
		vals["author_kind"], vals["author"] = kind, d.GetBy().GetId()
		if d.GetOnlyIn() != "" {
			vals["only_in"] = d.GetOnlyIn()
		}
		if id, err = st.Insert(ctx, datasets, vals); err != nil {
			return nil, err
		}
	}
	r, err := dataset(ctx, st, id)
	if err != nil {
		return nil, err
	}
	out := datasetOf(r)
	n, err := st.Count(ctx, questions, expr.Eq("dataset_id", id))
	out.Questions = int32(n)
	return out, err
}

// Datasets lists the datasets of a namespace by name: those that all namespaces of the tenant share, and its own. Each
// has its newest run that the caller may see.
func (s *Service) Datasets(ctx context.Context, sc scope.Scope) ([]*pb.Dataset, error) {
	ctx, st, err := s.home(ctx, sc.Tenant)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, datasets, store.Query{Where: expr.Or(expr.IsNull("only_in"),
		expr.Eq("only_in", sc.Namespace)), Order: []expr.Order{expr.Asc("name"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	counts, err := st.GroupBy(ctx, questions, nil, "dataset_id")
	if err != nil {
		return nil, err
	}
	n := map[any]int64{}
	for _, c := range counts {
		n[c.Keys[0]] = c.N
	}
	last, err := s.lastRuns(ctx, st, sc.Tenant)
	if err != nil {
		return nil, err
	}
	out := make([]*pb.Dataset, len(rows))
	for i, r := range rows {
		out[i] = datasetOf(r)
		out[i].Questions, out[i].LastRun = int32(n[out[i].Id]), last[out[i].Id]
	}
	return out, nil
}

// DeleteDataset removes a dataset with everything under it, and says how many questions and runs that was.
func (s *Service) DeleteDataset(ctx context.Context, tenant, id string, by *commonv1.Author) (qs, rs int, err error) {
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return 0, 0, err
	}
	if _, err := dataset(ctx, st, id); err != nil {
		return 0, 0, err
	}
	if err := wholly(ctx, st, sees(tenant), id); err != nil {
		return 0, 0, err
	}
	return drop(acting(ctx, st, by), st, id)
}

// Leave deletes the datasets that belong to a namespace, which is about to be erased.
func (s *Service) Leave(ctx context.Context, sc scope.Scope) error {
	ctx, st, err := s.home(ctx, sc.Tenant)
	if err != nil {
		return err
	}
	rows, err := st.Rows(ctx, datasets, store.Query{Where: expr.Eq("only_in", sc.Namespace), Cols: []string{"id"}})
	if err != nil {
		return err
	}
	for _, r := range rows {
		if _, _, err := drop(ctx, st, store.Str(r, "id")); err != nil {
			return err
		}
	}
	return nil
}

// Forget deletes the runs that asked in a namespace that was erased, with their answers, and the list of its deleted
// sources. The questions stay, since they can be asked in other namespaces.
func (s *Service) Forget(ctx context.Context, sc scope.Scope) error {
	ctx, st, err := s.home(ctx, sc.Tenant)
	if err != nil {
		return err
	}
	return st.InTx(ctx, func(ctx context.Context) error {
		asked, err := st.Rows(ctx, runs, store.Query{Where: expr.Eq("target", sc.Namespace), Cols: []string{"id"}})
		if err != nil {
			return err
		}
		for _, r := range asked {
			if err := dropRun(ctx, st, store.Str(r, "id")); err != nil {
				return err
			}
		}
		_, err = st.Delete(ctx, removed, expr.Eq("target", sc.Namespace))
		return err
	})
}

// EraseTenant deletes everything of a tenant, with the versions of its questions and the list of its deleted sources.
func (s *Service) EraseTenant(ctx context.Context, tenant string) error {
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return err
	}
	return st.Clear(ctx)
}

// drop deletes a dataset with its questions and runs, and counts those.
func drop(ctx context.Context, st *store.Store, id string) (qs, rs int, err error) {
	err = st.InTx(ctx, func(ctx context.Context) error {
		mine, err := st.Rows(ctx, runs, store.Query{Where: expr.Eq("dataset_id", id), Cols: []string{"id"}})
		if err != nil {
			return err
		}
		for _, r := range mine {
			if err := dropRun(ctx, st, store.Str(r, "id")); err != nil {
				return err
			}
		}
		rs = len(mine)
		if qs, err = st.Delete(ctx, questions, expr.Eq("dataset_id", id)); err != nil {
			return err
		}
		_, err = st.Delete(ctx, datasets, expr.Eq("id", id))
		return err
	})
	return qs, rs, err
}

// wholly refuses when a dataset has questions or runs that the caller may not see, so nobody deletes what they do not
// know of.
func wholly(ctx context.Context, st *store.Store, v *sight, id string) error {
	mine, err := st.Rows(ctx, runs, store.Query{Where: expr.Eq("dataset_id", id), Cols: []string{"id"}})
	if err != nil {
		return err
	}
	ids := make([]string, len(mine))
	for i, r := range mine {
		ids[i] = store.Str(r, "id")
	}
	for _, x := range []struct {
		t     *store.Table
		col   string
		where expr.Expr
	}{{questions, "about", expr.Eq("dataset_id", id)}, {runs, "target", expr.Eq("dataset_id", id)},
		{results, "about", expr.In("run_id", ids...)}} {
		rows, err := st.Rows(ctx, x.t, store.Query{Where: x.where, Cols: []string{x.col}})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if ok, err := v.may(ctx, store.Str(r, x.col)); err != nil || !ok {
				return errors.Join(err, fault.Forbidden("the dataset has %s about a namespace you may not ask "+
					"in, so you cannot delete it", x.t.Name))
			}
		}
	}
	return nil
}

// questionOf reads a question row.
func questionOf(r store.Row) (*pb.Question, error) {
	q := &pb.Question{}
	if err := store.FromJSON(r["body"], q); err != nil {
		return nil, err
	}
	q.Id, q.DatasetId, q.About = store.Str(r, "id"), store.Str(r, "dataset_id"), store.Str(r, "about")
	q.CreatedAt = bitemporal.Stamp(r["created_at"])
	return q, nil
}

// Questions lists the questions of a dataset that the caller may see, in order, and counts the others.
func (s *Service) Questions(ctx context.Context, tenant, id string) (out []*pb.Question, hidden int, err error) {
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, 0, err
	}
	if _, err := dataset(ctx, st, id); err != nil {
		return nil, 0, err
	}
	rows, err := st.Rows(ctx, questions, store.Query{Where: expr.Eq("dataset_id", id),
		Order: []expr.Order{expr.Asc("position"), expr.Asc("id")}})
	if err != nil {
		return nil, 0, err
	}
	v := sees(tenant)
	for _, r := range rows {
		ok, err := v.may(ctx, store.Str(r, "about"))
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			hidden++
			continue
		}
		q, err := questionOf(r)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, q)
	}
	return out, hidden, nil
}

// PutQuestions adds questions to a dataset and replaces those that carry an id, all or none.
func (s *Service) PutQuestions(ctx context.Context, tenant, id string, qs []*pb.Question, by *commonv1.Author) (
	[]*pb.Question, error) {
	if len(qs) == 0 {
		return nil, fault.Invalid("there is no question to save")
	}
	v := sees(tenant)
	for i, q := range qs {
		if err := tidy(q); err != nil {
			return nil, fault.Invalid("question %d: %s", i+1, err.Error())
		}
		if ok, err := v.may(ctx, q.About); err != nil || !ok {
			return nil, errors.Join(err, fault.Forbidden("question %d: you may not ask in %s", i+1, q.About))
		}
	}
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, err
	}
	ctx = acting(ctx, st, by)
	err = st.Exclusive(ctx, "dataset "+id, func(ctx context.Context) error {
		if _, err := dataset(ctx, st, id); err != nil {
			return err
		}
		had, err := st.Rows(ctx, questions, store.Query{Where: expr.Eq("dataset_id", id),
			Order: []expr.Order{expr.Asc("position")}})
		if err != nil {
			return err
		}
		return save(ctx, st, v, id, had, qs)
	})
	return qs, err
}

// save writes checked questions into a dataset that holds had.
func save(ctx context.Context, st *store.Store, v *sight, id string, had []store.Row, qs []*pb.Question) error {
	old, next, fresh := map[string]store.Row{}, int64(0), []store.Row{}
	for _, r := range had {
		old[store.Str(r, "id")], next = r, store.Int(r, "position")+1
	}
	var made []*pb.Question
	for _, q := range qs {
		q.DatasetId = id
		body, err := store.ToJSON(q)
		if err != nil {
			return err
		}
		vals := store.Row{"about": q.About, "body": body}
		if q.Id == "" {
			vals["dataset_id"], vals["position"] = id, next
			next++
			fresh, made = append(fresh, vals), append(made, q)
			continue
		}
		was := old[q.Id]
		if ok, err := v.may(ctx, store.Str(was, "about")); err != nil || !ok || was == nil {
			return errors.Join(err, fault.NotFound("there is no question %s in this dataset", q.Id))
		}
		q.CreatedAt = bitemporal.Stamp(was["created_at"])
		if _, err := st.Update(ctx, questions, expr.Eq("id", q.Id), "", vals); err != nil {
			return err
		}
	}
	if len(had)+len(fresh) > maxQuestions {
		return fault.Invalid("a dataset holds at most %d questions", maxQuestions)
	}
	if err := st.InsertMany(ctx, questions, fresh); err != nil {
		return err
	}
	for i, r := range fresh {
		made[i].Id, made[i].CreatedAt = store.Str(r, "id"), bitemporal.Stamp(r["created_at"])
	}
	return nil
}

// DeleteQuestions removes questions the caller may see. Earlier runs keep their own copy of them.
func (s *Service) DeleteQuestions(ctx context.Context, tenant, id string, ids []string, by *commonv1.Author) (
	int, error) {
	seen, _, err := s.Questions(ctx, tenant, id)
	if err != nil {
		return 0, err
	}
	for _, x := range ids {
		if !slices.ContainsFunc(seen, func(q *pb.Question) bool { return q.Id == x }) {
			return 0, fault.NotFound("there is no question %s in this dataset", x)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	ctx, st, err := s.home(ctx, tenant)
	if err != nil {
		return 0, err
	}
	return st.Delete(acting(ctx, st, by), questions, expr.In("id", ids...))
}

// tidy says what is wrong with a question. Its text stays as it was written.
func tidy(q *pb.Question) error {
	q.AsOf = strings.TrimSpace(q.AsOf)
	q.Tags = trimmed(q.Tags)
	if strings.TrimSpace(q.Text) == "" || utf8.RuneCountInString(q.Text) > maxText {
		return fault.Invalid("the text has 1 to %d characters", maxText)
	}
	if _, err := time.Parse(time.DateOnly, q.AsOf); q.AsOf != "" && err != nil {
		return fault.Invalid("as_of is a day such as 2026-03-01, not %q", q.AsOf)
	}
	if _, err := scope.New("default", q.About); q.About != "" && err != nil {
		return err
	}
	if len(q.Tags) > maxTags || slices.ContainsFunc(q.Tags, long) {
		return fault.Invalid("at most %d tags of %d characters", maxTags, maxText)
	}
	if q.Checks == nil {
		q.Checks = &pb.Checks{}
	}
	return errors.Join(tidyChecks(q.Checks), tidyQuery(q.Checks.Sparql))
}

// long says whether a short text, such as a name or a tag, is too long.
func long(s string) bool { return utf8.RuneCountInString(s) > maxText }

// tidyFacts trims expected facts and says what is wrong with them.
func tidyFacts(fs []*pb.Fact) error {
	for _, f := range fs {
		f.Subject, f.Property = strings.TrimSpace(f.Subject), strings.TrimSpace(f.Property)
		if f.Value = strings.TrimSpace(f.Value); f.Value == "" {
			return fault.Invalid("an expected fact needs a value")
		}
		if long(f.Subject) || long(f.Property) || long(f.Value) {
			return fault.Invalid("each part of a fact has at most %d characters", maxText)
		}
	}
	return nil
}

// tidyQuery says whether a query or its rows are too long.
func tidyQuery(q *pb.Sparql) error {
	if utf8.RuneCountInString(q.GetQuery()) > maxQuery ||
		utf8.RuneCountInString(strings.Join(q.GetRows(), "")) > maxRows {
		return fault.Invalid("a query has at most %d characters and its rows %d", maxQuery, maxRows)
	}
	return nil
}

// tidyChecks tidies the checks of a question and says what is wrong with them. The expected answer stays as it was
// written.
func tidyChecks(c *pb.Checks) error {
	c.Statements = trimmed(c.Statements)
	if c.Sparql != nil {
		c.Sparql.Query, c.Sparql.Rows = strings.TrimSpace(c.Sparql.Query), trimmed(c.Sparql.Rows)
		if c.Sparql.Query == "" {
			c.Sparql = nil
		}
	}
	if err := tidyFacts(c.Facts); err != nil {
		return err
	}
	if strings.TrimSpace(c.Answer) == "" {
		c.Answer = ""
	}
	c.Source = strings.TrimSpace(c.Source)
	return checkExpected(c)
}

// checkExpected says what is wrong with what the tidied checks of a question expect.
func checkExpected(c *pb.Checks) error {
	expects := c.Answer != "" || len(c.Statements) > 0 || len(c.Facts) > 0 || c.Source != ""
	if c.Unknown && expects {
		return fault.Invalid("a question argus should not be able to answer cannot expect an answer too")
	}
	if !expects && !c.Unknown && c.Sparql == nil {
		return fault.Invalid("it needs a check: an expected answer, a statement, a fact, a source, a query, or that " +
			"argus should not know")
	}
	if len(c.Statements) > maxStatements || len(c.Facts) > maxFacts {
		return fault.Invalid("at most %d statements and %d facts", maxStatements, maxFacts)
	}
	if utf8.RuneCountInString(c.Answer+c.Source+strings.Join(c.Statements, "")) > maxExpected {
		return fault.Invalid("what is expected has at most %d characters", maxExpected)
	}
	return nil
}

// trimmed is a list without blanks around or between its items.
func trimmed(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// The access actions of AnswerTestsService. Whoever reads the graph reads the tests, and changing or running them
// is a reviewer's work. Which namespaces a caller may test and see results of is asked in the service (sight).

// Calls are the procedures that the domain serves, each with the right it takes.
func (s *Service) Calls() []rpc.Mount {
	decide, read := access.ReviewDecide, access.OntologyRead
	return []rpc.Mount{
		rpc.Call(answertestsv1connect.AnswerTestsServicePutDatasetProcedure, decide,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.PutDatasetRequest) (*pb.Dataset, error) {
				return s.PutDataset(ctx, sc.Tenant, &pb.Dataset{Id: m.Id, Name: m.Name, Description: m.Description,
					OnlyIn: m.OnlyIn, By: rpc.By(ctx, m.Author)})
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceListDatasetsProcedure, read,
			rpc.In(func(ctx context.Context, sc scope.Scope, _ *pb.ListDatasetsRequest) (
				*pb.ListDatasetsResponse, error) {
				ds, err := s.Datasets(ctx, sc)
				return &pb.ListDatasetsResponse{Datasets: ds}, err
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceDeleteDatasetProcedure, decide,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.DeleteDatasetRequest) (
				*pb.DeleteDatasetResponse, error) {
				qs, rs, err := s.DeleteDataset(ctx, sc.Tenant, m.Id, rpc.By(ctx, m.Author))
				return &pb.DeleteDatasetResponse{Questions: int32(qs), Runs: int32(rs)}, err
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServicePutQuestionsProcedure, decide,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.PutQuestionsRequest) (
				*pb.PutQuestionsResponse, error) {
				qs, err := s.PutQuestions(ctx, sc.Tenant, m.DatasetId, m.Questions, rpc.By(ctx, m.Author))
				return &pb.PutQuestionsResponse{Questions: qs}, err
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceListQuestionsProcedure, read,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.ListQuestionsRequest) (
				*pb.ListQuestionsResponse, error) {
				qs, hidden, err := s.Questions(ctx, sc.Tenant, m.DatasetId)
				return &pb.ListQuestionsResponse{Questions: qs, Hidden: int32(hidden)}, err
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceDeleteQuestionsProcedure, decide,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.DeleteQuestionsRequest) (
				*pb.DeleteQuestionsResponse, error) {
				n, err := s.DeleteQuestions(ctx, sc.Tenant, m.DatasetId, m.Ids, rpc.By(ctx, m.Author))
				return &pb.DeleteQuestionsResponse{Deleted: int32(n)}, err
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceImportProcedure, decide,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.ImportRequest) (*pb.PutQuestionsResponse, error) {
				qs, err := parse(m.Filename, m.Data)
				if err != nil {
					return nil, err
				}
				qs, err = s.PutQuestions(ctx, sc.Tenant, m.DatasetId, qs, rpc.By(ctx, m.Author))
				return &pb.PutQuestionsResponse{Questions: qs}, err
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceStartRunProcedure, decide,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.StartRunRequest) (*pb.Run, error) {
				m.Author = rpc.By(ctx, m.Author)
				return s.StartRun(ctx, sc, m)
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceGetRunProcedure, read,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.GetRunRequest) (*pb.Run, error) {
				return s.Run(ctx, sc.Tenant, m.Id)
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceListRunsProcedure, read,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.ListRunsRequest) (*pb.ListRunsResponse, error) {
				rs, err := s.Runs(ctx, sc.Tenant, m.DatasetId, int(m.Limit))
				return &pb.ListRunsResponse{Runs: rs}, err
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceListResultsProcedure, read,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.ListResultsRequest) (
				*pb.ListResultsResponse, error) {
				rs, hidden, err := s.Results(ctx, sc.Tenant, m.RunId)
				return &pb.ListResultsResponse{Results: rs, Hidden: int32(hidden)}, err
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceCancelRunProcedure, decide,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.CancelRunRequest) (*pb.Run, error) {
				return s.Cancel(ctx, sc.Tenant, m.Id)
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceCompareRunsProcedure, read,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.CompareRunsRequest) (
				*pb.CompareRunsResponse, error) {
				return s.Compare(ctx, sc.Tenant, m.BeforeId, m.AfterId)
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceCorrectVerdictProcedure, decide,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.CorrectVerdictRequest) (*pb.Result, error) {
				m.Author = rpc.By(ctx, m.Author)
				return s.Correct(ctx, sc.Tenant, m)
			})),
		rpc.Call(answertestsv1connect.AnswerTestsServiceTryPresetsProcedure, read,
			rpc.In(func(ctx context.Context, sc scope.Scope, m *pb.TryPresetsRequest) (*pb.TryPresetsResponse, error) {
				return s.TryPresets(scope.With(ctx, sc), m)
			})),
	}
}

// Reading questions from a file. A CSV file has a header row that names its columns: question (needed), answer,
// statements, facts, source, unknown, as_of, tags and about. Several statements, facts or tags in one cell are on lines of
// their own. A fact is written "subject | property | value". A JSON file is a list of questions in the shape of the
// contract, or an object whose field questions is that list.

// maxFile is the largest file Import reads.
const maxFile = 5 << 20

// columns are the columns of a CSV file and the other names they go by.
var columns = map[string]string{"question": "question", "query": "question", "text": "question", "answer": "answer",
	"expected": "answer", "expected answer": "answer", "expected_answer": "answer", "statements": "statements",
	"assertions": "statements", "facts": "facts", "unknown": "unknown", "as_of": "as_of", "as of": "as_of",
	"tags": "tags", "about": "about", "source": "source", "quote": "source"}

// parse reads the questions of a file. Its name says which kind it is.
func parse(name string, data []byte) ([]*pb.Question, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	switch low := strings.ToLower(name); {
	case len(data) > maxFile:
		return nil, fault.Invalid("the file is over 5 MB")
	case strings.HasSuffix(low, ".csv"):
		return parseCSV(data)
	case strings.HasSuffix(low, ".json"):
		return parseJSON(data)
	}
	return nil, fault.Invalid("%s is neither a .csv nor a .json file", name)
}

// parseJSON reads a list of questions, bare or under "questions".
func parseJSON(data []byte) ([]*pb.Question, error) {
	var list []json.RawMessage
	if json.Unmarshal(data, &list) != nil {
		var held struct {
			Questions []json.RawMessage `json:"questions"`
		}
		if err := json.Unmarshal(data, &held); err != nil {
			return nil, fault.Invalid("the file is not a JSON list of questions: %s", err.Error())
		}
		list = held.Questions
	}
	out := make([]*pb.Question, len(list))
	for i, raw := range list {
		out[i] = &pb.Question{}
		if err := protojson.Unmarshal(raw, out[i]); err != nil {
			return nil, fault.Invalid("question %d: %s", i+1, err.Error())
		}
		out[i].Id = ""
	}
	return out, nil
}

// parseCSV reads the rows under a header.
func parseCSV(data []byte) ([]*pb.Question, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fault.Invalid("the file is not CSV: %s", err.Error())
	}
	if len(rows) == 0 {
		return nil, fault.Invalid("the file is empty")
	}
	at := map[string]int{}
	for i, h := range rows[0] {
		c, ok := columns[strings.ToLower(strings.TrimSpace(h))]
		if !ok {
			return nil, fault.Invalid("the column %q is not known. Known columns are question, answer, "+
				"statements, facts, source, unknown, as_of, tags and about", h)
		}
		at[c] = i
	}
	if _, ok := at["question"]; !ok {
		return nil, fault.Invalid("the first row must name the columns, and one must be question")
	}
	var out []*pb.Question
	for i, row := range rows[1:] {
		q, err := rowQuestion(at, row)
		if err != nil {
			return nil, fault.Invalid("row %d: %s", i+2, err.Error())
		}
		if q != nil {
			out = append(out, q)
		}
	}
	return out, nil
}

// rowQuestion reads one row, nil when it is blank.
func rowQuestion(at map[string]int, row []string) (*pb.Question, error) {
	if len(trimmed(row)) == 0 {
		return nil, nil
	}
	cell := func(c string) string {
		if i, ok := at[c]; ok && i < len(row) {
			return strings.TrimSpace(row[i])
		}
		return ""
	}
	q := &pb.Question{Text: cell("question"), AsOf: cell("as_of"), About: cell("about"),
		Tags: strings.Split(cell("tags"), "\n"), Checks: &pb.Checks{Answer: cell("answer"), Source: cell("source"),
			Statements: strings.Split(cell("statements"), "\n")}}
	switch strings.ToLower(cell("unknown")) {
	case "", "no", "false", "0":
	case "yes", "true", "1", "x":
		q.Checks.Unknown = true
	default:
		return nil, fault.Invalid("unknown is yes or no, not %q", cell("unknown"))
	}
	for _, line := range trimmed(strings.Split(cell("facts"), "\n")) {
		p := strings.Split(line, "|")
		if len(p) != 3 {
			return nil, fault.Invalid("a fact is written subject | property | value, not %q", line)
		}
		q.Checks.Facts = append(q.Checks.Facts, &pb.Fact{Subject: p[0], Property: p[1], Value: p[2]})
	}
	return q, nil
}

// The grader that asks a model, through the LLM Gateway. One call grades the expected answer and all statements.

// Step is the step of the LLM Gateway that grades, which settings and requests choose a model for.
const Step = "grade"

// ModelGrader grades with a model of the gateway. Ready says whether one may be used in the context's scope.
type ModelGrader struct {
	Gen   port.Generator
	Ready func(ctx context.Context) bool
}

// Model names the model that grades, empty when none may.
func (g ModelGrader) Model(ctx context.Context, models *commonv1.Models) string {
	if g.Gen == nil || !g.Ready(ctx) {
		return ""
	}
	return port.Settled(ctx, Step, models).GetModel()
}

// mark is one verdict in the model's answer.
type mark struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

// marks is the model's answer.
type marks struct {
	Expected   mark   `json:"expected"`
	Statements []mark `json:"statements"`
}

// gradeSchema is the JSON schema of the model's answer.
func gradeSchema() (*structpb.Struct, error) {
	one := map[string]any{"type": "object", "additionalProperties": false, "required": []any{"reason", "verdict"},
		"properties": map[string]any{"reason": map[string]any{"type": "string"},
			"verdict": map[string]any{"type": "string", "enum": []any{"right", "partly", "wrong"}}}}
	return structpb.NewStruct(map[string]any{"type": "object", "additionalProperties": false,
		"required": []any{"expected", "statements"}, "properties": map[string]any{"expected": one,
			"statements": map[string]any{"type": "array", "items": one}}})
}

// Grade grades an answer. An answer of the model that cannot be used leaves the checks ungraded, but still costs.
func (g ModelGrader) Grade(ctx context.Context, s Sheet) (*Marks, error) {
	user, err := json.Marshal(map[string]any{"question": s.Question, "answer": s.Answer, "expected": s.Expected,
		"statements": append([]string{}, s.Statements...)})
	if err != nil {
		return nil, err
	}
	schema, err := gradeSchema()
	if err != nil {
		return nil, err
	}
	spec := port.Resolve(ctx, Step, s.Models)
	call := &gatewayv1.CallContext{Step: Step, RunId: s.Run, BudgetUsd: s.BudgetUSD}
	if sc, ok := scope.From(ctx); ok {
		call.Scope = &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}
	}
	resp, err := g.Gen.Generate(ctx, &gatewayv1.GenerateRequest{Context: call, Model: spec,
		System: prompts.Text("answertests/grade"), MaxTokens: spec.GetMaxTokens(), OutputSchema: schema,
		Messages: []*gatewayv1.Message{{Role: "user",
			Content: []*gatewayv1.ContentPart{{Part: &gatewayv1.ContentPart_Text{Text: string(user)}}}}}})
	if err != nil {
		return nil, err
	}
	got, err := readMarks(resp, len(s.Statements))
	return sheetMarks(s, got, err, resp.GetUsage().GetCostUsd()), nil
}

// readMarks reads the model's answer and checks that it has a verdict for every statement.
func readMarks(resp *gatewayv1.GenerateResponse, statements int) (marks, error) {
	var out marks
	raw := []byte("{}")
	if st := resp.GetStructured(); st != nil {
		b, err := st.MarshalJSON()
		if err != nil {
			return out, err
		}
		raw = b
	} else {
		for _, p := range resp.GetContent() {
			if t := p.GetText(); t != "" {
				raw = []byte(t)
				break
			}
		}
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	if len(out.Statements) != statements {
		return out, errors.New("the number of verdicts is not the number of statements")
	}
	return out, nil
}

// sheetMarks turns the model's verdicts into check results. A failed reading marks every check as not graded.
func sheetMarks(s Sheet, got marks, failed error, cost float64) *Marks {
	result := func(check, expected string, m mark) *pb.CheckResult {
		v := map[string]pb.Verdict{"right": pb.Verdict_VERDICT_RIGHT, "partly": pb.Verdict_VERDICT_PARTLY,
			"wrong": pb.Verdict_VERDICT_WRONG}[m.Verdict]
		if failed != nil || v == pb.Verdict_VERDICT_UNSPECIFIED {
			return &pb.CheckResult{Check: check, Expected: expected, Verdict: pb.Verdict_VERDICT_NOT_GRADED,
				Reason: "the verdict of the model could not be read"}
		}
		return &pb.CheckResult{Check: check, Expected: expected, Verdict: v, Reason: m.Reason, ByModel: true}
	}
	out := &Marks{SpendUSD: cost}
	if s.Expected != "" {
		out.Answer = result(checkAnswer, s.Expected, got.Expected)
	}
	for i, x := range s.Statements {
		m := mark{}
		if i < len(got.Statements) {
			m = got.Statements[i]
		}
		out.Statements = append(out.Statements, result(checkStatement, x, m))
	}
	return out
}

// Runs: starting one, counting how far it is, reading its results, stopping it, and a person's verdict on a result.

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
	return target, s.Answerer.Check(ctx, target, m.Ask)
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
	body, err := store.ToJSON(run)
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
			body, err := store.ToJSON(&pb.Result{Question: q})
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
		if err := store.FromJSON(r["body"], run); err != nil {
			return nil, err
		}
		run.Id, run.DatasetName, run.StartedAt = ids[i], names[sets[i]], bitemporal.Stamp(r["created_at"])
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
		if at := bitemporal.Stamp(r["finished_at"]); at != nil && at.AsTime().After(run.FinishedAt.AsTime()) {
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
	if err := store.FromJSON(r["body"], out); err != nil {
		return nil, err
	}
	out.Id, out.RunId, out.Done = store.Str(r, "id"), store.Str(r, "run_id"), store.Bool(r, "done")
	out.SpendUsd, out.FinishedAt = store.Float(r, "spend"), bitemporal.Stamp(r["finished_at"])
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
		body, err := store.ToJSON(out)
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
	at := bitemporal.Stamp(run["created_at"])
	if t := bitemporal.Stamp(last[0]); t != nil {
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
		slog.WarnContext(ctx, "closed lost questions of an answer test run", "run", id, "questions", n)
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
		body, err := store.ToJSON(res)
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
		body, err := store.ToJSON(res)
		if err != nil {
			return err
		}
		_, err = st.Update(ctx, results, expr.Eq("id", id), "", store.Row{"body": body})
		return err
	})
}

// The tables of the answertests schema, as the store reads and versions them. Datasets and questions keep their
// history. Runs and results are records of what happened, so they have none.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "answertests"

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables...)
}

// datasets are the named sets of questions. One with only_in belongs to that namespace alone.
var datasets = &store.Table{Name: "datasets", IDPrefix: "ads", Columns: store.Cols("id", store.Text, "name", store.Text,
	"description", store.Text, "author_kind", store.Text, "author", store.Text, "created_at", store.Stamp,
	"only_in", store.Text)}

// questions are the questions of the datasets. The body is the Question message.
var questions = &store.Table{Name: "questions", IDPrefix: "aqu", Index: []string{"dataset_id"}, Columns: store.Cols(
	"id", store.Text, "dataset_id", store.Text, "position", store.Integer, "about", store.Text, "body", store.JSON,
	"created_at", store.Stamp)}

// runs are the runs of the datasets. The body is the Run message without what is counted from the results.
var runs = &store.Table{Name: "runs", IDPrefix: "aru", Unversioned: true, Index: []string{"dataset_id"},
	Columns: store.Cols("id", store.Text, "dataset_id", store.Text, "target", store.Text, "state", store.Text,
		"body", store.JSON, "created_at", store.Stamp)}

// results hold one question of a run each. The body is the Result message.
var results = &store.Table{Name: "results", IDPrefix: "are", Unversioned: true, Index: []string{"run_id"},
	Unique: [][]string{{"run_id", "question_id"}}, Columns: store.Cols("id", store.Text, "run_id", store.Text,
		"question_id", store.Text, "position", store.Integer, "about", store.Text, "done", store.Boolean,
		"verdict", store.Text, "by_model", store.Boolean, "corrected", store.Boolean, "spend", store.Real,
		"body", store.JSON, "finished_at", store.Stamp)}

// quotes say which sources the answer of a result quotes, so that its words can be erased when a source is deleted.
var quotes = &store.Table{Name: "quotes", IDPrefix: "aqt", Unversioned: true, Index: []string{"doc_id", "run_id"},
	Columns: store.Cols("id", store.Text, "result_id", store.Text, "run_id", store.Text, "target", store.Text,
		"doc_id", store.Text)}

// removed are the deleted sources of the namespaces, so that an answer that was under way when its source was deleted
// does not keep its words.
var removed = &store.Table{Name: "removed_sources", IDPrefix: "ars", Unversioned: true, Index: []string{"doc_id"},
	Columns: store.Cols("id", store.Text, "target", store.Text, "doc_id", store.Text, "created_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{datasets, questions, runs, results, quotes, removed}

// The work on one question of a run: ask it, check the answer, and grade what needs a model.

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
			res.Error = "the last try did not work, because " + cause(err)
			return nil, errors.Join(err, charge(hctx, st, res, got.spend))
		}
		slog.ErrorContext(ctx, "an answer test could not be run", "run", p.Run, "result", p.Result, "error", err)
		spend := got.spend
		got = failed("the question could not be asked, because " + cause(err))
		got.spend = spend
	}
	return nil, closeResult(hctx, st, of[0], res, got)
}

// cause says in words why a question could not be asked, without what is inside the error.
func cause(err error) string {
	if errors.Is(err, port.ErrLimited) {
		return "too many calls to models were made at the moment"
	}
	if _, model := errors.AsType[*port.Transient](err); model {
		return "the language model did not answer"
	}
	return "something failed on our side"
}

// charge adds what a failed try cost to an open result, so that the budget of the run counts it, and says why.
func charge(ctx context.Context, st *store.Store, res *pb.Result, spend float64) error {
	body, err := store.ToJSON(res)
	if err != nil {
		return err
	}
	_, err = st.Update(ctx, results, expr.And(expr.Eq("id", res.Id), expr.Eq("done", false)), "",
		store.Row{"spend": res.SpendUsd + spend, "body": body})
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

// Comparing presets: every question of a dataset is searched for with the settings of each, and what counts is at which
// place the source of the right answer comes. A question names its source by words of the passage, or else by a fact
// that the answer must cite. Nothing is answered and nothing is saved, so it takes moments.

const (
	mostPresets = 20  // presets that are compared at once
	mostTried   = 100 // questions that are searched for with each
	kindPassage = "passage"
)

// wanted is what a question looks for, empty for one that names nothing.
func wanted(q *pb.Question) (kind, source string, is func(*Found) bool) {
	if words := q.Checks.GetSource(); words != "" {
		return kindPassage, words, func(x *Found) bool { return says(x.Text, words) }
	}
	if fs := q.Checks.GetFacts(); len(fs) > 0 {
		return checkFact, factText(fs[0]), func(x *Found) bool { return cites(x, fs[0]) }
	}
	return "", "", nil
}

// TryPresets compares presets with the questions of a dataset.
func (s *Service) TryPresets(ctx context.Context, m *pb.TryPresetsRequest) (_ *pb.TryPresetsResponse, err error) {
	ctx, done := telemetry.Work(ctx, "answertests", "presets")
	defer func() { done(err) }()
	if len(m.Presets) == 0 || len(m.Presets) > mostPresets {
		return nil, fault.Invalid("name 1 to %d presets, an empty name for the settings of now", mostPresets)
	}
	out := &pb.TryPresetsResponse{}
	qs, err := s.triable(ctx, m.DatasetId, out)
	if err != nil {
		return nil, err
	}
	for _, name := range m.Presets {
		with, tried, err := s.Searcher.With(ctx, name)
		if err != nil {
			return nil, err
		}
		start := time.Now()
		for i, q := range qs {
			if err := s.try(with, q, out.Questions[i], tried); err != nil {
				return nil, err
			}
		}
		if tried.Found > 0 {
			tried.MeanPlace /= float64(tried.Found)
		}
		tried.Preset, tried.TookMs = name, float64(time.Since(start).Microseconds())/1000
		out.Presets = append(out.Presets, tried)
	}
	return out, nil
}

// triable are the questions of a dataset that name what to look for, and out gets a line for each.
func (s *Service) triable(ctx context.Context, id string, out *pb.TryPresetsResponse) ([]*pb.Question, error) {
	if id == "" {
		return nil, nil
	}
	all, _, err := s.Questions(ctx, scope.Of(ctx).Tenant, id)
	if err != nil {
		return nil, err
	}
	var qs []*pb.Question
	for _, q := range all {
		kind, source, is := wanted(q)
		switch {
		case is == nil:
			out.WithoutSource++
		case len(qs) == mostTried:
			out.LeftOut++
		default:
			qs = append(qs, q)
			out.Questions = append(out.Questions, &pb.QuestionTried{Id: q.Id, Text: q.Text, Source: source, Kind: kind})
		}
	}
	return qs, nil
}

// try searches for one question and books the place of its source.
func (s *Service) try(ctx context.Context, q *pb.Question, line *pb.QuestionTried, tried *pb.PresetTried) error {
	kind, _, is := wanted(q)
	got, err := s.Searcher.Find(ctx, q.Text, q.AsOf, kind)
	if err != nil {
		return err
	}
	place := int32(slices.IndexFunc(got, is) + 1)
	line.Places = append(line.Places, place)
	if place == 0 {
		return nil
	}
	tried.Found++
	tried.MeanPlace += float64(place)
	given := tried.Passages
	if kind == checkFact {
		given = tried.Facts
	}
	if place <= given {
		tried.Given++
	}
	return nil
}
