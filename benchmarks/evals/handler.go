// The EvalsService handler: runs a suite in scratch schemas of its own with the heuristic backend (the
// evaluations call no model), keeps each result in memory for its caller's tenant, and compares two of them gate by
// gate.

package evals

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	evalsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/evals/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/evals/v1/evalsv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Service implements EvalsService.
type Service struct {
	DatabaseURL string
	mu          sync.Mutex
	results     []stored
}

// stored is one result with the tenant that ran it.
type stored struct {
	tenant string
	res    *evalsv1.Result
}

var _ evalsv1connect.EvalsServiceHandler = (*Service)(nil)

// NewService makes the handler over a Postgres server, where each run makes and drops its scratch schemas.
func NewService(databaseURL string) *Service {
	return &Service{DatabaseURL: databaseURL}
}

// Mount returns the service's route for rpc.Server.
func (s *Service) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return evalsv1connect.NewEvalsServiceHandler(s, opts...)
	}
}

// tenantOf is the caller's tenant.
func tenantOf(ctx context.Context) string {
	if sc, ok := scope.From(ctx); ok {
		return sc.Tenant
	}
	return scope.DefaultTenant
}

// newID is a fresh result id.
func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "evr_" + hex.EncodeToString(b)
}

// suites are the suites the service runs, with the result field read as metrics.
var suites = map[string]string{"pipeline": "gate_inputs", "knowledge": "metrics", "temporal": "", "active": "",
	"align": "all"}

// validate checks a run request.
func validate(req *evalsv1.RunRequest) error {
	if req.GetSuite() == "valid_time" {
		return connect.NewError(connect.CodeUnimplemented, errors.New("valid_time needs a model backend"))
	}
	if _, ok := suites[req.GetSuite()]; !ok {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unknown suite %q", req.GetSuite()))
	}
	if b := req.GetBackend(); b != "" && b != "heuristic" {
		return connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("backend %q: the evaluations run the heuristic backend only", b))
	}
	return nil
}

