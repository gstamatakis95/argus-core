// The catalogue of what people can be allowed to do. A role is a set of these actions.

package access

import "slices"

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
