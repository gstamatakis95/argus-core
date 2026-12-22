// The workbench page and its files, the health check and the namespace picker's list.

package gateway

import (
	"context"
	"io/fs"
	"net/http"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// Version is the version /health reports.
var Version = "dev"

// staticRoutes registers the page, its files, /health and /ui/namespaces.
func (g *Gateway) staticRoutes() {
	if g.Static != nil {
		files := http.StripPrefix("/app/", http.FileServerFS(g.Static))
		g.mux.Handle("GET /app/", files)
		g.mux.HandleFunc("GET /{$}", g.index)
	}
	g.handle("GET /health", g.health)
	g.handle("GET /ui/namespaces", g.namespaces)
	g.handle("POST /ui/namespaces", g.addNamespace)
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

// nsKey is where the default namespace keeps the list of created namespaces.
const nsKey = "namespaces"

// nsList reads the created namespaces of the tenant.
func (g *Gateway) nsList(ctx context.Context, tenant string) (map[string]map[string]any, *store.Store, error) {
	home, err := scope.New(tenant, scope.DefaultNamespace)
	if err != nil {
		return nil, nil, err
	}
	st, err := g.D.RegStore.For(ctx, home)
	if err != nil {
		return nil, nil, err
	}
	v, err := st.KVGet(ctx, nsKey, map[string]any{})
	if err != nil {
		return nil, nil, err
	}
	out := map[string]map[string]any{}
	if m, ok := v.(map[string]any); ok {
		for k, x := range m {
			if mm, ok := x.(map[string]any); ok {
				out[k] = mm
			}
		}
	}
	return out, st, nil
}

// nsAnswer is the picker's answer: the tenant, the current namespace and every namespace, oldest first.
func (g *Gateway) nsAnswer(ctx context.Context) (any, error) {
	s := scoped(ctx)
	meta, _, err := g.nsList(ctx, s.Tenant)
	if err != nil {
		return nil, err
	}
	names := []string{scope.DefaultNamespace}
	for n := range meta {
		if n != scope.DefaultNamespace {
			names = append(names, n)
		}
	}
	at := func(n string) string { return str(meta[n]["created_at"]) }
	sort.SliceStable(names, func(i, j int) bool {
		if at(names[i]) != at(names[j]) {
			return at(names[i]) < at(names[j])
		}
		return names[i] < names[j]
	})
	list := make([]map[string]any, 0, len(names))
	for _, n := range names {
		title := str(meta[n]["title"])
		if title == "" {
			title = n
		}
		list = append(list, map[string]any{"name": n, "title": title})
	}
	return map[string]any{"tenant": s.Tenant, "current": s.Namespace, "namespaces": list}, nil
}

// namespaces answers GET /ui/namespaces.
func (g *Gateway) namespaces(c *call) (any, error) {
	return g.nsAnswer(c.ctx)
}

// addNamespace answers POST /ui/namespaces: it records a new namespace of the tenant.
func (g *Gateway) addNamespace(c *call) (any, error) {
	var in struct {
		Name  any `json:"name"`
		Title any `json:"title"`
	}
	if err := c.decode(&in); err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	s := scoped(c.ctx)
	name := strings.ToLower(strings.TrimSpace(str(in.Name)))
	if _, err := scope.New(s.Tenant, name); err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	meta, st, err := g.nsList(c.ctx, s.Tenant)
	if err != nil {
		return nil, err
	}
	if _, ok := meta[name]; !ok {
		title := str(in.Title)
		if title == "" {
			title = name
		}
		if len(title) > 200 {
			title = title[:200]
		}
		all := map[string]any{}
		for k, v := range meta {
			all[k] = v
		}
		all[name] = map[string]any{"title": title, "created_at": store.Now()}
		if err := st.KVSet(c.ctx, nsKey, all); err != nil {
			return nil, err
		}
	}
	return g.nsAnswer(c.ctx)
}

// backendName is the extraction backend the request's settings choose.
func backendName(ctx context.Context) string {
	if kset.LLMOn(ctx, "extract") && kset.Effective(ctx).GetExtraction().GetBackend() != "heuristic" {
		return "model"
	}
	return "heuristic"
}
