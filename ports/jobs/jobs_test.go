// Tests of the queue as code outside core uses it: uploads that wait, dedupe, tenants, handlers by kind and what
// an operator sees.

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/jobstest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// open gives a queue in a fresh schema.
func open(t *testing.T) *Queue {
	return Of(jobstest.Store(t))
}

// must fails the test on an error.
func must[T any](v T, err error) func(t *testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// acme is the scope the upload tests work in.
var acme = scope.Scope{Tenant: "acme", Namespace: "crm"}

// waiting files an upload that waits for its bytes.
func waiting(t *testing.T, q *Queue) Job {
	t.Helper()
	j, created, err := q.Enqueue(context.Background(), acme, Job{Kind: "upload", State: Waiting,
		Payload: json.RawMessage(`{"size":3}`)})
	if err != nil || !created || j.State != Waiting || j.CreatedAt.IsZero() {
		t.Fatalf("job %+v %v %v", j, created, err)
	}
	return j
}

// TestUploadIsReleasedByItsTenantOnly names the bytes of a waiting job and releases it.
func TestUploadIsReleasedByItsTenantOnly(t *testing.T) {
	ctx, q := context.Background(), open(t)
	j := waiting(t, q)
	if err := q.SetBlob(ctx, "acme", j.ID, "k"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.MarkReady(ctx, "other", j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another tenant released the job: %v", err)
	}
	if got := must(q.MarkReady(ctx, "acme", j.ID))(t); got.State != Ready || got.BlobKey != "k" {
		t.Fatalf("ready job %+v", got)
	}
}

// TestUploadRunsInItsScope runs a released job with the handler of its kind and keeps the result.
func TestUploadRunsInItsScope(t *testing.T) {
	ctx, q := context.Background(), open(t)
	j := waiting(t, q)
	must(q.MarkReady(ctx, "acme", j.ID))(t)
	var ended []string
	w := Worker{OnFinish: func(_ Job, outcome string, _ time.Duration) { ended = append(ended, outcome) },
		Handlers: map[string]Handler{"upload": func(ctx context.Context, j Job) (json.RawMessage, error) {
			if sc, _ := scope.From(ctx); sc != acme {
				t.Errorf("the handler runs in %v", sc)
			}
			return json.RawMessage(`{"facts":2}`), nil
		}}}
	if n := must(q.RunOnce(ctx, w))(t); n != 1 {
		t.Fatalf("ran %d jobs", n)
	}
	if got := must(q.Get(ctx, "acme", j.ID))(t); got.State != Done || got.FinishedAt.IsZero() || len(ended) != 1 ||
		ended[0] != "done" {
		t.Fatalf("done job %+v %v", got, ended)
	}
}

// TestParkedUploadKeepsItsReason parks an upload that broke its announcement.
func TestParkedUploadKeepsItsReason(t *testing.T) {
	ctx, q := context.Background(), open(t)
	j := waiting(t, q)
	if err := q.Park(ctx, "acme", j.ID, "wrong size"); err != nil {
		t.Fatal(err)
	}
	if got := must(q.Get(ctx, "acme", j.ID))(t); got.State != Dead || got.LastError != "wrong size" {
		t.Fatalf("parked job %+v", got)
	}
}

// TestDedupe returns the first job for a repeated key.
func TestDedupe(t *testing.T) {
	ctx, q := context.Background(), open(t)
	first, _, err := q.Enqueue(ctx, scope.Default, Job{Kind: "wiki", DedupeKey: "e1"})
	if err != nil {
		t.Fatal(err)
	}
	again, created, err := q.Enqueue(ctx, scope.Default, Job{Kind: "wiki", DedupeKey: "e1"})
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("repeated key gave %+v %v %v", again, created, err)
	}
}

// TestUnhandledAndRequeue parks a kind nobody handles, counts the table and sends the dead back.
func TestUnhandledAndRequeue(t *testing.T) {
	ctx, q := context.Background(), open(t)
	first, _, err := q.Enqueue(ctx, scope.Default, Job{Kind: "wiki"})
	if err != nil {
		t.Fatal(err)
	}
	counts := func(what string, n int64, err error, want int64) {
		t.Helper()
		if err != nil || n != want {
			t.Fatalf("%s: %d (%v), want %d", what, n, err, want)
		}
	}
	n, err := q.ParkUnhandled(ctx, []string{"wiki"})
	counts("parked of a kind that is handled", n, err, 0)
	n, err = q.ParkUnhandled(ctx, []string{"upload"})
	counts("parked", n, err, 1)
	st := must(q.Stats(ctx))(t)
	if st[Dead].Depth != 1 || st[Ready].Depth != 0 || len(st) != len(States) {
		t.Fatalf("stats %v", st)
	}
	n, err = q.Requeue(ctx, nil, "upload")
	counts("requeued of another kind", n, err, 0)
	n, err = q.Requeue(ctx, []int64{first.ID}, "")
	counts("requeued", n, err, 1)
	n, err = q.Requeue(ctx, nil, "")
	counts("requeued when nothing is dead", n, err, 0)
	if got := must(q.Get(ctx, "default", first.ID))(t); got.State != Ready || got.Attempts != 0 {
		t.Fatalf("requeued job %+v", got)
	}
}
