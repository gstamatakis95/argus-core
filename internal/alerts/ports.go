// The seams to the team and review side (the review domain owns them): who is on the team, who confirmed or edited
// a fact, who has it assigned, who owns a class, the in-app notifications that carry an alert's read state and the
// team's event feed. MemTeam serves tests and a process that runs without the review domain.

package alerts

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// Roles are the team roles, lowest first.
var Roles = []string{"viewer", "curator", "steward", "admin"}

// rank is the place of a role in Roles, -1 when unknown.
func rank(role string) int {
	return slices.Index(Roles, role)
}

// Member is one active person on the team.
type Member struct {
	Name string
	Role string
}

// Tag is a review tag with who set it.
type Tag struct {
	Tag string
	By  string
}

// Notification is one in-app notification.
type Notification struct {
	ID     string
	Member string
	Kind   string
	Text   string
	Link   string
	Actor  string
	Read   bool
}

// Team is what alerts needs of the team and review side. Notify stores the notification under its ID when it has one.
type Team interface {
	Members(ctx context.Context) ([]Member, error)
	Tagged(ctx context.Context) (map[string]Tag, error)
	Assigned(ctx context.Context) (map[string][]string, error)
	Owners(ctx context.Context) (map[string]string, error)
	Notify(ctx context.Context, n Notification) (string, error)
	ReadState(ctx context.Context, ids []string) (map[string]bool, error)
	MarkRead(ctx context.Context, ids []string) (int, error)
	Event(ctx context.Context, kind, actor, text, link, targetID string) error
}

// memberOf finds an active member by name, case and surrounding space ignored, as team.member does.
func memberOf(ctx context.Context, t Team, name string) (*Member, error) {
	if strings.TrimSpace(name) == "" {
		return nil, nil
	}
	ms, err := t.Members(ctx)
	if err != nil {
		return nil, err
	}
	want := strings.ToLower(strings.TrimSpace(name))
	for _, m := range ms {
		if strings.ToLower(m.Name) == want {
			return &m, nil
		}
	}
	return nil, nil
}

// MemTeam keeps the team, tags, assignments, owners, notifications and events in memory.
type MemTeam struct {
	mu       sync.Mutex
	members  []Member
	tags     map[string]Tag
	assigned map[string][]string
	owners   map[string]string
	notes    []Notification
	Events   []store.Row
}

// NewMemTeam makes an empty team.
func NewMemTeam() *MemTeam {
	return &MemTeam{tags: map[string]Tag{}, assigned: map[string][]string{}, owners: map[string]string{}}
}

// AddMember adds a person with a role.
func (m *MemTeam) AddMember(name, role string) *MemTeam {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.members = append(m.members, Member{Name: name, Role: role})
	slices.SortFunc(m.members, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
	return m
}

// SetTag records a review tag of a target by a person.
func (m *MemTeam) SetTag(targetID, tag, by string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tags[targetID] = Tag{Tag: tag, By: by}
}

// Assign gives a target to a person.
func (m *MemTeam) Assign(targetID, who string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.assigned[targetID] = append(m.assigned[targetID], who)
}

// Own makes a person the owner of a class.
func (m *MemTeam) Own(classID, who string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.owners[classID] = who
}

// Members lists the members by name.
func (m *MemTeam) Members(context.Context) ([]Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.members), nil
}

// Tagged returns the ACCEPTED and REVIEWED tags by target.
func (m *MemTeam) Tagged(context.Context) (map[string]Tag, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Tag{}
	for k, t := range m.tags {
		if t.Tag == "ACCEPTED" || t.Tag == "REVIEWED" {
			out[k] = t
		}
	}
	return out, nil
}

// Assigned returns the open assignments: target to assignees.
func (m *MemTeam) Assigned(context.Context) (map[string][]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]string{}
	for k, v := range m.assigned {
		out[k] = slices.Clone(v)
	}
	return out, nil
}

// Owners returns the owner of each owned class.
func (m *MemTeam) Owners(context.Context) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for k, v := range m.owners {
		out[k] = v
	}
	return out, nil
}

// Notify stores an unread notification and returns its id.
func (m *MemTeam) Notify(_ context.Context, n Notification) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n.ID == "" {
		n.ID = textutil.NewID("not")
	}
	m.notes = append(m.notes, n)
	return n.ID, nil
}

// Notifications lists a person's notifications, newest first.
func (m *MemTeam) Notifications(member string) []Notification {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Notification
	for i := len(m.notes) - 1; i >= 0; i-- {
		if m.notes[i].Member == member {
			out = append(out, m.notes[i])
		}
	}
	return out
}

// ReadState returns whether each known notification was read.
func (m *MemTeam) ReadState(_ context.Context, ids []string) (map[string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]bool{}
	for _, n := range m.notes {
		if slices.Contains(ids, n.ID) {
			out[n.ID] = n.Read
		}
	}
	return out, nil
}

// MarkRead marks notifications read and returns how many were unread.
func (m *MemTeam) MarkRead(_ context.Context, ids []string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for i := range m.notes {
		if slices.Contains(ids, m.notes[i].ID) && !m.notes[i].Read {
			m.notes[i].Read = true
			n++
		}
	}
	return n, nil
}

// Event appends to the team's event feed.
func (m *MemTeam) Event(_ context.Context, kind, actor, text, link, targetID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Events = append(m.Events, store.Row{"kind": kind, "actor": actor, "text": text, "link": link,
		"target_id": targetID})
	return nil
}
