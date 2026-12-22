// The lab's rules for calls over the domains' contracts, which the workbench and scripts make directly: the API token
// when one is set, and the role of the team member who calls. A deployment with its own Authenticator does not use it.

package gateway

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// rpcPrefix starts the path of every call over a contract.
const rpcPrefix = "/argus."

// errNoPerson is gateway401 for a call over a contract.
var errNoPerson = errors.New("a personal access token is required; ask an admin of this workbench for one")

// GuardRPC checks calls over the domains' contracts before next serves them; any other request passes.
func (g *Gateway) GuardRPC(next http.Handler) http.Handler {
	refuse := connect.NewErrorWriter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, rpcPrefix) {
			if err := g.mayCall(r); err != nil {
				_ = refuse.Write(w, r, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// mayCall says why a call is refused; nil when it may go on.
func (g *Gateway) mayCall(r *http.Request) error {
	s, err := LabScope(r)
	if t, ns := r.Header.Get(rpc.TenantHeader), r.Header.Get(rpc.NamespaceHeader); t != "" || ns != "" {
		s, err = scope.New(t, ns)
	}
	if err != nil {
		return connect.NewError(connect.CodeInvalidArgument, err)
	}
	rv, err := g.D.R(scope.With(r.Context(), s))
	if err != nil {
		return err
	}
	member, enforce, refused := g.whoIs(r.WithContext(scope.With(r.Context(), s)), rv)
	if refused {
		return connect.NewError(connect.CodeUnauthenticated, errNoPerson)
	}
	if g.Token != "" && r.Header.Get("Authorization") != "Bearer "+g.Token {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("missing or wrong bearer token"))
	}
	need := roleFor(access.ActionOf(r.URL.Path))
	if role := store.Str(member, "role"); enforce && review.Rank(role) < review.Rank(need) {
		who, _ := url.QueryUnescape(r.Header.Get("x-ontosvc-actor"))
		return connect.NewError(connect.CodePermissionDenied, errors.New("This needs the "+need+" role. "+
			orDefault(who, "You")+" has the role "+role+": ask an admin to change it."))
	}
	return nil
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
