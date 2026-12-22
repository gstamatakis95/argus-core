// The upload routes (uploads.py) and the alert badge.

package rest

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// uploadRoutes registers the upload and alert badge routes.
func (g *API) uploadRoutes() {
	g.handle("POST /ui/uploads", g.upload)
	g.handle("GET /ui/uploads", g.uploads)
	g.handle("GET /ui/uploads/{id}", g.oneUpload)
	g.handle("GET /ui/team/alerts/count", g.alertCount)
}

// day is a YYYY-MM-DD date.
var day = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// upload answers POST /ui/uploads: the body is the file; reading goes on in the background.
func (g *API) upload(c *call) (any, error) {
	in, err := g.D.G(c.ctx)
	if err != nil {
		return nil, err
	}
	name := c.q("name", "")
	limit := int64(kset.Effective(c.ctx).GetUploads().GetMaxMb())
	if n, err := strconv.ParseInt(c.r.Header.Get("content-length"), 10, 64); err == nil && limit > 0 &&
		n > limit*1024*1024 {
		return nil, status(413, "%s is larger than %d MB.", ingest.CleanName(name), limit)
	}
	by, _ := url.QueryUnescape(c.r.Header.Get("x-argus-actor"))
	mod := c.q("modified", "")
	if !day.MatchString(mod) {
		mod = ""
	}
	v, err := in.Accept(c.ctx, ingest.Drop{Name: name, Data: c.body, By: by, Modified: mod})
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
	views, err := g.D.UploadViews(c.ctx, []ingest.UploadView{v})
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
	in, err := g.D.G(c.ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, i := range strings.Split(c.q("ids", ""), ",") {
		if i != "" {
			ids = append(ids, i)
		}
	}
	l, err := in.Uploads(c.ctx, ids, min(limit, 200))
	if err != nil {
		return nil, err
	}
	views, err := g.D.UploadViews(c.ctx, l.Items)
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": views, "accepts": l.Accepts, "max_mb": l.MaxMB, "backend": backendName(c.ctx)}, nil
}

// oneUpload answers GET /ui/uploads/{id}.
func (g *API) oneUpload(c *call) (any, error) {
	in, err := g.D.G(c.ctx)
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
	views, err := g.D.UploadViews(c.ctx, []ingest.UploadView{v})
	if err != nil {
		return nil, err
	}
	return views[0], nil
}

// alertCount answers GET /ui/team/alerts/count: the actor's open and unread alerts, after a scan for new changes.
func (g *API) alertCount(c *call) (any, error) {
	a, err := g.D.Alerts.For(c.ctx, scoped(c.ctx))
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
