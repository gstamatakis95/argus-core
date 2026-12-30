// ExtractionService: discovery and population runs recorded in the runs table (the run row is the error report),
// and a preview that reads one document or a pasted text and writes nothing. The feature choices come from the
// effective settings: the backend (heuristic, or model when model calls are on), readings, valid time, time
// source, gleanings, the review mode (gated holds what a person must see) and the commit threshold.

package extraction

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	extractionv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1/extractionv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Service runs extraction over the domains it reads and writes.
type Service struct {
	St   *store.Store
	Reg  *registry.Store
	K    *knowledge.Knowledge
	Read docs.Reader
	Gen  llmgateway.Generator
	Docs Docs // in place of Read, for tests
	// Meaning, when set, gives the embedding model that finds similar examples and properties for a text.
	Meaning Meaning
	// Gone, when set, is told of deleted documents after what was derived from them is settled, so that others who
	// keep their words can let go of them. purged says that their history goes too. It may be told twice.
	Gone func(ctx context.Context, docIDs []string, purged bool) error
	// Returned, when set, is told of documents that are there again after Gone was told of them.
	Returned func(ctx context.Context, docIDs []string) error

	learning sync.Map // the lock of each scope's Learn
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

// RunParams are the options of one run, on top of the effective settings. With Kept nothing is read: the facts are the
// ones written down before.
type RunParams struct {
	Backend       string
	Readings      int
	BudgetUSD     float64
	ReadValidTime bool
	Models        *commonv1.Models
	Author        string
	OnlyNew       bool
	Kept          *Kept
	NoPasses      bool // leave out the passes over the whole graph, for a caller that runs more and then calls Passes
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

// Backend builds the reader for a run: the one the run names, else the settings' algorithm, else the settings'
// backend. No model is called when there is no generator or the settings turn model calls for extraction off.
func (s *Service) Backend(ctx context.Context, p *RunParams, runID string) (Backend, error) {
	if p == nil {
		p = &RunParams{}
	}
	if p.Kept != nil {
		return &keptReader{Heuristic: NewHeuristic(), kept: *p.Kept}, nil
	}
	st := kset.Effective(ctx)
	ex := st.GetExtraction()
	in := readerInput{Config: modelConfig{Models: p.Models, BudgetUSD: st.GetLlm().GetBudgetUsd(), RunID: runID,
		Meaning: s.Meaning}}
	if p.BudgetUSD > 0 {
		in.Config.BudgetUSD = p.BudgetUSD
	}
	if s.Gen != nil && kset.LLMOn(ctx, "extract") {
		in.Gen = s.Gen
	}
	under := map[string]any{"gleanings": ex.GetGleanings(), "readings": ex.GetReadings(),
		"read_valid_time": ex.GetReadValidTime() || p.ReadValidTime}
	spec := readerSpec(kset.Algorithm(ctx, readers.Name()), ex.GetBackend(), p.Backend)
	if p.Readings > 0 {
		under["readings"] = p.Readings
		spec.Params = maps.Clone(spec.Params)
		delete(spec.Params, "readings")
	}
	return readers.Build(in, spec, under)
}

// readerSpec picks the reader: the run's word wins, then the algorithm settings, then the backend setting. The
// backend's older names all mean the model reader. Parameters stay with the reader they were set for.
func readerSpec(spec algo.Spec, setting, run string) algo.Spec {
	if spec.Name == "" {
		spec.Name = readerName(setting)
	}
	if run = readerName(run); run != "" && run != spec.Name {
		return algo.Spec{Name: run}
	}
	return spec
}

// readerName is the registered name of a backend as settings and requests write it.
func readerName(name string) string {
	if name == "llm" || name == "claude" {
		return "model"
	}
	return name
}

// mostNamed is how many documents the row of a run names. It always says how many there were.
const mostNamed = 1000

// Run records and runs one discovery or population run and returns its row. A run that fails is recorded as
// failed with its error, one that was cancelled stays cancelled, and only a store failure is returned as an error.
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
	params := map[string]any{"doc_ids": strsAny(docIDs[:min(len(docIDs), mostNamed)]), "documents": len(docIDs),
		"backend": p.Backend, "readings": p.Readings, "only_new": p.OnlyNew}
	if chosen := kset.Chosen(ctx).String(); chosen != "" {
		params["algorithms"] = chosen
	}
	id, err := b.st.Insert(ctx, Runs, store.Row{"kind": kind, "status": "queued", "params": params,
		"stats": map[string]any{}, "started_at": store.NowOf(ctx)})
	if err != nil {
		return nil, err
	}
	if _, err := b.st.Update(ctx, Runs, expr.And(expr.Eq("id", id), expr.Eq("status", "queued")), "",
		store.Row{"status": "running"}); err != nil {
		return nil, err
	}
	start := time.Now()
	rctx, end := telemetry.Span(ctx, "argus.run", kind, map[string]string{"kind": kind, "run_id": id})
	rctx = llmgateway.WithPatience(rctx, llmgateway.LongPatience)
	stats, runErr := s.execute(withCancel(rctx, stillWanted(b, id)), b, kind, docIDs, id, p)
	end(runErr)
	report(ctx, kind, start, len(docIDs), stats, runErr)
	vals := store.Row{"status": "done", "stats": stats, "finished_at": store.NowOf(ctx)}
	if runErr != nil {
		vals["status"], vals["error"] = "failed", runErr.Error()
	}
	ctx = context.WithoutCancel(ctx)
	if _, err := b.st.Update(ctx, Runs, expr.And(expr.Eq("id", id), expr.Eq("status", "running")), "",
		vals); err != nil {
		return nil, err
	}
	return b.st.Get(ctx, Runs, id)
}

// LastRun is the newest run of a kind in the context's scope, nil when there was none.
func (s *Service) LastRun(ctx context.Context, kind string) (store.Row, error) {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return nil, err
	}
	rows, err := b.st.Rows(ctx, Runs, store.Query{Where: expr.Eq("kind", kind),
		Order: []expr.Order{expr.Desc("started_at"), expr.Desc("id")}, Limit: 1})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// stillWanted is the check a run makes between documents: it ends when its row was cancelled.
func stillWanted(b *bound, id string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		r, err := b.st.Get(ctx, Runs, id)
		if err != nil {
			return err
		}
		if store.Str(r, "status") == "cancelled" {
			return errCancelled
		}
		return nil
	}
}

