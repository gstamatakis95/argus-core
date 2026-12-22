// BenchService over HTTP on the fixtures: list, a DialogRE run and the report of it.

package public

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"

	benchv1 "github.com/gstamatakis95/argus-core/gen/go/argus/bench/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/bench/v1/benchv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
)

// TestBenchService lists, refuses a model backend, runs DialogRE and reports it.
func TestBenchService(t *testing.T) {
	srv := rpc.NewServer(nil)
	srv.Mount(NewService(dbtest.URL(t)).Mount())
	ts := httptest.NewServer(srv.Mux)
	defer ts.Close()
	c := benchv1connect.NewBenchServiceClient(ts.Client(), ts.URL)
	ctx := context.Background()
	list, err := c.ListBenchmarks(ctx, connect.NewRequest(&benchv1.ListBenchmarksRequest{}))
	if err != nil || len(list.Msg.GetBenchmarks()) != len(Benchmarks) {
		t.Fatalf("list: %v %v", list, err)
	}
	run := func(req *benchv1.RunRequest) ([]*benchv1.Score, error) {
		st, err := c.Run(ctx, connect.NewRequest(req))
		if err != nil {
			return nil, err
		}
		var scores []*benchv1.Score
		for st.Receive() {
			if s := st.Msg().GetScores(); len(s) > 0 {
				scores = s
			}
		}
		return scores, st.Err()
	}
	if _, err := run(&benchv1.RunRequest{BenchmarkId: "dialogre", Backend: "claude"}); connect.CodeOf(err) !=
		connect.CodeInvalidArgument {
		t.Fatalf("a model backend should be refused, got %v", err)
	}
	scores, err := run(&benchv1.RunRequest{BenchmarkId: "dialogre"})
	if err != nil || len(scores) == 0 {
		t.Fatalf("run: %v %v", scores, err)
	}
	rep, err := c.Report(ctx, connect.NewRequest(&benchv1.ReportRequest{BenchmarkIds: []string{"dialogre"}}))
	if err != nil || !strings.Contains(rep.Msg.GetMarkdown(), "| dialogre | f1 |") {
		t.Fatalf("report: %v %v", rep, err)
	}
}
