// The access actions of SettingsService: reading settings is a workspace read, saving them is settings.manage.

package settings

import (
	"github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1/settingsv1connect"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		settingsv1connect.SettingsServiceGetProcedure:             access.WorkspaceRead,
		settingsv1connect.SettingsServiceEffectiveProcedure:       access.WorkspaceRead,
		settingsv1connect.SettingsServiceHistoryProcedure:         access.WorkspaceRead,
		settingsv1connect.SettingsServiceGetGuidanceProcedure:     access.WorkspaceRead,
		settingsv1connect.SettingsServicePreviewGuidanceProcedure: access.WorkspaceRead,
		settingsv1connect.SettingsServiceSetGuidanceProcedure:     access.SettingsManage,
		settingsv1connect.SettingsServicePutProcedure:             access.SettingsManage,
	})
}
