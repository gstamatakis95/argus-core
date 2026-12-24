// Package rest serves the workbench over HTTP: one handler for every REST path, a middleware that binds each request to
// its scope (the lab's rule: default tenant, namespace from the argus_ns cookie, the x-argus-namespace header or ?ns=),
// its point in time (valid_at, tx_at) and its settings overrides (the Argus-Settings header or a `settings` field in
// the JSON body), and the shape of an error ({"detail": ...}). What the routes answer with comes from internal/core.
package rest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/workbench"
)

// Options are the choices of a host. The zero value of each is the lab's: no UI files, no token, the namespace the
// browser chose, and the roles of the team as the only rule on who may do what.
type Options struct {
	Static  fs.FS                                      // the UI files (index.html, js/, ...), none when nil
	Guides  http.Handler                               // the guides at /docs, a link to GitHub when nil
	Version string                                     // the version the UI reports
	RUM     workbench.RUM                              // the browser monitoring of the workbench, none when empty
	Token   string                                     // the bearer token the routes under /ui need, none when empty
	Scope   func(r *http.Request) (scope.Scope, error) // the scope of a request, LabScope when nil
	Auth    access.Authenticator                       // who asks. With one, the roles of the team do not count
	Authz   access.Authorizer                          // what they may do besides the route, everything when nil
}

// API serves the REST paths of the workbench over the domains.
type API struct {
	Options
	d   *core.Domains
	mux *http.ServeMux
	// served are the patterns of the routes. Agents reach each of them, which a test checks.
	served []string
}

// New builds the REST API.
func New(d *core.Domains, o Options) *API {
	if o.Scope == nil {
		o.Scope = LabScope
	}
	g := &API{Options: o, d: d, mux: http.NewServeMux()}
	g.routes()
	return g
}

// routes registers every route group.
func (g *API) routes() {
	g.staticRoutes()
	g.settingsRoutes()
	g.registryRoutes()
	g.sourceRoutes()
	g.knowledgeRoutes()
	g.suggestionRoutes()
	g.agentChangeRoutes()
	g.workbenchRoutes()
	g.teamRoutes()
	g.teamWorkRoutes()
	g.graphRoutes()
	g.namespaceRoutes()
	g.sampleRoutes()
	g.uploadRoutes()
	g.kbRoutes()
	g.alignRoutes()
	g.temporalRoutes()
	g.filmRoutes()
	g.knowledgeAPIRoutes()
	g.alertRoutes()
	g.askRoutes()
	g.automationRoutes()
	g.searchRoutes()
	g.serviceRoutes()
	g.sparqlRoutes()
}

// noView are the paths that always read the present.
var noView = []string{"/ui/team/pulse", "/ui/team/me", "/ui/team/notifications", "/temporal/diff", "/app/",
	"/health", "/ui/namespaces", "/ui/samples"}

// ServeHTTP binds the request's scope, point in time and settings, then routes it.
func (g *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, err := g.bind(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, detail(err.Error()))
		return
	}
	limitBody(ctx, w, r)
	gt := g.gate(w, r.WithContext(ctx))
	if gt == nil {
		return
	}
	r = gt.r
	if gt.member != "" {
		ctx = context.WithValue(ctx, memberKey{}, gt.member)
	}
	if gt.role != "" {
		ctx = context.WithValue(ctx, roleKey{}, gt.role)
	}
	if g.Token != "" && r.Header.Get("Authorization") != "Bearer "+g.Token && strings.HasPrefix(r.URL.Path, "/ui") {
		writeJSON(w, http.StatusUnauthorized, detail("missing or wrong bearer token"))
		return
	}
	if ctx, err = viewOf(ctx, r); err == nil {
		ctx, err = g.overridesOf(ctx, r, gt)
	}
	if err != nil {
		refuse(w, err)
		return
	}
	w.Header().Set("x-argus-now", store.Now())
	sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
	r = r.WithContext(ctx)
	g.mux.ServeHTTP(sw, r)
	rpc.SetRoute(ctx, r.Pattern)
	if sw.code < 300 && len(gt.targets) > 0 {
		g.afterWrite(ctx, gt.actor, gt.targets)
	}
}

// refuse answers a request that cannot be served as asked: with the error's own status, else 400.
func refuse(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	if he, ok := errors.AsType[*httpError](err); ok {
		code = he.status
	}
	writeJSON(w, code, detail(err.Error()))
}

