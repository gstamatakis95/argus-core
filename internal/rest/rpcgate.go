// The lab's rules for calls over the domains' contracts, which the workbench and scripts make directly: the API token
// when one is set, and the role of the team member who calls. A deployment with its own Authenticator does not use it.

package rest

import (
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

// GuardRPC checks calls over the domains' contracts before next serves them, and tells the handlers when the caller may
// only read. Any other request passes.
func (g *API) GuardRPC(next http.Handler) http.Handler {
	refuse := connect.NewErrorWriter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, rpcPrefix) {
			s, err := callScope(r)
			if err != nil {
				_ = refuse.Write(w, r, err)
				return
			}
			reader, err := g.mayCall(r, s, access.ActionOf(r.URL.Path))
			if err != nil {
				_ = refuse.Write(w, r, err)
				return
			}
			if reader {
				r = r.WithContext(alerts.WithReader(r.Context()))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// GuardTools checks a request to the agent tools as a call that asks is checked, in the scope its context carries.
func (g *API) GuardTools(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := g.mayCall(r, scoped(r.Context()), access.AskQuery)
		if err == nil {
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

// callScope is the scope a call over a contract names in its headers.
func callScope(r *http.Request) (scope.Scope, error) {
	s, err := LabScope(r)
	if t, ns := r.Header.Get(rpc.TenantHeader), r.Header.Get(rpc.NamespaceHeader); t != "" || ns != "" {
		s, err = scope.New(t, ns)
	}
	if err != nil {
		return s, connect.NewError(connect.CodeInvalidArgument, err)
	}
	return s, nil
}

// mayCall says why somebody may not take an action in a scope, nil when they may, and whether they may only read.
func (g *API) mayCall(r *http.Request, s scope.Scope, action string) (bool, error) {
	rv, err := g.D.R(scope.With(r.Context(), s))
	if err != nil {
		return false, err
	}
	member, enforce, err := g.whoIs(r.WithContext(scope.With(r.Context(), s)), rv)
	if errors.Is(err, errNoPerson) {
		return false, connect.NewError(connect.CodeUnauthenticated, errNoPerson)
	}
	if err != nil {
		return false, err
	}
	if g.Token != "" && r.Header.Get("Authorization") != "Bearer "+g.Token {
		return false, connect.NewError(connect.CodeUnauthenticated, errors.New("missing or wrong bearer token"))
	}
	need, role := roleFor(action), store.Str(member, "role")
	if enforce && review.Rank(role) < review.Rank(need) {
		who, _ := url.QueryUnescape(r.Header.Get("x-argus-actor"))
		return false, connect.NewError(connect.CodePermissionDenied, errors.New("This needs the "+need+" role. "+
			orDefault(who, "You")+" has the role "+role+": ask an admin to change it."))
	}
	return enforce && review.Rank(role) < review.Rank("curator"), nil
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
