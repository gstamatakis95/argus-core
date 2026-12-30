// The alert routes beside the list, the count and the watch panel (lab/http/alerts.py): scanning now, reading and
// closing alerts, snoozing and extending them, the caller's watches and their notification preferences. They live
// under /ui/team, so the team gate names the caller.

package rest

import (
	"net/http"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// alertRoutes registers the alert routes.
func (g *API) alertRoutes() {
	g.handle("GET /ui/team/alerts/count", access.OntologyRead, g.alertCount)
	g.handle("POST /ui/team/alerts/scan", access.OntologyRead, g.alertScan)
	g.handle("POST /ui/team/alerts/read", access.OntologyRead, g.alertRead)
	g.handle("POST /ui/team/alerts/done", access.OntologyRead, g.alertDone)
	g.handle("GET /ui/team/alerts/watches", access.OntologyRead, g.myWatches)
	g.handle("POST /ui/team/alerts/watches", access.OntologyRead, g.watch)
	g.handle("PATCH /ui/team/alerts/watches/{id}", access.OntologyRead, g.patchWatch)
	g.handle("DELETE /ui/team/alerts/watches/{id}", access.OntologyRead, g.unwatch)
	g.handle("GET /ui/team/alerts/prefs", access.OntologyRead, g.getPrefs)
	g.handle("PUT /ui/team/alerts/prefs", access.OntologyRead, g.setPrefs)
	g.handle("POST /ui/team/alerts/{id}/state", access.OntologyRead, g.alertState)
	g.handle("POST /ui/team/alerts/{id}/snooze", access.OntologyRead, g.alertSnooze)
	g.handle("POST /ui/team/alerts/{id}/extend", access.ReviewDecide, g.alertExtend)
}

// alertsOf is the alerts domain of the request's scope.
func (g *API) alertsOf(c *call) (*alerts.Alerts, error) {
	return g.d.Alerts.For(c.ctx, scope.Of(c.ctx))
}

// alertScan answers POST /ui/team/alerts/scan, today moves the clock for end dates, for a curator.
func (g *API) alertScan(c *call) (any, error) {
	today := c.q("today", "")
	if today != "" {
		t, err := bitemporal.NormTime(today)
		if err != nil {
			return nil, status(http.StatusBadRequest, "%s", err.Error())
		}
		today = t
	}
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	if today != "" {
		if err := a.MayMove(c.ctx); err != nil {
			return nil, err
		}
	}
	if store.ViewOf(c.ctx) != nil {
		return map[string]any{"skipped": "looking at the past"}, nil
	}
	r, err := a.Scan(c.ctx, alerts.ScanOptions{Today: today})
	if err != nil {
		return nil, err
	}
	if r.Skipped != "" {
		return map[string]any{"skipped": r.Skipped}, nil
	}
	by := r.ByKind
	if by == nil {
		by = map[string]int{}
	}
	return map[string]any{"events": r.Events, "alerts": r.Alerts, "by_kind": by}, nil
}

// idsIn is a body naming alerts. None means all.
type idsIn struct {
	IDs []string `json:"ids"`
}

// alertRead answers POST /ui/team/alerts/read.
func (g *API) alertRead(c *call) (any, error) {
	var in idsIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	n, err := a.MarkRead(c.ctx, c.actor(), in.IDs)
	if err != nil {
		return nil, err
	}
	return map[string]any{"read": n}, nil
}

// alertDone answers POST /ui/team/alerts/done.
func (g *API) alertDone(c *call) (any, error) {
	var in idsIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	n, err := a.DoneAll(c.ctx, c.actor(), in.IDs)
	if err != nil {
		return nil, err
	}
	return map[string]any{"done": n}, nil
}

// myWatches answers GET /ui/team/alerts/watches.
func (g *API) myWatches(c *call) (any, error) {
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	rows, err := a.MyWatches(c.ctx, c.actor())
	if err != nil {
		return nil, err
	}
	return scopedRows(c.ctx, rows), nil
}

// watchIn is the body of POST /ui/team/alerts/watches.
type watchIn struct {
	Kind       *string  `json:"kind"`
	ID         *string  `json:"id"`
	Scope      string   `json:"scope"`
	Properties []string `json:"properties"`
	Kinds      []string `json:"kinds"`
}

// watch answers POST /ui/team/alerts/watches (201).
func (g *API) watch(c *call) (any, error) {
	in := watchIn{Scope: "all"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.Kind == nil || in.ID == nil {
		return nil, status(http.StatusUnprocessableEntity, "kind and id are required")
	}
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	w, err := a.Watch(c.ctx, c.actor(), alerts.WatchIn{Kind: *in.Kind, ID: *in.ID, Scope: in.Scope,
		Properties: in.Properties, Kinds: in.Kinds})
	if err != nil {
		return nil, err
	}
	return &Raw{Status: http.StatusCreated, JSON: withScope(c.ctx, w)}, nil
}

// watchPatchIn is the body of PATCH /ui/team/alerts/watches/{id}.
type watchPatchIn struct {
	Scope      *string   `json:"scope"`
	Properties *[]string `json:"properties"`
	Kinds      *[]string `json:"kinds"`
}

// patchWatch answers PATCH /ui/team/alerts/watches/{id}.
func (g *API) patchWatch(c *call) (any, error) {
	var in watchPatchIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	w, err := a.PatchWatch(c.ctx, c.actor(), c.path("id"), alerts.WatchPatch{Scope: in.Scope,
		Properties: in.Properties, Kinds: in.Kinds})
	if err != nil {
		return nil, err
	}
	return withScope(c.ctx, w), nil
}

// unwatch answers DELETE /ui/team/alerts/watches/{id}.
func (g *API) unwatch(c *call) (any, error) {
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	if err := a.Unwatch(c.ctx, c.actor(), c.path("id")); err != nil {
		return nil, err
	}
	return map[string]any{"removed": c.path("id")}, nil
}

// getPrefs answers GET /ui/team/alerts/prefs.
func (g *API) getPrefs(c *call) (any, error) {
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	return a.GetPrefs(c.ctx, c.actor())
}

// prefsIn is the body of PUT /ui/team/alerts/prefs.
type prefsIn struct {
	Reviewed *bool `json:"reviewed"`
	Assigned *bool `json:"assigned"`
	Owned    *bool `json:"owned"`
	SoonDays *int  `json:"soon_days"`
}

// setPrefs answers PUT /ui/team/alerts/prefs.
func (g *API) setPrefs(c *call) (any, error) {
	var in prefsIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	return a.SetPrefs(c.ctx, c.actor(), alerts.PrefsIn{Reviewed: in.Reviewed, Assigned: in.Assigned, Owned: in.Owned,
		SoonDays: in.SoonDays})
}

// alertState answers POST /ui/team/alerts/{id}/state.
func (g *API) alertState(c *call) (any, error) {
	var in struct {
		State *string `json:"state"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.State == nil {
		return nil, status(http.StatusUnprocessableEntity, "state is required")
	}
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	if err := a.SetState(c.ctx, c.actor(), c.path("id"), *in.State); err != nil {
		return nil, err
	}
	return map[string]any{"id": c.path("id"), "state": *in.State}, nil
}

// alertSnooze answers POST /ui/team/alerts/{id}/snooze, 0 days wakes it up.
func (g *API) alertSnooze(c *call) (any, error) {
	in := struct {
		Days int `json:"days"`
	}{Days: 1}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.Days < 0 || in.Days > 90 {
		return nil, status(http.StatusUnprocessableEntity, "days must be between 0 and 90")
	}
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	until, err := a.Snooze(c.ctx, c.actor(), c.path("id"), in.Days)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": c.path("id"), "snoozed_until": loose.OrNil(until)}, nil
}

// alertExtend answers POST /ui/team/alerts/{id}/extend: the fact holds longer, or until a source says otherwise.
func (g *API) alertExtend(c *call) (any, error) {
	var in struct {
		ValidTo *string `json:"valid_to"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := g.alertsOf(c)
	if err != nil {
		return nil, err
	}
	fid, vt, err := a.Extend(c.ctx, c.actor(), c.path("id"), basic.Deref(in.ValidTo))
	if err != nil {
		return nil, err
	}
	return map[string]any{"fact_id": fid, "valid_to": loose.OrNil(vt)}, nil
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
