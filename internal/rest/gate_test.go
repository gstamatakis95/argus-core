// Tests of the team gate and of what is read of a body: the role a write needs however its keys are spelled, whose
// name it is recorded under, a store that fails, an upload that stays as it was sent, and the limits of a body.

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
	"slices"
	"strings"
	"testing"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"

	"google.golang.org/protobuf/proto"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/guard"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// secret is the token of whoever runs the program in these tests. Without any token they are taken for the same.
const secret = "secret"

// guarded serves an API as a server does, with a guard over its access domain.
func guarded(d *core.Domains) (*API, http.Handler) {
	d.Access.Operator = func(h http.Header) bool {
		t := h.Get("Authorization")
		return t == "" || t == "Bearer "+secret
	}
	who := &guard.Guard{Access: d.Access}
	g := New(d, Options{Guard: who})
	d.Views = g.Tools()
	srv := rpc.NewServer(who)
	srv.Mux.Handle("/", g)
	g.Mount(srv)
	return g, who.Wrap(srv.Mux)
}

// staff are the people of the tests, with the roles the demo has.
var staff = []service.Invented{{Name: "Ada", Role: "admin"}, {Name: "Stu", Role: "steward"},
	{Name: "Ann", Role: "curator"}, {Name: "Vera", Role: "viewer"}}

// team puts an admin, a steward, a curator and a viewer on the team, besides anybody else.
func (l client) team(more ...service.Invented) {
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
	i := slices.IndexFunc(team, func(m service.Teammate) bool { return m.Name == name })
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

// as sends a body as it is, in the name of a person, and returns the status and the decoded answer.
func (l client) as(who, method, path, body string) (int, map[string]any) {
	l.t.Helper()
	req, err := http.NewRequest(method, l.srv.URL+path, strings.NewReader(body))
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
		for _, path := range []string{"/review/tags", "/review/tags/bulk"} {
			code, out := l.as("Ann", "POST", path, body)
			l.want(code != 200 || out["tagged"] == 0.0, "%s %s: %d %v", path, body, code, out)
		}
	}
	rv, err := l.d.ReviewIn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tag, err := rv.Store().Get(context.Background(), review.ReviewTags, cls)
	l.want(err == nil && tag == nil, "the class was tagged: %v %v", tag, err)
	code, _ := l.as("Stu", "POST", "/review/tags", `{"Kind":"class","id":"`+cls+`","review":"REVIEWED"}`)
	l.want(code == 200, "a steward gets %d", code)
}

// refusesTricks checks that no body gets somebody without the right past the gate.
func (l client) refusesTricks(who, method, path string) {
	l.t.Helper()
	for _, body := range append([]string{"", "[]", "{"}, tricks...) {
		code, out := l.as(who, method, path, body)
		l.want(code == http.StatusForbidden, "%s, %s %s %s: %d %v", who, method, path, body, code, out)
	}
}

// openWrites are the routes that change something, or could, and that whoever may read may call: they are about the
// caller, a word to the others, or a question with a body.
var openWrites = []string{"/agent-changes/", "POST /ask", "POST /sparql", "POST /temporal/sparql", "POST /ui/ask",
	"/ui/guidance/{part}/preview", "/ui/team/"}

// TestEveryRouteNeedsItsRight asks every route as each member. Whoever has not got the right it names is refused,
// whatever the body says, and whoever has it is not.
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
		method, path, _ := strings.Cut(pattern, " ")
		at := strings.NewReplacer("{", "", "}", "", "...", "", "$", "").Replace(path)
		for _, m := range team {
			if !slices.Contains(m.Actions, need) {
				refused++
				l.refusesTricks(m.Name, method, at)
			}
		}
	}
	l.want(refused > 90, "only %d refusals", refused)
}

// TestAReaderChangesNothing looks for routes that change something and need no more than the right to read.
func TestAReaderChangesNothing(t *testing.T) {
	reads := []string{access.WorkspaceRead, access.OntologyRead, access.AskQuery, access.ExportRun}
	for pattern, need := range New(&core.Domains{}, Options{}).served {
		if strings.HasPrefix(pattern, "GET ") || !slices.Contains(reads, need) {
			continue
		}
		if !slices.ContainsFunc(openWrites, func(at string) bool { return strings.Contains(pattern, at) }) {
			t.Errorf("%s needs only %s", pattern, need)
		}
	}
}

