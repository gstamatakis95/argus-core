// Package policy is what a role means: the built-in roles, and which actions of the catalogue (ports/access) a role
// gives on a namespace.
package policy

import (
	"slices"

	"github.com/gstamatakis95/argus-core/ports/access"
)

// Role is a named set of actions.
type Role struct {
	ID          string
	Name        string
	Description string
	Actions     []string
	Builtin     bool
	Rank        int
}

// Built-in role ids, highest first.
const (
	RoleOwner       = "owner"
	RoleAdmin       = "admin"
	RoleEditor      = "editor"
	RoleReviewer    = "reviewer"
	RoleContributor = "contributor"
	RoleViewer      = "viewer"
	RoleMember      = "member"
)

// viewer, contributor, reviewer, editor and admin each add to the role below.
var (
	viewer      = []string{access.WorkspaceRead, access.OntologyRead, access.AskQuery, access.ExportRun}
	contributor = append(slices.Clone(viewer), access.FactsSuggest)
	reviewer    = append(slices.Clone(contributor), access.ReviewDecide)
	editor      = append(slices.Clone(reviewer), access.OntologyEdit, access.SourcesUpload, access.SourcesDelete,
		access.RulesManage)
	admin = append(slices.Clone(editor), access.SettingsManage, access.MembersManage, access.RolesManage,
		access.AuditRead)
)

// builtins are the roles, highest first. The actions of an owner are filled in by Builtins.
var builtins = []Role{
	{ID: RoleOwner, Name: "Owner", Builtin: true, Rank: 6,
		Description: "Everything, including deleting the workspace. A workspace always keeps one."},
	{ID: RoleAdmin, Name: "Admin", Builtin: true, Rank: 5, Actions: admin,
		Description: "Everything but deleting the workspace: people, roles, settings and all knowledge work"},
	{ID: RoleEditor, Name: "Editor", Builtin: true, Rank: 4, Actions: editor,
		Description: "Add sources, edit the ontology, review and write automations"},
	{ID: RoleReviewer, Name: "Reviewer", Builtin: true, Rank: 3, Actions: reviewer,
		Description: "Review the agents' output and read everything"},
	{ID: RoleContributor, Name: "Contributor", Builtin: true, Rank: 2, Actions: contributor,
		Description: "Read, ask, and suggest facts that wait for a person. Made for agents"},
	{ID: RoleViewer, Name: "Viewer", Builtin: true, Rank: 1, Actions: viewer,
		Description: "Read, ask and export"},
	{ID: RoleMember, Name: "Member", Builtin: true, Rank: 0, Actions: []string{access.WorkspaceRead},
		Description: "Only what a role on a namespace or a team gives"},
}

// Builtins are the roles every workspace has, highest first. An owner has every action there is.
func Builtins() []Role {
	out := slices.Clone(builtins)
	all := access.Catalogue()
	out[0].Actions = make([]string, len(all))
	for i, a := range all {
		out[0].Actions[i] = a.ID
	}
	return out
}

// Builtin finds a built-in role.
func Builtin(id string) (Role, bool) {
	all := Builtins()
	i := slices.IndexFunc(all, func(r Role) bool { return r.ID == id })
	if i < 0 {
		return Role{}, false
	}
	return all[i], true
}

// ValidActions reports the first id that is not in the catalogue, or "" when all are.
func ValidActions(ids []string) string {
	for _, id := range ids {
		if _, ok := access.ActionByID(id); !ok {
			return id
		}
	}
	return ""
}

// ScopedActions keeps the actions that mean something on a namespace when the grant is on one.
func ScopedActions(actions []string, onNamespace bool) []string {
	if !onNamespace {
		return slices.Clone(actions)
	}
	out := make([]string, 0, len(actions))
	for _, id := range actions {
		if a, ok := access.ActionByID(id); ok && !a.WorkspaceOnly {
			out = append(out, id)
		}
	}
	return out
}
