// Package rest serves the workbench: the calls that need several domains, and over plain HTTP the files that
// go in and out, the page and its guides. A route for a file names the right it needs, and is reached with the
// request's scope (the workspace of the caller, and the namespace from the argus_ns cookie, the x-argus-namespace
// header or ?ns=) and its point in time (valid_at, tx_at). Its error is {"detail": ...}. What is answered comes from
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
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/namespaces/v1/namespacesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/review/v1/reviewv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/workbench/v1/workbenchv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/workbench"
)

// Options are the choices of a host. Only Guard is needed.
type Options struct {
	Guard   *people.Guard // who asks, and what they may do
	Static  fs.FS         // the UI files (index.html, js/, ...), none when nil
	Guides  http.Handler  // the guides at /docs, a link to GitHub when nil
	Version string        // the version the UI reports
	Head    string        // HTML of the host at the end of the head of the workbench page
}

// API serves the calls and the files of the workbench over the domains.
type API struct {
	Options
	d   *core.Domains
	mux *http.ServeMux
	// served are the patterns of the routes, each with the right it needs. Tests check that agents reach all of them,
	// and that nobody does without the right.
	served map[string]string
}

// New builds the API.
func New(d *core.Domains, o Options) *API {
	g := &API{Options: o, d: d, mux: http.NewServeMux(), served: map[string]string{}}
	g.routes()
	return g
}

// routes registers what is no call: the page with its files and guides, the health check, and files that go in and out.
func (g *API) routes() {
	g.staticRoutes()
	g.handle("GET /ontology/export", access.ExportRun, g.export)
	g.handle("GET /temporal/export", access.ExportRun, g.exportHistory)
	g.handle("GET /ui/team/export/{what}", access.ExportRun, g.exportList)
	g.handle("POST "+uploadsPath, access.SourcesUpload, g.upload)
}

// ServeHTTP routes a request. What is around a route is in handle.
func (g *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("x-argus-now", store.Now())
	switch code, allow := g.unserved(r); code {
	case http.StatusNotFound:
		writeJSON(w, code, map[string]any{"code": connect.CodeNotFound.String(), "message": lost(r.URL.Path)})
		return
	case http.StatusMethodNotAllowed:
		w.Header().Set("Allow", allow)
		writeJSON(w, code, map[string]any{"code": connect.CodeUnimplemented.String(),
			"message": fmt.Sprintf("%s takes %s here, not %s. %s", r.URL.Path, allow, r.Method, callsGuide)})
		return
	}
	g.mux.ServeHTTP(w, r)
	rpc.SetRoute(r.Context(), r.Pattern)
}

// onlyStatus is an answer of which only the status counts.
type onlyStatus struct {
	header http.Header
	code   int
}

// Header is a header that nobody reads.
func (s *onlyStatus) Header() http.Header { return s.header }

// Write forgets the body.
func (s *onlyStatus) Write(b []byte) (int, error) { return len(b), nil }

// WriteHeader keeps the status.
func (s *onlyStatus) WriteHeader(code int) { s.code = code }

// unserved is the status for a request that no route takes: 404 when nothing is at its address, and 405 when only its
// method is wrong, with those that are right. It is 0 for a request that a route takes.
func (g *API) unserved(r *http.Request) (int, string) {
	h, pattern := g.mux.Handler(r)
	if pattern != "" {
		return 0, ""
	}
	is := &onlyStatus{header: http.Header{}}
	h.ServeHTTP(is, r)
	return is.code, is.header.Get("Allow")
}

// callsGuide says where to read on.
const callsGuide = "The guide at /docs/usage.html lists the calls."

// gone are the addresses of the REST API of v0.3.0 and the services that took their place, as in CHANGELOG.md.
var gone = map[string]string{
	"/ui/entities": knowledgev1connect.KnowledgeServiceName, "/entities": knowledgev1connect.KnowledgeServiceName,
	"/ui/facts": knowledgev1connect.KnowledgeServiceName, "/resolution": knowledgev1connect.KnowledgeServiceName,
	"/contradictions":      knowledgev1connect.KnowledgeServiceName,
	"/ui/instances":        knowledgev1connect.KnowledgeServiceName,
	"/knowledge/run":       knowledgev1connect.KnowledgeServiceName,
	"/temporal/duplicates": knowledgev1connect.KnowledgeServiceName,
	"/ui/documents":        knowledgev1connect.SourcesServiceName,
	"/sources/sync":        knowledgev1connect.SourcesServiceName,
	"/documents":           "argus.ingest.v1.IngestService",
	"/temporal":            knowledgev1connect.HistoryServiceName,
	"/ontology":            registryv1connect.OntologyServiceName, "/ui/graph": registryv1connect.OntologyServiceName,
	"/ui/elements": registryv1connect.OntologyServiceName, "/ui/versions": registryv1connect.OntologyServiceName,
	"/ui/changesets": registryv1connect.OntologyServiceName, "/changesets": registryv1connect.OntologyServiceName,
	"/curator": registryv1connect.OntologyServiceName, "/validate": registryv1connect.OntologyServiceName,
	"/ui/ontology": registryv1connect.OntologyServiceName,
	"/review":      reviewv1connect.ReviewServiceName, "/rules": reviewv1connect.ReviewServiceName,
	"/ui/rules": reviewv1connect.ReviewServiceName, "/ui/learn": reviewv1connect.ReviewServiceName,
	"/agent-changes": reviewv1connect.ReviewServiceName, "/ui/team": reviewv1connect.TeamServiceName,
	"/ui/team/alerts": "argus.alerts.v1.AlertsService", "/runs": "argus.extraction.v1.ExtractionService",
	"/ui/summary": workbenchv1connect.WorkbenchServiceName, "/ui/search": workbenchv1connect.WorkbenchServiceName,
	"/ui/history": workbenchv1connect.WorkbenchServiceName, "/log": workbenchv1connect.WorkbenchServiceName,
	"/metrics":       workbenchv1connect.WorkbenchServiceName,
	"/ui/samples":    namespacesv1connect.NamespacesServiceName,
	"/ui/namespaces": namespacesv1connect.NamespacesServiceName,
	"/ui/settings":   "argus.settings.v1.SettingsService", "/ui/guidance": "argus.settings.v1.SettingsService",
	"/ui/automations": "argus.rules.v1.RulesService", "/search": "argus.search.v1.SearchService",
	"/ask": "argus.ask.v1.AskService",
}

// methods are the calls of every service of Argus by the name of the service with its package.
var methods = sync.OnceValue(func() map[string][]string {
	out := map[string][]string{}
	protoregistry.GlobalFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		if !strings.HasPrefix(string(f.Package()), "argus.") {
			return true
		}
		for i := range f.Services().Len() {
			s := f.Services().Get(i)
			for j := range s.Methods().Len() {
				name := string(s.FullName())
				out[name] = append(out[name], string(s.Methods().Get(j).Name()))
			}
		}
		return true
	})
	return out
})

