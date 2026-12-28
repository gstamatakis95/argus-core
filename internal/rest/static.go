// The workbench page and its files, the guides, and the health check.

package rest

import (
	"context"
	"io/fs"
	"net/http"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/workbench"
)

// guidesOnline is where the workbench's link to the guides leads in a program that was built without them.
const guidesOnline = "https://github.com/gstamatakis95/argus-knowledge-base/tree/main/docs/pages"

// PagePolicy is the Content-Security-Policy of every answer.
const PagePolicy = "base-uri 'self'; frame-ancestors 'self'; object-src 'none'"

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
	g.served[healthPath] = access.Anyone
	g.mux.HandleFunc(healthPath, g.health)
}

// index serves the workbench page. It runs no script but its own, unless the host added some.
func (g *API) index(w http.ResponseWriter, _ *http.Request) {
	b, err := fs.ReadFile(g.Static, "index.html")
	if err != nil {
		http.Error(w, "no workbench page", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if g.Head == "" {
		w.Header().Set("Content-Security-Policy", PagePolicy+"; script-src 'self'")
	}
	_, _ = w.Write(workbench.WithHead(b, g.Head))
}

// healthPath is the route a load balancer asks. Anybody may.
const healthPath = "GET /health"

// health answers GET /health about the default namespace of the default workspace.
func (g *API) health(w http.ResponseWriter, r *http.Request) {
	ctx := scope.With(r.Context(), scope.Default)
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		writeError(w, r, err)
		return
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": g.Version, "backend": backendName(ctx),
		"ontology_version": o.VersionString()})
}

// backendName is the extraction backend the request's settings choose.
func backendName(ctx context.Context) string {
	if kset.LLMOn(ctx, "extract") && kset.Effective(ctx).GetExtraction().GetBackend() != "heuristic" {
		return "model"
	}
	return "heuristic"
}
