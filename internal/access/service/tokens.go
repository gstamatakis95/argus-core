// Access tokens: how agents call, and people without an identity provider. A token is argus_<id>_<secret>, and only a
// hash of it is kept. Most work in one workspace. One that a person made for everywhere works in all of theirs.

package service

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// tokenPrefix starts every access token, so that a scanner for leaked secrets knows one.
const tokenPrefix = "argus_"

// maxTokenDays is the longest time an expiring token can be given.
const maxTokenDays = 3650

// errToken refuses a token without saying what is wrong with it.
var errToken = unauthenticated("this access token does not work: it is wrong, expired or revoked")

// hashOf is what is kept of a token.
func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// readToken finds a token that works, and whose it is.
func (s *Service) readToken(ctx context.Context, raw string) (store.Token, store.User, error) {
	id, _, ok := strings.Cut(strings.TrimPrefix(raw, tokenPrefix), "_")
	if !ok || id == "" {
		return store.Token{}, store.User{}, errToken
	}
	var k store.Token
	var u store.User
	err := s.DB.Tx(ctx, store.Bind{Token: id}, func(tx store.Tx) error {
		var err error
		if k, err = tx.TokenByID(ctx, id); err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(k.Hash), []byte(hashOf(raw))) != 1 ||
			(k.ExpiresAt != nil && !now().Before(*k.ExpiresAt)) {
			return errToken
		}
		users, err := tx.Users(ctx, []string{k.User})
		if u = users[k.User]; err != nil || (k.UsedAt != nil && time.Since(*k.UsedAt) < freshFor) {
			return err
		}
		return errors.Join(tx.UseToken(ctx, id), tx.UpsertUser(ctx, u))
	})
	if errors.Is(err, store.ErrNotFound) {
		err = errToken
	}
	return k, u, err
}

// byToken is the holder of an access token. One for a single workspace proves no address, so it answers no invites.
func (s *Service) byToken(ctx context.Context, raw string) (caller, error) {
	k, u, err := s.readToken(ctx, raw)
	if err != nil {
		return caller{}, err
	}
	u.Verified = u.Verified && k.Tenant == ""
	return caller{User: u, Tenant: k.Tenant, Maker: k.CreatedBy, Expires: k.ExpiresAt}, nil
}

// expiry is when a token made now for some days ends, nil for never. A token never outlives the one it is made with.
func expiry(c caller, days int32) (*time.Time, error) {
	if days < 0 || days > maxTokenDays {
		return nil, invalid("a token lasts 1 to %d days, or 0 for one that does not expire", maxTokenDays)
	}
	if days == 0 {
		return c.Expires, nil
	}
	at := now().Add(time.Duration(days) * 24 * time.Hour)
	if c.Expires != nil && c.Expires.Before(at) {
		return c.Expires, nil
	}
	return &at, nil
}

// newToken stores a new token and returns it, the one time it is known.
func newToken(ctx context.Context, tx store.Tx, k store.Token) (store.Token, string, error) {
	secret := make([]byte, 24)
	_, _ = rand.Read(secret)
	k.ID = store.NewID()
	raw := tokenPrefix + k.ID + "_" + hex.EncodeToString(secret)
	k.Hash = hashOf(raw)
	if err := tx.InsertToken(ctx, k); err != nil {
		return k, "", err
	}
	k, err := tx.TokenByID(ctx, k.ID)
	return k, raw, err
}

// tokenOut converts a token.
func tokenOut(k store.Token) *accessv1.Token {
	out := &accessv1.Token{Id: k.ID, Tenant: k.Tenant, UserId: k.User, Name: k.Name, CreatedBy: k.CreatedBy,
		CreatedAt: timestamppb.New(k.CreatedAt)}
	if k.ExpiresAt != nil {
		out.ExpiresAt = timestamppb.New(*k.ExpiresAt)
	}
	if k.UsedAt != nil {
		out.LastUsedAt = timestamppb.New(*k.UsedAt)
	}
	return out
}

// about runs fn for a call about a member: the caller themselves, or anybody for whoever manages people.
func (s *Service) about(ctx context.Context, c caller, tenant, user string, fn func(store.Tx, string) error) error {
	action := access.MembersManage
	if user == "" || user == c.ID {
		action, user = access.WorkspaceRead, c.ID
	}
	return s.inTenant(ctx, c, tenant, action, func(tx store.Tx) error {
		if _, _, err := tx.MembershipOf(ctx, tenant, user); err != nil {
			return err
		}
		return fn(tx, user)
	})
}

