// Package guard asks the access domain about every request, whichever way it comes in: over a contract, over REST or
// from an agent that runs a tool. A request is asked about once per right, in the scope it really works in, and one
// that stays open is asked about again while it runs.
package guard

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// recheck is how often a request that is still running is asked about.
const recheck = 30 * time.Second

// Guard answers for the requests of one process. Again is how often one that stays open is asked about, half a minute
// when zero.
type Guard struct {
	Access *service.Service
	Again  time.Duration
}

// Guard is what the calls over the contracts ask, too.
var (
	_ access.Authenticator = (*Guard)(nil)
	_ access.Authorizer    = (*Guard)(nil)
)

// right is an action on a namespace.
type right struct{ namespace, action string }

// answer is what the access domain said about a right.
type answer struct {
	ok  bool
	why string
}

// request is what is known about one request: who makes it, and what they were asked about.
type request struct {
	header http.Header
	mu     sync.Mutex
	found  *service.Found
	known  map[right]answer
}

// requestKey is the context key of the request.
type requestKey struct{}

// of is the request of a context, nil when it came in without the guard.
func of(ctx context.Context) *request {
	r, _ := ctx.Value(requestKey{}).(*request)
	return r
}

// Wrap has every request of next known to the guard. It refuses nothing itself: who serves a request asks.
func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := &request{header: r.Header.Clone(), known: map[right]answer{}}
		ctx, stop := g.watch(context.WithValue(r.Context(), requestKey{}, req), req)
		defer stop()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Who says who makes the request of a context, in the workspace the request names.
func (g *Guard) Who(ctx context.Context) (service.Found, error) {
	req := of(ctx)
	if req == nil {
		return service.Found{}, connect.NewError(connect.CodeUnauthenticated, errors.New("sign in first"))
	}
	req.mu.Lock()
	defer req.mu.Unlock()
	return g.who(ctx, req)
}

// who is Who for a caller that holds the lock.
func (g *Guard) who(ctx context.Context, req *request) (service.Found, error) {
	if req.found != nil {
		return *req.found, nil
	}
	f, err := g.Access.Find(ctx, req.header)
	if err == nil {
		req.found = &f
	}
	return f, err
}

// May answers whether the request of a context may take an action in a scope, and says why not.
func (g *Guard) May(ctx context.Context, action string, s scope.Scope) (bool, string, error) {
	req := of(ctx)
	if req == nil {
		return false, "sign in first", nil
	}
	req.mu.Lock()
	defer req.mu.Unlock()
	f, err := g.who(ctx, req)
	if err != nil {
		return false, "", err
	}
	if s.Tenant != f.Tenant && action != access.Anyone {
		return false, "you were let in to the workspace " + f.Tenant + ": name another one in the " +
			service.TenantHeader + " header", nil
	}
	k := right{s.Namespace, action}
	if a, ok := req.known[k]; ok {
		return a.ok, a.why, nil
	}
	var a answer
	if a.ok, a.why, err = g.Access.May(ctx, f, s.Namespace, action); err == nil {
		req.known[k] = a
	}
	return a.ok, a.why, err
}

// Enter lets the request of a context into a namespace of its workspace, when it may take an action there. What is
// asked further on goes to the guard too, about the same caller.
func (g *Guard) Enter(ctx context.Context, namespace, action string) (context.Context, service.Found, error) {
	f, err := g.Who(ctx)
	if err != nil {
		return ctx, f, err
	}
	s, err := scope.New(f.Tenant, namespace)
	if err != nil {
		return ctx, f, connect.NewError(connect.CodeInvalidArgument, err)
	}
	ok, why, err := g.May(ctx, action, s)
	if err != nil {
		return ctx, f, err
	}
	if !ok {
		return ctx, f, connect.NewError(connect.CodePermissionDenied, errors.New(why))
	}
	return scope.With(access.WithAuthorizer(access.WithPrincipal(ctx, Principal(f)), g), s), f, nil
}

// Authenticate names the caller to the rest of the program. Somebody who proved who they are is a person, or an agent
// for whom the same holds: what belongs to one of them is out of reach for the others. Whoever runs the program says
// whom they act for.
func (g *Guard) Authenticate(ctx context.Context, _ http.Header) (access.Principal, error) {
	f, err := g.Who(ctx)
	if err != nil {
		return access.Principal{}, err
	}
	return Principal(f), nil
}

// Principal is somebody as the rest of the program sees them.
func Principal(f service.Found) access.Principal {
	p := access.Principal{Subject: f.Name, Kind: f.Kind, Tenant: f.Tenant, Unverified: !f.Signed}
	if !f.Signed && p.Subject == "" {
		p.Subject = "local"
	}
	return p
}

// Check answers for a call.
func (g *Guard) Check(ctx context.Context, _ access.Principal, action string, r access.Resource) (bool, string,
	error) {
	return g.May(ctx, action, scope.Scope{Tenant: r.Tenant, Namespace: r.Namespace})
}

// watch is a context that ends once a request has lost a right it was let in with. An access domain that does not
// answer ends nothing. The caller stops the asking when the request is over.
func (g *Guard) watch(ctx context.Context, req *request) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	every := g.Again
	if every <= 0 {
		every = recheck
	}
	var next *time.Timer
	var mu sync.Mutex
	ask := func() {
		if err := g.still(ctx, req); err != nil {
			cancel(err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() == nil {
			next.Reset(every)
		}
	}
	mu.Lock()
	next = time.AfterFunc(every, ask)
	mu.Unlock()
	return ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		next.Stop()
		cancel(nil)
	}
}

// still asks afresh about every right a request was given, and returns the refusal of the first that is gone.
func (g *Guard) still(ctx context.Context, req *request) error {
	req.mu.Lock()
	defer req.mu.Unlock()
	if req.found == nil {
		return nil
	}
	f, err := g.Access.Find(ctx, req.header)
	if connect.CodeOf(err) == connect.CodeUnauthenticated {
		return err
	}
	if err != nil {
		return nil
	}
	for k, was := range req.known {
		if !was.ok {
			continue
		}
		ok, why, err := g.Access.May(ctx, f, k.namespace, k.action)
		if err == nil && !ok {
			return errors.New(why)
		}
	}
	req.found = &f
	return nil
}
