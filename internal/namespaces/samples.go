// Samples: a namespace filled with prepared content by a job, and removed again with everything in it.

package namespaces

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// SampleKind is the kind of the jobs that load a sample.
const SampleKind = "namespace.sample"

// Filler puts a sample into an empty scope. by is the person who asked for it.
type Filler func(ctx context.Context, s scope.Scope, id, by string) error

// samplePayload is what a sample job carries. Its scope is the namespace to fill.
type samplePayload struct {
	Sample string `json:"sample"`
	By     string `json:"by"`
}

// LoadSample starts filling a new namespace of the tenant with a sample. A tenant has one namespace per sample: one
// that is there or being filled is returned as it is, and one that failed is filled again. The name carries random
// letters, so that nothing a process still remembers of a removed one can show up in the next.
func (s *Service) LoadSample(ctx context.Context, tenant, id, title, by string) (Namespace, error) {
	var out Namespace
	err := s.change(ctx, tenant, by, func(ctx context.Context, all map[string]Namespace) error {
		var err error
		out, err = s.enter(ctx, tenant, all, samplePayload{Sample: id, By: by}, title)
		return err
	})
	return out, err
}

// enter puts a sample on the list of a tenant and files the job that loads it.
func (s *Service) enter(ctx context.Context, tenant string, all map[string]Namespace, p samplePayload, title string) (
	Namespace, error) {
	name := p.Sample + "-" + strings.TrimPrefix(textutil.NewID("x"), "x_")[:6]
	for _, n := range all {
		if n.Sample != p.Sample || n.State == Leaving {
			continue
		}
		had, err := s.settle(ctx, tenant, n)
		if err != nil || had.State != Failed {
			return had, err
		}
		name = n.Name
	}
	name, title, err := clean(tenant, name, title)
	if err != nil {
		return Namespace{}, err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return Namespace{}, err
	}
	out := Namespace{Name: name, Title: title, CreatedAt: store.Now(), State: Loading, Sample: p.Sample}
	to := scope.Scope{Tenant: tenant, Namespace: name}
	if out.Job, err = s.Jobs.Enqueue(ctx, to, jobs.Job{Kind: SampleKind, Payload: raw}); err != nil {
		return Namespace{}, err
	}
	all[name] = out
	return out, nil
}

// welcomedKey says in the store of a tenant that Welcome was there.
const welcomedKey = "namespaces.welcomed"

// Welcome loads a sample for a tenant that is new, so that whoever comes first has something to look at beside their
// own empty namespace. It does so once: a sample that somebody deleted does not come back, and a tenant that was used
// before gets none. It tells whether it did.
func (s *Service) Welcome(ctx context.Context, tenant, id, title, by string) (bool, error) {
	st, err := s.home(ctx, tenant)
	if err != nil {
		return false, err
	}
	was, err := st.KVGet(ctx, welcomedKey, nil)
	if err != nil || was != nil {
		return false, err
	}
	did := false
	err = s.change(ctx, tenant, by, func(ctx context.Context, all map[string]Namespace) error {
		if was, err := st.KVGet(ctx, welcomedKey, nil); err != nil || was != nil {
			return err
		}
		used, err := s.used(ctx, st.Scope(), all)
		if err != nil {
			return err
		}
		if !used {
			if _, err := s.enter(ctx, tenant, all, samplePayload{Sample: id, By: by}, title); err != nil {
				return err
			}
			did = true
		}
		return st.KVSet(ctx, welcomedKey, store.Now())
	})
	return did && err == nil, err
}

// used tells whether a tenant has a namespace of its own or anything in the default one.
func (s *Service) used(ctx context.Context, sc scope.Scope, all map[string]Namespace) (bool, error) {
	if len(all) > 0 {
		return true, nil
	}
	parts := slices.Clone(s.Uncloned)
	for _, l := range s.Layers {
		parts = append(parts, l.Parts...)
	}
	for _, p := range parts {
		if at, err := p.First(ctx, sc); err != nil || at != "" {
			return true, err
		}
	}
	return false, nil
}

