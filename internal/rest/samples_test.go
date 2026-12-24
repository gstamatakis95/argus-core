// Tests of the samples: loading one through the routes and the job worker, its tour, and deleting it again.

package rest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/namespaces"
	"github.com/gstamatakis95/argus-core/internal/samples"
)

// sampleLab is an empty workspace whose settings ask for a model at every step, with a model that counts its calls.
func sampleLab(t *testing.T) (*cloneLab, *forbidden) {
	t.Helper()
	model := &forbidden{}
	c := askForModels(t, model, false)
	return &cloneLab{t: t, d: c.d, url: c.srv.URL}, model
}

// load asks for the sample from the default namespace and returns the namespace it goes to.
func (l *cloneLab) load() string {
	l.t.Helper()
	code, v := l.call("POST", "/ui/samples", "default", map[string]any{"id": "saas-calls"})
	if code != http.StatusAccepted {
		l.t.Fatal(code, v)
	}
	return v.(map[string]any)["samples"].([]any)[0].(map[string]any)["namespace"].(string)
}

// TestASampleIsLoadedAndDeleted goes through the life of a sample.
func TestASampleIsLoadedAndDeleted(t *testing.T) {
	l, model := sampleLab(t)
	ns := l.load()
	if e := l.entry(ns); e.State != namespaces.Loading || e.Sample != "saas-calls" {
		t.Fatalf("it starts as %+v", e)
	}
	if code, _ := l.call("DELETE", "/ui/samples", ns, nil); code != http.StatusConflict {
		t.Error("a sample can be deleted while it is loaded:", code)
	}
	if again := l.load(); again != ns {
		t.Error("asked twice, it is loaded twice")
	}
	l.work()
	if e := l.entry(ns); e.State != namespaces.Ready {
		t.Fatalf("%+v", e)
	}
	if l.facts(ns) < 100 || l.facts("default") != 0 {
		t.Errorf("%v facts in the sample, %v beside it", l.facts(ns), l.facts("default"))
	}
	t.Run("the tour", func(t *testing.T) { sampleTour(t, l, ns) })
	t.Run("the news", func(t *testing.T) { sampleNews(t, l, ns) })
	_, w := l.call("GET", "/ask/suggest", ns, nil)
	if why := fmt.Sprint(w.(map[string]any)["writer"]); !strings.Contains(why, "Models are turned off") {
		t.Error("the sample says about its models:", why)
	}
	if n := model.calls.Load(); n != 0 {
		t.Errorf("a model was called %d times", n)
	}
	t.Run("deleting", func(t *testing.T) { sampleGone(t, l, ns) })
}

// sampleTour takes the tour: its questions have the answers it promises.
func sampleTour(t *testing.T, l *cloneLab, ns string) {
	_, v := l.call("GET", "/ui/samples", ns, nil)
	cur, _ := v.(map[string]any)["current"].(map[string]any)
	if cur == nil {
		t.Fatal("no tour in", v)
	}
	want := []string{"**Enterprise**", "**Growth**", "**$499,000**", "**310**", "**Meridian Logistics** uses"}
	for _, x := range cur["tour"].([]any) {
		st := x.(map[string]any)
		if q, ok := st["ask"].(string); ok {
			_, a := l.call("GET", "/ask?q="+url.QueryEscape(q), ns, nil)
			got := fmt.Sprint(a.(map[string]any)["answer"])
			if len(want) == 0 || !strings.Contains(got, want[0]) {
				t.Fatalf("%s: %s, still expected: %v", q, got, want)
			}
			want = want[1:]
		}
	}
	if len(want) > 0 {
		t.Error("no question for", want)
	}
	if _, v := l.call("GET", "/ui/samples", "default", nil); v.(map[string]any)["current"] != nil {
		t.Error("the default namespace has a tour")
	}
}

