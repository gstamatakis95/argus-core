// ExtractionService end to end over the registry, knowledge and extraction schemas: discovery then population as
// runs, the run list, cancel, preview, and the backend the settings pick.

package extraction

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	extractionv1 "github.com/gstamatakis95/argus-core/gen/go/argus/extraction/v1"
	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// openService makes the service over fresh schemas and the fixture's documents.
func openService(t *testing.T) (*Service, *fixture) {
	t.Helper()
	fx, docs := loadFixture(t)
	reg := openRegistry(t)
	d := dbtest.Schema(t, store.Migrations(), Migrations())
	st, err := store.Open(context.Background(), d, scope.Default, Tables...)
	if err != nil {
		t.Fatal(err)
	}
	k := openKnowledge(t, reg, knowledge.NewMemReview())
	return &Service{St: st, Reg: reg, K: k, Docs: docs, Gen: &fakeGen{}}, fx
}

// hasOntology tells whether there is an active class.
func hasOntology(t *testing.T, s *Service) bool {
	t.Helper()
	o, err := s.Reg.Ontology(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	return len(o.ActiveClasses()) > 0
}

// checkRunMetrics expects one discovery that worked and the facts of a population among what was sent.
func checkRunMetrics(t *testing.T, mem *telemetry.Memory) {
	t.Helper()
	if n := mem.Total("argus.runs", map[string]string{"kind": "discovery", "outcome": "done"}); n != 1 {
		t.Errorf("%v discovery runs were counted, want 1", n)
	}
	for _, m := range []string{"argus.run.documents", "argus.run.duration", "argus.discovery.ops"} {
		if mem.Total(m, nil) == 0 {
			t.Errorf("%s was not sent", m)
		}
	}
	if mem.Total("argus.extraction.facts", map[string]string{"outcome": "committed"}) == 0 {
		t.Error("no committed facts were counted")
	}
}

// TestServiceRunsDiscoveryThenPopulation runs both kinds and reads them back.
func TestServiceRunsDiscoveryThenPopulation(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	s, fx := openService(t)
	ctx := context.Background()
	if hasOntology(t, s) {
		t.Fatal("there is an ontology before discovery")
	}
	if _, err := s.StartPopulation(ctx, connect.NewRequest(&extractionv1.StartPopulationRequest{
		DocumentIds: fx.Train[:1]})); err != nil {
		t.Fatal(err)
	}
	dID := discover(t, s, fx)
	pID := populate(t, s, fx)
	checkRuns(t, s)
	checkRunMetrics(t, mem)
	_, err := s.CancelRun(ctx, connect.NewRequest(&extractionv1.GetRunRequest{Id: pID}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("cancel a finished run: %v", err)
	}
	g, err := s.GetRun(ctx, connect.NewRequest(&extractionv1.GetRunRequest{Id: dID}))
	if err != nil || g.Msg.GetKind() != "discovery" {
		t.Fatalf("get %v %v", g, err)
	}
	pr, err := s.Preview(ctx, connect.NewRequest(&extractionv1.PreviewRequest{DocumentId: fx.Test[0]}))
	if err != nil || len(pr.Msg.GetTriples()) == 0 {
		t.Fatalf("preview %v %v", pr, err)
	}
}

// discover runs discovery over the training documents, checks it and returns its run id.
func discover(t *testing.T, s *Service, fx *fixture) string {
	t.Helper()
	ctx := context.Background()
	d, err := s.StartDiscovery(ctx, connect.NewRequest(&extractionv1.StartDiscoveryRequest{DocumentIds: fx.Train}))
	if err != nil {
		t.Fatal(err)
	}
	if d.Msg.GetState() != "done" || d.Msg.GetStatementsProposed() != 38 || d.Msg.GetRegistryChangesetId() == "" {
		t.Fatalf("discovery %v", d.Msg)
	}
	if !hasOntology(t, s) {
		t.Fatal("no ontology after discovery")
	}
	return d.Msg.GetId()
}

// populate runs population over the training documents, checks it and returns its run id.
func populate(t *testing.T, s *Service, fx *fixture) string {
	t.Helper()
	p, err := s.StartPopulation(context.Background(),
		connect.NewRequest(&extractionv1.StartPopulationRequest{DocumentIds: fx.Train}))
	if err != nil {
		t.Fatal(err)
	}
	if p.Msg.GetState() != "done" || p.Msg.GetFactsWritten() != 318 || p.Msg.GetDocuments() != int32(len(fx.Train)) {
		t.Fatalf("population %v", p.Msg)
	}
	return p.Msg.GetId()
}

// checkRuns fails unless the three runs are listed and only the population before discovery failed.
func checkRuns(t *testing.T, s *Service) {
	t.Helper()
	l, err := s.ListRuns(context.Background(), connect.NewRequest(&extractionv1.ListRunsRequest{}))
	if err != nil || len(l.Msg.GetRuns()) != 3 {
		t.Fatalf("runs %v %v", l, err)
	}
	failed := 0
	for _, r := range l.Msg.GetRuns() {
		if r.GetState() == "failed" {
			failed++
			if r.GetError() != ErrNoOntology.Error() {
				t.Fatalf("error %q", r.GetError())
			}
		}
	}
	if failed != 1 {
		t.Fatalf("%d failed runs", failed)
	}
}

// TestModelsOffForceTheHeuristicBackend picks the model backend only when model calls are on.
func TestModelsOffForceTheHeuristicBackend(t *testing.T) {
	s := &Service{Gen: &fakeGen{}}
	model := &settingsv1.Settings{Extraction: &settingsv1.Extraction{Backend: proto.String("model")}}
	ctx := kset.WithOverrides(context.Background(), model)
	if _, ok := s.Backend(ctx, nil, "").(*Model); !ok {
		t.Fatal("the model backend was not picked")
	}
	for _, name := range kset.Backends[1:] {
		named := &settingsv1.Settings{Extraction: &settingsv1.Extraction{Backend: proto.String(name)}}
		if _, ok := s.Backend(kset.WithOverrides(context.Background(), named), nil, "").(*Model); !ok {
			t.Fatalf("the setting %q did not pick the model backend", name)
		}
	}
	off := proto.Clone(model).(*settingsv1.Settings)
	off.Llm = &settingsv1.LLM{Off: proto.Bool(true)}
	if _, ok := s.Backend(kset.WithOverrides(context.Background(), off), nil, "").(*Heuristic); !ok {
		t.Fatal("models off did not force the heuristic backend")
	}
	step := proto.Clone(model).(*settingsv1.Settings)
	step.Llm = &settingsv1.LLM{DisabledSteps: []string{"extract"}}
	if _, ok := s.Backend(kset.WithOverrides(context.Background(), step), nil, "").(*Heuristic); !ok {
		t.Fatal("extract off did not force the heuristic backend")
	}
	if _, ok := (&Service{}).Backend(ctx, nil, "").(*Heuristic); !ok {
		t.Fatal("no generator should give the heuristic backend")
	}
}