// Run runs one suite and streams its stages and the result.
func (s *Service) Run(ctx context.Context, req *connect.Request[evalsv1.RunRequest],
	st *connect.ServerStream[evalsv1.RunProgress]) error {
	if err := validate(req.Msg); err != nil {
		return err
	}
	if s.DatabaseURL == "" {
		return connect.NewError(connect.CodeFailedPrecondition, ErrNoDatabase)
	}
	if err := st.Send(&evalsv1.RunProgress{Stage: "running", Total: 1}); err != nil {
		return err
	}
	pe, err := pipeline.OpenEnv(ctx, s.DatabaseURL)
	if err != nil {
		return err
	}
	defer pe.Close()
	raw, err := runSuite(ctx, pe, req.Msg)
	if err != nil {
		return err
	}
	res, err := toResult(req.Msg, raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.results = append(s.results, stored{tenant: tenantOf(ctx), res: res})
	s.mu.Unlock()
	return st.Send(&evalsv1.RunProgress{Stage: "done", Done: 1, Total: 1, Result: res})
}

// orDefault is a value, or a default when empty.
func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// quiet drops progress lines.
func quiet(string) {}

// runSuite runs one suite as its command does, and returns its result as plain JSON values.
func runSuite(ctx context.Context, pe *pipeline.Env, req *evalsv1.RunRequest) (M, error) {
	var res M
	var err error
	switch req.GetSuite() {
	case "pipeline":
		var g *pipeline.Gold
		if g, err = LoadGold(orDefault(req.GetDomain(), "saas_support"), ""); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		cfg := pipeline.DefaultConfig()
		cfg.Split = orDefault(req.GetSplit(), "test")
		res, err = RunAll(&pipeline.Harness{Env: pe, Ctx: ctx, Backend: Rules, Cfg: cfg}, g, Options{
			Ablations: true})
	case "knowledge":
		res, err = RunKnowledge(ctx, pe)
	case "temporal":
		h := &pipeline.Harness{Env: pe, Ctx: ctx, Backend: Rules, Cfg: pipeline.DefaultConfig()}
		res, err = RunTemporal(pe, h, 11, 4, quiet)
	case "active":
		seeds := TestSeeds
		if req.GetSplit() == "dev" {
			seeds = DevSeeds
		}
		res, err = RunActive(ctx, pe, seeds, quiet)
	default:
		var a *AlignResult
		if a, err = RunAlign(ctx, pe, "none"); err == nil {
			res, err = Plain(a)
		}
	}
	if err != nil {
		return nil, err
	}
	return Plain(res)
}

// numOr0 reads a JSON number, zero when it is none.
func numOr0(v any) float64 {
	f, _ := v.(float64)
	return f
}

// threshold reads a threshold given as a number or as text such as ">= 1.5".
func threshold(g M) (float64, string) {
	op, _ := g["op"].(string)
	switch t := g["threshold"].(type) {
	case float64:
		return t, op
	case string:
		f := strings.Fields(t)
		if len(f) == 2 {
			v, _ := strconv.ParseFloat(f[1], 64)
			return v, f[0]
		}
	}
	return 0, op
}

// firstStr is the first of several keys that holds a string.
func firstStr(g M, keys ...string) string {
	for _, k := range keys {
		if s, ok := g[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// gateOf reads one gate of any suite's result.
func gateOf(g M, known map[string]bool) *evalsv1.Gate {
	id := firstStr(g, "id", "gate", "metric")
	out := &evalsv1.Gate{Id: id, Metric: firstStr(g, "metric", "key", "gate"), Value: numOr0(g["value"]),
		Hard: g["kind"] == "hard" || g["hard"] == true, Passed: g["passed"] == true || g["pass"] == true}
	out.Threshold, out.Op = threshold(g)
	out.KnownFail = !out.Passed && (known[out.Id] || known[out.Metric])
	return out
}

// ReadGate is a gate of a result. NoValue says that it could not be measured, and LeftOut that the run did not measure
// it on purpose.
type ReadGate struct {
	*evalsv1.Gate
	NoValue, LeftOut bool
}

// ReadGates reads the gates of any suite's result, in plain JSON values, with those that have no value.
func ReadGates(raw M) []ReadGate {
	gates, _ := raw["gates"].([]any)
	var out []ReadGate
	for _, x := range gates {
		if g, ok := x.(M); ok {
			none := g["value"] == nil
			r := ReadGate{Gate: gateOf(g, nil), NoValue: none, LeftOut: none && g["left_out"] == true}
			r.Passed = r.Passed && !none
			out = append(out, r)
		}
	}
	return out
}

// flatten collects the numbers of a JSON value under dotted keys.
func flatten(prefix string, v any, out map[string]float64) {
	switch x := v.(type) {
	case float64:
		out[prefix] = x
	case bool:
		out[prefix] = b2f(x)
	case M:
		for k, val := range x {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flatten(key, val, out)
		}
	}
}

// b2f is 1 for true.
func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// toResult turns a suite's result into the service's: its gates, its metrics, and whether every gate that is not a
// known failure passed.
func toResult(req *evalsv1.RunRequest, raw M) (*evalsv1.Result, error) {
	known := map[string]bool{}
	for _, k := range req.GetKnownFail() {
		known[k] = true
	}
	res := &evalsv1.Result{Id: newID(), Request: req, At: timestamppb.Now(), Metrics: map[string]float64{},
		Passed: true}
	gates, _ := raw["gates"].([]any)
	for _, x := range gates {
		g, ok := x.(M)
		if !ok {
			continue
		}
		pg := gateOf(g, known)
		res.Gates = append(res.Gates, pg)
		res.Metrics[pg.Id] = pg.Value
		res.Passed = res.Passed && (pg.Passed || pg.KnownFail)
	}
	if key := suites[req.GetSuite()]; key != "" {
		flatten("", raw[key], res.Metrics)
	}
	return res, nil
}

// find is one of the caller's results.
func (s *Service) find(ctx context.Context, id string) (*evalsv1.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := tenantOf(ctx)
	for _, r := range s.results {
		if r.tenant == t && r.res.GetId() == id {
			return r.res, nil
		}
	}
	return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no result %q", id))
}

// Get returns one result.
func (s *Service) Get(ctx context.Context, req *connect.Request[evalsv1.GetRequest]) (
	*connect.Response[evalsv1.Result], error) {
	r, err := s.find(ctx, req.Msg.GetId())
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(r), nil
}

// List returns the caller's results, newest first, of one suite or of all.
func (s *Service) List(ctx context.Context, req *connect.Request[evalsv1.ListRequest]) (
	*connect.Response[evalsv1.ListResponse], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, suite := tenantOf(ctx), req.Msg.GetSuite()
	out := &evalsv1.ListResponse{}
	for i := len(s.results) - 1; i >= 0; i-- {
		r := s.results[i]
		if r.tenant == t && (suite == "" || r.res.GetRequest().GetSuite() == suite) {
			out.Results = append(out.Results, r.res)
		}
	}
	return connect.NewResponse(out), nil
}

// Compare lists the gates a candidate fails that the baseline passed, and the other way round.
func (s *Service) Compare(ctx context.Context, req *connect.Request[evalsv1.CompareRequest]) (
	*connect.Response[evalsv1.CompareResponse], error) {
	base, err := s.find(ctx, req.Msg.GetBaselineId())
	if err != nil {
		return nil, err
	}
	cand, err := s.find(ctx, req.Msg.GetCandidateId())
	if err != nil {
		return nil, err
	}
	before := map[string]bool{}
	for _, g := range base.GetGates() {
		before[g.GetId()] = g.GetPassed()
	}
	out := &evalsv1.CompareResponse{}
	for _, g := range cand.GetGates() {
		was, ok := before[g.GetId()]
		if !ok {
			continue
		}
		switch {
		case was && !g.GetPassed():
			out.Regressions = append(out.Regressions, g)
		case !was && g.GetPassed():
			out.Improvements = append(out.Improvements, g)
		}
	}
	sort.SliceStable(out.Regressions, func(i, j int) bool { return out.Regressions[i].Id < out.Regressions[j].Id })
	return connect.NewResponse(out), nil
}