// bind returns the request's context with its scope, which is recorded as served.
func (g *API) bind(r *http.Request) (context.Context, error) {
	s, err := g.Scope(r)
	if err != nil {
		return nil, err
	}
	if err := g.d.Search.Touch(r.Context(), s); err != nil {
		return nil, err
	}
	return scope.With(r.Context(), s), nil
}

// LabScope is the lab's rule: the default tenant and the namespace the browser chose.
func LabScope(r *http.Request) (scope.Scope, error) {
	ns := r.Header.Get("x-argus-namespace")
	if ns == "" {
		if c, err := r.Cookie("argus_ns"); err == nil {
			ns, _ = url.QueryUnescape(c.Value)
		}
	}
	if ns == "" {
		ns = r.URL.Query().Get("ns")
	}
	if ns == "" {
		ns = scope.DefaultNamespace
	}
	return scope.New(scope.DefaultTenant, ns)
}

// viewOf binds the point in time a request names. The past is read-only.
func viewOf(ctx context.Context, r *http.Request) (context.Context, error) {
	q := r.URL.Query()
	va, ta := q.Get("valid_at"), q.Get("tx_at")
	if va == "" {
		va = r.Header.Get("x-valid-at")
	}
	if ta == "" {
		ta = r.Header.Get("x-tx-at")
	}
	if va == "" && ta == "" {
		return ctx, nil
	}
	for _, p := range noView {
		if strings.HasPrefix(r.URL.Path, p) {
			return ctx, nil
		}
	}
	p, err := knownPoint(va, ta)
	if err != nil {
		return ctx, fmt.Errorf("valid_at and tx_at must be ISO-8601 dates or instants: %w", err)
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !strings.HasPrefix(r.URL.Path, "/temporal/sparql") {
		return ctx, &httpError{status: http.StatusConflict,
			msg: "this request names a point in time (valid_at / tx_at), the past is read-only"}
	}
	return store.WithView(ctx, p), nil
}

// knownPoint reads a point in time. What will be known later cannot be told, so a transaction time in the future is the
// latest belief, and no answer about it is kept as an answer about the past.
func knownPoint(validAt, txAt string) (bitemporal.Point, error) {
	p, err := bitemporal.PointOf(validAt, txAt)
	if err == nil && p.TxAt != "" && !startsBefore(p.TxAt, bitemporal.Today()) {
		p.TxAt = ""
	}
	return p, err
}

// overridesOf binds the request's settings overrides: the Argus-Settings header, else the body's settings field. The
// body of an upload is a file, whatever is in it.
func (g *API) overridesOf(ctx context.Context, r *http.Request, gt *gated) (context.Context, error) {
	raw := r.Header.Get(rpc.SettingsHeader)
	if raw == "" && r.URL.Path != uploadsPath && strings.Contains(r.Header.Get("Content-Type"), "json") {
		body, err := bodyOf(r)
		if err != nil {
			return ctx, err
		}
		var m struct {
			Settings json.RawMessage `json:"settings"`
		}
		if json.Unmarshal(body, &m) == nil && len(m.Settings) > 0 && string(m.Settings) != "null" {
			raw = string(m.Settings)
		}
	}
	if raw == "" {
		return ctx, nil
	}
	asked, err := g.asking(ctx, r, gt)
	if err != nil {
		return ctx, err
	}
	out, err := rpc.WithOverrides(asked, raw)
	if errors.Is(err, rpc.ErrOverride) {
		return ctx, status(http.StatusForbidden, "%s", err.Error())
	}
	return out, err
}

// asking binds who decides what the caller may do, besides the route itself: the caller's role on the team when it
// counts, and the host.
func (g *API) asking(ctx context.Context, r *http.Request, gt *gated) (context.Context, error) {
	if g.Auth == nil || g.Authz == nil {
		if gt.role != "" {
			ctx = access.WithAuthorizer(ctx, byRole(gt.role))
		}
		return ctx, nil
	}
	p, err := g.principal(r)
	ctx = access.WithPrincipal(ctx, p)
	if gt.role != "" {
		return access.WithAuthorizer(ctx, rpc.Both(byRole(gt.role), g.Authz)), err
	}
	return access.WithAuthorizer(ctx, g.Authz), err
}

// httpError is an error with its HTTP status.
type httpError struct {
	status int
	msg    string
}

// Error is the detail.
func (e *httpError) Error() string { return e.msg }

// status makes an error with a status.
func status(code int, format string, args ...any) error {
	return &httpError{status: code, msg: fmt.Sprintf(format, args...)}
}

// detail is the body of an error.
func detail(msg string) map[string]any {
	return map[string]any{"detail": msg}
}

// writeJSON writes a JSON body.
func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := marshal(v)
	if err != nil {
		code, b = http.StatusInternalServerError, []byte(`{"detail":"cannot encode the answer"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

// marshal encodes without HTML escaping.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Raw is an answer that is not JSON, or JSON with another status.
type Raw struct {
	Status int
	Media  string
	Body   string
	JSON   any
}

// call is one request as a route sees it.
type call struct {
	ctx  context.Context
	r    *http.Request
	w    http.ResponseWriter
	body []byte
}

// path returns a path parameter.
func (c *call) path(name string) string {
	return c.r.PathValue(name)
}

// q returns a query parameter, or def when it is absent.
func (c *call) q(name, def string) string {
	if v, ok := c.r.URL.Query()[name]; ok && len(v) > 0 {
		return v[0]
	}
	return def
}

// qint reads an integer query parameter, which counts something and so is never negative.
func (c *call) qint(name string, def int) (int, error) {
	v := c.q(name, "")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, status(http.StatusUnprocessableEntity, "%s must be an integer", name)
	}
	if n < 0 {
		return 0, status(http.StatusUnprocessableEntity, "%s must not be negative", name)
	}
	return n, nil
}

// qbool reads a boolean query parameter, written in any of the usual ways.
func (c *call) qbool(name string, def bool) bool {
	switch strings.ToLower(c.q(name, "")) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

// actorHeader names the person a request acts for, escaped as encodeURIComponent and url.PathEscape do.
const actorHeader = "x-argus-actor"

// actorOf is the person a request names, empty when it names none.
func actorOf(r *http.Request) string {
	name, _ := url.PathUnescape(r.Header.Get(actorHeader))
	return name
}

// actor is the person the request acts for: the team member the gate found, else the one it names, else reviewer.
func (c *call) actor() string {
	return cmp.Or(c.member(), cmp.Or(actorOf(c.r), "reviewer"))
}

// memberKey is the context key of the name of the team member who acts.
type memberKey struct{}

// roleKey is the context key of the role of the caller, which is there when it counts.
type roleKey struct{}

// member is the name of the team member who acts, empty when the caller is not on the team.
func (c *call) member() string {
	name, _ := c.ctx.Value(memberKey{}).(string)
	return name
}

// reviewer is who a write is recorded under when its route takes a reviewer parameter: the team member who acts, else
// the one the caller names.
func (c *call) reviewer() string {
	if m := c.member(); m != "" {
		return m
	}
	return c.q("reviewer", c.actor())
}

// decode reads the JSON body into v. An empty body leaves v as it is. The reviewer of a team member's write is the
// member, whoever the body names and however it spells the key.
func (c *call) decode(v any) error {
	if len(bytes.TrimSpace(c.body)) > 0 {
		if err := json.Unmarshal(c.body, v); err != nil {
			return status(http.StatusUnprocessableEntity, "invalid body: %v", err)
		}
	}
	if m := c.member(); m != "" {
		by, err := json.Marshal(map[string]string{"reviewer": m})
		if err != nil {
			return err
		}
		return json.Unmarshal(by, v)
	}
	return nil
}

// route is a route's function.
type route func(c *call) (any, error)

// handle registers a route.
func (g *API) handle(pattern string, fn route) {
	g.served = append(g.served, pattern)
	g.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		body, err := bodyOf(r)
		if err != nil {
			writeError(w, r, err)
			return
		}
		v, err := fn(&call{ctx: r.Context(), r: r, w: w, body: body})
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeAnswer(w, v)
	})
}

// writeAnswer writes a route's answer.
func writeAnswer(w http.ResponseWriter, v any) {
	raw, ok := v.(*Raw)
	if !ok {
		writeJSON(w, http.StatusOK, v)
		return
	}
	code := raw.Status
	if code == 0 {
		code = http.StatusOK
	}
	if raw.Media == "" {
		writeJSON(w, code, raw.JSON)
		return
	}
	w.Header().Set("Content-Type", raw.Media+"; charset=utf-8")
	w.WriteHeader(code)
	_, _ = io.WriteString(w, raw.Body)
}

// writeError maps a domain error to its status and detail. A failure because the caller left is no error in the log.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	code, msg := classify(err)
	if code >= 500 && !errors.Is(r.Context().Err(), context.Canceled) {
		slog.Error("rest", "err", err)
	}
	writeJSON(w, code, detail(msg))
}
