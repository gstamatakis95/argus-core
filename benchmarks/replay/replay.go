// Package replay keeps the answers of a model on disk, so that a benchmark run asks only what it has not asked before,
// and stops asking when a run has spent its budget. An interrupted run picks up where it stopped. An answer that was
// refused or cut off is used but not kept, so the next run asks for it again.
package replay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// spendFile holds the spend of every run that used a folder.
const spendFile = "spend.json"

// Spend is what was paid for.
type Spend struct {
	CostUSD float64            `json:"cost_usd"`
	Calls   int                `json:"calls"`
	ByModel map[string]float64 `json:"by_model"`
	At      time.Time          `json:"at"`
}

// Store answers requests from a folder, and asks the model for the rest within a budget.
type Store struct {
	dir    string
	live   port.Generator
	budget *Budget
	once   Once[answered]

	mu   sync.Mutex
	run  Spend
	hits int
}

// Open makes a store over a folder. The budget is in dollars and covers the calls of this store only.
func Open(dir string, live port.Generator, budget float64) (*Store, error) {
	if budget <= 0 {
		return nil, errors.New("a run with a model needs a budget above zero")
	}
	s := &Store{dir: dir, live: live, budget: NewBudget(budget), run: Spend{ByModel: map[string]float64{}}}
	return s, os.MkdirAll(dir, 0o750)
}

// Used is what this store has paid so far, and how many answers came from disk.
func (s *Store) Used() (Spend, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run, s.hits
}

// sampleKey is the context key of a sample's name.
type sampleKey struct{}

// WithSample names the sample that the requests under a context draw. Requests that read the same and differ in their
// sample are kept apart, so that each gets its own answer in every run, in whatever order they arrive.
func WithSample(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, sampleKey{}, name)
}

// Sample is the name of the sample a context draws, nothing for the first one.
func Sample(ctx context.Context) string {
	s, _ := ctx.Value(sampleKey{}).(string)
	return s
}

// Session is one suite's view of a store. A suite that asks the same request for the same sample twice wants two
// answers, so the n-th time it gets the n-th answer kept. A place whose answer was not kept goes to the next who asks.
type Session struct {
	s    *Store
	mu   sync.Mutex
	seen map[string]int
	free map[string][]int
}

// Session starts a view.
func (s *Store) Session() *Session {
	return &Session{s: s, seen: map[string]int{}, free: map[string][]int{}}
}

// take is the first place among the answers to a request that this session has not used.
func (v *Session) take(k string) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if f := v.free[k]; len(f) > 0 {
		v.free[k] = f[1:]
		return f[0]
	}
	v.seen[k]++
	return v.seen[k] - 1
}

// giveBack frees a place for which no answer was kept.
func (v *Session) giveBack(k string, n int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.free[k] = append(v.free[k], n)
	slices.Sort(v.free[k])
}

// answered is an answer and whether it is on disk.
type answered struct {
	out  *gatewayv1.GenerateResponse
	kept bool
}

// Generate answers from disk, or asks the model and keeps the answer.
func (v *Session) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	k, err := key(req, Sample(ctx))
	if err != nil {
		return nil, err
	}
	n := v.take(k)
	file := filepath.Join(v.s.dir, k[:2], fmt.Sprintf("%s-%d.json", k, n))
	a, err := v.s.once.Do(file, func() (answered, error) { return v.s.answer(ctx, file, req) })
	if err != nil || !a.kept {
		v.giveBack(k, n)
	}
	if err != nil {
		return nil, err
	}
	return proto.CloneOf(a.out), nil
}

// key names a request by what the model sees and the sample it is for. The call context (scope, run, budget) differs
// between equal requests. The first sample adds nothing, so its answers are where they were before samples had names.
func key(req *gatewayv1.GenerateRequest, sample string) (string, error) {
	c := proto.Clone(req).(*gatewayv1.GenerateRequest)
	c.Context = &gatewayv1.CallContext{Step: req.GetContext().GetStep()}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(c)
	if sample != "" {
		b = append(b, "\x00sample "+sample...)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), err
}

