// The access actions of RulesService. Looking needs the right to read the ontology. Everything that changes a rule, a
// run needs a right of its own, since a rule can send what the graph knows to places outside. Which places those are is
// a setting, and connections hold keys, so they need the right to manage settings.

package rules

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/rules/v1/rulesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r, m, s := access.OntologyRead, access.RulesManage, access.SettingsManage
	access.Register(map[string]string{
		rulesv1connect.RulesServiceListRulesProcedure:        r,
		rulesv1connect.RulesServiceGetRuleProcedure:          r,
		rulesv1connect.RulesServiceGetHistoryProcedure:       r,
		rulesv1connect.RulesServiceWhyProcedure:              r,
		rulesv1connect.RulesServiceGetCatalogProcedure:       r,
		rulesv1connect.RulesServiceListRunsProcedure:         r,
		rulesv1connect.RulesServiceGetRunProcedure:           r,
		rulesv1connect.RulesServiceListConnectionsProcedure:  r,
		rulesv1connect.RulesServiceTryRuleProcedure:          m,
		rulesv1connect.RulesServiceSaveRuleProcedure:         m,
		rulesv1connect.RulesServicePublishRuleProcedure:      m,
		rulesv1connect.RulesServicePauseRuleProcedure:        m,
		rulesv1connect.RulesServiceDeleteRuleProcedure:       m,
		rulesv1connect.RulesServiceRestoreRuleProcedure:      m,
		rulesv1connect.RulesServiceAnswerRunProcedure:        m,
		rulesv1connect.RulesServiceOfferToolsProcedure:       s,
		rulesv1connect.RulesServicePutConnectionProcedure:    s,
		rulesv1connect.RulesServiceDeleteConnectionProcedure: s,
	})
}
