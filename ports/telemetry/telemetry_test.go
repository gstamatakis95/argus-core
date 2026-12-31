// Tests of the telemetry port: tags are filtered to the catalogue and nothing reaches a sink that is off.

package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"strings"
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

// TestASinkThatCannotStartSaysSo: a name that nobody registered and a sink that fails are errors with a reason, while
// the log goes to the telemetry as it does in the program. A sink may ask for the current one while it starts.
func TestASinkThatCannotStartSaysSo(t *testing.T) {
	before := slog.Default()
	slog.SetDefault(slog.New(Logs(slog.NewTextHandler(new(strings.Builder), nil))))
	defer slog.SetDefault(before)
	defer Use(Null{})
	Register("broken", func() (Sink, error) {
		slog.Info("starting", "on", Enabled())
		return nil, errors.New("no address")
	})
	for name, want := range map[string]string{"otpl": "log, none", "broken": "no address"} {
		Use(&Memory{})
		if err := Configure(name); err == nil || !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
		if Enabled() {
			t.Errorf("%s: telemetry is on", name)
		}
	}
	if err := Configure(""); err != nil || Enabled() {
		t.Errorf("no name: %v, on %v", err, Enabled())
	}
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
