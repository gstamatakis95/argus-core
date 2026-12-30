// Two processes that read the same topic of a Kafka in the process, one of which Kafka takes for dead while it still
// works on its messages.

package load

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream/kafka"
)

// wire is the network of one process, which can be cut.
type wire struct {
	cut   atomic.Bool
	mu    sync.Mutex
	conns []net.Conn
}

// dial connects unless the network is cut.
func (w *wire) dial(ctx context.Context, network, host string) (net.Conn, error) {
	if w.cut.Load() {
		return nil, errors.New("the network is cut")
	}
	c, err := (&net.Dialer{}).DialContext(ctx, network, host)
	if err == nil {
		w.mu.Lock()
		w.conns = append(w.conns, c)
		w.mu.Unlock()
	}
	return c, err
}

// drop cuts the network.
func (w *wire) drop() {
	w.cut.Store(true)
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.conns {
		_ = c.Close()
	}
}

// member opens the topic as one process of the group.
func member(t *testing.T, at []string, w *wire) (kafka.Topic, stream.Reader) {
	t.Helper()
	x, err := kafka.New(kafka.Options{Name: "events", Brokers: at, Topic: "events", Group: "g",
		Client: []kgo.Opt{kgo.Dialer(w.dial), kgo.SessionTimeout(time.Second),
			kgo.HeartbeatInterval(100 * time.Millisecond)}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := x.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return x, r
}

// TestALostMemberOverwritesNothing has a process take the first version of an entry and lose Kafka. Another one gets
// all versions and stores them. Then the first process stores what it still has.
func TestALostMemberOverwritesNothing(t *testing.T) {
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "events"),
		kfake.GroupMinSessionTimeout(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.DefaultProduceTopic("events"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	send := func(value string) {
		if err := cl.ProduceSync(t.Context(), &kgo.Record{Value: []byte(value)}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	d, net := place(t, "uploads"), &wire{}
	send(`{"id":"a","text":"The first text."}`)
	src, lost := member(t, c.ListenAddrs(), net)
	old, err := lost.Next(t.Context())
	if err != nil || len(old) != 1 {
		t.Fatal(old, err)
	}
	net.drop()
	send(`{"id":"a","text":"The second text."}`)
	send(`{"id":"a","text":"The third text."}`)
	_, other := member(t, c.ListenAddrs(), &wire{})
	l, err := NewListener(d, stream.Subscription{Source: src, Scope: team})
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 3; {
		some, err := other.Next(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		n += len(some)
		if err := errors.Join(l.take(t.Context(), some), other.Done(t.Context())); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.take(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	if a := stored(t, d)["events/a"]; a.Body != "The third text.\n" || a.Revision != 3 {
		t.Errorf("the entry says %q in revision %d", a.Body, a.Revision)
	}
}
