// Tests of signing in with a browser: the way there and back, what an attacker tries on it, and what a session may do.

package people_test

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// inn is a provider that asks for a name and believes it. Nobody called Mallory may come in.
type inn struct{}

// Name names it.
func (inn) Name() string { return "inn" }

// Title is what its button says.
func (inn) Title() string { return "The inn" }

// Identify knows nobody by their headers.
func (inn) Identify(context.Context, http.Header) (identity.Login, error) {
	return identity.Login{}, identity.ErrNotMine
}

// Start sends people to a page of the inn's.
func (inn) Start(_ context.Context, callback string) (string, []byte, error) {
	return "https://inn.example.org/door?callback=" + url.QueryEscape(callback), []byte("kept"), nil
}

// Finish reads the name.
func (inn) Finish(_ context.Context, callback string, answer url.Values, keep []byte) (identity.Login, error) {
	who := answer.Get("name")
	if who == "" || who == "mallory" || string(keep) != "kept" ||
		!strings.HasSuffix(callback, "/sign-in/inn/callback") {
		return identity.Login{}, identity.ErrRefused
	}
	return identity.Login{Subject: who, Email: who + "@example.org", EmailVerified: true, Name: who}, nil
}

// visitor is a browser at an Argus with the inn.
type visitor struct {
	*testing.T
	base string
	web  *http.Client
}

// visit opens an Argus that Ann owns.
func visit(t *testing.T) *visitor {
	return arrive(t, server.Options{DatabaseURL: "memory://", Providers: []identity.Provider{inn{}},
		Config: server.Config{SignIn: server.SignIn{Owners: []string{"ann@example.org"}}}})
}

// arrive opens an Argus.
func arrive(t *testing.T, o server.Options) *visitor {
	s, err := server.Open(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		ts.Close()
		s.Close()
	})
	return (&visitor{T: t, base: ts.URL}).another()
}

