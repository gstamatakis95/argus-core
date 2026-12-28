// What the calls of this service need: nothing that is asked in front of them. Each one asks for its own right, because
// what it is about (a workspace, a team, an invite of one's own) stands in the message.

package service

import (
	"fmt"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers every call.
func init() {
	services := accessv1.File_argus_access_v1_access_proto.Services()
	anyone := map[string]string{}
	for i := range services.Len() {
		s := services.Get(i)
		for j := range s.Methods().Len() {
			anyone[fmt.Sprintf("/%s/%s", s.FullName(), s.Methods().Get(j).Name())] = access.Anyone
		}
	}
	access.Register(anyone)
}