// usable tells whether an answer is worth keeping: not one that was refused or cut off.
func usable(out *gatewayv1.GenerateResponse) bool {
	r := out.GetStopReason()
	return r != "refusal" && r != "max_tokens"
}

// answer reads one kept answer, or asks for it.
func (s *Store) answer(ctx context.Context, file string, req *gatewayv1.GenerateRequest) (answered, error) {
	var none answered
	if b, err := os.ReadFile(filepath.Clean(file)); err == nil {
		var out gatewayv1.GenerateResponse
		if protojson.Unmarshal(b, &out) == nil && usable(&out) {
			s.mu.Lock()
			s.hits++
			s.mu.Unlock()
			return answered{out: &out, kept: true}, nil
		}
	}
	if err := s.budget.Reserve(); err != nil {
		return none, err
	}
	out, err := s.live.Generate(ctx, req)
	cost := out.GetUsage().GetCostUsd()
	s.budget.Settle(cost, err == nil)
	if err != nil {
		return none, err
	}
	if err := s.settle(req.GetModel().GetModel(), cost); err != nil {
		return none, err
	}
	if !usable(out) {
		return answered{out: out}, nil
	}
	b, err := protojson.Marshal(out)
	if err != nil {
		return none, err
	}
	return answered{out: out, kept: true}, write(file, b)
}

// settle records what an answered call cost, also in the total of the folder.
func (s *Store) settle(model string, cost float64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.run.Calls++
	s.run.CostUSD += cost
	s.run.ByModel[model] += cost
	return s.keep(model, cost)
}

// Total is the spend of every run that used a folder.
func Total(dir string) (Spend, error) {
	var t Spend
	b, err := os.ReadFile(filepath.Join(filepath.Clean(dir), spendFile))
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	return t, json.Unmarshal(b, &t)
}

// keep adds one call to the folder's total, at once, so that a run that is killed still counts.
func (s *Store) keep(model string, cost float64) error {
	t, err := Total(s.dir)
	if err != nil {
		return err
	}
	if t.ByModel == nil {
		t.ByModel = map[string]float64{}
	}
	t.CostUSD, t.Calls, t.At = t.CostUSD+cost, t.Calls+1, time.Now().UTC()
	t.ByModel[model] += cost
	b, err := json.MarshalIndent(t, "", " ")
	if err != nil {
		return err
	}
	return write(filepath.Join(s.dir, spendFile), b)
}

// write replaces a file at once, so that a run stopped halfway leaves no half-written answer.
func write(file string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(file+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".tmp", file)
}

// The budget of a run whose calls overlap. A call is made only when it fits next to what was spent and to the calls
// under way, each counted as the dearest one seen. Until the first answer has a price, one call is made at a time.

// firstGuess is what a call is assumed to cost, in dollars, until one was answered.
const firstGuess = 0.02

// Budget is what a run may spend, in dollars.
type Budget struct {
	limit    float64
	mu       sync.Mutex
	settled  *sync.Cond
	spent    float64
	dearest  float64
	answered bool
	pending  int
}

// NewBudget makes a budget of so many dollars.
func NewBudget(limit float64) *Budget {
	b := &Budget{limit: limit, dearest: firstGuess}
	b.settled = sync.NewCond(&b.mu)
	return b
}

// Reserve refuses a call that could go over the budget. While others are under way it waits for them, since they may
// turn out cheaper. Every call that it lets through has to be settled.
func (b *Budget) Reserve() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for {
		fits := b.spent+float64(b.pending+1)*b.dearest <= b.limit
		if fits && (b.answered || b.pending == 0) {
			b.pending++
			return nil
		}
		if b.pending == 0 {
			return fmt.Errorf("%w: this run spent $%.2f of $%.2f and the answers are kept, so a run with a new "+
				"budget continues from here", port.ErrBudget, b.spent, b.limit)
		}
		b.settled.Wait()
	}
}