// ListTokens lists the tokens of a member that work in a workspace, and to a person also their own that work
// everywhere.
func (s *Service) ListTokens(ctx context.Context, req *connect.Request[accessv1.ListTokensRequest]) (
	*connect.Response[accessv1.ListTokensResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, out := req.Msg.GetTenant(), &accessv1.ListTokensResponse{}
	err = s.about(ctx, c, tenant, req.Msg.GetUserId(), func(tx store.Tx, user string) error {
		ks, err := tx.Tokens(ctx, tenant, user)
		if err == nil && user == c.ID && c.Tenant == "" {
			var all []store.Token
			all, err = tx.Tokens(ctx, "", user)
			ks = append(ks, all...)
		}
		for _, k := range ks {
			out.Tokens = append(out.Tokens, tokenOut(k))
		}
		return err
	})
	return connect.NewResponse(out), err
}

// CreateToken makes a token for the caller, or for somebody they manage.
func (s *Service) CreateToken(ctx context.Context, req *connect.Request[accessv1.CreateTokenRequest]) (
	*connect.Response[accessv1.CreateTokenResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	name := strings.TrimSpace(m.GetName())
	if len(name) > 80 {
		return nil, invalid("the name of a token has at most 80 characters")
	}
	until, err := expiry(c, m.GetExpiresInDays())
	if err != nil {
		return nil, err
	}
	out := &accessv1.CreateTokenResponse{}
	err = s.about(ctx, c, m.GetTenant(), m.GetUserId(), func(tx store.Tx, user string) error {
		if err := s.mayIssue(ctx, tx, c, m.GetTenant(), user); err != nil {
			return err
		}
		k := store.Token{Tenant: m.GetTenant(), User: user, Name: name, CreatedBy: c.ID, ExpiresAt: until}
		if user == c.ID {
			k.CreatedBy = cmp.Or(c.Maker, c.ID)
		}
		if m.GetEverywhere() {
			if user != c.ID || c.Tenant != "" || c.operator {
				return denied("a token for every workspace is only for oneself, and needs a sign-in for all of them")
			}
			k.Tenant = ""
		}
		k, raw, err := newToken(ctx, tx, k)
		if err != nil {
			return err
		}
		out.Token, out.Secret = tokenOut(k), raw
		return tx.Audit(ctx, m.GetTenant(), store.AuditEvent{ActorID: c.ID, Action: "token.created", TargetKind: "user",
			TargetID: user, Summary: "made an access token for " + nameOf(ctx, tx, user),
			Details: details(map[string]any{"token": k.ID, "name": name, "expires_at": until,
				"everywhere": k.Tenant == ""})})
	})
	return connect.NewResponse(out), err
}

// mayIssue fails unless the caller may make a token for somebody. Whoever holds it acts as them, so the caller needs
// every right they have. A person who signs in makes their own, and an agent makes none for itself, or revoking the one
// it was given would not stop it.
func (s *Service) mayIssue(ctx context.Context, tx store.Tx, c caller, tenant, user string) error {
	if user == c.ID && !c.operator {
		if c.Kind == store.Agent {
			return denied("an agent cannot make tokens for itself")
		}
		return nil
	}
	logins, err := tx.Logins(ctx, []string{user})
	if err != nil {
		return err
	}
	if len(logins) > 0 {
		return denied("they sign in themselves, and only they can make a token for themselves")
	}
	role, teams, err := tx.MembershipOf(ctx, tenant, user)
	if err != nil {
		return err
	}
	if _, err := s.mayGive(ctx, tx, c, tenant, "", role); err != nil {
		return err
	}
	grants, err := tx.GrantsOf(ctx, tenant, []string{user})
	if err != nil {
		return err
	}
	for _, g := range grants {
		if _, err := s.mayGive(ctx, tx, c, tenant, g.Namespace, g.Role); err != nil {
			return err
		}
	}
	return s.mayJoin(ctx, tx, c, tenant, teams)
}

// maker is somebody who gave rights away before, as a caller, to find out what they may give now.
func (s *Service) maker(id string) caller {
	return caller{User: store.User{ID: id}, operator: s.Operator != nil && id == operatorID}
}

// outgrown ends the tokens of whoever just got some roles that were made by people who could not give those roles.
// Whoever made a token may have kept a copy, and must not get more with it than they had.
func (s *Service) outgrown(ctx context.Context, tx store.Tx, c caller, tenant string, got []access.Grant) error {
	if len(got) == 0 {
		return nil
	}
	teams, err := tx.Teams(ctx, tenant)
	if err != nil {
		return err
	}
	for _, g := range got {
		users := []string{g.SubjectID}
		if g.SubjectKind == access.SubjectTeam {
			users = nil
			if i := slices.IndexFunc(teams, func(t store.Team) bool { return t.ID == g.SubjectID }); i >= 0 {
				users = teams[i].Members
			}
		}
		for _, user := range users {
			if err := s.outgrownBy(ctx, tx, c, tenant, user, g); err != nil {
				return err
			}
		}
	}
	return nil
}

// outgrownBy ends the tokens of one person whose makers could not give them a role.
func (s *Service) outgrownBy(ctx context.Context, tx store.Tx, c caller, tenant, user string, g access.Grant) error {
	ks, err := tx.Tokens(ctx, tenant, user)
	if err != nil {
		return err
	}
	for _, k := range ks {
		if k.CreatedBy == user {
			continue
		}
		_, err := s.mayGive(ctx, tx, s.maker(k.CreatedBy), tenant, g.Namespace, g.Role)
		if err == nil {
			continue
		}
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			return err
		}
		err = errors.Join(tx.DeleteToken(ctx, k.ID), tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID,
			Action: "token.revoked", TargetKind: "user", TargetID: user, Summary: "ended an access token of " +
				nameOf(ctx, tx, user) + ", whose maker may not give their new role",
			Details: details(map[string]any{"token": k.ID, "name": k.Name})}))
		if err != nil {
			return err
		}
	}
	return nil
}

