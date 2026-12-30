// Package store is where the access domain keeps its people, their logins and tokens, workspaces, teams, roles, grants,
// invites, the audit log and the outbox of grant changes. The service knows only the interfaces here. store/pg keeps
// them in Postgres, store/mem in the process, and store/storetest is the suite every adapter has to pass.
//
// These rows belong to people and tenants and not to one namespace, so they do not live in the bitemporal store the
// other domains share. The wall between tenants is the same: a transaction is bound to one, and row-level security
// holds it.
package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// The errors an adapter gives for what the caller can put right. Everything else is a failure of the store.
var (
	ErrNotFound   = errors.New("not found")
	ErrExists     = errors.New("that already exists")
	ErrNotAllowed = errors.New("that value is not allowed")
)

// Bind is who a transaction acts for: the tenant it works in, and the person whose own rows it may also see. A
// transaction never sees or writes the rows of another tenant, except the bound person's own memberships and the
// invites to the bound address with their workspaces. Token is the id of the one access token it may also read.
type Bind struct {
	Tenant string
	User   string
	Email  string
	Token  string
}

// Store opens transactions.
type Store interface {
	// Migrate brings the store to the current layout. Processes starting together may all call it.
	Migrate(ctx context.Context) error
	// Tx runs fn in one transaction bound to b. An error of fn undoes everything it wrote and is returned.
	Tx(ctx context.Context, b Bind, fn func(Tx) error) error
	// Follow keeps every later change of a grant in the outbox. Without it nobody takes them, so none are kept.
	Follow()
	// Outbox runs fn in one transaction over the grant changes of every tenant.
	Outbox(ctx context.Context, fn func(Outbox) error) error
	// Waiting counts the grant changes of every tenant that have not been applied, and the age in seconds of the
	// oldest.
	Waiting(ctx context.Context) (n int, age float64, err error)
	Close()
}

// Tx is one bound transaction. A write that names a row which is not there, or not visible, gives ErrNotFound. One
// that breaks a uniqueness rule gives ErrExists, and one with a bad key or a missing parent gives ErrNotAllowed.
type Tx interface {
	people
	logins
	passwords
	tokens
	workspaces
	teams
	roles
	invites
	audits
}

// people are the persons and agents of every tenant.
type people interface {
	// UpsertUser stores somebody as seen now.
	UpsertUser(ctx context.Context, u User) error
	Users(ctx context.Context, ids []string) (map[string]User, error)
	// PeopleByEmail are the persons with an address, given in lower case.
	PeopleByEmail(ctx context.Context, email string) ([]User, error)
}

// logins are the ways people sign in with an identity provider.
type logins interface {
	// LoginOf finds a login by the provider's own id of the person.
	LoginOf(ctx context.Context, provider, subject string) (Login, error)
	// PutLogin stores a login as seen now, also when it moves to another person.
	PutLogin(ctx context.Context, l Login) error
	// Logins are those of some people, by provider.
	Logins(ctx context.Context, users []string) ([]Login, error)
}

// passwords are the usernames and passwords of people who sign in without an identity provider.
type passwords interface {
	// PasswordOf finds a password by its username, given in lower case.
	PasswordOf(ctx context.Context, username string) (Password, error)
	// Passwords are those of some people, by username.
	Passwords(ctx context.Context, users []string) ([]Password, error)
	// PutPassword stores the username and password of a person, in place of those they had. The username is in lower
	// case, and nobody else has it.
	PutPassword(ctx context.Context, p Password) error
	// DeletePassword takes the username and password of a person away, if they have any, which frees the username.
	DeletePassword(ctx context.Context, user string) error
}

// tokens are access tokens. A transaction reads those of the bound tenant, of the bound person and the bound one.
type tokens interface {
	TokenByID(ctx context.Context, id string) (Token, error)
	// Tokens are those of a person that work in one tenant, or everywhere when tenant is empty, the newest first.
	Tokens(ctx context.Context, tenant, user string) ([]Token, error)
	InsertToken(ctx context.Context, t Token) error
	// UseToken notes that a token was used now.
	UseToken(ctx context.Context, id string) error
	DeleteToken(ctx context.Context, id string) error
	// DeleteTokensOf deletes those of a person that work in one tenant.
	DeleteTokensOf(ctx context.Context, tenant, user string) error
	// TokensMadeFor are the tokens of one tenant that a person made for others, the newest first.
	TokensMadeFor(ctx context.Context, tenant, by string) ([]Token, error)
}

