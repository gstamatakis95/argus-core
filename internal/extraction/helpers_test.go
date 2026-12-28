// Test helpers: a registry over a fresh schema, and ops written with labels in place of the ids drawn for them.

package extraction

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// openRegistry makes a registry over a fresh schema.
func openRegistry(t *testing.T) *registry.Store {
	t.Helper()
	d := dbtest.Schema(t, store.Migrations(), registry.Migrations())
	st, err := store.Open(context.Background(), d, scope.Default, registry.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	return registry.NewStore(st)
}

// labelled writes ops as JSON with every id of an element the ops add replaced by its label.
func labelled(ops []map[string]any) []string {
	names := map[string]string{}
	for _, op := range ops {
		if id, ok := op["id"].(string); ok {
			names[id], _ = op["label"].(string)
		}
	}
	out := make([]string, len(ops))
	for i, op := range ops {
		c := map[string]any{}
		for k, v := range op {
			if s, ok := v.(string); ok && names[s] != "" {
				v = "<" + names[s] + ">"
			}
			c[k] = v
		}
		b, _ := json.Marshal(store.Normalize(c))
		out[i] = string(b)
	}
	return out
}