// execute runs one run's work. What it used comes back with an error too.
func (s *Service) execute(ctx context.Context, b *bound, kind string, docIDs []string, runID string,
	p *RunParams) (map[string]any, error) {
	be, err := s.Backend(ctx, p, runID)
	if err != nil {
		return map[string]any{}, err
	}
	gated := kset.Effective(ctx).GetReview().GetMode() == "gated"
	var stats map[string]any
	if kind == "discovery" {
		stats, err = s.discover(ctx, b, be, docIDs, runID, p, gated)
	} else {
		stats, err = s.populate(ctx, b, be, docIDs, runID, p, gated)
	}
	if err != nil {
		stats = map[string]any{}
	}
	u := be.Usage()
	stats["usage"] = map[string]any{"calls": u.Calls, "input_tokens": u.InputTokens, "output_tokens": u.OutputTokens,
		"cost_usd": u.CostUSD, "cache_hits": u.CacheHits}
	if m, ok := be.(*Model); ok {
		m.tell(stats)
	}
	return stats, err
}

// discover runs discovery. With the review mode gated the change set waits for a person.
func (s *Service) discover(ctx context.Context, b *bound, be Backend, docIDs []string, runID string, p *RunParams,
	gated bool) (map[string]any, error) {
	disc, err := Discoveries.Build(DiscoveryInput{Docs: b.docs, Registry: b.reg, Review: b.k.Review(), Reader: be,
		AutoApply: !gated}, kset.Algorithm(ctx, Discoveries.Name()), nil)
	if err != nil {
		return nil, err
	}
	author := p.Author
	if author == "" {
		author = "discovery"
	}
	res, err := disc.Run(ctx, docIDs, runID, author)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"changeset_id": nullable(res.ChangesetID)}
	for k, v := range res.Stats {
		out[k] = v
	}
	return out, nil
}

// unmapped replaces what is kept of the documents that were read by what the ontology could not take this time.
func (b *bound) unmapped(ctx context.Context, docIDs []string, rows []store.Row) error {
	return b.st.InTx(ctx, func(ctx context.Context) error {
		for ids := range slices.Chunk(docIDs, mostNamed) {
			if _, err := b.st.Delete(ctx, Unmapped, expr.In("doc_id", ids...)); err != nil {
				return err
			}
		}
		for some := range slices.Chunk(rows, mostNamed) {
			if err := b.st.InsertMany(ctx, Unmapped, some); err != nil {
				return err
			}
		}
		return nil
	})
}

// populate runs population, records what it could not map and runs the knowledge passes after it.
func (s *Service) populate(ctx context.Context, b *bound, be Backend, docIDs []string, runID string, p *RunParams,
	gated bool) (map[string]any, error) {
	st := kset.Effective(ctx)
	under := map[string]any{"commit_threshold": st.GetReview().GetCommitThreshold()}
	if ts := st.GetExtraction().GetTimeSource(); ts != "" {
		under["time_source"] = ts
	}
	pop, err := Populations.Build(PopulationInput{Docs: b.docs, Registry: b.reg, Knowledge: b.k, Reader: be,
		HoldLowConfidence: gated}, kset.Algorithm(ctx, Populations.Name()), under)
	if err != nil {
		return nil, err
	}
	stats, err := pop.Run(ctx, docIDs, runID)
	if err != nil {
		return nil, err
	}
	if err := b.unmapped(ctx, docIDs, pop.Unmapped()); err != nil {
		return nil, err
	}
	if p.NoPasses {
		return stats, nil
	}
	kn, err := b.k.AfterPopulation(ctx, p.Models)
	if err != nil {
		return nil, err
	}
	stats["knowledge"] = kn
	return stats, nil
}

// Passes runs what a run with NoPasses left out.
func (s *Service) Passes(ctx context.Context, models *commonv1.Models) (map[string]map[string]int, error) {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return nil, err
	}
	return b.k.AfterPopulation(ctx, models)
}

// Ready tells whether the context's scope has any class to read facts with.
func (s *Service) Ready(ctx context.Context) (bool, error) {
	b, err := s.bind(ctx, nil)
	if err != nil {
		return false, err
	}
	o, err := b.reg.Ontology(ctx, "")
	if err != nil {
		return false, err
	}
	return len(o.ActiveClasses()) > 0, nil
}