// sampleNews checks that whoever loaded the sample finds alerts of several kinds and one disagreement to settle.
func sampleNews(t *testing.T, l *cloneLab, ns string) {
	ctx, sc := context.Background(), scope.Scope{Tenant: scope.DefaultTenant, Namespace: ns}
	a, err := l.d.Alerts.For(ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.List(ctx, "reviewer", alerts.ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, x := range got.Items {
		kinds[store.Str(x, "kind")] = true
	}
	if !kinds["expiry"] || !kinds["change"] || !kinds["contradiction"] {
		t.Errorf("alerts of %v", kinds)
	}
	rv, err := l.d.Review.For(ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	if items, err := rv.Items(ctx, "conflict"); err != nil || len(items) != 1 {
		t.Errorf("%d disagreements, %v", len(items), err)
	}
}

// sampleGone deletes the sample: nothing of it is left in any domain, in the search or in the list, and nothing else
// can be deleted that way.
func sampleGone(t *testing.T, l *cloneLab, ns string) {
	sc := scope.Scope{Tenant: scope.DefaultTenant, Namespace: ns}
	l.call("POST", "/ui/namespaces", "default", map[string]any{"name": "mine"})
	for _, other := range []string{"default", "mine"} {
		if code, _ := l.call("DELETE", "/ui/samples", other, nil); code != http.StatusBadRequest {
			t.Errorf("%s can be deleted: %d", other, code)
		}
	}
	if code, v := l.call("DELETE", "/ui/samples", ns, nil); code != http.StatusOK {
		t.Fatal(code, v)
	}
	if e := l.entry(ns); e.Name != "" {
		t.Errorf("%+v is still listed", e)
	}
	nothingLeft(t, l, sc)
	now := kset.Current()
	kset.Install(&kset.Resolver{Deployment: wantModels(true), Namespace: now.Namespace, TTL: now.TTL})
	defer kset.Install(now)
	if code, v := l.call("GET", "/search?q=Juniper", ns, nil); code != http.StatusOK ||
		strings.Contains(fmt.Sprint(v), "Juniper Labs") {
		t.Errorf("the search still finds it: %d %v", code, v)
	}
	if next := l.load(); next == ns {
		t.Error("the next one has the name of the deleted one")
	}
}

// nothingLeft checks that no domain holds anything in a scope.
func nothingLeft(t *testing.T, l *cloneLab, sc scope.Scope) {
	t.Helper()
	ctx := context.Background()
	for _, st := range []*store.Store{l.d.Ingest.Store(), l.d.RegStore, l.d.Knowledge.Store(), l.d.Extraction.St,
		l.d.Review.Store(), l.d.Alerts.Store(), l.d.Aligner.St} {
		here, err := st.For(ctx, sc)
		if err != nil {
			t.Fatal(err)
		}
		if at, err := here.FirstKnown(ctx); at != "" || err != nil {
			t.Errorf("something from %s is left, %v", at, err)
		}
	}
	if at, err := l.d.Settings.Store.First(ctx, sc); !at.IsZero() || err != nil {
		t.Errorf("settings from %s are left, %v", at, err)
	}
	scopes, err := l.d.Search.Scopes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range scopes {
		if s == sc {
			t.Error("the search still follows it")
		}
	}
}

// TestASampleThatFailsIsLoadedAgain breaks the loading half way.
func TestASampleThatFailsIsLoadedAgain(t *testing.T) {
	l, _ := sampleLab(t)
	fill := l.d.Namespaces.Fill
	l.d.Namespaces.Fill = func(ctx context.Context, s scope.Scope, id string, today time.Time, by string) error {
		if err := fill(ctx, s, id, today, by); err != nil {
			return err
		}
		return jobs.Fatal(errors.New("disk on fire"))
	}
	ns := l.load()
	l.work()
	if e := l.entry(ns); e.State != namespaces.Failed || !strings.Contains(e.Error, "disk on fire") {
		t.Fatalf("%+v", e)
	}
	l.d.Namespaces.Fill = fill
	if again := l.load(); again != ns {
		t.Errorf("%s is left behind for %s", ns, again)
	}
	l.work()
	if e := l.entry(ns); e.State != namespaces.Ready {
		t.Fatalf("%+v", e)
	}
	job, err := l.d.Jobs.Get(context.Background(), scope.DefaultTenant, l.entry(ns).Job)
	if err != nil {
		t.Fatal(err)
	}
	n := l.facts(ns)
	if _, err := l.d.Namespaces.Load(context.Background(), job); err != nil || l.facts(ns) != n {
		t.Error("a job that ran twice loaded the sample again", err)
	}
	if code, _ := l.call("POST", "/ui/samples", "default", map[string]any{"id": "no"}); code != http.StatusNotFound {
		t.Error("a sample that does not exist is loaded:", code)
	}
}

// TestSamplesLoadOnAnyDay loads every sample as if it were another day of the year, since the days of its story move
// with the day of loading.
func TestSamplesLoadOnAnyDay(t *testing.T) {
	l, _ := sampleLab(t)
	ctx := context.Background()
	for _, s := range samples.All() {
		for i, day := range []string{"2024-02-29", "2025-03-31", "2025-12-31", "2026-01-01"} {
			today, err := time.Parse(time.DateOnly, day)
			if err != nil {
				t.Fatal(err)
			}
			sc := scope.Scope{Tenant: scope.DefaultTenant, Namespace: fmt.Sprintf("day-%d", i)}
			if err := l.d.Namespaces.Fill(ctx, sc, s.ID, today, "Ana"); err != nil {
				t.Errorf("%s on %s: %v", s.ID, day, err)
			}
			k, err := l.d.Knowledge.For(ctx, sc)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := k.Store().Count(ctx, knowledge.Assertions, nil); err != nil || n < 100 {
				t.Errorf("%s on %s has %d facts, %v", s.ID, day, n, err)
			}
		}
	}
}
