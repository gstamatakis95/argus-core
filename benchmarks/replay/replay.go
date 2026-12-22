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
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	port "github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// firstGuess is what a call is assumed to cost, in dollars, until one was answered.
const firstGuess = 0.02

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
	dir     string
	live    port.Generator
	budget  float64
	mu      sync.Mutex
	settled *sync.Cond
	run     Spend
	hits    int
	pending int
	dearest float64
	once    singleflight.Group
}

// Open makes a store over a folder. The budget is in dollars and covers the calls of this store only.
func Open(dir string, live port.Generator, budget float64) (*Store, error) {
	if budget <= 0 {
		return nil, errors.New("a run with a model needs a budget above zero")
	}
	s := &Store{dir: dir, live: live, budget: budget, run: Spend{ByModel: map[string]float64{}}}
	s.settled = sync.NewCond(&s.mu)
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
	out, err, _ := v.s.once.Do(file, func() (any, error) { return v.s.answer(ctx, file, req) })
	a, _ := out.(answered)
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
	if err := s.reserve(); err != nil {
		return none, err
	}
	out, err := s.live.Generate(ctx, req)
	err = errors.Join(err, s.settle(req.GetModel().GetModel(), out.GetUsage().GetCostUsd(), err == nil))
	if err != nil {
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

// reserve refuses a call that could go over the budget, counting every call under way as the dearest seen. While calls
// are under way it waits for them, since they may turn out cheaper.
func (s *Store) reserve() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		each := s.dearest
		if s.run.Calls == 0 {
			each = firstGuess
		}
		if s.run.CostUSD+float64(s.pending+1)*each <= s.budget {
			s.pending++
			return nil
		}
		if s.pending == 0 {
			return fmt.Errorf("%w: this run spent $%.2f of $%.2f and the answers are kept, so a run with a new "+
				"budget continues from here", port.ErrBudget, s.run.CostUSD, s.budget)
		}
		s.settled.Wait()
	}
}

// settle records what a call cost, also in the total of the folder.
func (s *Store) settle(model string, cost float64, answered bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending--
	s.settled.Broadcast()
	if !answered {
		return nil
	}
	s.run.Calls++
	s.run.CostUSD += cost
	s.run.ByModel[model] += cost
	s.dearest = max(s.dearest, cost)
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
