// Tests of the Confluence connector against a stub site: paging, the since bound, revisions, and that the
// credentials stay on the site the caller named.

package ingest

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// site is a stub Confluence with three pages on two listing pages, next is the link of the first listing.
func site(t *testing.T, next string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "dana@example.com" || p != "tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		item := func(id, at string) string {
			return fmt.Sprintf(`{"id":%q,"title":"Page %s","spaceId":"S1","version":{"number":2,"createdAt":%q}}`, id,
				id, at)
		}
		switch {
		case r.URL.Path == "/wiki/api/v2/spaces/S1/pages" && r.URL.Query().Get("cursor") == "":
			_, _ = fmt.Fprintf(w, `{"results":[%s,%s],"_links":{"next":%q}}`, item("3", "2026-05-03T10:00:00Z"),
				item("2", "2026-05-02T10:00:00Z"), next)
		case r.URL.Path == "/wiki/api/v2/spaces/S1/pages":
			_, _ = fmt.Fprintf(w, `{"results":[%s]}`, item("1", "2026-05-01T10:00:00Z"))
		default:
			_, _ = fmt.Fprintf(w, `{"id":"x","title":"Plans","spaceId":"S1","version":{"number":2,"createdAt":
				"2026-05-03T10:00:00Z"},"body":{"storage":{"value":"<h1>Plans</h1><p>Page %s of the site.</p>"}}}`,
				r.URL.Path[len("/wiki/api/v2/pages/"):])
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestConfluence reads a space, then only what changed since.
func TestConfluence(t *testing.T) {
	e := open(t)
	e.g.o.PrivateHosts = true
	srv := site(t, "/wiki/api/v2/spaces/S1/pages?cursor=2")
	c := Confluence{BaseURL: srv.URL + "/", Email: "dana@example.com", APIToken: "tok", SpaceID: "S1"}
	ids := must(e.g.SyncConfluence(e.ctx, c, ""))
	d := must(e.g.Store().Get(e.ctx, docTable, ids[0]))
	if len(ids) != 3 || store.Str(d, "source_ref") != "confluence:3" || store.Str(d, "title") != "Plans" ||
		store.Map(d, "meta")["date"] != "2026-05-03" {
		t.Fatalf("synced %v %v", ids, d)
	}
	if again := must(e.g.SyncConfluence(e.ctx, c, "2026-05-02T10:00:00Z")); len(again) != 1 || again[0] != ids[0] {
		t.Fatalf("only page 3 changed since: %v", again)
	}
	c.APIToken = "wrong"
	if _, err := e.g.SyncConfluence(e.ctx, c, ""); !errors.Is(err, fault.ErrInvalid) {
		t.Fatalf("a refused sign-in is the caller's to fix: %v", err)
	}
}

// TestConfluenceStaysOnItsSite refuses a next link to another host before sending anything there.
func TestConfluenceStaysOnItsSite(t *testing.T) {
	e := open(t)
	e.g.o.PrivateHosts = true
	called := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer other.Close()
	srv := site(t, other.URL+"/steal")
	c := Confluence{BaseURL: srv.URL, Email: "dana@example.com", APIToken: "tok", SpaceID: "S1"}
	if _, err := e.g.SyncConfluence(e.ctx, c, ""); !errors.Is(err, fault.ErrInvalid) || called {
		t.Fatalf("followed a link to another site: %v %v", err, called)
	}
}

// TestConfluenceIsOutside refuses a site inside the private network before asking it anything, however it is written.
func TestConfluenceIsOutside(t *testing.T) {
	e := open(t)
	called := false
	inside := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer inside.Close()
	for _, base := range []string{inside.URL, "http://example.com", "example.com"} {
		c := Confluence{BaseURL: base, Email: "dana@example.com", APIToken: "tok", SpaceID: "S1"}
		if _, err := e.g.SyncConfluence(e.ctx, c, ""); !errors.Is(err, fault.ErrInvalid) || called {
			t.Errorf("%s: called %v, error %v", base, called, err)
		}
	}
}
