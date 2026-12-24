// Tests of the relay on every store: only the newest change of a grant arrives, a failed one waits.

package follow

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/access/store"
	"github.com/gstamatakis95/argus-core/internal/access/store/storetest"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// copied records what arrives.
type copied struct {
	puts, deletes []string
	broken        bool
	failed        int
}

// Put records the first action of a grant.
func (f *copied) Put(_ context.Context, tenant string, g access.Grant, _ string) (string, error) {
	if f.broken {
		f.failed++
		return "", errors.New("throttled")
	}
	f.puts = append(f.puts, g.Actions[0])
	return "copy-" + tenant + "-" + g.ID, nil
}

// Delete records the id.
func (f *copied) Delete(_ context.Context, id string) error {
	f.deletes = append(f.deletes, id)
	return nil
}

// left checks how many changes wait.
func left(t *testing.T, r Relay, want int) {
	t.Helper()
	if n, age, err := r.DB.Waiting(t.Context()); err != nil || n != want || age < 0 {
		t.Fatalf("%d wait for %f s, want %d, err %v", n, age, want, err)
	}
	if err := r.Gauges(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// put gives ann a role with one action on a namespace.
func put(t *testing.T, db store.Store, ns, action string) {
	t.Helper()
	storetest.In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
		_, err := tx.PutGrant(ctx, "acme", store.Grant{Grant: access.Grant{ID: "g-" + ns, SubjectKind: "user",
			SubjectID: "ann", Role: "editor", Namespace: ns, Actions: []string{action}}})
		return err
	})
}

// TestRelay sends the newest change of each grant, and waits after a failure.
func TestRelay(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		db.Follow()
		storetest.Workspace(t, db, "acme")
		put(t, db, "one", "old")
		put(t, db, "one", "new")
		put(t, db, "two", "other")
		f := &copied{}
		r := Relay{DB: db, To: f}
		left(t, r, 3)
		if n, err := r.Once(t.Context()); err != nil || n != 2 || slices.Contains(f.puts, "old") {
			t.Fatalf("%d arrived, %v, err %v", n, f.puts, err)
		}
		left(t, r, 0)
		storetest.In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
			return tx.DeleteNamespaceGrant(ctx, "acme", "g-one")
		})
		if _, err := r.Once(t.Context()); err != nil || !slices.Equal(f.deletes, []string{"copy-acme-g-one"}) {
			t.Fatalf("deleted %v, err %v", f.deletes, err)
		}
		put(t, db, "three", "more")
		f.broken = true
		for range 2 {
			if n, err := r.Once(t.Context()); err != nil || n != 0 || f.failed != 1 {
				t.Fatalf("%d arrived, %d failed, err %v", n, f.failed, err)
			}
		}
		left(t, r, 1)
	})
}
