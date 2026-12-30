// Who calls: the holder of an access token, somebody with a password, somebody an identity provider knows, or whoever
// runs the program. A sign-in with a provider is a login of a person. The first one makes the person, unless they are
// here already, and the provider's groups put them in the teams that follow those.

package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
)

// operatorID is the person who stands for whoever runs the program.
const operatorID = "operator"

// operatorName is what they are called until they choose a name.
const operatorName = "Owner"

// freshFor is how long a sign-in or the use of a token is not written down again.
const freshFor = time.Minute

// caller is who makes a call. Tenant is the one workspace their token opens, empty for all of theirs. Login is how they
// signed in, if they did with an identity provider. Maker is who made the token they call with. An operator can act for
// the person whose name is in acts, and declared marks a member whom an operator acts for.
type caller struct {
	store.User
	Tenant   string
	Maker    string
	Login    *store.Login
	Expires  *time.Time
	operator bool
	declared bool
	acts     string
}

// kind is whether the caller is a person or an agent.
func (c caller) kind() string {
	if c.Kind == store.Agent {
		return store.Agent
	}
	return store.Person
}

// bearer returns the bearer token of a call, or "".
func bearer(h http.Header) string {
	scheme, tok, ok := strings.Cut(h.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return strings.TrimSpace(tok)
}

// unauthenticated is an unauthenticated error.
func unauthenticated(why string) error {
	return connect.NewError(connect.CodeUnauthenticated, errors.New(why))
}

// authenticate says who makes a call and records that they were seen.
func (s *Service) authenticate(ctx context.Context, h http.Header) (caller, error) {
	if tok := bearer(h); strings.HasPrefix(tok, tokenPrefix) {
		c, err := s.byToken(ctx, tok)
		return c, s.internal(err)
	}
	if name, password, ok := basic(h); ok && s.Passwords {
		return s.byBasic(ctx, name, password)
	}
	if s.Operator != nil && s.Operator(h) {
		return s.operatorFor(ctx, h)
	}
	if tok := sessionOf(h); tok != "" {
		c, err := s.bySession(ctx, tok)
		return c, s.internal(err)
	}
	for _, p := range s.Providers {
		l, err := p.Identify(ctx, h)
		switch {
		case errors.Is(err, identity.ErrNotMine):
			continue
		case errors.Is(err, identity.ErrRefused):
			return caller{}, unauthenticated(err.Error())
		case err != nil:
			s.logger().ErrorContext(ctx, "the identity provider could not tell who calls", "provider", p.Name(),
				"err", err)
			return caller{}, connect.NewError(connect.CodeUnavailable, errors.New("signing in does not work right now"))
		case l.Subject == "":
			return caller{}, unauthenticated("the identity provider did not say who you are")
		}
		c, err := s.signIn(ctx, p.Name(), l)
		return c, s.internal(err)
	}
	return caller{}, unauthenticated("sign in first")
}

// theOperator is whoever runs the program. The first call of theirs makes the default workspace, which they own.
func (s *Service) theOperator(ctx context.Context) (caller, error) {
	c := caller{User: store.User{ID: operatorID, Name: operatorName}, operator: true}
	err := s.DB.Tx(ctx, store.Bind{Tenant: scope.DefaultTenant, User: operatorID}, func(tx store.Tx) error {
		users, err := tx.Users(ctx, []string{operatorID})
		if u, ok := users[operatorID]; ok {
			c.User = u
			return err
		}
		if err != nil {
			return err
		}
		if err := tx.UpsertUser(ctx, c.User); err != nil {
			return err
		}
		exists, err := tx.WorkspaceExists(ctx, scope.DefaultTenant)
		if err != nil || exists {
			return err
		}
		return createWorkspace(ctx, tx, c, scope.DefaultTenant, "Default")
	})
	if errors.Is(err, store.ErrExists) {
		err = nil
	}
	return c, s.internal(err)
}

// signIn finds or makes the person of a login. The login keeps only an address that the provider checked, since that
// address may decide later whose login another one is. What the provider says of them is written down when it changed,
// and otherwise at most once a minute.
func (s *Service) signIn(ctx context.Context, provider string, l identity.Login) (caller, error) {
	l.Email = strings.ToLower(strings.TrimSpace(l.Email))
	l.EmailVerified = l.EmailVerified && l.Email != ""
	now := store.Login{Provider: provider, Subject: l.Subject, Groups: l.Groups}
	if l.EmailVerified {
		now.Email = l.Email
	}
	var c caller
	fresh := false
	err := s.DB.Tx(ctx, store.Bind{}, func(tx store.Tx) error {
		had, u, err := s.personOf(ctx, tx, provider, l)
		if err != nil {
			return err
		}
		if now.Groups == nil {
			now.Groups = had.Groups
		}
		told := toldOf(u, l)
		now.User = u.ID
		c = caller{User: told, Login: &now}
		c.Email, c.Verified = l.Email, l.EmailVerified
		fresh = told == u && time.Since(had.LastSeen) < freshFor && had.Email == now.Email &&
			slices.Equal(had.Groups, now.Groups)
		if fresh {
			return nil
		}
		if err := tx.UpsertUser(ctx, told); err != nil {
			return err
		}
		return tx.PutLogin(ctx, now)
	})
	if err != nil || fresh || len(now.Groups) == 0 && l.Groups == nil {
		return c, err
	}
	return c, s.followAll(ctx, c.ID)
}

// toldOf is a person with what the provider says of them.
func toldOf(u store.User, l identity.Login) store.User {
	if l.EmailVerified || !u.Verified {
		u.Email, u.Verified = l.Email, l.EmailVerified
	}
	u.Name, u.Picture = cmp.Or(l.Name, u.Name), cmp.Or(l.Picture, u.Picture)
	return u
}

// personOf is the person of a login, with the login as it was last seen. A login nobody has yet belongs to the one
// person with its address when the provider checked the address and is trusted to say who has it, else to a new person,
// whose id follows from the login, so that two first requests at the same time make one person. Whoever added the
// person by hand may know a way in as them, so the first login ends those.
func (s *Service) personOf(ctx context.Context, tx store.Tx, provider string, l identity.Login) (
	store.Login, store.User, error) {
	had, err := tx.LoginOf(ctx, provider, l.Subject)
	if err == nil {
		users, err := tx.Users(ctx, []string{had.User})
		return had, users[had.User], err
	}
	if !errors.Is(err, store.ErrNotFound) {
		return had, store.User{}, err
	}
	if l.EmailVerified && slices.Contains(s.Cfg.TrustEmail, provider) {
		u, first, err := s.known(ctx, tx, l.Email)
		if first {
			err = errors.Join(err, endOldWays(ctx, tx, u.ID))
		}
		if err != nil || u.ID != "" {
			return store.Login{}, u, err
		}
	}
	sum := sha256.Sum256([]byte(provider + "\x00" + l.Subject))
	return store.Login{}, store.User{ID: "p" + hex.EncodeToString(sum[:8]), Kind: store.Person}, nil
}

// known finds the one person with an address, and tells whether they never signed in with a provider: somebody added by
// hand, or somebody a trusted provider knows under the address. One that only another provider vouches for may have
// made it up. Two people with it say nothing.
func (s *Service) known(ctx context.Context, tx store.Tx, email string) (store.User, bool, error) {
	people, err := tx.PeopleByEmail(ctx, email)
	if err != nil {
		return store.User{}, false, err
	}
	var fit []store.User
	first := false
	for _, u := range people {
		logins, err := tx.Logins(ctx, []string{u.ID})
		if err != nil {
			return store.User{}, false, err
		}
		trusted := u.Verified && slices.ContainsFunc(logins, func(l store.Login) bool {
			return l.Email == email && slices.Contains(s.Cfg.TrustEmail, l.Provider)
		})
		if trusted || len(logins) == 0 {
			fit, first = append(fit, u), len(logins) == 0
		}
	}
	if len(fit) != 1 {
		return store.User{}, false, nil
	}
	return fit[0], first, nil
}

// endOldWays takes away the password and every token of somebody who signs in with a provider from now on. Whoever runs
// the program keeps theirs: nobody else gave them those.
func endOldWays(ctx context.Context, tx store.Tx, user string) error {
	if user == operatorID {
		return nil
	}
	if err := tx.Act(ctx, user); err != nil {
		return err
	}
	ws, err := tx.MyWorkspaces(ctx, user)
	if err != nil {
		return err
	}
	for _, w := range append(ws, store.Workspace{}) {
		if err := tx.DeleteTokensOf(ctx, w.Tenant, user); err != nil {
			return err
		}
	}
	return tx.DeletePassword(ctx, user)
}

// followAll puts somebody in the teams that follow their groups, in every workspace they are in.
func (s *Service) followAll(ctx context.Context, user string) error {
	return s.DB.Tx(ctx, store.Bind{User: user}, func(tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, user)
		if err != nil {
			return err
		}
		for _, w := range ws {
			if err := tx.Enter(ctx, w.Tenant); err != nil {
				return err
			}
			if err := s.follow(ctx, tx, w.Tenant, user); err != nil {
				return err
			}
		}
		return nil
	})
}