// Settle ends a call and adds what it cost. One that was not answered cost nothing.
func (b *Budget) Settle(cost float64, answered bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending--
	b.settled.Broadcast()
	if !answered {
		return
	}
	if !b.answered {
		b.answered, b.dearest = true, 0
	}
	b.spent += cost
	b.dearest = max(b.dearest, cost)
}

// Spent is what the settled calls cost.
func (b *Budget) Spent() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spent
}

// One call for everybody who asks the same thing at the same time.

// Once runs a function once for all who ask for the same key while it runs. The zero value is ready.
type Once[T any] struct {
	mu    sync.Mutex
	under map[string]func() (T, error)
}

// Do runs fn, or waits for the run of the same key that is under way, and returns what came of it.
func (o *Once[T]) Do(key string, fn func() (T, error)) (T, error) {
	o.mu.Lock()
	run, ok := o.under[key]
	if !ok {
		run = sync.OnceValues(func() (T, error) {
			defer o.forget(key)
			return fn()
		})
		if o.under == nil {
			o.under = map[string]func() (T, error){}
		}
		o.under[key] = run
	}
	o.mu.Unlock()
	return run()
}

// forget lets the next who asks run the function again.
func (o *Once[T]) forget(key string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.under, key)
}

// Pacing: at most so many requests a minute to a model whose provider limits them. When a provider refuses all the
// same, because something else uses the model too, everything that asks the model rests for a minute and tries again.
// The gateway's own retries are over in seconds, which a limit per minute outlasts.

// Pace holds the requests per minute allowed for each model. A model without an entry is not slowed down.
type Pace map[string]int

// Set reads one entry, model=requests per minute.
func (p Pace) Set(s string) error {
	model, n, _ := strings.Cut(s, "=")
	rpm, err := strconv.Atoi(n)
	if err != nil || rpm < 1 || model == "" {
		return fmt.Errorf("%q is not model=requests per minute", s)
	}
	p[model] = rpm
	return nil
}

// rests is how often a request rests before its error counts.
const rests = 5

// paced is a model whose requests are spread evenly over time.
type paced struct {
	live port.Generator
	pace Pace
	rest time.Duration

	mu   sync.Mutex
	free map[string]time.Time // when the next request to a model may be sent
}

// Over puts the pace in front of a model.
func (p Pace) Over(live port.Generator) port.Generator {
	return p.over(live, time.Minute)
}

// over is Over with the length of a rest.
func (p Pace) over(live port.Generator, rest time.Duration) *paced {
	return &paced{live: live, pace: p, rest: rest, free: map[string]time.Time{}}
}

// Generate waits for the model's turn, then asks it, again after a rest while the provider is busy.
func (g *paced) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	model := req.GetModel().GetModel()
	for i := 0; ; i++ {
		if err := g.turn(ctx, model); err != nil {
			return nil, err
		}
		resp, err := g.live.Generate(ctx, req)
		var busy *port.Transient
		if !errors.As(err, &busy) || i == rests {
			return resp, err
		}
		g.book(model, g.rest, 0)
	}
}

// turn waits until the model has rested and it is the request's turn.
func (g *paced) turn(ctx context.Context, model string) error {
	var every time.Duration
	if rpm := g.pace[model]; rpm > 0 {
		every = time.Minute / time.Duration(rpm)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(g.book(model, 0, every))):
		return nil
	}
}

// book gives out the next moment that a model is free, at least so far from now, and keeps it busy for a while from
// then on.
func (g *paced) book(model string, from, busy time.Duration) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	at := time.Now().Add(from)
	if free := g.free[model]; free.After(at) {
		at = free
	}
	g.free[model] = at.Add(busy)
	return at
}
