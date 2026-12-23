// Tests of cloning a namespace over every domain, through the REST routes and the job worker, on the demo's data.

package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/demo"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/offline"
	"github.com/gstamatakis95/argus-core/internal/namespaces"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/ports/documents"
)

// cloneLab is a gateway over a fresh database.
type cloneLab struct {
	t   *testing.T
	d   *core.Domains
	url string
}

// newLab opens every domain on a fresh database, with the demo's data in the default namespace.
func newLab(t *testing.T) *cloneLab {
	t.Helper()
	ctx := context.Background()
	offline.Models(t)
	d, err := core.Open(ctx, core.Options{URL: dbtest.Database(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := demo.Seed(scope.With(ctx, scope.Default), d, demo.Options{GoldDir: "../../benchmarks/gold",
		Domain: "saas_support", Alerts: true}); err != nil {
		t.Fatal(err)
	}
	api := New(d, Options{})
	d.Views = api.Tools()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	return &cloneLab{t: t, d: d, url: srv.URL}
}

// call makes a request in a namespace and returns the status and the decoded answer.
func (l *cloneLab) call(method, path, ns string, body any) (int, any) {
	l.t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(method, l.url+path, bytes.NewReader(raw))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-argus-namespace", ns)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	var v any
	if json.Unmarshal(b, &v) != nil {
		v = string(b)
	}
	return res.StatusCode, v
}

// work runs the jobs that are waiting.
func (l *cloneLab) work() {
	l.t.Helper()
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{namespaces.JobKind, namespaces.SampleKind}, Handler: l.d.Run,
		Concurrency: 4, Backoff: func(int) time.Duration { return 0 }}
	for {
		n, err := w.RunOnce(context.Background())
		if err != nil {
			l.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

// entry finds a namespace in the list.
func (l *cloneLab) entry(name string) namespaces.Namespace {
	l.t.Helper()
	list, err := l.d.Namespaces.List(context.Background(), scope.DefaultTenant)
	if err != nil {
		l.t.Fatal(err)
	}
	for _, n := range list {
		if n.Name == name {
			return n
		}
	}
	return namespaces.Namespace{}
}

// clones asks for clones of the default namespace.
func (l *cloneLab) clones(targets ...map[string]any) (int, any) {
	return l.call("POST", "/ui/namespaces/clone", "default", map[string]any{"targets": targets})
}

// same compares what two namespaces answer to a GET.
func (l *cloneLab) same(path, a, b string) {
	l.t.Helper()
	ca, va := l.call("GET", path, a, nil)
	cb, vb := l.call("GET", path, b, nil)
	if ca != http.StatusOK || cb != http.StatusOK || !reflect.DeepEqual(va, vb) {
		l.t.Errorf("GET %s differs: %s says %d %.300v, %s says %d %.300v", path, a, ca, va, b, cb, vb)
	}
}

// tick returns a moment after every write so far.
func tick() string {
	time.Sleep(3 * time.Millisecond)
	at := bitemporal.Today()
	time.Sleep(3 * time.Millisecond)
	return at
}

// facts is how many facts a namespace has.
func (l *cloneLab) facts(ns string) float64 {
	l.t.Helper()
	_, v := l.call("GET", "/ui/facts?limit=1", ns, nil)
	n, _ := v.(map[string]any)["total"].(float64)
	return n
}

// TestCloning runs every case on one demo database, since seeding it takes most of the time.
func TestCloning(t *testing.T) {
	l := newLab(t)
	for _, c := range []struct {
		name string
		run  func(t *testing.T, l *cloneLab)
	}{{"now and then", cloneNowAndThen}, {"refusals", cloneRefusals}, {"twice", cloneTwice},
		{"stale", cloneLeavesTheStaleBehind}, {"by layer", cloneByLayer}} {
		t.Run(c.name, func(t *testing.T) {
			l.t = t
			c.run(t, l)
		})
	}
}

// cloneNowAndThen clones the demo as it is and as it was before a source was removed.
func cloneNowAndThen(t *testing.T, l *cloneLab) {
	ctx := context.Background()
	before, had := tick(), l.facts("default")
	docs, err := l.d.Docs.List(ctx, documents.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range docs {
		code, v := l.call("DELETE", "/documents/"+d.ID, "default", nil)
		if code != http.StatusOK {
			t.Fatal(code, v)
		}
		if l.facts("default") < had {
			break
		}
	}
	if l.facts("default") >= had {
		t.Fatal("removing sources changed nothing, so the test proves nothing")
	}
	code, v := l.clones(map[string]any{"name": "now", "title": "As it is"},
		map[string]any{"name": "then", "as_of": before})
	if code != http.StatusAccepted || l.entry("now").State != namespaces.Cloning {
		t.Fatal(code, v, l.entry("now"))
	}
	l.work()
	for _, n := range []string{"now", "then"} {
		if e := l.entry(n); e.State != namespaces.Ready || e.ClonedFrom != "default" || e.AsOf == "" {
			t.Fatalf("%s is %+v", n, e)
		}
	}
	for _, path := range []string{"/ui/graph", "/ui/facts?limit=50", "/ui/entities?limit=50", "/ui/summary",
		"/ui/team/members", "/ontology"} {
		l.same(path, "default", "now")
	}
	if n := l.facts("then"); n != had {
		t.Errorf("the clone of before has %v facts, the source had %v", n, had)
	}
	_, now := l.call("GET", "/search?q=customer", "now", nil)
	if hits, _ := json.Marshal(now); len(hits) < 100 {
		t.Errorf("the clone cannot be searched: %s", hits)
	}
	l.apart(ctx)
}

// apart checks that a clone answers for the past as its source does and does not feel the source's changes.
func (l *cloneLab) apart(ctx context.Context) {
	l.t.Helper()
	l.call("POST", "/ui/namespaces", "then", map[string]any{"name": "later"})
	if e := l.entry("later"); e.State != namespaces.Ready {
		l.t.Errorf("a namespace created from a clone is not in the tenant's list: %+v", e)
	}
	st, err := l.d.Knowledge.Store().For(ctx, scope.Scope{Tenant: "default", Namespace: "now"})
	if err != nil {
		l.t.Fatal(err)
	}
	waiting, err := l.d.Extraction.Follow(scope.With(ctx, st.Scope()))
	if err != nil || len(waiting) != 0 {
		l.t.Errorf("the clone reads its documents again: %v %v", waiting, err)
	}
	n := l.facts("default")
	if _, err := st.Delete(ctx, st.Table("assertions"), nil); err != nil {
		l.t.Fatal(err)
	}
	if l.facts("default") != n || l.facts("now") != 0 {
		l.t.Error("deleting in the clone reached the source")
	}
}

// cloneRefusals asks for clones that cannot be made.
func cloneRefusals(t *testing.T, l *cloneLab) {
	l.clones(map[string]any{"name": "taken"})
	l.work()
	l.call("POST", "/ui/namespaces", "default", map[string]any{"name": "empty"})
	many := make([]map[string]any, namespaces.MaxTargets+1)
	for i := range many {
		many[i] = map[string]any{"name": "n" + string(rune('a'+i))}
	}
	for name, c := range map[string]struct {
		code    int
		says    string
		targets []map[string]any
	}{
		"nothing":     {400, "1 to 20", nil},
		"too many":    {400, "1 to 20", many},
		"no name":     {400, "needs a name", []map[string]any{{}}},
		"bad name":    {400, "1-63", []map[string]any{{"name": "no/slash"}}},
		"itself":      {400, "new name", []map[string]any{{"name": "default"}}},
		"twice":       {400, "twice", []map[string]any{{"name": "x"}, {"name": "X "}}},
		"no time":     {400, "ISO-8601", []map[string]any{{"name": "x", "as_of": "last week"}}},
		"future":      {400, "future", []map[string]any{{"name": "x", "as_of": "2999-01-01"}}},
		"before":      {400, "first record", []map[string]any{{"name": "x", "as_of": "2001-01-01"}}},
		"taken":       {409, "already has content", []map[string]any{{"name": "x"}, {"name": "taken"}}},
		"empty is ok": {202, "", []map[string]any{{"name": "empty"}}},
	} {
		code, v := l.clones(c.targets...)
		if raw, _ := json.Marshal(v); code != c.code || !strings.Contains(string(raw), c.says) {
			t.Errorf("%s: %d %.200s", name, code, raw)
		}
	}
	if e := l.entry("x"); e.Name != "" {
		t.Errorf("a refused request left %+v", e)
	}
	if code, v := l.call("POST", "/ui/namespaces/clone", "nobody-used-this", map[string]any{"targets": []any{
		map[string]any{"name": "x"}}}); code != 400 {
		t.Errorf("cloning nothing: %d %v", code, v)
	}
}

// cloneTwice runs a finished job again, and a failed clone again under its name.
func cloneTwice(t *testing.T, l *cloneLab) {
	ctx := context.Background()
	l.clones(map[string]any{"name": "copy"})
	l.work()
	to := scope.Scope{Tenant: scope.DefaultTenant, Namespace: "copy"}
	j, err := l.d.Jobs.Get(ctx, to.Tenant, l.entry("copy").Job)
	if err != nil {
		t.Fatal(err)
	}
	st, err := l.d.Knowledge.Store().For(ctx, to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Delete(ctx, st.Table("assertions"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.d.Namespaces.Copy(ctx, j); err != nil || l.facts("copy") != 0 {
		t.Error("a job that ran twice replaced what was done in the clone", err)
	}
	layers := l.d.Namespaces.Layers
	l.d.Namespaces.Layers = append([]namespaces.Layer{{Name: "broken", Parts: []namespaces.Part{broken{}}}},
		layers...)
	l.clones(map[string]any{"name": "again"})
	l.work()
	if e := l.entry("again"); e.State != namespaces.Failed || !strings.Contains(e.Error, "disk on fire") {
		t.Fatalf("%+v", e)
	}
	l.d.Namespaces.Layers = layers
	if code, v := l.clones(map[string]any{"name": "again"}); code != http.StatusAccepted {
		t.Fatal(code, v)
	}
	l.work()
	if e := l.entry("again"); e.State != namespaces.Ready || l.facts("again") != l.facts("default") {
		t.Errorf("%+v", e)
	}
}

// broken is a part that cannot be cloned.
type broken struct{}

// Name is broken.
func (broken) Name() string { return "broken" }

// First is nothing.
func (broken) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Erase does nothing.
func (broken) Erase(context.Context, scope.Scope) error { return nil }

// Clone fails for good.
func (broken) Clone(context.Context, scope.Scope, scope.Scope, string) (int, error) {
	return 0, jobs.Fatal(errors.New("disk on fire"))
}

// cloneLeavesTheStaleBehind clones a moment at which a file was being read and someone still was on the team.
func cloneLeavesTheStaleBehind(t *testing.T, l *cloneLab) {
	ctx := context.Background()
	in, rv := l.d.Ingest.Store(), l.d.Review.Store()
	if _, err := in.Insert(ctx, in.Table("runs"), store.Row{"id": "run_x", "kind": "upload", "status": "running",
		"started_at": store.Now()}); err != nil {
		t.Fatal(err)
	}
	m, err := l.d.Review.AddMember(ctx, "Robin Leaver", "admin", "", "ana")
	if err != nil {
		t.Fatal(err)
	}
	at := tick()
	if _, err := rv.Update(ctx, review.Members, expr.Eq("id", m["id"]), "", store.Row{"active": false}); err != nil {
		t.Fatal(err)
	}
	l.clones(map[string]any{"name": "stale", "as_of": at})
	l.work()
	to := scope.Scope{Tenant: scope.DefaultTenant, Namespace: "stale"}
	din, _ := in.For(ctx, to)
	drv, _ := rv.For(ctx, to)
	if r, err := din.Get(ctx, din.Table("runs"), "run_x"); err != nil || store.Str(r, "status") != "failed" {
		t.Error("an upload goes on for ever in the clone", r, err)
	}
	if r, err := drv.Get(ctx, review.Members, store.Str(m, "id")); err != nil || r == nil || store.Bool(r, "active") {
		t.Error("someone who left the team is back in a clone of the past", r, err)
	}
}

// documents are the ids of the documents that a scope knew at a moment.
func (l *cloneLab) documents(s scope.Scope, at string) (map[string]bool, error) {
	ctx := store.WithView(scope.With(context.Background(), s), bitemporal.Point{TxAt: at})
	docs, err := l.d.Docs.List(ctx, documents.Query{})
	ids := map[string]bool{}
	for _, d := range docs {
		ids[d.ID] = true
	}
	return ids, err
}

// cloneByLayer clones the knowledge without the documents, and then the documents, and checks that the ids meet.
func cloneByLayer(t *testing.T, l *cloneLab) {
	ctx := context.Background()
	to := scope.Scope{Tenant: scope.DefaultTenant, Namespace: "layered"}
	lower, upper := l.d.Namespaces.Layers[0], l.d.Namespaces.Layers[1]
	at := tick()
	if _, err := upper.Clone(ctx, scope.Default, to, at); err != nil {
		t.Fatal(err)
	}
	known, err := l.documents(to, at)
	if err != nil || len(known) != 0 {
		t.Fatalf("cloning the knowledge brought %d documents, %v", len(known), err)
	}
	if got, want := l.facts("layered"), l.facts("default"); got != want {
		t.Errorf("%v facts, the source has %v", got, want)
	}
	if _, err := lower.Clone(ctx, scope.Default, to, at); err != nil {
		t.Fatal(err)
	}
	source, err := l.documents(scope.Default, at)
	if err != nil {
		t.Fatal(err)
	}
	if known, err = l.documents(to, at); err != nil || !maps.Equal(known, source) {
		t.Errorf("%d documents, the source has %d, %v", len(known), len(source), err)
	}
}
