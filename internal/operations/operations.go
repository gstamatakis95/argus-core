// Package operations opens everything argus can do to agents. The tools made for agents (tools.json of the domains)
// answer the common questions. For all the rest there are three: find_operations looks an operation up,
// read_operation runs one that only reads, and change_operation one that changes something. A few hundred tools would
// fill an agent's context, and a client can let the agent read freely while it asks a person about each change.
//
// An operation runs as the request a person's click makes, sent to the same handler with the credentials the agent
// came with. So every right, role and limit holds as it does there, and there is no second set of rules to keep.
//
// catalogue.json names the operations. A test in internal/rest fails when a route or a call is in it nowhere.
package operations

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/contracts"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/search/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	_ "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/workbench/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/operations"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

//go:embed catalogue.json
var catalogueJSON []byte

//go:embed tools.json
var toolsJSON []byte

// The tools.
const (
	factsTool  = "add_facts"
	findTool   = "find_operations"
	readTool   = "read_operation"
	changeTool = "change_operation"
)

const (
	// maxAnswer is the most bytes of an answer an agent gets at once.
	maxAnswer = 100_000
	// maxFound is the most operations a search lists.
	maxFound = 25
	// nobody is who acts when the agent gives no name.
	nobody = "agent"
)

// Core is the catalogue of core's own operations. It is read when a server starts.
func Core() *operations.Catalogue {
	return operations.MustLoad(catalogueJSON, contracts.UI)
}

// known are the operations by the routes and the calls that carry them out, those that do the same included.
var known = sync.OnceValue(func() map[string]*operations.Operation {
	c, out, by := Core(), map[string]*operations.Operation{}, map[string]*operations.Operation{}
	for _, a := range c.Areas {
		for _, o := range a.Operations {
			out[o.At], by[o.Name] = o, o
		}
	}
	for at, name := range c.Same {
		out[at] = by[name]
	}
	return out
})

// OnlyReads tells whether a route ("GET /ontology") or a call ("argus.search.v1.SearchService/Search") of core changes
// nothing. One that the catalogue does not say so of counts as a change.
func OnlyReads(at string) bool {
	o := known()[at]
	return strings.HasPrefix(at, http.MethodGet+" ") || o != nil && o.Reads
}

// Undoable tells whether what a route or a call of core changes can be undone.
func Undoable(at string) bool {
	o := known()[at]
	return o != nil && o.Tries
}

// Set offers operations as tools.
type Set struct {
	areas []*operations.Area
	by    map[string]*operations.Operation
	// Changes tries changes and keeps what is needed to undo them. Without it no change can be tried first.
	Changes Changes
	// Names says which argument of a refused operation names nothing, and what was probably meant.
	Names Names
	// Serve answers the operations that have no handler of their own.
	Serve http.Handler
}

var _ tool.Set = &Set{}

// New makes the tools of some catalogues. Of two operations with one name the later catalogue's counts.
func New(cs ...*operations.Catalogue) *Set {
	s := &Set{by: map[string]*operations.Operation{}}
	for _, c := range cs {
		s.areas = append(s.areas, c.Areas...)
		for _, a := range c.Areas {
			for _, o := range a.Operations {
				s.by[o.Name] = o
			}
		}
	}
	return s
}

// Tools lists the tools.
func (*Set) Tools() []tool.Tool {
	return tool.Parse(toolsJSON)
}

// in are the arguments of the tools. Each reads its own.
type in struct {
	Query     string          `json:"query"`
	Area      string          `json:"area"`
	Names     []string        `json:"names"`
	Operation string          `json:"operation"`
	Arguments json.RawMessage `json:"arguments"`
	Namespace string          `json:"namespace"`
	Agent     string          `json:"agent"`
	From      int             `json:"from"`
	Preview   bool            `json:"preview"`
	Detail    string          `json:"detail"`
	Decided   bool            `json:"decided_by_person"`
	Facts     json.RawMessage `json:"facts"`
}

