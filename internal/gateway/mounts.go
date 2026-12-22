// The Connect handlers of every open domain, for rpc.Server, and the worker that reads dropped files.

package gateway

import (
	"context"
	"encoding/json"
	"net/http"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-core/gen/go/argus/alerts/v1/alertsv1connect"
	"github.com/gstamatakis95/argus-core/gen/go/argus/ingest/v1/ingestv1connect"
	"github.com/gstamatakis95/argus-core/gen/go/argus/knowledge/v1/knowledgev1connect"
	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/align"
	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/internal/search"
)

// Mounts returns the Connect handler of every domain.
func (d *Domains) Mounts() []rpc.Mount {
	return []rpc.Mount{
		d.Settings.Mount(),
		d.LLM.Mount,
		d.Registry.Mount(),
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return ingestv1connect.NewIngestServiceHandler(&ingest.Handler{G: d.Ingest}, opts...)
		},
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return knowledgev1connect.NewKnowledgeServiceHandler(&knowledge.Handler{K: d.Knowledge}, opts...)
		},
		d.Extraction.Mount(),
		(&review.Handler{R: d.Review}).Mount(),
		(&search.Handler{S: d.Search}).Mount,
		(&ask.Handler{S: d.Search, Gen: d.Gen}).Mount,
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return alertsv1connect.NewAlertsServiceHandler(&alerts.Handler{A: d.Alerts}, opts...)
		},
		align.NewService(d.Aligner).Mount(),
		d.Reasoner.Mount(),
	}
}

// Worker reads dropped files (jobs of kind ingest.parse) until ctx ends.
func (d *Domains) Worker(ctx context.Context) error {
	w := &jobs.Worker{DB: d.Jobs, Kinds: []string{ingest.JobKind}, Handler: d.ReadUpload}
	return w.Run(ctx)
}

// ReadUpload is the handler of ingest.parse jobs.
func (d *Domains) ReadUpload(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	if err := d.Search.Touch(ctx, j.Scope); err != nil {
		return nil, err
	}
	return d.Ingest.Handle(ctx, j)
}

// Tool runs one agent tool in the context's scope; no model is called.
func (d *Domains) Tool(ctx context.Context, name string, args []byte) (any, error) {
	b, err := d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	return (&ask.Asker{B: b}).Call(ctx, name, args, nil)
}
