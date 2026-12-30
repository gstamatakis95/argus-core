// Tests of what holds for every call: the contracts, the rights, the point in time, Undo, a service with no model, and
// two people who write the same at once.

package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	sorting "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/reasoner"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	ports "github.com/gstamatakis95/argus-knowledge-base/ports/operations"
)

// rpc calls a method of a service with a body of JSON.
func (l client) rpc(m rpc.Mount, method, body string) *httptest.ResponseRecorder {
	l.t.Helper()
	srv := rpc.NewServer(nil)
	var at string
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		p, h := m(opts...)
		at = p
		return p, h
	})
	r := httptest.NewRequestWithContext(l.t.Context(), http.MethodPost, path.Join(at, method), strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Mux.ServeHTTP(w, r)
	return w
}

// answered reads the answer of a call into out and returns its status. A refusal goes to the log of the test.
func (l client) answered(method string, w *httptest.ResponseRecorder, out proto.Message) int {
	l.t.Helper()
	if w.Code != http.StatusOK {
		l.t.Log(method, w.Body.String())
	} else if err := protojson.Unmarshal(w.Body.Bytes(), out); err != nil {
		l.t.Fatal(err)
	}
	return w.Code
}

// The language-neutral conformance cases (contracts/conformance/<domain>/cases.json), run against the calls on a
// fresh database: ids become <id:N> by first appearance, timestamps <ts>, JSON compares as maps and every other body
// byte for byte. With ARGUS_UPDATE_CONTRACTS=1 the answers are recorded instead, review the diff.

var (
	idRe   = regexp.MustCompile(`\b[a-z]{3}_[0-9a-f]{16}\b`)
	tsRe   = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})?`)
	varRe  = regexp.MustCompile(`\{\{(\w+)\}\}`)
	dateRe = regexp.MustCompile(`mapping_date: "\d{4}-\d{2}-\d{2}"`)
)

// step is one recorded exchange.
type step struct {
	Name    string            `json:"name"`
	Call    string            `json:"call,omitempty"` // such as KnowledgeService/ListFacts, with JSON as its request
	Path    string            `json:"path,omitempty"` // the address of a file, for what is no call
	JSON    any               `json:"json,omitempty"`
	Capture map[string]string `json:"capture,omitempty"`
	Expect  map[string]any    `json:"expect"`
}

// normaliser numbers generated ids by first appearance.
type normaliser struct {
	ids map[string]string
}

// text normalises one string.
func (n *normaliser) text(s string) string {
	s = dateRe.ReplaceAllString(tsRe.ReplaceAllString(s, "<ts>"), `mapping_date: "<date>"`)
	return idRe.ReplaceAllStringFunc(s, func(id string) string {
		if v, ok := n.ids[id]; ok {
			return v
		}
		n.ids[id] = fmt.Sprintf("<id:%d>", len(n.ids)+1)
		return n.ids[id]
	})
}

// value normalises a decoded JSON value.
func (n *normaliser) value(v any) any {
	switch x := v.(type) {
	case string:
		return n.text(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = n.value(e)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[n.text(k)] = n.value(e)
		}
		return out
	}
	return v
}

// fill replaces {{var}} with captured values.
func fill(v any, vars map[string]any) any {
	switch x := v.(type) {
	case string:
		return varRe.ReplaceAllStringFunc(x, func(m string) string { return fmt.Sprint(vars[m[2:len(m)-2]]) })
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = fill(e, vars)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = fill(e, vars)
		}
		return out
	}
	return v
}

// pick reads a dotted path.
func pick(v any, path string) any {
	for p := range strings.SplitSeq(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[p]
		case []any:
			var i int
			_, _ = fmt.Sscan(p, &i)
			v = x[i]
		}
	}
	return v
}

// newServer opens every domain on a fresh database and serves the calls.
func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	_, srv := serve(t)
	return srv
}

// serve opens the domains on a fresh database, with settings for every namespace, and serves the calls over them.
func serve(t *testing.T, st ...*settingsv1.Settings) (*core.Domains, *httptest.Server) {
	t.Helper()
	o := core.Options{URL: dbtest.Database(t)}
	for _, s := range st {
		o.Config.Settings.Settings = s
	}
	d, err := core.Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	_, h := guarded(d)
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.Close()
		d.Close()
	})
	return d, srv
}

// procedure is the address of a call, which is named by its service without the package, such as TeamService/GetMe. An
// address stays as it is.
func procedure(call string) string {
	out := call
	service, method, _ := strings.Cut(call, "/")
	protoregistry.GlobalFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		if s := f.Services().ByName(protoreflect.Name(service)); s != nil {
			out = fmt.Sprintf("/%s/%s", s.FullName(), method)
		}
		return out == call
	})
	return out
}

// send runs one request.
func send(t *testing.T, base string, s step, vars map[string]any) (int, string, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+fill(s.Path, vars).(string), nil)
	if s.Call != "" {
		b := []byte("{}")
		if s.JSON != nil {
			b, _ = json.Marshal(fill(s.JSON, vars))
		}
		req, _ = http.NewRequest(http.MethodPost, base+procedure(s.Call), bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	media := strings.TrimSpace(strings.Split(res.Header.Get("Content-Type"), ";")[0])
	return res.StatusCode, media, raw
}

// check compares one step's answer with its expectation.
func check(t *testing.T, s step, n *normaliser, code int, media string, raw []byte) {
	t.Helper()
	if want := int(s.Expect["status"].(float64)); code != want {
		t.Errorf("%s: status %d, want %d: %s", s.Name, code, want, truncate(string(raw)))
	}
	if want := s.Expect["media_type"]; media != want {
		t.Errorf("%s: media type %q, want %q", s.Name, media, want)
	}
	if want, ok := s.Expect["text"].(string); ok {
		got := n.text(string(raw))
		if got != want {
			t.Errorf("%s: text differs\n got  %s\n want %s", s.Name, truncate(got), truncate(want))
		}
		return
	}
	var body any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Errorf("%s: not JSON: %s", s.Name, truncate(string(raw)))
		return
	}
	if got := n.value(body); !reflect.DeepEqual(got, s.Expect["json"]) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(s.Expect["json"])
		t.Errorf("%s: json differs\n got  %s\n want %s", s.Name, truncate(string(gb)), truncate(string(wb)))
	}
}

// truncate shortens a body for a failure message.
func truncate(s string) string {
	if len(s) > 1500 {
		return s[:1500] + "..."
	}
	return s
}

// TestConformance runs every domain's recorded cases against the calls.
func TestConformance(t *testing.T) {
	dirs, err := filepath.Glob("../../contracts/conformance/*/cases.json")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	for _, path := range dirs {
		t.Run(filepath.Base(filepath.Dir(path)), func(t *testing.T) {
			doc := readCases(t, path)
			srv := newServer(t)
			n, vars := &normaliser{ids: map[string]string{}}, map[string]any{}
			for i, s := range doc.Steps {
				code, media, body := send(t, srv.URL, s, vars)
				var decoded any
				_ = json.Unmarshal(body, &decoded)
				for name, p := range s.Capture {
					vars[name] = pick(decoded, p)
				}
				if os.Getenv("ARGUS_UPDATE_CONTRACTS") == "1" {
					doc.Steps[i].Expect = n.answer(code, media, body)
					continue
				}
				check(t, s, n, code, media, body)
			}
			if os.Getenv("ARGUS_UPDATE_CONTRACTS") == "1" {
				doc.write(t, path)
			}
		})
	}
}

// caseFile is one domain's recorded cases.
type caseFile struct {
	Domain string `json:"domain"`
	About  string `json:"about"`
	Steps  []step `json:"steps"`
}

// readCases reads a domain's cases.
func readCases(t *testing.T, path string) *caseFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	doc := &caseFile{}
	if err := json.Unmarshal(raw, doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// write records the cases.
func (c *caseFile) write(t *testing.T, path string) {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(c); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Clean(path), b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// answer is a response as an expectation.
func (n *normaliser) answer(code int, media string, raw []byte) map[string]any {
	out := map[string]any{"status": code, "media_type": media}
	var body any
	if json.Unmarshal(raw, &body) != nil {
		out["text"] = n.text(string(raw))
		return out
	}
	out["json"] = n.value(body)
	return out
}

// The UI's API contract: every route of contracts/ui-api.openapi.json is served.

// TestTheContractNamesTheRefusals looks for the answers of requests that are too large, not allowed or make no sense.
func TestTheContractNamesTheRefusals(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/ui-api.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Body      json.RawMessage            `json:"requestBody"`
			Responses map[string]json.RawMessage `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for path, methods := range doc.Paths {
		for method, op := range methods {
			if (op.Body != nil || method == "post") && op.Responses["413"] == nil {
				t.Errorf("%s %s does not say 413", method, path)
			}
		}
	}
}

