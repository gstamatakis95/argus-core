// Package namespaces is the namespaces domain: the list of a tenant's namespaces and cloning one into others, as it is
// known now or as it was known at earlier moments.
//
// The list is one value in the tenant's default namespace, changed under that namespace's write lock. Clone checks and
// reserves every name there and files one job per target. A worker runs Copy, which clones the two layers one after the
// other, documents and then knowledge, each domain replacing what it holds in the target by its part of the source, and
// only then marks the namespace ready. A job that is tried again
// starts over. The domains stay owners of their tables: this package only knows them as Parts.
package namespaces

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	namespacesv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/namespaces/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/namespaces/v1/namespacesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// JobKind is the kind of the jobs that copy a namespace.
const JobKind = "namespace.clone"

// ListKey is where the default namespace of a tenant keeps the list of its namespaces. A clone never carries it.
const ListKey = "namespaces"

// MaxTargets is how many clones one request can make.
const MaxTargets = 20

const maxTitle = 200

// Part is what one domain holds in a namespace.
type Part interface {
	// Name names the domain in errors.
	Name() string
	// First is when the domain first recorded something people put there, as a transaction time. Empty when nothing.
	First(ctx context.Context, s scope.Scope) (string, error)
	// Clone replaces what the domain holds in to by what it had recorded in from by asOf, and counts what it copied.
	Clone(ctx context.Context, from, to scope.Scope, asOf string) (int, error)
	// Erase deletes everything the domain holds in a scope, its history included.
	Erase(ctx context.Context, s scope.Scope) error
}

// Layer is a group of domains that is cloned in one step. The layers do not read each other's rows while they are
// copied and may live in different databases: what ties them together are ids, which a clone never changes.
type Layer struct {
	Name  string
	Parts []Part
}

// Clone replaces what the layer holds in to by what it had recorded in from by asOf, and counts per domain what it
// copied. It can be run without the other layers and repeated.
func (l Layer) Clone(ctx context.Context, from, to scope.Scope, asOf string) (map[string]int, error) {
	copied := map[string]int{}
	for _, part := range l.Parts {
		n, err := part.Clone(ctx, from, to, asOf)
		if err != nil {
			return nil, fmt.Errorf("clone %s: %w", part.Name(), err)
		}
		copied[part.Name()] = n
	}
	return copied, nil
}

// State is whether a namespace can be used.
type State string

const (
	// Ready namespaces can be used.
	Ready State = "ready"
	// Cloning namespaces are being filled with a copy.
	Cloning State = "cloning"
	// Loading namespaces are being filled with a sample.
	Loading State = "loading"
	// Failed namespaces are clones or samples that were given up.
	Failed State = "failed"
	// Leaving namespaces are samples that are being deleted.
	Leaving State = "leaving"
)

// filling tells whether a job is still filling the namespace.
func (s State) filling() bool { return s == Cloning || s == Loading }

// Namespace is one entry of the list. Sample is the id of the sample it was made from, and Edition says which edition
// of it. One that was loaded before samples had editions has none.
type Namespace struct {
	Name       string `json:"name"`
	Title      string `json:"title"`
	CreatedAt  string `json:"created_at,omitempty"`
	State      State  `json:"state,omitempty"`
	ClonedFrom string `json:"cloned_from,omitempty"`
	AsOf       string `json:"as_of,omitempty"`
	ClonedBy   string `json:"cloned_by,omitempty"`
	Sample     string `json:"sample,omitempty"`
	Edition    int    `json:"edition,omitempty"`
	Error      string `json:"error,omitempty"`
	Job        int64  `json:"job,omitempty"`
	Attempt    string `json:"attempt,omitempty"`
}

// Target is one clone to make. An empty AsOf means now.
type Target struct {
	Name  string
	Title string
	AsOf  string
}

// payload is what a clone job carries. Its scope is the target.
type payload struct {
	From string `json:"from"`
	AsOf string `json:"as_of"`
}

