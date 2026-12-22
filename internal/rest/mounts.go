// The Connect handlers of every open domain, for rpc.Server, and the worker that runs core's own jobs.

package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-core/gen/go/argus/alerts/v1/alertsv1connect"
	"github.com/gstamatakis95/argus-core/gen/go/argus/ingest/v1/ingestv1connect"
	"github.com/gstamatakis95/argus-core/gen/go/argus/knowledge/v1/knowledgev1connect"
	"github.com/gstamatakis95/argus-core/gen/go/argus/rules/v1/rulesv1connect"
	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/align"
	"github.com/gstamatakis95/argus-core/internal/answertests"
	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/tool"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/namespaces"
	"github.com/gstamatakis95/argus-core/internal/reasoner"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/internal/rules"
	"github.com/gstamatakis95/argus-core/internal/search"
)

// Mounts returns the Connect handler of every domain.
func (d *Domains) Mounts() []rpc.Mount {
	return []rpc.Mount{
		d.Settings.Mount(),
		d.LLM.Mount,
		d.Registry.Mount(),
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return ingestv1connect.NewIngestServiceHandler(&ingest.Handler{G: d.Ingest},
				append(opts, connect.WithReadMaxBytes(maxDocument()))...)
		},
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return knowledgev1connect.NewKnowledgeServiceHandler(&knowledge.Handler{K: d.Knowledge}, opts...)
		},
		d.Extraction.Mount(),
		(&review.Handler{R: d.Review}).Mount(),
		(&search.Handler{S: d.Search}).Mount,
		(&ask.Handler{S: d.Search, Gen: d.Gen, Extra: d.toolsets()}).Mount,
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return alertsv1connect.NewAlertsServiceHandler(&alerts.Handler{A: d.Alerts}, opts...)
		},
		align.NewService(d.Aligner).Mount(),
		d.Reasoner.Mount(),
		(&namespaces.Handler{S: d.Namespaces}).Mount,
		(&answertests.Handler{S: d.Tests}).Mount,
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return rulesv1connect.NewRulesServiceHandler(&rules.Handler{R: d.Rules}, opts...)
		},
	}
}

// maxDocument is the largest message with a document in it: a file of the size this deployment takes, written as JSON.
// A namespace that takes larger ones gets them through Upload, in chunks.
func maxDocument() int {
	st := kset.Defaults()
	kset.Merge(st, kset.Deployment(), kset.LayerDeployment, nil)
	return max(rpc.MaxMessage, smallBody+2*int(st.GetUploads().GetMaxMb())*megabyte)
}

// JobHandlers are the handlers of core's own jobs by kind: reading a dropped file into the document store,
// learning from a document, copying a namespace, asking a question of an answer test, and running a rule.
func (d *Domains) JobHandlers() map[string]jobs.Handler {
	return map[string]jobs.Handler{ingest.JobKind: d.ReadUpload, extraction.JobKind: d.learn,
		namespaces.JobKind: d.Namespaces.Copy, answertests.JobKind: d.testQuestion, rules.JobKind: d.Rules.Handle}
}

// followEvery is how often another document store is asked what is new, in case it did not say so itself
// (DocumentsChanged). Core's own always does.
const followEvery = 30 * time.Second

// FollowDocuments takes notice of what is new, changed and gone in the document store, in every scope, and queues what
// facts are read from.
func (d *Domains) FollowDocuments(ctx context.Context) error {
	scopes, err := d.Search.Scopes(ctx)
	for _, s := range scopes {
		d.DocumentsChanged(ctx, s)
	}
	return err
}

// followOther follows a document store other than core's own until ctx ends.
func (d *Domains) followOther(ctx context.Context) {
	t := time.NewTicker(followEvery)
	defer t.Stop()
	for {
		if err := d.FollowDocuments(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("following the document store", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Worker runs core's own jobs until ctx ends, and follows the document store when it is not core's own.
func (d *Domains) Worker(ctx context.Context) error {
	if d.Docs.Store.Name() != ingest.StoreName {
		go d.followOther(ctx)
	}
	if err := d.ResumeRules(ctx); err != nil {
		slog.WarnContext(ctx, "going on with rules", "error", err)
	}
	w := &jobs.Worker{Store: d.Jobs, Kinds: slices.Sorted(maps.Keys(d.JobHandlers())), Handler: d.Run}
	return w.Run(ctx)
}

// Run is the handler of core's own jobs.
func (d *Domains) Run(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	h, ok := d.JobHandlers()[j.Kind]
	if !ok {
		return nil, jobs.Fatal(fmt.Errorf("no handler for jobs of kind %s", j.Kind))
	}
	return h(ctx, j)
}

// learn is the handler of extraction.learn jobs.
func (d *Domains) learn(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	if err := d.Search.Touch(ctx, j.Scope); err != nil {
		return nil, err
	}
	return d.Extraction.Handle(ctx, j)
}

// ReadUpload is the handler of ingest.parse jobs. A file whose text is known but was never read is tried again.
func (d *Domains) ReadUpload(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	if err := d.Search.Touch(ctx, j.Scope); err != nil {
		return nil, err
	}
	raw, err := d.Ingest.Handle(ctx, j)
	if err != nil {
		return nil, err
	}
	var out ingest.Outcome
	if err := json.Unmarshal(raw, &out); err != nil || out.DocumentID == "" {
		return raw, err
	}
	return raw, d.learnFrom(scope.With(ctx, j.Scope), out.DocumentID, strconv.FormatInt(j.ID, 10))
}

// Tool runs one agent tool in the context's scope. No model is called.
func (d *Domains) Tool(ctx context.Context, name string, args []byte) (any, error) {
	b, err := d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	out, err := (&ask.Asker{B: b}).Call(ctx, name, args, nil)
	if errors.Is(err, tool.ErrNoTool) {
		return tool.CallIn(ctx, d.toolsets(), name, args)
	}
	return out, err
}

// Tools lists the agent tools of every domain.
func (d *Domains) Tools() []tool.Tool {
	return tool.All(ask.Tools(), d.toolsets())
}

// toolsets are the tools of the domains besides Ask.
func (d *Domains) toolsets() []tool.Set {
	return []tool.Set{reasoner.Toolset{S: d.Reasoner}, graphTools{g: &API{D: d}}, review.Toolset{R: d.Review}}
}
