// The access actions of AlertsService: reading and following one's own alerts is workspace.read. Keeping a fact
// that ended changes the knowledge graph, so it is review.decide. So does Scan ask for that right when a call moves its
// clock or replays the log (mayMove).

package alerts

import (
	"github.com/gstamatakis95/argus-core/gen/go/argus/alerts/v1/alertsv1connect"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r := access.WorkspaceRead
	access.Register(map[string]string{
		alertsv1connect.AlertsServiceWatchProcedure:       r,
		alertsv1connect.AlertsServiceUnwatchProcedure:     r,
		alertsv1connect.AlertsServiceListWatchesProcedure: r,
		alertsv1connect.AlertsServiceListAlertsProcedure:  r,
		alertsv1connect.AlertsServiceSetStateProcedure:    r,
		alertsv1connect.AlertsServiceStreamProcedure:      r,
		alertsv1connect.AlertsServiceWatchingProcedure:    r,
		alertsv1connect.AlertsServiceScanProcedure:        r,
		alertsv1connect.AlertsServiceCountProcedure:       r,
		alertsv1connect.AlertsServiceMarkReadProcedure:    r,
		alertsv1connect.AlertsServiceDoneAllProcedure:     r,
		alertsv1connect.AlertsServiceGetPrefsProcedure:    r,
		alertsv1connect.AlertsServicePutPrefsProcedure:    r,
		alertsv1connect.AlertsServiceExtendProcedure:      access.ReviewDecide,
	})
}