// Service is the domain. Home is any store of the registry's schema, which holds the list. Uncloned are the domains
// whose part a clone leaves out, and that are erased with a namespace all the same. Fill puts a sample into an empty
// scope. Served lists the scopes that something was written into, of any tenant. Done, when set, is called once a clone
// or a sample is filled and before it is ready, Leaving before a namespace is erased and Left after it.
type Service struct {
	Home     *store.Store
	Jobs     jobs.Store
	Layers   []Layer
	Uncloned []Part
	Fill     Filler
	Served   func(ctx context.Context) ([]scope.Scope, error)
	Done     func(ctx context.Context, s scope.Scope) error
	Leaving  func(ctx context.Context, s scope.Scope) error
	Left     func(ctx context.Context, s scope.Scope) error

	begun sync.Map // when a namespace that was only written into got its first record, by scope
}

// home is the store that holds a tenant's list.
func (s *Service) home(ctx context.Context, tenant string) (*store.Store, error) {
	sc, err := scope.New(tenant, scope.DefaultNamespace)
	if err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	return s.Home.For(ctx, sc)
}

// read reads a tenant's list by name.
func read(ctx context.Context, st *store.Store) (map[string]Namespace, error) {
	v, err := st.KVGet(ctx, ListKey, nil)
	if err != nil || v == nil {
		return map[string]Namespace{}, err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := map[string]Namespace{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	for name, n := range out {
		n.Name = name
		if n.State == "" {
			n.State = Ready
		}
		out[name] = n
	}
	return out, nil
}

// change edits a tenant's list alone among all processes. Nothing is written when fn fails.
func (s *Service) change(ctx context.Context, tenant, by string, fn func(ctx context.Context,
	all map[string]Namespace) error) error {
	st, err := s.home(ctx, tenant)
	if err != nil {
		return err
	}
	ctx = st.Acting(store.Live(ctx), "human", by, "namespaces", false)
	return st.Settled(ctx, func(ctx context.Context) error {
		all, err := read(ctx, st)
		if err != nil {
			return err
		}
		if err := fn(ctx, all); err != nil {
			return err
		}
		return st.KVSet(ctx, ListKey, store.Normalize(all))
	})
}

// Listed tells whether a scope is one of its tenant's namespaces, as the default one always is.
func (s *Service) Listed(ctx context.Context, sc scope.Scope) (bool, error) {
	if sc.Namespace == scope.DefaultNamespace {
		return true, nil
	}
	st, err := s.home(ctx, sc.Tenant)
	if err != nil {
		return false, err
	}
	all, err := read(store.Live(ctx), st)
	_, ok := all[sc.Namespace]
	return ok, err
}

// written adds the namespaces of a tenant that somebody made by writing into them, such as with a header that names a
// new one, so that nobody has to know their names to find them again. One that holds nothing is left out: it may be
// what a late job left of a namespace that was deleted.
func (s *Service) written(ctx context.Context, tenant string, all map[string]Namespace) error {
	if s.Served == nil {
		return nil
	}
	served, err := s.Served(ctx)
	if err != nil {
		return err
	}
	for _, sc := range served {
		if _, ok := all[sc.Namespace]; ok || sc.Tenant != tenant {
			continue
		}
		at, ok := s.begun.Load(sc)
		if !ok {
			first, err := s.first(ctx, sc)
			if err != nil {
				return err
			}
			if holds, err := s.used(ctx, sc, nil); err != nil {
				return err
			} else if !holds {
				continue
			}
			s.begun.Store(sc, first)
			at = first
		}
		all[sc.Namespace] = Namespace{Name: sc.Namespace, Title: sc.Namespace, CreatedAt: at.(string), State: Ready}
	}
	return nil
}

// List lists a tenant's namespaces, the default one always among them, oldest first. Those that were made by writing
// into them are there too.
func (s *Service) List(ctx context.Context, tenant string) ([]Namespace, error) {
	st, err := s.home(ctx, tenant)
	if err != nil {
		return nil, err
	}
	all, err := read(store.Live(ctx), st)
	if err != nil {
		return nil, err
	}
	if _, ok := all[scope.DefaultNamespace]; !ok {
		all[scope.DefaultNamespace] = Namespace{Name: scope.DefaultNamespace, Title: scope.DefaultNamespace,
			State: Ready}
	}
	if err := s.written(store.Live(ctx), tenant, all); err != nil {
		return nil, err
	}
	out := make([]Namespace, 0, len(all))
	for _, n := range all {
		if n, err = s.settle(ctx, tenant, n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Name == scope.DefaultNamespace) != (b.Name == scope.DefaultNamespace) {
			return a.Name == scope.DefaultNamespace
		}
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt < b.CreatedAt
		}
		return a.Name < b.Name
	})
	return out, nil
}

