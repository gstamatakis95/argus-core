// Tests of the argus command line.

package main

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
)

// TestCommands checks version, help and an unknown command.
func TestCommands(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"version"}, &out); err != nil || out.String() != "dev\n" {
		t.Fatalf("version: %q %v", out.String(), err)
	}
	out.Reset()
	if err := run(context.Background(), []string{"nope"}, &out); err == nil || !bytes.Contains(out.Bytes(),
		[]byte("commands:")) {
		t.Fatalf("unknown command: %v", err)
	}
}

// TestVersionOf shows the version of `go install`, and dev where Go recorded none.
func TestVersionOf(t *testing.T) {
	for recorded, want := range map[string]string{"": "dev", "(devel)": "dev", "v0.3.0": "v0.3.0"} {
		if got := versionOf(recorded); got != want {
			t.Errorf("%q is shown as %q", recorded, got)
		}
	}
}

// until waits for the end of a context, as a server does.
func until(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// TestStoppingWaitsForJobs: serving ends first and running jobs are waited for, though not for ever.
func TestStoppingWaitsForJobs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var finished atomic.Bool
	time.AfterFunc(10*time.Millisecond, cancel)
	err := beside(ctx, time.Minute, until, func(ctx context.Context) error {
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		finished.Store(true)
		return ctx.Err()
	})
	if err != nil || !finished.Load() {
		t.Fatalf("job finished %v, %v", finished.Load(), err)
	}
	stuck := make(chan struct{})
	defer close(stuck)
	start := time.Now()
	if err := beside(ctx, 10*time.Millisecond, until, func(context.Context) error {
		<-stuck
		return nil
	}); err != nil || time.Since(start) > 10*time.Second {
		t.Fatalf("stuck for %s, %v", time.Since(start), err)
	}
}

// TestStoppingFitsTheGracePeriod: Kubernetes ends a process 30 seconds after it asked it to stop.
func TestStoppingFitsTheGracePeriod(t *testing.T) {
	if whole := rpc.Drain + drain; whole > 25*time.Second {
		t.Errorf("stopping takes up to %s", whole)
	}
}

// TestAFailedWorkerStopsTheServer: a process whose worker failed does not go on serving.
func TestAFailedWorkerStopsTheServer(t *testing.T) {
	boom := errors.New("boom")
	if err := beside(context.Background(), time.Minute, until, func(context.Context) error {
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if err := beside(context.Background(), time.Minute, func(context.Context) error { return boom },
		until); !errors.Is(err, boom) {
		t.Fatalf("a server that cannot listen: %v", err)
	}
}
