// Tests of the guard: a request without it gets nowhere, the scope and the caller it lets in with, one question per
// right, and a request that stays open and loses its rights.

package guard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-core/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-core/internal/access/service"
	"github.com/gstamatakis95/argus-core/internal/access/store"
	"github.com/gstamatakis95/argus-core/internal/access/store/storetest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// asked is an engine that counts what it is asked.
type asked struct {
	access.Grants
	n int
}

// Decide counts and answers as core does.
func (a *asked) Decide(ctx context.Context, q access.Question) (access.Decision, error) {
	a.n++
	return a.Grants.Decide(ctx, q)
}

// spaces is a workspace with any namespace.
type spaces struct{}

// List is the default namespace.
func (spaces) List(context.Context, string) ([]store.Namespace, error) {
	return []store.Namespace{{Name: "default"}, {Name: "lab"}}, nil
}

// Create makes nothing.
func (spaces) Create(context.Context, string, string, string, string) (store.Namespace, error) {
	return store.Namespace{}, nil
}

// lab is a guard, what its engine was asked, and the token and the id of an agent who reads one namespace.
func lab(t *testing.T, db store.Store) (*Guard, *asked, string, string) {
	t.Helper()
	e := &asked{}
	s := &service.Service{DB: db, Engine: e, Namespaces: spaces{},
		Operator: func(h http.Header) bool { return h.Get("Authorization") == "" }}
	out, err := s.AddMember(t.Context(), connect.NewRequest(&accessv1.AddMemberRequest{Tenant: "default",
		Name: "Scout", Kind: "agent", Role: "member", Grants: []*accessv1.NamespaceGrant{{Namespace: "lab",
			Role: "viewer"}}}))
	if err != nil {
		t.Fatal(err)
	}
	return &Guard{Access: s, Again: 20 * time.Millisecond}, e, out.Msg.GetToken(), out.Msg.GetMember().GetUser().GetId()
}

// through runs fn inside a request that comes with a token.
func through(g *Guard, token string, fn func(ctx context.Context)) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	g.Wrap(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { fn(r.Context()) })).
		ServeHTTP(httptest.NewRecorder(), r)
}

// TestEnter lets a caller into the namespace they have a role on, and tells the rest of the program who and where.
func TestEnter(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		g, e, token, _ := lab(t, db)
		if _, _, err := g.Enter(t.Context(), "lab", access.OntologyRead); connect.CodeOf(err) !=
			connect.CodeUnauthenticated {
			t.Errorf("without the guard: %v", err)
		}
		through(g, token, func(ctx context.Context) {
			in, who, err := g.Enter(ctx, "lab", access.OntologyRead)
			p, _ := access.PrincipalOf(in)
			if err != nil || who.Name != "Scout" || p.Subject != "Scout" || p.Unverified ||
				scope.Of(in) != (scope.Scope{Tenant: "default", Namespace: "lab"}) {
				t.Fatalf("%+v %+v %v %v", who, p, scope.Of(in), err)
			}
			n := e.n
			lab := access.Resource{Tenant: "default", Namespace: "lab"}
			for range 3 {
				if ok, _, err := access.May(in, access.OntologyRead, lab); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			if e.n != n {
				t.Errorf("one right was asked about %d more times", e.n-n)
			}
			for _, r := range []access.Resource{{Tenant: "default", Namespace: "other"}, {Tenant: "acme",
				Namespace: "lab"}} {
				if ok, why, err := access.May(in, access.OntologyRead, r); err != nil || ok || why == "" {
					t.Errorf("%v: %v %q %v", r, ok, why, err)
				}
			}
			_, _, err = g.Enter(ctx, "No Name", access.OntologyRead)
			if connect.CodeOf(err) != connect.CodeInvalidArgument {
				t.Errorf("a bad name: %v", err)
			}
			_, _, err = g.Enter(ctx, "lab", access.ReviewDecide)
			if connect.CodeOf(err) != connect.CodePermissionDenied {
				t.Errorf("a right they have not got: %v", err)
			}
		})
		through(g, "argus_0_0", func(ctx context.Context) {
			if _, _, err := g.Enter(ctx, "lab", access.Anyone); connect.CodeOf(err) != connect.CodeUnauthenticated {
				t.Errorf("a wrong token: %v", err)
			}
		})
		through(g, "", func(ctx context.Context) {
			if p, err := g.Authenticate(ctx, nil); err != nil || p.Subject != "local" || !p.Unverified {
				t.Errorf("whoever runs the program is %+v, %v", p, err)
			}
		})
	})
}

// TestAnOpenRequestEnds removes somebody while a request of theirs goes on, which ends it. Without that it goes on.
func TestAnOpenRequestEnds(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store) {
		g, _, token, id := lab(t, db)
		through(g, token, func(ctx context.Context) {
			if _, _, err := g.Enter(ctx, "lab", access.OntologyRead); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ctx.Done():
				t.Fatalf("it ended by itself: %v", context.Cause(ctx))
			case <-time.After(5 * g.Again):
			}
			if _, err := g.Access.RemoveMember(t.Context(), connect.NewRequest(&accessv1.RemoveMemberRequest{
				Tenant: "default", UserId: id})); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
				t.Error("it goes on")
			}
		})
	})
}