// settle says whether a namespace being filled still is: its job may have been given up.
func (s *Service) settle(ctx context.Context, tenant string, n Namespace) (Namespace, error) {
	if !n.State.filling() {
		return n, nil
	}
	j, err := s.Jobs.Get(ctx, tenant, n.Job)
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		n.State, n.Error = Failed, "the work on it was lost"
	case err != nil:
		return n, err
	case j.State == jobs.Dead:
		n.State, n.Error = Failed, strings.ReplaceAll(j.LastError, jobs.ErrFatal.Error()+": ", "")
	}
	return n, nil
}

// clean checks a name and gives it a title.
func clean(tenant, name, title string) (string, string, error) {
	name, title = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(title)
	if name == "" {
		return "", "", fault.Invalid("a namespace needs a name")
	}
	if _, err := scope.New(tenant, name); err != nil {
		return "", "", fault.Invalid("%s", err.Error())
	}
	if title == "" {
		title = name
	}
	if r := []rune(title); len(r) > maxTitle {
		title = string(r[:maxTitle])
	}
	return name, title, nil
}

// Create adds an empty namespace. One that exists is left as it is.
func (s *Service) Create(ctx context.Context, tenant, name, title, by string) (Namespace, error) {
	name, title, err := clean(tenant, name, title)
	if err != nil {
		return Namespace{}, err
	}
	var out Namespace
	err = s.change(ctx, tenant, by, func(_ context.Context, all map[string]Namespace) error {
		if _, ok := all[name]; !ok {
			all[name] = Namespace{Name: name, Title: title, CreatedAt: store.Now(), State: Ready}
		}
		out = all[name]
		return nil
	})
	return out, err
}

// Make adds a namespace and fills it at once. Nothing is left of it when that fails.
func (s *Service) Make(ctx context.Context, sc scope.Scope, title, by string, fill func(context.Context) error) (
	Namespace, error) {
	name, title, err := clean(sc.Tenant, sc.Namespace, title)
	if err != nil {
		return Namespace{}, err
	}
	ctx, sc.Namespace = store.Live(ctx), name
	if listed, err := s.Listed(ctx, sc); err != nil || listed {
		return Namespace{}, cmp.Or(err, fault.Conflict("%s exists already: choose a new name", name))
	}
	if err := s.unused(ctx, sc); err != nil {
		return Namespace{}, err
	}
	n, err := s.Create(ctx, sc.Tenant, name, title, by)
	if err != nil {
		return n, err
	}
	if err = fill(scope.With(ctx, sc)); err == nil {
		return n, nil
	}
	ctx = context.WithoutCancel(ctx)
	return n, errors.Join(err, s.wipe(ctx, sc), s.change(ctx, sc.Tenant, by,
		func(_ context.Context, all map[string]Namespace) error {
			delete(all, name)
			return nil
		}))
}

// Clone starts copying a namespace into every target and returns the entries. All targets are accepted or none.
func (s *Service) Clone(ctx context.Context, from scope.Scope, targets []Target, by string) ([]Namespace, error) {
	if len(targets) == 0 || len(targets) > MaxTargets {
		return nil, fault.Invalid("name 1 to %d new namespaces", MaxTargets)
	}
	ctx = store.Live(ctx)
	first, err := s.first(ctx, from)
	if err != nil {
		return nil, err
	}
	if first == "" {
		return nil, fault.Invalid("%s has nothing in it to clone", from.Namespace)
	}
	now, seen := bitemporal.Today(), map[string]bool{}
	for i, t := range targets {
		if targets[i], err = check(from, t, first, now); err != nil {
			return nil, err
		}
		if seen[targets[i].Name] {
			return nil, fault.Invalid("%s is named twice", targets[i].Name)
		}
		seen[targets[i].Name] = true
		if err := s.vacant(ctx, scope.Scope{Tenant: from.Tenant, Namespace: targets[i].Name}); err != nil {
			return nil, err
		}
	}
	return s.reserve(ctx, from, targets, by)
}

