// Tests of the algorithms that arrange groups with a model.

package shape

import (
	"context"
	"encoding/json"
	"testing"
)

// saying is a stand-in for a model that always gives the same answer.
type saying string

// Ask gives the answer.
func (s saying) Ask(_ context.Context, _ string, _ any, _ map[string]any, out any) error {
	return json.Unmarshal([]byte(s), out)
}

// TestGroupsWithNothingInCommon makes no subject of the groups that a model leaves out, and keeps the draft by words
// when it leaves out all of them.
func TestGroupsWithNothingInCommon(t *testing.T) {
	c, _ := kinds(t)
	groups := standardGroups
	groups.Least = 2
	plain, err := groups.Build(t.Context(), c, Plan{Depth: 2})
	if err != nil || len(finest(plain)) < 3 {
		t.Fatalf("the draft by words has %d subjects, %v", len(plain), err)
	}
	a := Arrange{Groups: groups, Examples: 1, ask: saying(`{"subjects": [{"label": "Money", "groups": [0, 1]}]}`)}
	got, err := a.Build(t.Context(), c, Plan{Depth: 2})
	if err != nil || len(got) != 1 || got[0].Label != "Money" || len(got[0].Texts) == 0 {
		t.Errorf("%s %v", outlined(got), err)
	}
	a.ask = saying(`{"subjects": []}`)
	if got, err = a.Build(t.Context(), c, Plan{Depth: 2}); err != nil || outlined(got) != outlined(plain) {
		t.Errorf("%s %v, want %s", outlined(got), err, outlined(plain))
	}
}
