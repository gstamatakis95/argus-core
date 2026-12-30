// Package follow tells a host's copy of the grants (access.Follower) about their changes. A change is kept in the
// transaction that makes it, so none is lost, and only the newest of each grant is sent. One that fails is tried again
// later. Until a workspace has none left, whoever decides is told that the copy is behind (access.Question.Synced).
package follow

import (
	"context"
	"log/slog"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	// batch is the most changes one pass sends.
	batch = 20
	// every is how long a pass that found nothing waits before the next.
	every = time.Second
)

// Relay sends the changes in DB to To.
type Relay struct {
	DB store.Store
	To access.Follower
}

// Run sends changes until ctx ends.
func (r Relay) Run(ctx context.Context) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		n, err := r.Once(ctx)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "could not send the changes of grants", "err", err)
		}
		if n > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once sends the changes that are due and returns how many arrived.
func (r Relay) Once(ctx context.Context) (int, error) {
	arrived := 0
	err := r.DB.Outbox(ctx, func(o store.Outbox) error {
		changes, err := o.Due(ctx, batch)
		if err != nil {
			return err
		}
		for _, c := range changes {
			err := r.send(ctx, o, c)
			report(c, err)
			if err == nil {
				arrived++
				continue
			}
			slog.WarnContext(ctx, "the change of a grant did not arrive", "tenant", c.Tenant, "grant",
				c.Grant.ID, "err", err)
			if err := o.Failed(ctx, c, wait(c.Attempts), err.Error()); err != nil {
				return err
			}
		}
		return nil
	})
	return arrived, err
}

// send sends one change and drops it, with the older ones of its grant.
func (r Relay) send(ctx context.Context, o store.Outbox, c store.Change) error {
	id, err := o.FollowedAs(ctx, c.Tenant, c.Grant.ID)
	if err != nil {
		return err
	}
	if c.Op == "put" {
		id, err = r.To.Put(ctx, c.Tenant, c.Grant, id)
	} else if id != "" {
		err, id = r.To.Delete(ctx, id), ""
	}
	if err != nil {
		return err
	}
	return o.Applied(ctx, c, id)
}

// report counts one change.
func report(c store.Change, err error) {
	outcome := "applied"
	if err != nil {
		outcome = "failed"
	}
	telemetry.Count("argus.access.policy_changes", 1, map[string]string{"op": c.Op, "outcome": outcome})
}

// wait is how long a change waits after it failed again: 5 seconds, then twice as long each time, at most 10 minutes.
func wait(attempts int) time.Duration {
	return min(5*time.Second<<min(attempts, 7), 10*time.Minute)
}

// Gauges reports how many changes wait, and for how long the oldest has.
func (r Relay) Gauges(ctx context.Context) error {
	n, age, err := r.DB.Waiting(ctx)
	if err != nil {
		return err
	}
	telemetry.Gauge("argus.access.outbox.pending", float64(n), nil)
	telemetry.Gauge("argus.access.outbox.oldest_age_seconds", age, nil)
	return nil
}
