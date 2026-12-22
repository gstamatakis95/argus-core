// ExtractionService: discovery and population runs recorded in the runs table (the run row is the error report),
// and a preview that reads one document or a pasted text and writes nothing. The feature choices come from the
// effective settings: the backend (heuristic, or model when model calls are on), readings, valid time, time
// source, gleanings, the review mode (gated holds what a person must see) and the commit threshold.

package extraction

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	extractionv1 "github.com/gstamatakis95/argus-core/gen/go/argus/extraction/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/extraction/v1/extractionv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/docs"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// Service runs extraction over the domains it reads and writes.
type Service struct {
	St   *store.Store
	Reg  *registry.Store
	K    *knowledge.Knowledge
	Read docs.Reader
	Gen  llmgateway.Generator
	Docs Docs // in place of Read, for tests
	// Gone, when set, is told of deleted documents before what was derived from them is settled, so that others who
	// keep their words can let go of them. It may be told twice.
	Gone func(ctx context.Context, docIDs []string) error

	following sync.Map // the lock of each scope's Follow, and of its Learn
	learning  sync.Map
}

var _ extractionv1connect.ExtractionServiceHandler = (*Service)(nil)

// Mount returns the service's route for rpc.Server.
func (s *Service) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return extractionv1connect.NewExtractionServiceHandler(s, opts...)
	}
}

// bound is the service bound to one scope.
type bound struct {
	st   *store.Store
	reg  *registry.Store
	k    *knowledge.Knowledge
	docs Docs
}

// scopeOf is the request's scope when it names one (a caller bound to a tenant may not name another), else the
// context's.
func scopeOf(ctx context.Context, sc *commonv1.Scope) (scope.Scope, error) {
	cur, ok := scope.From(ctx)
	if !ok {
		cur = scope.Default
	}
	if sc.GetTenant() == "" && sc.GetNamespace() == "" {
		return cur, nil
	}
	want, err := scope.New(sc.GetTenant(), sc.GetNamespace())
	if err != nil {
		return cur, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if p, ok := rpc.PrincipalOf(ctx); ok && p.Tenant != "" && p.Tenant != want.Tenant {
		return cur, connect.NewError(connect.CodePermissionDenied, errors.New("tenant is not the caller's"))
	}
	return want, nil
}

// bind binds every domain the service uses to the call's scope.
func (s *Service) bind(ctx context.Context, sc *commonv1.Scope) (*bound, error) {
	sp, err := scopeOf(ctx, sc)
	if err != nil {
		return nil, err
	}
	st, err := s.St.For(ctx, sp)
	if err != nil {
		return nil, err
	}
	rs, err := s.Reg.St.For(ctx, sp)
	if err != nil {
		return nil, err
	}
	k, err := s.K.For(ctx, sp)
	if err != nil {
		return nil, err
	}
	b := &bound{st: st, reg: registry.NewStore(rs), k: k, docs: s.Docs}
	if b.docs == nil {
		b.docs = StoredDocs{R: s.Read, Marks: marks{st: st}}
	}
	return b, nil
}

// RunParams are the options of one run, on top of the effective settings.
type RunParams struct {
	Backend       string
	Readings      int
	BudgetUSD     float64
	ReadValidTime bool
	Models        *commonv1.Models
	Author        string
	OnlyNew       bool
}

// paramsOf reads a request's run options.
func paramsOf(o *extractionv1.RunOptions, a *commonv1.Author) *RunParams {
	p := &RunParams{Readings: int(o.GetReadings()), BudgetUSD: o.GetBudgetUsd(), ReadValidTime: o.GetReadValidTime(),
		Models: o.GetModels(), Author: a.GetId()}
	switch o.GetBackend() {
	case extractionv1.Backend_BACKEND_HEURISTIC:
		p.Backend = "heuristic"
	case extractionv1.Backend_BACKEND_CLAUDE:
		p.Backend = "model"
	}
	return p
}

// Backend picks the reader for a run: the model backend when the settings (or the run) ask for it, a generator
// is there and model calls for extraction are on; else the heuristic one.
func (s *Service) Backend(ctx context.Context, p *RunParams, runID string) Backend {
	ex := kset.Effective(ctx).GetExtraction()
	name := ex.GetBackend()
	if p != nil && p.Backend != "" {
		name = p.Backend
	}
	if name == "" || name == "heuristic" || s.Gen == nil || !kset.LLMOn(ctx, "extract") {
		return NewHeuristic()
	}
	cfg := DefaultModelConfig()
	cfg.Gleanings, cfg.Views, cfg.ValidTime = int(ex.GetGleanings()), int(ex.GetReadings()), ex.GetReadValidTime()
	cfg.BudgetUSD, cfg.RunID = kset.Effective(ctx).GetLlm().GetBudgetUsd(), runID
	if p != nil {
		cfg.Models = p.Models
		cfg.ValidTime = cfg.ValidTime || p.ReadValidTime
		if p.Readings > 0 {
			cfg.Views = p.Readings
		}
		if p.BudgetUSD > 0 {
			cfg.BudgetUSD = p.BudgetUSD
		}
	}
	return NewModel(s.Gen, cfg)
}

// Run records and runs one discovery or population run and returns its row; a run that fails is recorded as
// failed with its error, and only a store failure is returned as an error.
func (s *Service) Run(ctx context.Context, sc *commonv1.Scope, kind string, docIDs []string, p *RunParams) (
	store.Row, error) {
	if kind != "discovery" && kind != "population" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unknown run kind "+kind))
	}
	b, err := s.bind(ctx, sc)
	if err != nil {
		return nil, err
	}
	if sp, err := scopeOf(ctx, sc); err == nil {
		ctx = scope.With(ctx, sp)
	}
	if len(docIDs) == 0 {
		if docIDs, err = b.docs.LatestDocs(ctx, kind == "population" && p.OnlyNew); err != nil {
			return nil, err
		}
	}
	params := map[string]any{"doc_ids": strsAny(docIDs), "backend": p.Backend, "readings": p.Readings,
		"only_new": p.OnlyNew}
	id, err := b.st.Insert(ctx, Runs, store.Row{"kind": kind, "status": "queued", "params": params,
		"stats": map[string]any{}, "started_at": store.Now()})
	if err != nil {
		return nil, err
	}
	if _, err := b.st.Update(ctx, Runs, expr.Eq("id", id), "", store.Row{"status": "running"}); err != nil {
		return nil, err
	}
	start := time.Now()
	rctx, end := telemetry.Span(ctx, "argus.run", kind, map[string]string{"kind": kind, "run_id": id})
	stats, runErr := s.execute(rctx, b, kind, docIDs, id, p)
	end(runErr)
	report(kind, start, stats, runErr)
	vals := store.Row{"status": "done", "stats": stats, "finished_at": store.Now()}
	if runErr != nil {
		vals = store.Row{"status": "failed", "error": runErr.Error(), "finished_at": store.Now()}
	}
	if _, err := b.st.Update(ctx, Runs, expr.Eq("id", id), "", vals); err != nil {
		return nil, err
	}
	return b.st.Get(ctx, Runs, id)
}

