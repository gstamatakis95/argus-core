// Tests of signing in with a username and password: the account every installation starts with, what a password opens,
// who may change one, and that nothing opens with admin where it was not asked for.

package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// accessCalls is where the calls of the access service are.
const accessCalls = "/argus.access.v1.AccessService/"

// browser is somebody at a running Argus.
type browser struct {
	*testing.T
	base string
	web  *http.Client
}

// house serves an Argus where people sign in with a password.
func house(t *testing.T, o server.Options) *browser {
	o.Passwords = true
	s := open(t, "memory://"+t.Name()+o.Token, o)
	if _, err := s.FirstAdmin(t.Context()); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return (&browser{T: t, base: ts.URL}).another()
}

// another is a second browser.
func (b *browser) another() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{T: b.T, base: b.base, web: &http.Client{Jar: jar}}
}

// send sends JSON and returns the status and the answer.
func (b *browser) send(path, body string, head ...string) (int, string) {
	b.Helper()
	r, _ := http.NewRequestWithContext(b.Context(), http.MethodPost, b.base+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(head); i += 2 {
		r.Header.Set(head[i], head[i+1])
	}
	resp, err := b.web.Do(r)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// want sends JSON and fails unless the status is the one given.
func (b *browser) want(status int, path, body string, head ...string) string {
	b.Helper()
	got, out := b.send(path, body, head...)
	if got != status {
		b.Errorf("%s %s: %d, want %d: %.300s", path, body, got, status, out)
	}
	return out
}

// signIn is the body of a sign-in.
func signIn(name, password string) string {
	raw, _ := json.Marshal(map[string]string{"username": name, "password": password})
	return string(raw)
}

// ways is what the page that asks is told.
func (b *browser) ways() string {
	b.Helper()
	r, _ := http.NewRequestWithContext(b.Context(), http.MethodGet, b.base+"/sign-in", nil)
	resp, err := b.web.Do(r)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return string(out)
}

// TestAdminOpensANewInstallation checks the first account, the change of its password, and that other sessions end.
func TestAdminOpensANewInstallation(t *testing.T) {
	b := house(t, server.Options{})
	b.want(401, accessCalls+"Me", "{}")
	if w := b.ways(); !strings.Contains(w, `"passwords":true,"standard":true`) {
		t.Errorf("the ways in: %s", w)
	}
	b.want(401, "/sign-in", signIn("admin", "nimda"))
	b.want(401, "/sign-in", signIn("nobody", "admin"))
	b.want(400, "/sign-in", "admin")
	b.want(403, "/sign-in", signIn("admin", "admin"), "Sec-Fetch-Site", "cross-site")
	b.want(204, "/sign-in", signIn(" Admin", "admin"))
	other := b.another()
	other.want(204, "/sign-in", signIn("admin", "admin"))
	me := b.want(200, accessCalls+"Me", "{}")
	for _, has := range []string{`"username":"admin"`, `"standard_password":true`, `"my_role":"owner"`} {
		if !strings.Contains(strings.ReplaceAll(me, " ", ""), has) {
			t.Errorf("%s is not in %s", has, me)
		}
	}
	set := accessCalls + "SetPassword"
	b.want(400, set, `{"tenant": "default", "password": "new", "currentPassword": "wrong"}`)
	b.want(400, set, `{"tenant": "default", "currentPassword": "admin"}`)
	b.want(200, set, `{"tenant": "default", "password": "new", "currentPassword": "admin"}`)
	b.want(200, accessCalls+"Me", "{}")
	other.want(401, accessCalls+"Me", "{}")
	other.want(401, "/sign-in", signIn("admin", "admin"))
	other.want(204, "/sign-in", signIn("admin", "new"))
	if w := b.ways(); !strings.Contains(w, `"standard":false`) {
		t.Errorf("the ways in after the change: %s", w)
	}
	other.want(204, "/sign-out", "")
	other.want(401, accessCalls+"Me", "{}")
}

// TestAPasswordGoesWithACall checks agents and scripts can send the username and password, also to the tools.
func TestAPasswordGoesWithACall(t *testing.T) {
	b := house(t, server.Options{})
	list := `{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}`
	accept := []string{"Accept", "application/json, text/event-stream"}
	for want, basic := range map[int]string{200: "Basic YWRtaW46YWRtaW4=", 401: "Basic YWRtaW46bm8="} {
		b.want(want, accessCalls+"Me", "{}", "Authorization", basic)
		b.want(want, "/mcp", list, append(accept, "Authorization", basic)...)
	}
	b.want(403, accessCalls+"Me", "{}", "Authorization", "Basic YWRtaW46YWRtaW4=", "Sec-Fetch-Site", "cross-site")
}

// TestPeopleWithPasswords checks who may give whom a password.
func TestPeopleWithPasswords(t *testing.T) {
	b := house(t, server.Options{})
	b.want(204, "/sign-in", signIn("admin", "admin"))
	add := accessCalls + "AddMember"
	ann := b.want(200, add, `{"tenant": "default", "name": "Ann", "role": "admin", "username": "Ann", "password": "a"}`)
	if strings.Contains(ann, "argus_") || !strings.Contains(ann, `"username"`) {
		t.Errorf("Ann was added as %s", ann)
	}
	b.want(200, add, `{"tenant": "default", "name": "Bob", "role": "viewer", "username": "bob", "password": "b"}`)
	b.want(409, add, `{"tenant": "default", "name": "Cat", "role": "viewer", "username": "bob", "password": "c"}`)
	b.want(400, add, `{"tenant": "default", "name": "Cat", "role": "viewer", "username": "cat"}`)
	b.want(400, add, `{"tenant": "default", "name": "Bot", "kind": "agent", "role": "viewer", "username": "bot",
		"password": "c"}`)
	ids := idsByUsername(t, b.want(200, accessCalls+"ListMembers", `{"tenant": "default"}`))
	set := func(by *browser, status int, user, password string) {
		t.Helper()
		by.want(status, accessCalls+"SetPassword",
			`{"tenant": "default", "userId": "`+ids[user]+`", "password": "`+password+`"}`)
	}
	her, him := b.another(), b.another()
	her.want(204, "/sign-in", signIn("ann", "a"))
	him.want(204, "/sign-in", signIn("bob", "b"))
	set(him, 403, "ann", "x")
	set(her, 403, "admin", "x")
	set(her, 200, "bob", "b2")
	him.want(401, accessCalls+"Me", "{}")
	him.want(204, "/sign-in", signIn("bob", "b2"))
	b.want(200, accessCalls+"CreateWorkspace", `{"name": "Other"}`)
	set(b, 200, "ann", "a2")
	her.want(401, "/sign-in", signIn("ann", "a"))
}

// idsByUsername reads who has which username from a list of members.
func idsByUsername(t *testing.T, members string) map[string]string {
	t.Helper()
	var in struct {
		Members []struct {
			Username string
			User     struct{ ID string }
		}
	}
	if err := json.Unmarshal([]byte(members), &in); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, m := range in.Members {
		out[m.Username] = m.User.ID
	}
	return out
}

// TestGuessingIsSlow checks a username has to wait after many wrong passwords, and nobody else with it.
func TestGuessingIsSlow(t *testing.T) {
	b := house(t, server.Options{})
	b.want(200, accessCalls+"Me", "{}", "Authorization", "Basic YWRtaW46YWRtaW4=")
	done := make(chan int, 21)
	for range 21 {
		go func() {
			code, _ := b.another().send("/sign-in", signIn("admin", "wrong"))
			done <- code
		}()
	}
	codes := map[int]int{}
	for range 21 {
		codes[<-done]++
	}
	if codes[401] != 20 || codes[429] != 1 {
		t.Errorf("wrong passwords were answered with %v", codes)
	}
	for _, path := range []string{"/ontology", "/mcp"} {
		req, _ := http.NewRequest(http.MethodGet, b.base+path, nil)
		req.SetBasicAuth("admin", "wrong")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusTooManyRequests {
			t.Errorf("one more wrong password at %s was answered with %d", path, res.StatusCode)
		}
	}
	b.want(200, accessCalls+"Me", "{}", "Authorization", "Basic YWRtaW46YWRtaW4=")
}

// TestAnInstallationWithATokenDoesNotOpenWithAdmin checks the API token is the first password, also for an account that
// was made before there was one.
func TestAnInstallationWithATokenDoesNotOpenWithAdmin(t *testing.T) {
	b := house(t, server.Options{Token: "long-secret"})
	b.want(401, "/sign-in", signIn("admin", "admin"))
	b.want(204, "/sign-in", signIn("admin", "long-secret"))
	b.want(200, accessCalls+"Me", "{}", "Authorization", "Bearer long-secret")
	s := open(t, "memory://"+t.Name()+"later", server.Options{Passwords: true})
	if still, err := s.FirstAdmin(t.Context()); err != nil || !still {
		t.Fatalf("a new installation: %v %v", still, err)
	}
	s = open(t, "memory://"+t.Name()+"later", server.Options{Passwords: true, Token: "long-secret"})
	if still, err := s.FirstAdmin(t.Context()); err != nil || still {
		t.Fatalf("with a token it still opens with admin: %v %v", still, err)
	}
}

// TestAHostWithoutPasswordsHasNone checks a host that embeds core never opens with admin unless it asks for passwords.
func TestAHostWithoutPasswordsHasNone(t *testing.T) {
	ts := httptest.NewServer(open(t, "memory://"+t.Name(), server.Options{Token: "root"}).Handler())
	defer ts.Close()
	b := (&browser{T: t, base: ts.URL}).another()
	b.want(404, "/sign-in", signIn("admin", "admin"))
	b.want(401, accessCalls+"Me", "{}", "Authorization", "Basic YWRtaW46YWRtaW4=")
	b.want(200, accessCalls+"Me", "{}", "Authorization", "Bearer root")
	b.want(400, accessCalls+"SetPassword", `{"tenant": "default", "password": "x"}`, "Authorization", "Bearer root")
	if w := b.ways(); !strings.Contains(w, `"passwords":false,"standard":false`) {
		t.Errorf("the ways in: %s", w)
	}
}

// TestTheFirstPasswordNeedsAnAddressOfItsOwn has the page of a site whose name leads to this machine try the password
// that every new installation starts with. Another password works at any name.
func TestTheFirstPasswordNeedsAnAddressOfItsOwn(t *testing.T) {
	b := house(t, server.Options{Config: server.Config{SignIn: server.SignIn{PublicURL: "https://argus.example.org"}}})
	at := func(host, password string) (int, int) {
		ask := func(path, body string, basic bool) int {
			r, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, b.base+path, strings.NewReader(body))
			r.Host = host
			r.Header.Set("Content-Type", "application/json")
			if basic {
				r.SetBasicAuth("admin", password)
			}
			resp, err := http.DefaultClient.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			return resp.StatusCode
		}
		return ask("/sign-in", signIn("admin", password), false), ask(accessCalls+"Me", "{}", true)
	}
	for host, open := range map[string]bool{"evil.example.com:8080": false, "evil.example.com.": false,
		"127.0.0.1.nip.io": false, "localhost:8080": true, "127.0.0.1:8080": true, "[::1]:8080": true, "argus": true,
		"mac.local:8080": true, "Argus.Example.org": true} {
		page, call := at(host, "admin")
		if want := map[bool][2]int{true: {204, 200}, false: {403, 403}}[open]; [2]int{page, call} != want {
			t.Errorf("admin at %s: %d and %d, want %v", host, page, call, want)
		}
	}
	b.want(204, "/sign-in", signIn("admin", "admin"))
	b.want(200, accessCalls+"SetPassword", `{"tenant": "default", "password": "new", "currentPassword": "admin"}`)
	if page, call := at("evil.example.com", "new"); page != 204 || call != 200 {
		t.Errorf("a password of one's own at another name: %d and %d", page, call)
	}
}
