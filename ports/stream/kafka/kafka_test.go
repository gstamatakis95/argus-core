// The adapter against a Kafka in the process: the contract, two members of one group, and what cannot work.

package kafka

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream/streamtest"
)

// cluster starts a Kafka with one topic and returns its addresses and a call that writes to the topic.
func cluster(t *testing.T, partitions int32, more ...kfake.Opt) ([]string, func(key, value string)) {
	t.Helper()
	c, err := kfake.NewCluster(append(more, kfake.NumBrokers(1), kfake.SeedTopics(partitions, "events"))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.DefaultProduceTopic("events"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	return c.ListenAddrs(), func(key, value string) {
		r := &kgo.Record{Key: []byte(key), Value: []byte(value)}
		if err := cl.ProduceSync(t.Context(), r).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
}

// topic is the topic of a cluster.
func topic(t *testing.T, o Options) Topic {
	t.Helper()
	x, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// TestContract runs core's contract.
func TestContract(t *testing.T) {
	at, send := cluster(t, 3)
	streamtest.Run(t, topic(t, Options{Brokers: at, Topic: "events", Group: "g"}), send)
}

// TestShared has two members of a group read a topic. Together they get every message once, and each gets some.
func TestShared(t *testing.T) {
	at, send := cluster(t, 4)
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	got := make(chan [2]string, 1000)
	for _, who := range []string{"a", "b"} {
		r, err := topic(t, Options{Brokers: at, Topic: "events", Group: "g"}).Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		go follow(ctx, r, who, got)
	}
	by, seen := map[string]int{}, map[string]bool{}
	for n := 0; by["a"] == 0 || by["b"] == 0; n++ {
		send(fmt.Sprint(n), fmt.Sprint(n))
		select {
		case m := <-got:
			by[m[0]]++
			seen[m[1]] = true
		case <-ctx.Done():
			t.Fatalf("one of them got nothing: %v", by)
		}
	}
	if len(seen) != by["a"]+by["b"] {
		t.Errorf("%d messages came %v times", len(seen), by)
	}
}

// follow passes on what a reader gets.
func follow(ctx context.Context, r stream.Reader, who string, got chan<- [2]string) {
	for {
		some, err := r.Next(ctx)
		if err != nil {
			return
		}
		if r.Done(ctx) != nil {
			return
		}
		for _, m := range some {
			got <- [2]string{who, string(m.Value)}
		}
	}
}

// TestSignIn signs in in each way, and is refused with a wrong password.
func TestSignIn(t *testing.T) {
	for _, way := range []string{Plain, ScramSHA256, ScramSHA512} {
		c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "events"), kfake.EnableSASL(),
			kfake.Superuser(strings.ToUpper(way), "ann", "right"))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		for password, fine := range map[string]bool{"right": true, "wrong": false} {
			r, err := topic(t, Options{Brokers: c.ListenAddrs(), Topic: "events", Group: "g", SASL: way, User: "ann",
				Password: password}).Open(t.Context())
			if (err == nil) != fine {
				t.Errorf("%s with the %s password: %v", way, password, err)
			}
			if err == nil {
				r.Close()
			}
		}
	}
}

// TestRefused names what is wrong instead of waiting.
func TestRefused(t *testing.T) {
	at, _ := cluster(t, 1)
	for _, o := range []Options{{Topic: "events", Group: "g"}, {Brokers: at, Group: "g"},
		{Brokers: at, Topic: "events"}, {Brokers: at, Topic: "events", Group: "g", SASL: "magic"}} {
		if _, err := New(o); err == nil {
			t.Errorf("%+v was accepted", o)
		}
	}
	_, err := topic(t, Options{Brokers: at, Topic: "nothing", Group: "g"}).Open(t.Context())
	if err == nil || !strings.Contains(err.Error(), "the topic nothing") {
		t.Errorf("a topic that is not there: %v", err)
	}
}