// TestEveryContractRouteIsServed looks each method and path of the contract up in the API's routes.
func TestEveryContractRouteIsServed(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/ui-api.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	g, n := New(&core.Domains{}, Options{}), 0
	for path, methods := range doc.Paths {
		for method := range methods {
			n++
			target := strings.NewReplacer("{", "", "}", "").Replace(path)
			req, err := http.NewRequest(strings.ToUpper(method), target, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, pattern := g.mux.Handler(req); pattern == "" {
				t.Errorf("%s %s is not served", strings.ToUpper(method), path)
			}
		}
	}
	if n == 0 {
		t.Error("the contract lists no route")
	}
}

// Agents can do what people can: every route and every call over a contract is an operation of the catalogue, does the
// same as one, or is left out for a reason that is written down.

// paramRe is a parameter of a path. The routes and the contract call some of them by different names.
var paramRe = regexp.MustCompile(`{\w+}`)

// plain is an address without the names of its parameters.
func plain(at string) string {
	return paramRe.ReplaceAllString(at, "{}")
}

// servedByCore lists every route of the API and of the contract, and every call of the mounted services.
func servedByCore(t *testing.T) map[string]bool {
	t.Helper()
	d, err := core.Open(t.Context(), core.Options{URL: dbtest.Database(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	out := map[string]bool{}
	for p := range New(d, Options{}).served {
		out[plain(p)] = true
	}
	raw, err := os.ReadFile("../../contracts/ui-api.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for path, methods := range doc.Paths {
		for m := range methods {
			out[plain(strings.ToUpper(m)+" "+path)] = true
		}
	}
	for _, mount := range slices.Concat(d.Mounts(), New(d, Options{}).calls()) {
		path, _ := mount()
		name := strings.Trim(path, "/")
		if strings.Contains(name, "/") {
			out[name] = true
			continue
		}
		s, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(name))
		if err != nil {
			t.Fatal(err)
		}
		ms := s.(protoreflect.ServiceDescriptor).Methods()
		for i := range ms.Len() {
			out[name+"/"+string(ms.Get(i).Name())] = true
		}
	}
	return out
}

// TestAgentsReachEverything fails when a route or a call is added and the catalogue does not name it, and when the
// catalogue names one that is gone.
func TestAgentsReachEverything(t *testing.T) {
	c, served, tools := operations.Core(), servedByCore(t), map[string]bool{}
	known := map[string]bool{}
	for _, a := range c.Areas {
		for _, o := range a.Operations {
			known[plain(o.At)], tools[o.Name] = true, true
		}
	}
	for _, x := range (&API{d: &core.Domains{}}).Tools().Tools() {
		tools[x.Name] = true
	}
	for at, name := range c.Same {
		known[plain(at)] = true
		if !tools[name] {
			t.Errorf("%s is said to be the same as %s, which does not exist", at, name)
		}
	}
	for at, why := range c.LeftOut {
		known[plain(at)] = true
		if why == "" {
			t.Errorf("%s is left out without a reason", at)
		}
	}
	for at := range served {
		if !known[at] {
			t.Errorf("agents cannot reach %s: name it in internal/operations/catalogue.json", at)
		}
	}
	for at := range known {
		if !served[at] {
			t.Errorf("the catalogue names %s, which is not served", at)
		}
	}
	if len(served) < 300 {
		t.Errorf("only %d routes and calls were looked at", len(served))
	}
}

// TestNoOperationTakesAnAuthor checks that an agent is never asked to say whose name a change goes under.
func TestNoOperationTakesAnAuthor(t *testing.T) {
	for _, a := range operations.Core().Areas {
		for _, o := range a.Operations {
			props, _ := o.Input["properties"].(map[string]any)
			if props["reviewer"] != nil || props["author"] != nil {
				t.Errorf("%s asks who acts", o.Name)
			}
			if m, _ := ports.Route(o.At); m == "GET" && !o.Reads {
				t.Errorf("%s only reads and does not say so", o.Name)
			}
		}
	}
}

// Tests of the team gate and of what is read of a body: the role a write needs however its keys are spelled, whose
// name it is recorded under, a store that fails, an upload that stays as it was sent, and the limits of a body.

// secret is the token of whoever runs the program in these tests. Without any token they are taken for the same.
const secret = "secret"

// guarded serves an API as a server does, with a guard over its access domain.
func guarded(d *core.Domains) (*API, http.Handler) {
	d.Access.Operator = func(h http.Header) bool {
		t := h.Get("Authorization")
		return t == "" || t == "Bearer "+secret
	}
	who := &people.Guard{Access: d.Access}
	g := New(d, Options{Guard: who})
	d.Views = g.Tools()
	srv := rpc.NewServer(who)
	srv.Mux.Handle("/", g)
	g.Mount(srv)
	return g, who.Wrap(srv.Mux)
}

// staff are the people of the tests, with the roles the demo has.
var staff = []people.Invented{{Name: "Ada", Role: "admin"}, {Name: "Stu", Role: "steward"},
	{Name: "Ann", Role: "curator"}, {Name: "Vera", Role: "viewer"}}

// team puts an admin, a steward, a curator and a viewer on the team, besides anybody else.
func (l client) team(more ...people.Invented) {
	l.t.Helper()
	err := l.d.Access.Invent(l.t.Context(), scope.DefaultTenant, scope.DefaultNamespace, append(more, staff...))
	if err != nil {
		l.t.Fatal(err)
	}
}

// token makes an access token of a member.
func (l client) token(name string) string {
	l.t.Helper()
	team, err := l.d.Access.Team(l.t.Context(), scope.DefaultTenant, scope.DefaultNamespace)
	i := slices.IndexFunc(team, func(m people.Teammate) bool { return m.Name == name })
	if err != nil || i < 0 {
		l.t.Fatalf("%s is not on the team: %v", name, err)
	}
	out, err := l.d.Access.CreateToken(l.t.Context(), connect.NewRequest(&accessv1.CreateTokenRequest{
		Tenant: scope.DefaultTenant, UserId: team[i].ID, Name: "test"}))
	if err != nil {
		l.t.Fatal(err)
	}
	return out.Msg.GetSecret()
}

// as makes a call with a body as it is, in the name of a person, and returns the status and the decoded answer.
func (l client) as(who, call, body string) (int, map[string]any) {
	l.t.Helper()
	req, err := http.NewRequest(http.MethodPost, l.srv.URL+procedure(call), strings.NewReader(body))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-argus-actor", url.PathEscape(who))
	return l.answer(req)
}

// answer sends a request and returns the status and the decoded answer.
func (l client) answer(req *http.Request) (int, map[string]any) {
	l.t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// at makes a call that looks at what was known at a time.
func (l client) at(known, call string, body map[string]any) (int, map[string]any) {
	l.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, l.srv.URL+procedure(call), bytes.NewReader(b))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-tx-at", known)
	return l.answer(req)
}

// tricks are the ways to hide what a body says from a reader of its exact keys. K stands for the kind and I for the id.
var tricks = []string{
	`{"kind":"K","id":"I","review":"REJECTED"}`,
	`{"Kind":"K","ID":"I","Review":"REJECTED","Reviewer":"Bob"}`,
	`{"KIND":"K","id":"I","review":"REJECTED"}`,
	"{\"\u212Aind\":\"K\",\"id\":\"I\",\"review\":\"REJECTED\"}",
	`{"items":[],"kind":"K","id":"I","review":"REJECTED"}`,
	`{"items":[{"kind":"entity","id":"x"}],"kind":"K","id":"I","review":"REJECTED"}`,
	`{"kind":"entity","Kind":"K","id":"I","review":"REJECTED"}`,
	`{"items":[{"Kind":"K","Id":"I","Review":"REJECTED","Reviewer":"Bob"}]}`,
	`{"Items":[{"kind":"K","id":"I","review":"REJECTED"}]}`,
	`{"items":[],"ITEMS":[{"kind":"K","id":"I","review":"REJECTED"}]}`,
	`{"items":[{"kind":"entity","id":"I"}],"Items":[{"KIND":"K","review":"REJECTED"}]}`,
}

// aClass is a class of the ontology.
func (l client) aClass() string {
	l.t.Helper()
	reg, err := l.d.RegistryIn(context.Background())
	if err != nil {
		l.t.Fatal(err)
	}
	o, err := reg.Ontology(context.Background(), "")
	if err != nil || len(o.ActiveClasses()) == 0 {
		l.t.Fatalf("no classes: %v", err)
	}
	return o.ActiveClasses()[0].ID
}

// TestTagRoleHoldsHoweverTheBodyIsSpelled tries to retire a class as a curator.
func TestTagRoleHoldsHoweverTheBodyIsSpelled(t *testing.T) {
	l := loaded(t)
	l.team()
	cls := l.aClass()
	for _, body := range tricks {
		body = strings.NewReplacer(`"K"`, `"class"`, `"I"`, `"`+cls+`"`).Replace(body)
		for _, path := range []string{"ReviewService/Tag", "ReviewService/TagMany"} {
			code, out := l.as("Ann", path, body)
			l.want(code != 200 || out["tagged"] == 0.0, "%s %s: %d %v", path, body, code, out)
		}
	}
	rv, err := l.d.ReviewIn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tag, err := rv.Store().Get(context.Background(), review.ReviewTags, cls)
	l.want(err == nil && tag == nil, "the class was tagged: %v %v", tag, err)
	code, _ := l.as("Stu", "ReviewService/Tag", `{"kind":"class","id":"`+cls+`","review":"REVIEWED"}`)
	l.want(code == 200, "a steward gets %d", code)
}

// refusesTricks checks that no body gets somebody without the right past the gate.
func (l client) refusesTricks(who, call string) {
	l.t.Helper()
	for _, body := range append([]string{"{}"}, tricks...) {
		code, out := l.as(who, call, body)
		l.want(code == http.StatusForbidden || code == http.StatusBadRequest && body != "{}", "%s, %s %s: %d %v", who,
			call, body, code, out)
	}
}

// openCalls are the calls that change something, and that whoever may read may make: they are about the caller,
// or a word to the others. Those of the tools for agents have a right of their own for each tool.
var openCalls = []string{"argus.alerts.v1.AlertsService/", "argus.ask.v1.AskService/ListTools",
	"argus.ask.v1.AskService/CallTool", "argus.review.v1.ReviewService/UndoAgentChange",
	"argus.workbench.v1.WorkbenchService/SearchAll", "argus.review.v1.TeamService/AddComment",
	"argus.review.v1.TeamService/ResolveThread", "argus.review.v1.TeamService/Propose",
	"argus.review.v1.TeamService/Vote", "argus.review.v1.TeamService/SaveView",
	"argus.review.v1.TeamService/DeleteView", "argus.review.v1.TeamService/MarkRead",
	"argus.review.v1.TeamService/Pulse"}

// TestEveryRouteNeedsItsRight asks every route and every call as each member. Whoever has not got the right it names is
// refused, whatever the body says, and whoever has it is not.
func TestEveryRouteNeedsItsRight(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	team, err := d.Access.Team(t.Context(), scope.DefaultTenant, scope.DefaultNamespace)
	if err != nil {
		t.Fatal(err)
	}
	refused := 0
	for pattern, need := range New(d, Options{}).served {
		if need == access.Anyone {
			continue
		}
		_, known := access.ActionByID(need)
		l.want(known, "%s needs %q, which is no right", pattern, need)
		for _, m := range team {
			if !slices.Contains(m.Actions, need) {
				refused++
				code, out := l.asks(m.Name, pattern)
				l.want(code == http.StatusForbidden, "%s, %s: %d %v", m.Name, pattern, code, out)
			}
		}
	}
	for at, need := range everyCall() {
		for _, m := range team {
			if _, known := access.ActionByID(need); known && !slices.Contains(m.Actions, need) {
				refused++
				l.refusesTricks(m.Name, at)
			}
		}
	}
	l.want(refused > 100, "only %d refusals", refused)
}

// asks sends an empty request to a plain route in the name of a person.
func (l client) asks(who, pattern string) (int, map[string]any) {
	l.t.Helper()
	method, path, _ := strings.Cut(pattern, " ")
	at := strings.NewReplacer("{", "", "}", "", "...", "", "$", "").Replace(path)
	req, err := http.NewRequest(method, l.srv.URL+at, http.NoBody)
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("x-argus-actor", url.PathEscape(who))
	return l.answer(req)
}

// everyCall is the calls of every contract with the right that each needs. A stream is left out.
func everyCall() map[string]string {
	out := map[string]string{}
	protoregistry.GlobalFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		for i := range f.Services().Len() {
			s := f.Services().Get(i)
			for j := range s.Methods().Len() {
				m := s.Methods().Get(j)
				if !m.IsStreamingClient() && !m.IsStreamingServer() {
					at := fmt.Sprintf("/%s/%s", s.FullName(), m.Name())
					out[at] = access.ActionOf(at)
				}
			}
		}
		return true
	})
	return out
}

// TestAReaderChangesNothing looks for routes that change something and need no more than the right to read.
func TestAReaderChangesNothing(t *testing.T) {
	reads := []string{access.WorkspaceRead, access.OntologyRead, access.AskQuery, access.ExportRun}
	for pattern, need := range New(&core.Domains{}, Options{}).served {
		if !strings.HasPrefix(pattern, "GET ") && slices.Contains(reads, need) {
			t.Errorf("%s needs only %s", pattern, need)
		}
	}
	for at, need := range everyCall() {
		at = strings.TrimPrefix(at, "/")
		if slices.Contains(reads, need) && !operations.OnlyReads(at) &&
			!slices.ContainsFunc(openCalls, func(s string) bool { return strings.HasPrefix(at, s) }) {
			t.Errorf("%s needs only %s", at, need)
		}
	}
}

// TestWritesAreTheMembersOwn makes writes that name somebody else, and looks for that name in every record.
func TestWritesAreTheMembersOwn(t *testing.T) {
	l := loaded(t)
	l.team()
	cls, ents := l.aClass(), l.obj("KnowledgeService/ListEntities", nil)["items"].([]any)
	id := func(i int) string { return ents[i].(map[string]any)["id"].(string) }
	docs := l.obj("SourcesService/ListSources", nil)["items"].([]any)
	by := `"reviewer":"Bob"`
	for _, w := range [][3]string{
		{"Ann", "ReviewService/Tag", `{"kind":"entity","id":"` + id(0) + `","review":"REVIEWED",` + by + `}`},
		{"Ann", "ReviewService/TagMany", `{"items":[{"kind":"entity","id":"` + id(1) + `","review":"REVIEWED"}]}`},
		{"Ann", "KnowledgeService/AddEntity", `{"name":"Zeta Corp","class_id":"` + cls + `",` + by + `}`},
		{"Ann", "KnowledgeService/EditEntity", `{"id":"` + id(2) + `","name":"Renamed",` + by + `}`},
		{"Ann", "KnowledgeService/KeepEntitiesApart", `{"a":"` + id(0) + `","b":"` + id(1) + `",` + by + `}`},
		{"Ann", "KnowledgeService/SetEntityValidity", `{"id":"` + id(1) + `","valid_from":"2020-01-01",` + by + `}`},
		{"Stu", "OntologyService/PinElement", `{"target":"` + cls + `",` + by + `}`},
		{"Stu", "KnowledgeService/MergeDuplicateFacts", `{` + by + `}`},
		{"Stu", "KnowledgeService/MergeDuplicateFacts", `{}`},
		{"Ann", "KnowledgeService/RetypeEntities", `{"ids":["` + id(0) + `"],"class_id":"` + cls + `",` + by + `}`},
		{"Stu", "SourcesService/DeleteSource", `{"id":"` + docs[0].(map[string]any)["id"].(string) + `",` + by + `}`},
	} {
		code, out := l.as(w[0], w[1], w[2])
		l.want(code == http.StatusOK, "%v: %d %v", w, code, out)
	}
	names := l.names()
	l.want(!names["Bob"] && !names["reviewer"] && names["Ann"] && names["Stu"], "written by %v", names)
}

// names are the people that the records of every domain name.
func (l client) names() map[string]bool {
	l.t.Helper()
	ctx, out := context.Background(), map[string]bool{}
	log, err := New(l.d, Options{}).vlogOf(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	rows, err := log.all(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	for i, tb := range []*store.Table{knowledge.Oplog, registry.OpLog} {
		got, err := log.stores[i].Rows(ctx, tb, store.Query{})
		if err != nil {
			l.t.Fatal(err)
		}
		rows = append(rows, got...)
	}
	for _, r := range rows {
		data := store.Map(r, "data")
		for _, v := range []any{r["author"], data["by"], data["created_by"], data["author"]} {
			out[basic.String(v)] = true
		}
	}
	return out
}

// TestGateRefusesWhenTheStoreFails asks with a context that ended, as every read of the store then fails.
func TestGateRefusesWhenTheStoreFails(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	token := l.token("Ada")
	_, h := guarded(d)
	ctx, stop := context.WithCancel(context.Background())
	stop()
	for _, sent := range []string{"", token} {
		for method, path := range map[string]string{"reads": "OntologyService/GetDocument",
			"writes": "OntologyService/EditOntology"} {
			r := httptest.NewRequest(http.MethodPost, procedure(path), strings.NewReader("{}")).WithContext(ctx)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("x-argus-actor", "Ada")
			if sent != "" {
				r.Header.Set("Authorization", "Bearer "+sent)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			l.want(w.Code >= http.StatusInternalServerError, "%s with %q: %d", method, sent, w.Code)
		}
	}
}

// upload drops a file.
func (l client) upload(who, query, media string, body io.Reader) (int, map[string]any) {
	l.t.Helper()
	req, err := http.NewRequest("POST", l.srv.URL+"/ui/uploads?"+query, body)
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", media)
	req.Header.Set("x-argus-actor", who)
	return l.answer(req)
}

// TestUploadsStayAsTheyWereSent uploads JSON that looks like the body of a route.
func TestUploadsStayAsTheyWereSent(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	file := `{"title": "a <b>", "n": 12345678901234567890, "reviewer": "Kim", "settings": {"nope": 1}, "id": "x"}`
	code, out := l.upload("Ann", "name=zz.json&modified=2024-02-29", "application/json", strings.NewReader(file))
	l.want(code == 202 && out["size"] == float64(len(file)), "%d %v", code, out)
	for _, day := range []string{"2026-02-30", "2025-02-29", "2026-13-01", "yesterday"} {
		code, out = l.upload("Ann", "name=a.txt&modified="+day, "text/plain", strings.NewReader("words "+day))
		l.want(code == 400 && strings.Contains(basic.String(out["detail"]), "calendar"), "%s: %d %v", day, code, out)
	}
	code, out = l.upload("Ann", "name=a.txt", "text/plain", strings.NewReader("some words"))
	l.want(code == 202, "without a day: %d %v", code, out)
}

// cut is a body that breaks off.
type cut struct{ io.Reader }

// Read reads what there is and then fails.
func (c cut) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// TestBodiesAreBounded sends too much, with and without saying so, and bodies that break off.
func TestBodiesAreBounded(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	big := func(n int) io.Reader { return bytes.NewReader(bytes.Repeat([]byte("a"), n)) }
	send := func(path, settings string, body io.Reader) (int, string) {
		r := httptest.NewRequest("POST", path, body)
		r.Header.Set("Content-Type", "application/json")
		if settings != "" {
			r.Header.Set(rpc.SettingsHeader, settings)
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	one := `{"uploads":{"max_mb":1}}`
	for _, c := range []struct {
		path, settings string
		body           io.Reader
		want           int
	}{
		{procedure("KnowledgeService/AddEntity"), "", big(rpc.MaxMessage + 1), 429},
		{procedure("KnowledgeService/AddEntity"), "", io.MultiReader(big(rpc.MaxMessage + 1)), 429},
		{procedure("KnowledgeService/AddEntity"), one, io.MultiReader(big(rpc.MaxMessage + 1)), 429},
		{procedure("KnowledgeService/AddEntity"), "", io.MultiReader(big(4 * megabyte)), 400},
		{"/ui/uploads?name=a.txt", one, big(megabyte + 1), 413},
		{"/ui/uploads?name=a.txt", one, io.MultiReader(big(megabyte + 1)), 413},
		{"/ui/uploads?name=a.txt", one, io.MultiReader(big(megabyte)), 202},
		{"/ui/uploads?name=b.txt", "", io.MultiReader(big(4 * megabyte)), 202},
		{procedure("IngestService/PutDocument"), "", io.MultiReader(big(rpc.MaxMessage + 1)), 400},
		{"/ui/uploads?name=c.txt", "", cut{strings.NewReader("half a file")}, 400},
	} {
		code, says := send(c.path, c.settings, c.body)
		l.want(code == c.want, "%s %s: %d, want %d: %s", c.path, c.settings, code, c.want, truncate(says))
	}
	_, says := send("/ui/uploads?name=a.txt", one, big(megabyte+1))
	l.want(strings.Contains(says, "a.txt is larger than 1 MB."), "says %s", says)
}

// TestARequestDoesNotRaiseTheLimit sends more than the stored settings take, with settings of its own that would.
func TestARequestDoesNotRaiseTheLimit(t *testing.T) {
	d, srv := serve(t, &settingsv1.Settings{Uploads: &settingsv1.Uploads{MaxMb: proto.Int32(1)}})
	l := client{t: t, d: d, srv: srv}
	for path, c := range map[string]struct{ size, want int }{"/ui/uploads?name=a.txt": {megabyte + 1, 413},
		procedure("IngestService/PutDocument"): {rpc.MaxMessage + 1, 429}} {
		r := httptest.NewRequest("POST", path, io.MultiReader(bytes.NewReader(make([]byte, c.size))))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(rpc.SettingsHeader, `{"uploads":{"max_mb":2048}}`)
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, r)
		l.want(w.Code == c.want, "%s: %d %s", path, w.Code, truncate(w.Body.String()))
	}
}

// TestANameWithAPlus writes as people whose names hold characters that a query and a path escape in different ways.
func TestANameWithAPlus(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team(people.Invented{Name: "A+B 100%", Role: "viewer"}, people.Invented{Name: "C+D", Role: "curator"})
	code, out := l.as("A+B 100%", alertCalls+"Scan", `{"today": "2099-01-01"}`)
	l.want(code == 403, "a viewer moved the clock: %d %v", code, out)
	for i, who := range []string{"C+D", "E+F %2B"} {
		_, me := l.as(who, "TeamService/GetMe", "{}")
		l.want(me["name"] == who && me["member"] == (i == 0), "%s is taken for %v", who, me)
	}
	code, out = l.upload("C%2BD", "name=a.txt", "text/plain", strings.NewReader("some words"))
	l.want(code == 202 && out["by"] == "C+D", "%d %v", code, out)
}

// TestInventedPeopleAreOnlyNames asks who is on the team when everybody on it came with sample data.
func TestInventedPeopleAreOnlyNames(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	_, me := l.as("", "TeamService/GetMe", "{}")
	l.want(len(me["members"].([]any)) == 0 && me["setup"] == true && len(me["samples"].([]any)) == len(staff), "%v", me)
	_, _ = l.as("Ann", "TeamService/Pulse", "{}")
	list := string(l.do(200, "TeamService/ListMembers", nil))
	l.want(!strings.Contains(list, "Ann"), "%s", list)
}

// TestOntologyExportsAreFiles asks for the file name of every ontology export, for the latest and for one version.
func TestOntologyExportsAreFiles(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	v := l.obj("OntologyService/GetDocument", nil)["version"].(string)
	for query, want := range map[string]string{"": "ontology.ttl", "format=shacl": "shapes.ttl",
		"format=linkml": "ontology.linkml.yaml", "format=json&version=" + v: "ontology-" + v + ".json"} {
		res, err := http.Get(srv.URL + "/ontology/export?" + query)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if got := res.Header.Get("Content-Disposition"); got != `attachment; filename="`+want+`"` {
			t.Errorf("%q is saved as %q, %d", query, got, res.StatusCode)
		}
	}
}

// TestNegativeCountsAreRefused asks every list for a page before its first.
func TestNegativeCountsAreRefused(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	for _, call := range []string{"KnowledgeService/ListEntities", "KnowledgeService/ListFacts",
		"SourcesService/ListSources", "TeamService/ListWork", "ReviewService/ListSuggestions"} {
		for _, q := range []string{"offset", "limit"} {
			l.do(400, call, map[string]any{q: -1})
		}
	}
	if got := fmt.Sprint(page([]int{1, 2, 3}, -1, 2)); got != "[1 2]" {
		t.Errorf("a page from -1 is %s", got)
	}
}

// TestNobodyLooksAtTheFuture asks for what will be known tomorrow, which is what is known now.
func TestNobodyLooksAtTheFuture(t *testing.T) {
	for at, want := range map[string]string{"2999-01-01": "", "2999-01-01T00:00:00Z": "", "2020-01-01": "2020-01-01"} {
		p, err := knownPoint("2021-01-01", at)
		if err != nil || p.TxAt != want || p.ValidAt != "2021-01-01" {
			t.Errorf("%s: %+v %v", at, p, err)
		}
	}
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	code, got := l.at("2999-01-01", "HistoryService/GetSnapshot", map[string]any{"kind": "assertions"})
	l.want(code == http.StatusOK && got["tx_at"] == nil, "looked at %d %v", code, got["tx_at"])
	code, _ = l.at("2999-01-01", "KnowledgeService/AddEntity", map[string]any{"name": "x"})
	l.want(code == http.StatusBadRequest, "changed what will be known: %d", code)
}

// Tests of the routes of what belongs to one person: a member who signed in, with a token or with the host, reaches
// their own alerts, watches, preferences and bell, and no tool for agents reaches anybody's.

// ownRoutes are the calls and routes of one person's alerts and bell, with a body each takes. {W} stands for the id
// of a watch, {A} for the id of an alert and {E} for the id of an entity.
var ownRoutes = [][2]string{
	{alertCalls + "ListAlerts", `{}`},
	{alertCalls + "Count", `{}`},
	{alertCalls + "Watching", `{"kind": "entity", "id": "{E}"}`},
	{alertCalls + "ListWatches", `{}`},
	{alertCalls + "GetPrefs", `{}`},
	{alertCalls + "PutPrefs", `{"soon_days": 9}`},
	{alertCalls + "MarkRead", `{}`},
	{alertCalls + "DoneAll", `{}`},
	{alertCalls + "Watch", `{"watch": {"target_kind": "entity", "target_id": "{E}"}}`},
	{alertCalls + "Watch", `{"watch": {"id": "{W}", "kinds": ["expiry"]}}`},
	{alertCalls + "SetState", `{"id": "{A}", "state": "done"}`},
	{alertCalls + "SetState", `{"id": "{A}", "state": "snoozed", "snooze_days": 2}`},
	{alertCalls + "Extend", `{"id": "{A}"}`},
	{alertCalls + "Unwatch", `{"id": "{W}"}`},
	{"TeamService/GetInbox", `{}`},
	{"TeamService/MarkRead", `{}`},
	{"TeamService/Pulse", `{"route": "#/alerts"}`},
}

// signed sends a request with a token, in a name when there is one.
func (l client) signed(token, name, call, body string) (int, map[string]any) {
	l.t.Helper()
	req, err := http.NewRequest(http.MethodPost, l.srv.URL+procedure(call), strings.NewReader(body))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if name != "" {
		req.Header.Set(actorHeader, url.PathEscape(name))
	}
	return l.answer(req)
}

// refusesOthers asks every route of ownRoutes in the name of Vera, with the token of somebody else, and checks that
// what she has stays as it is.
func (l client) refusesOthers(token, entity, watch string) {
	l.t.Helper()
	fill := strings.NewReplacer("{E}", entity, "{W}", watch, "{A}", "alr_0000000000000000")
	for _, name := range []string{"Vera", " vera ", "Nobody"} {
		for _, r := range ownRoutes {
			code, out := l.signed(token, name, r[0], fill.Replace(r[1]))
			l.want(code == http.StatusForbidden, "%s as %q: %d %v", r[0], name, code, out)
		}
	}
	a := l.d.Alerts
	ws, err := a.MyWatches(context.Background(), "Vera")
	l.want(err == nil && len(ws) == 1 && len(store.Strings(ws[0], "kinds")) == 0, "Vera's watches: %v %v", ws, err)
	p, err := a.GetPrefs(context.Background(), "Vera")
	l.want(err == nil && p.SoonDays != 9, "Vera's preferences: %v %v", p, err)
}

// reachesOwn watches, lists, reads and changes as Ann, however the request writes her name.
func (l client) reachesOwn(token, entity string) {
	l.t.Helper()
	for _, name := range []string{"", "Ann", " ann "} {
		code, w := l.signed(token, name, alertCalls+"Watch",
			`{"watch": {"target_kind": "entity", "target_id": "`+entity+`"}}`)
		l.want(code == http.StatusOK && w["member"] == "Ann", "watch as %q: %d %v", name, code, w)
		for _, r := range ownRoutes {
			if strings.Contains(r[1], "{A}") {
				continue
			}
			fill := strings.NewReplacer("{E}", entity, "{W}", basic.String(w["id"]))
			code, out := l.signed(token, name, r[0], fill.Replace(r[1]))
			l.want(code/100 == 2, "%s as %q: %d %v", r[0], name, code, out)
		}
	}
}

// crew is a graph and a team where Vera watches an entity: the token of each member, the entity and her watch.
func (l client) crew() (map[string]string, string, string) {
	l.t.Helper()
	l.team()
	tokens := map[string]string{}
	for _, m := range staff {
		tokens[m.Name] = l.token(m.Name)
	}
	items := l.obj("KnowledgeService/ListEntities", nil)["items"].([]any)
	entity := basic.String(items[0].(map[string]any)["id"])
	w, err := l.d.Alerts.Watch(l.t.Context(), "Vera", alerts.WatchIn{Kind: "entity", ID: entity})
	if err != nil {
		l.t.Fatal(err)
	}
	return tokens, entity, store.Str(w, "id")
}

// TestAMemberReachesTheirOwnAlerts signs in with access tokens, and as whoever runs the program, who names whom they
// act for.
func TestAMemberReachesTheirOwnAlerts(t *testing.T) {
	l := loaded(t)
	tokens, entity, watch := l.crew()
	l.refusesOthers(tokens["Ann"], entity, watch)
	l.refusesOthers(tokens["Ada"], entity, watch)
	l.reachesOwn(tokens["Ann"], entity)
	_, out := l.signed(secret, "Vera", alertCalls+"ListAlerts", "{}")
	l.want(out["watches"] == 1.0, "the API token reads for Vera: %v", out)
}

// TestNobodyGetsInWithoutAToken asks where whoever runs the program has a token, too. It names every call of the
// contracts but those that others serve to Argus, so one that nobody serves is found here.
func TestNobodyGetsInWithoutAToken(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	d.Access.Operator = func(h http.Header) bool { return h.Get("Authorization") == "Bearer "+secret }
	for pattern, need := range New(d, Options{}).served {
		code, out := l.asks("Ada", pattern)
		l.want((code == http.StatusUnauthorized) == (need != access.Anyone), "%s: %d %v", pattern, code, out)
	}
	for at := range everyCall() {
		if strings.Contains(at, ".ProviderService/") {
			continue
		}
		code, out := l.as("Ada", at, "{}")
		l.want(code == http.StatusUnauthorized, "%s: %d %v", at, code, out)
		code, _ = l.signed("argus_0000_wrong", "", at, "{}")
		l.want(code == http.StatusUnauthorized, "%s with a wrong token: %d", at, code)
	}
	code, _ := l.asks("", "GET /")
	l.want(code != http.StatusUnauthorized, "the page itself: %d", code)
}

// TestAPersonOfAnotherWorkspace asks for the alerts of a member who has the same name, with a token of this workspace.
func TestAPersonOfAnotherWorkspace(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	req, err := http.NewRequest("POST", srv.URL+alertCalls+"ListAlerts", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+l.token("Vera"))
	req.Header.Set(people.WebTenantHeader, "other")
	code, out := l.answer(req)
	l.want(code == http.StatusForbidden, "%d %v", code, out)
}

// TestNamesThatDifferByADot signs in two people whose names are one in lower case, and adds a third who would be found
// under the name of the first.
func TestNamesThatDifferByADot(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team(people.Invented{Name: "Ilker", Role: "curator"}, people.Invented{Name: "\u0130lker", Role: "curator"},
		people.Invented{Name: " ILKER ", Role: "admin"})
	tokens := map[string]string{"Ilker": l.token("Ilker"), "\u0130lker": l.token("\u0130lker")}
	days := map[string]float64{"Ilker": 11, "\u0130lker": 12}
	for name, n := range days {
		code, out := l.signed(tokens[name], name, alertCalls+"PutPrefs", fmt.Sprintf(`{"soon_days": %v}`, n))
		l.want(code == http.StatusOK, "%s: %d %v", name, code, out)
	}
	for name, n := range days {
		_, out := l.signed(tokens[name], "", alertCalls+"GetPrefs", "{}")
		l.want(out["soon_days"] == n, "%s has the preferences %v", name, out)
		_, me := l.signed(tokens[name], "", "TeamService/GetMe", "{}")
		l.want(me["name"] == name, "%s is taken for %v", name, me["name"])
	}
}

// TestNobodySignsInOnOneMachine reads and changes as whoever the request names, as people choose who they are.
func TestNobodySignsInOnOneMachine(t *testing.T) {
	l := loaded(t)
	_, entity, watch := l.crew()
	code, out := l.as("vera", alertCalls+"ListAlerts", "{}")
	l.want(code == http.StatusOK && out["watches"] == 1.0, "Vera: %d %v", code, out)
	code, out = l.as("Vera", alertCalls+"Unwatch", `{"id": "`+watch+`"}`)
	l.want(code == http.StatusOK, "Vera stops watching: %d %v", code, out)
	code, out = l.as("Ann", alertCalls+"Watch", `{"watch": {"target_kind": "entity", "target_id": "`+entity+`"}}`)
	l.want(code == http.StatusOK && out["member"] == "Ann", "Ann watches: %d %v", code, out)
}

// TestNoToolReachesAlerts looks for a tool for agents about alerts or for one that takes the name of a member, since a
// tool has no rule for whose alerts it reaches.
func TestNoToolReachesAlerts(t *testing.T) {
	d, _ := serve(t)
	tools := d.Tools()
	if len(tools) == 0 {
		t.Fatal("no tools")
	}
	for _, x := range tools {
		text := strings.ToLower(fmt.Sprintf("%s %s", x.Name, x.InputSchema))
		for _, word := range []string{"alert", "watch", "member", "notification", "inbox"} {
			if strings.Contains(text, word) {
				t.Errorf("the tool %s says %s: it must keep to the alerts of who calls", x.Name, word)
			}
		}
	}
}

// TestOnlyAScreenIsAPlaceToBe refuses a pulse from anywhere but a screen of the workbench: the others see it as a link.
func TestOnlyAScreenIsAPlaceToBe(t *testing.T) {
	l, _ := seats(t)
	l.team()
	for route, want := range map[string]int{"#/facts": 200, "": 200, "javascript:alert(1)": 400,
		" javascript:alert(1)//#/facts": 400, "https://example.org/#/facts": 400, "//example.org": 400} {
		code, out := l.as("Vera", "TeamService/Pulse", fmt.Sprintf(`{"route": %q}`, route))
		l.want(code == want, "a pulse from %q: %d %v", route, code, out)
	}
	_, out := l.as("Ann", "TeamService/Pulse", `{"route": "#/facts"}`)
	for _, p := range out["here"].([]any) {
		route := basic.String(p.(map[string]any)["route"])
		l.want(route == "" || strings.HasPrefix(route, "#/"), "Vera is shown at %q", route)
	}
}

// Tests of who may change settings for one request.

// override asks for the effective settings with some of its own, in the header.
func (l client) override(token, own string) int {
	l.t.Helper()
	req, err := http.NewRequest("POST", l.srv.URL+settings+"Effective", strings.NewReader("{}"))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(rpc.SettingsHeader, own)
	code, _ := l.answer(req)
	return code
}

// overrides are settings for one request, and whether they need the right to manage settings.
var overrides = map[string]bool{
	`{"search":{"limit":5}}`:                             false,
	`{"ask":{"recipe":"ask"}}`:                           false,
	`{"llm":{"off":true}}`:                               false,
	`{"uploads":{"max_mb":1}}`:                           false,
	`{"llm":{"off":false}}`:                              true,
	`{"llm":{"budget_usd":100000}}`:                      true,
	`{"llm":{"off":true,"budget_usd":100000}}`:           true,
	`{"guidance":{"answers":{"text":"Be brief."}}}`:      false,
	`{"guidance":{"about":{"text":"We sell boats."}}}`:   true,
	`{"review":{"mode":"incremental"}}`:                  true,
	`{"ask":{"writer":"model"}}`:                         true,
	`{"search":{"limit":5},"extraction":{"readings":3}}`: true,
}

// TestWhoMayOverrideSettings asks as somebody who manages the settings and as somebody who does not.
func TestWhoMayOverrideSettings(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team()
	reader, manager := l.token("Vera"), l.token("Stu")
	for own, needs := range overrides {
		want := http.StatusOK
		if needs {
			want = http.StatusForbidden
		}
		l.want(l.override(reader, own) == want, "a viewer sends %s, want %d", own, want)
		l.want(l.override(manager, own) == http.StatusOK, "a steward sends %s", own)
	}
}

// onOffer is a gateway that offers one model besides the standard one.
type onOffer struct{}

// Serves says yes to every step.
func (onOffer) Serves(context.Context, string) bool { return true }

// Choices are not asked for here.
func (onOffer) Choices(context.Context, string) []*gatewayv1.ModelChoice { return nil }

// Offers knows the model medium.
func (onOffer) Offers(_ context.Context, _ string, spec *commonv1.ModelSpec) bool {
	return spec.GetModel() == "medium"
}

// TestWhoMayChooseAModel names a model in the header and in the message of a call.
func TestWhoMayChooseAModel(t *testing.T) {
	l, _ := seats(t)
	l.team()
	kset.InstallLLM(onOffer{})
	t.Cleanup(func() { kset.InstallLLM(nil) })
	for model, want := range map[string]int{"medium": http.StatusOK, "other": http.StatusForbidden} {
		models := fmt.Sprintf(`{"steps":{"answer":{"model":%q}}}`, model)
		got := l.override(l.token("Vera"), `{"llm":{"models":`+models+`}}`)
		l.want(got == want, "a viewer sends %s in the header: %d", model, got)
		asks := `{"question":"Who is on the Summit plan?","mode":"rules","models":` + models + `}`
		code, out := l.as("Vera", "AskService/Ask", asks)
		l.want(code == want, "a viewer sends %s in the message: %d %v", model, code, out)
		code, out = l.as("Stu", "AskService/Ask", asks)
		l.want(code == http.StatusOK, "a steward sends %s: %d %v", model, code, out)
	}
	got := l.override(l.token("Vera"), `{"llm":{"models":{"steps":{"answer":{"model":"medium","effort":"high"}}}}}`)
	l.want(got == http.StatusForbidden, "a viewer sets the effort: %d", got)
}

// The lab API routes that no browser suite covers, over the four calls the first version's tests used (test_api.py,
// test_search.py, test_bitemporal.py, test_align.py).

// calls are the transcripts of the first version's tests.
var calls = map[string]string{
	"call-1": "Agent: Thanks for calling. Dana: Hi, this is Dana Reyes from Acme Corp. Agent: The account Acme " +
		"Corp subscribes to the Summit plan. Dana: We rely on the feature Bulk Export. Agent: Acme Corp has 120 seats.",
	"call-2": "Agent: Hello. Omar: The account Borealis Ltd subscribes to the Launch plan. Agent: Borealis Ltd " +
		"relies on the feature Audit Log. Omar: Borealis Ltd has 40 seats.",
	"call-3": "Agent: Hi. Lea: The account Cobalt Inc subscribes to the Summit plan. Agent: Cobalt Inc relies on " +
		"the feature Bulk Export. Lea: Cobalt Inc has 300 seats.",
	"call-4": "Agent: Hi. Ravi: The account Dune GmbH subscribes to the Apex plan. Agent: Dune GmbH relies on the " +
		"feature Audit Log. Ravi: Dune GmbH has 75 seats.",
}

// client is the served API under test.
type client struct {
	t   *testing.T
	d   *core.Domains
	srv *httptest.Server
}

// do makes a call, checks its status and returns the body.
func (l client) do(want int, call string, body any) []byte {
	l.t.Helper()
	code, _, raw := send(l.t, l.srv.URL, step{Call: call, JSON: body}, nil)
	if code != want {
		l.t.Fatalf("%s %v: status %d, want %d: %s", call, truncate(fmt.Sprint(body)), code, want, truncate(string(raw)))
	}
	return raw
}

// file reads what is no call.
func (l client) file(path string) string {
	l.t.Helper()
	code, _, raw := send(l.t, l.srv.URL, step{Path: path}, nil)
	l.want(code == http.StatusOK, "%s: status %d", path, code)
	return string(raw)
}

// obj reads an object.
func (l client) obj(call string, body any) map[string]any {
	l.t.Helper()
	var out map[string]any
	if err := json.Unmarshal(l.do(200, call, body), &out); err != nil {
		l.t.Fatal(err)
	}
	return out
}

// items reads the rows of a list or of a page.
func (l client) items(call string, body any) []map[string]any {
	l.t.Helper()
	var out struct{ Items []map[string]any }
	if err := json.Unmarshal(l.do(200, call, body), &out); err != nil {
		l.t.Fatal(err)
	}
	return out.Items
}

// hits is a search's results.
func (l client) hits(query map[string]any) []map[string]any {
	l.t.Helper()
	var out []map[string]any
	for _, r := range l.obj(finding+"Search", query)["results"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

// want fails the test when a condition does not hold.
func (l client) want(ok bool, format string, args ...any) {
	l.t.Helper()
	if !ok {
		l.t.Errorf(format, args...)
	}
}

// loaded serves an API whose agents have read the four calls.
func loaded(t *testing.T) client {
	t.Helper()
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.read()
	return l
}

// read has the agents read the four calls.
func (l client) read() {
	l.t.Helper()
	for _, ref := range []string{"call-1", "call-2", "call-3", "call-4"} {
		text := strings.ReplaceAll(strings.ReplaceAll(calls[ref], ". ", ".\n"), "Agent:", "\nAgent:")
		l.do(200, "IngestService/PutDocument",
			map[string]any{"format": "transcript_text", "content": text, "ref": ref,
				"meta": map[string]any{"date": "2026-05-01"}})
	}
	for _, kind := range []string{"StartDiscovery", "StartPopulation"} {
		l.do(200, "ExtractionService/"+kind, nil)
	}
}

// TestSearchRoutes is test_hybrid_search_runs_in_process_on_the_embedded_store.
func TestSearchRoutes(t *testing.T) {
	l := loaded(t)
	st := l.obj(finding+"Status", map[string]any{})
	l.want(st["documents"].(map[string]any)["entities"].(float64) > 0, "status %v", st)
	acme := l.hits(map[string]any{"query": "acme", "trace": true, "kinds": []string{"entity"}})[0]
	l.want(strings.HasPrefix(strings.ToLower(acme["label"].(string)), "acme") && acme["ranks"] != nil, "acme %v", acme)
	id := acme["id"].(string)
	facts := l.hits(map[string]any{"query": "acme", "kinds": []string{"fact"}, "entity_id": id})
	l.want(len(facts) > 0, "no facts of acme")
	for _, f := range facts {
		l.want((f["subject_id"] == id || f["object_id"] == id) && f["tx_from"] != nil, "fact %v", f)
	}
	for _, q := range []map[string]any{{"query": "acm", "mode": "lexical"}, {"query": "Akme Corp", "mode": "vector"}} {
		q["kinds"] = []string{"entities"}
		h := l.hits(q)
		l.want(len(h) > 0 && h[0]["id"] == id, "%v found %v", q, h)
	}
	passage := l.hits(map[string]any{"query": "summit plan", "kinds": []string{"passage"}})[0]
	l.want(passage["kind"] == "passage", "passages")
	l.want(l.hits(map[string]any{"query": "account", "kinds": []string{"term"}})[0]["label"] == "account", "schema")
	rejected := map[string]any{"query": "acme", "review": []string{"REJECTED"}, "kinds": []string{"fact"}}
	l.want(len(l.hits(rejected)) == 0, "rejected")
	small := l.obj(finding+"Search", map[string]any{"query": "acme", "budget_tokens": 12, "limit": 50})
	l.want(len(small["results"].([]any)) >= 1 && small["budget_tokens"] == 12.0, "budget %v", small)
	for _, bad := range []map[string]any{{"kinds": []string{"nope"}}, {"valid_at": "soon"}, {"tx_from": "2026-01-01"}} {
		bad["query"] = "acme"
		l.do(400, finding+"Search", bad)
	}
	for _, s := range l.obj(finding+"Similar", map[string]any{"entity_id": id})["results"].([]any) {
		l.want(s.(map[string]any)["id"] != id, "similar to itself")
	}
	l.do(404, finding+"Similar", map[string]any{"entity_id": "ent_nope"})
	built := l.obj(finding+"Reindex", map[string]any{"kinds": []string{"entity"}})["documents"]
	l.want(built.(map[string]any)["entities"].(float64) > 0, "reindex %v", built)
}

// TestHistoryRoutes covers the snapshot statement and the RDF export of the version log.
func TestHistoryRoutes(t *testing.T) {
	l := loaded(t)
	q := l.obj("HistoryService/ExplainSnapshot", nil)
	sql := q["query"].(string)
	l.want(strings.Contains(sql, "versions") && strings.Contains(sql, "tx_to") &&
		strings.Contains(sql, "'2026-05-01'") && !strings.Contains(sql, "$"), "query %s", sql)
	l.want(q["example_version"].(map[string]any)["tx_from"] != nil, "example %v", q["example_version"])
	l.do(400, "HistoryService/ExplainSnapshot", map[string]any{"tx_at": "soon"})
	ttl := l.file("/temporal/export")
	for _, s := range []string{"bt:txFrom", "bt:ElementVersion", "bt:validFrom", "bt:FactVersion", "rdf:predicate",
		"prov:wasAttributedTo"} {
		l.want(strings.Contains(ttl, s), "the export has no %s", s)
	}
	l.want(strings.Count(ttl, "rev:status rev:") > 5, "current fact versions carry their review state")
}

// TestCorrectionRoutes covers retyping, merging, rules and the calibrator.
func TestCorrectionRoutes(t *testing.T) {
	l := loaded(t)
	acme := l.items("KnowledgeService/ListEntities", map[string]any{"q": "Acme"})[0]
	cobalt := l.items("KnowledgeService/ListEntities", map[string]any{"q": "Cobalt"})[0]
	cls := acme["class_id"].(string)
	ids := []any{acme["id"]}
	l.do(200, "KnowledgeService/RetypeEntities", map[string]any{"ids": ids, "class_id": cls})
	l.do(404, "KnowledgeService/RetypeEntities", map[string]any{"ids": ids, "class_id": "cls_nope"})
	m := l.obj("KnowledgeService/MergeEntities",
		map[string]any{"sources": []any{cobalt["id"]}, "target": acme["id"], "reviewer": "dana"})
	l.want(m["into"] == acme["id"], "merge %v", m)
	l.want(len(l.items("ReviewService/ListRules", nil)) > 0, "the merged name is linked")
	rule := map[string]any{"kind": "forbid_type", "payload": map[string]any{"label": "thing"}, "reviewer": "dana"}
	one, two := l.do(200, "ReviewService/AddRule", rule), l.do(200, "ReviewService/AddRule", rule)
	l.want(string(one) == string(two), "the same rule twice is one rule")
	cal := l.obj("ReviewService/Calibrate", nil)
	l.want(cal["fitted"] == false && cal["weights"] == nil, "too few verdicts to fit: %v", cal)
}

// TestServiceRoutes covers documents, the queue rows, the metrics and the log.
func TestServiceRoutes(t *testing.T) {
	l := loaded(t)
	docs := l.items("SourcesService/ListSources", nil)
	l.want(len(docs) == 4 && docs[0]["source_ref"] == "call-4", "documents %v", docs)
	for _, it := range l.items("ReviewService/ListItems", nil) {
		l.want(it["status"] == "open" && it["kind"] != nil, "item %v", it)
	}
	m := l.obj("WorkbenchService/GetMetrics", nil)
	l.want(m["counts"].(map[string]any)["entities"].(float64) >= 8 && m["usage"].(map[string]any)["calls"] == 0.0 &&
		m["schema_review"].(map[string]any)["wec_per_10_ops"] == nil, "metrics %v", m)
	log := l.items("WorkbenchService/ListLog", map[string]any{"limit": 5000})
	layers := map[any]bool{}
	for i, r := range log {
		layers[r["layer"]] = true
		l.want(r["seq"] == float64(i+1), "seq %v at %d", r["seq"], i)
	}
	l.want(layers["tbox"] && layers["abox"], "both layers are in the log: %v", layers)
	next := l.items("WorkbenchService/ListLog", map[string]any{"after": 3, "limit": 2})
	l.want(len(next) == 2 && next[0]["seq"] == 4.0, "after 3: %v", next)
}

// TestSyncSource reads a folder that the operator opened, says which file failed, and refuses everything else.
func TestSyncSource(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"plans.md": "# Plans\n\nSummit is a plan.\n", "broken.pdf": "nope"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d, err := core.Open(t.Context(), core.Options{URL: dbtest.Database(t),
		Config: config.Config{SyncFolders: []string{dir}}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_, h := guarded(d)
	srv := httptest.NewServer(h)
	defer srv.Close()
	l := client{t: t, d: d, srv: srv}
	got := l.obj("SourcesService/SyncSources", map[string]any{"path": dir})
	l.want(len(got["documents"].([]any)) == 1 && len(got["failed"].([]any)) == 1, "sync %v", got)
	inside := map[string]any{"kind": "confluence", "base_url": srv.URL, "email": "dana@example.com", "api_token": "x",
		"space_id": "1"}
	for _, bad := range []map[string]any{{"path": t.TempDir()}, {"path": "/"}, {"path": filepath.Join(dir, "missing")},
		{"kind": "confluence"}, inside} {
		l.do(400, "SourcesService/SyncSources", bad)
	}
}

// Test that every agent tool says which right it needs.

// TestEveryToolNeedsARight fails when a tool is added and nobody says which right it needs.
func TestEveryToolNeedsARight(t *testing.T) {
	d, _ := serve(t)
	all := append(d.Tools(), operations.New().Tools()...)
	for _, x := range all {
		if _, ok := access.ActionByID(x.Action); !ok {
			t.Errorf("%s needs %q, which is no right", x.Name, x.Action)
		}
	}
	if len(all) != 29 {
		t.Errorf("%d tools were looked at", len(all))
	}
}

// The whole product without a language model: with settings that ask for one everywhere and none set up, and with one
// set up that nobody may call.

// forbidden is a model nobody may call. It counts who does.
type forbidden struct{ calls atomic.Int32 }

// Info names it.
func (*forbidden) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "forbidden"} }

// Generate counts the call.
func (f *forbidden) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	f.calls.Add(1)
	return &gatewayv1.GenerateResponse{}, nil
}

// Decide counts the call.
func (f *forbidden) Decide(context.Context, *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	f.calls.Add(1)
	return &gatewayv1.DecideResponse{}, nil
}

// Embed counts the call.
func (f *forbidden) Embed(context.Context, *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	f.calls.Add(1)
	return &gatewayv1.EmbedResponse{}, nil
}

// wantModels are settings that name a model wherever they can, with every model step off or not.
func wantModels(off bool) *settingsv1.Settings {
	llm, model := proto.String("llm"), proto.String("model")
	return &settingsv1.Settings{Llm: &settingsv1.LLM{Off: &off}, Extraction: &settingsv1.Extraction{Backend: llm},
		Knowledge: &settingsv1.Knowledge{Contradiction: model, Summaries: model},
		Search:    &settingsv1.Search{Embedder: llm, Reranker: model}, Align: &settingsv1.Align{Embedder: llm},
		Algorithms: map[string]*settingsv1.Algorithm{"taxonomy_build": {Name: model}, "taxonomy_names": {Name: model},
			"taxonomy_filing": {Name: model}, "taxonomy_upkeep": {Name: model}}}
}

// askForModels makes every setting that can name a model do so, and returns an API with the
// given provider, nil for none.
func askForModels(t *testing.T, only *forbidden, off bool) client {
	t.Helper()
	ctx := context.Background()
	o := core.Options{URL: dbtest.Database(t), Config: config.Config{
		Settings: config.Settings{Settings: wantModels(off)}}}
	if only != nil {
		dom, err := llmgateway.Build(ctx, llmgateway.Options{})
		if err != nil {
			t.Fatal(err)
		}
		dom.Gateway.Register(only)
		o.LLM = dom
	}
	d, err := core.Open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	_, h := guarded(d)
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.Close()
		d.Close()
	})
	return client{t: t, d: d, srv: srv}
}

// TestEverythingWorksWithoutAModel reads documents, searches, asks, corrects, tests and exports.
func TestEverythingWorksWithoutAModel(t *testing.T) {
	for name, only := range map[string]*forbidden{"none is set up": nil, "models are off": {}} {
		t.Run(name, func(t *testing.T) {
			l := askForModels(t, only, only != nil)
			l.read()
			l.want(strings.Contains(l.file("/health"), `"backend":"heuristic"`), "the rules do not read")
			l.findsAndAnswers()
			l.keepsUp()
			if only != nil && only.calls.Load() != 0 {
				t.Errorf("the model was called %d times", only.calls.Load())
			}
		})
	}
}

// findsAndAnswers searches with the reranker that needs no model, asks for a wording by a model and gets one by rules,
// and grades an answer.
func (l client) findsAndAnswers() {
	l.t.Helper()
	found := l.hits(map[string]any{"query": "Acme Corp subscribes to",
		"kinds": []string{"fact", "passage"}})
	l.want(len(found) > 0, "nothing found")
	for _, r := range found {
		how, _ := r["explain"].(map[string]any)
		l.want(how["reranker"] == "words", "ranked by %v", how["reranker"])
	}
	st := l.obj(finding+"Status", map[string]any{})
	l.want(strings.HasPrefix(st["embedder"].(string), "hash"), "embedder %v", st["embedder"])
	question := "Which plan does Acme Corp subscribe to?"
	a := l.obj(asking+"Ask", map[string]any{"question": question, "mode": "model"})
	l.want(a["status"] == "answered" && a["writer"] == "rules" && len(a["citations"].([]any)) > 0 &&
		strings.Contains(a["answer"].(string), "Summit"), "answer %v", a)
	a = l.obj(asking+"Ask", map[string]any{"question": question, "mode": "reflect",
		"limits": map[string]any{"facts": 1}, "include": map[string]any{"passages": false, "min_confidence": 0.1},
		"ranking": map[string]any{"reranker": "none"}})
	kinds := map[any]int{}
	for _, c := range a["citations"].([]any) {
		kinds[c.(map[string]any)["kind"]]++
	}
	l.want(a["writer"] == "rules" && kinds["fact"] == 1 && kinds["summary"] == 1 && kinds["passage"] == 0,
		"reflect without a model %v", a)
	for _, bad := range []string{`"mode":"x"`, `"include":{"x":true}`, `"ranking":{"recipe":"x"}`,
		`"limits":{"rounds":99}`, `"today":"x"`} {
		code, _ := l.as("", asking+"Ask", `{"question":"who",`+bad+`}`)
		l.want(code == 400, "%s: %d", bad, code)
	}
	w := l.obj(asking+"Suggest", map[string]any{})["writer"].(map[string]any)
	l.want(w["available"] == false && w["why"] != "", "writer %v", w)
	rs := l.tested(nil, &pb.Question{Text: "Which plan does Acme Corp subscribe to?", Checks: &pb.Checks{
		Facts: []*pb.Fact{{Subject: "Acme Corp", Property: "subscribes to", Value: "Summit"}}}})
	l.want(rs[0].Done && rs[0].Verdict == pb.Verdict_VERDICT_RIGHT, "answer test %v", rs[0])
}

// keepsUp corrects a name, runs the upkeep of the graph, and reads what the other screens and the exports show.
func (l client) keepsUp() {
	l.t.Helper()
	acme := l.hits(map[string]any{"query": "Acme Corp", "kinds": []string{"entity"}})[0]["id"].(string)
	l.obj("KnowledgeService/EditEntity", map[string]any{"id": acme, "name": "Acme Corporation", "effective": "now"})
	l.obj("KnowledgeService/RunPasses", nil)
	sum := string(l.do(200, "KnowledgeService/GetSummary", map[string]any{"id": acme}))
	l.want(strings.Contains(sum, "Summit"), "summary %s", sum)
	for _, call := range []string{"WorkbenchService/GetOverview", "TeamService/ListWork", "ReviewService/GetLearning",
		"OntologyService/GetGraph", "ReviewService/ListRules", "TeamService/GetQuality",
		"OntologyService/CheckOntology"} {
		l.want(len(l.obj(call, nil)) > 0, "%s is empty", call)
	}
	l.want(l.file("/ontology/export") != "" && l.file("/temporal/export") != "", "an export is empty")
	l.sortsAway()
}

// sortsAway drafts a taxonomy where the settings ask for a model in every step, and asks for changes that only a model
// can find.
func (l client) sortsAway() {
	l.t.Helper()
	l.letters("refund", 0, 12)
	l.letters("parcel", 0, 12)
	tax := &sorting.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Reasons"}`, tax)
	tax = l.taxonomy(tax.Id)
	l.want(tax.Filed >= 24 && tax.SubjectCount >= 2, "taxonomy without a model %v", tax)
	for _, kind := range []string{"KIND_CHECK", "KIND_NAMES", "KIND_REQUEST"} {
		code := l.sorts("AskForChanges", fmt.Sprintf(`{"taxonomyId":%q,"kind":%q,"request":"Split it"}`, tax.Id, kind),
			&sorting.ListSuggestionsResponse{})
		l.want(code == http.StatusBadRequest || code == http.StatusPreconditionFailed, "%s: %d", kind, code)
	}
}

// A test that the reads of a screen ask the database as often for many facts as for a few.

// counting is a database that counts its selects.
type counting struct {
	db.DB
	n *atomic.Int64
}

// countingTx is a transaction of it.
type countingTx struct {
	db.Tx
	n *atomic.Int64
}

// InTx runs a transaction that counts.
func (c counting) InTx(ctx context.Context, s scope.Scope, fn func(context.Context, db.Tx) error) error {
	return c.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, countingTx{tx, c.n}) })
}

// Select counts one more.
func (c countingTx) Select(ctx context.Context, t *db.Table, q db.Query) ([]db.Row, error) {
	c.n.Add(1)
	return c.Tx.Select(ctx, t, q)
}

// TestSelectsDoNotGrowWithTheFacts reads an entity with 5 facts and one with 40, in every way there is.
func TestSelectsDoNotGrowWithTheFacts(t *testing.T) {
	var selects atomic.Int64
	layered(t, func(d db.DB) db.DB { return counting{d, &selects} })
	took := map[string][]int64{}
	for _, n := range []int{5, 40} {
		l, id := seats(t)
		l.ops(map[string]any{"op": "add_property", "id": "prp_tag", "label": "tagged", "domain": "cls_account",
			"range": "string", "kind": "data", "cardinality": "many"})
		for i := range n {
			l.do(200, "KnowledgeService/AddFact",
				map[string]any{"subject_id": id, "property_id": "prp_tag", "value": fmt.Sprint("v", i)})
		}
		for _, p := range []string{"HistoryService/GetTimeline", "KnowledgeService/GetEntity",
			"KnowledgeService/ListFacts"} {
			was := selects.Load()
			l.do(200, p, map[string]any{map[bool]string{true: "entity_id",
				false: "id"}[p != "KnowledgeService/GetEntity"]: id})
			took[p] = append(took[p], selects.Load()-was)
		}
	}
	for p, n := range took {
		if n[1] > n[0]+5 {
			t.Errorf("%s takes %d selects with 5 facts and %d with 40", p, n[0], n[1])
		}
	}
}

// TestRowsComeInPages reads facts and entities a page at a time, however many are asked for.
func TestRowsComeInPages(t *testing.T) {
	l, id := seats(t)
	for i := range 3 {
		l.state(200, id, fmt.Sprint(i), fmt.Sprintf("202%d-01-01", i), "")
		l.entity(fmt.Sprint("More ", i))
	}
	for path, all := range map[string]int{"KnowledgeService/ListFacts": 3, "KnowledgeService/ListEntities": 4} {
		ask := map[string]any{"limit": 1}
		if all == 3 {
			ask["state"] = "all"
		}
		seen := map[string]bool{}
		for offset := range all {
			ask["offset"] = offset
			rows := l.items(path, ask)
			l.want(len(rows) == 1, "%s answers %d rows at %d", path, len(rows), offset)
			seen[rows[0]["id"].(string)] = true
		}
		l.want(len(seen) == all, "%s shows %d of %d", path, len(seen), all)
		ask["offset"], ask["limit"] = 0, 100000
		n := len(l.items(path, ask))
		l.want(n == all, "%s answers %d of %d", path, n, all)
	}
}

// Tests that taking something back never leaves facts or entities without what they are about, and that the reasoner
// builds only on what is stated.

// kept makes a change as the workbench does, and returns the body of the answer and what undoes the change.
func (l client) kept(call string, body any) ([]byte, string) {
	l.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(l.t.Context(), "POST", l.srv.URL+procedure(call), bytes.NewReader(b))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(undoHeader, "1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	change := res.Header.Get(undoHeader)
	l.want(err == nil && res.StatusCode < 300 && change != "", "%s answered %d: %s", call, res.StatusCode, raw)
	return raw, change
}

// TestUndoneAdditionsThatAreInUseStay undoes an entity with a fact stated since, and a class with an entity filed
// since.
func TestUndoneAdditionsThatAreInUseStay(t *testing.T) {
	l, _ := seats(t)
	raw, change := l.kept("KnowledgeService/AddEntity", map[string]any{"name": "Borealis", "class_id": "cls_account"})
	id := idRe.FindString(string(raw))
	l.state(200, id, "10", "2026-01-01", "")
	was := l.line(id)
	l.do(http.StatusBadRequest, "ReviewService/UndoAgentChange", map[string]any{"id": change})
	l.want(l.line(id) == was, "after the refusal: %s", l.line(id))
	l.do(http.StatusOK, "ReviewService/UndoAgentChange", map[string]any{"id": change, "force": true})

	_, change = l.kept("OntologyService/EditOntology",
		map[string]any{"ops": []any{map[string]any{"op": "add_class", "id": "cls_x",
			"label": "site"}}})
	one := idRe.FindString(string(l.do(200, "KnowledgeService/AddEntity",
		map[string]any{"name": "One", "class_id": "cls_x"})))
	l.do(http.StatusBadRequest, "ReviewService/UndoAgentChange", map[string]any{"id": change})
	l.want(l.wb().o.Classes["cls_x"] != nil, "the class is gone")
	l.do(200, "KnowledgeService/RetypeEntities", map[string]any{"ids": []any{one}, "class_id": "cls_account"})
	l.do(http.StatusOK, "ReviewService/UndoAgentChange", map[string]any{"id": change})
	l.want(l.wb().o.Classes["cls_x"] == nil, "the class stayed")
}

// TestRevertedAdditionsThatAreInUseStay does the same with the change set of a class.
func TestRevertedAdditionsThatAreInUseStay(t *testing.T) {
	l, _ := seats(t)
	out := l.ops(map[string]any{"op": "add_class", "id": "cls_x", "label": "site"})
	l.do(200, "KnowledgeService/AddEntity", map[string]any{"name": "One", "class_id": "cls_x"})
	id := store.Str(out, "changeset_id")
	l.do(http.StatusBadRequest, "OntologyService/RevertChange", map[string]any{"id": id})
	l.want(l.wb().o.Classes["cls_x"] != nil, "the class is gone")
	back := l.obj("OntologyService/RevertChange", map[string]any{"id": id, "force": true})
	l.want(back["reverted"] == true && l.wb().o.Classes["cls_x"] == nil, "with force: %v", back)
}

// TestTheReasonerBuildsOnStatedFactsOnly asks the reasoner about facts that a source states, denies and only imagines.
func TestTheReasonerBuildsOnStatedFactsOnly(t *testing.T) {
	l, a := seats(t)
	l.ops(map[string]any{"op": "add_property", "id": "prp_owns", "label": "owns", "domain": "cls_account",
		"range": "cls_account", "kind": "object"})
	for status, want := range map[string]bool{"asserted": true, "negated": false, "hypothetical": false,
		"requested": false} {
		b := idRe.FindString(string(l.do(200, "KnowledgeService/AddEntity",
			map[string]any{"name": "Firm " + status, "class_id": "cls_account"})))
		l.do(200, "KnowledgeService/AddFact",
			map[string]any{"subject_id": a, "property_id": "prp_owns", "object_id": b, "assertion_status": status})
		r, err := l.d.Reasoner.Ask(t.Context(), connect.NewRequest(&reasonerv1.AskRequest{Statement: reasoner.Linked(a,
			"prp_owns", b), Scope: &commonv1.Scope{Tenant: scope.Default.Tenant, Namespace: scope.Default.Namespace}}))
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Msg.GetTruth() == reasonerv1.Truth_TRUTH_YES; got != want {
			t.Errorf("%s: %s", status, r.Msg.GetText())
		}
	}
}

// Tests of what people write over the calls: facts on a one-valued property, renames, validity, merges that can
// be undone, drafts of the curator, reviews of a schema change, and the reading of a document that is queued already.

// wb loads the workbench of the default scope.
func (l client) wb() *wb {
	l.t.Helper()
	w, err := New(l.d, Options{}).load(scope.With(context.Background(), scope.Default))
	if err != nil {
		l.t.Fatal(err)
	}
	return w
}

// ops applies ops to the ontology.
func (l client) ops(ops ...any) map[string]any {
	l.t.Helper()
	out := l.obj("OntologyService/EditOntology", map[string]any{"ops": ops})
	l.want(len(out["failed"].([]any)) == 0, "ops failed: %v", out["failed"])
	return out
}

// seats is a served API with one account and a one-valued property of accounts, both by id.
func seats(t *testing.T) (client, string) {
	t.Helper()
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.ops(map[string]any{"op": "add_class", "id": "cls_account", "label": "account"},
		map[string]any{"op": "add_property", "id": "prp_seats", "label": "seats", "domain": "cls_account",
			"range": "string", "kind": "data", "cardinality": "one"})
	return l, l.entity("Acme Corp")
}

// entity adds an account.
func (l client) entity(name string) string {
	l.t.Helper()
	raw := string(l.do(200, "KnowledgeService/AddEntity", map[string]any{"name": name, "class_id": "cls_account"}))
	return idRe.FindString(raw)
}

// state adds a value of the property.
func (l client) state(want int, id, value, from, to string) {
	l.t.Helper()
	l.do(want, "KnowledgeService/AddFact",
		map[string]any{"subject_id": id, "property_id": "prp_seats", "value": value, "valid_from": from,
			"valid_to": to})
}

// line lists the values of the property with their intervals and states.
func (l client) line(id string) string {
	l.t.Helper()
	rows, err := l.wb().rows(knowledge.Assertions, expr.Eq("subject_id", id), expr.Asc("value_norm"))
	if err != nil {
		l.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%v [%s,%s) %s", r["value"], store.Str(r, "valid_from"), store.Str(r, "valid_to"),
			store.Str(r, "status")))
	}
	return strings.Join(out, "\n")
}

