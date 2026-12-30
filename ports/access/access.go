// Package access is the access port: who is calling (Authenticator, Principal) and whether they may do what they
// ask (Authorizer). Core's defaults trust the local machine and allow everything, the platform plugs in its own
// token check and permission model. The RPC interceptor authenticates every call, names its action and resource,
// and asks the Authorizer before the handler runs.
package access

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"sync"
)

// Service is the Kind of a caller that is a machine and not a person. It may say whom it acts for.
const Service = "service"

// Principal is who is calling. What belongs to one person, such as their alerts, is reached by the Subject of a
// person, so it is the name they have on the team. Unverified says that nobody checked who calls.
type Principal struct {
	Subject    string
	Kind       string
	Roles      []string
	Tenant     string
	Unverified bool
}

// IsPerson tells whether the caller is a person somebody checked, who may act for nobody else. Any Kind but Service
// is a person.
func (p Principal) IsPerson() bool {
	return !p.Unverified && p.Kind != Service
}

// Authenticator turns a call's headers into a principal.
type Authenticator interface {
	Authenticate(ctx context.Context, h http.Header) (Principal, error)
}

// Local accepts every caller as the local user, the default of a single-user run.
type Local struct{}

// Authenticate returns the local user, unverified.
func (Local) Authenticate(context.Context, http.Header) (Principal, error) {
	return Principal{Subject: "local", Kind: "human", Roles: []string{"admin"}, Unverified: true}, nil
}

// Resource is what a call acts on: one namespace of one tenant.
type Resource struct {
	Tenant    string
	Namespace string
}

// Authorizer decides whether a principal may take an action on a resource. A refusal carries a reason that is
// safe to show the caller. An error means the decision could not be made.
type Authorizer interface {
	Check(ctx context.Context, p Principal, action string, r Resource) (allowed bool, reason string, err error)
}

// AllowAll allows every call, core's default.
type AllowAll struct{}

// Check allows the call.
func (AllowAll) Check(context.Context, Principal, string, Resource) (bool, string, error) {
	return true, "", nil
}

// principalKey is the context key of the caller.
type principalKey struct{}