// TestWritesAreTheMembersOwn makes writes that name somebody else, and looks for that name in every record.
func TestWritesAreTheMembersOwn(t *testing.T) {
	l := loaded(t)
	l.team()
	cls, ents := l.aClass(), l.obj("GET", "/ui/entities", nil, nil)["items"].([]any)
	id := func(i int) string { return ents[i].(map[string]any)["id"].(string) }
	docs := l.obj("GET", "/ui/documents", nil, nil)["items"].([]any)
	by := `"Reviewer":"Bob","reviewer":"Bob"`
	for _, w := range [][4]string{
		{"Ann", "POST", "/review/tags", `{"kind":"entity","id":"` + id(0) + `","review":"REVIEWED",` + by + `}`},
		{"Ann", "POST", "/review/tags/bulk", `{"items":[{"Kind":"entity","Id":"` + id(1) + `","Review":"REVIEWED",` +
			by + `}],` + by + `}`},
		{"Ann", "POST", "/ui/entities", `{"name":"Zeta Corp","class_id":"` + cls + `",` + by + `}`},
		{"Ann", "PATCH", "/ui/entities/" + id(2), `{"name":"Renamed","REVIEWER":"Bob"}`},
		{"Ann", "POST", "/ui/entities/not-duplicate", `{"a":"` + id(0) + `","b":"` + id(1) + `",` + by + `}`},
		{"Ann", "POST", "/temporal/entities/" + id(1) + "/validity", `{"valid_from":"2020-01-01",` + by + `}`},
		{"Stu", "POST", "/temporal/entities/" + id(1) + "/validity", `{"valid_from":"2020-01-01",` + by + `}`},
		{"Stu", "POST", "/ontology/pin/" + cls + "?reviewer=Bob", ``},
		{"Stu", "POST", "/temporal/duplicates/merge?reviewer=Bob", ``},
		{"Stu", "POST", "/temporal/duplicates/merge", ``},
		{"Ann", "POST", "/ui/entities/retype", `{"ids":["` + id(0) + `"],"class_id":"` + cls + `",` + by + `}`},
		{"Stu", "DELETE", "/documents/" + docs[0].(map[string]any)["id"].(string), ``},
	} {
		code, out := l.as(w[0], w[1], w[2], w[3])
		steward := w[0] == "Ann" && strings.HasPrefix(w[2], "/temporal")
		l.want(code/100 == 2 || steward && code == 403, "%v: %d %v", w, code, out)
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
			out[loose.String(v)] = true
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
		for method, path := range map[string]string{"GET": "/ontology", "POST": "/ontology/ops"} {
			r := httptest.NewRequest(method, path, strings.NewReader("{}")).WithContext(ctx)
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
		l.want(code == 400 && strings.Contains(loose.String(out["detail"]), "calendar"), "%s: %d %v", day, code, out)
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
		{"/ui/entities", "", big(smallBody + 1), 413},
		{"/ui/entities", "", io.MultiReader(big(smallBody + 1)), 413},
		{"/ui/entities", one, io.MultiReader(big(smallBody + 1)), 413},
		{"/ui/entities", "", io.MultiReader(big(smallBody)), 422},
		{"/ui/uploads?name=a.txt", one, big(megabyte + 1), 413},
		{"/ui/uploads?name=a.txt", one, io.MultiReader(big(megabyte + 1)), 413},
		{"/ui/uploads?name=a.txt", one, io.MultiReader(big(megabyte)), 202},
		{"/ui/uploads?name=b.txt", "", io.MultiReader(big(smallBody + 1)), 202},
		{"/documents", one, io.MultiReader(big(smallBody + 2*megabyte + 1)), 413},
		{"/documents", one, io.MultiReader(big(smallBody + 1)), 422},
		{"/ui/entities", "", cut{strings.NewReader(`{"name":"Half"}`)}, 400},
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
	for path, n := range map[string]int{"/ui/uploads?name=a.txt": megabyte + 1,
		"/documents": smallBody + 2*megabyte + 1} {
		r := httptest.NewRequest("POST", path, io.MultiReader(bytes.NewReader(make([]byte, n))))
		r.Header.Set(rpc.SettingsHeader, `{"uploads":{"max_mb":2048}}`)
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, r)
		l.want(w.Code == 413, "%s: %d %s", path, w.Code, truncate(w.Body.String()))
	}
}

// TestANameWithAPlus writes as people whose names hold characters that a query and a path escape in different ways.
func TestANameWithAPlus(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.team(service.Invented{Name: "A+B 100%", Role: "viewer"}, service.Invented{Name: "C+D", Role: "curator"})
	code, out := l.as("A+B 100%", "POST", "/ui/team/alerts/scan?today=2099-01-01", "")
	l.want(code == 403, "a viewer moved the clock: %d %v", code, out)
	for i, who := range []string{"C+D", "E+F %2B"} {
		_, me := l.as(who, "GET", "/ui/team/me", "")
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
	_, me := l.as("", "GET", "/ui/team/me", "")
	l.want(len(me["members"].([]any)) == 0 && me["setup"] == true && len(me["samples"].([]any)) == len(staff), "%v", me)
	_, _ = l.as("Ann", "POST", "/ui/team/here", "{}")
	list := string(l.do(200, "GET", "/ui/team/members", nil, nil))
	l.want(!strings.Contains(list, "Ann"), "%s", list)
}

// TestOntologyExportsAreFiles asks for the file name of every ontology export, for the latest and for one version.
func TestOntologyExportsAreFiles(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	v := l.obj("GET", "/ontology", nil, nil)["version"].(string)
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
	for _, path := range []string{"/ui/entities", "/ui/facts", "/ui/documents", "/ui/team/queue",
		"/review/suggestions"} {
		for _, q := range []string{"offset", "limit"} {
			l.do(422, "GET", path, map[string]string{q: "-1"}, nil)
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
	got := l.obj("GET", "/temporal/snapshot/assertions", map[string]string{"tx_at": "2999-01-01"}, nil)
	l.want(got["tx_at"] == nil, "looked at %v", got["tx_at"])
	l.do(409, "POST", "/ui/entities", map[string]string{"tx_at": "2999-01-01"}, map[string]any{"name": "x"})
}
