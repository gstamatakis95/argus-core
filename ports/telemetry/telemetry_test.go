// Tests of the telemetry port: tags are filtered to the catalogue and nothing reaches a sink that is off.

package telemetry

import (
	"context"
	"testing"
)

// TestCatalogueAndSinks checks tag cleaning, the memory sink and model call records.
func TestCatalogueAndSinks(t *testing.T) {
	m := &Memory{}
	Use(m)
	defer Use(Null{})
	Count("argus.search.queries", 1, map[string]string{"mode": "hybrid", "query": "secret"})
	Call(context.Background(), LLMCall{Step: "extract", Model: "m", Provider: "p", Outcome: "ok", InputTokens: 10})
	if m.Total("argus.search.queries", map[string]string{"mode": "hybrid"}) != 1 || len(m.Calls) != 1 {
		t.Fatalf("points %v", m.Points)
	}
	if _, leaked := m.Points[0].Tags["query"]; leaked {
		t.Fatal("a tag outside the catalogue reached the sink")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("an unknown metric panics")
		}
	}()
	Count("argus.nope", 1, nil)
}

// TestTagValuesHoldNoSeparators checks that a value cannot start another tag or metric in what a sink writes.
func TestTagValuesHoldNoSeparators(t *testing.T) {
	m := &Memory{}
	Use(m)
	defer Use(Null{})
	Count("argus.search.queries", 1, map[string]string{"mode": "a,b|c#d\ne"})
	if got := m.Points[0].Tags["mode"]; got != "a_b_c_d_e" {
		t.Fatalf("got %q", got)
	}
}
