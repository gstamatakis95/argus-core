// Tests of the pairs of classes and properties that may be one: the signs that find them and what never makes a pair.

package review

import (
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// found lists the pairs as "loser>winner: reason".
func (e *env) found() string {
	e.t.Helper()
	var out []string
	for _, p := range must(e.r.SchemaPairs(e.ctx)) {
		out = append(out, p.B.Label+">"+p.A.Label+": "+p.Why)
	}
	return strings.Join(out, "\n")
}

// change applies ops to the ontology.
func (e *env) change(ops ...registry.Op) {
	e.t.Helper()
	if _, failed, _, err := e.reg.ApplyOps(e.ctx, ops, "agent", "discovery", ""); err != nil || len(failed) > 0 {
		e.t.Fatalf("change: %v %v", err, failed)
	}
}

// TestSchemaPairs adds one look-alike after another to a world without any.
func TestSchemaPairs(t *testing.T) {
	e := newEnv(t)
	e.world()
	failIf(t, e.found() != "", "a clean ontology has pairs: %s", e.found())
	e.change(registry.Op{"op": "add_class", "id": "c_accs", "label": "acount"},
		registry.Op{"op": "add_class", "id": "c_firm", "label": "firm"})
	failIf(t, !strings.Contains(e.found(), "acount>account"), "a misspelling is not found: %q", e.found())
	failIf(t, strings.Contains(e.found(), "firm"), "firm is like nothing yet: %q", e.found())
	e.entity("Acme Corp", "c_firm")
	e.entity("Globex", "c_firm")
	failIf(t, !strings.Contains(e.found(), "firm>account"), "two that hold the same are not found: %q", e.found())
	must(e.r.AddRule(e.ctx, "cannot_merge", map[string]any{"kind": "class", "a": "firm", "b": "account",
		"a_id": "c_firm", "b_id": "c_acc"}, "Maria", "review"))
	failIf(t, strings.Contains(e.found(), "firm>"), "kept apart and still offered: %q", e.found())
}

// TestInventedDefinitionsMakeNoPair leaves out definitions that only quote one use of a property.
func TestInventedDefinitionsMakeNoPair(t *testing.T) {
	e := newEnv(t)
	e.change(registry.Op{"op": "set_definition", "target": "p_uses", "definition": madeUp + " Acme works with SSO."},
		registry.Op{"op": "set_definition", "target": "p_sub", "definition": madeUp + " Acme works with SSO."})
	failIf(t, e.found() != "", "pairs: %s", e.found())
}
