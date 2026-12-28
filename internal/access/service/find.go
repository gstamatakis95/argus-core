// What the rest of the program asks: who makes a request, whether they may do something, and who is on the team of a
// namespace.

package service

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/policy"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// The headers that name the workspace of a request, as calls and as the workbench write it, and the person somebody who
// may do everything acts for, escaped as in an address.
const (
	TenantHeader    = "Argus-Tenant"
	WebTenantHeader = "X-Argus-Tenant"
	ActorHeader     = "X-Argus-Actor"
)

// tenantOf is the workspace a request names, or "".
func tenantOf(h http.Header) string {
	return cmp.Or(h.Get(TenantHeader), h.Get(WebTenantHeader))
}

// declaredOf is the person a request says it is for, or "".
func declaredOf(h http.Header) string {
	name, _ := url.PathUnescape(h.Get(ActorHeader))
	return strings.TrimSpace(name)
}

// operatorFor is whoever runs the program. When they act for a member, they are that member, with that member's rights.
func (s *Service) operatorFor(ctx context.Context, h http.Header) (caller, error) {
	c, err := s.theOperator(ctx)
	name := declaredOf(h)
	if err != nil || name == "" {
		return c, err
	}
	c.acts, c.declared = name, true
	tenant := cmp.Or(tenantOf(h), scope.DefaultTenant)
	err = s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		id, err := tx.HandleOwner(ctx, tenant, name)
		if err != nil || id == "" || id == operatorID {
			return err
		}
		if _, _, err := tx.MembershipOf(ctx, tenant, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		users, err := tx.Users(ctx, []string{id})
		if err == nil {
			c = caller{User: users[id], declared: true}
		}
		return err
	})
	return c, s.internal(err)
}

// Found is who makes a request, as one workspace has them. Name is what they are called there. Signed says that they
// proved who they are, and did not only say so. All says that they may do everything, because they run the program.
type Found struct {
	ID, Name, Kind, Tenant string
	Signed, All, Member    bool
	rights                 rights
}

// Find says who makes a request in the workspace it names, else in the one their token is for, else in the default one.
func (s *Service) Find(ctx context.Context, h http.Header) (Found, error) {
	c, err := s.authenticate(ctx, h)
	if err != nil {
		return Found{}, err
	}
	f := Found{ID: c.ID, Kind: c.kind(), Signed: !c.declared && !c.operator, All: c.operator, Name: c.acts}
	f.Tenant = cmp.Or(tenantOf(h), c.Tenant, scope.DefaultTenant)
	return f, s.internal(s.tx(ctx, c, f.Tenant, func(tx store.Tx) error {
		if c.operator {
			w, err := tx.WorkspaceByID(ctx, f.Tenant)
			f.rights.state = cmp.Or(w.State, store.Active)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		if f.rights, f.Member, err = s.rightsOf(ctx, tx, c.ID, c.Email, f.Tenant); err != nil || !f.Member {
			return err
		}
		f.Name, err = tx.Handle(ctx, f.Tenant, c.ID)
		return err
	}))
}

// May answers whether they may take an action on a namespace, or on the whole workspace when ns is empty, and says why
// not.
func (s *Service) May(ctx context.Context, f Found, ns, action string) (bool, string, error) {
	paused := f.rights.state != store.Active && action != access.WorkspaceRead && action != access.WorkspaceDelete
	switch {
	case action == access.Anyone:
		return true, "", nil
	case !f.All && !f.Member:
		return false, "you are not in the workspace " + f.Tenant, nil
	case paused:
		return false, "the workspace is " + f.rights.state, nil
	case f.All:
		return true, "", nil
	}
	d, err := s.decide(ctx, f.rights, ns, action)
	if err != nil || d.Allowed {
		return d.Allowed, "", err
	}
	a, ok := access.ActionByID(action)
	if !ok {
		return false, "nobody said which right this needs", nil
	}
	return false, lacks(a), nil
}

// lacks says that a right is missing, and how to get it.
func lacks(a access.Action) string {
	return "You need the right “" + a.Label + "” here. Ask an admin of the workspace for a role that has it."
}

// Rights lists what they may do on a namespace.
func (s *Service) Rights(ctx context.Context, f Found, ns string) ([]string, error) {
	var out []string
	for _, a := range access.Catalogue() {
		ok, _, err := s.May(ctx, f, ns, a.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, a.ID)
		}
	}
	return out, nil
}

// Teammate is somebody who can open a namespace. Role is the name of the role that lets them do most there. Sample says
// that they are made up, and only a name on sample data. For is the name of whoever added an agent, whom it works for.
type Teammate struct {
	ID, Name, Kind, Role string
	Actions              []string
	Sample               bool
	For                  string
}

// Team lists the members of a workspace who can read a namespace, by name.
func (s *Service) Team(ctx context.Context, tenant, ns string) ([]Teammate, error) {
	var out []Teammate
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		members, err := tx.Members(ctx, tenant)
		if err != nil || len(members) == 0 {
			return err
		}
		grants, err := grantsOf(ctx, tx, tenant)
		if err != nil {
			return err
		}
		names, err := roleNames(ctx, tx, tenant)
		if err != nil {
			return err
		}
		called := map[string]string{}
		for _, m := range members {
			if !unnamed(m) {
				called[m.User.ID] = m.Handle
			}
		}
		for _, m := range members {
			t := teammate(m, grants, ns)
			if m.User.Kind == store.Agent {
				t.For = called[m.InvitedBy]
			}
			if t.Role = names[t.Role]; slices.Contains(t.Actions, access.OntologyRead) && !unnamed(m) {
				out = append(out, t)
			}
		}
		return nil
	})
	slices.SortFunc(out, func(a, b Teammate) int { return strings.Compare(a.Name, b.Name) })
	return out, err
}

// unnamed tells whether a member is whoever runs the program, and has no name of their own yet.
func unnamed(m store.Member) bool {
	return m.User.ID == operatorID && (m.Handle == "" || m.Handle == operatorName)
}

// teammate is a member with what they may do on a namespace, and the id of the role that lets them do most.
func teammate(m store.Member, grants []store.Grant, ns string) Teammate {
	t := Teammate{ID: m.User.ID, Name: m.Handle, Kind: cmp.Or(m.User.Kind, store.Person), Sample: isInvented(m.User.ID)}
	most := -1
	for _, g := range grants {
		mine := g.SubjectKind == access.SubjectUser && g.SubjectID == m.User.ID ||
			g.SubjectKind == access.SubjectTeam && slices.Contains(m.Teams, g.SubjectID)
		if !mine || g.Namespace != "" && g.Namespace != ns {
			continue
		}
		t.Actions = append(t.Actions, g.Actions...)
		if len(g.Actions) > most {
			most, t.Role = len(g.Actions), g.Role
		}
	}
	slices.Sort(t.Actions)
	t.Actions = slices.Compact(t.Actions)
	return t
}

// roleNames are the names of all roles of a workspace by id.
func roleNames(ctx context.Context, tx store.Tx, tenant string) (map[string]string, error) {
	out := map[string]string{}
	for _, r := range policy.Builtins() {
		out[r.ID] = r.Name
	}
	custom, err := tx.Roles(ctx, tenant)
	for _, r := range custom {
		out[r.ID] = r.Name
	}
	return out, err
}
