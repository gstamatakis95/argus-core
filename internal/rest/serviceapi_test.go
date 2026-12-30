// The lab API routes that no browser suite covers, over the four calls the first version's tests used (test_api.py,
// test_search.py, test_bitemporal.py, test_align.py).

package rest

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
)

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

// client is a served REST API under test.
type client struct {
	t   *testing.T
	d   *core.Domains
	srv *httptest.Server
}

// do sends a request, checks its status and returns the body.
func (l client) do(want int, method, path string, query map[string]string, body any) []byte {
	l.t.Helper()
	code, _, raw := send(l.t, l.srv.URL, step{Method: method, Path: path, Query: query, JSON: body}, nil)
	if code != want {
		l.t.Fatalf("%s %s %v: status %d, want %d: %s", method, path, query, code, want, truncate(string(raw)))
	}
	return raw
}

// obj reads an object.
func (l client) obj(method, path string, query map[string]string, body any) map[string]any {
	l.t.Helper()
	var out map[string]any
	if err := json.Unmarshal(l.do(200, method, path, query, body), &out); err != nil {
		l.t.Fatal(err)
	}
	return out
}

// list reads a list of objects.
func (l client) list(path string, query map[string]string) []map[string]any {
	l.t.Helper()
	var out []map[string]any
	if err := json.Unmarshal(l.do(200, "GET", path, query, nil), &out); err != nil {
		l.t.Fatal(err)
	}
	return out
}

// items reads the rows of a page.
func (l client) items(path string, query map[string]string) []map[string]any {
	l.t.Helper()
	var out struct{ Items []map[string]any }
	if err := json.Unmarshal(l.do(200, "GET", path, query, nil), &out); err != nil {
		l.t.Fatal(err)
	}
	return out.Items
}

// hits is a search's results.
func (l client) hits(query map[string]string) []map[string]any {
	l.t.Helper()
	var out []map[string]any
	for _, r := range l.obj("GET", "/search", query, nil)["results"].([]any) {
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

// loaded serves a REST API whose agents have read the four calls.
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
		l.do(201, "POST", "/documents", nil, map[string]any{"format": "transcript_text", "content": text, "ref": ref,
			"meta": map[string]any{"date": "2026-05-01"}})
	}
	for _, kind := range []string{"discovery", "population"} {
		l.do(202, "POST", "/runs/"+kind, nil, map[string]any{"wait": true})
	}
}

// TestSearchRoutes is test_hybrid_search_runs_in_process_on_the_embedded_store.
func TestSearchRoutes(t *testing.T) {
	l := loaded(t)
	st := l.obj("GET", "/search/status", nil, nil)
	l.want(st["documents"].(map[string]any)["entities"].(float64) > 0, "status %v", st)
	r := l.obj("GET", "/search", map[string]string{"q": "acme", "trace": "true"}, nil)
	acme := r["by_kind"].(map[string]any)["entities"].([]any)[0].(map[string]any)
	l.want(strings.HasPrefix(strings.ToLower(acme["label"].(string)), "acme") && acme["ranks"] != nil, "acme %v", acme)
	id := acme["id"].(string)
	facts := l.hits(map[string]string{"q": "acme", "kinds": "facts", "entity_id": id})
	l.want(len(facts) > 0, "no facts of acme")
	for _, f := range facts {
		l.want((f["subject_id"] == id || f["object_id"] == id) && f["tx_from"] != nil, "fact %v", f)
	}
	for _, q := range []map[string]string{{"q": "acm", "mode": "lexical"}, {"q": "Akme Corp", "mode": "vector"}} {
		q["kinds"] = "entities"
		h := l.hits(q)
		l.want(len(h) > 0 && h[0]["id"] == id, "%v found %v", q, h)
	}
	l.want(l.hits(map[string]string{"q": "summit plan", "kinds": "chunks"})[0]["kind"] == "passage", "passages")
	l.want(l.hits(map[string]string{"q": "account", "kinds": "schema"})[0]["label"] == "account", "schema")
	l.want(len(l.hits(map[string]string{"q": "acme", "review": "REJECTED", "kinds": "facts"})) == 0, "rejected")
	small := l.obj("GET", "/search", map[string]string{"q": "acme", "budget_tokens": "12", "limit": "50"}, nil)
	l.want(len(small["results"].([]any)) >= 1 && small["budget_tokens"] == 12.0, "budget %v", small)
	for _, bad := range []map[string]string{{"kinds": "nope"}, {"valid_at": "soon"}, {"tx_from": "2026-01-01"}} {
		bad["q"] = "acme"
		l.do(400, "GET", "/search", bad, nil)
	}
	l.do(422, "GET", "/search", nil, nil)
	for _, s := range l.list("/search/similar/"+id, nil) {
		l.want(s["id"] != id, "similar to itself")
	}
	l.do(404, "GET", "/search/similar/ent_nope", nil, nil)
	l.want(l.obj("POST", "/search/reindex", map[string]string{"kinds": "entities"}, nil)["entities"].(float64) > 0,
		"reindex")
}

