// The names of the actions every check asks about, shared by core's domains and whoever plugs in.

package access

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
