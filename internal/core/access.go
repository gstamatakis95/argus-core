// The access domain in this process: the namespaces it names, and the job that erases a tenant.

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gstamatakis95/argus-core/internal/access/service"
	"github.com/gstamatakis95/argus-core/internal/access/store"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/namespaces"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/ports/blob"
)

// EraseKind is the kind of the jobs that erase a tenant.
const EraseKind = "tenant.erase"

// eraseAttempts is how often erasing a tenant is tried. It waits for the work that still runs there.
const eraseAttempts = 12

// openAccess opens the access domain over the list of namespaces.
func (d *Domains) openAccess(ctx context.Context, o Options) error {
	st, err := store.Open(ctx, o.URL)
	if err != nil {
		return err
	}
	d.accessStore = st
	d.Access = &service.Service{DB: st, Namespaces: namespaceList{d.Namespaces}, Engine: access.Grants{},
		Erase: d.eraseLater, Cfg: service.Config{BootstrapOwners: config.Words("ACCESS_OWNERS"),
			Creators: config.Words("ACCESS_CREATORS"), TrustEmail: config.Words("IDENTITY_TRUST_EMAIL")}}
	d.Review.SetTeam(members{d})
	return nil
}

// namespaceList is the list of namespaces as the access domain names them.
type namespaceList struct{ s *namespaces.Service }

// named is a namespace in the words of the access domain.
func named(n namespaces.Namespace) store.Namespace {
	out := store.Namespace{Name: n.Name, Description: n.Title}
	out.CreatedAt, _ = time.Parse(time.RFC3339Nano, n.CreatedAt)
	return out
}

// List lists the namespaces of a tenant.
func (l namespaceList) List(ctx context.Context, tenant string) ([]store.Namespace, error) {
	ns, err := l.s.List(ctx, tenant)
	out := make([]store.Namespace, len(ns))
	for i, n := range ns {
		out[i] = named(n)
	}
	return out, err
}

// Create adds an empty namespace.
func (l namespaceList) Create(ctx context.Context, tenant, name, title, by string) (store.Namespace, error) {
	n, err := l.s.Create(ctx, tenant, name, title, by)
	return named(n), err
}

// eraseLater files the job that erases a tenant.
func (d *Domains) eraseLater(ctx context.Context, tenant string) error {
	_, err := d.Jobs.Enqueue(ctx, scope.Scope{Tenant: tenant, Namespace: scope.DefaultNamespace},
		jobs.Job{Kind: EraseKind, MaxAttempts: eraseAttempts})
	return err
}

// eraseTenant is the handler of tenant.erase jobs: the queued work of a tenant, everything in its namespaces, the files
// that wait to be read, and last its people and rights. It can start over at any point. What was spent on models stays,
// since the bill for it does.
func (d *Domains) eraseTenant(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	tenant := j.Scope.Tenant
	if tenant == scope.DefaultTenant {
		return nil, jobs.Fatal(errors.New("the default tenant is never erased"))
	}
	if leaving, err := d.Access.Leaving(ctx, tenant); err != nil || !leaving {
		return nil, err
	}
	running, err := d.Jobs.Drop(ctx, tenant, j.ID)
	if err != nil {
		return nil, err
	}
	if running > 0 {
		return nil, fmt.Errorf("%d jobs of %s still run", running, tenant)
	}
	if err := d.Namespaces.EraseAll(ctx, tenant); err != nil {
		return nil, err
	}
	if err := d.eraseFiles(ctx, tenant); err != nil {
		return nil, err
	}
	return nil, d.Access.Forget(ctx, tenant)
}

// eraseFiles deletes the files a tenant dropped that were not read yet.
func (d *Domains) eraseFiles(ctx context.Context, tenant string) error {
	files, err := d.blobs.List(ctx, tenant+"/")
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := d.blobs.Delete(ctx, f.Key); err != nil && !errors.Is(err, blob.ErrNotFound) {
			return err
		}
	}
	return nil
}
