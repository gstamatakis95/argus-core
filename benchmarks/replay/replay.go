// Package replay keeps the answers of a model on disk, so that a benchmark run asks only what it has not asked before,
// and stops asking when a run has spent its budget. An interrupted run picks up where it stopped.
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

// Session is one suite's view of a store. A suite that asks the same request twice wants two samples, so the n-th time
// a session asks a request it gets the n-th answer kept for it.
type Session struct {
	s    *Store
	mu   sync.Mutex
	seen map[string]int
}

// Session starts a view.
func (s *Store) Session() *Session {
	return &Session{s: s, seen: map[string]int{}}
}

// Generate answers from disk, or asks the model and keeps the answer.
func (v *Session) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	k, err := key(req)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	n := v.seen[k]
	v.seen[k]++
	v.mu.Unlock()
	file := filepath.Join(v.s.dir, k[:2], fmt.Sprintf("%s-%d.json", k, n))
	out, err, _ := v.s.once.Do(file, func() (any, error) { return v.s.answer(ctx, file, req) })
	if err != nil {
		return nil, err
	}
	return proto.Clone(out.(*gatewayv1.GenerateResponse)).(*gatewayv1.GenerateResponse), nil
}

// key names a request by what the model sees. The call context (scope, run, budget) differs between equal requests.
func key(req *gatewayv1.GenerateRequest) (string, error) {
	c := proto.Clone(req).(*gatewayv1.GenerateRequest)
	c.Context = &gatewayv1.CallContext{Step: req.GetContext().GetStep()}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), err
}

// answer reads one kept answer, or asks for it.
func (s *Store) answer(ctx context.Context, file string, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse,
	error) {
	if b, err := os.ReadFile(filepath.Clean(file)); err == nil {
		var out gatewayv1.GenerateResponse
		if protojson.Unmarshal(b, &out) == nil {
			s.mu.Lock()
			s.hits++
			s.mu.Unlock()
			return &out, nil
		}
	}
	if err := s.reserve(); err != nil {
		return nil, err
	}
	out, err := s.live.Generate(ctx, req)
	err = errors.Join(err, s.settle(req.GetModel().GetModel(), out.GetUsage().GetCostUsd(), err == nil))
	if err != nil {
		return nil, err
	}
	b, err := protojson.Marshal(out)
	if err != nil {
		return nil, err
	}
	return out, write(file, b)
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
