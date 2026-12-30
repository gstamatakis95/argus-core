// Tests of the samples: loading one through the routes and the job worker, its tour, and deleting it again.

package rest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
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
	code, v := l.call("POST", "/ui/samples", "default", map[string]any{"id": "artemis"})
	if code != http.StatusAccepted {
		l.t.Fatal(code, v)
	}
	return v.(map[string]any)["samples"].([]any)[0].(map[string]any)["namespace"].(string)
}

// TestASampleIsLoadedAndDeleted goes through the life of a sample.
func TestASampleIsLoadedAndDeleted(t *testing.T) {
	l, model := sampleLab(t)
	ns := l.load()
	if e := l.entry(ns); e.State != namespaces.Loading || e.Sample != "artemis" {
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
	if l.facts(ns) < 60 || l.facts("default") != 0 {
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
	want := []string{"**Randy Bresnik**", "**lunar South Pole**", "**no earlier than 2025**", "**April 1, 2026**",
		"**Bob Hines** works for"}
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

// sampleNews checks that whoever loaded the sample finds alerts and one disagreement to settle.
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
	if !slices.ContainsFunc(got.Items, func(x store.Row) bool {
		return strings.Contains(store.Str(x, "title"), "destination low Earth orbit (was lunar South Pole)")
	}) {
		t.Errorf("no alert about the new destination in %d", len(got.Items))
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
	if code, v := l.call("GET", "/search?q=Bresnik", ns, nil); code != http.StatusOK ||
		strings.Contains(fmt.Sprint(v), "Randy Bresnik") {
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
		l.d.Review.Store(), l.d.Alerts.Store(), l.d.Aligner.St, l.d.LiveDocs.Home,
		l.d.Clusters.Home, l.d.Records.Home, l.d.Taxonomies.Home} {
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
	noWorksLeft(t, l, sc)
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

// noWorksLeft checks that what people and rules did is gone too.
func noWorksLeft(t *testing.T, l *cloneLab, sc scope.Scope) {
	t.Helper()
	ctx := context.Background()
	if at, err := l.d.Reasoner.Store.First(ctx, sc); !at.IsZero() || err != nil {
		t.Errorf("statements from %s are left, %v", at, err)
	}
	if sets, err := l.d.Tests.Datasets(ctx, sc); len(sets) != 0 || err != nil {
		t.Errorf("%d datasets are left, %v", len(sets), err)
	}
	if team, err := l.d.Access.Team(ctx, sc.Tenant, sc.Namespace); err != nil ||
		slices.ContainsFunc(team, func(m people.Teammate) bool { return m.Sample }) {
		t.Errorf("made-up people are left in %+v, %v", team, err)
	}
	if _, v := l.call("GET", "/ui/automations", sc.Namespace, nil); strings.Contains(fmt.Sprint(v), "note-new-dates") {
		t.Error("an automation is left")
	}
}

// TestASampleThatFailsIsLoadedAgain breaks the loading half way.
func TestASampleThatFailsIsLoadedAgain(t *testing.T) {
	l, _ := sampleLab(t)
	fill := l.d.Namespaces.Fill
	l.d.Namespaces.Fill = func(ctx context.Context, s scope.Scope, id, by string) error {
		if err := fill(ctx, s, id, by); err != nil {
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

// TestASampleIsNotDeletedUnderItsClone deletes a sample while a clone of it waits, and again once the clone is ready.
func TestASampleIsNotDeletedUnderItsClone(t *testing.T) {
	l, _ := sampleLab(t)
	ns := l.load()
	l.work()
	had := l.facts(ns)
	keep := map[string]any{"targets": []any{map[string]any{"name": "keep"}}}
	if code, v := l.call("POST", "/ui/namespaces/clone", ns, keep); code != http.StatusAccepted {
		t.Fatal(code, v)
	}
	if code, v := l.call("DELETE", "/ui/samples", ns, nil); code != http.StatusConflict {
		t.Errorf("deleting it under its clone gave %d %v", code, v)
	}
	l.work()
	if e := l.entry("keep"); e.State != namespaces.Ready || l.facts("keep") != had {
		t.Errorf("the clone is %+v with %v facts, the sample had %v", e, l.facts("keep"), had)
	}
	if code, v := l.call("DELETE", "/ui/samples", ns, nil); code != http.StatusOK {
		t.Errorf("deleting it after its clone gave %d %v", code, v)
	}
	if l.facts("keep") != had {
		t.Errorf("the clone lost facts with its sample: %v of %v", l.facts("keep"), had)
	}
}

// TestANewWorkspaceHasASample starts a new installation and a used one: only the new one finds the sample, beside an
// empty default namespace, and one that was deleted does not come back.
func TestANewWorkspaceHasASample(t *testing.T) {
	l, _ := sampleLab(t)
	ctx := context.Background()
	welcome := func(want bool) {
		t.Helper()
		if did, err := l.d.Welcome(ctx, scope.DefaultTenant, "reviewer"); err != nil || did != want {
			t.Fatalf("welcomed %v, %v", did, err)
		}
	}
	welcome(true)
	welcome(false)
	l.work()
	list, err := l.d.Namespaces.List(ctx, scope.DefaultTenant)
	if err != nil || len(list) != 2 || list[1].Sample != "artemis" || list[1].State != namespaces.Ready {
		t.Fatalf("%+v, %v", list, err)
	}
	if n := l.facts("default"); n != 0 {
		t.Errorf("%v facts are in the namespace of the user", n)
	}
	if code, v := l.call("DELETE", "/ui/samples", list[1].Name, nil); code != http.StatusOK {
		t.Fatal(code, v)
	}
	welcome(false)

	l, _ = sampleLab(t)
	l.call("POST", "/ui/namespaces", "default", map[string]any{"name": "mine"})
	welcome(false)
}