// execute runs one run's work.
func (s *Service) execute(ctx context.Context, b *bound, kind string, docIDs []string, runID string,
	p *RunParams) (map[string]any, error) {
	be := s.Backend(ctx, p, runID)
	gated := kset.Effective(ctx).GetReview().GetMode() == "gated"
	var stats map[string]any
	var err error
	if kind == "discovery" {
		stats, err = s.discover(ctx, b, be, docIDs, runID, p, gated)
	} else {
		stats, err = s.populate(ctx, b, be, docIDs, runID, p, gated)
	}
	if err != nil {
		return nil, err
	}
	u := be.Usage()
	stats["usage"] = map[string]any{"calls": u.Calls, "input_tokens": u.InputTokens, "output_tokens": u.OutputTokens,
		"cost_usd": u.CostUSD, "cache_hits": u.CacheHits}
	return stats, nil
}

// discover runs discovery; with the review mode gated the change set waits for a person.
func (s *Service) discover(ctx context.Context, b *bound, be Backend, docIDs []string, runID string, p *RunParams,
	gated bool) (map[string]any, error) {
	dp := DefaultParams()
	dp.AutoApply = !gated
	author := p.Author
	if author == "" {
		author = "discovery"
	}
	res, err := NewDiscovery(b.docs, b.reg, b.k.Review(), be, dp).Run(ctx, docIDs, runID, author)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"changeset_id": nullable(res.ChangesetID)}
	for k, v := range res.Stats {
		out[k] = v
	}
	return out, nil
}

// populate runs population, records what it could not map and runs the knowledge passes after it.
func (s *Service) populate(ctx context.Context, b *bound, be Backend, docIDs []string, runID string, p *RunParams,
	gated bool) (map[string]any, error) {
	st := kset.Effective(ctx)
	pp := DefaultPopParams()
	pp.CommitThreshold, pp.HoldLowConfidence = st.GetReview().GetCommitThreshold(), gated
	if ts := st.GetExtraction().GetTimeSource(); ts != "" {
		pp.TimeSource = ts
	}
	pop := NewPopulation(b.docs, b.reg, b.k, be, pp)
	stats, err := pop.Run(ctx, docIDs, runID)
	if err != nil {
		return nil, err
	}
	if rows := pop.Unmapped(); len(rows) > 0 {
		if err := b.st.InsertMany(ctx, Unmapped, rows); err != nil {
			return nil, err
		}
	}
	kn, err := b.k.AfterPopulation(ctx, p.Models)
	if err != nil {
		return nil, err
	}
	stats["knowledge"] = kn
	return stats, nil
}
