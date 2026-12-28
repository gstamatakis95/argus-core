// Tests of live documents over the real domains: the graph, Ask, the queue, the network and the deletion of a source.
// No model is at hand.

package rest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// live calls LiveDocsService and returns the answer.
func (l client) live(method, body string) map[string]any {
	l.t.Helper()
	code, out := l.calls(method, body)
	l.want(code == http.StatusOK, "%s: %d %v", method, code, out)
	return out
}

// calls is a call that may fail.
func (l client) calls(method, body string) (int, map[string]any) {
	l.t.Helper()
	path, h := (&livedocs.Handler{S: l.d.LiveDocs}).Mount()
	r := httptest.NewRequestWithContext(l.t.Context(), http.MethodPost, path+method, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		l.t.Fatal(err)
	}
	return w.Code, out
}

// writes runs the writing jobs that wait.
func (l client) writes() {
	l.t.Helper()
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{livedocs.WriteKind}, Handler: l.d.Run}
	for {
		n, err := w.RunOnce(l.t.Context())
		if err != nil {
			l.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

// checks waits until a change has filed a check, runs it and what it files.
func (l client) checks() {
	l.t.Helper()
	filed := false
	for range 200 {
		st, err := l.d.Jobs.Stats(l.t.Context())
		if err != nil {
			l.t.Fatal(err)
		}
		if filed = st[jobs.Ready].Depth > 0; filed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	l.want(filed, "the change filed no check")
	if _, err := l.d.Run(l.t.Context(), jobs.Job{Kind: livedocs.CheckKind, Scope: scope.Default}); err != nil {
		l.t.Fatal(err)
	}
	l.writes()
}

// TestLiveDocuments writes a document from calls, changes a fact, reads it as it was, and deletes its sources.
func TestLiveDocuments(t *testing.T) {
	l := loaded(t)
	d := l.live("PutDocument", `{"definition":{"name":"Acme Corp","prompt":"What we know about Acme Corp",
		"sections":[{"title":"Plan","prompt":"Which plan Acme Corp subscribes to"}]}}`)
	id := d["id"].(string)
	get := func(at string) string {
		t.Helper()
		return fmt.Sprint(l.live("GetDocument", fmt.Sprintf(`{"id":%q,"knownAt":%q}`, id, at))["text"])
	}
	l.writes()
	first := get("")
	l.want(strings.Contains(first, "Summit") && strings.Contains(first, "docId") &&
		strings.Contains(first, "writer:rules"), "first text %s", first)
	before := bitemporal.Micros(time.Now())
	acme := l.hits(map[string]string{"q": "Acme Corp", "kinds": "entities"})[0]["id"].(string)
	l.obj("PATCH", "/ui/entities/"+acme, nil, map[string]any{"name": "Acme Corporation", "effective": "now"})
	l.checks()
	l.want(strings.Contains(get(""), "Acme Corporation"), "after the change %s", get(""))
	l.want(!strings.Contains(get(before), "Acme Corporation"), "as it was %s", get(before))
	vs := l.live("ListVersions", fmt.Sprintf(`{"id":%q}`, id))["versions"].([]any)
	l.want(len(vs) == 2 && strings.Contains(fmt.Sprint(vs[0]), "sources changed"), "versions %v", vs)
	preview := fmt.Sprint(l.live("PreviewDocument", fmt.Sprintf(`{"id":%q,"asOf":"1990-01-01"}`, id)))
	l.want(!strings.Contains(preview, "Summit"), "before any fact held %s", preview)
	a := l.obj("GET", "/ask", map[string]string{"q": "Which plan does Acme Corporation subscribe to?",
		"include": "documents"}, nil)
	l.want(strings.Contains(fmt.Sprint(a["citations"]), "kind:document"), "ask does not read it: %v", a)
	docs, err := l.d.Docs.List(t.Context(), documents.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range docs {
		l.do(200, "DELETE", "/documents/"+x.ID, map[string]string{"purge": "true"}, nil)
	}
	for _, at := range []string{"", before} {
		l.want(!strings.Contains(get(at), "Summit"), "words of deleted sources at %q: %s", at, get(at))
	}
	code, out := l.calls("GetDocument", `{"id":"nope"}`)
	l.want(code == http.StatusNotFound, "an unknown document: %d %v", code, out)
}
