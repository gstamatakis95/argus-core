// Tests of the argus command line.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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

// TestAWrongTelemetryStopsTheStart: a typo in the settings ends the start with a reason, as every other one does, and a
// receiver that is away holds up neither the start nor the end.
func TestAWrongTelemetryStopsTheStart(t *testing.T) {
	t.Setenv("ARGUS_DATABASE_URL", "memory://"+t.Name())
	t.Chdir(t.TempDir())
	defer telemetry.Use(telemetry.Null{})
	for want, set := range map[string][]string{
		`there is no "otpl"`:                  {"--set", "telemetry=otpl"},
		"must start with http:// or https://": {"--set", "telemetry=otlp", "--set", "otlp.url=ftp://x"},
		"name a host":                         {"--set", "telemetry=otlp", "--set", "otlp.url=notaurl"},
	} {
		err := run(t.Context(), append([]string{"serve", "--addr", "127.0.0.1:0"}, set...), io.Discard)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v", set, err)
		}
	}
	ctx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	start := time.Now()
	err := run(ctx, []string{"serve", "--addr", "127.0.0.1:0", "--set", "no_sample=true", "--set", "telemetry=otlp",
		"--set", "otlp.url=http://127.0.0.1:1"}, io.Discard)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("without a receiver: %v", err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("it took %s to stop", took)
	}
}

// TestLoadWithoutAnOntologyIsNoFailure: entries that repeat too little for an ontology are stored and counted as
// unread, and the load says so in place of failing.
func TestLoadWithoutAnOntologyIsNoFailure(t *testing.T) {
	t.Setenv("ARGUS_DATABASE_URL", "memory://"+t.Name())
	t.Chdir(t.TempDir())
	entries := `{"id":"n1","text":"Globex moved everybody to Teams in March. Globex is on the Gold plan."}
{"id":"n2","text":"Initech renewed the Gold plan for two years. Initech has 120 seats."}
{"id":"n3","text":"Dana Reyes is the account owner for Globex. Sam Ito owns Initech."}
`
	var out bytes.Buffer
	if err := loadEntries(t.Context(), []string{"-"}, strings.NewReader(entries), &out); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if !strings.Contains(out.String(), `"left": 3`) || !strings.Contains(out.String(), `"entries": 3`) {
		t.Errorf("it did %s", out.String())
	}
}

// TestLoadStopsWhileItWaits: argus load without a file waits for entries, and ends when it is told to.
func TestLoadStopsWhileItWaits(t *testing.T) {
	t.Setenv("ARGUS_DATABASE_URL", "memory://"+t.Name())
	t.Chdir(t.TempDir())
	silent, keys := io.Pipe()
	defer func() { _ = keys.Close() }()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- loadEntries(ctx, nil, silent, io.Discard) }()
	if _, err := io.WriteString(keys, `{"id": "n1", "text": "Globex is on the Gold plan."}`+"\n"); err != nil {
		t.Fatal(err)
	}
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("it ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it still waits")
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
