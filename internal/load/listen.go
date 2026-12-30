// Taking in the messages of a queue (ports/stream) for as long as the process runs. A batch is stored and the reading
// of its facts queued before the queue is told that it is done. So when a process dies, the same messages come again.
// An entry that is stored already changes nothing, and of several with one id the last one counts again.

package load

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/entries"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	streamWorkers = 8                // entries of a stream stored at once
	storeWithin   = 90 * time.Second // a batch that takes longer comes again
	mostWaiting   = 500              // documents that may wait to be read before a stream pauses
	lookAgain     = 10 * time.Second // how often a paused stream looks whether they were read
	firstPause    = time.Second      // before the first new try after a failure, each one after waits twice as long
	longestPause  = time.Minute
)

// What became of a message, or of an entry in it.
const (
	wasStored  = "stored"
	wasRefused = "refused"
	wasEmpty   = "empty"
)

// Listener takes in the messages of one subscription.
type Listener struct {
	d  *core.Domains
	s  stream.Subscription
	of entries.Mapping
}

// NewListener checks a subscription. It does not connect.
func NewListener(d *core.Domains, s stream.Subscription) (*Listener, error) {
	if d.Docs.Store.Name() != ingest.StoreName {
		return nil, fmt.Errorf("the stream %s: facts are read from the document store %s, and streams go to core's own",
			s.Source.Name(), d.Docs.Store.Name())
	}
	of, err := entries.NewMapping(s.Map)
	if err != nil {
		return nil, fmt.Errorf("the stream %s: %w", s.Source.Name(), err)
	}
	s.Scope, err = scope.New(s.Scope.Tenant, s.Scope.Namespace)
	if err != nil {
		return nil, fmt.Errorf("the stream %s: %w", s.Source.Name(), err)
	}
	return &Listener{d: d, s: s, of: of}, nil
}

// Run takes messages in until ctx ends. After a failure, of the queue or of the store, it opens the source again and
// goes on after the last batch that was done.
func (l *Listener) Run(ctx context.Context) {
	pause := firstPause
	for {
		took, err := l.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		if took {
			pause = firstPause
		}
		telemetry.Count("argus.stream.interruptions", 1, map[string]string{"stream": l.s.Source.Name()})
		slog.WarnContext(ctx, "a stream was interrupted, trying again", "stream", l.s.Source.Name(), "in",
			pause.String(),
			"err", err)
		if sleep(ctx, pause) != nil {
			return
		}
		pause = min(2*pause, longestPause)
	}
}

// listen takes messages in until something fails, and tells whether any batch was done.
func (l *Listener) listen(ctx context.Context) (bool, error) {
	if err := l.hold(ctx); err != nil {
		return false, err
	}
	if err := l.d.Search.Touch(ctx, l.s.Scope); err != nil {
		return false, err
	}
	r, err := l.s.Source.Open(ctx)
	if err != nil {
		return false, err
	}
	defer r.Close()
	slog.InfoContext(ctx, "listening to a stream", "stream", l.s.Source.Name(), "scope", l.s.Scope.Key())
	for took := false; ; took = true {
		if err := l.hold(ctx); err != nil {
			return took, err
		}
		some, err := r.Next(ctx)
		if err != nil {
			return took, err
		}
		if err := l.take(ctx, some); err != nil {
			return took, err
		}
		if err := r.Done(ctx); err != nil {
			return took, err
		}
	}
}

// hold waits while many documents still wait to be read, and while the workspace is not open. The queue outside is made
// to keep a backlog.
func (l *Listener) hold(ctx context.Context) error {
	said := ""
	for {
		why, err := l.waits(ctx)
		if err != nil {
			return err
		}
		l.paused(why != "")
		if why == "" {
			return nil
		}
		if why != said {
			slog.InfoContext(ctx, "a stream pauses", "stream", l.s.Source.Name(), "scope", l.s.Scope.Key(),
				"because", why)
			said = why
		}
		if err := sleep(ctx, lookAgain); err != nil {
			return err
		}
	}
}

