// The access actions of RegistryService: reads are ontology.read, exports are export.run and changes are ontology.edit.

package registry

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r := access.OntologyRead
	access.Register(map[string]string{
		registryv1connect.RegistryServiceGetOntologyProcedure:    r,
		registryv1connect.RegistryServiceGetElementProcedure:     r,
		registryv1connect.RegistryServiceFindElementProcedure:    r,
		registryv1connect.RegistryServiceHierarchyProcedure:      r,
		registryv1connect.RegistryServiceIsAProcedure:            r,
		registryv1connect.RegistryServiceListChangeSetsProcedure: r,
		registryv1connect.RegistryServiceDiffProcedure:           r,
		registryv1connect.RegistryServiceValidateProcedure:       r,
		registryv1connect.RegistryServiceExportProcedure:         access.ExportRun,
		registryv1connect.RegistryServiceApplyProcedure:          access.OntologyEdit,
		registryv1connect.RegistryServiceUndoProcedure:           access.OntologyEdit,
	})
}