// check cleans one target and fixes the moment it is a clone of.
func check(from scope.Scope, t Target, first, now string) (Target, error) {
	name, title, err := clean(from.Tenant, t.Name, t.Title)
	if err != nil {
		return t, err
	}
	if name == scope.DefaultNamespace || name == from.Namespace {
		return t, fault.Invalid("%s cannot be replaced by a clone: choose a new name", name)
	}
	at, err := bitemporal.NormTime(t.AsOf)
	if err != nil {
		return t, fault.Invalid("%s", err.Error())
	}
	switch {
	case at == "":
		at = now
	case len(at) == len("2006-01-02"):
		at += "T00:00:00.000000+00:00"
	}
	if at > now {
		return t, fault.Invalid("%s is in the future", t.AsOf)
	}
	if at < first {
		return t, fault.Invalid("%s had nothing in it at %s: its first record is from %s", from.Namespace, t.AsOf,
			first)
	}
	return Target{Name: name, Title: title, AsOf: at}, nil
}

// first is when anything was first recorded in a scope.
func (s *Service) first(ctx context.Context, sc scope.Scope) (string, error) {
	out := ""
	for _, l := range s.Layers {
		for _, p := range l.Parts {
			at, err := p.First(ctx, sc)
			if err != nil {
				return "", err
			}
			if at != "" && (out == "" || at < out) {
				out = at
			}
		}
	}
	return out, nil
}

// vacant refuses a target that holds something, unless that is what a failed clone left.
func (s *Service) vacant(ctx context.Context, sc scope.Scope) error {
	list, err := s.List(ctx, sc.Tenant)
	if err != nil {
		return err
	}
	for _, n := range list {
		if n.Name == sc.Namespace && n.leftover() {
			return nil
		}
	}
	return s.unused(ctx, sc)
}

// leftover tells whether what a namespace holds is what a failed clone copied. A clone that failed before its first
// attempt copied nothing.
func (n Namespace) leftover() bool {
	return n.State == Failed && n.Attempt != ""
}

// unused refuses a namespace that holds something.
func (s *Service) unused(ctx context.Context, sc scope.Scope) error {
	at, err := s.first(ctx, sc)
	if err == nil && at != "" {
		err = fault.Conflict("%s already has content: choose a new name", sc.Namespace)
	}
	return err
}

// reserve writes the targets into the list and files their jobs. A namespace that is on the list is never a target, not
// even an empty one, since people may have roles on it already. Only what a failed clone left is replaced.
func (s *Service) reserve(ctx context.Context, from scope.Scope, targets []Target, by string) ([]Namespace, error) {
	var out []Namespace
	err := s.change(ctx, from.Tenant, by, func(ctx context.Context, all map[string]Namespace) error {
		out = make([]Namespace, len(targets))
		switch src := all[from.Namespace].State; {
		case src.filling():
			return fault.Invalid("%s is still being filled itself", from.Namespace)
		case src == Leaving:
			return fault.Invalid("%s is being deleted", from.Namespace)
		}
		for i, t := range targets {
			old, err := s.settle(ctx, from.Tenant, all[t.Name])
			if err != nil {
				return err
			}
			if old.State.filling() {
				return fault.Conflict("%s is being filled already", t.Name)
			}
			if old.Name != "" && (old.State != Failed || old.Sample != "") {
				return fault.Conflict("there is a namespace %s already: choose a new name", t.Name)
			}
			out[i] = Namespace{Name: t.Name, Title: t.Title, CreatedAt: store.Now(), State: Cloning,
				ClonedFrom: from.Namespace, AsOf: t.AsOf, ClonedBy: by}
			if old.leftover() {
				out[i].Attempt = old.Attempt
			}
		}
		for i, t := range targets {
			raw, err := json.Marshal(payload{From: from.Namespace, AsOf: t.AsOf})
			if err != nil {
				return err
			}
			to := scope.Scope{Tenant: from.Tenant, Namespace: t.Name}
			if out[i].Job, err = s.Jobs.Enqueue(ctx, to, jobs.Job{Kind: JobKind, Payload: raw}); err != nil {
				return err
			}
			all[t.Name] = out[i]
		}
		return nil
	})
	return out, err
}

// untouched refuses to start filling a namespace that somebody put something in after its clone was asked for. Once an
// attempt began, what is there is the clone's own.
func (s *Service) untouched(ctx context.Context, j jobs.Job) error {
	list, err := s.List(ctx, j.Scope.Tenant)
	if err != nil {
		return err
	}
	for _, n := range list {
		if n.Name != j.Scope.Namespace || n.State != Cloning || n.Job != j.ID || n.Attempt != "" {
			continue
		}
		err := s.unused(ctx, j.Scope)
		if errors.Is(err, fault.ErrConflict) {
			return jobs.Fatal(err)
		}
		return err
	}
	return nil
}

