// The work beside serving: reading files, with or without the queue, and saying whether the process is ready.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/follow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// Work runs core's own jobs and listens to the streams until ctx ends.
func (s *Server) Work(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	heard := make(chan error, 1)
	go func() {
		err := s.Listen(ctx)
		if err != nil {
			stop()
		}
		heard <- err
	}()
	err := s.d.Worker(ctx)
	stop()
	return errors.Join(err, <-heard)
}

// JobHandlers are the handlers of core's own jobs by kind, for a process with a worker of its own: reading a file
// dropped on the workbench into the document store, learning facts from a document, copying a namespace, asking a
// question of an answer test, and running a rule.
func (s *Server) JobHandlers() map[string]jobs.Handler {
	return s.d.JobHandlers()
}

// ResumeRules goes on with rules that a process left when it stopped. A process with a worker of its own calls it once
// when it starts. Work does so itself.
func (s *Server) ResumeRules(ctx context.Context) error {
	return s.d.ResumeRules(ctx)
}

// FollowGrants tells Options.Follower about the changes of grants until ctx ends. More than one process may do so.
func (s *Server) FollowGrants(ctx context.Context) {
	if s.o.Follower != nil {
		s.followed().Run(ctx)
	}
}

// followed sends the changes of grants to the host's copy.
func (s *Server) followed() follow.Relay {
	return follow.Relay{DB: s.d.Access.DB, To: s.o.Follower}
}

// DocumentsChanged tells the knowledge layer that a document store other than core's own has news in a scope. Without
// the call the news is found by looking for it twice a minute.
func (s *Server) DocumentsChanged(ctx context.Context, sc search.Scope) {
	s.d.DocumentsChanged(ctx, sc)
}

// ReadFile stores a file as a source of a scope, extracts from it and returns the upload as the workbench shows it
// (id, status, doc_id, facts, entities, error). A file that could be stored but not read is an upload whose status
// is failed, not an error.
func (s *Server) ReadFile(ctx context.Context, sc search.Scope, f File) (map[string]any, error) {
	ctx = scope.With(ctx, sc)
	if err := s.d.Search.Touch(ctx, sc); err != nil {
		return nil, err
	}
	in, err := s.d.IngestIn(ctx)
	if err != nil {
		return nil, err
	}
	v, err := in.Read(core.LearnHere(ctx), ingest.Drop{Name: f.Name, Data: f.Data, By: f.By, Modified: f.Modified})
	if fault.KindOf(err) != nil {
		return nil, fmt.Errorf("%w: %w", ErrRefused, err)
	}
	if err != nil {
		return nil, err
	}
	view, err := s.d.LearnUpload(ctx, v)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(view)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	return out, json.Unmarshal(b, &out)
}

// Gauges reports what the knowledge base holds, over every scope, as the argus.kb gauges. A process that serves can
// hand it to telemetry.AddGaugeSource. One process per database is enough.
func (s *Server) Gauges(ctx context.Context) error {
	if s.o.Follower != nil {
		if err := s.followed().Gauges(ctx); err != nil {
			return err
		}
	}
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
		if errors.Is(err, ErrNewer) {
			out["error"] = err.Error()
		}
	} else {
		out["store"], out["search"], out["search_lag_s"] = st["store"], st["engine"], st["lag_seconds"]
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(out)
}
