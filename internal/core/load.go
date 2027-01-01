// Load brings a large body of entries (ports/documents) into a namespace: it stores them as documents, many at
// once, then follows them a single time, and then reads their facts in the order in which they start to hold, so that a
// later statement always meets the earlier one. Every step can be repeated. An entry that is there already changes
// nothing, and facts are read only from entries that were not read before, so a load that was cut short goes on where
// it stopped.

package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/stream"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	batch     = 500 // entries stored before the place in the source is kept
	mostNamed = 20  // refused entries that a report names
	tries     = 3   // runs in a row that may fail without reading anything new
	cursorKey = "load:"
)

// EntryType is the type of the documents that entries become.
const EntryType = "entry"

// LoadOptions say how to load.
type LoadOptions struct {
	Workers   int     // entries stored at once (8)
	Again     bool    // ask the source for everything, also what it gave before
	StoreOnly bool    // store the entries and read no facts
	Sample    int     // read this many entries only, spread evenly, and tell what all of them would cost
	Discover  int     // entries that classes and properties are proposed from when there are none yet (40)
	BudgetUSD float64 // the most that the load may cost, the budget of a run when zero
	Log       func(format string, args ...any)
}

// LoadProblem is an entry that was refused.
type LoadProblem struct {
	ID  string `json:"id"`
	Why string `json:"why"`
}

// LoadReport is what a load did.
type LoadReport struct {
	Entries  int           `json:"entries"` // that the source gave
	Refused  int           `json:"refused"`
	Problems []LoadProblem `json:"problems,omitempty"` // the first of them
	Stored   float64       `json:"store_seconds"`
	Reading  *LoadReading  `json:"reading,omitempty"`
}

// LoadReading is what reading the facts took, and what the rest would take.
type LoadReading struct {
	Read     int     `json:"read"`
	Left     int     `json:"left"` // entries that are still unread
	Facts    int     `json:"facts_holding_now"`
	Calls    int     `json:"model_calls"`
	Input    int     `json:"input_tokens"`
	Output   int     `json:"output_tokens"`
	CostUSD  float64 `json:"cost_usd"`
	Seconds  float64 `json:"seconds"`
	LeftUSD  float64 `json:"left_cost_usd"` // by the length of the texts
	LeftSecs float64 `json:"left_seconds"`

	Runs []map[string]any `json:"runs"` // the counts of each run
}

// loader is one load.
type loader struct {
	d   *Domains
	g   *ingest.Ingest
	o   LoadOptions
	mu  sync.Mutex // guards what is refused while entries are stored at once
	out LoadReport

	budget, spent float64 // in dollars, of all runs of the load together
}

// LoadEntries loads a source into the scope of the context.
func LoadEntries(ctx context.Context, d *Domains, src documents.EntrySource, o LoadOptions) (*LoadReport, error) {
	o.Workers, o.Discover = cmp.Or(o.Workers, 8), cmp.Or(o.Discover, 40)
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if err := d.Namespaces.Standing(ctx, scope.Of(ctx)); err != nil {
		return nil, err
	}
	g, err := d.Ingest.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	l := &loader{d: d, g: g, o: o,
		budget: cmp.Or(o.BudgetUSD, kset.Effective(ctx).GetLlm().GetBudgetUsd(), d.LLM.Handler.Cap)}
	start := time.Now()
	if err := l.store(FollowLater(ctx), src); err != nil {
		return &l.out, err
	}
	l.out.Stored = time.Since(start).Seconds()
	l.o.Log("stored %d entries in %.0f s, refused %d", l.out.Entries-l.out.Refused, l.out.Stored, l.out.Refused)
	if _, err := d.Extraction.Follow(ctx); err != nil {
		return &l.out, err
	}
	if _, err := d.Records.CatchUp(ctx, scope.Of(ctx), time.Time{}); err != nil {
		return &l.out, err
	}
	if o.StoreOnly {
		return &l.out, nil
	}
	l.out.Reading, err = l.read(ctx)
	return &l.out, err
}

