// Deleting a workspace: everything in its namespaces goes, and nothing of another.

package core

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
)

// furnish makes a workspace with two namespaces that each hold a thing people did, and a file that waits.
func furnish(ctx context.Context, d *Domains, files blob.Store, tenant string) error {
	if _, err := d.Access.CreateWorkspace(ctx, connect.NewRequest(&accessv1.CreateWorkspaceRequest{Id: tenant,
		Name: tenant})); err != nil {
		return err
	}
	if _, err := d.Access.CreateNamespace(ctx, connect.NewRequest(&accessv1.CreateNamespaceRequest{Tenant: tenant,
		Name: "side"})); err != nil {
		return err
	}
	for _, ns := range []string{scope.DefaultNamespace, "side"} {
		s := scope.Scope{Tenant: tenant, Namespace: ns}
		rv, err := d.Review.For(ctx, s)
		if err != nil {
			return err
		}
		if _, err := rv.SaveView(scope.With(ctx, s), "Mine", "queue", map[string]any{}, false, "Ann"); err != nil {
			return err
		}
		if _, err := d.Jobs.Enqueue(ctx, s, jobs.Job{Kind: "other"}); err != nil {
			return err
		}
	}
	_, err := files.Put(ctx, tenant+"/default/file", strings.NewReader("text"), "text/plain")
	return err
}

// stillThere checks that all of a workspace is kept, or none of it.
func stillThere(ctx context.Context, t *testing.T, d *Domains, files blob.Store, tenant string, kept bool) {
	t.Helper()
	left, err := files.List(ctx, tenant+"/")
	if err != nil || len(left) > 0 != kept {
		t.Errorf("%s has %d files, %v", tenant, len(left), err)
	}
	for _, ns := range []string{scope.DefaultNamespace, "side"} {
		st, err := d.Review.Store().For(ctx, scope.Scope{Tenant: tenant, Namespace: ns})
		if err != nil {
			t.Fatal(err)
		}
		if first, err := st.FirstKnown(ctx); err != nil || (first != "") != kept {
			t.Errorf("%s/%s was first written at %q, %v", tenant, ns, first, err)
		}
	}
	me, err := d.Access.Me(ctx, connect.NewRequest(&accessv1.MeRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(me.Msg.GetWorkspaces(), func(w *accessv1.Workspace) bool {
		return w.GetId() == tenant
	}) != kept {
		t.Errorf("%s is listed: %v", tenant, !kept)
	}
}

// TestADeletedWorkspaceIsErased deletes one of two workspaces that hold the same. The jobs of the other one stay: the
// two that furnish files, and the one that loads its sample.
func TestADeletedWorkspaceIsErased(t *testing.T) {
	ctx, files := context.Background(), blob.NewMemory()
	d, err := Open(ctx, Options{URL: dbtest.Database(t), Blobs: files})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.Access.Operator = func(http.Header) bool { return true }
	for _, tenant := range []string{"acme", "globex"} {
		if err := furnish(ctx, d, files, tenant); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Access.DeleteWorkspace(ctx, connect.NewRequest(&accessv1.DeleteWorkspaceRequest{Tenant: "acme",
		Confirm: "acme"})); err != nil {
		t.Fatal(err)
	}
	w := &jobs.Worker{Store: d.Jobs, Kinds: []string{EraseKind}, Handler: d.Run}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for tenant, kept := range map[string]bool{"acme": false, "globex": true} {
		stillThere(ctx, t, d, files, tenant, kept)
	}
	if stats, err := d.Jobs.Stats(ctx); err != nil || stats[jobs.Ready].Depth != 3 {
		t.Errorf("%+v jobs are left, %v", stats, err)
	}
}
