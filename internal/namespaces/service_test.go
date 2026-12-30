// What a clone may replace: nothing that people put into its target, before or after the clone was asked for.

package namespaces

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// notes is a domain that holds one text per namespace.
type notes struct {
	held map[string]string
	fail error
}

// Name is notes.
func (n *notes) Name() string { return "notes" }

// First is the same day for every namespace that holds something.
func (n *notes) First(_ context.Context, s scope.Scope) (string, error) {
	if n.held[s.Namespace] == "" {
		return "", nil
	}
	return "2026-01-01T00:00:00.000000+00:00", nil
}

// Clone replaces the text of a namespace, and can fail after that.
func (n *notes) Clone(_ context.Context, from, to scope.Scope, _ string) (int, error) {
	n.held[to.Namespace] = n.held[from.Namespace]
	return 1, n.fail
}

// Erase takes the text away.
func (n *notes) Erase(_ context.Context, s scope.Scope) error {
	delete(n.held, s.Namespace)
	return nil
}

// entryOf is the entry of a namespace in the list of its tenant, empty when there is none.
func entryOf(t *testing.T, s *Service, name string) Namespace {
	t.Helper()
	list, err := s.List(t.Context(), scope.DefaultTenant)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range list {
		if n.Name == name {
			return n
		}
	}
	return Namespace{}
}

// TestACloneReplacesNothingOfPeople: content that lands in the target while the clone waits makes the clone fail, also
// when it is asked for again, while what a failed clone left is replaced.
func TestACloneReplacesNothingOfPeople(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, dbtest.Schema(t, registry.Migrations()...), scope.Default,
		registry.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	part := &notes{held: map[string]string{"default": "source"}}
	s := &Service{Home: st, Jobs: mem.New(), Layers: []Layer{{Name: "all", Parts: []Part{part}}}}
	w := &jobs.Worker{Store: s.Jobs, Kinds: []string{JobKind}, Handler: s.Copy,
		Backoff: func(int) time.Duration { return 0 }}
	clone := func(name string) error {
		_, err := s.Clone(ctx, scope.Default, []Target{{Name: name}}, "Ana")
		return err
	}
	entry := func(name string) Namespace { return entryOf(t, s, name) }
	run := func() {
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := clone("copy"); err != nil {
		t.Fatal(err)
	}
	part.held["copy"] = "written meanwhile"
	run()
	if e := entry("copy"); e.State != Failed || !strings.Contains(e.Error, "already has content") {
		t.Errorf("the clone is %+v", e)
	}
	if err := clone("copy"); !errors.Is(err, fault.ErrConflict) || part.held["copy"] != "written meanwhile" {
		t.Errorf("asked again: %v, it holds %q", err, part.held["copy"])
	}
	part.fail = jobs.Fatal(errors.New("disk on fire"))
	if err := clone("again"); err != nil {
		t.Fatal(err)
	}
	run()
	part.fail = nil
	if err := clone("again"); err != nil {
		t.Fatalf("a failed clone cannot be made again: %v", err)
	}
	run()
	if e := entry("again"); e.State != Ready || part.held["again"] != "source" {
		t.Errorf("the second clone is %+v and holds %q", e, part.held["again"])
	}
}

// TestASampleThatIsBeingDeletedIsNotCloned: a delete that fails half way leaves the sample marked, so that no clone of
// it starts and the next delete ends it. A clone whose source is empty by the time it runs fails.
func TestASampleThatIsBeingDeletedIsNotCloned(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, dbtest.Schema(t, registry.Migrations()...), scope.Default,
		registry.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	part, broken := &notes{held: map[string]string{"default": "source"}}, errors.New("disk on fire")
	s := &Service{Home: st, Jobs: mem.New(), Layers: []Layer{{Name: "all", Parts: []Part{part}}}}
	s.Fill = func(_ context.Context, sc scope.Scope, _, _ string) error {
		part.held[sc.Namespace] = "sample"
		return nil
	}
	w := &jobs.Worker{Store: s.Jobs, Kinds: []string{JobKind, SampleKind}, Handler: func(ctx context.Context,
		j jobs.Job) (json.RawMessage, error) {
		if j.Kind == SampleKind {
			return s.Load(ctx, j)
		}
		return s.Copy(ctx, j)
	}}
	run := func() {
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	made, err := s.LoadSample(ctx, scope.DefaultTenant, "moon", "Moon", "Ana")
	if err != nil {
		t.Fatal(err)
	}
	run()
	sc := scope.Scope{Tenant: scope.DefaultTenant, Namespace: made.Name}
	s.Leaving = func(context.Context, scope.Scope) error { return broken }
	if err := s.RemoveSample(ctx, sc, "Ana"); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	if _, err := s.Clone(ctx, sc, []Target{{Name: "copy"}}, "Ana"); !errors.Is(err, fault.ErrInvalid) {
		t.Errorf("cloning a sample that is being deleted gave %v", err)
	}
	if next, err := s.LoadSample(ctx, scope.DefaultTenant, "moon", "Moon", "Ana"); err != nil ||
		next.Name == made.Name {
		t.Errorf("the sample asked for again is %+v, %v", next, err)
	}
	s.Leaving = nil
	if err := s.RemoveSample(ctx, sc, "Ana"); err != nil || part.held[made.Name] != "" {
		t.Errorf("the second delete gave %v and left %q", err, part.held[made.Name])
	}
	run()
	if _, err := s.Clone(ctx, scope.Default, []Target{{Name: "late"}}, "Ana"); err != nil {
		t.Fatal(err)
	}
	delete(part.held, "default")
	run()
	if n, err := s.Current(ctx, scope.Scope{Tenant: scope.DefaultTenant, Namespace: "late"}); err != nil ||
		n.State != Failed {
		t.Errorf("a clone of nothing is %+v, %v", n, err)
	}
}
