// The workbench page and its files, and the health check.

package gateway

import (
	"context"
	"io/fs"
	"net/http"

	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
)

// Version is the version /health reports.
var Version = "dev"

// staticRoutes registers the page, its files and /health.
func (g *Gateway) staticRoutes() {
	if g.Static != nil {
		files := http.StripPrefix("/app/", http.FileServerFS(g.Static))
		g.mux.Handle("GET /app/", files)
		g.mux.HandleFunc("GET /{$}", g.index)
	}
	g.handle("GET /health", g.health)
}

// index serves the workbench page.
func (g *Gateway) index(w http.ResponseWriter, _ *http.Request) {
	b, err := fs.ReadFile(g.Static, "index.html")
	if err != nil {
		http.Error(w, "no workbench page", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(withRUM(b))
}

// health answers GET /health.
func (g *Gateway) health(c *call) (any, error) {
	reg, err := g.D.Reg(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "ok", "version": Version, "backend": backendName(c.ctx),
		"ontology_version": o.VersionString()}, nil
}

// backendName is the extraction backend the request's settings choose.
func backendName(ctx context.Context) string {
	if kset.LLMOn(ctx, "extract") && kset.Effective(ctx).GetExtraction().GetBackend() != "heuristic" {
		return "model"
	}
	return "heuristic"
}
