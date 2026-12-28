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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// JobKind is the kind of the jobs that copy a namespace.
const JobKind = "namespace.clone"

// ListKey is where the default namespace of a tenant keeps the list of its namespaces. A clone never carries it.
const ListKey = "namespaces"

// MaxTargets is how many clones one request can make.
const MaxTargets = 20

const maxTitle = 200

var (
	// ErrInvalid is returned for a request that cannot be served as asked.
	ErrInvalid = errors.New("invalid")
	// ErrTaken is returned when a target already holds something.
	ErrTaken = errors.New("taken")
)

// refused is a refusal a person can read.
type refused struct {
	kind error
	msg  string
}

// Error returns the message.
func (r *refused) Error() string { return r.msg }

// Unwrap returns the kind of refusal.
func (r *refused) Unwrap() error { return r.kind }

// refuse makes a refusal.
func refuse(kind error, format string, args ...any) error {
	return &refused{kind, fmt.Sprintf(format, args...)}
}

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

// Namespace is one entry of the list. Sample is the id of the sample it was made from.
type Namespace struct {
	Name       string `json:"name"`
	Title      string `json:"title"`
	CreatedAt  string `json:"created_at,omitempty"`
	State      State  `json:"state,omitempty"`
	ClonedFrom string `json:"cloned_from,omitempty"`
	AsOf       string `json:"as_of,omitempty"`
	ClonedBy   string `json:"cloned_by,omitempty"`
	Sample     string `json:"sample,omitempty"`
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
}

// home is the store that holds a tenant's list.
func (s *Service) home(ctx context.Context, tenant string) (*store.Store, error) {
	sc, err := scope.New(tenant, scope.DefaultNamespace)
	if err != nil {
		return nil, refuse(ErrInvalid, "%s", err.Error())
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

// List lists a tenant's namespaces, the default one always among them, oldest first.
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
		return "", "", refuse(ErrInvalid, "a namespace needs a name")
	}
	if _, err := scope.New(tenant, name); err != nil {
		return "", "", refuse(ErrInvalid, "%s", err.Error())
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

// Clone starts copying a namespace into every target and returns the entries. All targets are accepted or none.
func (s *Service) Clone(ctx context.Context, from scope.Scope, targets []Target, by string) ([]Namespace, error) {
	if len(targets) == 0 || len(targets) > MaxTargets {
		return nil, refuse(ErrInvalid, "name 1 to %d new namespaces", MaxTargets)
	}
	ctx = store.Live(ctx)
	first, err := s.first(ctx, from)
	if err != nil {
		return nil, err
	}
	if first == "" {
		return nil, refuse(ErrInvalid, "%s has nothing in it to clone", from.Namespace)
	}
	now, seen := bitemporal.Today(), map[string]bool{}
	for i, t := range targets {
		if targets[i], err = check(from, t, first, now); err != nil {
			return nil, err
		}
		if seen[targets[i].Name] {
			return nil, refuse(ErrInvalid, "%s is named twice", targets[i].Name)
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
		return t, refuse(ErrInvalid, "%s cannot be replaced by a clone: choose a new name", name)
	}
	at, err := bitemporal.NormTime(t.AsOf)
	if err != nil {
		return t, refuse(ErrInvalid, "%s", err.Error())
	}
	switch {
	case at == "":
		at = now
	case len(at) == len("2006-01-02"):
		at += "T00:00:00.000000+00:00"
	}
	if at > now {
		return t, refuse(ErrInvalid, "%s is in the future", t.AsOf)
	}
	if at < first {
		return t, refuse(ErrInvalid, "%s had nothing in it at %s: its first record is from %s", from.Namespace, t.AsOf,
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
		err = refuse(ErrTaken, "%s already has content: choose a new name", sc.Namespace)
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
			return refuse(ErrInvalid, "%s is still being filled itself", from.Namespace)
		case src == Leaving:
			return refuse(ErrInvalid, "%s is being deleted", from.Namespace)
		}
		for i, t := range targets {
			old, err := s.settle(ctx, from.Tenant, all[t.Name])
			if err != nil {
				return err
			}
			if old.State.filling() {
				return refuse(ErrTaken, "%s is being filled already", t.Name)
			}
			if old.Name != "" && (old.State != Failed || old.Sample != "") {
				return refuse(ErrTaken, "there is a namespace %s already: choose a new name", t.Name)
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
		if errors.Is(err, ErrTaken) {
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
