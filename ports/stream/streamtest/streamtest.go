// Package streamtest is the contract of a queue that Argus reads from (ports/stream) as tests. The one in memory and
// the one in Kafka pass Run, and so should yours.
package streamtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
)

// patience is how long a message may take to come.
const patience = 30 * time.Second

// Run runs the contract against an empty source. send writes a message with a key to its queue.
func Run(t *testing.T, s stream.Source, send func(key, value string)) {
	var want []string
	write := func(n int) {
		for range n {
			v := fmt.Sprintf(`{"n":%d}`, len(want))
			send("k", v)
			want = append(want, v)
		}
	}
	write(3)
	first := read(t, s, 3, false)
	check(t, "the first time", first, want)
	again := read(t, s, 3, true)
	check(t, "again, since nobody was done with them", again, want)
	if first[0].Place != again[0].Place || first[0].Place == first[1].Place {
		t.Errorf("the places are %q and then %q", first, again)
	}
	if a, b := first[0], first[1]; a.Line == "" || a.Line != b.Line || a.Rank >= b.Rank ||
		a.Line != again[0].Line || a.Rank != again[0].Rank {
		t.Errorf("messages with one key are not in order: %+v and %+v, and again %+v", a, b, again[0])
	}
	if first[0].Key != "k" || first[0].At.IsZero() {
		t.Errorf("a message came as %+v", first[0])
	}
	write(2)
	check(t, "after the ones that were done", read(t, s, 2, true), want[3:])
	quiet(t, s)
}

// read opens the source, reads n messages and says whether they are done.
func read(t *testing.T, s stream.Source, n int, done bool) []stream.Message {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), patience)
	defer stop()
	r, err := s.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var out []stream.Message
	for len(out) < n {
		some, err := r.Next(ctx)
		if err != nil {
			t.Fatalf("after %d of %d messages: %v", len(out), n, err)
		}
		out = append(out, some...)
		if !done {
			continue
		}
		if err := r.Done(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// check compares what came with what was written.
func check(t *testing.T, when string, got []stream.Message, want []string) {
	t.Helper()
	have := make([]string, len(got))
	for i, m := range got {
		have[i] = string(m.Value)
	}
	if !slices.Equal(have, want) {
		t.Fatalf("%s: %q, want %q", when, have, want)
	}
}

// quiet checks that waiting ends with the context when there is no message.
func quiet(t *testing.T, s stream.Source) {
	t.Helper()
	r, err := s.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if some, err := r.Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("with nothing to read: %q %v", some, err)
	}
}