// store takes every entry of the source in batches. The place in the source is kept after each.
func (l *loader) store(ctx context.Context, src documents.EntrySource) error {
	key, after := cursorKey+src.Name(), ""
	if !l.o.Again {
		at, err := l.g.Store().KVGet(ctx, key, "")
		if err != nil {
			return err
		}
		after, _ = at.(string)
	}
	var some []taken
	seen := map[string]bool{}
	flush := func() error {
		if len(some) == 0 {
			return nil
		}
		last := some[len(some)-1].id
		if err := l.storeAll(ctx, some); err != nil {
			return err
		}
		some = some[:0]
		clear(seen)
		return l.g.Store().KVSet(ctx, key, last)
	}
	for e, err := range src.Entries(ctx, after) {
		if err != nil && e.ID == "" {
			return errors.Join(flush(), fmt.Errorf("the source %s: %w", src.Name(), err))
		}
		l.out.Entries++
		if err == nil {
			err = e.Check()
		}
		doc, unfit := documentOf(src.Name(), e)
		if err = cmp.Or(err, unfit); err != nil {
			l.refuse(e.ID, err)
			continue
		}
		if len(some) == batch || seen[e.ID] {
			if err := flush(); err != nil {
				return err
			}
		}
		some, seen[e.ID] = append(some, taken{e.ID, doc}), true
		if l.out.Entries%10000 == 0 {
			l.o.Log("%d entries", l.out.Entries)
		}
	}
	return errors.Join(flush(), ctx.Err())
}

// refuse notes an entry that cannot be stored.
func (l *loader) refuse(id string, why error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.out.Refused++
	if len(l.out.Problems) < mostNamed {
		l.out.Problems = append(l.out.Problems, LoadProblem{ID: id, Why: why.Error()})
	}
}

// storeAll stores different entries at once and refuses those that can never be stored.
func (l *loader) storeAll(ctx context.Context, some []taken) error {
	return storeAll(ctx, l.g, l.o.Workers, some, l.refuse)
}

// storeAll stores different entries at once. One that no try could store is refused, and any other failure is one of
// the store and ends it.
func storeAll(ctx context.Context, g *ingest.Ingest, workers int, some []taken,
	refuse func(id string, why error)) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	next := make(chan taken)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for e := range next {
				if ctx.Err() != nil {
					continue
				}
				_, err := g.Ingest(ctx, e.doc)
				if ingest.Permanent(err) {
					refuse(e.id, err)
				} else if err != nil {
					stop(fmt.Errorf("entry %s: %w", e.id, err))
				}
			}
		})
	}
	for _, e := range some {
		next <- e
	}
	close(next)
	wg.Wait()
	return context.Cause(ctx)
}

// taken is an entry as the document to store.
type taken struct {
	id  string
	doc ingest.RawDoc
}

// documentOf is the document that an entry becomes. One with data is a record, whose text comes after its fields. Any
// other is one section, so that a long text is cut at the ends of its lines.
func documentOf(source string, e documents.Entry) (ingest.RawDoc, error) {
	if len(e.Data) > 0 {
		return recordOf(source, e)
	}
	body := e.Body()
	return ingest.RawDoc{SourceType: EntryType, SourceRef: documents.EntryRef(source, e.ID),
		Title: cmp.Or(e.Title, e.ID),
		Body:  body, Segments: []ingest.Segment{{Kind: "section", End: len([]rune(body))}}, Meta: e.Meta(source)}, nil
}

// recordOf is the record that an entry with data becomes.
func recordOf(source string, e documents.Entry) (ingest.RawDoc, error) {
	fields, err := record.FromMap(e.Data)
	if err != nil {
		return ingest.RawDoc{}, err
	}
	if strings.TrimSpace(e.Text) != "" {
		fields = append(fields, record.Field{Path: "text", Value: e.Body(), Text: true})
	}
	d := ingest.Record(fields, documents.EntryRef(source, e.ID), cmp.Or(e.Title, record.Title(fields), e.ID),
		cmp.Or(e.Kind, source), e.Meta(source))
	d.SourceType = EntryType
	return d, nil
}

// read reads the facts of the entries that were not read yet, the earliest first, and runs the passes over the whole
// graph once at the end. With Sample it reads only some of them and reckons what the rest would take.
func (l *loader) read(ctx context.Context) (*LoadReading, error) {
	todo, err := l.unread(ctx)
	if err != nil || len(todo) == 0 {
		return &LoadReading{}, err
	}
	ready, err := l.schema(ctx, todo)
	if err != nil {
		return nil, err
	}
	if !ready {
		l.o.Log("the entries are stored and not read yet, because there is no ontology to read them with. Few short " +
			"entries may be too little to propose one from. Add classes and properties in the workbench, accept what " +
			"waits there, or load more entries, and run the same command again to have them read")
		return &LoadReading{Left: len(todo)}, nil
	}
	some := todo
	if n := l.o.Sample; n > 0 && n < len(todo) {
		some = spread(todo, n)
	}
	out, start := &LoadReading{}, time.Now()
	if err := l.readAll(ctx, out, some); err != nil {
		return out, err
	}
	if _, err := l.d.Extraction.Passes(ctx, nil); err != nil {
		return out, err
	}
	out.Seconds = time.Since(start).Seconds()
	return out, l.reckon(ctx, out, todo)
}