// workspaces are tenants with their members.
type workspaces interface {
	// Enter binds the rest of the transaction to another tenant.
	Enter(ctx context.Context, tenant string) error
	// Act binds the rest of the transaction to another person.
	Act(ctx context.Context, user string) error
	MyWorkspaces(ctx context.Context, user string) ([]Workspace, error)
	WorkspaceByID(ctx context.Context, tenant string) (Workspace, error)
	WorkspaceExists(ctx context.Context, tenant string) (bool, error)
	CreateWorkspace(ctx context.Context, tenant, name, by string) error
	RenameWorkspace(ctx context.Context, tenant, name string) error
	SetWorkspaceState(ctx context.Context, tenant, state string) error
	// DeleteWorkspace deletes a workspace with everything this store keeps of it.
	DeleteWorkspace(ctx context.Context, tenant string) error
	// LockWorkspace makes every other transaction that locks the workspace wait until this one ends.
	LockWorkspace(ctx context.Context, tenant string) error

	Members(ctx context.Context, tenant string) ([]Member, error)
	// CountMembers counts those with a role, or all when role is empty.
	CountMembers(ctx context.Context, tenant, role string) (int, error)
	// MembershipOf reads a person's role and teams.
	MembershipOf(ctx context.Context, tenant, user string) (string, []string, error)
	// MemberByEmail is the id of the member with an address, or "".
	MemberByEmail(ctx context.Context, tenant, email string) (string, error)
	AddMember(ctx context.Context, tenant, user, role, by string) error
	SetMemberRole(ctx context.Context, tenant, user, role string) error
	// RemoveMember also takes the person out of the teams.
	RemoveMember(ctx context.Context, tenant, user string) error

	// Handle is the name somebody goes by in a workspace, also after they left it, or "".
	Handle(ctx context.Context, tenant, user string) (string, error)
	// HandleOwner is the id of whoever goes or went by a name, whatever its case, or "".
	HandleOwner(ctx context.Context, tenant, handle string) (string, error)
	// TakeHandle gives a name to somebody who has none, for good, and tells whether it was free.
	TakeHandle(ctx context.Context, tenant, user, handle string) (bool, error)
}

// teams are groups of members.
type teams interface {
	Teams(ctx context.Context, tenant string) ([]Team, error)
	CreateTeam(ctx context.Context, tenant string, t Team) error
	// UpdateTeam changes the name, the description and the group.
	UpdateTeam(ctx context.Context, tenant string, t Team) error
	DeleteTeam(ctx context.Context, tenant, id string) error
	// AddToTeam adds members. One who is in the team already stays in it.
	AddToTeam(ctx context.Context, tenant, id string, users []string) error
	RemoveFromTeam(ctx context.Context, tenant, id string, users []string) error
}

// roles are the custom roles and what is granted. Every change of a grant also goes to the outbox when it is followed.
type roles interface {
	Roles(ctx context.Context, tenant string) ([]Role, error)
	CreateRole(ctx context.Context, tenant string, r Role) error
	UpdateRole(ctx context.Context, tenant string, r Role) error
	DeleteRole(ctx context.Context, tenant, id string) error
	// RoleUsage counts the grants and pending invites per role.
	RoleUsage(ctx context.Context, tenant string) (map[string]int, error)

	Grants(ctx context.Context, tenant string) ([]Grant, error)
	// GrantsOf are those of some people and teams, given by their ids.
	GrantsOf(ctx context.Context, tenant string, subjects []string) ([]Grant, error)
	// PutGrant creates or replaces the grant of a subject on a scope. Its actions only go to the outbox.
	PutGrant(ctx context.Context, tenant string, g Grant) (Grant, error)
	// DeleteNamespaceGrant deletes one grant on a namespace. The grant of a workspace role is not found.
	DeleteNamespaceGrant(ctx context.Context, tenant, id string) error
	// DeleteGrantsOf deletes every grant of a person or a team.
	DeleteGrantsOf(ctx context.Context, tenant, kind, subject string) error
	// Synced tells whether every grant of the tenant has been followed, and every change of one. A grant from before
	// anybody followed them is not, until it changes.
	Synced(ctx context.Context, tenant string) (bool, error)
}

// invites ask an address to join. A pending invite past its expiry reads as expired.
type invites interface {
	// SentInvites are a workspace's invites, the newest first.
	SentInvites(ctx context.Context, tenant string) ([]Invite, error)
	// InboxInvites are the invites to an address over every workspace, the newest first.
	InboxInvites(ctx context.Context, email string) ([]Invite, error)
	// InviteByID reads one invite and keeps others from deciding it until the transaction ends.
	InviteByID(ctx context.Context, tenant, id string) (Invite, error)
	// InsertInvite stores a pending invite. An address has at most one per workspace.
	InsertInvite(ctx context.Context, in Invite) error
	// ExpirePending marks the pending invites to an address that have run out as expired.
	ExpirePending(ctx context.Context, tenant, email string) error
	// DecideInvite moves an invite out of pending.
	DecideInvite(ctx context.Context, tenant, id, state, by string) error
}

// audits is the audit log.
type audits interface {
	Audit(ctx context.Context, tenant string, e AuditEvent) error
	// AuditPage reads up to limit events older than before (0 for the newest), by action prefix and actor.
	AuditPage(ctx context.Context, tenant string, before int64, limit int, prefix, actor string) ([]AuditEvent, error)
}