// TestWhatOnlyMightBeSaysSo asks every call, agent tool and file that gives facts for one that is only considered. None
// may give its value without saying so.
func TestWhatOnlyMightBeSaysSo(t *testing.T) {
	l, id := seats(t)
	l.do(200, "KnowledgeService/AddFact", map[string]any{"subject_id": id, "property_id": "prp_seats",
		"value": "2626", "valid_from": "2026-01-01", "assertion_status": "hypothetical"})
	fact := l.items("KnowledgeService/ListFacts", nil)[0]["id"]
	one := map[string]any{"id": id}
	l.ops(map[string]any{"op": "add_property", "id": "prp_owner", "label": "owned by", "domain": "cls_account",
		"range": "cls_account", "kind": "object"})
	other := l.entity("Unit 2626")
	l.do(200, "KnowledgeService/AddFact", map[string]any{"subject_id": id, "property_id": "prp_owner",
		"object_id": other, "assertion_status": "hypothetical"})
	for call, body := range map[string]map[string]any{"KnowledgeService/ListFacts": {}, "KnowledgeService/GetFact": {
		"id": fact}, "KnowledgeService/GetEntity": one,
		"HistoryService/ListVersions": {"kind": "assertions", "id": fact}, "HistoryService/ListRange": {
			"kind": "assertions"}, "KnowledgeService/FindPaths": {"a": id, "b": other}} {
		says(t, call, string(l.do(200, call, body)))
	}
	for name, args := range map[string]string{"get_entity": `{"entity_id": "` + id + `"}`,
		"facts_as_of": `{}`} {
		says(t, name, fmt.Sprint(l.tool(name, args)["out"]))
	}
	for _, format := range []string{"csv", "jsonl"} {
		says(t, format, l.file("/ui/team/export/facts?format="+format))
	}
}