// WithPrincipal returns a context that carries the caller.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalOf returns the caller bound to ctx.
func PrincipalOf(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// authorizerKey is the context key of the authorizer that admitted a call.
type authorizerKey struct{}

// WithAuthorizer returns a context whose later questions go to a.
func WithAuthorizer(ctx context.Context, a Authorizer) context.Context {
	return context.WithValue(ctx, authorizerKey{}, a)
}

// May asks whether the caller of ctx may take an action that only becomes clear from the content of a call, such as
// which agent tool it runs. Every action is allowed when no authorizer is bound.
func May(ctx context.Context, action string, r Resource) (bool, string, error) {
	a, ok := ctx.Value(authorizerKey{}).(Authorizer)
	if !ok || a == nil {
		return true, "", nil
	}
	p, _ := PrincipalOf(ctx)
	return a.Check(ctx, p, action, r)
}

var (
	actionsMu sync.RWMutex
	actions   = map[string]string{}
)

// Register names the action of RPC procedures, as "/argus.settings.v1.SettingsService/Put" -> "settings.manage".
// Domains register their procedures when their package loads, later registrations win.
func Register(byProcedure map[string]string) {
	actionsMu.Lock()
	defer actionsMu.Unlock()
	maps.Copy(actions, byProcedure)
}

// ActionOf returns the action registered for a procedure, else the procedure itself.
func ActionOf(procedure string) string {
	actionsMu.RLock()
	defer actionsMu.RUnlock()
	if a, ok := actions[procedure]; ok {
		return a
	}
	return procedure
}

// The names of the actions every check asks about, shared by core's domains and whoever plugs in.

// Anyone is the action of a call that decides by itself who may do what, or that tells nobody anything of a workspace.
const Anyone = "anyone"

// Actions a call can take.
const (
	WorkspaceRead   = "workspace.read"
	OntologyRead    = "ontology.read"
	OntologyEdit    = "ontology.edit"
	ReviewDecide    = "review.decide"
	SourcesUpload   = "sources.upload"
	SourcesDelete   = "sources.delete"
	ExportRun       = "export.run"
	AskQuery        = "ask.query"
	FactsSuggest    = "facts.suggest"
	SettingsManage  = "settings.manage"
	MembersManage   = "members.manage"
	RulesManage     = "rules.manage"
	RolesManage     = "roles.manage"
	AuditRead       = "audit.read"
	WorkspaceDelete = "workspace.delete"
)

// The catalogue of what people can be allowed to do. A role is a set of these actions.

// Action is one thing somebody can do in a workspace. One that is WorkspaceOnly means nothing on a single namespace.
type Action struct {
	ID            string
	Label         string
	Description   string
	Group         string
	WorkspaceOnly bool
}

// catalogue is every action, in the order the screens show it.
var catalogue = []Action{
	{ID: WorkspaceRead, Label: "Open the workspace", Group: "Knowledge",
		Description: "See the workspace, its namespaces and who is in it"},
	{ID: OntologyRead, Label: "Read the graph", Group: "Knowledge",
		Description: "Browse the ontology, entities, facts, sources and their history"},
	{ID: AskQuery, Label: "Ask the graph", Group: "Knowledge",
		Description: "Ask questions and run searches (may use the workspace's model key)"},
	{ID: FactsSuggest, Label: "Suggest facts", Group: "Knowledge",
		Description: "Send facts and reports of wrong answers for a person to accept, without changing the graph. " +
			"Whoever may edit the ontology has this too"},
	{ID: ExportRun, Label: "Export", Group: "Knowledge",
		Description: "Download OWL, SHACL and JSON exports"},
	{ID: ReviewDecide, Label: "Review", Group: "Curation",
		Description: "Accept, reject and correct what the agents extracted"},
	{ID: OntologyEdit, Label: "Edit the ontology", Group: "Curation",
		Description: "Change classes, relations and instances directly, and approve proposals"},
	{ID: SourcesUpload, Label: "Add sources", Group: "Curation",
		Description: "Upload documents and transcripts for extraction"},
	{ID: SourcesDelete, Label: "Delete sources", Group: "Curation",
		Description: "Delete a source and everything derived from it"},
	{ID: RulesManage, Label: "Manage automations", Group: "Curation",
		Description: "Write, publish and pause rules that send messages, ask models or start agents when the graph " +
			"changes, and answer their questions"},
	{ID: SettingsManage, Label: "Manage settings", Group: "Administration",
		Description: "Model keys, spend limits, namespace configuration, and the places that automations may reach"},
	{ID: MembersManage, Label: "Manage people", Group: "Administration", WorkspaceOnly: true,
		Description: "Add and invite people and agents, change their roles, manage teams and namespace access"},
	{ID: RolesManage, Label: "Manage roles", Group: "Administration", WorkspaceOnly: true,
		Description: "Create and change custom roles"},
	{ID: AuditRead, Label: "Read the audit log", Group: "Administration", WorkspaceOnly: true,
		Description: "See who changed people, roles, grants and invites"},
	{ID: WorkspaceDelete, Label: "Delete the workspace", Group: "Administration", WorkspaceOnly: true,
		Description: "Pause or delete the workspace"},
}

// Catalogue is every action.
func Catalogue() []Action {
	actionsMu.RLock()
	defer actionsMu.RUnlock()
	return slices.Clone(catalogue)
}

// AddActions puts a host's own actions in the catalogue, so that custom roles can hold them. The built-in roles do not
// change, except that an owner may do everything. One that is there already is replaced.
func AddActions(more ...Action) {
	actionsMu.Lock()
	defer actionsMu.Unlock()
	for _, a := range more {
		if i := slices.IndexFunc(catalogue, func(b Action) bool { return a.ID == b.ID }); i >= 0 {
			catalogue[i] = a
			continue
		}
		catalogue = append(catalogue, a)
	}
}

// ActionByID finds an action of the catalogue.
func ActionByID(id string) (Action, bool) {
	actionsMu.RLock()
	defer actionsMu.RUnlock()
	i := slices.IndexFunc(catalogue, func(a Action) bool { return a.ID == id })
	if i < 0 {
		return Action{}, false
	}
	return catalogue[i], true
}

// The question whether somebody may do something, with all it takes to answer it, and who answers it.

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

// The port for a copy of the grants somewhere else, such as a service that decides about rights.

// Follower keeps a copy of every grant. It gets the changes of each grant in order, a failed one again later, and one
// that is out of date by then not at all. A change can arrive twice.
type Follower interface {
	// Put stores a grant as it is now and returns the follower's own id of it. Existing is the id it returned before,
	// or "".
	Put(ctx context.Context, tenant string, g Grant, existing string) (id string, err error)
	// Delete drops a grant by the follower's own id. One that is gone already is no error.
	Delete(ctx context.Context, id string) error
}

// Whose hand a change is made with. An agent's work is live at once, and it stays apart from a person's: it is not
// marked as reviewed, it is not locked against later runs, it teaches extraction no rule, and it does not go
// against what a person confirmed. Every domain that writes for a caller asks here, so that this holds however an agent
// came in.

// Agent is the Kind of a caller that is an agent with an account of its own.
const Agent = "agent"

// OnlyPerson is what an agent is told when it tries to confirm something.
const OnlyPerson = "only a person confirms or decides here. Make the change itself instead, or leave it to a person. " +
	"If the person you work for, whose sign-in you use, just told you to decide this, send it again with " +
	"decided_by_person"

// Yields is what an agent is told when it tries to change what a person made or confirmed.
const Yields = "a person made or confirmed this, so an agent does not change it. Say what is wrong with " +
	"report_wrong_answer or in a comment, and a person decides. If the person you work for, whose sign-in you use, " +
	"just told you to change it, send it again with decided_by_person"

// handKey is the context key of the hand that makes a change.
type handKey struct{}

// Through returns a context whose changes come in through the agent tools. With decided, the person who signed in made
// the decision and the agent only passes it on.
func Through(ctx context.Context, decided bool) context.Context {
	return context.WithValue(ctx, handKey{}, decided)
}

// Decided tells whether a change came in through the agent tools as the decision of the person who signed in.
func Decided(ctx context.Context) bool {
	decided, _ := ctx.Value(handKey{}).(bool)
	return decided
}

// ByAgent tells whether an agent makes the changes of a context: one that is a member of its own, whatever it says, or
// one that uses the sign-in of a person who did not decide this.
func ByAgent(ctx context.Context) bool {
	if p, ok := PrincipalOf(ctx); ok && p.Kind == Agent {
		return true
	}
	decided, through := ctx.Value(handKey{}).(bool)
	return through && !decided
}

// Hand is the kind of author to write down where a caller changes something: human or agent.
func Hand(ctx context.Context) string {
	if ByAgent(ctx) {
		return Agent
	}
	return "human"
}

// HandOf is the kind of author of a change that says it is of a kind. A person's edit is an agent's when an agent makes
// the call: it locks nothing and is refused where a person locked something.
func HandOf(ctx context.Context, kind string) string {
	if kind == "human" {
		return Hand(ctx)
	}
	return kind
}