// follow puts a member in the teams of the bound workspace that follow a group of theirs, and takes them out of those
// that follow another.
func (s *Service) follow(ctx context.Context, tx store.Tx, tenant, user string) error {
	logins, err := tx.Logins(ctx, []string{user})
	if err != nil {
		return err
	}
	teams, err := tx.Teams(ctx, tenant)
	if err != nil {
		return err
	}
	for _, t := range teams {
		in, want := slices.Contains(t.Members, user), inGroup(logins, t.Group)
		if t.Group == "" || in == want {
			continue
		}
		change, verb, summary := tx.AddToTeam, "team.joined", "joined "
		if in {
			change, verb, summary = tx.RemoveFromTeam, "team.left", "left "
		}
		if err := change(ctx, tenant, t.ID, []string{user}); err != nil {
			return err
		}
		err := tx.Audit(ctx, tenant, store.AuditEvent{ActorID: user, Action: verb, TargetKind: "team", TargetID: t.ID,
			Summary: summary + t.Name + ", which follows a group", Details: details(map[string]any{"group": t.Group})})
		if err != nil {
			return err
		}
	}
	return nil
}

// inGroup tells whether one of somebody's logins is in a group, given as "<provider>:<group>".
func inGroup(logins []store.Login, group string) bool {
	provider, name, _ := strings.Cut(group, ":")
	return slices.ContainsFunc(logins, func(l store.Login) bool {
		return l.Provider == provider && slices.Contains(l.Groups, name)
	})
}

// fill gives a team that follows a group the members of the workspace who are in it. Team.Members are those it has.
func fill(ctx context.Context, tx store.Tx, tenant string, t store.Team) error {
	if t.Group == "" {
		return nil
	}
	ms, err := tx.Members(ctx, tenant)
	if err != nil {
		return err
	}
	var add, remove []string
	for _, m := range ms {
		logins, err := tx.Logins(ctx, []string{m.User.ID})
		if err != nil {
			return err
		}
		switch in := slices.Contains(t.Members, m.User.ID); {
		case !in && inGroup(logins, t.Group):
			add = append(add, m.User.ID)
		case in && !inGroup(logins, t.Group):
			remove = append(remove, m.User.ID)
		}
	}
	return errors.Join(tx.AddToTeam(ctx, tenant, t.ID, add), tx.RemoveFromTeam(ctx, tenant, t.ID, remove))
}

// groupName checks the group a team follows.
func groupName(group string) error {
	provider, name, _ := strings.Cut(group, ":")
	if group != "" && (provider == "" || name == "" || len(group) > 200) {
		return invalid("a group is written <provider>:<group>")
	}
	return nil
}
