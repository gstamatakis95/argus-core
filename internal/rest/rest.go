// Package rest serves the workbench over HTTP: one handler for every REST path. Each names the right it needs, and is
// reached with the request's scope (the workspace of the caller, and the namespace from the argus_ns cookie, the
// x-argus-namespace header or ?ns=), its point in time (valid_at, tx_at) and its settings overrides (the Argus-Settings
// header or a `settings` field in the JSON body). An error is {"detail": ...}. What the routes answer with comes from
// internal/core.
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

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/guard"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Options are the choices of a host. Only Guard is needed.
type Options struct {
	Guard   *guard.Guard // who asks, and what they may do
	Static  fs.FS        // the UI files (index.html, js/, ...), none when nil
	Guides  http.Handler // the guides at /docs, a link to GitHub when nil
	Version string       // the version the UI reports
	Head    string       // HTML of the host at the end of the head of the workbench page
}

// API serves the REST paths of the workbench over the domains.
type API struct {
	Options
	d   *core.Domains
	mux *http.ServeMux
	// served are the patterns of the routes, each with the right it needs. Tests check that agents reach all of them,
	// and that nobody does without the right.
	served map[string]string
}

// New builds the REST API.
func New(d *core.Domains, o Options) *API {
	g := &API{Options: o, d: d, mux: http.NewServeMux(), served: map[string]string{}}
	g.routes()
	return g
}

// routes registers every route group.
func (g *API) routes() {
	g.staticRoutes()
	g.settingsRoutes()
	g.registryRoutes()
	g.mergingRoutes()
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

// ServeHTTP routes a request. What is around a route is in handle.
func (g *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("x-argus-now", store.Now())
	g.mux.ServeHTTP(w, r)
	rpc.SetRoute(r.Context(), r.Pattern)
}

// namespaceOf is the namespace a request names: the Argus-Namespace or X-Argus-Namespace header, the argus_ns cookie
// or ?ns=.
func namespaceOf(r *http.Request) string {
	ns := rpc.NamespaceOf(r.Header)
	if ns == "" {
		if c, err := r.Cookie("argus_ns"); err == nil {
			ns, _ = url.QueryUnescape(c.Value)
		}
	}
	return cmp.Or(ns, r.URL.Query().Get("ns"), scope.DefaultNamespace)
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
func overridesOf(ctx context.Context, r *http.Request) (context.Context, error) {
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
	out, err := rpc.WithOverrides(ctx, raw)
	if errors.Is(err, rpc.ErrOverride) {
		return ctx, status(http.StatusForbidden, "%s", err.Error())
	}
	return out, err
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
	who  service.Found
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

// commas splits a comma-separated parameter, without its empty parts.
func commas(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' })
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

// qnum reads a number from the query, 0 when it is absent. It is never negative.
func (c *call) qnum(name string) (float64, error) {
	v := c.q(name, "")
	if v == "" {
		return 0, nil
	}
	x, err := strconv.ParseFloat(v, 64)
	if err != nil || !(x >= 0) {
		return 0, status(http.StatusUnprocessableEntity, "%s must be a number that is not negative", name)
	}
	return x, nil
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

// actor is the person the request acts for: whoever was found, else the one it names, else reviewer.
func (c *call) actor() string {
	return cmp.Or(c.named(), "reviewer")
}

// named is actor, empty when nobody was named.
func (c *call) named() string {
	if c.who.Signed || c.who.Member {
		return c.who.Name
	}
	return cmp.Or(c.who.Name, actorOf(c.r))
}

// member is the name of the member who acts, empty when whoever runs the program does.
func (c *call) member() string {
	if c.who.Member {
		return c.who.Name
	}
	return ""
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

// handle registers a route and the right it needs. Whoever has not got it does not reach the route.
func (g *API) handle(pattern, action string, fn route) {
	g.served[pattern] = action
	g.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		c, err := g.enter(sw, r, action)
		if err != nil {
			writeError(sw, r, err)
			return
		}
		wr := writeOf(c)
		if stale, err := g.refuseStale(c, wr); stale || err != nil {
			if err != nil {
				writeError(sw, r, err)
			}
			return
		}
		v, err := fn(c)
		if err != nil {
			writeError(sw, r, err)
			return
		}
		writeAnswer(sw, v)
		if wr != nil && sw.code < http.StatusMultipleChoices {
			g.afterWrite(c.ctx, wr.actor, wr.targets)
		}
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

// requestID is the header of the answer with the id of the request, set by the server around this handler.
const requestID = "X-Request-Id"

// writeError maps a domain error to its status and detail. A failure because the caller left is no error in the log.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	code, msg := classify(err)
	if code >= 500 {
		id := w.Header().Get(requestID)
		if !errors.Is(r.Context().Err(), context.Canceled) {
			slog.ErrorContext(r.Context(), "rest", "err", err, "request_id", id)
		}
		if id != "" {
			msg += " (request " + id + ")"
		}
	}
	writeJSON(w, code, detail(msg))
}
