// What the program does by itself with people and rights: the invented team of the demo, and what
// happens to the roles on a namespace when it is cloned or erased.

package service

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/policy"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// inventedID starts the ids of people the program made up. Nobody can sign in as one, and no list of people has them:
// they are only names on what the sample data says they did.
const inventedID = "x"

// isInvented tells whether an id is that of somebody the program made up.
func isInvented(id string) bool { return strings.HasPrefix(id, inventedID) }

// Invented is somebody the program makes up. Role is a built-in role, or curator or steward.
type Invented struct{ Name, Role string }

// staffRoles are the custom roles of the invented teams, which also show what a custom role is.
var staffRoles = map[string]store.Role{
	"curator": {Name: "Curator", Description: "Reviews and corrects entities and facts, and adds sources",
		Actions: []string{access.WorkspaceRead, access.OntologyRead, access.AskQuery, access.ExportRun,
			access.FactsSuggest, access.ReviewDecide, access.SourcesUpload}},
	"steward": {Name: "Steward", Description: "Also edits the ontology, decides proposals and looks after the settings",
		Actions: []string{access.WorkspaceRead, access.OntologyRead, access.AskQuery, access.ExportRun,
			access.FactsSuggest, access.ReviewDecide, access.SourcesUpload, access.OntologyEdit, access.SourcesDelete,
			access.RulesManage, access.SettingsManage}},
}

// Invent adds made-up people with a role on one namespace, or on the whole workspace when ns is empty. A name that
// somebody has is left out.
func (s *Service) Invent(ctx context.Context, tenant, ns string, people []Invented) error {
	return s.fill(ctx, tenant, ns, inventedID, people)
}

// Enlist adds made-up people as members like any other, for a demo of how several people work together.
func (s *Service) Enlist(ctx context.Context, tenant string, people []Invented) error {
	return s.fill(ctx, tenant, "", store.Person[:1], people)
}

// fill adds made-up people whose ids start with kind.
func (s *Service) fill(ctx context.Context, tenant, ns, kind string, people []Invented) error {
	if tenant == scope.DefaultTenant {
		if _, err := s.theOperator(ctx); err != nil {
			return err
		}
	}
	return s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		if err := tx.LockWorkspace(ctx, tenant); err != nil {
			return err
		}
		for _, p := range people {
			id, err := invent(ctx, tx, tenant, kind, p.Name)
			if err != nil {
				return err
			}
			if id == "" {
				continue
			}
			if err := s.employ(ctx, tx, tenant, ns, id, p.Role); err != nil {
				return err
			}
		}
		return nil
	})
}

// Introduce gives whoever runs the program the name they go by, unless they have one or somebody else does. From then
// on they are on the team of every namespace of the default workspace.
func (s *Service) Introduce(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	c, err := s.theOperator(ctx)
	if err != nil || name == "" || len(name) > 80 {
		return err
	}
	return s.DB.Tx(ctx, store.Bind{Tenant: scope.DefaultTenant, User: c.ID}, func(tx store.Tx) error {
		if had, err := tx.Handle(ctx, scope.DefaultTenant, c.ID); err != nil || had != "" {
			return err
		}
		if ok, err := tx.TakeHandle(ctx, scope.DefaultTenant, c.ID, name); err != nil || !ok {
			return err
		}
		c.Name = name
		return tx.UpsertUser(ctx, c.User)
	})
}

// invent finds or makes somebody of a name who is made up, and returns "" when the name is that of a real person.
func invent(ctx context.Context, tx store.Tx, tenant, kind, name string) (string, error) {
	id, err := tx.HandleOwner(ctx, tenant, name)
	switch {
	case err != nil:
		return "", err
	case id != "" && !isInvented(id):
		return "", nil
	case id == "":
		id = kind + store.NewID()
	}
	_, _, err = tx.MembershipOf(ctx, tenant, id)
	if err == nil || !errors.Is(err, store.ErrNotFound) {
		return id, err
	}
	u := store.User{ID: id, Name: name, Kind: store.Person}
	if err := tx.UpsertUser(ctx, u); err != nil {
		return "", err
	}
	member, _ := policy.Builtin(policy.RoleMember)
	return id, addMember(ctx, tx, tenant, u, member.ID, operatorID, member.Actions)
}

// employ gives somebody made up their role.
func (s *Service) employ(ctx context.Context, tx store.Tx, tenant, ns, user, role string) error {
	id, actions, err := staffRole(ctx, tx, tenant, role)
	if err != nil {
		return err
	}
	if ns == "" {
		return setWorkspaceRole(ctx, tx, tenant, user, id, operatorID, actions)
	}
	_, err = put(ctx, tx, tenant, operatorID, access.Grant{SubjectKind: access.SubjectUser, SubjectID: user, Role: id,
		Namespace: ns}, actions)
	return err
}

// staffRole finds the role of an invented team, and makes it when the workspace has none of that name.
func staffRole(ctx context.Context, tx store.Tx, tenant, name string) (string, []string, error) {
	if r, ok := policy.Builtin(name); ok {
		return r.ID, r.Actions, nil
	}
	want, ok := staffRoles[name]
	if !ok {
		return "", nil, invalid("there is no role %q", name)
	}
	have, err := tx.Roles(ctx, tenant)
	if err != nil {
		return "", nil, err
	}
	if i := slices.IndexFunc(have, func(r store.Role) bool { return strings.EqualFold(r.Name, name) }); i >= 0 {
		return have[i].ID, have[i].Actions, nil
	}
	want.ID = "custom-" + store.NewID()[:8]
	return want.ID, want.Actions, tx.CreateRole(ctx, tenant, want)
}

// CopyNamespace gives everybody with a role on one namespace the same role on another, and returns how many there are.
// Whoever has a role on the other one already keeps it.
func (s *Service) CopyNamespace(ctx context.Context, tenant, from, to string) (int, error) {
	n := 0
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		grants, err := grantsOf(ctx, tx, tenant)
		if err != nil {
			return err
		}
		has := map[string]bool{}
		for _, g := range grants {
			if g.Namespace == to {
				has[g.SubjectKind+":"+g.SubjectID] = true
			}
		}
		for _, g := range grants {
			if g.Namespace != from || has[g.SubjectKind+":"+g.SubjectID] {
				continue
			}
			copied := g.Grant
			copied.ID, copied.Namespace = "", to
			if _, err := put(ctx, tx, tenant, g.CreatedBy, copied, g.Actions); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// LeaveNamespace takes back every role on a namespace that is erased, and forgets the made-up people it leaves with
// nothing.
func (s *Service) LeaveNamespace(ctx context.Context, tenant, ns string) error {
	return s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		grants, err := tx.Grants(ctx, tenant)
		if err != nil {
			return err
		}
		busy, gone := map[string]bool{}, map[string]bool{}
		for _, g := range grants {
			switch {
			case g.Namespace == ns:
				if err := tx.DeleteNamespaceGrant(ctx, tenant, g.ID); err != nil {
					return err
				}
				gone[g.SubjectID] = true
			case g.Role != policy.RoleMember:
				busy[g.SubjectID] = true
			}
		}
		for id := range gone {
			if !isInvented(id) || busy[id] {
				continue
			}
			if err := errors.Join(tx.DeleteGrantsOf(ctx, tenant, access.SubjectUser, id),
				tx.RemoveMember(ctx, tenant, id)); err != nil {
				return err
			}
		}
		return nil
	})
}
