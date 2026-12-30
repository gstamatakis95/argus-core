// A test of the streams of argus.yaml: from a message in Kafka to a document in the namespace of its stream.

package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// TestStream writes a message to a topic and finds it in the namespace of its stream. A mapping that cannot work ends
// the work at once.
func TestStream(t *testing.T) {
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "events"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	from := config.Stream{Name: "crm", Kind: config.Kafka, Brokers: c.ListenAddrs(), Topic: "events", Group: "argus",
		Map: `{id: .key, text: .note}`, Namespace: "sales"}
	cfg := server.Config{Streams: []config.Stream{from}, Settings: config.Settings{Settings: &settingsv1.Settings{
		Extraction: &settingsv1.Extraction{ReadNew: proto.String("all")}}}}
	s := open(t, dbtest.Database(t), server.Options{Token: "root", Config: cfg})
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan error, 1)
	go func() { over <- s.Work(ctx) }()
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.DefaultProduceTopic("events"))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	r := &kgo.Record{Value: []byte(`{"key":"C-1","note":"Acme Corp pays 40 euros a month."}`)}
	if err := cl.ProduceSync(ctx, r).FirstErr(); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	soon(t, "the message is a document", func() bool {
		_, body := look(t, ts.URL+"/ui/documents", "root", "sales")
		return strings.Contains(body, "crm/C-1")
	})
	stop()
	select {
	case err := <-over:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the work did not stop")
	}
	cfg.Streams[0].Map = "{"
	broken := open(t, dbtest.Database(t), server.Options{Config: cfg})
	if err := broken.Work(t.Context()); err == nil || !strings.Contains(err.Error(), "the stream crm") {
		t.Errorf("a broken mapping: %v", err)
	}
}

// TestStreamWaitsForItsWorkspace listens for a workspace that nobody made. Its messages stay in the queue, so that
// whoever makes a workspace of that name does not find documents from before.
func TestStreamWaitsForItsWorkspace(t *testing.T) {
	queue := stream.NewMemory("crm")
	s := open(t, dbtest.Database(t), server.Options{Token: "root", Streams: []stream.Subscription{{Source: queue,
		Scope: scope.Scope{Tenant: "ghost", Namespace: "default"}}}})
	queue.Send("C-1", `{"id": "C-1", "text": "The old customer pays 40 euros a month."}`)
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := s.Listen(ctx); err != nil {
		t.Fatal(err)
	}
	if queue.Left() != 1 {
		t.Error("the message was taken for a workspace that is not there")
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	if code, b := post(t, ts.URL+"/argus.access.v1.AccessService/CreateWorkspace", "root", "",
		`{"name": "Ghost"}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	ctx, stop = context.WithCancel(t.Context())
	defer stop()
	go func() { _ = s.Listen(ctx) }()
	soon(t, "the message is taken once there is a workspace", func() bool { return queue.Left() == 0 })
}