// TestHistoryRoutes covers the snapshot statement and the RDF export of the version log.
func TestHistoryRoutes(t *testing.T) {
	l := loaded(t)
	q := l.obj("GET", "/temporal/query", nil, nil)
	sql := q["query"].(string)
	l.want(strings.Contains(sql, "versions") && strings.Contains(sql, "tx_to") &&
		strings.Contains(sql, "'2026-05-01'") && !strings.Contains(sql, "$"), "query %s", sql)
	l.want(q["example_version"].(map[string]any)["tx_from"] != nil, "example %v", q["example_version"])
	l.do(400, "GET", "/temporal/query", map[string]string{"tx_at": "soon"}, nil)
	ttl := string(l.do(200, "GET", "/temporal/export", nil, nil))
	for _, s := range []string{"bt:txFrom", "bt:ElementVersion", "bt:validFrom", "bt:FactVersion", "rdf:predicate",
		"prov:wasAttributedTo"} {
		l.want(strings.Contains(ttl, s), "the export has no %s", s)
	}
	l.want(strings.Count(ttl, "rev:status rev:") > 5, "current fact versions carry their review state")
}

// TestCorrectionRoutes covers retyping, merging, rules and the calibrator.
func TestCorrectionRoutes(t *testing.T) {
	l := loaded(t)
	acme := l.items("/ui/entities", map[string]string{"q": "Acme"})[0]
	cobalt := l.items("/ui/entities", map[string]string{"q": "Cobalt"})[0]
	cls := acme["class_id"].(string)
	ids := []any{acme["id"]}
	l.do(200, "POST", "/ui/entities/retype", nil, map[string]any{"ids": ids, "class_id": cls})
	l.do(404, "POST", "/ui/entities/retype", nil, map[string]any{"ids": ids, "class_id": "cls_nope"})
	m := l.obj("POST", "/ui/entities/merge", nil, map[string]any{"sources": []any{cobalt["id"]}, "target": acme["id"],
		"reviewer": "dana"})
	l.want(m["into"] == acme["id"], "merge %v", m)
	l.want(len(l.list("/ui/rules", nil)) > 0, "the merged name is linked")
	rule := map[string]any{"kind": "forbid_type", "payload": map[string]any{"label": "thing"}, "reviewer": "dana"}
	one, two := l.do(201, "POST", "/rules", nil, rule), l.do(201, "POST", "/rules", nil, rule)
	l.want(string(one) == string(two), "the same rule twice is one rule")
	cal := l.obj("POST", "/review/calibrate", nil, nil)
	l.want(cal["fitted"] == false && cal["weights"] == nil, "too few verdicts to fit: %v", cal)
}

// TestServiceRoutes covers documents, the queue rows, the metrics and the log.
func TestServiceRoutes(t *testing.T) {
	l := loaded(t)
	docs := l.items("/ui/documents", nil)
	l.want(len(docs) == 4 && docs[0]["source_ref"] == "call-4", "documents %v", docs)
	for _, it := range l.list("/review/items", nil) {
		l.want(it["status"] == "open" && it["kind"] != nil, "item %v", it)
	}
	m := l.obj("GET", "/metrics", nil, nil)
	l.want(m["counts"].(map[string]any)["entities"].(float64) >= 8 && m["usage"].(map[string]any)["calls"] == 0.0 &&
		m["schema_review"].(map[string]any)["wec_per_10_ops"] == nil, "metrics %v", m)
	log := l.list("/log", map[string]string{"limit": "5000"})
	layers := map[any]bool{}
	for i, r := range log {
		layers[r["layer"]] = true
		l.want(r["seq"] == float64(i+1), "seq %v at %d", r["seq"], i)
	}
	l.want(layers["tbox"] && layers["abox"], "both layers are in the log: %v", layers)
	next := l.list("/log", map[string]string{"after": "3", "limit": "2"})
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
	got := l.obj("POST", "/sources/sync", nil, map[string]any{"path": dir})
	l.want(len(got["documents"].([]any)) == 1 && len(got["failed"].([]any)) == 1, "sync %v", got)
	inside := map[string]any{"kind": "confluence", "base_url": srv.URL, "email": "dana@example.com", "api_token": "x",
		"space_id": "1"}
	for _, bad := range []map[string]any{{"path": t.TempDir()}, {"path": "/"}, {"path": filepath.Join(dir, "missing")},
		{"kind": "confluence"}, inside} {
		l.do(400, "POST", "/sources/sync", nil, bad)
	}
}
