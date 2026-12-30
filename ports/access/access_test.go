// Access is the access port: who is calling (Authenticator, Principal) and whether they may do what they
// ask (Authorizer). Core's defaults trust the local machine and allow everything, the platform plugs in its own
// token check and permission model. The RPC interceptor authenticates every call, names its action and resource,
// and asks the Authorizer before the handler runs.

package access_test

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
)

// Core's own engine against the questions every engine answers alike.

// TestGrants runs the shared questions.
func TestGrants(t *testing.T) {
	porttest.Access(t, access.Grants{})
}