// waits says why the stream has to wait, empty when it may go on.
func (l *Listener) waits(ctx context.Context) (string, error) {
	why, err := l.d.Access.Closed(ctx, l.s.Scope.Tenant)
	if err != nil || why != "" {
		return why, err
	}
	n, err := l.d.Extraction.Waiting(scope.With(ctx, l.s.Scope))
	if err != nil || n < mostWaiting {
		return "", err
	}
	return "many documents still wait to be read", nil
}

// paused reports whether the stream waits.
func (l *Listener) paused(yes bool) {
	v := 0.0
	if yes {
		v = 1
	}
	telemetry.Gauge("argus.stream.paused", v, map[string]string{"stream": l.s.Source.Name()})
}

// take stores a batch and queues the reading of its facts.
func (l *Listener) take(ctx context.Context, some []stream.Message) error {
	ctx, stop := context.WithTimeout(scope.With(ctx, l.s.Scope), storeWithin)
	defer stop()
	g, err := l.d.IngestIn(ctx)
	if err != nil {
		return err
	}
	var all []taken
	for _, m := range some {
		all = append(all, l.read(ctx, m)...)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var unfit atomic.Int64
	refuse := func(id string, why error) {
		unfit.Add(1)
		l.refuse(id, why)
	}
	for _, part := range apart(all) {
		if err := storeAll(core.FollowLater(ctx), g, streamWorkers, part, refuse); err != nil {
			return err
		}
	}
	if err := l.d.Catch(ctx, l.s.Scope); err != nil {
		return err
	}
	l.count(wasStored, len(all)-int(unfit.Load()))
	for _, m := range some {
		if !m.At.IsZero() {
			telemetry.Histogram("argus.stream.delay", max(0, time.Since(m.At).Seconds()),
				map[string]string{"stream": l.s.Source.Name()})
		}
	}
	return nil
}

// read makes documents of the entries in a message, and refuses what is none.
func (l *Listener) read(ctx context.Context, m stream.Message) []taken {
	if len(m.Value) == 0 {
		l.count(wasEmpty, 1)
		return nil
	}
	var good []entries.Entry
	n := 0
	for e, err := range l.of.Entries(ctx, m.Value) {
		n++
		if err != nil {
			l.refuse(cmp.Or(e.ID, m.Place), fmt.Errorf("message %s: %w", m.Place, err))
			continue
		}
		good = append(good, e)
	}
	var out []taken
	for _, e := range good {
		if n == 1 {
			e.ID = cmp.Or(e.ID, m.Key, m.Place)
		}
		if e.RecordedAt == "" && !m.At.IsZero() {
			e.RecordedAt = m.At.UTC().Format(time.RFC3339)
		}
		doc, err := documentOf(l.s.Source.Name(), e)
		if err = errors.Join(e.Check(), err); err != nil {
			l.refuse(cmp.Or(e.ID, m.Place), fmt.Errorf("message %s: %w", m.Place, err))
			continue
		}
		doc.Line, doc.Rank = m.Line, m.Rank
		out = append(out, taken{e.ID, doc})
	}
	return out
}

// refuse says in the log which entry is left out and why. The message is still in the queue for who wants to look.
func (l *Listener) refuse(id string, why error) {
	l.count(wasRefused, 1)
	slog.Warn("an entry of a stream was refused", "stream", l.s.Source.Name(), "entry", id, "err", why)
}

// count reports what became of messages.
func (l *Listener) count(outcome string, n int) {
	if n > 0 {
		telemetry.Count("argus.stream.entries", float64(n),
			map[string]string{"stream": l.s.Source.Name(), "outcome": outcome})
	}
}

// apart cuts entries into parts in which no entry comes twice, so that the later one is stored after the earlier one.
func apart(all []taken) [][]taken {
	var out [][]taken
	seen, from := map[string]bool{}, 0
	for i, e := range all {
		if seen[e.id] {
			out, from = append(out, all[from:i]), i
			clear(seen)
		}
		seen[e.id] = true
	}
	if from < len(all) {
		out = append(out, all[from:])
	}
	return out
}

// sleep waits, unless ctx ends first.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
