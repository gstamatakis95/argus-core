// The rule for what belongs to one person: somebody who signed in reaches their own alerts and nobody else's. The
// contract's calls have the same rule (internal/alerts/caller.go).

package rest

import (
	"net/http"
	"net/url"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// ownPaths start the paths of what belongs to one person: their alerts, watches and preferences, and the bell with the
// notifications that alerts send.
var ownPaths = []string{"/ui/team/alerts", "/ui/team/inbox", "/ui/team/notifications", "/ui/team/pulse"}

// ownCaller settles whose alerts a request reaches, names them in its header and returns the member they are. A
// person who signed in, with the host or with a personal token, reaches their own, and is refused when the request
// names somebody else. A machine, and everybody where nobody signs in, says whom it acts for.
func (g *API) ownCaller(r *http.Request, rv *review.Review, member store.Row) (store.Row, error) {
	me, signed := store.Str(member, "name"), member != nil && accessMode() == "members"
	if g.Auth != nil {
		p, err := g.Auth.Authenticate(r.Context(), r.Header)
		if err != nil {
			return nil, status(http.StatusUnauthorized, "%s", err.Error())
		}
		if p.IsPerson() {
			me, signed = p.Subject, true
		}
	}
	if !signed {
		return member, nil
	}
	a, err := g.D.Alerts.For(r.Context(), scoped(r.Context()))
	if err != nil {
		return nil, err
	}
	own, err := a.Own(r.Context(), me, actorOf(r))
	if err != nil {
		return nil, alertErr(err)
	}
	r.Header.Set(actorHeader, url.PathEscape(own))
	return rv.Member(r.Context(), own)
}
