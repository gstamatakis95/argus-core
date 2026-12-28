// The access actions of NamespacesService. Cloning needs the right to edit the namespace that is cloned, as creating
// one does. A clone holds nothing its maker could not read there.

package namespaces

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/namespaces/v1/namespacesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		namespacesv1connect.NamespacesServiceListProcedure:   access.WorkspaceRead,
		namespacesv1connect.NamespacesServiceCreateProcedure: access.OntologyEdit,
		namespacesv1connect.NamespacesServiceCloneProcedure:  access.OntologyEdit,
	})
}
