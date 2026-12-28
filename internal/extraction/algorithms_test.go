// Tests of swapping the algorithms of extraction: the service runs the discovery and population its settings name,
// with their parameters, notes them on the run, and refuses a parameter that does not exist.

package extraction

import (
	"context"
	"testing"

	"connectrpc.com/connect"

	extractionv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// stubParams are the parameters of the stub population.
type stubParams struct {
	Facts int `json:"facts"`
}

// Run reports facts without reading anything.
func (p stubParams) Run(context.Context, []string, string) (map[string]any, error) {
	return map[string]any{"facts": p.Facts}, nil
}

// Unmapped is empty.
func (stubParams) Unmapped() []store.Row { return nil }

// init registers the stub.
func init() {
	algo.Register(Populations, "test_stub", "", stubParams{Facts: 1},
		func(_ PopulationInput, p stubParams) (Populator, error) { return p, nil })
}

// TestServiceRunsTheChosenAlgorithms runs a stricter discovery and a population of the test's own.
func TestServiceRunsTheChosenAlgorithms(t *testing.T) {
	s, fx := openService(t)
	ctx, err := kset.WithAlgorithms(context.Background(), algo.Choices{
		"discovery":  {Params: map[string]any{"min_docs": 9, "min_instances": 9}},
		"population": {Name: "test_stub", Params: map[string]any{"facts": 7}}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.StartDiscovery(ctx, connect.NewRequest(&extractionv1.StartDiscoveryRequest{DocumentIds: fx.Train}))
	if err != nil {
		t.Fatal(err)
	}
	if n := d.Msg.GetStatementsProposed(); d.Msg.GetState() != "done" || n >= 38 {
		t.Fatalf("the stricter discovery proposed %d changes, the standard one 38: %v", n, d.Msg)
	}
	r, err := s.Run(ctx, nil, "population", fx.Train[:1], &RunParams{})
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Float(store.Map(r, "stats"), "facts"); got != 7 {
		t.Fatalf("the stub reported %v facts: %v", got, r)
	}
	const want = "discovery=:min_docs=9,min_instances=9,population=test_stub:facts=7"
	if got := store.Str(store.Map(r, "params"), "algorithms"); got != want {
		t.Fatalf("the run noted %q", got)
	}
}

// TestUnknownParameterFailsTheRun checks that stored settings with a parameter that is gone fail the run and say so.
func TestUnknownParameterFailsTheRun(t *testing.T) {
	s, fx := openService(t)
	ctx, err := kset.WithAlgorithms(context.Background(), algo.Choices{
		"discovery": {Params: map[string]any{"gone": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Run(ctx, nil, "discovery", fx.Train[:1], &RunParams{})
	if err != nil {
		t.Fatal(err)
	}
	if store.Str(r, "status") != "failed" || store.Str(r, "error") == "" {
		t.Fatalf("run %v", r)
	}
}

// TestServiceRunsTheProfileDiscovery runs the profile discovery the way a person picks it, without a model.
func TestServiceRunsTheProfileDiscovery(t *testing.T) {
	s, fx := openService(t)
	ctx, err := kset.WithAlgorithms(context.Background(), algo.Choices{"discovery": {Name: "profile"}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.StartDiscovery(ctx, connect.NewRequest(&extractionv1.StartDiscoveryRequest{DocumentIds: fx.Train}))
	if err != nil {
		t.Fatal(err)
	}
	if d.Msg.GetState() != "done" || d.Msg.GetStatementsProposed() < 30 {
		t.Fatalf("discovery %v", d.Msg)
	}
}
