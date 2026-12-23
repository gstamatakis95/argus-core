// The rule for what belongs to one person: somebody who signed in reaches their own alerts and nobody else's. The
// contract's calls have the same rule (internal/alerts/caller.go).

package rest

import (
	"cmp"
	"net/http"
	"net/url"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/alerts"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// ownPaths start the paths of what belongs to one person: their alerts, watches and preferences, and the bell with the
// notifications that alerts send.
var ownPaths = []string{"/ui/team/alerts", "/ui/team/inbox", "/ui/team/notifications", "/ui/team/pulse"}

// ownCaller settles whose alerts a request reaches, names them in its header and returns the member they are. A
// person who signed in, with the host or with a personal token, reaches their own, and is refused when the request
// names somebody else. A machine, and everybody where nobody signs in, says whom it acts for.
func (g *API) ownCaller(r *http.Request, rv *review.Review, member store.Row) (store.Row, error) {
	own, signed := store.Str(member, "name"), member != nil && accessMode() == "members"
	if g.Auth != nil {
		p, err := g.principal(r)
		if err != nil {
			return nil, err
		}
		if p.IsPerson() {
			own, signed = strings.TrimSpace(p.Subject), true
			if member, err = rv.Member(r.Context(), own); err != nil {
				return nil, err
			}
			own = cmp.Or(store.Str(member, "name"), own)
		}
	}
	if !signed {
		return member, nil
	}
	if err := alerts.OwnOnly(own, actorOf(r)); err != nil {
		return nil, alertErr(err)
	}
	r.Header.Set(actorHeader, url.PathEscape(own))
	return member, nil
}

// principal is who the host says makes a request, who may not work in the tenant of another.
func (g *API) principal(r *http.Request) (access.Principal, error) {
	p, err := g.Auth.Authenticate(r.Context(), r.Header)
	if err != nil {
		return p, status(http.StatusUnauthorized, "%s", err.Error())
	}
	if p.Tenant != "" && p.Tenant != scope.Of(r.Context()).Tenant {
		return p, status(http.StatusForbidden, "tenant is not the caller's")
	}
	return p, nil
}