// says checks that an answer has the value of the fact that is only considered, and says that it is.
func says(t *testing.T, where, answer string) {
	t.Helper()
	if !strings.Contains(answer, "2626") || !strings.Contains(answer, "hypothetical") {
		t.Errorf("%s gives a fact that only might be as true, or not at all: %s", where, answer)
	}
}

// TestFactsTakeTheirPlace adds values of a one-valued property before, after and at the start of others.
func TestFactsTakeTheirPlace(t *testing.T) {
	l, id := seats(t)
	l.state(200, id, "10", "2024-01-01", "")
	l.state(200, id, "30", "2026-01-01", "")
	l.state(200, id, "20", "2025-01-01", "")
	want := "10 [2024-01-01,2025-01-01) superseded\n20 [2025-01-01,2026-01-01) superseded\n30 [2026-01-01,) committed"
	l.want(l.line(id) == want, "got  %s\nwant %s", l.line(id), want)
	other := l.entity("Borealis Ltd")
	l.state(200, other, "10", "2026-01-01", "")
	l.state(200, other, "20", "2026-01-01T00:00:00Z", "")
	want = "10 [2026-01-01,2026-01-01) superseded\n20 [2026-01-01,) committed"
	l.want(l.line(other) == want, "got  %s\nwant %s", l.line(other), want)
	l.state(400, other, "9", "2024-03-01", "2024-03-01T00:00:00+00:00")
	l.state(400, other, "9", "2024-03-02", "2024-03-01")
}

