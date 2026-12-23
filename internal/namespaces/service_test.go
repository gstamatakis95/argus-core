// What a clone may replace: nothing that people put into its target, before or after the clone was asked for.

package namespaces

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs/mem"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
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

// TestACloneReplacesNothingOfPeople: content that lands in the target while the clone waits makes the clone fail, also
// when it is asked for again, while what a failed clone left is replaced.
func TestACloneReplacesNothingOfPeople(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, dbtest.Schema(t, store.Migrations()), scope.Default)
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
	entry := func(name string) Namespace {
		list, err := s.List(ctx, scope.DefaultTenant)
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
	if err := clone("copy"); !errors.Is(err, ErrTaken) || part.held["copy"] != "written meanwhile" {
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
