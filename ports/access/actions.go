// The action names the platform's permission model checks, shared so that core's domains and the platform use
// the same words.

package access

// Actions a call can take.
const (
	WorkspaceRead  = "workspace.read"
	OntologyRead   = "ontology.read"
	OntologyEdit   = "ontology.edit"
	ReviewDecide   = "review.decide"
	SourcesUpload  = "sources.upload"
	SourcesDelete  = "sources.delete"
	ExportRun      = "export.run"
	AskQuery       = "ask.query"
	FactsSuggest   = "facts.suggest"
	SettingsManage = "settings.manage"
	MembersManage  = "members.manage"
	RulesManage    = "rules.manage"
)