// TestFactsAddedAtOnce adds values of a one-valued property at the same time. One is current in the end.
func TestFactsAddedAtOnce(t *testing.T) {
	l, id := seats(t)
	var all sync.WaitGroup
	for i := range 6 {
		all.Go(func() {
			fact := map[string]any{"subject_id": id, "property_id": "prp_seats", "value": fmt.Sprint(i),
				"valid_from": fmt.Sprintf("2026-01-0%d", i+1)}
			send(t, l.srv.URL, step{Call: "KnowledgeService/AddFact", JSON: fact}, nil)
		})
	}
	all.Wait()
	line := l.line(id)
	l.want(strings.Count(line, "committed") == 1 && strings.Count(line, "\n") == 5, "timeline %s", line)
}

// TestRenameChecksItsDayFirst renames with a day that is none, and one to come. Nothing may be left behind.
func TestRenameChecksItsDayFirst(t *testing.T) {
	l, id := seats(t)
	for _, day := range []string{"garbage", "2999-01-01"} {
		l.do(400, "KnowledgeService/EditEntity", map[string]any{"id": id, "name": "Renamed", "effective": day})
	}
	w := l.wb()
	rules, err := w.r.ActiveRules(w.ctx, "must_link")
	l.want(err == nil && len(rules) == 0, "rules %v %v", rules, err)
	log, err := w.rows(knowledge.Oplog, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range log {
		l.want(store.Map(r, "op")["op"] != "rename_entity", "logged %v", r["op"])
	}
	out := l.obj("KnowledgeService/EditEntity", map[string]any{"id": id, "name": "Renamed", "effective": "now"})
	w = l.wb()
	rules, err = w.r.ActiveRules(w.ctx, "must_link")
	l.want(err == nil && out["changed"] == true && len(rules) == 1 && w.label(id) == "Renamed", "%v %v", out, rules)
	l.want(l.obj("KnowledgeService/EditEntity", map[string]any{"id": id, "name": "Renamed"})["changed"] == false,
		"changed again")
}

// TestValidityOfAnEntity refuses an interval that holds at no point.
func TestValidityOfAnEntity(t *testing.T) {
	l, id := seats(t)
	for _, to := range []string{"2020-01-01", "2025-01-01", "2025-01-01T00:00:00Z"} {
		l.do(400, "KnowledgeService/SetEntityValidity",
			map[string]any{"id": id, "valid_from": "2025-01-01", "valid_to": to})
		l.do(400, "KnowledgeService/AddEntity",
			map[string]any{"name": "New " + to, "class_id": "cls_account", "valid_from": "2025-01-01", "valid_to": to})
	}
	l.do(200, "KnowledgeService/SetEntityValidity",
		map[string]any{"id": id, "valid_from": "2025-01-01", "valid_to": "2025-01-02"})
	l.do(404, "KnowledgeService/SetEntityValidity", map[string]any{"id": "ent_nope"})
}

// TestMergesCanBeUndone merges twice and takes the merges back.
func TestMergesCanBeUndone(t *testing.T) {
	l, a := seats(t)
	b, c := l.entity("Beta"), l.entity("Gamma")
	l.do(404, "KnowledgeService/MergeEntities", map[string]any{"target": a, "sources": []string{b, "ent_nope"}})
	l.want(l.wb().label(b) == "Beta" && len(l.items("KnowledgeService/ListMerges", nil)) == 0, "half a merge")
	out := l.obj("KnowledgeService/MergeEntities", map[string]any{"target": a, "sources": []string{a, b}})
	l.want(fmt.Sprint(out["merged"]) == "["+b+"]" && out["into"] == a, "merged %v", out)
	l.do(200, "KnowledgeService/MergeEntities", map[string]any{"target": a, "sources": []string{c}})
	ms := l.items("KnowledgeService/ListMerges", nil)
	l.want(len(ms) == 2, "merges %v", ms)
	for _, m := range slices.Backward(ms) {
		l.do(200, "KnowledgeService/UndoMerge", map[string]any{"id": m["id"].(string)})
	}
	w := l.wb()
	for _, id := range []string{b, c} {
		e, err := w.k.Entity(w.ctx, id)
		l.want(err == nil && store.Str(e, "id") == id && store.Str(e, "status") == "active", "%v %v", e, err)
	}
}

// changeSet reads a change set.
func (l client) changeSet(id string) map[string]any {
	l.t.Helper()
	return l.obj("OntologyService/GetChange", map[string]any{"id": id})
}

// TestDraftsApplyOnce applies a draft of the curator twice, and things that are no such draft.
func TestDraftsApplyOnce(t *testing.T) {
	l, _ := seats(t)
	draft := func(says string) string {
		return l.obj("OntologyService/CreateDraft", map[string]any{"message": says})["changeset_id"].(string)
	}
	id := draft("rename account to customer")
	const apply = "OntologyService/ApplyDraft"
	l.want(l.obj(apply, map[string]any{"id": id})["applied"] == 1.0, "not applied")
	before := l.changeSet(id)
	l.want(before["status"] == "accepted" && before["version_after"] != nil, "applied as %v", before)
	l.do(400, apply, map[string]any{"id": id})
	l.want(fmt.Sprint(l.changeSet(id)) == fmt.Sprint(before), "changed to %v", l.changeSet(id))
	l.do(404, "OntologyService/ApplyDraft", map[string]any{"id": "cha_0000000000000000"})
	sets := l.items("OntologyService/ListChanges", nil)
	for _, cs := range sets {
		if cs["kind"] != "curator" {
			l.do(400, "OntologyService/ApplyDraft", map[string]any{"id": cs["id"].(string)})
			l.want(l.changeSet(cs["id"].(string))["status"] == cs["status"], "changed %v", cs)
		}
	}
	l.want(len(sets) == 2, "change sets %v", sets)
	var codes [4]int
	next, all := draft("add class partner"), sync.WaitGroup{}
	for i := range codes {
		all.Go(func() {
			codes[i], _, _ = send(t, l.srv.URL, step{Call: apply, JSON: map[string]any{"id": next}}, nil)
		})
	}
	all.Wait()
	n := 0
	for _, c := range codes {
		n += map[int]int{200: 1, 400: 100}[c]
	}
	l.want(n == 301, "answers %v", codes)
}

// TestFailedCorrectionsLandOnTheirOp rejects a class, which is retired last, and renames another to a name that is
// taken. The note goes to the rename.
func TestFailedCorrectionsLandOnTheirOp(t *testing.T) {
	l, _ := seats(t)
	ctx := context.Background()
	reg, err := l.d.RegistryIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := reg.St.Insert(ctx, registry.ChangeSets, store.Row{"status": "applied", "kind": "discovery",
		"author": "agents", "created_at": store.Now()})
	if err != nil {
		t.Fatal(err)
	}
	ops := []registry.Op{{"op": "add_class", "id": "cls_one", "label": "one"},
		{"op": "add_class", "id": "cls_two", "label": "two"}}
	if _, failed, _, err := reg.ApplyOps(ctx, ops, "agent", "agents", cs); err != nil || len(failed) > 0 {
		t.Fatal(failed, err)
	}
	ids := make([]string, len(ops))
	for i, op := range ops {
		if ids[i], err = reg.St.Insert(ctx, registry.ChangeOps, store.Row{"changeset_id": cs, "idx": i, "op": op,
			"status": "applied", "confidence": 1.0, "support": 0, "evidence": []any{}}); err != nil {
			t.Fatal(err)
		}
	}
	reject := map[string]any{"op_id": ids[0], "action": "reject", "reason": "wrong_type"}
	l.do(400, "OntologyService/DecideChange", map[string]any{"id": cs, "decisions": []any{reject,
		map[string]any{"op_id": ids[1], "action": "shrug"}}})
	rules, err := l.wb().r.ActiveRules(ctx, "")
	l.want(err == nil && len(rules) == 1 && l.changeSet(cs)["status"] == "applied", "half a review: %v", rules)
	out := l.obj("OntologyService/DecideChange", map[string]any{"id": cs, "decisions": []any{reject,
		map[string]any{"op_id": ids[1], "action": "edit", "op": map[string]any{"label": "account"}}}})
	l.want(len(out["failed"].([]any)) == 1 && out["applied"] == 1.0, "review %v", out)
	for i, op := range l.changeSet(cs)["ops"].([]any) {
		note := basic.String(op.(map[string]any)["note"])
		l.want(strings.HasPrefix(note, "correction failed") == (i == 1), "op %d has the note %q", i, note)
	}
}

// TestCompareNamesWhoChangedWhat compares two versions with a third after them.
func TestCompareNamesWhoChangedWhat(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	version := func(who string, op map[string]any) string {
		return basic.String(l.obj("OntologyService/EditOntology",
			map[string]any{"ops": []any{op}, "reviewer": who})["version"])
	}
	v := []string{version("zed", map[string]any{"op": "add_class", "id": "cls_a", "label": "a"}),
		version("ann", map[string]any{"op": "deprecate", "target": "cls_a"}),
		version("bob", map[string]any{"op": "add_class", "id": "cls_b", "label": "b"})}
	for _, c := range []struct{ from, to, want string }{{v[0], v[1], "map[ann:1]"}, {v[0], v[2], "map[ann:1 bob:1]"},
		{v[1], v[2], "map[bob:1]"}, {"0.0.0", v[0], "map[zed:1]"}, {v[2], v[0], "map[]"}, {v[0], "0.0.0", "map[]"}} {
		out := l.obj("OntologyService/CompareVersions", map[string]any{"from": c.from, "to": c.to})
		l.want(fmt.Sprint(out["people"]) == c.want, "%s to %s: %v, want %s", c.from, c.to, out["people"], c.want)
	}
}

// TestContradictionKeepsItsSides describes a contradiction whose newer fact is gone.
func TestContradictionKeepsItsSides(t *testing.T) {
	l, id := seats(t)
	l.state(200, id, "10", "2026-01-01", "")
	w := l.wb()
	rows, err := w.rows(knowledge.Assertions, nil)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	d, err := w.contradictionPair(map[string]any{"pair": []any{"ast_nope", rows[0]["id"]}})
	l.want(err == nil && d.Newer == nil && d.Older != nil && d.Older.ID == rows[0]["id"], "%v %v", d, err)
}

// TestFilmShowsApprovals tells what approving a held back fact did.
func TestFilmShowsApprovals(t *testing.T) {
	version := func(status, stance string) store.Row {
		return store.Row{"data": map[string]any{"status": status, "assertion_status": stance}}
	}
	for stance, want := range map[string]string{"asserted": "learned", "negated": "denied"} {
		if got := what(version("pending", stance), version("committed", stance)); got != want {
			t.Errorf("approving a fact that is %s is %q", stance, got)
		}
	}
	if got := what(version("committed", "asserted"), version("committed", "asserted")); got != "support" {
		t.Errorf("no change is %q", got)
	}
}

// Tests of what people and programs write by hand: what is refused, what happens when two write the same at once, and
// what the errors say.

// TestWhatPeopleWriteIsChecked writes retired classes and properties, a status nobody knows, and names and values that
// are too long, empty or hold a zero byte.
func TestWhatPeopleWriteIsChecked(t *testing.T) {
	l, id := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_old", "label": "old"}, map[string]any{"op": "add_property",
		"id": "prp_gone", "label": "gone", "domain": "cls_account", "range": "string", "kind": "data"})
	l.ops(map[string]any{"op": "deprecate", "target": "cls_old"}, map[string]any{"op": "deprecate",
		"target": "prp_gone"})
	l.state(200, id, "10", "2026-01-01", "")
	fact := l.obj("KnowledgeService/ListFacts", nil)["items"].([]any)[0].(map[string]any)["id"].(string)
	long := strings.Repeat("x", 3<<20)
	edit := func(e map[string]any) map[string]any { return map[string]any{"id": fact, "edit": e} }
	for name, c := range map[string]struct {
		call string
		body map[string]any
	}{
		"an entity of a retired class": {"KnowledgeService/AddEntity",
			map[string]any{"name": "Z", "class_id": "cls_old"}},
		"a retired class for an entity": {"KnowledgeService/RetypeEntities", map[string]any{"ids": []any{id},
			"class_id": "cls_old"}},
		"a fact of a retired property": {"KnowledgeService/AddFact", map[string]any{"subject_id": id,
			"property_id": "prp_gone", "value": "x"}},
		"an unknown status": {"KnowledgeService/AddFact", map[string]any{"subject_id": id, "property_id": "prp_seats",
			"value": "7", "assertion_status": "nonsense"}},
		"an unknown status in a correction": {"KnowledgeService/EditFact",
			edit(map[string]any{"assertion_status": "nonsense"})},
		"a correction without a value": {"KnowledgeService/EditFact", edit(map[string]any{"value": ""})},
		"a long value": {"KnowledgeService/AddFact", map[string]any{"subject_id": id, "property_id": "prp_seats",
			"value": long}},
		"a long name":     {"KnowledgeService/AddEntity", map[string]any{"name": long, "class_id": "cls_account"}},
		"a long new name": {"KnowledgeService/EditEntity", map[string]any{"id": id, "name": long}},
		"a zero byte":     {"KnowledgeService/AddEntity", map[string]any{"name": "a\x00b", "class_id": "cls_account"}},
	} {
		if code, _, b := send(t, l.srv.URL, step{Call: c.call, JSON: c.body}, nil); code != 400 {
			t.Errorf("%s was answered with %d %.200s", name, code, b)
		}
	}
	l.want(l.line(id) == "10 [2026-01-01,) committed", "the fact is now %s", l.line(id))
}