// Call runs one of the tools.
func (s *Set) Call(ctx context.Context, name string, raw []byte) (any, error) {
	if !slices.Contains([]string{findTool, readTool, changeTool, factsTool}, name) {
		return nil, tool.Unknown(name)
	}
	for _, t := range s.Tools() {
		if t.Name == name {
			if why := t.Check(raw); why != "" {
				return failed(why), nil
			}
		}
	}
	var a in
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return failed("the arguments do not fit the tool: " + err.Error()), nil
		}
	}
	switch name {
	case findTool:
		return s.find(a), nil
	case factsTool:
		a.Operation, a.Decided = factsTool, false
		a.Arguments = slices.Concat([]byte(`{"facts":`), a.Facts, []byte("}"))
	}
	o := s.by[a.Operation]
	switch {
	case o == nil:
		return failed(s.unknown(a.Operation)), nil
	case o.Reads && name == changeTool:
		return failed(o.Name + " only reads, run it with " + readTool), nil
	case !o.Reads && name == readTool:
		return failed(o.Name + " changes something, run it with " + changeTool), nil
	}
	return s.run(ctx, o, a)
}

// Operation is the operation that a call of one of the tools names, empty when there is none of that name.
func (s *Set) Operation(tool string, raw []byte) string {
	var a in
	if tool == factsTool {
		return factsTool
	}
	if tool == findTool || json.Unmarshal(raw, &a) != nil || s.by[a.Operation] == nil {
		return ""
	}
	return a.Operation
}

// failed is the answer of a tool that could not do as asked.
func failed(why string) map[string]any {
	return map[string]any{"error": why}
}

// run carries an operation out.
func (s *Set) run(ctx context.Context, o *operations.Operation, a in) (any, error) {
	c := callerOf(ctx)
	if a.Decided && c.agent {
		return failed("decided_by_person is for an agent that uses the sign-in of a person. You are a member of your " +
			"own, so what you do is yours. Leave a decision to a person"), nil
	}
	by := cmp.Or(c.name, strings.TrimSpace(a.Agent), nobody)
	sc, err := scope.New(scope.Of(ctx).Tenant, cmp.Or(a.Namespace, scope.Of(ctx).Namespace))
	if err != nil {
		return failed(err.Error()), nil
	}
	r, err := o.Request(bare{ctx}, a.Arguments, by)
	if errors.Is(err, operations.ErrArguments) {
		why := strings.TrimSpace(err.Error())
		if !strings.HasSuffix(why, "?") {
			why += "."
		}
		return map[string]any{"error": why + " Its arguments are in takes.", "takes": o.Input}, nil
	}
	if err != nil {
		return nil, err
	}
	c.sign(r, sc, by)
	telemetry.Inject(ctx, r.Header)
	h := o.Handler
	if h == nil {
		h = s.Serve
	}
	w := &answer{head: http.Header{}, code: http.StatusOK}
	do := func(ctx context.Context) { h.ServeHTTP(w, r.WithContext(ctx)) }
	through := access.Through(r.Context(), a.Decided)
	if o.Reads {
		do(r.Context())
		if a.From == 0 && a.Detail != tool.Full {
			if out := w.short(a.Arguments); out != nil {
				return out, ctx.Err()
			}
		}
		out := w.shown(max(a.From, 0))
		s.hint(ctx, sc, a.Arguments, out)
		return out, ctx.Err()
	}
	out, err := s.change(through, change{o: o, scope: sc, by: by, preview: a.Preview, do: do, w: w})
	s.hint(ctx, sc, a.Arguments, out)
	return out, errors.Join(err, ctx.Err())
}

// Names looks at the arguments of an operation in a scope and says which id is none, empty when all are.
type Names func(ctx context.Context, sc scope.Scope, args []byte) string

// hint adds what was probably meant to the answer of an operation that did not find what it was given. A caller who may
// not run the operation gets no hint, since it would tell what there is.
func (s *Set) hint(ctx context.Context, sc scope.Scope, args []byte, out map[string]any) {
	code, _ := out["status"].(int)
	if s.Names == nil || !slices.Contains([]int{http.StatusBadRequest, http.StatusNotFound,
		http.StatusUnprocessableEntity}, code) {
		return
	}
	if h := s.Names(ctx, sc, args); h != "" {
		out["hint"] = h
	}
}

// Caller is who sent a request to the tools: the headers it came with, before anything looked at them, and the name
// the checks in front of the tools gave them. agent tells that it is a member that is an agent.
type caller struct {
	head  http.Header
	name  string
	agent bool
}

// callerKey is the context key of the caller.
type callerKey struct{}

// callerOf is the caller of a context.
func callerOf(ctx context.Context) caller {
	c, _ := ctx.Value(callerKey{}).(caller)
	return c
}

