// The routes of the samples: what there is to load, loading one into a namespace of its own, and deleting it.

package rest

import (
	"context"
	"net/http"
	"time"

	"github.com/gstamatakis95/argus-core/ports/access"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/namespaces"
	"github.com/gstamatakis95/argus-core/internal/samples"
)

// sampleRoutes registers the routes of the samples.
func (g *API) sampleRoutes() {
	g.handle("GET /ui/samples", access.WorkspaceRead, g.samples)
	g.handle("POST /ui/samples", access.OntologyEdit, g.loadSample)
	g.handle("DELETE /ui/samples", access.OntologyEdit, g.removeSample)
}

// sampleOut is one sample a person can load, with the namespace it is in once it was.
type sampleOut struct {
	ID        string           `json:"id"`
	Title     string           `json:"title"`
	Summary   string           `json:"summary"`
	About     string           `json:"about"`
	Sources   int              `json:"sources"`
	Namespace string           `json:"namespace,omitempty"`
	State     namespaces.State `json:"state,omitempty"`
	Error     string           `json:"error,omitempty"`
}

// currentSample is the sample that the request's namespace was made from, with its tour.
type currentSample struct {
	ID       string         `json:"id"`
	Title    string         `json:"title"`
	LoadedAt string         `json:"loaded_at"`
	Tour     []samples.Step `json:"tour"`
}

// samplesOut answers what can be loaded and what the namespace of the request is.
type samplesOut struct {
	Samples []sampleOut    `json:"samples"`
	Current *currentSample `json:"current"`
}

// samples answers GET /ui/samples.
func (g *API) samples(c *call) (any, error) {
	return g.samplesAnswer(c.ctx)
}

// samplesAnswer lists the samples with the namespaces they are in. The days of a tour count from when it was loaded.
func (g *API) samplesAnswer(ctx context.Context) (*samplesOut, error) {
	sc := scope.Of(ctx)
	list, err := g.d.Namespaces.List(ctx, sc.Tenant)
	if err != nil {
		return nil, err
	}
	out := &samplesOut{Samples: []sampleOut{}}
	for _, s := range samples.All() {
		x := sampleOut{ID: s.ID, Title: s.Title, Summary: s.Summary, About: s.About, Sources: len(s.Sources)}
		for _, n := range list {
			if n.Sample != s.ID {
				continue
			}
			x.Namespace, x.State, x.Error = n.Name, n.State, n.Error
			if n.Name == sc.Namespace && n.State == namespaces.Ready {
				at, err := time.Parse(time.RFC3339Nano, n.CreatedAt)
				if err != nil {
					return nil, err
				}
				out.Current = &currentSample{ID: s.ID, Title: s.Title, LoadedAt: n.CreatedAt, Tour: s.TourOn(at)}
			}
		}
		out.Samples = append(out.Samples, x)
	}
	return out, nil
}

// loadSample answers POST /ui/samples: it starts filling a namespace of its own with a sample. One that is there
// already is not loaded twice.
func (g *API) loadSample(c *call) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	s := samples.Find(in.ID)
	if s == nil {
		return nil, status(http.StatusNotFound, "there is no sample %q", in.ID)
	}
	if _, err := g.d.Namespaces.LoadSample(c.ctx, scope.Of(c.ctx).Tenant, s.ID, s.Title, c.actor()); err != nil {
		return nil, nsError(err)
	}
	v, err := g.samplesAnswer(c.ctx)
	return &Raw{Status: http.StatusAccepted, JSON: v}, err
}

// removeSample answers DELETE /ui/samples: it deletes the namespace of the request, the one whose rights were checked,
// with everything in it. Only a sample can be deleted.
func (g *API) removeSample(c *call) (any, error) {
	if err := g.d.Namespaces.RemoveSample(c.ctx, scope.Of(c.ctx), c.actor()); err != nil {
		return nil, nsError(err)
	}
	return g.samplesAnswer(c.ctx)
}
