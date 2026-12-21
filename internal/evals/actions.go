// The access actions of EvalsService: reading results is workspace.read; a run, which takes minutes of the server,
// is settings.manage.

package evals

import (
	"github.com/gstamatakis95/argus-core/gen/go/argus/evals/v1/evalsv1connect"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r := access.WorkspaceRead
	access.Register(map[string]string{
		evalsv1connect.EvalsServiceRunProcedure:     access.SettingsManage,
		evalsv1connect.EvalsServiceGetProcedure:     r,
		evalsv1connect.EvalsServiceListProcedure:    r,
		evalsv1connect.EvalsServiceCompareProcedure: r,
	})
}