// readAll runs over some entries until all of them are read. It gives up when the budget is used up or when several
// runs in a row got no further.
func (l *loader) readAll(ctx context.Context, out *LoadReading, some []documents.Document) error {
	for failed := 0; len(some) > 0; {
		l.o.Log("reading %d entries", len(some))
		r, runErr := l.run(ctx, "population", some)
		if runErr != nil {
			return runErr
		}
		out.add(r)
		l.o.Log("read by %v", store.Map(r, "stats")["backend"])
		still, err := l.unread(ctx)
		if err != nil {
			return err
		}
		if store.Str(r, "status") == "done" {
			return nil
		}
		left := kept(some, still)
		if failed++; len(left) < len(some) {
			failed = 0
		}
		some = left
		why := errors.New(store.Str(r, "error"))
		if failed == tries || l.over(r) || store.Str(r, "status") == "cancelled" {
			return fmt.Errorf("%d entries are still unread: %w", len(still), why)
		}
		l.o.Log("the run stopped, going on with %d entries: %v", len(some), why)
	}
	return nil
}

// run starts one run over some entries with what is left of the budget, and books what it cost.
func (l *loader) run(ctx context.Context, kind string, docs []documents.Document) (store.Row, error) {
	left := max(0, l.budget-l.spent)
	if l.budget > 0 && left == 0 {
		return nil, fmt.Errorf("%w: spent $%.4g of $%.4g", llmgateway.ErrBudget, l.spent, l.budget)
	}
	r, err := l.d.Extraction.Run(ctx, nil, kind, ids(docs), &extraction.RunParams{Author: "load",
		BudgetUSD: left, NoPasses: true})
	l.spent += store.Float(store.Map(store.Map(r, "stats"), "usage"), "cost_usd")
	return r, err
}

// over tells whether a run ended because the budget did not allow another call. Another run would not get further.
func (l *loader) over(run store.Row) bool {
	return strings.Contains(store.Str(run, "error"), llmgateway.ErrBudget.Error())
}

// add books one run.
func (r *LoadReading) add(run store.Row) {
	stats := store.Map(run, "stats")
	r.Runs = append(r.Runs, stats)
	u := store.Map(stats, "usage")
	r.Facts += int(store.Int(stats, "committed"))
	r.Calls += int(store.Int(u, "calls"))
	r.Input += int(store.Int(u, "input_tokens"))
	r.Output += int(store.Int(u, "output_tokens"))
	r.CostUSD += store.Float(u, "cost_usd")
}

// reckon tells what is left and what it would take, going by the length of what was read.
func (l *loader) reckon(ctx context.Context, r *LoadReading, todo []documents.Document) error {
	left, err := l.unread(ctx)
	if err != nil {
		return err
	}
	r.Left, r.Read = len(left), len(todo)-len(left)
	of, err := l.length(ctx, left)
	if err != nil {
		return err
	}
	all, err := l.length(ctx, todo)
	if err != nil || all == of {
		return err
	}
	times := float64(of) / float64(all-of)
	r.LeftUSD, r.LeftSecs = r.CostUSD*times, r.Seconds*times
	return nil
}

// length is how many characters documents have together, reckoned from at most a thousand of them.
func (l *loader) length(ctx context.Context, docs []documents.Document) (int, error) {
	some := docs
	if len(docs) > 1000 {
		some = spread(docs, 1000)
	}
	if len(some) == 0 {
		return 0, nil
	}
	got, err := l.d.Docs.List(ctx, documents.Query{IDs: ids(some), Body: true})
	n := 0
	for _, d := range got {
		n += len(d.Body)
	}
	return int(float64(n) * float64(len(docs)) / float64(len(some))), err
}

