// Package load brings a large body of entries (ports/entries) into a namespace: it stores them as documents, many at
// once, then follows them a single time, and then reads their facts in the order in which they start to hold, so that a
// later statement always meets the earlier one. Every step can be repeated. An entry that is there already changes
// nothing, and facts are read only from entries that were not read before, so a load that was cut short goes on where
// it stopped.
package load

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/entries"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

const (
	batch     = 500 // entries stored before the place in the source is kept
	mostNamed = 20  // refused entries that a report names
	tries     = 3   // runs in a row that may fail without reading anything new
	cursorKey = "load:"
)

// SourceType is the type of the documents that entries become.
const SourceType = "entry"

// Options say how to load.
type Options struct {
	Workers   int     // entries stored at once (8)
	Again     bool    // ask the source for everything, also what it gave before
	StoreOnly bool    // store the entries and read no facts
	Sample    int     // read this many entries only, spread evenly, and tell what all of them would cost
	Discover  int     // entries that classes and properties are proposed from when there are none yet (40)
	BudgetUSD float64 // the most that the load may cost, the budget of a run when zero
	Log       func(format string, args ...any)
}

// Problem is an entry that was refused.
type Problem struct {
	ID  string `json:"id"`
	Why string `json:"why"`
}

// Report is what a load did.
type Report struct {
	Entries  int       `json:"entries"` // that the source gave
	Refused  int       `json:"refused"`
	Problems []Problem `json:"problems,omitempty"` // the first of them
	Stored   float64   `json:"store_seconds"`
	Reading  *Reading  `json:"reading,omitempty"`
}

// Reading is what reading the facts took, and what the rest would take.
type Reading struct {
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
	d   *core.Domains
	g   *ingest.Ingest
	o   Options
	mu  sync.Mutex // guards what is refused while entries are stored at once
	out Report

	budget, spent float64 // in dollars, of all runs of the load together
}

// Run loads a source into the scope of the context.
func Run(ctx context.Context, d *core.Domains, src entries.Source, o Options) (*Report, error) {
	o.Workers, o.Discover = cmp.Or(o.Workers, 8), cmp.Or(o.Discover, 40)
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	g, err := d.Ingest.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	l := &loader{d: d, g: g, o: o,
		budget: cmp.Or(o.BudgetUSD, kset.Effective(ctx).GetLlm().GetBudgetUsd(), d.LLM.Handler.Cap)}
	start := time.Now()
	if err := l.store(core.FollowLater(ctx), src); err != nil {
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
func (l *loader) store(ctx context.Context, src entries.Source) error {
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
		l.out.Problems = append(l.out.Problems, Problem{ID: id, Why: why.Error()})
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
	doc parse.RawDoc
}

// documentOf is the document that an entry becomes. One with data is a record, whose text comes after its fields. Any
// other is one section, so that a long text is cut at the ends of its lines.
func documentOf(source string, e entries.Entry) (parse.RawDoc, error) {
	if len(e.Data) > 0 {
		return recordOf(source, e)
	}
	body := e.Body()
	return parse.RawDoc{SourceType: SourceType, SourceRef: entries.Ref(source, e.ID), Title: cmp.Or(e.Title, e.ID),
		Body: body, Segments: []parse.Segment{{Kind: "section", End: len([]rune(body))}}, Meta: e.Meta(source)}, nil
}

// recordOf is the record that an entry with data becomes.
func recordOf(source string, e entries.Entry) (parse.RawDoc, error) {
	fields, err := record.FromMap(e.Data)
	if err != nil {
		return parse.RawDoc{}, err
	}
	if strings.TrimSpace(e.Text) != "" {
		fields = append(fields, record.Field{Path: "text", Value: e.Body(), Text: true})
	}
	d := parse.Record(fields, entries.Ref(source, e.ID), cmp.Or(e.Title, record.Title(fields), e.ID),
		cmp.Or(e.Kind, source), e.Meta(source))
	d.SourceType = SourceType
	return d, nil
}

// read reads the facts of the entries that were not read yet, the earliest first, and runs the passes over the whole
// graph once at the end. With Sample it reads only some of them and reckons what the rest would take.
func (l *loader) read(ctx context.Context) (*Reading, error) {
	todo, err := l.unread(ctx)
	if err != nil || len(todo) == 0 {
		return &Reading{}, err
	}
	if err := l.schema(ctx, todo); err != nil {
		return nil, err
	}
	some := todo
	if n := l.o.Sample; n > 0 && n < len(todo) {
		some = spread(todo, n)
	}
	out, start := &Reading{}, time.Now()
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
func (l *loader) readAll(ctx context.Context, out *Reading, some []documents.Document) error {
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
func (r *Reading) add(run store.Row) {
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
func (l *loader) reckon(ctx context.Context, r *Reading, todo []documents.Document) error {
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

// schema has classes and properties proposed from some entries when the namespace has none.
func (l *loader) schema(ctx context.Context, todo []documents.Document) error {
	has, err := l.d.Extraction.Ready(ctx)
	if err != nil || has {
		return err
	}
	some := todo
	if len(todo) > l.o.Discover {
		some = spread(todo, l.o.Discover)
	}
	l.o.Log("there is no ontology yet, proposing one from %d entries", len(some))
	r, err := l.run(ctx, "discovery", some)
	if err == nil && store.Str(r, "status") != "done" {
		err = fmt.Errorf("no ontology was found: %s", store.Str(r, "error"))
	}
	return err
}

// unread lists the entries whose text was not read yet, in the order in which they start to hold. One that was taken
// back is left out, and so is a record without prose, which has nothing to read.
func (l *loader) unread(ctx context.Context) ([]documents.Document, error) {
	all, err := l.d.Docs.List(ctx, documents.Query{Current: true, SourceType: SourceType})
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