// RevokeToken ends a token: one's own, or one that works in a workspace whose people the caller manages.
func (s *Service) RevokeToken(ctx context.Context, req *connect.Request[accessv1.RevokeTokenRequest]) (
	*connect.Response[accessv1.RevokeTokenResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	err = s.inTenant(ctx, c, tenant, access.WorkspaceRead, func(tx store.Tx) error {
		k, err := tx.TokenByID(ctx, id)
		if err != nil || (k.Tenant != tenant && (k.Tenant != "" || c.Tenant != "" || k.User != c.ID)) {
			return orNotFound(err)
		}
		if k.User != c.ID {
			if err := s.require(ctx, tx, c, tenant, "", access.MembersManage); err != nil {
				return err
			}
		}
		if err := tx.DeleteToken(ctx, id); err != nil {
			return err
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "token.revoked", TargetKind: "user",
			TargetID: k.User, Summary: "revoked an access token of " + nameOf(ctx, tx, k.User),
			Details: details(map[string]any{"token": id, "name": k.Name})})
	})
	return connect.NewResponse(&accessv1.RevokeTokenResponse{}), err
}

// ListLogins lists how a member signs in.
func (s *Service) ListLogins(ctx context.Context, req *connect.Request[accessv1.ListLoginsRequest]) (
	*connect.Response[accessv1.ListLoginsResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out := &accessv1.ListLoginsResponse{}
	err = s.about(ctx, c, req.Msg.GetTenant(), req.Msg.GetUserId(), func(tx store.Tx, user string) error {
		ls, err := tx.Logins(ctx, []string{user})
		for _, l := range ls {
			out.Logins = append(out.Logins, &accessv1.Login{Provider: l.Provider, Email: l.Email,
				LastSeenAt: timestamppb.New(l.LastSeen)})
		}
		return err
	})
	return connect.NewResponse(out), err
}

// LinkLogin gives the caller's sign-in to the person whose access token they hold, so that somebody who was added by
// hand can sign in from now on. The caller must be nobody yet: two people who both work here are never made one.
func (s *Service) LinkLogin(ctx context.Context, req *connect.Request[accessv1.LinkLoginRequest]) (
	*connect.Response[accessv1.LinkLoginResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	if c.Login == nil {
		return nil, precondition("sign in with your identity provider first, then give the token")
	}
	k, u, err := s.readToken(ctx, req.Msg.GetToken())
	if err != nil {
		return nil, s.internal(err)
	}
	if u.Kind == store.Agent || u.ID == c.ID {
		return nil, invalid("this is not the access token of another person")
	}
	if k.ExpiresAt != nil {
		return nil, denied("this access token ends and a sign-in does not: ask for one without an end")
	}
	err = s.DB.Tx(ctx, store.Bind{User: c.ID}, func(tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, c.ID)
		if err == nil && len(ws) > 0 {
			err = precondition("you are a member of a workspace already, as somebody else")
		}
		return err
	})
	if err == nil {
		err = s.DB.Tx(ctx, store.Bind{Tenant: k.Tenant, User: u.ID}, func(tx store.Tx) error {
			return link(ctx, tx, c, k, u)
		})
	}
	if err == nil {
		err = s.moveSession(ctx, req.Header(), u.ID)
	}
	if err == nil {
		err = s.followAll(ctx, u.ID)
	}
	return connect.NewResponse(&accessv1.LinkLoginResponse{User: userOut(u)}), s.internal(err)
}

// link moves the caller's login to the holder of a token. A token for one workspace may have been made by somebody who
// manages people there, so it proves nothing about a person who signs in already or who is in other workspaces. The
// first login of a person ends the ways in that they had before.
func link(ctx context.Context, tx store.Tx, c caller, k store.Token, u store.User) error {
	logins, err := tx.Logins(ctx, []string{u.ID})
	if err != nil {
		return err
	}
	if k.Tenant != "" {
		ws, err := tx.MyWorkspaces(ctx, u.ID)
		if err != nil {
			return err
		}
		other := slices.ContainsFunc(ws, func(w store.Workspace) bool { return w.Tenant != k.Tenant })
		if len(logins) > 0 || other {
			return denied("this takes a token for every workspace, which only the person can make")
		}
		err = tx.Audit(ctx, k.Tenant, store.AuditEvent{ActorID: u.ID, Action: "login.linked", TargetKind: "user",
			TargetID: u.ID, Summary: "signs in with " + c.Login.Provider + " from now on"})
		if err != nil {
			return err
		}
	}
	if len(logins) == 0 {
		if err := endOldWays(ctx, tx, u.ID); err != nil {
			return err
		}
	}
	if c.Verified {
		u.Email, u.Verified = c.Email, true
		if err := tx.UpsertUser(ctx, u); err != nil {
			return err
		}
	}
	l := *c.Login
	l.User = u.ID
	return tx.PutLogin(ctx, l)
}
