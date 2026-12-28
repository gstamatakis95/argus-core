// Package accesstest is the set of questions that every access.Engine has to answer alike. Core's own passes it, and so
// must one that a host plugs in.
package accesstest

import (
	"context"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// grants are those of the workspace every case is about: ann reads everywhere and edits calls, the team sales reviews
// calls, and bob holds nothing himself.
var grants = []access.Grant{
	{ID: "g1", SubjectKind: access.SubjectUser, SubjectID: "ann", Role: "viewer",
		Actions: []string{access.OntologyRead, access.WorkspaceRead}},
	{ID: "g2", SubjectKind: access.SubjectUser, SubjectID: "ann", Role: "editor", Namespace: "calls",
		Actions: []string{access.OntologyRead, access.OntologyEdit}},
	{ID: "g3", SubjectKind: access.SubjectTeam, SubjectID: "sales", Role: "reviewer", Namespace: "calls",
		Actions: []string{access.ReviewDecide}},
	{ID: "g4", SubjectKind: access.SubjectTeam, SubjectID: "ann", Role: "owner",
		Actions: []string{access.MembersManage}},
	{ID: "g5", SubjectKind: access.SubjectUser, SubjectID: "sales", Role: "admin",
		Actions: []string{access.SettingsManage}},
}

// Case is one question and the grants that answer it, none for no.
type Case struct {
	Name, Subject, Namespace, Action string
	Teams, Want                      []string
}

// Cases are the questions.
var Cases = []Case{
	{"a right on the workspace", "ann", "", access.WorkspaceRead, nil, []string{"g1"}},
	{"a right on the workspace covers each namespace", "ann", "notes", access.OntologyRead, nil, []string{"g1"}},
	{"rights add up", "ann", "calls", access.OntologyRead, nil, []string{"g1", "g2"}},
	{"a right on one namespace", "ann", "calls", access.OntologyEdit, nil, []string{"g2"}},
	{"a right on one namespace stays there", "ann", "notes", access.OntologyEdit, nil, nil},
	{"a right on one namespace is none on the workspace", "ann", "", access.OntologyEdit, nil, nil},
	{"a right through a team", "bob", "calls", access.ReviewDecide, []string{"ops", "sales"}, []string{"g3"}},
	{"a team's right stays in its namespace", "bob", "", access.ReviewDecide, []string{"sales"}, nil},
	{"nobody outside the team has it", "bob", "calls", access.ReviewDecide, []string{"ops"}, nil},
	{"a person with the name of a team", "ann", "", access.MembersManage, nil, nil},
	{"a team with the name of a person", "bob", "", access.SettingsManage, []string{"sales"}, nil},
	{"an action nobody holds", "ann", "calls", access.SourcesDelete, nil, nil},
	{"a stranger", "eve", "calls", access.OntologyRead, nil, nil},
	{"an empty name", "", "", access.WorkspaceRead, []string{""}, nil},
}

// Run asks an engine every question.
func Run(t *testing.T, e access.Engine) {
	t.Helper()
	for _, c := range Cases {
		t.Run(c.Name, func(t *testing.T) {
			got, err := e.Decide(context.Background(), access.Question{Tenant: "acme", Namespace: c.Namespace,
				Subject: c.Subject, Email: c.Subject + "@example.org", Action: c.Action, Teams: c.Teams, Grants: grants,
				Synced: true})
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(got.Grants)
			if got.Allowed != (len(c.Want) > 0) || !slices.Equal(got.Grants, c.Want) {
				t.Errorf("allowed %v by %v, want %v", got.Allowed, got.Grants, c.Want)
			}
		})
	}
}