// schema has classes and properties proposed from some entries when the namespace has none. It tells whether there are
// any to read with.
func (l *loader) schema(ctx context.Context, todo []documents.Document) (bool, error) {
	has, err := l.d.Extraction.Ready(ctx)
	if err != nil || has {
		return has, err
	}
	some, n := todo, max(l.o.Discover, extraction.Window(ctx))
	if len(todo) > n {
		some = spread(todo, n)
	}
	l.o.Log("there is no ontology yet, proposing one from %d entries", len(some))
	r, err := l.run(ctx, "discovery", some)
	if err == nil && store.Str(r, "status") != "done" {
		err = fmt.Errorf("no ontology was found: %s", store.Str(r, "error"))
	}
	if err != nil {
		return false, err
	}
	return l.d.Extraction.Ready(ctx)
}

// unread lists the entries whose text was not read yet, in the order in which they start to hold. One that was taken
// back is left out, and so is a record without prose, which has nothing to read.
func (l *loader) unread(ctx context.Context) ([]documents.Document, error) {
	all, err := l.d.Docs.List(ctx, documents.Query{Current: true, SourceType: EntryType})
	if err != nil {
		return nil, err
	}
	read, err := l.d.Extraction.Extracted(ctx)
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(all, func(d documents.Document) bool {
		about, ok := record.Of(d.Meta)
		return d.Period.Void || read[d.ID] == d.Stamp || ok && len(about.Prose) == 0
	})
	slices.SortStableFunc(out, func(a, b documents.Document) int {
		return cmp.Or(cmp.Compare(a.Start(), b.Start()), cmp.Compare(a.SourceRef, b.SourceRef))
	})
	return out, nil
}

// ids are the ids of documents.
func ids(docs []documents.Document) []string {
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = d.ID
	}
	return out
}

// kept are the documents that are also in another list.
func kept(docs, still []documents.Document) []documents.Document {
	in := map[string]bool{}
	for _, d := range still {
		in[d.ID] = true
	}
	return slices.DeleteFunc(slices.Clone(docs), func(d documents.Document) bool { return !in[d.ID] })
}

// spread picks n of a list at even distances.
func spread[T any](xs []T, n int) []T {
	out := make([]T, n)
	for i := range out {
		out[i] = xs[i*len(xs)/n]
	}
	return out
}

// Taking in the messages of a queue (ports/stream) for as long as the process runs. A batch is stored and the reading
// of its facts queued before the queue is told that it is done. So when a process dies, the same messages come again.
// An entry that is stored already changes nothing, and of several with one id the last one counts again.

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
	d  *Domains
	s  stream.Subscription
	of documents.EntryMapping
}

// NewListener checks a subscription. It does not connect.
func NewListener(d *Domains, s stream.Subscription) (*Listener, error) {
	if d.Docs.Store.Name() != ingest.StoreName {
		return nil, fmt.Errorf("the stream %s: facts are read from the document store %s, and streams go to core's own",
			s.Source.Name(), d.Docs.Store.Name())
	}
	of, err := documents.NewEntryMapping(s.Map)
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
		if basic.Sleep(ctx, pause) != nil {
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
		if err := l.enter(ctx); err != nil {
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

// enter notes that the namespace is served, before a batch is written into it. The messages of a namespace that was
// deleted while the stream waited for them stay in the queue.
func (l *Listener) enter(ctx context.Context) error {
	if err := l.d.Namespaces.Standing(ctx, l.s.Scope); err != nil {
		return err
	}
	return l.d.Search.Touch(ctx, l.s.Scope)
}

// hold waits while many documents still wait to be read, while the workspace is not open, and while the namespace is
// deleted. The queue outside is made to keep a backlog.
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
		if err := basic.Sleep(ctx, lookAgain); err != nil {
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
	if err := l.d.Namespaces.Standing(ctx, l.s.Scope); errors.Is(err, namespaces.ErrGone) {
		return err.Error(), nil
	} else if err != nil {
		return "", err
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
		if err := storeAll(FollowLater(ctx), g, streamWorkers, part, refuse); err != nil {
			return err
		}
	}
	if err := l.d.Catch(ctx, l.s.Scope); err != nil {
		return err
	}
	l.count(wasStored, len(all)-int(unfit.Load()))
	for _, m := range some {
		if !m.At.IsZero() {
			telemetry.Histogram(ctx, "argus.stream.delay", max(0, time.Since(m.At).Seconds()),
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
	var good []documents.Entry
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