// CallerName is the name the caller of the tools signed in with, empty when it did not.
func CallerName(ctx context.Context) string {
	return callerOf(ctx).name
}

// actorHeader names who a request acts for.
const actorHeader = "X-Argus-Actor"

// Arriving keeps the headers of a request as they came in. It must go around everything that checks a request: such a
// check may put stronger credentials in the place of the caller's.
func Arriving(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := caller{head: r.Header.Clone()}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, c)))
	})
}

// Checked keeps who the guard found the caller to be. It goes right in front of the tools. Whoever only says who they
// are may say so for each operation afresh.
func Checked(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := callerOf(r.Context())
		if p, ok := access.PrincipalOf(r.Context()); ok && !p.Unverified {
			c.name, c.agent = p.Subject, p.Kind == access.Agent
		} else {
			c.name, _ = url.PathUnescape(r.Header.Get(actorHeader))
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, c)))
	})
}

// WithToken is a context whose operations are asked for with an API token, for an agent that sends no headers.
func WithToken(ctx context.Context, token string) context.Context {
	c := caller{head: http.Header{}}
	if token != "" {
		c.head.Set("Authorization", "Bearer "+token)
	}
	return context.WithValue(ctx, callerKey{}, c)
}

// own are the headers that belong to the agent's request and not to what it asks for.
var own = []string{"Accept", "Accept-Encoding", "Connection", "Content-Encoding", "Content-Length", "Content-Type",
	"Cookie", "If-Match", "If-Modified-Since", "If-None-Match", "If-Unmodified-Since", "Last-Event-Id", "Range",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// sign puts the caller's credentials on a request, the scope it works in and who acts. Of the cookies only the session
// is one of them.
func (c caller) sign(r *http.Request, s scope.Scope, by string) {
	for k, v := range c.head {
		if !slices.Contains(own, k) && !strings.HasPrefix(k, "Mcp-") {
			r.Header[k] = slices.Clone(v)
		}
	}
	was := http.Request{Header: c.head}
	if k, err := was.Cookie(people.SessionCookie); err == nil {
		r.AddCookie(k)
	}
	r.Header.Set(rpc.WebNamespaceHeader, s.Namespace)
	r.Header.Set(rpc.NamespaceHeader, s.Namespace)
	r.Header.Set(rpc.TenantHeader, s.Tenant)
	r.Header.Set(actorHeader, url.PathEscape(by))
}

// bare is a context that ends with another one and carries nothing of it. What was found out about the request to the
// tools must not count for the one they make.
type bare struct{ of context.Context }

// Deadline is that of the other.
func (b bare) Deadline() (time.Time, bool) { return b.of.Deadline() }

// Done is that of the other.
func (b bare) Done() <-chan struct{} { return b.of.Done() }

// Err is that of the other.
func (b bare) Err() error { return b.of.Err() }

// Value is nothing.
func (bare) Value(any) any { return nil }

// answer takes down what a handler answers.
type answer struct {
	head http.Header
	code int
	sent bool
	body bytes.Buffer
}

// Header is the header of the answer.
func (w *answer) Header() http.Header { return w.head }

// WriteHeader notes the first status.
func (w *answer) WriteHeader(code int) {
	if !w.sent {
		w.code, w.sent = code, true
	}
}

// Write adds to the body.
func (w *answer) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(b)
}

// shown is the answer as an agent gets it: the JSON, or the text of a file. One that is too long comes in parts.
func (w *answer) shown(from int) map[string]any {
	b := w.body.Bytes()
	if w.code >= http.StatusMultipleChoices {
		return map[string]any{"error": reason(w.code, b), "status": w.code}
	}
	out := map[string]any{"status": w.code}
	if from == 0 && len(b) <= maxAnswer {
		if json.Valid(b) {
			out["result"] = json.RawMessage(b)
		} else {
			out["text"] = string(b)
		}
		return out
	}
	start := edge(b, min(from, len(b)))
	end := edge(b, min(start+maxAnswer, len(b)))
	out["text"], out["bytes"] = string(b[start:end]), len(b)
	if end < len(b) {
		out["next_from"] = end
		out["note"] = "This is a part of the answer. Ask for less, or read on with from."
	}
	return out
}

// shortest is the size of an answer that is not worth shortening.
const shortest = 1500

