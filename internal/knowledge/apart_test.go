// Tests of the rules that keep two entities apart.

package knowledge

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// TestOldRulesStillKeepNamesApart resolves two alike entities that a person kept apart, with rules as they are written
// now and as they were written before signs counted in names.
func TestOldRulesStillKeepNamesApart(t *testing.T) {
	for name, key := range map[string]func(string) string{"now": textutil.EntityKey, "before": unsigned} {
		e := accounts(t)
		a, b := e.entity("Acme 2.0", "c_acc"), e.entity("Acme 2.0 Ltd", "c_acc")
		shared := map[string]string{"SSO": "p_uses", "API": "p_uses", "T1": "p_int", "T2": "p_int"}
		for _, s := range []string{"Acme 2.0", "Acme 2.0 Ltd"} {
			for object, property := range shared {
				e.write(s, property, object, "2024-01-01", "", false)
			}
		}
		must(e.review.AddRule(e.ctx, "cannot_link", map[string]any{"a": key("Acme 2.0"), "b": b}, "ann", "review"))
		must(e.review.AddRule(e.ctx, "cannot_link", map[string]any{"a": key("Acme 2.0 Ltd"), "b": a}, "ann", "review"))
		must(e.k.NewResolver(defaultResParams()).Run(e.ctx, ""))
		for _, id := range []string{a, b} {
			errIf(t, store.Str(e.row(Entities, id), "status") != "active", "a rule of %s: %v was merged", name, id)
		}
	}
}

// TestAnOldRuleIsReadForItsOwnName checks that a key without signs stands for the name it was made for only.
func TestAnOldRuleIsReadForItsOwnName(t *testing.T) {
	names := map[string]string{"e1": "C++ Labs", "e2": "Labs of C", "e3": "C# Labs"}
	apart := ApartIn([]Rule{{Payload: map[string]any{"a": "clabs", "b": "e2"}},
		{Payload: map[string]any{"a": "labsofc", "b": "e1"}}}, func(id string) string { return names[id] })
	for id, want := range map[string]bool{"e1": true, "e3": false} {
		if got := apart[[2]string{textutil.EntityKey(names[id]), "e2"}]; got != want {
			t.Errorf("%s is kept apart: %v", names[id], got)
		}
	}
}