// lost says what to do about an address where nothing is: the call that was meant when one is spelled nearly like it,
// or the service that took the place of a route of v0.3.0.
func lost(path string) string {
	service, method, _ := strings.Cut(strings.Trim(path, "/"), "/")
	if method != "" && strings.Contains(service, ".") {
		near, ok := textutil.Closest(service, basic.SortedKeys(methods()), 0.8)
		if !ok {
			return fmt.Sprintf("there is no service %s. %s", basic.Quote(service), callsGuide)
		}
		if m, ok := textutil.Closest(method, methods()[near], 0.6); ok {
			return fmt.Sprintf("there is no call %s. Did you mean /%s/%s?", basic.Quote(path), near, m)
		}
		return fmt.Sprintf("%s has no call %s, it has %s", near, basic.Quote(method),
			strings.Join(methods()[near], ", "))
	}
	for p := path; p != "" && p != "/"; p = p[:strings.LastIndex(p, "/")] {
		if now := gone[p]; now != "" {
			return fmt.Sprintf("%s was part of the REST API, which is gone. Call %s in its place, with a POST to /%s/ "+
				"and one of %s. %s", p, now, now, strings.Join(methods()[now], ", "), callsGuide)
		}
	}
	return "there is nothing at " + basic.Quote(path) + ". " + callsGuide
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
	p, err := knownPoint(va, ta)
	if err != nil {
		return ctx, fmt.Errorf("valid_at and tx_at must be ISO-8601 dates or instants: %w", err)
	}
	if r.Method != http.MethodGet {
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

// overridesOf binds the settings overrides of the Argus-Settings header.
func overridesOf(ctx context.Context, r *http.Request) (context.Context, error) {
	raw := r.Header.Get(rpc.SettingsHeader)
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
	b, err := basic.Marshal(v)
	if err != nil {
		code, b = http.StatusInternalServerError, []byte(`{"detail":"cannot encode the answer"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(b)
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
	who  people.Found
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

// actorOf is the person that headers name, empty when they name none.
func actorOf(h http.Header) string {
	name, _ := url.PathUnescape(h.Get(actorHeader))
	return name
}

// callerName is the person a request acts for: whoever was found, else the one its headers name, empty when nobody is.
func callerName(who people.Found, h http.Header) string {
	if who.Signed || who.Member {
		return who.Name
	}
	return cmp.Or(who.Name, actorOf(h))
}

// namedBy is the person that a request says it acts for. Whoever signed in acts for themselves, whatever a header says.
func namedBy(who people.Found, h http.Header) string {
	if who.Signed && who.Kind != access.Agent {
		return ""
	}
	return actorOf(h)
}

// route is a route's function.
type route func(c *call) (any, error)

// handle registers a route and the right it needs. Whoever has not got it does not reach the route.
func (g *API) handle(pattern, action string, fn route) {
	g.served[pattern] = action
	g.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c, err := g.enter(w, r, action)
		if err != nil {
			writeError(w, r, err)
			return
		}
		v, err := fn(c)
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

// What happens around every call over a contract that no contract says: the point in time it looks at, the name of the
// member who acts, the refusal of a change over something another person changed since the caller last loaded it, the
// note of what undoes a change, and a word to whoever looks after what changed.

const (
	nowHeader      = "x-argus-now"      // on an answer: the time of the service when it read
	seenHeader     = "x-argus-seen"     // on a change: the time at which the caller last read what it changes
	forceHeader    = "x-argus-force"    // on a change: 1 goes over what somebody else changed since
	conflictHeader = "x-argus-conflict" // on a refusal: who changed what, and when, as JSON escaped for an address
)

// nobody is who changes something when the caller names nobody.
const nobody = "reviewer"

// aboutNamespaces starts the calls about the list of namespaces, which can also be made from one that was deleted, such
// as to make it again, and from one that is not there.
const aboutNamespaces = "/" + namespacesv1connect.NamespacesServiceName + "/"

// Mount serves the domains over their contracts, to those whom the guard lets in.
func (g *API) Mount(srv *rpc.Server) {
	srv.Authorize(g.Guard)
	srv.Interceptor.Entered = func(ctx context.Context, procedure string) (context.Context, error) {
		in, err := g.d.Enter(ctx, looks(procedure), g.Guard.OnlyThere(ctx))
		if errors.Is(err, namespaces.ErrGone) && strings.HasPrefix(procedure, aboutNamespaces) {
			return scope.Visit(ctx), nil
		}
		return in, err
	}
	srv.Interceptor.Around = g.around
	srv.Mount(g.d.Mounts()...)
	srv.Mount(g.calls()...)
}

// calls lists the calls that need more than one domain to answer.
func (g *API) calls() []rpc.Mount {
	return slices.Concat(g.sourcesCalls(), g.knowledgeCalls(), g.historyCalls(), g.ontologyCalls(), g.reviewCalls(),
		g.teamCalls(), g.workbenchCalls(), g.namespacesCalls())
}

// object serves a call whose answer is an object. Whoever calls it needs the right.
func object[Q any](procedure, right string, answer func(context.Context, *Q) (any, error)) rpc.Mount {
	return rpc.Call(procedure, right, rpc.Into[structpb.Struct](checked(answer)))
}

// list serves a call whose answer is a list of objects.
func list[Q any](procedure, right string, answer func(context.Context, *Q) (any, error)) rpc.Mount {
	return rpc.Call(procedure, right, rpc.Into[commonv1.Items](func(ctx context.Context, m *Q) (any, error) {
		items, err := checked(answer)(ctx, m)
		return map[string]any{"items": items}, err
	}))
}

// on opens what a call works on, a domain or the whole workbench in the scope of the caller, and hands it to the
// function that answers.
func on[T, Q any](open func(context.Context) (T, error),
	answer func(context.Context, T, *Q) (any, error)) func(context.Context, *Q) (any, error) {
	return func(ctx context.Context, m *Q) (any, error) {
		in, err := open(ctx)
		if err != nil {
			return nil, err
		}
		return answer(ctx, in, m)
	}
}

// checked refuses a request with a negative number before it is answered.
func checked[Q any](answer func(context.Context, *Q) (any, error)) func(context.Context, *Q) (any, error) {
	return func(ctx context.Context, m *Q) (any, error) {
		if err := counts(m); err != nil {
			return nil, err
		}
		return answer(ctx, m)
	}
}

// counts refuses a negative number. A whole number of a request says how many, or where to start.
func counts(m any) (err error) {
	m.(proto.Message).ProtoReflect().Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if f.Kind() == protoreflect.Int32Kind && !f.IsList() && v.Int() < 0 {
			err = fault.Invalid("%s must not be negative", f.Name())
		}
		return err == nil
	})
	return err
}

// need refuses a call that turns out to need another right than its own.
func need(ctx context.Context, action string) error {
	s := scope.Of(ctx)
	ok, why, err := access.May(ctx, action, access.Resource{Tenant: s.Tenant, Namespace: s.Namespace})
	if err == nil && !ok {
		err = fault.Forbidden("%s", why)
	}
	return err
}

// objects are the objects of a list of a request.
func objects(list []*structpb.Struct) []map[string]any {
	out := make([]map[string]any, len(list))
	for i, x := range list {
		out[i] = x.AsMap()
	}
	return out
}

// present are the calls that read the present whatever point in time they name.
var present = []string{knowledgev1connect.HistoryServiceComparePointsProcedure,
	reviewv1connect.TeamServiceGetMeProcedure, reviewv1connect.TeamServicePulseProcedure,
	reviewv1connect.TeamServiceMarkReadProcedure, namespacesv1connect.NamespacesServiceListSamplesProcedure,
	namespacesv1connect.NamespacesServiceLoadSampleProcedure,
	namespacesv1connect.NamespacesServiceRemoveSampleProcedure}

// own are the calls about what belongs to one person: the bell with their notifications, and where they are. Whoever
// signed in reaches their own and nobody else's, as with their alerts (internal/automation/alerts/alerts.go).
var own = []string{reviewv1connect.TeamServiceGetInboxProcedure, reviewv1connect.TeamServiceMarkReadProcedure,
	reviewv1connect.TeamServicePulseProcedure}

// looks tells whether a call changes nothing. The workbench says every few seconds which screen is open, which counts
// as a look, so that it leaves nothing in a namespace that nobody made.
func looks(procedure string) bool {
	return procedure == reviewv1connect.TeamServicePulseProcedure ||
		operations.OnlyReads(strings.TrimPrefix(procedure, "/"))
}

// around is what happens around the handler of a call.
func (g *API) around(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		procedure, now := req.Spec().Procedure, store.Now()
		who, err := g.Guard.Who(ctx)
		if err != nil {
			return nil, err
		}
		named := namedBy(who, req.Header())
		if who.Signed && slices.Contains(own, procedure) {
			if err := alerts.OwnOnly(who.Name, named); err != nil {
				return nil, err
			}
		}
		reads := looks(procedure)
		if !slices.Contains(present, procedure) {
			if ctx, err = viewOfCall(ctx, req.Header(), reads); err != nil {
				return nil, err
			}
		}
		if msg, ok := req.Any().(proto.Message); ok {
			rpc.ActAs(msg, named)
		}
		name := callerName(who, req.Header())
		ctx = rpc.Named(ctx, cmp.Or(name, nobody))
		if !reads {
			return g.changes(ctx, next, req, name, who.Member)
		}
		res, err := next(ctx, req)
		if err == nil {
			res.Header().Set(nowHeader, now)
		}
		return res, err
	}
}

// viewOfCall binds the point in time that the headers of a call name. The past is read-only.
func viewOfCall(ctx context.Context, h http.Header, reads bool) (context.Context, error) {
	va, ta := h.Get("x-valid-at"), h.Get("x-tx-at")
	if va == "" && ta == "" {
		return ctx, nil
	}
	p, err := knownPoint(va, ta)
	if err != nil {
		return ctx, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if !reads {
		return ctx, connect.NewError(connect.CodeFailedPrecondition, errors.New("this call names a point in time "+
			"(x-valid-at, x-tx-at), the past is read-only"))
	}
	return store.WithView(ctx, p), nil
}

// changes runs a call that changes something, for whoever goes by a name. What the team does among themselves, such as
// a comment, changes nothing that somebody looks after.
func (g *API) changes(ctx context.Context, next connect.UnaryFunc, req connect.AnyRequest, name string, member bool) (
	connect.AnyResponse, error) {
	at := strings.TrimPrefix(req.Spec().Procedure, "/")
	msg, ok := req.Any().(proto.Message)
	if !ok {
		return next(ctx, req)
	}
	rpc.ActFor(msg, rpc.NameOf(ctx), member)
	if name != "" {
		rpc.Authored(ctx, msg, name)
	}
	if strings.HasPrefix(at, reviewv1connect.TeamServiceName+"/") {
		return g.kept(ctx, next, req, at, name)
	}
	raw, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(msg)
	if err != nil {
		return nil, err
	}
	targets := writeTargets(raw)
	if err := g.refuseClash(ctx, req.Header(), targets, name); err != nil {
		return nil, err
	}
	res, err := g.kept(ctx, next, req, at, name)
	if err == nil {
		g.afterWrite(ctx, name, targets)
	}
	return res, err
}

// refuseClash refuses a change of something that another person changed since the caller last loaded it.
func (g *API) refuseClash(ctx context.Context, h http.Header, targets map[string]bool, name string) error {
	if h.Get(seenHeader) == "" {
		return nil
	}
	seen, err := bitemporal.Canon(h.Get(seenHeader))
	if err != nil {
		return fault.Invalid("%s: %s. Send the time of your last read, as %s of its answer says it", seenHeader,
			err.Error(), nowHeader)
	}
	if name == "" || len(targets) == 0 || h.Get(forceHeader) == "1" {
		return nil
	}
	rv, err := g.d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	clash, err := g.stale(ctx, rv, targets, seen, name)
	if err != nil || clash == nil {
		return err
	}
	b, err := json.Marshal(clash)
	if err != nil {
		return err
	}
	out := connect.NewError(connect.CodeAborted, errors.New(store.Str(clash, "by")+
		" changed this while you had it open."))
	out.Meta().Set(conflictHeader, url.PathEscape(string(b)))
	return out
}

// kept runs a change, and notes what undoes it when the caller asks for that and the change can be undone.
func (g *API) kept(ctx context.Context, next connect.UnaryFunc, req connect.AnyRequest, at, name string) (
	res connect.AnyResponse, err error) {
	if req.Header().Get(undoHeader) == "" || access.ByAgent(ctx) || !operations.Undoable(at) {
		return next(ctx, req)
	}
	id, lost := g.d.KeepChange(ctx, scope.Of(ctx), core.ByPerson, cmp.Or(name, nobody), func(kept context.Context) {
		res, err = next(kept, req)
	})
	if lost != nil {
		slog.ErrorContext(ctx, "a change was made and not kept for undoing", "call", at, "err", lost)
	}
	if id != "" && err == nil {
		res.Header().Set(undoHeader, id)
	}
	return res, err
}

// sourcesCalls are the calls of SourcesService that this package serves.
func (g *API) sourcesCalls() []rpc.Mount {
	read, upload := access.OntologyRead, access.SourcesUpload
	return []rpc.Mount{
		object(knowledgev1connect.SourcesServiceListSourcesProcedure, read, g.listSources),
		object(knowledgev1connect.SourcesServiceGetSourceProcedure, read, on(g.load, g.getSource)),
		object(knowledgev1connect.SourcesServiceDeleteSourceProcedure, access.SourcesDelete,
			on(g.d.IngestIn, g.deleteSource)),
		object(knowledgev1connect.SourcesServiceListUploadsProcedure, read, g.listUploads),
		object(knowledgev1connect.SourcesServiceSyncSourcesProcedure, upload, on(g.d.IngestIn, g.syncSources)),
	}
}

// knowledgeCalls are the calls of KnowledgeService that this package serves.
func (g *API) knowledgeCalls() []rpc.Mount {
	read, decide, edit, upload := access.OntologyRead, access.ReviewDecide, access.OntologyEdit, access.SourcesUpload
	return []rpc.Mount{
		object(knowledgev1connect.KnowledgeServiceListEntitiesProcedure, read, g.listEntities),
		object(knowledgev1connect.KnowledgeServiceGetEntityProcedure, read, on(g.load, g.getEntity)),
		object(knowledgev1connect.KnowledgeServiceAddEntityProcedure, upload, on(g.load, g.addEntity)),
		object(knowledgev1connect.KnowledgeServiceEditEntityProcedure, decide, on(g.load, g.editEntity)),
		object(knowledgev1connect.KnowledgeServiceMergeEntitiesProcedure, decide, g.mergeEntities),
		object(knowledgev1connect.KnowledgeServiceKeepEntitiesApartProcedure, decide, on(g.load, g.keepEntitiesApart)),
		object(knowledgev1connect.KnowledgeServiceRetypeEntitiesProcedure, decide,
			on(g.d.KnowledgeIn, g.retypeEntities)),
		object(knowledgev1connect.KnowledgeServiceSetEntityValidityProcedure, decide,
			on(g.d.KnowledgeIn, g.setEntityValidity)),
		object(knowledgev1connect.KnowledgeServiceGetSummaryProcedure, read, on(g.d.KnowledgeIn, g.getSummary)),
		list(knowledgev1connect.KnowledgeServiceListSummariesProcedure, read, on(g.d.KnowledgeIn, g.listSummaries)),
		object(knowledgev1connect.KnowledgeServiceWriteSummaryProcedure, decide, g.writeSummary),
		object(knowledgev1connect.KnowledgeServiceRefreshSummaryProcedure, decide,
			on(g.d.KnowledgeIn, g.refreshSummary)),
		object(knowledgev1connect.KnowledgeServiceReleaseSummaryProcedure, decide,
			on(g.d.KnowledgeIn, g.releaseSummary)),
		object(knowledgev1connect.KnowledgeServiceListFactsProcedure, read, on(g.load, g.listFacts)),
		object(knowledgev1connect.KnowledgeServiceGetFactProcedure, read, on(g.load, g.getFact)),
		object(knowledgev1connect.KnowledgeServiceAddFactProcedure, upload, g.addFact),
		object(knowledgev1connect.KnowledgeServiceAddFactsProcedure, upload, on(g.d.ReviewIn, g.addFacts)),
		object(knowledgev1connect.KnowledgeServiceEditFactProcedure, decide, on(g.load, g.editFact)),
		object(knowledgev1connect.KnowledgeServiceSetFactValidityProcedure, decide,
			on(g.d.KnowledgeIn, g.setFactValidity)),
		list(knowledgev1connect.KnowledgeServiceListCandidatesProcedure, read, g.listCandidates),
		list(knowledgev1connect.KnowledgeServiceListMergesProcedure, read, on(g.d.KnowledgeIn, g.listMerges)),
		object(knowledgev1connect.KnowledgeServiceUndoMergeProcedure, decide, on(g.d.KnowledgeIn, g.undoMerge)),
		list(knowledgev1connect.KnowledgeServiceListContradictionsProcedure, read, on(g.load, g.listContradictions)),
		object(knowledgev1connect.KnowledgeServiceUndoContradictionProcedure, decide,
			on(g.d.KnowledgeIn, g.undoContradiction)),
		list(knowledgev1connect.KnowledgeServiceListDuplicateFactsProcedure, read,
			on(g.d.KnowledgeIn, g.listDuplicateFacts)),
		object(knowledgev1connect.KnowledgeServiceMergeDuplicateFactsProcedure, decide,
			on(g.d.KnowledgeIn, g.mergeDuplicateFacts)),
		object(knowledgev1connect.KnowledgeServiceRunPassesProcedure, edit, on(g.d.KnowledgeIn, g.runPasses)),
		object(knowledgev1connect.KnowledgeServiceGetGraphProcedure, read, on(g.load, g.getGraph)),
		list(knowledgev1connect.KnowledgeServiceListFactsBetweenProcedure, read, g.listFactsBetween),
		object(knowledgev1connect.KnowledgeServiceFindPathsProcedure, read, on(g.d.KnowledgeIn, g.findPaths)),
		object(knowledgev1connect.KnowledgeServiceListThemesProcedure, read, on(g.d.KnowledgeIn, g.listThemes)),
		object(knowledgev1connect.KnowledgeServiceGetThemeProcedure, read, on(g.d.KnowledgeIn, g.getTheme)),
		object(knowledgev1connect.KnowledgeServiceWriteThemeReportProcedure, decide,
			on(g.d.KnowledgeIn, g.writeThemeReport)),
	}
}

// historyCalls are the calls of HistoryService that this package serves.
func (g *API) historyCalls() []rpc.Mount {
	read := access.OntologyRead
	return []rpc.Mount{
		object(knowledgev1connect.HistoryServiceGetAxesProcedure, read, g.getAxes),
		object(knowledgev1connect.HistoryServiceGetSnapshotProcedure, read, g.getSnapshot),
		object(knowledgev1connect.HistoryServiceComparePointsProcedure, read, g.comparePoints),
		object(knowledgev1connect.HistoryServiceListVersionsProcedure, read, g.listVersions),
		object(knowledgev1connect.HistoryServiceListRangeProcedure, read, g.listRange),
		object(knowledgev1connect.HistoryServiceListLearnedProcedure, read, g.listLearned),
		object(knowledgev1connect.HistoryServiceGetPlaneProcedure, read, g.getPlane),
		object(knowledgev1connect.HistoryServiceGetTimelineProcedure, read, on(g.load, g.getTimeline)),
		object(knowledgev1connect.HistoryServiceGetFilmProcedure, read, g.getFilm),
		object(knowledgev1connect.HistoryServiceExplainSnapshotProcedure, read, g.explainSnapshot),
		object(knowledgev1connect.HistoryServiceCheckVersionsProcedure, read, g.checkVersions),
		object(knowledgev1connect.HistoryServiceRunSparqlProcedure, read, g.runSparql),
	}
}

// ontologyCalls are the calls of OntologyService that this package serves.
func (g *API) ontologyCalls() []rpc.Mount {
	read, edit := access.OntologyRead, access.OntologyEdit
	return []rpc.Mount{
		object(registryv1connect.OntologyServiceGetDocumentProcedure, read, g.getDocument),
		object(registryv1connect.OntologyServiceGetGraphProcedure, read, on(g.load, g.getOntologyGraph)),
		object(registryv1connect.OntologyServiceGetPageProcedure, read, on(g.load, g.getPage)),
		list(registryv1connect.OntologyServiceListVersionsProcedure, read, on(g.d.RegistryIn, g.listOntologyVersions)),
		object(registryv1connect.OntologyServiceCompareVersionsProcedure, read, g.compareVersions),
		object(registryv1connect.OntologyServiceCheckOntologyProcedure, read, on(g.d.RegistryIn, g.checkOntology)),
		object(registryv1connect.OntologyServiceEditOntologyProcedure, edit, g.editOntology),
		object(registryv1connect.OntologyServicePinElementProcedure, edit, g.pinElement),
		object(registryv1connect.OntologyServiceCreateDraftProcedure, edit, on(g.d.RegistryIn, g.createDraft)),
		object(registryv1connect.OntologyServiceApplyDraftProcedure, edit, g.applyDraft),
		list(registryv1connect.OntologyServiceListChangesProcedure, read, on(g.d.RegistryIn, g.listChanges)),
		object(registryv1connect.OntologyServiceGetChangeProcedure, read, on(g.load, g.getChange)),
		object(registryv1connect.OntologyServiceDecideChangeProcedure, edit, g.decideChange),
		object(registryv1connect.OntologyServiceRevertChangeProcedure, edit, g.revertChange),
		object(registryv1connect.OntologyServiceListDuplicatesProcedure, read, on(g.load, g.listDuplicates)),
		object(registryv1connect.OntologyServiceCompareElementsProcedure, read, on(g.load, g.compareElements)),
		object(registryv1connect.OntologyServiceKeepApartProcedure, edit, g.keepApart),
		object(registryv1connect.OntologyServiceCheckupProcedure, read, on(g.d.ReviewIn, g.checkup)),
		object(registryv1connect.OntologyServiceSetAsideProcedure, edit, on(g.d.ReviewIn, g.setAside)),
		object(registryv1connect.OntologyServiceGetUsesProcedure, read, on(g.d.RegistryIn, g.getUses)),
		object(registryv1connect.OntologyServicePlanSplitProcedure, read, on(g.d.ReviewIn, g.planSplit)),
		object(registryv1connect.OntologyServiceCompareOntologiesProcedure, edit, g.compareOntologies),
		object(registryv1connect.OntologyServiceMergeOntologyProcedure, edit, g.mergeOntology),
		object(registryv1connect.OntologyServicePlanOntologySplitProcedure, read, g.planOntologySplit),
		object(registryv1connect.OntologyServiceSplitOntologyProcedure, edit, g.splitOntology),
	}
}

// reviewCalls are the calls of ReviewService that this package serves.
func (g *API) reviewCalls() []rpc.Mount {
	read, decide, edit := access.OntologyRead, access.ReviewDecide, access.OntologyEdit
	return []rpc.Mount{
		list(reviewv1connect.ReviewServiceListItemsProcedure, read, g.listItems),
		object(reviewv1connect.ReviewServiceDecideItemProcedure, decide, on(g.d.ReviewIn, g.decideItem)),
		object(reviewv1connect.ReviewServiceTagProcedure, decide, g.tag),
		object(reviewv1connect.ReviewServiceTagManyProcedure, decide, g.tagMany),
		object(reviewv1connect.ReviewServiceListSuggestionsProcedure, read, g.listSuggestions),
		object(reviewv1connect.ReviewServiceDecideSuggestionProcedure, decide, on(g.d.ReviewIn, g.decideSuggestion)),
		list(reviewv1connect.ReviewServiceListRulesProcedure, read, on(g.load, g.listRules)),
		object(reviewv1connect.ReviewServiceAddRuleProcedure, edit, g.addRule),
		object(reviewv1connect.ReviewServiceDeleteRuleProcedure, edit, on(g.d.ReviewIn, g.deleteRule)),
		object(reviewv1connect.ReviewServiceGetLearningProcedure, read, on(g.d.ReviewIn, g.getLearning)),
		object(reviewv1connect.ReviewServiceCalibrateProcedure, decide, on(g.d.ReviewIn, g.calibrate)),
		object(reviewv1connect.ReviewServiceListAgentChangesProcedure, read, g.listAgentChanges),
		object(reviewv1connect.ReviewServiceUndoAgentChangeProcedure, read, g.undoAgentChange),
	}
}

// teamCalls are the calls of TeamService that this package serves.
func (g *API) teamCalls() []rpc.Mount {
	read, decide, edit := access.OntologyRead, access.ReviewDecide, access.OntologyEdit
	return []rpc.Mount{
		object(reviewv1connect.TeamServiceGetMeProcedure, access.WorkspaceRead, on(g.d.ReviewIn, g.getMe)),
		object(reviewv1connect.TeamServicePulseProcedure, read, g.pulse),
		list(reviewv1connect.TeamServiceListMembersProcedure, read, on(g.d.ReviewIn, g.listMembers)),
		object(reviewv1connect.TeamServiceGetInboxProcedure, read, on(g.d.ReviewIn, g.getInbox)),
		object(reviewv1connect.TeamServiceMarkReadProcedure, read, on(g.d.ReviewIn, g.markRead)),
		object(reviewv1connect.TeamServiceListWorkProcedure, read, g.listWork),
		object(reviewv1connect.TeamServiceGetMarksProcedure, read, g.getMarks),
		list(reviewv1connect.TeamServiceListCommentsProcedure, read, on(g.d.ReviewIn, g.listComments)),
		object(reviewv1connect.TeamServiceAddCommentProcedure, read, on(g.d.ReviewIn, g.addComment)),
		object(reviewv1connect.TeamServiceResolveThreadProcedure, read, on(g.d.ReviewIn, g.resolveThread)),
		object(reviewv1connect.TeamServiceListDiscussionsProcedure, read, on(g.d.ReviewIn, g.listDiscussions)),
		object(reviewv1connect.TeamServiceAssignProcedure, decide, on(g.d.ReviewIn, g.assign)),
		object(reviewv1connect.TeamServiceFinishAssignmentProcedure, decide, on(g.d.ReviewIn, g.finishAssignment)),
		object(reviewv1connect.TeamServiceSetOwnerProcedure, edit, on(g.d.ReviewIn, g.setOwner)),
		list(reviewv1connect.TeamServiceListProposalsProcedure, read, on(g.d.ReviewIn, g.listProposals)),
		object(reviewv1connect.TeamServiceGetProposalProcedure, read, on(g.load, g.getProposal)),
		object(reviewv1connect.TeamServicePreviewProposalProcedure, read, on(g.load, g.previewProposal)),
		object(reviewv1connect.TeamServiceProposeProcedure, read, on(g.d.ReviewIn, g.propose)),
		object(reviewv1connect.TeamServiceVoteProcedure, read, on(g.d.ReviewIn, g.vote)),
		object(reviewv1connect.TeamServiceDecideProposalProcedure, edit, g.decideProposal),
		object(reviewv1connect.TeamServiceListConflictsProcedure, read, on(g.load, g.listConflicts)),
		object(reviewv1connect.TeamServiceListActivityProcedure, read, g.listActivity),
		object(reviewv1connect.TeamServiceGetQualityProcedure, read, on(g.d.ReviewIn, g.getQuality)),
		list(reviewv1connect.TeamServiceGetGlossaryProcedure, read, g.getGlossary),
		list(reviewv1connect.TeamServiceListViewsProcedure, read, on(g.d.ReviewIn, g.listViews)),
		object(reviewv1connect.TeamServiceSaveViewProcedure, read, on(g.d.ReviewIn, g.saveView)),
		object(reviewv1connect.TeamServiceDeleteViewProcedure, read, on(g.d.ReviewIn, g.deleteView)),
	}
}

// workbenchCalls are the calls of WorkbenchService that this package serves.
func (g *API) workbenchCalls() []rpc.Mount {
	read := access.OntologyRead
	return []rpc.Mount{
		object(workbenchv1connect.WorkbenchServiceGetOverviewProcedure, read, on(g.load, g.getOverview)),
		object(workbenchv1connect.WorkbenchServiceGetMetricsProcedure, read, g.getMetrics),
		object(workbenchv1connect.WorkbenchServiceSearchAllProcedure, read, g.searchAll),
		object(workbenchv1connect.WorkbenchServiceListHistoryProcedure, read, on(g.load, g.listHistory)),
		list(workbenchv1connect.WorkbenchServiceListLogProcedure, read, g.listLog),
	}
}

// namespacesCalls are the calls of NamespacesService that this package serves.
func (g *API) namespacesCalls() []rpc.Mount {
	edit := access.OntologyEdit
	return []rpc.Mount{
		object(namespacesv1connect.NamespacesServiceListSamplesProcedure, access.WorkspaceRead, g.listSamples),
		object(namespacesv1connect.NamespacesServiceLoadSampleProcedure, edit, g.loadSample),
		object(namespacesv1connect.NamespacesServiceRemoveSampleProcedure, edit, g.removeSample),
	}
}

// What happens around every route: who asks and whether they may (internal/people), a refusal of a write over
// something another person changed since the caller last loaded it (unless forced), and afterwards a word to the owner
// and the assignee of what changed. The body is only looked at, in the types the routes read it into, and never
// rewritten. call.decode puts the member's name on the write.

// enter lets a request in: who makes it, whether they have the right the route names in the namespace they chose, the
// point in time and the settings it names. The namespace is noted as served before anything is written into it.
func (g *API) enter(w http.ResponseWriter, r *http.Request, action string) (*call, error) {
	ctx, who, err := g.Guard.Enter(r.Context(), namespaceOf(r), action)
	if err != nil {
		return nil, waits(err)
	}
	if ctx, err = g.d.Enter(ctx, r.Method == http.MethodGet, g.Guard.OnlyThere(ctx)); err != nil {
		return nil, err
	}
	limitBody(ctx, w, r)
	c := &call{who: who, w: w}
	if ctx, err = viewOf(ctx, r); err != nil {
		return nil, asked(err)
	}
	if ctx, err = overridesOf(ctx, r); err != nil {
		return nil, asked(err)
	}
	c.r = r.WithContext(ctx)
	c.ctx = ctx
	c.body, err = bodyOf(c.r)
	return c, err
}

// Guarded lets a request through to a handler that is no route of this API, once whoever makes it has the right in the
// namespace they chose. The handler finds both in the context.
func (g *API) Guarded(action string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, _, err := g.Guard.Enter(r.Context(), namespaceOf(r), action)
		if err != nil {
			writeError(w, r, waits(err))
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// waits gives somebody who tried too many passwords, or came with too many others, the status that says to try again
// later. Elsewhere the same code means that something is too large.
func waits(err error) error {
	if connect.CodeOf(err) != connect.CodeResourceExhausted {
		return err
	}
	_, says := classify(err)
	return status(http.StatusTooManyRequests, "%s", says)
}

// asked gives an error in what a request asks for the status 400, unless it has one of its own.
func asked(err error) error {
	if _, ok := errors.AsType[*httpError](err); ok {
		return err
	}
	return status(http.StatusBadRequest, "%s", err.Error())
}

// writeIn is what the body of any write may name, under the keys the routes read.
type writeIn struct {
	ID      any `json:"id"`
	Target  any `json:"target"`
	Source  any `json:"source"`
	A       any `json:"a"`
	B       any `json:"b"`
	IDs     any `json:"ids"`
	Sources any `json:"sources"`
	Items   []struct {
		ID any `json:"id"`
	} `json:"items"`
	Ops []registry.Op `json:"ops"`
}

// writeTargets are the ids of the existing things a write is about.
func writeTargets(raw []byte) map[string]bool {
	var in writeIn
	_ = json.Unmarshal(raw, &in)
	out := map[string]bool{}
	names := []any{in.ID, in.Target, in.Source, in.A, in.B}
	for _, xs := range []any{in.IDs, in.Sources} {
		list, _ := xs.([]any)
		names = append(names, list...)
	}
	for _, it := range in.Items {
		names = append(names, it.ID)
	}
	for _, x := range names {
		if s, ok := x.(string); ok {
			out[s] = true
		}
	}
	opTargets(in.Ops, out)
	return out
}

// opTargets adds the existing elements the ops of a write name.
func opTargets(ops []registry.Op, out map[string]bool) {
	for _, op := range ops {
		if op["op"] == "add_class" || op["op"] == "add_property" {
			continue
		}
		for _, k := range []string{"target", "source"} {
			if s, ok := op[k].(string); ok {
				out[s] = true
			}
		}
	}
}

// afterWrite tells the owner and the assignee when someone else changes what they look after.
func (g *API) afterWrite(ctx context.Context, actor string, targets map[string]bool) {
	if len(targets) == 0 || actor == "" {
		return
	}
	if err := g.tellChange(ctx, actor, targets); err != nil {
		slog.WarnContext(ctx, "gateway: a change notification was missed", "err", err)
	}
}

// tellChange notifies the owners and the assignees of the targets.
func (g *API) tellChange(ctx context.Context, actor string, targets map[string]bool) error {
	rv, err := g.d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	own, err := rv.OwnerMap(ctx, o)
	if err != nil {
		return err
	}
	ids := basic.SortedKeys(targets)
	for _, tid := range ids[:min(20, len(ids))] {
		el := o.Get(tid)
		if el == nil || own[tid] == "" || own[tid] == actor {
			continue
		}
		if err := rv.Notify(ctx, own[tid], "change", actor+" changed “"+elementLabel(el)+"”, which you own",
			"#/ontology/"+tid, actor); err != nil {
			return err
		}
	}
	return tellAssignees(ctx, rv, actor, ids)
}

// tellAssignees notifies the people the targets are assigned to.
func tellAssignees(ctx context.Context, rv *review.Review, actor string, ids []string) error {
	as, err := rv.Store().Rows(ctx, review.Assignments, store.Query{Where: expr.And(expr.In("target_id", ids...),
		expr.Eq("status", "open"))})
	if err != nil || len(as) == 0 {
		return err
	}
	describe, err := rv.Describer(ctx)
	if err != nil {
		return err
	}
	for _, a := range as {
		if store.Str(a, "assignee") == actor {
			continue
		}
		label, link, err := describe(store.Str(a, "target_kind"), store.Str(a, "target_id"))
		if err != nil {
			return err
		}
		if err := rv.Notify(ctx, store.Str(a, "assignee"), "change", actor+" changed “"+label+
			"”, which is assigned to you", link, actor); err != nil {
			return err
		}
	}
	return nil
}

// staleHit is a change someone made since the caller loaded the thing.
type staleHit struct {
	kind, at, by string
	row          store.Row
}

// stale tells who else changed one of the targets since seen: nil when nobody did, or the newest change is the
// caller's own.
func (g *API) stale(ctx context.Context, rv *review.Review, targets map[string]bool, seen, actor string) (
	map[string]any, error) {
	ids := basic.SortedKeys(targets)
	items, err := rv.Store().Rows(ctx, review.Items, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		targets[store.Str(it, "target_id")] = true
	}
	ids = basic.SortedKeys(targets)
	last, err := g.lastOp(ctx, targets, seen)
	if err != nil {
		return nil, err
	}
	tags, err := rv.Store().Rows(ctx, review.ReviewTags, store.Query{Where: expr.And(expr.In("target_id", ids...),
		expr.Gt("at", seen))})
	if err != nil {
		return nil, err
	}
	for _, t := range tags {
		last = append(last, staleHit{"tag", store.Str(t, "at"), store.Str(t, "by"), t})
	}
	if len(last) == 0 {
		return nil, nil
	}
	best := newest(last)
	if best.by == actor {
		return nil, nil
	}
	text := "Marked it " + strings.ToLower(store.Str(best.row, "tag"))
	if best.kind == "op" {
		w, err := g.load(ctx)
		if err != nil {
			return nil, err
		}
		text = describeOp(store.Map(best.row, "op"), w.label)
	}
	return map[string]any{"by": best.by, "at": best.at, "text": text}, nil
}

// newest is the last of the changes. When the op that leads them is by the same person, it says more than a tag.
func newest(hits []staleHit) staleHit {
	best := slices.MaxFunc(hits, func(a, b staleHit) int { return strings.Compare(a.at, b.at) })
	if best.kind == "tag" && hits[0].kind == "op" && hits[0].by == best.by {
		return hits[0]
	}
	return best
}

// lastOp is the newest person's op since seen, in either log, that touches one of the targets.
func (g *API) lastOp(ctx context.Context, targets map[string]bool, seen string) ([]staleHit, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	where := expr.And(expr.Gt("created_at", seen), expr.Eq("author_kind", "human"))
	q := store.Query{Where: where, Order: []expr.Order{expr.Desc("seq")}, Limit: 400}
	a, err := k.Store().Rows(ctx, knowledge.Oplog, q)
	if err != nil {
		return nil, err
	}
	t, err := reg.St.Rows(ctx, registry.OpLog, q)
	if err != nil {
		return nil, err
	}
	var best store.Row
	for _, r := range append(a, t...) {
		op := store.Map(r, "op")
		hit := false
		for _, f := range []string{"id", "target", "source"} {
			if s, ok := op[f].(string); ok && targets[s] {
				hit = true
			}
		}
		if hit && (best == nil || store.Str(r, "created_at") > store.Str(best, "created_at")) {
			best = r
		}
	}
	if best == nil {
		return nil, nil
	}
	return []staleHit{{"op", store.Str(best, "created_at"), store.Str(best, "author"), best}}, nil
}

// How errors become HTTP answers: the kind of a refusal decides the status, and its message is the detail.

// serverFault is all that a caller reads of an error nobody foresaw, which may quote the database. The log has the
// error, under the id of the request.
const serverFault = "something went wrong on the server"

// statuses are the statuses of the kinds of refusals.
var statuses = map[error]int{fault.ErrNotFound: http.StatusNotFound, fault.ErrInvalid: http.StatusBadRequest,
	fault.ErrForbidden: http.StatusForbidden, fault.ErrConflict: http.StatusConflict,
	fault.ErrTooLarge: http.StatusRequestEntityTooLarge, fault.ErrUnavailable: http.StatusServiceUnavailable,
	fault.ErrTimeout: http.StatusGatewayTimeout}

// classify maps an error to its status and detail.
func classify(err error) (int, string) {
	if he, ok := errors.AsType[*httpError](err); ok {
		return he.status, he.msg
	}
	if ce, ok := errors.AsType[*connect.Error](err); ok {
		return connectAnswer(ce)
	}
	if code, ok := statuses[fault.KindOf(err)]; ok {
		return code, fault.Says(err)
	}
	return http.StatusInternalServerError, serverFault
}

// connectAnswer maps an error of a domain that answers over Connect.
func connectAnswer(ce *connect.Error) (int, string) {
	code := connectStatus(ce.Code())
	if code == http.StatusInternalServerError {
		return code, serverFault
	}
	return code, ce.Message()
}

// connectStatus maps a Connect code to HTTP.
func connectStatus(c connect.Code) int {
	switch c {
	case connect.CodeNotFound:
		return http.StatusNotFound
	case connect.CodeInvalidArgument:
		return http.StatusBadRequest
	case connect.CodePermissionDenied:
		return http.StatusForbidden
	case connect.CodeFailedPrecondition, connect.CodeAlreadyExists:
		return http.StatusConflict
	case connect.CodeUnauthenticated:
		return http.StatusUnauthorized
	case connect.CodeResourceExhausted:
		return http.StatusRequestEntityTooLarge
	case connect.CodeUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// The body of a request that is no call, which is a file: how large it may be, and reading it.

const (
	uploadsPath = "/ui/uploads" // the one request with a body: a file
	megabyte    = 1 << 20
)

// limitBody bounds what is read of a request's body to the largest file that is taken, uploads.max_mb.
func limitBody(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	limit := uploadLimit(ctx, r)
	r.Body = &boundedBody{ReadCloser: http.MaxBytesReader(w, r.Body, limit), limit: limit, says: r.ContentLength}
}

// uploadLimit is the size of the largest file the stored settings take, or less when the Argus-Settings header says so.
func uploadLimit(ctx context.Context, r *http.Request) int64 {
	if o, err := rpc.WithOverrides(ctx, r.Header.Get(rpc.SettingsHeader)); err == nil {
		ctx = o
	}
	return int64(kset.Effective(ctx).GetUploads().GetMaxMb()) * megabyte
}

// boundedBody is a body that was not read yet, its limit and the length the caller announced.
type boundedBody struct {
	io.ReadCloser
	limit, says int64
}

// bodyOf reads the body of a request. A body over the limit is a 413, and one that breaks off is a 400.
func bodyOf(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	if b, ok := r.Body.(*boundedBody); ok && b.says > b.limit {
		return nil, tooLarge(r, b.limit)
	}
	raw, err := io.ReadAll(r.Body)
	var over *http.MaxBytesError
	switch {
	case errors.As(err, &over):
		return nil, tooLarge(r, over.Limit)
	case err != nil:
		return nil, status(http.StatusBadRequest, "the body of the request could not be read: %v", err)
	}
	return raw, nil
}

// tooLarge is the refusal of a body over the limit.
func tooLarge(r *http.Request, limit int64) error {
	what := "The request"
	if r.URL.Path == uploadsPath {
		what = ingest.CleanName(r.URL.Query().Get("name"))
	}
	return status(http.StatusRequestEntityTooLarge, "%s is larger than %d MB.", what, limit/megabyte)
}

// The workbench page and its files, the guides, and the health check.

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

// Files that people drop: taking one in, and what became of it.

// dropOf is the file of an upload. It is the body as it is, or the one file in a form, whose fields may name it and its
// day as the address can. Plain text without a name is a text that somebody wrote or pasted, and may have a title.
func dropOf(c *call) (ingest.Drop, error) {
	d := ingest.Drop{Name: c.q("name", ""), Data: c.body, By: callerName(c.who, c.r.Header),
		Modified: c.q("modified", ""), Title: c.q("title", "")}
	kind, params, _ := mime.ParseMediaType(c.r.Header.Get("Content-Type"))
	if kind != "multipart/form-data" {
		d.Text = kind == "text/plain" && d.Name == ""
		return d, nil
	}
	files, form := 0, multipart.NewReader(bytes.NewReader(c.body), params["boundary"])
	for {
		p, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return d, status(http.StatusBadRequest, "the form could not be read: %v", err)
		}
		b, err := io.ReadAll(p)
		if err != nil {
			return d, status(http.StatusBadRequest, "the form could not be read: %v", err)
		}
		switch name := p.FormName(); {
		case p.FileName() != "":
			files, d.Data, d.Name = files+1, b, cmp.Or(d.Name, p.FileName())
		case name == "name":
			d.Name = cmp.Or(c.q("name", ""), string(b), d.Name)
		case name == "modified":
			d.Modified = cmp.Or(d.Modified, string(b))
		}
	}
	if files != 1 {
		return d, status(http.StatusBadRequest, "the form holds %d files, and an upload takes one", files)
	}
	return d, nil
}

// upload answers POST /ui/uploads: the body is the file, or a form with the file in it. Reading goes on in the
// background.
func (g *API) upload(c *call) (any, error) {
	in, err := g.d.IngestIn(c.ctx)
	if err != nil {
		return nil, err
	}
	d, err := dropOf(c)
	if err != nil {
		return nil, err
	}
	mod := d.Modified
	if _, err := time.Parse(time.DateOnly, mod); mod != "" && err != nil {
		return nil, status(400, "modified must be a day of the calendar, written as YYYY-MM-DD")
	}
	v, err := in.Accept(c.ctx, d)
	if errors.Is(err, ingest.ErrUnreadKind) {
		return nil, status(http.StatusUnsupportedMediaType, "%s", err.Error())
	}
	if err != nil {
		return nil, err
	}
	views, err := g.d.UploadViews(c.ctx, []ingest.UploadView{v})
	if err != nil {
		return nil, err
	}
	return &Raw{Status: 202, JSON: views[0]}, nil
}

// listUploads answers ListUploads.
func (g *API) listUploads(ctx context.Context, m *knowledgev1.ListUploadsRequest) (any, error) {
	limit := cmp.Or(int(m.GetLimit()), 30)
	in, err := g.d.IngestIn(ctx)
	if err != nil {
		return nil, err
	}
	l, err := in.Uploads(ctx, m.GetIds(), min(limit, 200))
	if err != nil {
		return nil, err
	}
	views, err := g.d.UploadViews(ctx, l.Items)
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": views, "accepts": l.Accepts, "max_mb": l.MaxMB, "backend": backendName(ctx)}, nil
}

// The calls behind the workbench screens: browse, search and correct.

// One plain sentence for each op of the TBox and ABox logs (describe_op), as the history and the change set
// screens show them.

// labeler names an id.
type labeler func(any) string

// templates word the simple op kinds: {t} is the target's label, {x} a field, {@x} the label of a field.
var templates = map[string]string{
	"rename":           "Renamed “{t}” to “{label}”",
	"set_definition":   "Rewrote the definition of “{t}”",
	"add_alias":        "Added alias “{alias}” to “{t}”",
	"remove_alias":     "Removed alias “{alias}” from “{t}”",
	"merge":            "Merged “{@source}” into “{@target}”",
	"set_domain_range": "Changed what “{t}” connects",
	"set_disjoint":     "Declared “{@a}” and “{@b}” mutually exclusive",
	"set_key":          "Set the identifying property of “{t}”",
	"set_fixed":        "Changed whether agents may add to “{t}”",
	"set_good_for":     "Changed for how long “{t}” counts as fresh",
	"lock":             "Locked “{t}”",
	"unlock":           "Unlocked “{t}”",
	"_restore":         "Undid an earlier change",
	"add_entity":       "Added entity “{name}”",
	"hold_entity":      "Held back “{name}”, which is not on the fixed list of “{@list}”",
	"admit_entity":     "Let “{name}” count as an entity of “{@class}”",
	"merge_entities":   "Merged entity “{@source}” into “{@target}”",
	"retype_entity":    "Changed the class of “{t}” from “{@from}” to “{@to}”",
	"rename_entity":    "Renamed entity “{from}” to “{to}”",
	"set_aliases":      "Changed the aliases of “{t}”",
	"approve":          "Accepted a fact",
	"supersede":        "Replaced an older value with a newer one",
}

// describers word the op kinds whose sentence depends on their fields.
var describers = map[string]func(op map[string]any, t string, lab labeler) string{
	"add_class":       describeAddClass,
	"add_property":    describeAddProperty,
	"set_parent":      describeSetParent,
	"split":           describeSplit,
	"deprecate":       describeDeprecate,
	"set_cardinality": describeCardinality,
	"phase_out":       describePhaseOut,
	"assert":          describeAssert,
	"retract":         describeRetract,
}

var placeholder = regexp.MustCompile(`\{(@?)([a-z]+)\}`)

// fillTemplate writes a template for an op.
func fillTemplate(tpl string, op map[string]any, t string, lab labeler) string {
	return placeholder.ReplaceAllStringFunc(tpl, func(m string) string {
		p := placeholder.FindStringSubmatch(m)
		switch {
		case p[2] == "t" && p[1] == "":
			return t
		case p[1] == "@":
			return lab(op[p[2]])
		}
		return g(op, p[2])
	})
}

// describeOp is the sentence of one op.
func describeOp(op map[string]any, lab labeler) string {
	k := basic.String(op["op"])
	t := lab(firstOf(op, "target", "id", "source"))
	if f, ok := describers[k]; ok {
		return f(op, t, lab)
	}
	if tpl, ok := templates[k]; ok {
		return fillTemplate(tpl, op, t, lab)
	}
	s := strings.ReplaceAll(k, "_", " ")
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
}

// firstOf is the first truthy value of the keys, else nil.
func firstOf(op map[string]any, keys ...string) any {
	for _, k := range keys {
		if v := op[k]; v != nil && v != "" {
			return v
		}
	}
	return nil
}

// g reads a field as a person reads it.
func g(op map[string]any, k string) string {
	return basic.Show(op[k])
}

// describeAddClass words add_class.
func describeAddClass(op map[string]any, _ string, lab labeler) string {
	s := "Added class “" + g(op, "label") + "”"
	if p := op["parent"]; p != nil && p != "" {
		s += " under “" + lab(p) + "”"
	}
	return s
}

// describeAddProperty words add_property.
func describeAddProperty(op map[string]any, _ string, lab labeler) string {
	rng := g(op, "range")
	if k, ok := op["kind"]; !ok || k == "object" {
		rng = lab(op["range"])
	}
	return "Added property “" + g(op, "label") + "” from “" + lab(op["domain"]) + "” to " + rng
}

// describeSetParent words set_parent.
func describeSetParent(op map[string]any, t string, lab labeler) string {
	if p := op["parent"]; p != nil && p != "" {
		return "Moved “" + t + "” under “" + lab(p) + "”"
	}
	return "Made “" + t + "” a top-level class"
}

// describeDeprecate words deprecate.
func describeDeprecate(op map[string]any, t string, _ labeler) string {
	if to := g(op, "moved_to"); basic.Present(op["moved_to"]) {
		return "Moved “" + t + "” to the namespace " + to
	}
	return "Retired “" + t + "”"
}

// describeSplit words split.
func describeSplit(op map[string]any, _ string, lab labeler) string {
	var parts []string
	into, _ := op["into"].([]any)
	for _, p := range into {
		m, _ := p.(map[string]any)
		parts = append(parts, "“"+basic.Show(m["label"])+"”")
	}
	return "Split “" + lab(op["source"]) + "” into " + strings.Join(parts, ", ")
}

// describePhaseOut words phase_out.
func describePhaseOut(op map[string]any, t string, lab labeler) string {
	if !registry.ValueOf(op) {
		return "Kept “" + t + "” after all"
	}
	say := "Started to phase out “" + t + "”"
	if basic.Present(op["use"]) {
		say += " in favor of “" + lab(op["use"]) + "”"
	}
	return say
}

// describeCardinality words set_cardinality.
func describeCardinality(op map[string]any, t string, _ labeler) string {
	if op["cardinality"] == "one" {
		return "Set “" + t + "” to hold one value"
	}
	return "Set “" + t + "” to hold many values"
}

// describeAssert words assert.
func describeAssert(op map[string]any, _ string, _ labeler) string {
	if c := op["corrects"]; c != nil && c != "" && c != false {
		return "Corrected a fact"
	}
	return "Recorded a fact"
}

// describeRetract words retract.
func describeRetract(op map[string]any, _ string, _ labeler) string {
	r := op["reason"]
	if r == nil || r == "other" {
		return "Rejected a fact"
	}
	return "Rejected a fact (" + strings.ReplaceAll(basic.Show(r), "_", " ") + ")"
}
