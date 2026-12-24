// Who is on the team: the people and agents who can read the namespace, as the access domain has them. This domain only
// keeps when it last saw each of them, and where.

package review

import (
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// Member is somebody on the team. Role is the name of the role that lets them do most here, and Actions is all they may
// do.
type Member struct {
	ID, Name, Kind, Role string
	Actions              []string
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
		return "", firstErr(err, invalid("“%s” is not on the team", name))
	}
	return m.Name, nil
}

// Seen notes that a member is here now, looking at a screen.
func (r *Review) Seen(ctx context.Context, name, route string) error {
	cut := []rune(route)
	vals := store.Row{"at": store.Now(), "route": string(cut[:min(len(cut), 200)])}
	n, err := r.st.Update(ctx, presence, expr.Eq("name", name), "", vals)
	if err != nil || n > 0 {
		return err
	}
	vals["name"] = name
	_, err = r.st.Insert(ctx, presence, vals)
	return err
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