// another is a second browser.
func (v *visitor) another() *visitor {
	jar, _ := cookiejar.New(nil)
	return &visitor{T: v.T, base: v.base, web: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// open asks for a page, or posts to it, and returns the code and where it leads.
func (v *visitor) open(method, path, body string, head ...string) (int, string) {
	v.Helper()
	r, _ := http.NewRequestWithContext(v.Context(), method, v.base+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(head); i += 2 {
		r.Header.Set(head[i], head[i+1])
	}
	res, err := v.web.Do(r)
	if err != nil {
		v.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode, res.Header.Get("Location")
}

// begin goes to the inn and returns the state it is asked to send back.
func (v *visitor) begin(to string) string {
	v.Helper()
	code, at := v.open(http.MethodGet, "/sign-in/inn?to="+url.QueryEscape(to), "")
	u, err := url.Parse(at)
	if err != nil || code != http.StatusFound || u.Host != "inn.example.org" || u.Query().Get("state") == "" ||
		u.Query().Get("callback") != v.base+"/sign-in/inn/callback" {
		v.Fatalf("%d %s", code, at)
	}
	return u.Query().Get("state")
}

// signIn goes all the way and returns where it ends.
func (v *visitor) signIn(name, to string) (int, string) {
	return v.open(http.MethodGet, "/sign-in/inn/callback?name="+name+"&state="+v.begin(to), "")
}

const me = "/argus.access.v1.AccessService/Me"

// TestSignIn goes there and back, works in a session, and ends it.
func TestSignIn(t *testing.T) {
	v := visit(t)
	if code, _ := v.open(http.MethodPost, me, "{}"); code != http.StatusUnauthorized {
		t.Fatalf("before signing in: %d", code)
	}
	if code, at := v.signIn("ann", "/#/people"); code != http.StatusSeeOther || at != "/#/people" {
		t.Fatalf("%d %s", code, at)
	}
	for _, ask := range [][2]string{{http.MethodPost, me}, {http.MethodGet, "/ontology/export"}} {
		if code, _ := v.open(ask[0], ask[1], "{}"); code != http.StatusOK {
			t.Errorf("Ann asks for %s: %d", ask[1], code)
		}
	}
	u, _ := url.Parse(v.base)
	had := v.web.Jar.Cookies(u)
	if code, _ := v.open(http.MethodPost, "/sign-out", ""); code != http.StatusNoContent {
		t.Errorf("signing out: %d", code)
	}
	v.web.Jar.SetCookies(u, had)
	if code, _ := v.open(http.MethodPost, me, "{}"); code != http.StatusUnauthorized {
		t.Errorf("a session that has ended: %d", code)
	}
}

// TestToolsInASession changes something with the agent tools in the session of a browser. The operation the tools carry
// out acts for whoever signed in.
func TestToolsInASession(t *testing.T) {
	v := visit(t)
	_, _ = v.signIn("ann", "/")
	r, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, v.base+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_operation",
		"arguments":{"operation":"who_am_i"}}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	res, err := v.web.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(b), "ann@example.org") {
		t.Errorf("%d %s", res.StatusCode, b)
	}
}

// badge says who somebody is from a header that a proxy in front sets.
type badge struct{ inn }

// Name names it.
func (badge) Name() string { return "badge" }

// Identify believes the header.
func (badge) Identify(_ context.Context, h http.Header) (identity.Login, error) {
	who := h.Get("X-Forwarded-User")
	if who == "" {
		return identity.Login{}, identity.ErrNotMine
	}
	return identity.Login{Subject: who, Email: who + "@example.org", EmailVerified: true}, nil
}

// TestAnotherSiteChangesNothing sends what a page of another site can without asking first, to an Argus that is open to
// all and to one behind a proxy that signs people in. The same change from a script or from Argus itself goes through.
func TestAnotherSiteChangesNothing(t *testing.T) {
	proxied := server.Options{Providers: []identity.Provider{badge{}},
		Config: server.Config{SignIn: server.SignIn{Owners: []string{"ann@example.org"}}}}
	for name, o := range map[string]server.Options{"open": {}, "behind a proxy": proxied} {
		t.Run(name, func(t *testing.T) {
			o.DatabaseURL = "memory://" + t.Name()
			v := arrive(t, o)
			_, _ = v.open(http.MethodPost, me, "{}", "X-Forwarded-User", "ann")
			for site, want := range map[string]int{"cross-site": http.StatusForbidden, "same-origin": http.StatusOK,
				"": http.StatusOK} {
				head := []string{"X-Forwarded-User", "ann", "Content-Type", "application/json"}
				if site != "" {
					head = append(head, "Origin", "https://evil.example.org", "Sec-Fetch-Site", site)
				}
				if code, _ := v.open(http.MethodPost, "/argus.namespaces.v1.NamespacesService/Create",
					`{"name": "planted"}`, head...); code != want {
					t.Errorf("a change from %q: %d", site, code)
				}
			}
		})
	}
}

// TestTricks tries what an attacker would.
func TestTricks(t *testing.T) {
	v := visit(t)
	if code, _ := v.signIn("mallory", "/"); code != http.StatusForbidden {
		t.Errorf("somebody the provider refuses: %d", code)
	}
	state := v.begin("/")
	for what, path := range map[string]string{"no state": "?name=ann", "a wrong state": "?name=ann&state=x"} {
		if code, _ := v.open(http.MethodGet, "/sign-in/inn/callback"+path, ""); code != http.StatusBadRequest {
			t.Errorf("%s: %d", what, code)
		}
	}
	if code, _ := v.another().open(http.MethodGet, "/sign-in/inn/callback?name=ann&state="+state, ""); code !=
		http.StatusBadRequest {
		t.Errorf("the link of somebody else: %d", code)
	}
	for _, to := range []string{"https://evil.example.org", "//evil.example.org", `/\evil.example.org`,
		"javascript:x"} {
		if _, at := v.signIn("ann", to); at != "/" {
			t.Errorf("%q leads to %q", to, at)
		}
	}
	for site, want := range map[string]int{"cross-site": http.StatusForbidden, "same-site": http.StatusForbidden,
		"same-origin": http.StatusOK} {
		if code, _ := v.open(http.MethodPost, me, "{}", "Sec-Fetch-Site", site); code != want {
			t.Errorf("a change from %s: %d", site, code)
		}
	}
}
