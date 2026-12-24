// The workbench page and its files, the guides, and the health check.

package rest

import (
	"context"
	"io/fs"
	"net/http"

	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/workbench"
)

// guidesOnline is where the workbench's link to the guides leads in a program that was built without them.
const guidesOnline = "https://github.com/gstamatakis95/argus-core/blob/main/docs/README.md"

// staticRoutes registers the page, its files, the guides and /health.
func (g *API) staticRoutes() {
	if g.Static != nil {
		files := http.StripPrefix("/app/", http.FileServerFS(g.Static))
		g.mux.Handle("GET /app/", files)
		g.mux.HandleFunc("GET /{$}", g.index)
	}
	if g.Guides != nil {
		g.mux.Handle("GET /docs/", g.Guides)
		g.mux.Handle("GET /llms.txt", http.RedirectHandler("/docs/llms.txt", http.StatusFound))
	} else {
		g.mux.Handle("GET /docs/", http.RedirectHandler(guidesOnline, http.StatusFound))
	}
	g.handle("GET /health", g.health)
}

// index serves the workbench page.
func (g *API) index(w http.ResponseWriter, _ *http.Request) {
	b, err := fs.ReadFile(g.Static, "index.html")
	if err != nil {
		http.Error(w, "no workbench page", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(workbench.Monitored(b, g.Version, g.RUM))
}

// health answers GET /health.
func (g *API) health(c *call) (any, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "ok", "version": g.Version, "backend": backendName(c.ctx),
		"ontology_version": o.VersionString()}, nil
}

// backendName is the extraction backend the request's settings choose.
func backendName(ctx context.Context) string {
	if kset.LLMOn(ctx, "extract") && kset.Effective(ctx).GetExtraction().GetBackend() != "heuristic" {
		return "model"
	}
	return "heuristic"
}
