// The access actions of BenchService: listing and reports are workspace.read; a run, which takes minutes of the
// server, is settings.manage.

package public

import (
	"github.com/gstamatakis95/argus-core/gen/go/argus/bench/v1/benchv1connect"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		benchv1connect.BenchServiceListBenchmarksProcedure: access.WorkspaceRead,
		benchv1connect.BenchServiceRunProcedure:            access.SettingsManage,
		benchv1connect.BenchServiceReportProcedure:         access.WorkspaceRead,
	})
}
