// The lab's rules for calls over the domains' contracts, which the workbench and scripts make directly: the API token
// when one is set, and the role of the team member who calls. A deployment with its own Authenticator does not use it.

package rest

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// rpcPrefix starts the path of every call over a contract.
const rpcPrefix = "/argus."

// errNoPerson is refuse401 for a call over a contract.
var errNoPerson = errors.New("a personal access token is required, ask an admin of this workbench for one")

// accessPrefix starts the path of the calls about people and rights. That domain finds out itself who calls, and may
// be asked what somebody can do before they can do anything.
const accessPrefix = rpcPrefix + "access."

// GuardRPC checks calls over the domains' contracts before next serves them, and tells the handlers when the caller may
// only read, which member signed in and in which scope that was checked. Any other request passes.
func (g *API) GuardRPC(next http.Handler) http.Handler {
	refuse := connect.NewErrorWriter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, rpcPrefix) && !strings.HasPrefix(r.URL.Path, accessPrefix) {
			s, err := rpc.HeaderScope(r.Header)
			if err != nil {
				_ = refuse.Write(w, r, err)
				return
			}
			member, err := g.mayCall(r, s, access.ActionOf(r.URL.Path))
			if err != nil {
				_ = refuse.Write(w, r, err)
				return
			}
			r = r.WithContext(g.checked(r.Context(), member, s))
		}
		next.ServeHTTP(w, r)
	})
}

// checked tells the handlers of a call about the caller it checked in a scope: that they may only read, and who they
// are when they signed in and did not just say so. When people sign in, a call keeps to the scope its caller was
// checked in, since another has a team of its own. Only a program with the API token may name others in its messages.
func (g *API) checked(ctx context.Context, member store.Row, s scope.Scope) context.Context {
	if accessMode() == "members" && (member != nil || g.Token == "") {
		ctx = rpc.WithPin(ctx, s)
	}
	if member == nil {
		return ctx
	}
	if review.Rank(store.Str(member, "role")) < review.Rank("curator") {
		ctx = alerts.WithReader(ctx)
	}
	if accessMode() == "members" {
		ctx = rpc.WithMember(ctx, byRole(store.Str(member, "role")))
		ctx = alerts.WithMember(ctx, store.Str(member, "name"), s)
	}
	return ctx
}

// GuardTools checks a request to the agent tools as a call that asks is checked, in the scope its context carries. A
// member who signed in is named on the request, whatever name it came with.
func (g *API) GuardTools(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		member, err := g.mayCall(r, scope.Of(r.Context()), access.AskQuery)
		if err == nil {
			if member != nil {
				r.Header.Set(actorHeader, url.PathEscape(store.Str(member, "name")))
			}
			next.ServeHTTP(w, r)
			return
		}
		code, says := http.StatusInternalServerError, "the caller could not be checked"
		if e := new(connect.Error); errors.As(err, &e) {
			code, says = http.StatusUnauthorized, e.Message()
			if e.Code() == connect.CodePermissionDenied {
				code = http.StatusForbidden
			}
		}
		writeJSON(w, code, detail(says))
	})
}

// mayCall says why somebody may not take an action in a scope, nil when they may, and which member they are, nil when
// they are none.
func (g *API) mayCall(r *http.Request, s scope.Scope, action string) (store.Row, error) {
	rv, err := g.d.ReviewIn(scope.With(r.Context(), s))
	if err != nil {
		return nil, err
	}
	member, enforce, err := g.whoIs(r.WithContext(scope.With(r.Context(), s)), rv)
	if errors.Is(err, errNoPerson) {
		return nil, connect.NewError(connect.CodeUnauthenticated, errNoPerson)
	}
	if err != nil {
		return nil, err
	}
	if g.Token != "" && r.Header.Get("Authorization") != "Bearer "+g.Token {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("missing or wrong bearer token"))
	}
	need, role := roleFor(action), store.Str(member, "role")
	if enforce && review.Rank(role) < review.Rank(need) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("This needs the "+need+" role. "+
			cmp.Or(actorOf(r), "You")+" has the role "+role+": ask an admin to change it."))
	}
	return member, nil
}

// roleFor is the least role for an action: everybody reads and asks, and changes to the ontology need a steward.
func roleFor(action string) string {
	switch {
	case strings.HasSuffix(action, ".read"), strings.HasSuffix(action, ".query"):
		return "viewer"
	case strings.HasPrefix(action, "ontology."), strings.HasPrefix(action, "settings."):
		return "steward"
	}
	return "curator"
}

// byRole lets a member of the team do what their role allows.
type byRole string

// Check compares the role with the least one the action needs.
func (b byRole) Check(_ context.Context, _ access.Principal, action string, _ access.Resource) (bool, string, error) {
	need := roleFor(action)
	return review.Rank(string(b)) >= review.Rank(need), "this needs the " + need + " role", nil
}