// source reads what a clone job copies: the scope and the moment.
func source(j jobs.Job) (scope.Scope, string, error) {
	var p payload
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		return scope.Scope{}, "", jobs.Fatal(err)
	}
	from, err := scope.New(j.Scope.Tenant, p.From)
	if err != nil || p.AsOf == "" || j.Scope.Namespace == scope.DefaultNamespace || from == j.Scope {
		return from, "", jobs.Fatal(errors.New("a clone needs a source, a moment and a target of its own"))
	}
	return from, p.AsOf, nil
}

// Copy is the handler of clone jobs. It does nothing when the namespace is no longer this job's to fill, so a job that
// runs twice never replaces what people did in a clone that was ready.
func (s *Service) Copy(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	from, asOf, err := source(j)
	if err != nil {
		return nil, err
	}
	if err := s.untouched(ctx, j); err != nil {
		return nil, err
	}
	if first, err := s.first(ctx, from); err != nil {
		return nil, err
	} else if first == "" {
		return nil, jobs.Fatal(fmt.Errorf("%s has nothing in it any more", from.Namespace))
	}
	return s.fill(ctx, j, func(ctx context.Context) (any, error) {
		copied := map[string]map[string]int{}
		for _, l := range s.Layers {
			if copied[l.Name], err = l.Clone(ctx, from, j.Scope, asOf); err != nil {
				return nil, err
			}
		}
		return copied, nil
	})
}

// fill runs the work of a job that fills a namespace, and marks the namespace ready afterwards. It does nothing when
// the namespace is not the job's to fill, and leaves the end to a later attempt when one began meanwhile.
func (s *Service) fill(ctx context.Context, j jobs.Job, work func(ctx context.Context) (any, error)) (json.RawMessage,
	error) {
	attempt := textutil.NewID("try")
	mine, err := s.mark(ctx, j, func(n *Namespace) bool { n.Attempt = attempt; return true })
	if err != nil || !mine {
		return nil, err
	}
	start := time.Now()
	copied, err := work(ctx)
	if err != nil {
		return nil, err
	}
	if s.Done != nil {
		if err := s.Done(ctx, j.Scope); err != nil {
			return nil, err
		}
	}
	mine, err = s.mark(ctx, j, func(n *Namespace) bool {
		if n.Attempt != attempt {
			return false
		}
		n.State, n.Attempt = Ready, ""
		return true
	})
	if err != nil || !mine {
		return nil, err
	}
	return json.Marshal(map[string]any{"copied": copied, "seconds": time.Since(start).Seconds()})
}

// mark changes the entry a job is filling and tells whether it still was the job's.
func (s *Service) mark(ctx context.Context, j jobs.Job, fn func(n *Namespace) bool) (bool, error) {
	mine := false
	err := s.change(ctx, j.Scope.Tenant, "", func(_ context.Context, all map[string]Namespace) error {
		n, ok := all[j.Scope.Namespace]
		if !ok || !n.State.filling() || n.Job != j.ID {
			return nil
		}
		if mine = fn(&n); mine {
			all[j.Scope.Namespace] = n
		}
		return nil
	})
	return mine, err
}

// The NamespacesService handler.

// Handler serves the domain over RPC. The calls about samples are served by internal/rest.
type Handler struct {
	S *Service
}

// The access actions of NamespacesService. Cloning needs the right to edit the namespace that is cloned, as creating
// one does. A clone holds nothing its maker could not read there.

// Calls are the procedures that the domain serves, each with the right it takes.
func (h *Handler) Calls() []rpc.Mount {
	edit, see := access.OntologyEdit, access.WorkspaceRead
	return []rpc.Mount{
		rpc.Call(namespacesv1connect.NamespacesServiceListProcedure, see, h.List),
		rpc.Call(namespacesv1connect.NamespacesServiceCreateProcedure, edit, h.Create),
		rpc.Call(namespacesv1connect.NamespacesServiceCloneProcedure, edit, h.Clone),
	}
}

