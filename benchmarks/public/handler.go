// The BenchService handler: lists the benchmarks with the published numbers they are compared with, runs one on
// its dev split with the heuristic backend (no model is called), and reports the caller's latest runs.

package public

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	benchv1 "github.com/gstamatakis95/argus-core/gen/go/argus/bench/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/bench/v1/benchv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// Published are the published F1 scores each benchmark is compared with, read from the cited papers (the Python
// report's references), by setting and system.
var Published = map[string]map[string]float64{
	"dialogre": {"standard/Fine-tuned LLaMA-7B (Landre)": 0.790, "standard/HiDialog": 0.771,
		"standard/TUCORE-GCN": 0.731, "standard/GPT-3.5 zero-shot, restrictive prompt": 0.749, "standard/BERT": 0.579},
	"redocred": {"entities_given/DREEAM": 0.802, "entities_given/ATLOP": 0.778,
		"entities_given/Qwen2.5-72B zero-shot": 0.180, "entities_given/GPT-3.5 zero-shot": 0.067},
	"text2kg": {"ontology_given/Vicuna-13B, few-shot": 0.30, "ontology_given/Alpaca-LoRA-13B, few-shot": 0.25},
	"llms4ol": {"schemaorg/Challenge winner, hidden test set": 0.6567,
		"matonto/Challenge winner, hidden test set": 0.6621},
	"sgd": {"slot/GenDSI": 0.845, "slot/USI": 0.770, "value/GenDSI": 0.488, "value/USI": 0.475},
}

// Service implements BenchService.
type Service struct {
	DatabaseURL string
	mu          sync.Mutex
	runs        []run
}

// run is one finished run with the tenant that made it.
type run struct {
	tenant, name string
	scores       []*benchv1.Score
}

var _ benchv1connect.BenchServiceHandler = (*Service)(nil)

// NewService makes the handler over a Postgres server, where each run makes and drops its scratch schemas.
func NewService(databaseURL string) *Service {
	return &Service{DatabaseURL: databaseURL}
}

// Mount returns the service's route for rpc.Server.
func (s *Service) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return benchv1connect.NewBenchServiceHandler(s, opts...)
	}
}

// tenantOf is the caller's tenant.
func tenantOf(ctx context.Context) string {
	if sc, ok := scope.From(ctx); ok {
		return sc.Tenant
	}
	return scope.DefaultTenant
}

// ListBenchmarks lists the benchmarks.
func (s *Service) ListBenchmarks(context.Context, *connect.Request[benchv1.ListBenchmarksRequest]) (
	*connect.Response[benchv1.ListBenchmarksResponse], error) {
	out := &benchv1.ListBenchmarksResponse{}
	for _, b := range Benchmarks {
		out.Benchmarks = append(out.Benchmarks, &benchv1.Benchmark{Id: b.Name, Name: b.Name, Task: b.Task,
			License: b.License, Published: Published[b.Name]})
	}
	return connect.NewResponse(out), nil
}

// scoresOf are a result's headline numbers, with the bootstrap interval of F1 where the benchmark has one.
func scoresOf(res M) []*benchv1.Score {
	var out []*benchv1.Score
	flat := map[string]float64{}
	if h, ok := res["headline"].(M); ok {
		flattenNums("", h, flat)
	}
	var ci []float64
	if sc, ok := res["scores"].(M); ok {
		ci, _ = sc["f1_ci95"].([]float64)
	}
	for _, k := range sortedKeys(flat) {
		sc := &benchv1.Score{Metric: k, Value: flat[k]}
		if k == "f1" && len(ci) == 2 {
			sc.CiLow, sc.CiHigh = ci[0], ci[1]
		}
		out = append(out, sc)
	}
	return out
}

// flattenNums collects the numbers of a JSON object under dotted keys.
func flattenNums(prefix string, v any, out map[string]float64) {
	switch x := v.(type) {
	case float64:
		out[prefix] = x
	case int:
		out[prefix] = float64(x)
	case M:
		for k, val := range x {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flattenNums(key, val, out)
		}
	}
}

// Run runs one benchmark on its dev split and streams the scores.
func (s *Service) Run(ctx context.Context, req *connect.Request[benchv1.RunRequest],
	st *connect.ServerStream[benchv1.Progress]) error {
	spec := Find(req.Msg.GetBenchmarkId())
	if spec == nil {
		return connect.NewError(connect.CodeNotFound, fmt.Errorf("unknown benchmark %q", req.Msg.GetBenchmarkId()))
	}
	if b := req.Msg.GetBackend(); b != "" && b != "heuristic" {
		return connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("backend %q: the benchmarks run the heuristic backend only", b))
	}
	if s.DatabaseURL == "" {
		return connect.NewError(connect.CodeFailedPrecondition, errors.New("the benchmarks need ARGUS_DATABASE_URL"))
	}
	if err := st.Send(&benchv1.Progress{Total: 1, At: timestamppb.Now()}); err != nil {
		return err
	}
	env, err := pipeline.OpenEnv(ctx, s.DatabaseURL)
	if err != nil {
		return err
	}
	defer env.Close()
	o := Options{Split: "dev", N: spec.DefaultN["dev"], Seed: int(req.Msg.GetSeed())}
	if req.Msg.GetSample() > 0 {
		o.N = int(req.Msg.GetSample())
	}
	if o.Seed == 0 {
		o.Seed = 13
	}
	o.Setting, o.Log = spec.Settings[0], func(string) {}
	res, err := spec.run(ctx, env, HeuristicFactory, o)
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err)
	}
	scores := scoresOf(res)
	s.mu.Lock()
	s.runs = append(s.runs, run{tenant: tenantOf(ctx), name: spec.Name, scores: scores})
	s.mu.Unlock()
	return st.Send(&benchv1.Progress{Done: 1, Total: 1, Scores: scores, At: timestamppb.Now()})
}

// Report is a Markdown table of the caller's latest run of each benchmark asked for (all when none is named).
func (s *Service) Report(ctx context.Context, req *connect.Request[benchv1.ReportRequest]) (
	*connect.Response[benchv1.ReportResponse], error) {
	want := setOf(req.Msg.GetBenchmarkIds())
	latest := map[string]run{}
	s.mu.Lock()
	for _, r := range s.runs {
		if r.tenant == tenantOf(ctx) && (len(want) == 0 || want[r.name]) {
			latest[r.name] = r
		}
	}
	s.mu.Unlock()
	names := sortedKeys(latest)
	lines := []string{"| Benchmark | Metric | Score |", "|---|---|---|"}
	out := &benchv1.ReportResponse{}
	for _, n := range names {
		for _, sc := range latest[n].scores {
			lines = append(lines, fmt.Sprintf("| %s | %s | %.4g |", n, sc.GetMetric(), sc.GetValue()))
			out.Scores = append(out.Scores, &benchv1.Score{Metric: n + "." + sc.GetMetric(), Value: sc.GetValue(),
				CiLow: sc.GetCiLow(), CiHigh: sc.GetCiHigh()})
		}
	}
	out.Markdown = strings.Join(lines, "\n") + "\n"
	return connect.NewResponse(out), nil
}
