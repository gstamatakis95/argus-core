// The upload routes (uploads.py), the alert badge, and the lists the shell asks for on every screen whose Python
// screens are not ported yet (saved views, conflicts, competency questions), which answer empty.

package gateway

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/ingest"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
)

// uploadRoutes registers the upload, alert badge and empty list routes.
func (g *Gateway) uploadRoutes() {
	g.handle("POST /ui/uploads", g.upload)
	g.handle("GET /ui/uploads", g.uploads)
	g.handle("GET /ui/uploads/{id}", g.oneUpload)
	g.handle("GET /ui/team/alerts/count", g.alertCount)
	g.handle("GET /ui/team/views", emptyList)
	g.handle("GET /competency-questions", emptyList)
	g.handle("GET /ui/team/conflicts", g.conflicts)
}

// emptyList answers an empty list.
func emptyList(*call) (any, error) {
	return []any{}, nil
}

// day is a YYYY-MM-DD date.
var day = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// upload answers POST /ui/uploads: the body is the file; reading goes on in the background.
func (g *Gateway) upload(c *call) (any, error) {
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
	by, _ := url.QueryUnescape(c.r.Header.Get("x-ontosvc-actor"))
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
	return &Raw{Status: 202, JSON: v}, nil
}

// uploads answers GET /ui/uploads.
func (g *Gateway) uploads(c *call) (any, error) {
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
	out := toMap(l)
	out["backend"] = backendName(c.ctx)
	return out, nil
}

// oneUpload answers GET /ui/uploads/{id}.
func (g *Gateway) oneUpload(c *call) (any, error) {
	in, err := g.D.G(c.ctx)
	if err != nil {
		return nil, err
	}
	v, err := in.Upload(c.ctx, c.path("id"))
	if errors.Is(err, ingest.ErrNotFound) {
		return nil, status(404, "no such upload")
	}
	return v, err
}

// alertCount answers GET /ui/team/alerts/count: the actor's open and unread alerts.
func (g *Gateway) alertCount(c *call) (any, error) {
	a, err := g.D.Alerts.For(c.ctx, scoped(c.ctx))
	if err != nil {
		return nil, err
	}
	open, unread, latest, err := a.Count(c.ctx, c.actor())
	if err != nil {
		return nil, err
	}
	l := pickAll(latest, "id", "kind", "title", "created_at")
	return map[string]any{"open": open, "unread": unread, "latest": l}, nil
}

// conflicts answers GET /ui/team/conflicts. Only the counts are ported; the lists come back empty.
func (g *Gateway) conflicts(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	n, err := r.Conflicts(c.ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"counts": n, "values": []any{}, "contradictions": []any{}, "duplicates": []any{},
		"schema": []any{}, "locks": []any{}}, nil
}
