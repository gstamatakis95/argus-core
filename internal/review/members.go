// Who is on the team: the people and agents who can read the namespace, as the access domain has them. This domain only
// keeps when it last saw each of them, and where.

package review

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Member is somebody on the team. Role is the name of the role that lets them do most here, and Actions is all they may
// do. Sample says that they are made up with the sample data: a name on what it says they did, and in no list. For is
// the name of whom an agent works for, empty when nobody with a name added it.
type Member struct {
	ID, Name, Kind, Role string
	Actions              []string
	Sample               bool
	For                  string
}

// Can tells whether a member may take an action.
func (m Member) Can(action string) bool {
	return slices.Contains(m.Actions, action)
}

// Team knows who is on the team of a namespace.
type Team interface {
	Members(ctx context.Context, s scope.Scope) ([]Member, error)
}

// SetTeam sets who knows the team. Without it nobody is on it.
func (r *Review) SetTeam(t Team) {
	r.team = t
}

// Members lists the team by name.
func (r *Review) Members(ctx context.Context) ([]Member, error) {
	if r.team == nil {
		return nil, nil
	}
	ms, err := r.team.Members(ctx, r.st.Scope())
	slices.SortStableFunc(ms, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
	return ms, err
}

// Member finds a member by name, case aside, nil when there is none.
func (r *Review) Member(ctx context.Context, name string) (*Member, error) {
	if strings.TrimSpace(name) == "" {
		return nil, nil
	}
	ms, err := r.Members(ctx)
	i := slices.IndexFunc(ms, func(m Member) bool { return textutil.SameName(m.Name, name) })
	if err != nil || i < 0 {
		return nil, err
	}
	return &ms[i], nil
}

// Agents are the agents that did something here or may, by the name their work is under, each with how to call it: who
// it works for is part of that. One that used the sign-in of a person has the name of that person.
func (r *Review) Agents(ctx context.Context) (map[string]string, error) {
	ms, err := r.Members(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.st.Rows(ctx, AgentChanges, store.Query{Cols: []string{"actor"}})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, x := range rows {
		n := store.Str(x, "actor")
		out[n] = n
	}
	delete(out, "agent")
	for _, m := range ms {
		_, did := out[m.Name]
		switch {
		case m.Kind == access.Agent && m.For != "":
			out[m.Name] = m.Name + ", for " + m.For
		case m.Kind == access.Agent:
			out[m.Name] = m.Name
		case did:
			out[m.Name] = "An agent, for " + m.Name
		}
	}
	return out, nil
}

// teamName is a member's name as the team writes it. The name of someone who is not on the team stays as it is given.
func (r *Review) teamName(ctx context.Context, name string) (string, error) {
	m, err := r.Member(ctx, name)
	if err != nil || m == nil {
		return name, err
	}
	return m.Name, nil
}

// onTeam is a member's name as the team writes it, and an error for someone who is not on the team.
func (r *Review) onTeam(ctx context.Context, name string) (string, error) {
	m, err := r.Member(ctx, name)
	if err != nil || m == nil {
		return "", cmp.Or(err, fault.Invalid("“%s” is not on the team", name))
	}
	return m.Name, nil
}

// Seen notes that a member is here now, looking at a screen.
func (r *Review) Seen(ctx context.Context, name, route string) error {
	cut := []rune(route)
	return r.upsert(ctx, presence, name,
		store.Row{"at": store.Now(), "route": string(cut[:min(len(cut), 200)])})
}

// Sighting is when and where a member was last seen.
type Sighting struct{ At, Route string }

// Sightings are the last sightings of everybody by name.
func (r *Review) Sightings(ctx context.Context) (map[string]Sighting, error) {
	rows, err := r.st.Rows(ctx, presence, store.Query{})
	out := make(map[string]Sighting, len(rows))
	for _, x := range rows {
		out[store.Str(x, "name")] = Sighting{At: store.Str(x, "at"), Route: store.Str(x, "route")}
	}
	return out, err
}