// lagging is a database that takes a moment to begin.
type lagging struct{ db.DB }

// InTx waits, then runs the transaction.
func (d lagging) InTx(ctx context.Context, s scope.Scope, fn func(context.Context, db.Tx) error) error {
	time.Sleep(2 * time.Millisecond)
	return d.DB.InTx(ctx, s, fn)
}

// layered puts a layer around every database that the test opens, in memory and on Postgres.
func layered(t *testing.T, wrap func(db.DB) db.DB) {
	t.Helper()
	register := func(wrap func(db.DB) db.DB) {
		db.Register("memory", func(_ context.Context, u, schema string) (db.DB, error) {
			return wrap(mem.Open(u, schema)), nil
		})
		db.Register("postgres", func(ctx context.Context, u, schema string) (db.DB, error) {
			d, err := pg.Open(ctx, u, schema)
			if err != nil {
				return nil, err
			}
			return wrap(d), nil
		})
	}
	register(wrap)
	t.Cleanup(func() { register(func(d db.DB) db.DB { return d }) })
}

// TestTheSameEntityAtOnce lets four people add one entity at the same time.
func TestTheSameEntityAtOnce(t *testing.T) {
	layered(t, func(d db.DB) db.DB { return lagging{d} })
	l, _ := seats(t)
	var all sync.WaitGroup
	for range 4 {
		all.Go(func() {
			send(t, l.srv.URL, step{Call: "KnowledgeService/AddEntity", JSON: map[string]any{"name": "Dup Inc",
				"class_id": "cls_account"}}, nil)
		})
	}
	all.Wait()
	n := len(l.items("KnowledgeService/ListEntities", map[string]any{"q": "Dup Inc"}))
	l.want(n == 1, "%d entities called Dup Inc", n)
}

