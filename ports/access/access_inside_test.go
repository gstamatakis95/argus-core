// Tests of the access port: actions are looked up by procedure and fall back to the procedure's own name.

package access

import (
	"testing"
)

// TestActionOf registers an action and reads it back.
func TestActionOf(t *testing.T) {
	Register(map[string]string{"/x.v1.S/Put": SettingsManage})
	if got := ActionOf("/x.v1.S/Put"); got != SettingsManage {
		t.Fatalf("got %q", got)
	}
	if got := ActionOf("/x.v1.S/Get"); got != "/x.v1.S/Get" {
		t.Fatalf("unregistered procedure gave %q", got)
	}
}
