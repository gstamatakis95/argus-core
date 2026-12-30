// Tests of listening to a queue: what a message becomes, what is refused, and that a failure loses and doubles nothing.

package load

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// apart from the default one, so that a test also sees that the scope is kept.
var team = scope.Scope{Tenant: "acme", Namespace: "team"}

// place opens an empty argus that reads facts from which new documents.
func place(t *testing.T, readNew string) *core.Domains {
	t.Helper()
	s := &settingsv1.Settings{Extraction: &settingsv1.Extraction{ReadNew: proto.String(readNew)}}
	d, err := core.Open(t.Context(), core.Options{URL: dbtest.Database(t),
		Config: config.Config{Settings: config.Settings{Settings: s}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.Access.DB.Tx(t.Context(), store.Bind{Tenant: team.Tenant}, func(tx store.Tx) error {
		return tx.CreateWorkspace(t.Context(), team.Tenant, "Acme", "tester")
	}); err != nil {
		t.Fatal(err)
	}
	return d
}

// listening runs a listener until the test ends.
func listening(t *testing.T, d *core.Domains, src stream.Source, mapping string) {
	t.Helper()
	l, err := NewListener(d, stream.Subscription{Source: src, Map: mapping, Scope: team})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		defer close(over)
		l.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		<-over
	})
}

// drained waits until a queue has only some messages left that are not done.
func drained(t *testing.T, m *stream.Memory, left int) {
	t.Helper()
	for range 600 {
		if m.Left() == left {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%d messages are left, want %d", m.Left(), left)
}

// stored maps the references of the current documents to them.
func stored(t *testing.T, d *core.Domains) map[string]documents.Document {
	t.Helper()
	docs, err := d.Docs.List(scope.With(t.Context(), team), documents.Query{Current: true, Body: true})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]documents.Document{}
	for _, x := range docs {
		out[x.SourceRef] = x
	}
	return out
}

// TestMessages sends every kind of message in one batch.
func TestMessages(t *testing.T) {
	d, m := place(t, "uploads"), stream.NewMemory("events")
	m.Send("", `{"id":"a","text":"Maria owns billing.","happened_at":"2026-03-01"}`)
	m.Send("b", `{"text":"The first text."}`)
	m.Send("b", `{"text":"The second text."}`)
	m.Send("", `{"text":"Nobody named this one."}`)
	m.Send("gone", "")
	m.Send("", "{broken")
	m.Send("", `{"id":"empty"}`)
	m.Send("", `{"id":"when","text":"x","happened_at":"soon"}`)
	m.Send("", `{"id":"last","data":{"status":"down"}}`)
	listening(t, d, m, "")
	drained(t, m, 0)
	got := stored(t, d)
	if len(got) != 4 || got["events/a"].Meta["date"] != "2026-03-01" || got["events/last"].ID == "" {
		t.Errorf("stored %v", got)
	}
	if b := got["events/b"]; b.Body != "The second text.\n" || b.Revision != 2 || b.Meta["date"] == nil {
		t.Errorf("the later message did not win: %+v", b)
	}
	if got["events/3"].Body == "" {
		t.Error("a message without an id and a key was left out")
	}
}

// TestMappedMessages makes entries of messages in another shape. Several entries of one message each need an id.
func TestMappedMessages(t *testing.T) {
	d, m := place(t, "uploads"), stream.NewMemory("orders")
	m.Send("k", `{"lines":[{"no":1,"what":"tea"},{"no":2,"what":"milk"},{"what":"nothing"}]}`)
	listening(t, d, m, `.lines[] | {id: (.no // "" | tostring), text: .what}`)
	drained(t, m, 0)
	if got := stored(t, d); len(got) != 2 || got["orders/2"].Body != "milk\n" {
		t.Errorf("stored %v", got)
	}
	if _, err := NewListener(d, stream.Subscription{Source: m, Map: "{"}); err == nil {
		t.Error("a broken mapping was accepted")
	}
}

// flaky is a queue that cannot be opened at first and forgets once what was done.
type flaky struct {
	*stream.Memory
	opened, done int
}

// Open fails the first time.
func (f *flaky) Open(ctx context.Context) (stream.Reader, error) {
	if f.opened++; f.opened == 1 {
		return nil, errors.New("nobody is there")
	}
	r, err := f.Memory.Open(ctx)
	return flakyReader{r, f}, err
}

// flakyReader reads from a flaky queue.
type flakyReader struct {
	stream.Reader
	f *flaky
}

// Done fails the first time.
func (r flakyReader) Done(ctx context.Context) error {
	if r.f.done++; r.f.done == 1 {
		return errors.New("the line went dead")
	}
	return r.Reader.Done(ctx)
}

// TestTheSameAgain has messages come twice, since the queue did not hear that they were stored.
func TestTheSameAgain(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	t.Cleanup(func() { telemetry.Use(telemetry.Null{}) })
	d, f := place(t, "all"), &flaky{Memory: stream.NewMemory("events")}
	f.Send("a", `{"text":"Maria owns billing."}`)
	f.Send("a", `{"text":"Jonas owns billing."}`)
	f.Send("b", `{"text":"Eva owns search."}`)
	listening(t, d, f, "")
	drained(t, f.Memory, 0)
	got := stored(t, d)
	if len(got) != 2 || got["events/a"].Body != "Jonas owns billing.\n" || got["events/b"].Revision != 1 {
		t.Errorf("stored %+v", got)
	}
	n, err := d.Extraction.Waiting(scope.With(t.Context(), team))
	if err != nil || n != 2 {
		t.Errorf("%d documents wait to be read, %v", n, err)
	}
	if n := mem.Total("argus.stream.interruptions", map[string]string{"stream": "events"}); n != 2 {
		t.Errorf("%v interruptions were reported, want 2", n)
	}
}

// TestPause leaves messages in the queue while too many documents wait to be read, which nobody does here.
func TestPause(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	t.Cleanup(func() { telemetry.Use(telemetry.Null{}) })
	d, m := place(t, "all"), stream.NewMemory("events")
	for n := range mostWaiting {
		m.Send(fmt.Sprint(n), `{"text":"Something happened."}`)
	}
	listening(t, d, m, "")
	drained(t, m, 0)
	m.Send("late", `{"text":"One more."}`)
	time.Sleep(200 * time.Millisecond)
	if m.Left() != 1 {
		t.Error("the stream went on")
	}
	if mem.Total("argus.stream.paused", nil) == 0 {
		t.Error("the pause was not reported")
	}
}

// TestLongNumbersOfAMessageKeepTheirDigits sends an id of 19 digits, as it is and through a mapping.
func TestLongNumbersOfAMessageKeepTheirDigits(t *testing.T) {
	d, m := place(t, "uploads"), stream.NewMemory("events")
	m.Send("", `{"id":"plain","data":{"account":1234567890123456789,"status":"open"}}`)
	m.Send("", `{"ticket":{"key":"mapped","account":1234567890123456789}}`)
	listening(t, d, m, `if .ticket then {id: .ticket.key, data: .ticket} else . end`)
	drained(t, m, 0)
	for ref, x := range stored(t, d) {
		if !strings.Contains(x.Body, "1234567890123456789") {
			t.Errorf("%s was sent with account 1234567890123456789 and is stored as %q", ref, x.Body)
		}
	}
}
