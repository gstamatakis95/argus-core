// Package kafka reads a topic of Kafka, or of another server that speaks its protocol, as a stream.Source. It is one
// member of a consumer group: processes with the same group share the partitions, and the group keeps their place.
package kafka

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"

	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
)

const (
	most    = 500              // messages that Next returns at most
	reach   = 15 * time.Second // the servers have to answer within
	silence = 15 * time.Second // a member that is not heard of for so long is taken for dead
	handOff = 2 * time.Minute  // the group waits so long for messages in work before it gives a partition away
)

// The ways to say who reads.
const (
	Plain       = "plain"
	ScramSHA256 = "scram-sha-256"
	ScramSHA512 = "scram-sha-512"
)

// Options say which topic to read and how to reach it.
type Options struct {
	Name    string   // names the source (the topic)
	Brokers []string // host:port of some of the servers
	Topic   string
	Group   string // the consumer group
	TLS     bool
	// SASL is the way to sign in with User and Password: Plain, ScramSHA256 or ScramSHA512 (nobody signs in).
	SASL, User, Password string
	// Client are more options for the client, for a host that signs in another way.
	Client []kgo.Opt
}

// Topic is a topic to read.
type Topic struct {
	name, topic string
	client      []kgo.Opt
}

var _ stream.Source = Topic{}

// New checks the options. It does not connect.
func New(o Options) (Topic, error) {
	if len(o.Brokers) == 0 || o.Topic == "" || o.Group == "" {
		return Topic{}, errors.New("kafka needs brokers, a topic and a group")
	}
	t := Topic{name: cmp.Or(o.Name, o.Topic), topic: o.Topic, client: []kgo.Opt{kgo.ClientID("argus"),
		kgo.SeedBrokers(o.Brokers...), kgo.ConsumerGroup(o.Group), kgo.ConsumeTopics(o.Topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.FetchIsolationLevel(kgo.ReadCommitted()),
		kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll(), kgo.RebalanceTimeout(handOff),
		kgo.SessionTimeout(silence)}}
	if o.TLS {
		t.client = append(t.client, kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}))
	}
	if o.SASL != "" {
		m, err := mechanism(o)
		if err != nil {
			return Topic{}, err
		}
		t.client = append(t.client, kgo.SASL(m))
	}
	t.client = append(t.client, o.Client...)
	return t, nil
}

// mechanism is the way to sign in.
func mechanism(o Options) (sasl.Mechanism, error) {
	switch o.SASL {
	case Plain:
		return plain.Auth{User: o.User, Pass: o.Password}.AsMechanism(), nil
	case ScramSHA256:
		return scram.Auth{User: o.User, Pass: o.Password}.AsSha256Mechanism(), nil
	case ScramSHA512:
		return scram.Auth{User: o.User, Pass: o.Password}.AsSha512Mechanism(), nil
	}
	return nil, fmt.Errorf("%q is no way to sign in to kafka: use %s, %s or %s", o.SASL, Plain, ScramSHA256,
		ScramSHA512)
}

// Name names the source.
func (t Topic) Name() string { return t.name }

// Open joins the group. Servers that do not answer and a topic that is not there are errors, because the client would
// wait for them without a word.
func (t Topic) Open(ctx context.Context) (stream.Reader, error) {
	cl, err := kgo.NewClient(t.client...)
	if err != nil {
		return nil, err
	}
	if err := t.there(ctx, cl); err != nil {
		cl.Close()
		return nil, err
	}
	return &reader{cl: cl}, nil
}

// there asks the servers for the topic.
func (t Topic) there(ctx context.Context, cl *kgo.Client) error {
	ctx, stop := context.WithTimeout(ctx, reach)
	defer stop()
	ask, one := kmsg.NewPtrMetadataRequest(), kmsg.NewMetadataRequestTopic()
	one.Topic = kmsg.StringPtr(t.topic)
	ask.Topics = append(ask.Topics, one)
	got, err := ask.RequestWith(ctx, cl)
	if err != nil {
		return fmt.Errorf("kafka does not answer: %w", err)
	}
	for _, x := range got.Topics {
		if err := kerr.ErrorForCode(x.ErrorCode); err != nil {
			return fmt.Errorf("the topic %s: %w", t.topic, err)
		}
	}
	return nil
}

// reader is one member of the group.
type reader struct {
	cl   *kgo.Client
	some []*kgo.Record // what Next returned last
}

// Next waits for messages. Until Done the group gives none of their partitions to another member.
func (r *reader) Next(ctx context.Context) ([]stream.Message, error) {
	for {
		r.cl.AllowRebalance()
		got := r.cl.PollRecords(ctx, most)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := failure(got); err != nil {
			return nil, err
		}
		if r.some = got.Records(); len(r.some) == 0 {
			continue
		}
		out := make([]stream.Message, len(r.some))
		for i, x := range r.some {
			line, rank := order(got, x)
			out[i] = stream.Message{Place: fmt.Sprintf("%d-%d", x.Partition, x.Offset), Line: line, Rank: rank,
				Key: string(x.Key), Value: x.Value, At: x.Timestamp}
		}
		return out, nil
	}
}

// order is the line and the rank of a message. The line has the id of the topic, because the offsets of one that was
// deleted and made again start over. Servers older than Kafka 3.1 do not say it, and then nobody knows the order. The
// rank starts with the epoch of the leader, because offsets are used again after a leader was lost with messages.
func order(got kgo.Fetches, x *kgo.Record) (line, rank string) {
	var id [16]byte
	got.EachTopic(func(t kgo.FetchTopic) {
		if t.Topic == x.Topic {
			id = t.TopicID
		}
	})
	if id == [16]byte{} {
		return "", ""
	}
	return fmt.Sprintf("%x-%d", id, x.Partition), fmt.Sprintf("%010d-%020d", max(x.LeaderEpoch, 0), x.Offset)
}

// failure is what went wrong with a poll. Messages that the servers threw away before anybody read them are gone, and
// the client goes on with the ones after them, so that is only logged.
func failure(got kgo.Fetches) error {
	for _, e := range got.Errors() {
		var lost *kgo.ErrDataLoss
		if !errors.As(e.Err, &lost) {
			return e.Err
		}
		slog.Warn("kafka no longer has some messages that were not read", "topic", e.Topic, "partition", e.Partition,
			"err", e.Err)
	}
	return nil
}

// Done moves the place of the group behind the messages.
func (r *reader) Done(ctx context.Context) error {
	err := r.cl.CommitRecords(ctx, r.some...)
	r.some = slices.Delete(r.some, 0, len(r.some))
	r.cl.AllowRebalance()
	return err
}

// Close leaves the group.
func (r *reader) Close() {
	r.cl.CloseAllowingRebalance()
}