// list is every namespace of the tenant and the one of the call, once what a call did went well.
func (h *Handler) list(ctx context.Context, sc scope.Scope, err error) (*namespacesv1.ListResponse, error) {
	if err != nil {
		return nil, err
	}
	all, err := h.S.List(ctx, sc.Tenant)
	for i := range all {
		all[i].Attempt, all[i].Job, all[i].Edition = "", 0, 0
	}
	return rpc.As[namespacesv1.ListResponse](map[string]any{"tenant": sc.Tenant, "current": sc.Namespace,
		"namespaces": all}, err)
}

// List lists the namespaces of the tenant.
func (h *Handler) List(ctx context.Context, m *namespacesv1.ListRequest) (*namespacesv1.ListResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	return h.list(ctx, sc, err)
}

// Create adds an empty namespace.
func (h *Handler) Create(ctx context.Context, m *namespacesv1.CreateRequest) (*namespacesv1.ListResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err == nil {
		_, err = h.S.Create(ctx, sc.Tenant, m.GetName(), m.GetTitle(), rpc.By(ctx, m.GetAuthor()).GetId())
	}
	return h.list(ctx, sc, err)
}

// Clone starts copying the scope's namespace.
func (h *Handler) Clone(ctx context.Context, m *namespacesv1.CloneRequest) (*namespacesv1.ListResponse, error) {
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err == nil {
		targets := make([]Target, len(m.GetTargets()))
		for i, t := range m.GetTargets() {
			targets[i] = Target{Name: t.GetName(), Title: t.GetTitle(), AsOf: t.GetAsOf()}
		}
		_, err = h.S.Clone(ctx, sc, targets, rpc.By(ctx, m.GetAuthor()).GetId())
	}
	return h.list(ctx, sc, err)
}

// Samples: a namespace filled with prepared content by a job, and removed again with everything in it.

// SampleKind is the kind of the jobs that load a sample.
const SampleKind = "namespace.sample"

// olderEdition ends the title of a sample once a newer edition of it stands beside it.
const olderEdition = " (older edition)"

// Filler puts a sample into an empty scope. by is the person who asked for it.
type Filler func(ctx context.Context, s scope.Scope, id, by string) error

// samplePayload is what a sample job carries. Its scope is the namespace to fill.
type samplePayload struct {
	Sample  string `json:"sample"`
	Edition int    `json:"edition,omitempty"`
	By      string `json:"by"`
}

// LoadSample starts filling a new namespace of the tenant with a sample. A tenant has one namespace per edition of a
// sample: one that is there or being filled is returned as it is, and one that failed is filled again. The name
// carries random letters, so that nothing a process still remembers of a removed one can show up in the next.
func (s *Service) LoadSample(ctx context.Context, tenant, id string, edition int, title, by string) (
	Namespace, error) {
	var out Namespace
	err := s.change(ctx, tenant, by, func(ctx context.Context, all map[string]Namespace) error {
		var err error
		out, err = s.enter(ctx, tenant, all, samplePayload{Sample: id, Edition: edition, By: by}, title)
		return err
	})
	return out, err
}

// enter puts a sample on the list of a tenant and files the job that loads it. A namespace with an older edition stays
// as it is, and its title says so from then on, because the new one has the same.
func (s *Service) enter(ctx context.Context, tenant string, all map[string]Namespace, p samplePayload, title string) (
	Namespace, error) {
	name := p.Sample + "-" + strings.TrimPrefix(textutil.NewID("x"), "x_")[:6]
	for _, n := range all {
		if n.Sample != p.Sample || n.State == Leaving {
			continue
		}
		had, err := s.settle(ctx, tenant, n)
		switch {
		case err != nil || had.State != Failed && had.Edition == p.Edition:
			return had, err
		case had.State == Failed:
			name = n.Name
		case had.Title == title:
			had.Title += olderEdition
			all[n.Name] = had
		}
	}
	name, title, err := clean(tenant, name, title)
	if err != nil {
		return Namespace{}, err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return Namespace{}, err
	}
	out := Namespace{Name: name, Title: title, CreatedAt: store.Now(), State: Loading, Sample: p.Sample,
		Edition: p.Edition}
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
func (s *Service) Welcome(ctx context.Context, tenant, id string, edition int, title, by string) (bool, error) {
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
			p := samplePayload{Sample: id, Edition: edition, By: by}
			if _, err := s.enter(ctx, tenant, all, p, title); err != nil {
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
	defer s.begun.Delete(sc)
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