// TestRetypeManyIsWholeOrNothing names one entity that is there and one that is not.
func TestRetypeManyIsWholeOrNothing(t *testing.T) {
	l, id := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_customer", "label": "customer"})
	l.do(404, "KnowledgeService/RetypeEntities",
		map[string]any{"ids": []any{id, "ent_nope"}, "class_id": "cls_customer"})
	got := l.items("KnowledgeService/ListEntities", map[string]any{"q": "Acme"})[0]["class_id"]
	l.want(got == "cls_account", "refused, and the entity is a %v", got)
}

// TestForgettingARule takes a rule back in the name of a person, and one that is not there.
func TestForgettingARule(t *testing.T) {
	l, _ := seats(t)
	l.do(404, "ReviewService/DeleteRule", map[string]any{"id": "rul_nope"})
	rule := l.items("ReviewService/ListRules", nil)[0]["id"].(string)
	code, out := l.as("Ada", "ReviewService/DeleteRule", `{"id":"`+rule+`"}`)
	l.want(code == 200, "forgotten: %d %v", code, out)
	r, err := l.d.ReviewIn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	vs, err := r.Store().Learned(t.Context(), "rules", "", "", 0)
	l.want(err == nil && len(vs) > 0 && vs[len(vs)-1]["author"] == "Ada", "the log says %v %v", vs, err)
}

// TestServerFaults checks that an error nobody foresaw keeps its words to the log, and that a domain that is not
// reachable for a moment says so.
func TestServerFaults(t *testing.T) {
	for _, c := range []struct {
		err  error
		code int
		says string
	}{
		{errors.New("relation secret does not exist"), 500,
			`{"detail":"something went wrong on the server (request r1)"}`},
		{connect.NewError(connect.CodeInternal, errors.New("secret")), 500,
			`{"detail":"something went wrong on the server (request r1)"}`},
		{connect.NewError(connect.CodeUnavailable, errors.New("try again")), 503,
			`{"detail":"try again (request r1)"}`},
	} {
		w := httptest.NewRecorder()
		w.Header().Set(requestID, "r1")
		writeError(w, httptest.NewRequest(http.MethodGet, "/", nil), c.err)
		if w.Code != c.code || w.Body.String() != c.says {
			t.Errorf("%v is answered with %d %s", c.err, w.Code, w.Body)
		}
	}
}
