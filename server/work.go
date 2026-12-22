// The work beside serving: reading files, with or without the queue, and saying whether the process is ready.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/jobs"
	"github.com/gstamatakis95/argus-core/ports/search"
)

// Work runs core's own jobs (ReadJob and CloneJob) until ctx ends.
func (s *Server) Work(ctx context.Context) error {
	return s.d.Worker(ctx)
}

// ReadUpload handles jobs of kind ReadJob: it reads a file dropped on the workbench and extracts from it.
func (s *Server) ReadUpload(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	return s.d.ReadUpload(ctx, j)
}

// CloneNamespace handles jobs of kind CloneJob: it fills a new namespace from another one.
func (s *Server) CloneNamespace(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	return s.d.Namespaces.Copy(ctx, j)
}

// ReadFile stores a file as a source of a scope, extracts from it and returns the upload as the workbench shows it
// (id, status, doc_id, facts, entities, error). A file that could be stored but not read is an upload whose status
// is failed, not an error.
func (s *Server) ReadFile(ctx context.Context, sc search.Scope, f File) (map[string]any, error) {
	ctx = scope.With(ctx, sc)
	if err := s.d.Search.Touch(ctx, sc); err != nil {
		return nil, err
	}
	in, err := s.d.G(ctx)
	if err != nil {
		return nil, err
	}
	v, err := in.Read(ctx, ingest.Drop{Name: f.Name, Data: f.Data, By: f.By, Modified: f.Modified})
	if errors.Is(err, ingest.ErrInvalid) || errors.Is(err, ingest.ErrTooLarge) {
		return nil, fmt.Errorf("%w: %w", ErrRefused, err)
	}
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	return out, json.Unmarshal(b, &out)
}

// Gauges reports what the knowledge base holds, over every scope, as the argus.kb gauges. A process that serves can
// hand it to telemetry.AddGaugeSource; one process per database is enough.
func (s *Server) Gauges(ctx context.Context) error {
	return s.d.Gauges(ctx)
}

// Status says what stores the documents of the context's scope, how many there are and how far behind they are.
func (s *Server) Status(ctx context.Context) (map[string]any, error) {
	b, err := s.d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	return b.Status(ctx)
}

// ready answers GET /readyz: 200 once Postgres answers and the default scope's search documents are built.
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	SetRoute(r.Context(), "/readyz")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	st, err := s.Status(scope.With(ctx, scope.Default))
	code, out := http.StatusOK, map[string]any{"version": s.o.Version}
	if err != nil {
		code = http.StatusServiceUnavailable
		out["error"] = "the store or the search index does not answer"
	} else {
		out["store"], out["search"], out["search_lag_s"] = st["store"], st["engine"], st["lag_seconds"]
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(out)
}
