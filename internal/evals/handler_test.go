// EvalsService over HTTP: a knowledge run streams its result, which Get, List and Compare then read.

package evals

import (
	"context"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"

	evalsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/evals/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/evals/v1/evalsv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// runOnce runs one suite and returns the streamed result.
func runOnce(t *testing.T, c evalsv1connect.EvalsServiceClient, req *evalsv1.RunRequest) (*evalsv1.Result, error) {
	t.Helper()
	st, err := c.Run(context.Background(), connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	var res *evalsv1.Result
	for st.Receive() {
		if r := st.Msg().GetResult(); r != nil {
			res = r
		}
	}
	return res, st.Err()
}

// evalsClient serves EvalsService and returns a client of it.
func evalsClient(t *testing.T) evalsv1connect.EvalsServiceClient {
	srv := rpc.NewServer(nil)
	srv.Mount(NewService(dbtest.URL(t)).Mount())
	ts := httptest.NewServer(srv.Mux)
	t.Cleanup(ts.Close)
	return evalsv1connect.NewEvalsServiceClient(ts.Client(), ts.URL)
}

// TestEvalsServiceRefuses checks the requests the service does not run, and the access action of Run.
func TestEvalsServiceRefuses(t *testing.T) {
	c := evalsClient(t)
	if _, err := runOnce(t, c, &evalsv1.RunRequest{Suite: "pipeline", Backend: "claude"}); connect.CodeOf(err) !=
		connect.CodeInvalidArgument {
		t.Fatalf("a model backend should be refused, got %v", err)
	}
	if _, err := runOnce(t, c, &evalsv1.RunRequest{Suite: "valid_time"}); connect.CodeOf(err) !=
		connect.CodeUnimplemented {
		t.Fatalf("valid_time should be unimplemented, got %v", err)
	}
	if access.ActionOf(evalsv1connect.EvalsServiceRunProcedure) != access.SettingsManage {
		t.Fatal("Run should be registered as settings.manage")
	}
}

// TestEvalsService runs the knowledge suite twice and reads the results back.
func TestEvalsService(t *testing.T) {
	c := evalsClient(t)
	ctx := context.Background()
	a, err := runOnce(t, c, &evalsv1.RunRequest{Suite: "knowledge"})
	if err != nil {
		t.Fatal(err)
	}
	if !a.GetPassed() || len(a.GetGates()) == 0 || a.GetMetrics()["merge_precision"] != 1 {
		t.Fatalf("knowledge result: %v", a)
	}
	b, err := runOnce(t, c, &evalsv1.RunRequest{Suite: "knowledge"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Get(ctx, connect.NewRequest(&evalsv1.GetRequest{Id: a.GetId()}))
	if err != nil || got.Msg.GetId() != a.GetId() {
		t.Fatalf("get: %v %v", got, err)
	}
	list, err := c.List(ctx, connect.NewRequest(&evalsv1.ListRequest{Suite: "knowledge"}))
	if err != nil || len(list.Msg.GetResults()) != 2 || list.Msg.GetResults()[0].GetId() != b.GetId() {
		t.Fatalf("list: %v %v", list, err)
	}
	cmp, err := c.Compare(ctx, connect.NewRequest(&evalsv1.CompareRequest{BaselineId: a.GetId(),
		CandidateId: b.GetId()}))
	if err != nil || len(cmp.Msg.GetRegressions())+len(cmp.Msg.GetImprovements()) != 0 {
		t.Fatalf("compare: %v %v", cmp, err)
	}
	if _, err := c.Get(ctx, connect.NewRequest(&evalsv1.GetRequest{Id: "evr_none"})); connect.CodeOf(err) !=
		connect.CodeNotFound {
		t.Fatalf("unknown id: %v", err)
	}
}

// TestGateOf reads the gate shapes of every suite.
func TestGateOf(t *testing.T) {
	g := gateOf(M{"id": "A4", "gate": "ece", "value": 0.06, "threshold": "<= 0.05", "passed": false},
		map[string]bool{"A4": true})
	if g.Id != "A4" || g.Op != "<=" || g.Threshold != 0.05 || !g.KnownFail || g.Passed {
		t.Fatalf("active gate: %v", g)
	}
	g = gateOf(M{"gate": "T3 violations", "kind": "hard", "metric": "violations_e2e", "value": 0.0, "op": "<=",
		"threshold": 0.0, "passed": true}, nil)
	if g.Id != "T3 violations" || g.Metric != "violations_e2e" || !g.Hard || !g.Passed {
		t.Fatalf("pipeline gate: %v", g)
	}
	g = gateOf(M{"metric": "ece", "op": "<=", "threshold": 0.05, "value": 0.07, "pass": false},
		map[string]bool{"ece": true})
	if g.Id != "ece" || !g.KnownFail {
		t.Fatalf("align gate: %v", g)
	}
}
