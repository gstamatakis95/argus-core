// Signing in with a username and password, which is how people come in where no identity provider is set up. A new
// installation has one account, admin with the password admin, and it belongs to whoever runs the program.

package service

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// StandardName and StandardPassword open every new installation, until somebody changes the password.
const (
	StandardName     = "admin"
	StandardPassword = "admin"
)

// byPassword marks the sessions of people who signed in with a password.
const byPassword = "password"

// maxPassword is the longest password, in bytes. There is no shortest one but an empty one.
const maxPassword = 200

// usernamePattern is what a username looks like. An e-mail address is one too.
var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._@+-]{0,99}$`)

var (
	errPassword = unauthenticated("the username or the password is wrong")
	errTries    = connect.NewError(connect.CodeResourceExhausted,
		errors.New("too many wrong passwords for this username, wait a minute"))
	errBusy = connect.NewError(connect.CodeResourceExhausted,
		errors.New("too many people are signing in right now, try again in a moment"))
	errNoPasswords = precondition("nobody signs in with a password here")
)

// usernameOf is a username as it is kept, whatever its case was.
func usernameOf(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// checkNew refuses a username or a password that nobody can have.
func checkNew(username, password string) error {
	switch {
	case !usernamePattern.MatchString(username):
		return invalid("a username has 1 to 100 letters without accents, digits, and . _ @ + - after the first")
	case password == "":
		return invalid("a password cannot be empty")
	case len(password) > maxPassword:
		return invalid("a password has at most %d characters", maxPassword)
	}
	return nil
}

// basic reads the username and password a request carries itself, as curl -u sends them.
func basic(h http.Header) (string, string, bool) {
	r := http.Request{Header: h}
	return r.BasicAuth()
}

// checkPassword is whoever has a username and a password.
func (s *Service) checkPassword(ctx context.Context, username, password string) (store.User, error) {
	if !s.Passwords {
		return store.User{}, errNoPasswords
	}
	username = usernameOf(username)
	if checkNew(username, password) != nil {
		return store.User{}, errPassword
	}
	var p store.Password
	var u store.User
	err := s.DB.Tx(ctx, store.Bind{}, func(tx store.Tx) error {
		var err error
		if p, err = tx.PasswordOf(ctx, username); err != nil {
			return err
		}
		users, err := tx.Users(ctx, []string{p.User})
		u = users[p.User]
		return err
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return u, s.internal(err)
	}
	right, err := s.desk.compare(ctx, username, cmp.Or(p.Hash, nobodysHash()), password)
	switch {
	case err != nil:
		return store.User{}, err
	case !right || p.Hash == "":
		return store.User{}, errPassword
	}
	return u, nil
}

// byBasic is whoever sends their username and password with a call. That they were seen is written down at most once a
// minute.
func (s *Service) byBasic(ctx context.Context, username, password string) (caller, error) {
	u, err := s.checkPassword(ctx, username, password)
	if err != nil || time.Since(u.LastSeen) < freshFor {
		return caller{User: u}, err
	}
	return caller{User: u}, s.internal(s.DB.Tx(ctx, store.Bind{User: u.ID}, func(tx store.Tx) error {
		return tx.UpsertUser(ctx, u)
	}))
}

// PasswordSession signs somebody in with their username and password, and returns their session.
func (s *Service) PasswordSession(ctx context.Context, username, password string, lasts time.Duration) (string, error) {
	u, err := s.checkPassword(ctx, username, password)
	if err != nil {
		return "", err
	}
	raw, err := s.openFor(ctx, u.ID, byPassword, "Signed in with a password", lasts)
	return raw, s.internal(err)
}

// StandardOpen tells whether admin still has the password every new installation starts with.
func (s *Service) StandardOpen(ctx context.Context) (bool, error) {
	if !s.Passwords {
		return false, nil
	}
	p, err := s.passwordOf(ctx, operatorID)
	return p.Standard, s.internal(err)
}

// passwordOf is the username and password of somebody, empty when they have none.
func (s *Service) passwordOf(ctx context.Context, user string) (store.Password, error) {
	var p store.Password
	return p, s.DB.Tx(ctx, store.Bind{}, func(tx store.Tx) error {
		var err error
		p, err = passwordIn(ctx, tx, user)
		return err
	})
}

// passwordIn is passwordOf in a transaction.
func passwordIn(ctx context.Context, tx store.Tx, user string) (store.Password, error) {
	ps, err := tx.Passwords(ctx, []string{user})
	if err != nil || len(ps) == 0 {
		return store.Password{}, err
	}
	return ps[0], nil
}

// FirstAdmin makes the account of whoever runs the program when there is none, called admin. Its password is first, or
// admin when first is empty. An installation that is given a first password later no longer opens with admin. It tells
// whether it still does.
func (s *Service) FirstAdmin(ctx context.Context, first string) (bool, error) {
	if _, err := s.theOperator(ctx); err != nil {
		return false, err
	}
	p, err := s.passwordOf(ctx, operatorID)
	if err != nil {
		return false, err
	}
	if p.User != "" && (first == "" || !p.Standard) {
		return p.Standard, nil
	}
	p = store.Password{User: operatorID, Username: cmp.Or(p.Username, StandardName)}
	err = errors.Join(s.put(ctx, p, cmp.Or(first, StandardPassword)), s.endSessions(ctx, operatorID, ""))
	if err != nil {
		return false, err
	}
	return first == "" || first == StandardPassword, s.Introduce(ctx, StandardName)
}

// put stores a password, hashed.
func (s *Service) put(ctx context.Context, p store.Password, password string) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	p.Hash, p.Standard = hash, password == StandardPassword
	return s.DB.Tx(ctx, store.Bind{User: p.User}, func(tx store.Tx) error { return tx.PutPassword(ctx, p) })
}

// ResetPassword gives a username another password without asking for the old one, for whoever can open the database.
// The one of admin is made when it is missing, and owns the default workspace again.
func (s *Service) ResetPassword(ctx context.Context, username, password string) error {
	username = usernameOf(username)
	if err := checkNew(username, password); err != nil {
		return err
	}
	if _, err := s.FirstAdmin(ctx, ""); err != nil {
		return err
	}
	var p store.Password
	err := s.DB.Tx(ctx, store.Bind{Tenant: scope.DefaultTenant, User: operatorID}, func(tx store.Tx) error {
		var err error
		if p, err = tx.PasswordOf(ctx, username); err != nil || p.User != operatorID {
			return err
		}
		users, err := tx.Users(ctx, []string{operatorID})
		if err != nil {
			return err
		}
		return s.owns(ctx, tx, caller{User: users[operatorID]})
	})
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("nobody has the username " + username)
	}
	if err != nil {
		return err
	}
	return errors.Join(s.put(ctx, p, password), s.endSessions(ctx, p.User, ""))
}

// SetPassword gives the caller, or somebody they manage, a username and password.
func (s *Service) SetPassword(ctx context.Context, req *connect.Request[accessv1.SetPasswordRequest]) (
	*connect.Response[accessv1.SetPasswordResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	user := cmp.Or(m.GetUserId(), c.ID)
	if !s.Passwords {
		return nil, errNoPasswords
	}
	had, err := s.passwordOf(ctx, user)
	if err != nil {
		return nil, s.internal(err)
	}
	p := store.Password{User: user, Username: cmp.Or(usernameOf(m.GetUsername()), had.Username)}
	if err := checkNew(p.Username, m.GetPassword()); err != nil {
		return nil, err
	}
	if err := s.maySet(ctx, c, m, user, had); err != nil {
		return nil, err
	}
	if p.Hash, err = hashPassword(m.GetPassword()); err != nil {
		return nil, s.internal(err)
	}
	p.Standard = m.GetPassword() == StandardPassword
	err = s.about(ctx, c, m.GetTenant(), user, func(tx store.Tx, user string) error {
		users, err := tx.Users(ctx, []string{user})
		if err != nil {
			return err
		}
		if users[user].Kind == store.Agent {
			return invalid("an agent gets an access token and no password")
		}
		if user != c.ID || c.operator {
			if err := s.mayIssue(ctx, tx, c, m.GetTenant(), user); err != nil {
				return err
			}
		}
		if err := putNew(ctx, tx, p); err != nil {
			return err
		}
		return tx.Audit(ctx, m.GetTenant(), store.AuditEvent{ActorID: c.ID, Action: "password.set", TargetKind: "user",
			TargetID: user, Summary: "set the password of " + nameOf(ctx, tx, user),
			Details: details(map[string]any{"username": p.Username})})
	})
	if err != nil {
		return nil, err
	}
	keep, _, _ := strings.Cut(strings.TrimPrefix(sessionOf(req.Header()), tokenPrefix), "_")
	return connect.NewResponse(&accessv1.SetPasswordResponse{Username: p.Username}),
		s.internal(s.endSessions(ctx, user, keep))
}

// putNew stores a password whose username must be free.
func putNew(ctx context.Context, tx store.Tx, p store.Password) error {
	switch had, err := tx.PasswordOf(ctx, p.Username); {
	case err == nil && had.User != p.User:
		return connect.NewError(connect.CodeAlreadyExists, errors.New("the username "+p.Username+" is taken"))
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return err
	}
	return tx.PutPassword(ctx, p)
}

// maySet fails unless the caller may set a password, apart from their rights in the workspace. One's own takes the old
// one. That of somebody else opens everything of theirs, so it is only for people who are in no other workspace.
func (s *Service) maySet(ctx context.Context, c caller, m *accessv1.SetPasswordRequest, user string,
	had store.Password) error {
	if user == c.ID && !c.operator {
		if had.User == "" {
			return denied("you have no password yet: ask somebody who manages people to give you one")
		}
		_, err := s.checkPassword(ctx, had.Username, m.GetCurrentPassword())
		if errors.Is(err, errPassword) {
			return invalid("the password you have now is another one")
		}
		return err
	}
	if c.operator {
		return nil
	}
	if c.Expires != nil {
		return denied("an access token that ends cannot give somebody a password, which does not")
	}
	return s.DB.Tx(ctx, store.Bind{User: user}, func(tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, user)
		if slices.ContainsFunc(ws, func(w store.Workspace) bool { return w.Tenant != m.GetTenant() }) {
			return denied("they are in other workspaces too, so only they can change their password")
		}
		return err
	})
}

// endSessions signs somebody out everywhere, except in the session with the id keep.
func (s *Service) endSessions(ctx context.Context, user, keep string) error {
	return s.DB.Tx(ctx, store.Bind{User: user}, func(tx store.Tx) error { return dropSessions(ctx, tx, user, keep) })
}

// dropSessions is endSessions in a transaction that acts for the person.
func dropSessions(ctx context.Context, tx store.Tx, user, keep string) error {
	ks, err := tx.Tokens(ctx, "", user)
	if err != nil {
		return err
	}
	for _, k := range ks {
		if isSession(k) && k.ID != keep {
			if err := tx.DeleteToken(ctx, k.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// freeName takes the password of somebody who is in no workspace any more, so that the next person can have their
// username, and ends their sessions. Whoever runs the program keeps theirs. The transaction acts for the person after.
func freeName(ctx context.Context, tx store.Tx, user string) error {
	p, err := passwordIn(ctx, tx, user)
	if err != nil || p.User == "" || user == operatorID {
		return err
	}
	if err := tx.Act(ctx, user); err != nil {
		return err
	}
	ws, err := tx.MyWorkspaces(ctx, user)
	if err != nil || len(ws) > 0 {
		return err
	}
	return errors.Join(tx.DeletePassword(ctx, user), dropSessions(ctx, tx, user, ""))
}
