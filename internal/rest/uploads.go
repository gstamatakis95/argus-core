// The upload routes (uploads.py) and the alert badge.

package rest

import (
	"errors"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// uploadRoutes registers the upload and alert badge routes.
func (g *API) uploadRoutes() {
	g.handle("POST "+uploadsPath, access.SourcesUpload, g.upload)
	g.handle("GET "+uploadsPath, access.OntologyRead, g.uploads)
	g.handle("GET /ui/uploads/{id}", access.OntologyRead, g.oneUpload)
	g.handle("GET /ui/team/alerts/count", access.OntologyRead, g.alertCount)
}

// upload answers POST /ui/uploads: the body is the file. Reading goes on in the background.
func (g *API) upload(c *call) (any, error) {
	in, err := g.d.IngestIn(c.ctx)
	if err != nil {
		return nil, err
	}
	mod := c.q("modified", "")
	if _, err := time.Parse(time.DateOnly, mod); mod != "" && err != nil {
		return nil, status(400, "modified must be a day of the calendar, written as YYYY-MM-DD")
	}
	v, err := in.Accept(c.ctx, ingest.Drop{Name: c.q("name", ""), Data: c.body,
		By: c.named(), Modified: mod})
	switch {
	case errors.Is(err, ingest.ErrTooLarge):
		return nil, status(413, "%s", err.Error())
	case errors.Is(err, ingest.ErrInvalid):
		code := 400
		if strings.Contains(err.Error(), "kind of file") {
			code = 415
		}
		return nil, status(code, "%s", strings.TrimPrefix(err.Error(), "invalid: "))
	case err != nil:
		return nil, err
	}
	views, err := g.d.UploadViews(c.ctx, []ingest.UploadView{v})
	if err != nil {
		return nil, err
	}
	return &Raw{Status: 202, JSON: views[0]}, nil
}

// uploads answers GET /ui/uploads.
func (g *API) uploads(c *call) (any, error) {
	limit, err := c.qint("limit", 30)
	if err != nil {
		return nil, err
	}
	in, err := g.d.IngestIn(c.ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for i := range strings.SplitSeq(c.q("ids", ""), ",") {
		if i != "" {
			ids = append(ids, i)
		}
	}
	l, err := in.Uploads(c.ctx, ids, min(limit, 200))
	if err != nil {
		return nil, err
	}
	views, err := g.d.UploadViews(c.ctx, l.Items)
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": views, "accepts": l.Accepts, "max_mb": l.MaxMB, "backend": backendName(c.ctx)}, nil
}

// oneUpload answers GET /ui/uploads/{id}.
func (g *API) oneUpload(c *call) (any, error) {
	in, err := g.d.IngestIn(c.ctx)
	if err != nil {
		return nil, err
	}
	v, err := in.Upload(c.ctx, c.path("id"))
	if errors.Is(err, ingest.ErrNotFound) {
		return nil, status(404, "no such upload")
	}
	if err != nil {
		return nil, err
	}
	views, err := g.d.UploadViews(c.ctx, []ingest.UploadView{v})
	if err != nil {
		return nil, err
	}
	return views[0], nil
}

// alertCount answers GET /ui/team/alerts/count: the actor's open and unread alerts, after a scan for new changes.
func (g *API) alertCount(c *call) (any, error) {
	a, err := g.d.Alerts.For(c.ctx, scope.Of(c.ctx))
	if err != nil {
		return nil, err
	}
	if store.ViewOf(c.ctx) == nil {
		if _, err := a.Scan(c.ctx, alerts.ScanOptions{IfChanged: true}); err != nil {
			return nil, err
		}
	}
	open, unread, latest, err := a.Count(c.ctx, c.actor())
	if err != nil {
		return nil, err
	}
	l := pickAll(latest, "id", "kind", "title", "created_at")
	return map[string]any{"open": open, "unread": unread, "latest": l}, nil
}
