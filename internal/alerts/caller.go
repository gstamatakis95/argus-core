// Whose alerts a call reaches. A person who signed in reaches their own and nobody else's: naming another member is
// refused. A machine says whom it acts for, and so does everybody where nobody signs in, as on one machine.

package alerts

import (
	"context"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// ownOnly is the refusal of somebody else's alerts.
const ownOnly = "You can read and change only your own alerts, watches and preferences."

// memberKey is the context key of the member of the team who signed in.
type memberKey struct{}

// signedMember is a member who signed in to the team of a scope.
type signedMember struct {
	name string
	in   scope.Scope
}

// WithMember returns a context whose caller signed in as a member of the team of a scope, for a host that knows its
// callers and has no Authenticator.
func WithMember(ctx context.Context, name string, in scope.Scope) context.Context {
	return context.WithValue(ctx, memberKey{}, signedMember{name, in})
}

// signedIn is the person who signed in, and false when the caller is a machine or nobody was checked. A member of one
// namespace's team is nobody in another's, where the same name may be somebody else.
func (a *Alerts) signedIn(ctx context.Context) (string, bool, error) {
	if m, ok := ctx.Value(memberKey{}).(signedMember); ok {
		if m.in != a.st.Scope() {
			return "", true, forbidden("You signed in to the team of another namespace.")
		}
		return m.name, true, nil
	}
	if p, ok := access.PrincipalOf(ctx); ok && p.IsPerson() {
		return p.Subject, true, nil
	}
	return "", false, nil
}

// Own is the name of the person me as the team has it. It refuses a named person who is somebody else, however the
// name is written, and a me without a name.
func (a *Alerts) Own(ctx context.Context, me, named string) (string, error) {
	own, err := a.Person(ctx, me)
	if err != nil {
		return "", err
	}
	if own == "" {
		return "", forbidden(ownOnly)
	}
	if named == "" {
		return own, nil
	}
	other, err := a.Person(ctx, named)
	if err == nil && other != own {
		err = forbidden(ownOnly)
	}
	return own, err
}

// who is the person a call is for when nobody signed in: the one it names, else the caller, else "reviewer".
func who(ctx context.Context, named string) string {
	if named != "" {
		return named
	}
	if p, ok := access.PrincipalOf(ctx); ok && p.Subject != "" {
		return p.Subject
	}
	return "reviewer"
}

// caller returns the domain for a call, and the name of the person it is for as the team has it.
func (h *Handler) caller(ctx context.Context, sc *commonv1.Scope, named string) (*Alerts, string, error) {
	a, err := h.bind(ctx, sc)
	if err != nil {
		return nil, "", err
	}
	me, ok, err := a.signedIn(ctx)
	if err != nil {
		return nil, "", codeOf(err)
	}
	if ok {
		me, err = a.Own(ctx, me, named)
	} else {
		me, err = a.Person(ctx, who(ctx, named))
	}
	return a, me, codeOf(err)
}