// short is a JSON answer cut to what an agent needs, nil when there is nothing to cut or it is too long even so.
func (w *answer) short(args []byte) map[string]any {
	b := w.body.Bytes()
	if w.code >= http.StatusMultipleChoices || len(b) < shortest || !json.Valid(b) {
		return nil
	}
	var asked struct {
		Limit int `json:"limit"`
	}
	_ = json.Unmarshal(args, &asked)
	v, cuts, err := tool.Short(json.RawMessage(b), asked.Limit)
	if err != nil {
		return nil
	}
	if s, err := json.Marshal(v); err != nil || len(s) > maxAnswer {
		return nil
	}
	return shortened(map[string]any{"status": w.code, "result": v}, cuts)
}

// shortened notes in an answer what was cut from it.
func shortened(out map[string]any, cuts []string) map[string]any {
	if len(cuts) > 0 {
		out["cut"] = cuts
		out["note"] = `Narrow the question, give a limit, or ask again with detail "full".`
	}
	return out
}

// edge moves a place in a text back to where a character starts.
func edge(b []byte, i int) int {
	for i > 0 && i < len(b) && !utf8.RuneStart(b[i]) {
		i--
	}
	return i
}

// reason is why a request was refused, in the words of the route or the call.
func reason(code int, b []byte) string {
	var said struct {
		Detail  any    `json:"detail"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(b, &said)
	if s, ok := said.Detail.(string); ok {
		return s
	}
	return cmp.Or(said.Message, http.StatusText(code))
}

// Running an operation that changes something: first as a preview when the agent asks for one, and with what it takes
// to undo it in the answer.

// undoOperation is the operation that takes a change back.
const undoOperation = "undo_change"

// Changes tries changes and keeps them. TryChange runs a change, says what it touched and takes it back. KeepChange
// runs one and returns the id to undo it with, empty when it touched nothing.
type Changes interface {
	TryChange(ctx context.Context, sc scope.Scope, run func(ctx context.Context)) (any, error)
	KeepChange(ctx context.Context, sc scope.Scope, operation, actor string, run func(ctx context.Context)) (string,
		error)
}

// change is one run of an operation that changes something.
type change struct {
	o       *operations.Operation
	scope   scope.Scope
	by      string
	preview bool
	do      func(ctx context.Context)
	w       *answer
}

// undoing says how an operation is undone.
func undoing(o *operations.Operation) string {
	switch {
	case o.Reads:
		return ""
	case o.Tries:
		return "Its answer has the call that undoes it."
	}
	return cmp.Or(o.Undo, "Nobody has said how to undo it.")
}

// instead is what an agent without the right to change something can do.
const instead = "This is not yours to do. Leave it to a person: suggest_fact or report_wrong_answer " +
	"for a fact, propose_change for the ontology. Or ask for a role that may."

// change runs or previews an operation, and says what to do instead when it is refused for the caller's role.
func (s *Set) change(ctx context.Context, c change) (map[string]any, error) {
	out, err := s.carry(ctx, c)
	if out["status"] == http.StatusForbidden {
		out["instead"] = instead
	}
	return out, err
}

// carry runs or previews an operation.
func (s *Set) carry(ctx context.Context, c change) (map[string]any, error) {
	tries := c.o.Tries && s.Changes != nil
	if c.preview {
		if !tries {
			return map[string]any{"preview": true, "changed": false, "does": c.o.Does, "undo": undoing(c.o),
				"note": "This operation cannot be tried first. Nothing was changed."}, nil
		}
		touched, err := s.Changes.TryChange(ctx, c.scope, c.do)
		if err != nil {
			return nil, err
		}
		out := c.w.shown(0)
		if out["error"] == nil {
			out["preview"], out["changed"], out["would_change"] = true, false, touched
		}
		return out, nil
	}
	if !tries {
		c.do(ctx)
		out := c.w.shown(0)
		if out["error"] == nil {
			out["undo"] = undoing(c.o)
		}
		return out, nil
	}
	id, err := s.Changes.KeepChange(ctx, c.scope, c.o.Name, c.by, c.do)
	out := c.w.shown(0)
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "operations: a change was made and not kept for undoing", "operation", c.o.Name,
			"err", err)
		out["undo"] = "The change was made, but argus could not note how to undo it. get_history shows what was before."
	case id != "":
		out["undo"] = map[string]any{"operation": undoOperation, "arguments": map[string]any{"id": id}}
	case c.w.code < http.StatusMultipleChoices:
		out["undo"] = "Nothing was changed, so there is nothing to undo."
	}
	return out, nil
}

// Looking operations up: every area with the names in it, the ones that match some words, or all about a few.

// found is an operation as a search shows it. The arguments are there when the agent named it, or when few match.
type found struct {
	Name      string         `json:"name"`
	Area      string         `json:"area"`
	Does      string         `json:"does"`
	Run       string         `json:"run_with"`
	Undo      string         `json:"undo,omitempty"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

// few is how many matches are shown with their arguments.
const few = 3

// find answers find_operations.
func (s *Set) find(a in) map[string]any {
	if len(a.Names) > 0 {
		return s.named(a.Names)
	}
	words := strings.Fields(strings.ToLower(strings.ReplaceAll(a.Query, "_", " ")))
	if len(words) == 0 && a.Area == "" {
		return s.overview()
	}
	type hit struct {
		o     *operations.Operation
		area  string
		score int
	}
	var hits []hit
	known := false
	for _, ar := range s.areas {
		if a.Area != "" && !strings.EqualFold(a.Area, ar.Name) {
			continue
		}
		known = true
		for _, o := range ar.Operations {
			if n := score(o, ar, words); n > 0 || len(words) == 0 {
				hits = append(hits, hit{o, ar.Name, n})
			}
		}
	}
	if !known {
		return failed(s.unknownArea(a.Area))
	}
	slices.SortStableFunc(hits, func(x, y hit) int { return cmp.Compare(y.score, x.score) })
	out, limit := []found{}, len(hits)
	if len(words) > 0 {
		limit = min(limit, maxFound)
	}
	for i, h := range hits[:limit] {
		out = append(out, shown(h.o, h.area, len(words) > 0 && i < few))
	}
	return map[string]any{"total": len(hits), "operations": out}
}

// overview is every area with the names of its operations.
func (s *Set) overview() map[string]any {
	areas := []map[string]any{}
	for _, a := range s.areas {
		names := []string{}
		for _, o := range a.Operations {
			names = append(names, o.Name)
		}
		areas = append(areas, map[string]any{"area": a.Name, "about": a.About, "operations": names})
	}
	return map[string]any{"areas": areas}
}

// named is all about some operations.
func (s *Set) named(names []string) map[string]any {
	out, missing := []found{}, []string{}
	for _, n := range names {
		if s.by[n] == nil {
			missing = append(missing, n)
		}
	}
	for _, a := range s.areas {
		for _, o := range a.Operations {
			if slices.Contains(names, o.Name) {
				out = append(out, shown(o, a.Name, true))
			}
		}
	}
	if len(out) == 0 {
		return failed(s.unknown(missing[0]))
	}
	res := map[string]any{"operations": out}
	if len(missing) > 0 {
		res["unknown"] = missing
	}
	return res
}

// unknown says that there is no operation of a name, and which ones are like it.
func (s *Set) unknown(name string) string {
	hint := textutil.Offer(name, textutil.Names(basic.SortedKeys(s.by)))
	if hint == "" {
		hint = findTool + " finds operations by what they do."
	}
	return fmt.Sprintf("There is no operation %q. %s", name, hint)
}

// unknownArea says that there is no area of a name, and which there are.
func (s *Set) unknownArea(name string) string {
	names := make([]string, len(s.areas))
	for i, a := range s.areas {
		names[i] = a.Name
	}
	return fmt.Sprintf("There is no area %q. The areas are %s.", name, strings.Join(names, ", "))
}

// shown is one operation, with its arguments when asked.
func shown(o *operations.Operation, area string, arguments bool) found {
	f := found{Name: o.Name, Area: area, Does: o.Does, Run: changeTool}
	if o.Reads {
		f.Run = readTool
	}
	if arguments {
		f.Arguments, f.Undo = o.Input, undoing(o)
	}
	return f
}

// score says how well an operation fits some words: a word in the name counts most, then one in the area, then one in
// the description.
func score(o *operations.Operation, a *operations.Area, words []string) int {
	n := 0
	for _, w := range words {
		if len(w) > 3 {
			w = strings.TrimSuffix(w, "s")
		}
		switch {
		case strings.Contains(o.Name, w):
			n += 5
		case strings.Contains(a.Name, w):
			n += 3
		case strings.Contains(strings.ToLower(o.Does), w):
			n += 2
		}
	}
	return n
}
