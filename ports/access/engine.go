// The question whether somebody may do something, with all it takes to answer it, and who answers it.

package access

import (
	"context"
	"slices"
)

// Kinds of subject that hold a grant.
const (
	SubjectUser = "user"
	SubjectTeam = "team"
)

// Grant is what a role gives a person or a team on one namespace, or on the whole workspace when Namespace is empty.
// Actions are those of the role that mean something there.
type Grant struct {
	ID          string   `json:"id"`
	SubjectKind string   `json:"subject_kind"`
	SubjectID   string   `json:"subject_id"`
	Role        string   `json:"role"`
	Namespace   string   `json:"namespace"`
	Actions     []string `json:"actions"`
}

// Question asks whether a member of a workspace may take an action, on a namespace or on the workspace itself when
// Namespace is empty. Grants are all those of the member and of their teams. Synced says that whoever follows the
// changes of grants has taken every one.
type Question struct {
	Tenant, Namespace, Subject, Email, Action string
	Teams                                     []string
	Grants                                    []Grant
	Synced                                    bool
}

// Decision is an answer, with the ids of the grants that permit it and the name of what decided.
type Decision struct {
	Allowed bool
	Grants  []string
	Engine  string
}

// Engine answers questions. Rights only add up: whatever one grant permits is permitted.
type Engine interface {
	Decide(ctx context.Context, q Question) (Decision, error)
}

// Grants is core's own engine: an action is permitted when a grant of the person or of one of their teams covers it.
type Grants struct{}

// Decide looks through the grants.
func (Grants) Decide(_ context.Context, q Question) (Decision, error) {
	d := Decision{Engine: "core"}
	for _, g := range q.Grants {
		if q.holds(g) && (g.Namespace == "" || g.Namespace == q.Namespace) && slices.Contains(g.Actions, q.Action) {
			d.Grants = append(d.Grants, g.ID)
		}
	}
	slices.Sort(d.Grants)
	d.Allowed = len(d.Grants) > 0
	return d, nil
}

// holds tells whether the grant is the person's own or one of their teams'.
func (q Question) holds(g Grant) bool {
	if g.SubjectKind == SubjectTeam {
		return slices.Contains(q.Teams, g.SubjectID)
	}
	return g.SubjectKind == SubjectUser && g.SubjectID == q.Subject
}
