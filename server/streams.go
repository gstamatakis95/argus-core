// The streams: queues such as a topic of Kafka whose messages come in as entries.

package server

import (
	"context"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/load"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream/kafka"
)

// Listen takes in the messages of the streams of Config and Options until ctx ends. An error says that one of them can
// never work. A queue that does not answer is tried again. Work calls it, so only a process with a worker of its own
// does too. Several processes may listen, they share the messages.
func (s *Server) Listen(ctx context.Context) error {
	subs := append([]stream.Subscription{}, s.o.Streams...)
	for _, c := range s.o.Config.Streams {
		sub, err := subscription(c)
		if err != nil {
			return err
		}
		subs = append(subs, sub)
	}
	all := make([]*load.Listener, len(subs))
	for i, sub := range subs {
		var err error
		if all[i], err = load.NewListener(s.d, sub); err != nil {
			return err
		}
	}
	var wg sync.WaitGroup
	for _, l := range all {
		wg.Go(func() { l.Run(ctx) })
	}
	wg.Wait()
	return nil
}

// subscription is a stream of the operator's.
func subscription(c config.Stream) (stream.Subscription, error) {
	t, err := kafka.New(kafka.Options{Name: c.Name, Brokers: c.Brokers, Topic: c.Topic, Group: c.Group, TLS: c.TLS,
		SASL: c.SASL, User: c.User, Password: c.Password})
	return stream.Subscription{Source: t, Map: c.Map,
		Scope: scope.Scope{Tenant: c.Tenant, Namespace: c.Namespace}}, err
}