// Outbox is one transaction over the grant changes that wait to be applied elsewhere.
type Outbox interface {
	// Due takes the changes that are due, only the newest of each grant. There are none while another transaction sends
	// changes, or two could send those of one grant at once and leave the older one standing.
	Due(ctx context.Context, limit int) ([]Change, error)
	// FollowedAs is the id the other side gave a grant, or "".
	FollowedAs(ctx context.Context, tenant, grant string) (string, error)
	// Applied drops a change and the older ones of its grant and remembers the other side's id, "" for one now deleted.
	Applied(ctx context.Context, c Change, id string) error
	// Failed notes a failure and makes the change due again after wait.
	Failed(ctx context.Context, c Change, wait time.Duration, cause string) error
}

// Change is one change of a grant. Op is put or delete, and a delete carries only the grant's id.
type Change struct {
	ID         int64
	Tenant, Op string
	Grant      access.Grant
	Attempts   int
}

// Kinds of user.
const (
	Person = "person"
	Agent  = "agent"
)

// User is a person or an agent. Verified says that an identity provider checked that the address is theirs. Kind is
// Person when empty.
type User struct {
	ID, Email, Name, Picture, Kind string
	Verified                       bool
	LastSeen                       time.Time
}

// Login is one way a person signs in: a provider and its own id of the person. Email is empty unless the provider
// checked that it is theirs.
type Login struct {
	Provider, Subject, User, Email string
	Groups                         []string
	LastSeen                       time.Time
}

// Password is how a person signs in without a provider. Hash is all that is kept of the password itself. Standard says
// that it is still the one every new installation starts with.
type Password struct {
	User, Username, Hash string
	Standard             bool
	ChangedAt            time.Time
}

// Token is an access token. Hash is all that is kept of its secret. It works in one tenant, or in all of the person's
// when Tenant is empty.
type Token struct {
	ID, Tenant, User, Name, Hash, CreatedBy string
	CreatedAt                               time.Time
	ExpiresAt, UsedAt                       *time.Time
}

// States of a workspace.
const (
	Active   = "active"
	Paused   = "paused"
	Deleting = "deleting"
)

// Workspace is a tenant with the caller's role in it.
type Workspace struct {
	Tenant, Name, MyRole, State string
	Members                     int
	CreatedAt                   time.Time
}

// Member is somebody in a workspace.
type Member struct {
	User      User
	Role      string
	Teams     []string
	JoinedAt  time.Time
	InvitedBy string
	Handle    string
}

// Team is a group of members. Group is the identity provider's group it follows, as "<provider>:<group>".
type Team struct {
	ID, Name, Description, Group string
	Members                      []string
	CreatedAt                    time.Time
}

// Namespace is one knowledge graph of a workspace.
type Namespace struct {
	Name, Description string
	CreatedAt         time.Time
}

// Role is a custom role.
type Role struct {
	ID, Name, Description string
	Actions               []string
}

// Grant is a role on a scope, with who gave it.
type Grant struct {
	access.Grant
	CreatedBy string
	CreatedAt time.Time
}

// NamespaceGrant is a role on a namespace an invite gives.
type NamespaceGrant struct {
	Namespace string `json:"namespace"`
	Role      string `json:"role"`
}

// Invite asks an address to join a workspace.
type Invite struct {
	Tenant, ID, Email, Role, Message, State, InvitedBy, DecidedBy, WorkspaceName string
	RoleName                                                                     string
	Teams, TeamNames                                                             []string
	Grants                                                                       []NamespaceGrant
	CreatedAt, ExpiresAt                                                         time.Time
	DecidedAt                                                                    *time.Time
}

// AuditEvent is one entry of the audit log.
type AuditEvent struct {
	ID                                             int64
	At                                             time.Time
	ActorID, Action, TargetKind, TargetID, Summary string
	Details                                        json.RawMessage
}

// NewID returns a short random id.
func NewID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Which adapter a database URL names.

// Schema is the database schema that holds the access domain.
const Schema = "access"

// Opener opens the store of the database a URL names.
type Opener func(ctx context.Context, url string) (Store, error)

var (
	openersMu sync.RWMutex
	openers   = map[string]Opener{}
)

// Register makes an adapter answer a URL scheme. Adapters call it when they are imported.
func Register(scheme string, o Opener) {
	openersMu.Lock()
	defer openersMu.Unlock()
	openers[scheme] = o
}

// Open opens the store with the adapter the URL's scheme names, and brings it to the current layout.
func Open(ctx context.Context, url string) (Store, error) {
	if url == "" {
		return nil, db.ErrNoURL
	}
	scheme, _, _ := strings.Cut(url, ":")
	openersMu.RLock()
	o := openers[scheme]
	openersMu.RUnlock()
	if o == nil {
		return nil, fmt.Errorf("no access store for %s://", scheme)
	}
	st, err := o(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := st.Migrate(ctx); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}