// Load is the handler of sample jobs. An attempt starts from an empty namespace, whatever an earlier one left.
func (s *Service) Load(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var p samplePayload
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		return nil, jobs.Fatal(err)
	}
	if s.Fill == nil || p.Sample == "" || j.Scope.Namespace == scope.DefaultNamespace {
		return nil, jobs.Fatal(errors.New("a sample needs a name and a namespace of its own"))
	}
	return s.fill(ctx, j, func(ctx context.Context) (any, error) {
		if err := s.erase(ctx, j.Scope); err != nil {
			return nil, err
		}
		return p.Sample, s.Fill(ctx, j.Scope, p.Sample, p.By)
	})
}

// Current is the entry of a scope.
func (s *Service) Current(ctx context.Context, sc scope.Scope) (Namespace, error) {
	list, err := s.List(ctx, sc.Tenant)
	if err != nil {
		return Namespace{}, err
	}
	for _, n := range list {
		if n.Name == sc.Namespace {
			return n, nil
		}
	}
	return Namespace{Name: sc.Namespace, Title: sc.Namespace, State: Ready}, nil
}

// RemoveSample erases a namespace that was made from a sample, with whatever people added to it, and takes it off the
// list. Any other namespace is refused, and so is one that is being cloned. It is marked first, so that no clone of it
// starts any more. It can be asked for again when it fails half way.
func (s *Service) RemoveSample(ctx context.Context, sc scope.Scope, by string) error {
	ctx = store.Live(ctx)
	err := s.change(ctx, sc.Tenant, by, func(ctx context.Context, all map[string]Namespace) error {
		n, err := s.settle(ctx, sc.Tenant, all[sc.Namespace])
		switch {
		case err != nil:
			return err
		case n.Sample == "" || sc.Namespace == scope.DefaultNamespace:
			return fault.Invalid("%s is not a sample: only a sample can be deleted", sc.Namespace)
		case n.State == Loading:
			return fault.Conflict("%s is still being loaded", sc.Namespace)
		}
		if err := s.uncloned(ctx, sc, all); err != nil {
			return err
		}
		n.State = Leaving
		all[sc.Namespace] = n
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.wipe(ctx, sc); err != nil {
		return err
	}
	return s.change(ctx, sc.Tenant, by, func(_ context.Context, all map[string]Namespace) error {
		delete(all, sc.Namespace)
		return nil
	})
}

// uncloned refuses a namespace that a clone is still being made of.
func (s *Service) uncloned(ctx context.Context, sc scope.Scope, all map[string]Namespace) error {
	for _, n := range all {
		if n.ClonedFrom != sc.Namespace {
			continue
		}
		clone, err := s.settle(ctx, sc.Tenant, n)
		if err != nil {
			return err
		}
		if clone.State == Cloning {
			return fault.Conflict("%s is still being cloned into %s", sc.Namespace, n.Name)
		}
	}
	return nil
}

// EraseAll erases every namespace of a tenant that is leaving, those included that somebody wrote into without making
// them first. The default one goes last, since it holds the list. It can be asked for again when it fails half way.
func (s *Service) EraseAll(ctx context.Context, tenant string) error {
	ctx = store.Live(ctx)
	list, err := s.List(ctx, tenant)
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for _, n := range list {
		names[n.Name] = true
	}
	if s.Served != nil {
		served, err := s.Served(ctx)
		if err != nil {
			return err
		}
		for _, sc := range served {
			if sc.Tenant == tenant {
				names[sc.Namespace] = true
			}
		}
	}
	delete(names, scope.DefaultNamespace)
	for _, name := range append(slices.Sorted(maps.Keys(names)), scope.DefaultNamespace) {
		if err := s.wipe(ctx, scope.Scope{Tenant: tenant, Namespace: name}); err != nil {
			return err
		}
	}
	return nil
}

// wipe erases a namespace and tells the others before and after.
func (s *Service) wipe(ctx context.Context, sc scope.Scope) error {
	for _, step := range []func(context.Context, scope.Scope) error{s.Leaving, s.erase, s.Left} {
		if step == nil {
			continue
		}
		if err := step(ctx, sc); err != nil {
			return err
		}
	}
	return nil
}

// erase deletes what every domain holds in a scope.
func (s *Service) erase(ctx context.Context, sc scope.Scope) error {
	parts := s.Uncloned
	for i := len(s.Layers) - 1; i >= 0; i-- {
		parts = append(parts[:len(parts):len(parts)], s.Layers[i].Parts...)
	}
	for _, p := range parts {
		if err := p.Erase(ctx, sc); err != nil {
			return fmt.Errorf("erase %s: %w", p.Name(), err)
		}
	}
	return nil
}
